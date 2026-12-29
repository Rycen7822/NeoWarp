package channels

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/livestream"
	"github.com/Rycen7822/NeoWarp/core/openui"
	"github.com/Rycen7822/NeoWarp/protocol/channelv1"
)

// FeedReadFunc resolves a daemon-managed feed.read query into a JSON-native snapshot map.
type FeedReadFunc func(ctx context.Context, args map[string]any) (any, error)

// AdhocSource defines an in-memory OpenUI surface evaluated for source_kind "adhoc" or "custom".
type AdhocSource struct {
	ID           string
	Title        string
	Subtitle     string
	OpenUISource string
	State        map[string]any
	Revision     int64
}

// OpenUIEvaluatorOptions configures headless OpenUI evaluation over boards, widgets, and livestream.
type OpenUIEvaluatorOptions struct {
	DataDir        string
	Livestream     *livestream.Registry
	TerminalReader func() livestream.TerminalReader
	FeedRead       FeedReadFunc
	ListBotHomes   func() map[string]string
	Library        *openui.LibrarySpec
	Policy         openui.LivePolicy
}

type cachedSurfaceRuntime struct {
	rt         *openui.HeadlessRuntime
	lastSource string
	lastRev    int64
	synced     bool
}

// OpenUISurfaceEvaluator evaluates boards, widgets, and adhoc OpenUI sources into SurfaceSnapshots.
type OpenUISurfaceEvaluator struct {
	dataDir      string
	livestream   *livestream.Registry
	termReaderFn func() livestream.TerminalReader
	feedRead     FeedReadFunc
	listBotHomes func() map[string]string
	lib          *openui.LibrarySpec
	policy       openui.LivePolicy

	mu       sync.Mutex
	runtimes map[string]*cachedSurfaceRuntime
	adhoc    map[string]AdhocSource
}

// NewOpenUISurfaceEvaluator constructs a SurfaceEvaluator backed by core/openui and core/livestream.
func NewOpenUISurfaceEvaluator(opts OpenUIEvaluatorOptions) *OpenUISurfaceEvaluator {
	lib := opts.Library
	if lib == nil {
		lib = openui.DefaultNeoWarpLibrary()
	}
	pol := opts.Policy
	if pol.MinRefreshSeconds <= 0 {
		pol = openui.DefaultLivePolicy()
	}
	return &OpenUISurfaceEvaluator{
		dataDir:      strings.TrimSpace(opts.DataDir),
		livestream:   opts.Livestream,
		termReaderFn: opts.TerminalReader,
		feedRead:     opts.FeedRead,
		listBotHomes: opts.ListBotHomes,
		lib:          lib,
		policy:       pol.Normalize(),
		runtimes:     make(map[string]*cachedSurfaceRuntime),
		adhoc:        make(map[string]AdhocSource),
	}
}

// RegisterAdhocSource registers or updates an in-memory OpenUI surface for adhoc/custom watches.
func (e *OpenUISurfaceEvaluator) RegisterAdhocSource(src AdhocSource) error {
	id := strings.TrimSpace(src.ID)
	if id == "" || strings.TrimSpace(src.OpenUISource) == "" {
		return errors.New("channels: adhoc source id and openui_source are required")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	prev := e.adhoc[id]
	if src.Revision <= 0 {
		src.Revision = prev.Revision + 1
	}
	src.ID = id
	src.State = maps.Clone(src.State)
	e.adhoc[id] = src
	return nil
}

// RemoveAdhocSource deletes a registered adhoc source and cancels its cached headless runtime.
func (e *OpenUISurfaceEvaluator) RemoveAdhocSource(id string) {
	clean := strings.TrimSpace(id)
	if clean == "" {
		return
	}
	e.mu.Lock()
	delete(e.adhoc, clean)
	e.mu.Unlock()
}

// Close cancels in-flight OpenUI queries across all cached headless runtimes.
func (e *OpenUISurfaceEvaluator) Close() {
	if e == nil {
		return
	}
	e.mu.Lock()
	rts := make([]*openui.HeadlessRuntime, 0, len(e.runtimes))
	for _, entry := range e.runtimes {
		if entry != nil && entry.rt != nil {
			rts = append(rts, entry.rt)
		}
	}
	clear(e.runtimes)
	e.mu.Unlock()
	for _, rt := range rts {
		rt.CancelInFlight()
	}
}

// ListSources enumerates pinned boards, bot widgets, and registered adhoc OpenUI sources.
func (e *OpenUISurfaceEvaluator) ListSources(_ context.Context) ([]SourceSummary, error) {
	var out []SourceSummary
	if e.dataDir != "" {
		boards, err := bothome.LoadBoards(e.dataDir)
		if err != nil {
			return nil, err
		}
		for _, b := range boards {
			title := strings.TrimSpace(b.Title)
			if title == "" {
				title = b.ID
			}
			out = append(out, SourceSummary{
				SourceKind: "board",
				SourceID:   b.ID,
				Title:      title,
				Status:     channelv1.StatusRunning,
			})
		}
	}
	if e.listBotHomes != nil {
		homes := e.listBotHomes()
		botIDs := slices.Sorted(maps.Keys(homes))
		for _, botID := range botIDs {
			folder := strings.TrimSpace(homes[botID])
			if folder == "" {
				continue
			}
			widgets, err := bothome.LoadWidgets(folder)
			if err != nil {
				continue
			}
			for _, w := range widgets {
				title := strings.TrimSpace(w.Title)
				if title == "" {
					title = w.ID
				}
				out = append(out, SourceSummary{
					SourceKind: "widget",
					SourceID:   w.ID,
					Title:      title,
					Status:     channelv1.StatusRunning,
				})
			}
		}
	}
	e.mu.Lock()
	adhocIDs := slices.Sorted(maps.Keys(e.adhoc))
	for _, id := range adhocIDs {
		src := e.adhoc[id]
		title := strings.TrimSpace(src.Title)
		if title == "" {
			title = src.ID
		}
		out = append(out, SourceSummary{
			SourceKind: "adhoc",
			SourceID:   src.ID,
			Title:      title,
			Status:     channelv1.StatusRunning,
		})
	}
	e.mu.Unlock()
	return out, nil
}

// EvaluateSurface evaluates the requested board, widget, or adhoc source into a SurfaceSnapshot.
func (e *OpenUISurfaceEvaluator) EvaluateSurface(
	ctx context.Context,
	req EvaluateRequest,
) (channelv1.SurfaceSnapshot, error) {
	src, err := e.resolveSource(req.SourceKind, req.SourceID)
	if err != nil {
		return channelv1.SurfaceSnapshot{}, err
	}
	cacheKey := strings.TrimSpace(req.SurfaceID)
	if cacheKey == "" {
		cacheKey = normalizeSourceKind(req.SourceKind) + ":" + strings.TrimSpace(req.SourceID)
	}

	entry := e.getOrCreateRuntime(cacheKey)
	if err := ctx.Err(); err != nil {
		return channelv1.SurfaceSnapshot{}, err
	}

	needsSync := !entry.synced || entry.lastSource != src.OpenUISource
	if needsSync {
		doc := openui.ParseBatch(e.lib, src.OpenUISource)
		entry.rt.SetSourceText(src.OpenUISource)
		if stateMap := normalizeOpenUIStateKeys(src.State); len(stateMap) > 0 {
			entry.rt.SyncState(stateMap)
		}
		entry.rt.SyncDocument(doc)
		entry.lastSource = src.OpenUISource
		entry.lastRev = src.Revision
		entry.synced = true
	} else {
		if entry.lastRev != src.Revision {
			if stateMap := normalizeOpenUIStateKeys(src.State); len(stateMap) > 0 {
				entry.rt.SyncState(stateMap)
			}
			entry.lastRev = src.Revision
		}
		refreshRuntimeQueries(entry.rt)
	}

	evalDoc := entry.rt.EvaluateCurrent()
	model := openui.ExtractSurface(evalDoc, entry.rt, req.SurfaceID, src.Title, src.Subtitle)
	snap := ConvertSurfaceModel(model)
	applyLivestreamAlerts(evalDoc, entry.rt, &snap)
	if hash, herr := channelv1.ComputeContentHash(snap); herr == nil {
		snap.ContentHash = hash
	}
	return snap, nil
}

func (e *OpenUISurfaceEvaluator) getOrCreateRuntime(key string) *cachedSurfaceRuntime {
	e.mu.Lock()
	defer e.mu.Unlock()
	if existing, ok := e.runtimes[key]; ok {
		return existing
	}
	rt := openui.NewHeadlessRuntimeCtx(e.executeTool)
	rt.SetPolicy(e.policy)
	entry := &cachedSurfaceRuntime{rt: rt}
	e.runtimes[key] = entry
	return entry
}

func (e *OpenUISurfaceEvaluator) executeTool(
	ctx context.Context,
	tool string,
	args map[string]any,
) (any, error) {
	name := strings.TrimSpace(tool)
	if name == "feed.read" {
		if e.feedRead == nil {
			return nil, errors.New("channels: feed.read handler unavailable")
		}
		return e.feedRead(ctx, args)
	}
	if e.livestream == nil {
		return nil, livestream.ErrRegistryClosed
	}
	var term livestream.TerminalReader
	if e.termReaderFn != nil {
		term = e.termReaderFn()
	}
	return e.livestream.Execute(ctx, name, args, term)
}

func (e *OpenUISurfaceEvaluator) resolveSource(kind, sourceID string) (AdhocSource, error) {
	sid := strings.TrimSpace(sourceID)
	if sid == "" {
		return AdhocSource{}, ErrNotFound
	}
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "widget":
		return e.resolveWidgetSource(sid)
	case "adhoc", "custom":
		e.mu.Lock()
		src, ok := e.adhoc[sid]
		e.mu.Unlock()
		if !ok {
			return AdhocSource{}, fmt.Errorf("%w: adhoc source %q", ErrNotFound, sid)
		}
		return src, nil
	default:
		if e.dataDir == "" {
			return AdhocSource{}, fmt.Errorf("%w: board %q (empty data dir)", ErrNotFound, sid)
		}
		rec, _, err := bothome.GetBoard(e.dataDir, sid)
		if err != nil {
			if errors.Is(err, bothome.ErrBoardNotFound) {
				return AdhocSource{}, fmt.Errorf("%w: board %q", ErrNotFound, sid)
			}
			return AdhocSource{}, err
		}
		return AdhocSource{
			ID:           rec.ID,
			Title:        rec.Title,
			Subtitle:     rec.Subtitle,
			OpenUISource: rec.OpenUISource,
			State:        rec.State,
			Revision:     rec.Revision,
		}, nil
	}
}

func (e *OpenUISurfaceEvaluator) resolveWidgetSource(widgetID string) (AdhocSource, error) {
	if e.listBotHomes == nil {
		return AdhocSource{}, fmt.Errorf("%w: widget %q", ErrNotFound, widgetID)
	}
	homes := e.listBotHomes()
	for _, botID := range slices.Sorted(maps.Keys(homes)) {
		folder := strings.TrimSpace(homes[botID])
		if folder == "" {
			continue
		}
		widgets, err := bothome.LoadWidgets(folder)
		if err != nil {
			continue
		}
		for _, w := range widgets {
			if w.ID == widgetID || (w.SurfaceID != "" && w.SurfaceID == widgetID) {
				return AdhocSource{
					ID:           w.ID,
					Title:        w.Title,
					Subtitle:     w.Subtitle,
					OpenUISource: w.OpenUISource,
					State:        w.State,
					Revision:     w.Revision,
				}, nil
			}
		}
	}
	return AdhocSource{}, fmt.Errorf("%w: widget %q", ErrNotFound, widgetID)
}

func refreshRuntimeQueries(rt *openui.HeadlessRuntime) {
	if rt == nil {
		return
	}
	if rt.RefreshDueQueries() {
		return
	}
	doc := rt.CurrentDocument()
	if doc == nil || len(doc.Queries) == 0 {
		return
	}
	ids := make([]string, 0, len(doc.Queries))
	for id := range doc.Queries {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	rt.RefreshDueQueries(ids...)
}

func normalizeOpenUIStateKeys(state map[string]any) map[string]any {
	if len(state) == 0 {
		return nil
	}
	out := make(map[string]any, len(state))
	for k, v := range state {
		clean := strings.TrimSpace(k)
		if clean == "" {
			continue
		}
		if !strings.HasPrefix(clean, "$") {
			clean = "$" + clean
		}
		out[clean] = v
	}
	return out
}

func applyLivestreamAlerts(doc *openui.Document, rt *openui.HeadlessRuntime, snap *channelv1.SurfaceSnapshot) {
	if doc == nil || rt == nil || snap == nil || len(doc.Queries) == 0 {
		return
	}
	hasAlert := false
	hasSevere := false
	for id := range doc.Queries {
		res, ok := rt.ReadQuery(id)
		if !ok {
			continue
		}
		m, ok := res.(map[string]any)
		if !ok {
			continue
		}
		count := asFloat(m["alert_count"])
		alerts, _ := m["alerts"].([]any)
		if count <= 0 && len(alerts) == 0 {
			continue
		}
		hasAlert = true
		for _, item := range alerts {
			am, _ := item.(map[string]any)
			txt := strings.ToLower(fmt.Sprint(am["text"]))
			if strings.Contains(txt, "nan") || strings.Contains(txt, "oom") ||
				strings.Contains(txt, "fatal") || strings.Contains(txt, "error") ||
				strings.Contains(txt, "crash") {
				hasSevere = true
			}
		}
	}
	if !hasAlert {
		return
	}
	if hasSevere {
		snap.Status = channelv1.StatusError
	} else if snap.Status != channelv1.StatusError {
		snap.Status = channelv1.StatusWarn
	}
	markLastChartPointAlert(snap.Blocks)
}

func markLastChartPointAlert(blocks []channelv1.SurfaceBlock) {
	for i := range blocks {
		if blocks[i].Kind == channelv1.BlockChart && blocks[i].Chart != nil {
			for si := range blocks[i].Chart.Series {
				pts := blocks[i].Chart.Series[si].Points
				if len(pts) > 0 {
					pts[len(pts)-1].Alert = true
				}
			}
		}
		if blocks[i].Kind == channelv1.BlockCollapsible && blocks[i].Collapsible != nil {
			markLastChartPointAlert(blocks[i].Collapsible.Children)
		}
	}
}

// ConvertSurfaceModel converts a core/openui.SurfaceModel into a channelv1.SurfaceSnapshot.
func ConvertSurfaceModel(model openui.SurfaceModel) channelv1.SurfaceSnapshot {
	status := channelv1.SurfaceStatus(strings.ToLower(strings.TrimSpace(model.Status)))
	if !status.Valid() {
		status = channelv1.StatusOK
	}
	snap := channelv1.SurfaceSnapshot{
		SurfaceID: model.SurfaceID,
		Title:     model.Title,
		Subtitle:  model.Subtitle,
		Status:    status,
		Revision:  model.Revision,
		UpdatedAt: model.UpdatedAt,
		Blocks:    convertSurfaceBlocks(model.Blocks),
	}
	if hash, err := channelv1.ComputeContentHash(snap); err == nil {
		snap.ContentHash = hash
	}
	return snap
}

func convertSurfaceBlocks(src []openui.SurfaceBlock) []channelv1.SurfaceBlock {
	if len(src) == 0 {
		return nil
	}
	out := make([]channelv1.SurfaceBlock, 0, len(src))
	for _, b := range src {
		if converted, ok := convertSurfaceBlock(b); ok {
			out = append(out, converted)
		}
	}
	return out
}

func convertSurfaceBlock(b openui.SurfaceBlock) (channelv1.SurfaceBlock, bool) {
	out := channelv1.SurfaceBlock{
		NodeID: b.NodeID,
		Kind:   channelv1.BlockKind(b.Kind),
	}
	switch b.Kind {
	case openui.BlockMetricRow:
		if len(b.Metrics) == 0 {
			return channelv1.SurfaceBlock{}, false
		}
		items := make([]channelv1.MetricItem, len(b.Metrics))
		for i, m := range b.Metrics {
			items[i] = channelv1.MetricItem{
				Label: m.Label,
				Value: m.Value,
				Delta: m.Delta,
				Tone:  m.Tone,
			}
		}
		out.Metrics = items

	case openui.BlockProgress:
		if b.Progress == nil {
			return channelv1.SurfaceBlock{}, false
		}
		out.Progress = &channelv1.ProgressBlock{
			Label:   b.Progress.Label,
			Percent: sanitizeSurfaceFloat(b.Progress.Percent),
			Current: sanitizeSurfaceFloat(b.Progress.Value),
			Total:   sanitizeSurfaceFloat(b.Progress.Max),
			Unit:    b.Progress.Unit,
			ETA:     b.Progress.Detail,
		}

	case openui.BlockMarkdown:
		if strings.TrimSpace(b.Markdown) == "" {
			return channelv1.SurfaceBlock{}, false
		}
		out.Markdown = &channelv1.MarkdownBlock{Text: b.Markdown}

	case openui.BlockCollapsible:
		if b.Collapsible == nil {
			return channelv1.SurfaceBlock{}, false
		}
		out.Collapsible = &channelv1.CollapsibleBlock{
			Title:    b.Collapsible.Title,
			Expanded: b.Collapsible.Expanded,
			Children: convertSurfaceBlocks(b.Collapsible.Children),
		}

	case openui.BlockTable:
		if b.Table == nil {
			return channelv1.SurfaceBlock{}, false
		}
		out.Table = convertSurfaceTable(b.Table)

	case openui.BlockChart:
		if b.Chart == nil {
			return channelv1.SurfaceBlock{}, false
		}
		out.Chart = convertSurfaceChart(b.Chart)

	case openui.BlockVisualFallback:
		if b.Visual == nil {
			return channelv1.SurfaceBlock{}, false
		}
		out.Visual = &channelv1.VisualFallbackBlock{
			Kind:        b.Visual.Kind,
			Title:       b.Visual.Title,
			Source:      b.Visual.Source,
			SourceHash:  b.Visual.SourceHash,
			TextSummary: b.Visual.TextSummary,
		}

	case openui.BlockForm:
		if b.Form == nil {
			return channelv1.SurfaceBlock{}, false
		}
		out.Form = convertSurfaceForm(b.Form)

	case openui.BlockActions:
		if len(b.Actions) == 0 {
			return channelv1.SurfaceBlock{}, false
		}
		btns := make([]channelv1.ActionButton, len(b.Actions))
		for i, a := range b.Actions {
			btns[i] = convertSurfaceAction(a)
		}
		out.Actions = &channelv1.ActionsBlock{Buttons: btns}

	default:
		return channelv1.SurfaceBlock{}, false
	}
	return out, true
}

func convertSurfaceTable(src *openui.SurfaceTable) *channelv1.TableBlock {
	cols := make([]channelv1.TableColumn, len(src.Columns))
	for i, c := range src.Columns {
		align := ""
		if strings.EqualFold(c.Kind, "number") {
			align = "right"
		}
		cols[i] = channelv1.TableColumn{
			Key:   c.Key,
			Label: c.Label,
			Align: align,
		}
	}
	rows := make([][]string, 0, len(src.Rows))
	for _, r := range src.Rows {
		row := make([]string, len(cols))
		for i, c := range cols {
			row[i] = formatCellString(r[c.Key])
		}
		rows = append(rows, row)
	}
	total := src.TotalRows
	if total < len(rows) {
		total = len(rows)
	}
	return &channelv1.TableBlock{
		Title:     src.Title,
		Columns:   cols,
		Rows:      rows,
		TotalRows: total,
	}
}

func convertSurfaceChart(src *openui.SurfaceChart) *channelv1.ChartBlock {
	series := make([]channelv1.ChartSeries, 0, len(src.Series))
	for _, s := range src.Series {
		pts := make([]channelv1.ChartPoint, 0, len(s.Points))
		for idx, pt := range s.Points {
			if pt.Y == nil {
				continue
			}
			var xVal any = sanitizeSurfaceFloat(pt.X)
			lbl := strings.TrimSpace(pt.Label)
			if lbl == "" && idx < len(src.Categories) {
				lbl = strings.TrimSpace(src.Categories[idx])
			}
			if lbl != "" {
				xVal = lbl
			}
			pts = append(pts, channelv1.ChartPoint{
				X:     xVal,
				Y:     sanitizeSurfaceFloat(*pt.Y),
				Label: lbl,
			})
		}
		series = append(series, channelv1.ChartSeries{
			Name:   s.Name,
			Points: pts,
			Color:  s.ColorToken,
		})
	}
	return &channelv1.ChartBlock{
		ChartType: src.ChartType,
		Title:     src.Title,
		XLabel:    src.XLabel,
		YLabel:    src.YLabel,
		Series:    series,
	}
}

func convertSurfaceForm(src *openui.SurfaceForm) *channelv1.FormBlock {
	fields := make([]channelv1.FormField, len(src.Fields))
	for i, f := range src.Fields {
		opts := make([]string, 0, len(f.Options))
		for _, opt := range f.Options {
			val := strings.TrimSpace(opt.Value)
			if val == "" {
				val = strings.TrimSpace(opt.Label)
			}
			if val != "" {
				opts = append(opts, val)
			}
		}
		label := f.Label
		if label == "" {
			label = f.Name
		}
		fields[i] = channelv1.FormField{
			Name:         f.Name,
			Label:        label,
			Type:         f.FieldType,
			Placeholder:  f.Placeholder,
			DefaultValue: f.Value,
			Options:      opts,
			Required:     f.Required,
		}
	}
	actionID := strings.TrimSpace(src.SubmitAction)
	if actionID == "" && len(src.Actions) > 0 {
		actionID = strings.TrimSpace(src.Actions[0].ActionID)
	}
	if actionID == "" {
		actionID = "form.submit"
	}
	return &channelv1.FormBlock{
		FormID:      src.Name,
		Title:       src.Title,
		ActionID:    actionID,
		SubmitLabel: src.SubmitLabel,
		Fields:      fields,
	}
}

func convertSurfaceAction(a openui.SurfaceAction) channelv1.ActionButton {
	return channelv1.ActionButton{
		ActionID:        a.ActionID,
		Label:           a.Label,
		Style:           a.Style,
		RequiresConfirm: a.RequiresConfirm,
		Params:          maps.Clone(a.Params),
	}
}

func formatCellString(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return ""
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case bool:
		return strconv.FormatBool(x)
	default:
		return fmt.Sprint(x)
	}
}

func sanitizeSurfaceFloat(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

func asFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	default:
		return 0
	}
}
