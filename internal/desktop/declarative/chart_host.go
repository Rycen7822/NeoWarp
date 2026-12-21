package declarative

import (
	"bytes"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative/chart"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/protocol/viewsv1"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const maxRetainedDeclarativeViews = 24

// DeclarativeHost wraps Registry and ViewController with the native vector
// chart renderer registered on KindChart.
type DeclarativeHost struct {
	applyMu          sync.Mutex
	mu               sync.RWMutex
	tokens           kit.Tokens
	callbacks        HostCallbacks
	registry         *Registry
	controller       *ViewController
	views            map[string]*ViewController
	viewOrder        []string
	charts           map[string]*chart.ChartState
	chartState       *chart.ChartState
	chartViewID      string
	chartRevision    uint64
	stagedChart      *chart.ChartState
	stagedViewID     string
	stagedRevision   uint64
	stagedPayload    []byte
	chartRenderCount atomic.Int64
	active           bool
	viewRev          *ui.Signal[uint64]
}

// NewDeclarativeHost constructs a native DeclarativeHost with all 8 protocol
// view kinds plus the native vector chart renderer registered on KindChart.
func NewDeclarativeHost(tokens kit.Tokens, callbacks HostCallbacks) *DeclarativeHost {
	reg := DefaultRegistry()
	ctrl := NewViewController(tokens, callbacks)
	resolved := ctrl.Tokens()
	dh := &DeclarativeHost{
		tokens:     resolved,
		callbacks:  callbacks,
		registry:   reg,
		controller: ctrl,
		views:      make(map[string]*ViewController),
		charts:     make(map[string]*chart.ChartState),
		chartState: chart.NewChartState(resolved),
		viewRev:    ui.NewSignal[uint64](1),
	}
	reg.RegisterChartRenderer(dh.renderNativeChart)
	return dh
}

func (dh *DeclarativeHost) Registry() *Registry { return dh.registry }

func (dh *DeclarativeHost) Controller() *ViewController {
	dh.mu.RLock()
	defer dh.mu.RUnlock()
	return dh.controller
}

// ViewController returns the retained ViewController for viewID, or nil if closed.
func (dh *DeclarativeHost) ViewController(viewID string) *ViewController {
	dh.mu.RLock()
	defer dh.mu.RUnlock()
	if ctrl := dh.views[viewID]; ctrl != nil {
		return ctrl
	}
	if dh.controller != nil && dh.controller.Envelope().ViewID == viewID && viewID != "" {
		return dh.controller
	}
	return nil
}

// SelectInspectorView focuses an existing retained view in the wide inspector pane.
func (dh *DeclarativeHost) SelectInspectorView(viewID string) bool {
	dh.mu.Lock()
	ctrl := dh.views[viewID]
	if ctrl == nil {
		dh.mu.Unlock()
		return false
	}
	dh.controller = ctrl
	if cs := dh.charts[viewID]; cs != nil {
		dh.chartState = cs
		dh.chartViewID = viewID
		dh.chartRevision = ctrl.Envelope().Revision
	}
	dh.active = true
	dh.mu.Unlock()
	dh.viewRev.Update(func(v uint64) uint64 { return v + 1 })
	return true
}

// CloseView closes a specific viewID and cleans up its chart state.
func (dh *DeclarativeHost) CloseView(viewID string) bool {
	dh.applyMu.Lock()
	defer dh.applyMu.Unlock()

	if viewID == "" {
		dh.clearAllLocked()
		return true
	}
	dh.mu.Lock()
	ctrl, ok := dh.views[viewID]
	if !ok {
		if dh.controller != nil && dh.controller.Envelope().ViewID == viewID {
			ok = true
			ctrl = dh.controller
		} else {
			dh.mu.Unlock()
			return false
		}
	}
	delete(dh.views, viewID)
	for i, id := range dh.viewOrder {
		if id == viewID {
			dh.viewOrder = append(dh.viewOrder[:i], dh.viewOrder[i+1:]...)
			break
		}
	}
	oldChart := dh.charts[viewID]
	delete(dh.charts, viewID)
	if dh.chartViewID == viewID {
		dh.chartViewID = ""
		dh.chartRevision = 0
		dh.chartState = chart.NewChartState(dh.tokens)
	}
	if dh.controller == ctrl {
		if n := len(dh.viewOrder); n > 0 {
			nextID := dh.viewOrder[n-1]
			dh.controller = dh.views[nextID]
			if cs := dh.charts[nextID]; cs != nil {
				dh.chartState = cs
				dh.chartViewID = nextID
				dh.chartRevision = dh.controller.Envelope().Revision
			}
			dh.active = true
		} else {
			dh.controller = NewViewController(dh.tokens, dh.callbacks)
			dh.active = false
		}
	}
	dh.mu.Unlock()

	if oldChart != nil {
		oldChart.Close()
	}
	dh.viewRev.Update(func(v uint64) uint64 { return v + 1 })
	return ok
}

func (dh *DeclarativeHost) ChartState() *chart.ChartState {
	dh.mu.RLock()
	defer dh.mu.RUnlock()
	return dh.chartState
}

func (dh *DeclarativeHost) NativeChartRenderCount() int64 {
	return dh.chartRenderCount.Load()
}

// Active reports whether a declarative snapshot or stream is currently loaded.
func (dh *DeclarativeHost) Active() bool {
	dh.mu.RLock()
	defer dh.mu.RUnlock()
	return dh.active
}

// HasActiveStream reports whether an open declarative Markdown stream exists.
func (dh *DeclarativeHost) HasActiveStream() bool {
	dh.mu.RLock()
	ctrl := dh.controller
	dh.mu.RUnlock()
	if ctrl == nil {
		return false
	}
	return ctrl.StreamBuffer() != nil
}

// SetTokens propagates updated theme tokens to the declarative controllers and
// native chart states.
func (dh *DeclarativeHost) SetTokens(tokens kit.Tokens) {
	dh.mu.Lock()
	dh.tokens = tokens
	ctrls := make([]*ViewController, 0, len(dh.views)+1)
	if dh.controller != nil {
		ctrls = append(ctrls, dh.controller)
	}
	for _, c := range dh.views {
		if c != nil && c != dh.controller {
			ctrls = append(ctrls, c)
		}
	}
	charts := make([]*chart.ChartState, 0, len(dh.charts)+1)
	if dh.chartState != nil {
		charts = append(charts, dh.chartState)
	}
	for _, cs := range dh.charts {
		if cs != nil && cs != dh.chartState {
			charts = append(charts, cs)
		}
	}
	dh.mu.Unlock()
	for _, cs := range charts {
		cs.SetTokens(tokens)
	}
	for _, ctrl := range ctrls {
		ctrl.SetTokens(tokens)
	}
}

// ApplyEnvelope validates and applies a ViewEnvelope, committing the native
// chart state only after the ViewController accepts the snapshot so rejected
// envelopes leave existing chart state untouched.
func (dh *DeclarativeHost) ApplyEnvelope(env viewsv1.ViewEnvelope) error {
	if err := env.Validate(); err != nil {
		return err
	}
	return dh.applyWithStagedChart(
		env.Kind, env.ViewID, env.Revision, env.Payload, true,
		func(ctrl *ViewController) error { return ctrl.ApplyEnvelope(env) },
		func(ctrl *ViewController, promoted bool) {
			var evictedCharts []*chart.ChartState
			dh.mu.Lock()
			if dh.views[env.ViewID] == nil {
				dh.views[env.ViewID] = ctrl
				dh.viewOrder = append(dh.viewOrder, env.ViewID)
			}
			dh.controller = ctrl
			if !promoted {
				if old := dh.charts[env.ViewID]; old != nil {
					evictedCharts = append(evictedCharts, old)
					delete(dh.charts, env.ViewID)
				}
				if dh.chartViewID == env.ViewID {
					dh.chartViewID = ""
					dh.chartRevision = 0
				}
			}
			for len(dh.viewOrder) > maxRetainedDeclarativeViews {
				oldest := dh.viewOrder[0]
				if oldest == env.ViewID {
					break
				}
				dh.viewOrder = dh.viewOrder[1:]
				delete(dh.views, oldest)
				if old := dh.charts[oldest]; old != nil {
					evictedCharts = append(evictedCharts, old)
					delete(dh.charts, oldest)
				}
			}
			dh.active = true
			dh.mu.Unlock()
			for _, old := range evictedCharts {
				old.Close()
			}
			dh.viewRev.Update(func(v uint64) uint64 { return v + 1 })
		},
	)
}

func (dh *DeclarativeHost) ApplyEnvelopeJSON(raw []byte) error {
	env, err := DecodeEnvelopeJSON(raw)
	if err != nil {
		return err
	}
	return dh.ApplyEnvelope(env)
}

// ApplyPatch applies an optimistic ViewPatch and commits native chart state
// only after ViewController accepts the patch, ensuring stale, frozen, or
// mismatched patches never overwrite the rendered chart.
func (dh *DeclarativeHost) ApplyPatch(patch viewsv1.ViewPatch) error {
	return dh.applyWithStagedChart(
		patch.Kind, patch.ViewID, patch.Revision, patch.Payload, false,
		func(ctrl *ViewController) error { return ctrl.ApplyPatch(patch) },
		nil,
	)
}

func (dh *DeclarativeHost) applyWithStagedChart(
	kind viewsv1.ViewKind,
	viewID string,
	rev uint64,
	payload []byte,
	createIfMissing bool,
	apply func(*ViewController) error,
	afterCommit func(ctrl *ViewController, promoted bool),
) error {
	dh.applyMu.Lock()
	defer dh.applyMu.Unlock()

	var staged *chart.ChartState
	if kind == viewsv1.KindChart {
		cs, err := dh.buildStagedChartState(viewID, payload)
		if err != nil {
			return err
		}
		staged = cs
		dh.mu.Lock()
		dh.stagedChart = staged
		dh.stagedViewID = viewID
		dh.stagedRevision = rev
		dh.stagedPayload = append([]byte(nil), payload...)
		dh.mu.Unlock()
		defer func() {
			if staged != nil {
				dh.mu.Lock()
				dh.clearStagedChartLocked()
				dh.mu.Unlock()
				staged.Close()
			}
		}()
	}

	dh.mu.RLock()
	ctrl := dh.views[viewID]
	if ctrl == nil {
		if createIfMissing && viewID != "" && len(dh.views) > 0 {
			ctrl = NewViewController(dh.tokens, dh.callbacks)
		} else {
			ctrl = dh.controller
		}
	}
	dh.mu.RUnlock()
	if err := apply(ctrl); err != nil {
		return err
	}

	promoted := staged != nil
	if promoted {
		dh.promoteStagedChart(staged, viewID, rev)
		staged = nil
	}
	if afterCommit != nil {
		afterCommit(ctrl, promoted)
	}
	return nil
}

// AppendStreamChunk appends an incremental stream chunk to the active
// declarative Markdown view.
func (dh *DeclarativeHost) AppendStreamChunk(chunk viewsv1.StreamChunk) error {
	dh.mu.RLock()
	ctrl := dh.controller
	dh.mu.RUnlock()
	if err := ctrl.AppendStreamChunk(chunk); err != nil {
		return err
	}
	dh.mu.Lock()
	dh.active = true
	dh.mu.Unlock()
	return nil
}

// ClearStreams releases active declarative streams, snapshots, and cached
// chart fallback buffers, returning the declarative host to baseline.
func (dh *DeclarativeHost) ClearStreams() {
	dh.applyMu.Lock()
	defer dh.applyMu.Unlock()
	dh.clearAllLocked()
}

func (dh *DeclarativeHost) clearAllLocked() {
	dh.mu.Lock()
	oldCharts := make([]*chart.ChartState, 0, len(dh.charts)+1)
	if dh.chartState != nil {
		oldCharts = append(oldCharts, dh.chartState)
	}
	for _, cs := range dh.charts {
		if cs != nil && cs != dh.chartState {
			oldCharts = append(oldCharts, cs)
		}
	}
	toks := dh.tokens
	cbs := dh.callbacks
	dh.chartState = chart.NewChartState(toks)
	dh.charts = make(map[string]*chart.ChartState)
	dh.views = make(map[string]*ViewController)
	dh.viewOrder = nil
	dh.chartViewID = ""
	dh.chartRevision = 0
	dh.controller = NewViewController(toks, cbs)
	dh.active = false
	dh.mu.Unlock()

	for _, oldChart := range oldCharts {
		oldChart.Close()
	}
	dh.viewRev.Update(func(v uint64) uint64 { return v + 1 })
}

func (dh *DeclarativeHost) View(onClose func()) ui.Element {
	return ui.Box().Label("ADE Declarative Host").Children(func() {
		ui.Dynamic(func() {
			_ = dh.viewRev.Get()
			dh.mu.RLock()
			ctrl := dh.controller
			reg := dh.registry
			dh.mu.RUnlock()
			ui.Untrack(func() struct{} {
				HostView(HostViewProps{
					Controller: ctrl,
					Registry:   reg,
					Label:      "ADE Declarative View",
					OnClose:    onClose,
				})
				return struct{}{}
			})
		})
	})
}

// InlineView renders viewID as an inline declarative card inside a Bot chat
// message, collapsing cleanly if viewID is closed or cleared.
func (dh *DeclarativeHost) InlineView(viewID string, onExpand func()) ui.Element {
	return ui.Box().Label("Inline Declarative Host "+viewID).Style(s.Width(s.Fill), s.MinWidth(0)).Children(func() {
		ui.Dynamic(func() {
			_ = dh.viewRev.Get()
			ctrl := dh.ViewController(viewID)
			if ctrl == nil {
				return
			}
			reg := dh.registry
			ui.Untrack(func() struct{} {
				InlineCardView(InlineCardViewProps{
					Controller: ctrl,
					Registry:   reg,
					Label:      "Inline Declarative View " + viewID,
					OnExpand:   onExpand,
				})
				return struct{}{}
			})
		})
	})
}

func (dh *DeclarativeHost) buildStagedChartState(viewID string, payload []byte) (*chart.ChartState, error) {
	decoded, err := DecodeViewSpec(viewsv1.KindChart, payload)
	if err != nil {
		return nil, err
	}
	vSpec, ok := decoded.(viewsv1.ChartSpec)
	if !ok {
		return nil, fmt.Errorf("declarative: unexpected chart spec type %T", decoded)
	}
	rSpec, err := chart.FromViewsChartSpec(viewID, vSpec)
	if err != nil {
		return nil, err
	}
	dh.mu.RLock()
	toks := dh.tokens
	dh.mu.RUnlock()
	cs := chart.NewChartState(toks)
	if err := cs.SetSpec(rSpec, chart.LayoutOptions{}); err != nil {
		cs.Close()
		return nil, err
	}
	return cs, nil
}

func (dh *DeclarativeHost) clearStagedChartLocked() {
	dh.stagedChart = nil
	dh.stagedViewID = ""
	dh.stagedRevision = 0
	dh.stagedPayload = nil
}

func (dh *DeclarativeHost) promoteStagedChart(cs *chart.ChartState, viewID string, rev uint64) {
	dh.mu.Lock()
	var old *chart.ChartState
	if prev := dh.charts[viewID]; prev != nil && prev != cs {
		old = prev
	} else if dh.chartViewID == "" && dh.chartState != nil && dh.chartState != cs {
		old = dh.chartState
	}
	if viewID != "" {
		dh.charts[viewID] = cs
	}
	dh.chartState = cs
	dh.chartViewID = viewID
	dh.chartRevision = rev
	dh.clearStagedChartLocked()
	dh.mu.Unlock()
	if old != nil && old != cs {
		old.Close()
	}
}

func (dh *DeclarativeHost) renderNativeChart(
	rc RenderContext,
	spec viewsv1.ChartSpec,
) ui.Element {
	dh.chartRenderCount.Add(1)

	dh.mu.RLock()
	var selected *chart.ChartState
	if dh.stagedChart != nil &&
		dh.stagedViewID == rc.Envelope.ViewID &&
		dh.stagedRevision == rc.Envelope.Revision &&
		bytes.Equal(dh.stagedPayload, rc.Envelope.Payload) {
		selected = dh.stagedChart
	} else if cs := dh.charts[rc.Envelope.ViewID]; cs != nil &&
		rc.Controller != nil && rc.Controller.Envelope().Revision == rc.Envelope.Revision {
		selected = cs
	} else if dh.chartState != nil &&
		dh.chartViewID == rc.Envelope.ViewID &&
		dh.chartRevision == rc.Envelope.Revision {
		selected = dh.chartState
	}
	dh.mu.RUnlock()

	if selected != nil {
		return chart.View(chart.Props{
			State: selected,
			Label: "Native P4 Chart",
		})
	}

	var ephemeral *chart.ChartState
	ui.Untrack(func() struct{} {
		ephemeral = chart.NewChartState(rc.Tokens)
		if rSpec, err := chart.FromViewsChartSpec(rc.Envelope.ViewID, spec); err == nil {
			_ = ephemeral.SetSpec(rSpec, chart.LayoutOptions{})
		}
		return struct{}{}
	})
	return chart.View(chart.Props{
		State: ephemeral,
		Label: "Native P4 Chart",
	})
}
