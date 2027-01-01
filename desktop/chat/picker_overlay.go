package chat

import (
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type PickerMode uint8

const (
	PickerNone PickerMode = iota
	PickerAt
	PickerSlash

	MaxAtPickerResults    = 20
	MaxSlashPickerResults = 250
)

type PickerItem struct {
	ID           string
	Kind         string
	Label        string
	ArgumentHint string
	Detail       string
	InsertText   string

	lowerReady  bool
	labelLower  string
	detailLower string
	hintLower   string
}

// PreparePickerItems precomputes lowercased search fields to avoid per-keystroke allocations.
func PreparePickerItems(items []PickerItem) {
	for i := range items {
		items[i].labelLower = strings.ToLower(items[i].Label)
		items[i].detailLower = strings.ToLower(items[i].Detail)
		items[i].hintLower = strings.ToLower(items[i].ArgumentHint)
		items[i].lowerReady = true
	}
}

func (it PickerItem) searchLower() (lbl, det, hint string) {
	if it.lowerReady {
		return it.labelLower, it.detailLower, it.hintLower
	}
	return strings.ToLower(it.Label), strings.ToLower(it.Detail), strings.ToLower(it.ArgumentHint)
}

type PickerState struct {
	Open          *ui.Signal[bool]
	Mode          *ui.Signal[PickerMode]
	Query         *ui.Signal[string]
	TriggerStart  *ui.Signal[int]
	Items         *ui.Signal[[]PickerItem]
	SelectedIndex *ui.Signal[int]
	dismissedKey  string
}

func pickerTriggerKey(mode PickerMode, start int) string {
	return fmt.Sprintf("%d:%d", mode, start)
}

func NewPickerState() *PickerState {
	return &PickerState{
		Open:          ui.NewSignal(false),
		Mode:          ui.NewSignal(PickerNone),
		Query:         ui.NewSignal(""),
		TriggerStart:  ui.NewSignal(0),
		Items:         ui.NewSignalFunc[[]PickerItem](nil, nil),
		SelectedIndex: ui.NewSignal(0),
	}
}

func (p *PickerState) Close() {
	if p == nil {
		return
	}
	p.Open.Set(false)
	p.Mode.Set(PickerNone)
	p.Query.Set("")
	p.SelectedIndex.Set(0)
}

// Dismiss closes the picker and suppresses reopening for the current trigger token.
func (p *PickerState) Dismiss() {
	if p == nil {
		return
	}
	if mode := p.Mode.Peek(); mode != PickerNone {
		p.dismissedKey = pickerTriggerKey(mode, p.TriggerStart.Peek())
	}
	p.Close()
}

func (p *PickerState) ClearDismissed() {
	if p != nil {
		p.dismissedKey = ""
	}
}

func DetectPickerTrigger(text string, caretRune int) (PickerMode, int, string, bool) {
	runes := []rune(text)
	caretRune = min(max(caretRune, 0), len(runes))
	seenInnerSlash := false
	for i := caretRune - 1; i >= 0; i-- {
		r := runes[i]
		if unicode.IsSpace(r) {
			break
		}
		if r == '@' && (i == 0 || isMentionBoundary(runes[i-1])) {
			return PickerAt, i, string(runes[i+1 : caretRune]), true
		}
		if r == '/' {
			if !seenInnerSlash && (i == 0 || unicode.IsSpace(runes[i-1])) {
				return PickerSlash, i, string(runes[i+1 : caretRune]), true
			}
			seenInnerSlash = true
		}
	}
	return PickerNone, 0, "", false
}

func isLeadingSlashChain(text string, startRune int) bool {
	runes := []rune(text)
	startRune = min(max(startRune, 0), len(runes))
	lineStart := startRune
	for lineStart > 0 && runes[lineStart-1] != '\n' {
		lineStart--
	}
	for _, tok := range strings.Fields(string(runes[lineStart:startRune])) {
		if len(tok) <= 1 || tok[0] != '/' || strings.ContainsRune(tok[1:], '/') {
			return false
		}
	}
	return true
}

func FilterPickerItems(mode PickerMode, query string, candidates []PickerItem) []PickerItem {
	limit := MaxAtPickerResults
	if mode == PickerSlash {
		return filterSlashPickerItems(query, candidates, MaxSlashPickerResults)
	}
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		if len(candidates) > limit {
			return append([]PickerItem(nil), candidates[:limit]...)
		}
		return append([]PickerItem(nil), candidates...)
	}
	var prefixHits, subHits []PickerItem
	for _, it := range candidates {
		lbl, det, _ := it.searchLower()
		if strings.HasPrefix(lbl, q) || strings.HasPrefix(strings.TrimPrefix(lbl, "/"), q) {
			prefixHits = append(prefixHits, it)
			if len(prefixHits) >= limit {
				return prefixHits[:limit]
			}
		} else if len(prefixHits)+len(subHits) < limit && (strings.Contains(lbl, q) || strings.Contains(det, q)) {
			subHits = append(subHits, it)
		}
	}
	out := append(prefixHits, subHits...)
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

func filterSlashPickerItems(query string, candidates []PickerItem, limit int) []PickerItem {
	q := strings.ToLower(strings.TrimSpace(query))
	qNoSlash := strings.TrimPrefix(q, "/")
	qShort := strings.TrimPrefix(qNoSlash, "skill:")
	type groupBuckets struct {
		prefix []PickerItem
		sub    []PickerItem
	}
	order := []string{"Commands", "Extensions", "Prompts", "Skills"}
	buckets := make(map[string]*groupBuckets, len(order))
	for _, g := range order {
		buckets[g] = &groupBuckets{}
	}
	for _, it := range candidates {
		grp := pickerSlashGroup(it.Kind)
		b := buckets[grp]
		if b == nil {
			b = buckets["Commands"]
		}
		if q == "" {
			b.prefix = append(b.prefix, it)
			continue
		}
		lbl, det, hint := it.searchLower()
		lblNoSlash := strings.TrimPrefix(lbl, "/")
		lblShort := strings.TrimPrefix(lblNoSlash, "skill:")
		if strings.HasPrefix(lbl, q) || strings.HasPrefix(lblNoSlash, qNoSlash) ||
			(qShort != "" && strings.HasPrefix(lblShort, qShort)) {
			b.prefix = append(b.prefix, it)
		} else if strings.Contains(lbl, qNoSlash) || strings.Contains(det, q) || strings.Contains(hint, q) {
			b.sub = append(b.sub, it)
		}
	}
	out := make([]PickerItem, 0, len(candidates))
	for _, g := range order {
		b := buckets[g]
		out = append(out, b.prefix...)
		out = append(out, b.sub...)
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

func SyncPickerFromText(
	picker *PickerState,
	text string,
	caretRune int,
	provider func(mode PickerMode, query string) []PickerItem,
) {
	if picker == nil {
		return
	}
	mode, start, query, ok := DetectPickerTrigger(text, caretRune)
	if !ok {
		picker.dismissedKey = ""
		if picker.Open.Peek() || picker.Mode.Peek() != PickerNone {
			picker.Close()
		}
		return
	}
	key := pickerTriggerKey(mode, start)
	if picker.dismissedKey == key {
		if picker.Open.Peek() || picker.Mode.Peek() != PickerNone {
			picker.Close()
		}
		return
	}
	if picker.dismissedKey != "" {
		picker.dismissedKey = ""
	}
	var items []PickerItem
	if provider != nil {
		items = FilterPickerItems(mode, query, provider(mode, query))
	}
	if mode == PickerSlash && len(items) == 0 && strings.TrimSpace(query) != "" && !isLeadingSlashChain(text, start) {
		if picker.Open.Peek() || picker.Mode.Peek() != PickerNone {
			picker.Close()
		}
		return
	}
	picker.Mode.Set(mode)
	picker.TriggerStart.Set(start)
	picker.Query.Set(query)
	picker.Items.Set(items)
	picker.SelectedIndex.Set(0)
	picker.Open.Set(provider != nil && (len(items) > 0 || strings.TrimSpace(query) != ""))
}

func handlePickerKey(
	p *PickerState,
	key ui.Key,
	mods ui.Modifiers,
	text string,
	caretRune int,
) (ComposerKeyResult, bool) {
	if mods != 0 {
		return ComposerKeyResult{}, false
	}
	if key == ui.KeyEscape {
		p.Dismiss()
		return ComposerKeyResult{Action: ComposerKeyHandled}, true
	}
	items := p.Items.Peek()
	if len(items) == 0 {
		p.Close()
		return ComposerKeyResult{}, false
	}
	switch key {
	case ui.KeyUp:
		idx := p.SelectedIndex.Peek() - 1
		if idx < 0 {
			idx = len(items) - 1
		}
		p.SelectedIndex.Set(idx)
		return ComposerKeyResult{Action: ComposerKeyHandled}, true
	case ui.KeyDown:
		idx := (p.SelectedIndex.Peek() + 1) % len(items)
		p.SelectedIndex.Set(idx)
		return ComposerKeyResult{Action: ComposerKeyHandled}, true
	case ui.KeyTab, ui.KeyEnter:
		start := p.TriggerStart.Peek()
		if caretRune <= start {
			p.Close()
			return ComposerKeyResult{Action: ComposerKeyHandled}, true
		}
		if text != "" {
			mode, trigStart, _, ok := DetectPickerTrigger(text, caretRune)
			if !ok || mode != p.Mode.Peek() || trigStart != start {
				p.Close()
				return ComposerKeyResult{Action: ComposerKeyHandled}, true
			}
		}
		idx := p.SelectedIndex.Peek()
		if idx < 0 || idx >= len(items) {
			idx = 0
		}
		chosen := items[idx]
		p.ClearDismissed()
		p.Close()
		return ComposerKeyResult{
			Action:       ComposerKeyPickerAccept,
			AcceptedItem: chosen,
			ReplaceStart: start,
			ReplaceEnd:   caretRune,
		}, true
	default:
		return ComposerKeyResult{}, false
	}
}

type pickerDisplayEntry struct {
	key       string
	isHeading bool
	group     string
	topSpace  bool
	mode      PickerMode
	itemIdx   int
	item      PickerItem
}

func RenderPickerOverlay(
	t kit.Tokens,
	composerBox ui.Element,
	picker *PickerState,
	fontScale ui.Reader[int],
	onAccept func(item PickerItem),
) {
	if picker == nil {
		return
	}
	sel := ui.NewSelector[int](picker.SelectedIndex)

	ui.Show(picker.Open, func() {
		scaleVal := DefaultFontScale
		if fontScale != nil {
			scaleVal = ui.Untrack(fontScale.Get)
		}
		ctPeek := resolveChatTokens(t, scaleVal)
		entriesMemo := ui.NewMemoFunc(func() []pickerDisplayEntry {
			mode := picker.Mode.Get()
			items := picker.Items.Get()
			if len(items) == 0 {
				return nil
			}
			out := make([]pickerDisplayEntry, 0, len(items)+4)
			lastGroup := ""
			for i, it := range items {
				if mode == PickerSlash {
					grp := pickerSlashGroup(it.Kind)
					if grp != lastGroup {
						lastGroup = grp
						out = append(out, pickerDisplayEntry{
							key:       "hdr:" + grp,
							isHeading: true,
							group:     grp,
							topSpace:  i > 0,
							mode:      mode,
							itemIdx:   -1,
						})
					}
				}
				out = append(out, pickerDisplayEntry{
					key:     fmt.Sprintf("%d:%d:%s:%s", mode, i, it.ID, it.Label),
					mode:    mode,
					itemIdx: i,
					item:    it,
				})
			}
			return out
		}, slices.Equal)
		isEmpty := ui.NewMemo(func() bool {
			return len(entriesMemo.Get()) == 0
		})

		ui.AttachTo(composerBox, ui.Placement{
			Side:       ui.SideTop,
			Align:      s.Start,
			Offset:     4,
			MatchWidth: true,
		}, func(panel ui.Element) {
			panel.Role(ui.RoleListBox).Label("Composer suggestions").KeepFocus().
				OnPressOutside(func() { picker.Close() }).
				Style(append(ctPeek.popoverCardStyle(0, 0), s.Padding(4))...)
			ui.Show(isEmpty, func() {
				ui.Dynamic(func() {
					sc := DefaultFontScale
					if fontScale != nil {
						sc = fontScale.Get()
					}
					ct := resolveChatTokens(t, sc)
					emptyMsg := t.T(i18n.KeyChatNoResults)
					if picker.Mode.Get() == PickerAt {
						emptyMsg = t.T(i18n.KeyChatNoMatchingFiles)
					}
					ui.Text(emptyMsg).Style(
						ct.sansStyle(ct.CaptionSize, s.Regular),
						s.TextColor(ct.MutedInk),
						s.Padding(8, 10),
					)
				})
			}, func() {
				ui.Dynamic(func() {
					sc := DefaultFontScale
					if fontScale != nil {
						sc = fontScale.Get()
					}
					ct := resolveChatTokens(t, sc)
					var list *ui.ListElement[pickerDisplayEntry, string]
					list = ui.List(entriesMemo, func(e pickerDisplayEntry) string {
						return e.key
					}, func(e pickerDisplayEntry, _ ui.ListRow) {
						if e.isHeading {
							renderPickerGroupHeading(ct, e.group, e.topSpace)
							return
						}
						if e.mode == PickerSlash {
							renderSlashPickerRow(ct, sel, e.itemIdx, e.item, picker, onAccept)
							return
						}
						renderAtPickerRow(ct, sel, e.itemIdx, e.item, picker, onAccept)
					}).
						EstimatedRowHeight(36).
						Overscan(4).
						Style(
							s.Width(s.Fill),
							s.MaxHeight(288),
							s.Gap(1),
						)
					ui.Watch(picker.SelectedIndex.Get, func(selIdx, _ int) {
						entries := entriesMemo.Peek()
						for i, e := range entries {
							if !e.isHeading && e.itemIdx == selIdx {
								list.ScrollTo(i, 0)
								return
							}
						}
					})
				})
			})
		})
	})
}

func pickerSlashGroup(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "skill":
		return "Skills"
	case "extension":
		return "Extensions"
	case "prompt":
		return "Prompts"
	default:
		return "Commands"
	}
}

func renderPickerGroupHeading(ct chatTokens, heading string, topSpace bool) {
	topPad := float32(4)
	if topSpace {
		topPad = 8
	}
	display := heading
	switch heading {
	case "Skills":
		display = ct.Tokens.T(i18n.KeyChatPickerSkills)
	case "Extensions":
		display = ct.Tokens.T(i18n.KeyChatPickerExtensions)
	case "Prompts":
		display = ct.Tokens.T(i18n.KeyChatPickerPrompts)
	case "Commands":
		display = ct.Tokens.T(i18n.KeyChatPickerCommands)
	}
	ui.Text(display).Style(
		ct.sansStyle(ct.MicroSize, s.Semibold),
		s.TextColor(ct.MutedInk),
		s.Padding(topPad, 8, 3, 8),
		s.NoWrap(true),
	)
}

func pickerRowAttrs(ct chatTokens, sel *ui.Selector[int], idx int, extra ...s.Attr) []s.Attr {
	base := []s.Attr{
		s.Width(s.Fill),
		s.Radius(ChatRadiusSM),
		s.Cursor(s.CursorPointer),
		s.Dynamic(func() s.Attr {
			if sel.Is(idx) {
				return s.Of(s.Background(ct.ActiveBG), s.TextColor(ct.StrongInk))
			}
			return s.Of(
				s.Background(s.Transparent),
				s.TextColor(ct.StrongInk),
				s.Hover(s.Background(ct.HoverBG)),
			)
		}),
	}
	return append(base, extra...)
}

func pickerOptionRow(
	ct chatTokens, sel *ui.Selector[int], idx int, item PickerItem,
	picker *PickerState, onAccept func(PickerItem), extra ...s.Attr,
) ui.Element {
	row := ui.Row().Role(ui.RoleOption).Label(item.Label).KeepFocus().Style(
		pickerRowAttrs(ct, sel, idx, extra...)...,
	)
	row.OnClick(func() {
		picker.ClearDismissed()
		if onAccept != nil {
			onAccept(item)
		}
		picker.Close()
	})
	return row
}

func renderSlashPickerRow(
	ct chatTokens,
	sel *ui.Selector[int],
	idx int,
	item PickerItem,
	picker *PickerState,
	onAccept func(item PickerItem),
) {
	kind := strings.ToLower(strings.TrimSpace(item.Kind))
	isSkill := kind == "skill"
	badge := ""
	switch kind {
	case "skill":
		badge = ct.Tokens.T(i18n.KeyChatSkill)
	case "extension":
		badge = ct.Tokens.T(i18n.KeyChatExtension)
	case "prompt":
		badge = ct.Tokens.T(i18n.KeyChatPromptTemplate)
	}
	row := pickerOptionRow(ct, sel, idx, item, picker, onAccept, s.Align(s.Start), s.Gap(8), s.Padding(6, 8))
	row.Children(func() {
		if isSkill {
			ui.Box().Style(s.TextColor(ct.MutedInk), s.Margin(2, 0, 0, 0), s.NoShrink(true)).Children(func() {
				icons.Render(icons.Agent, 14)
			})
		}
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(1)).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
				ui.Text(item.Label).Style(
					ct.monoStyle(ct.CodeSize),
					s.FontWeight(s.Medium),
					s.TextColor(ct.StrongInk),
					s.SingleLine(true),
					s.MinWidth(0),
					s.Shrink(1),
				)
				if hint := strings.TrimSpace(item.ArgumentHint); hint != "" {
					ui.Text(hint).Style(
						ct.monoStyle(ct.MicroSize),
						s.TextColor(ct.HintInk),
						s.SingleLine(true),
						s.MinWidth(0),
						s.Shrink(2),
					)
				}
				if badge != "" {
					ui.Spacer()
					ui.Text(badge).Style(
						ct.sansStyle(ct.MicroSize, s.Regular),
						s.TextColor(ct.HintInk),
						s.NoWrap(true),
						s.NoShrink(true),
					)
				}
			})
			if desc := strings.TrimSpace(item.Detail); desc != "" {
				ui.Text(desc).Style(
					ct.sansStyle(ct.CodeSize, s.Regular),
					s.TextColor(ct.MutedInk),
					s.SingleLine(true),
					s.MinWidth(0),
				)
			}
		})
	})
}

func renderAtPickerRow(
	ct chatTokens,
	sel *ui.Selector[int],
	idx int,
	item PickerItem,
	picker *PickerState,
	onAccept func(item PickerItem),
) {
	row := pickerOptionRow(ct, sel, idx, item, picker, onAccept, s.MinHeight(30), s.Align(s.Center), s.Gap(8), s.Padding(5, 8))
	name, dir := splitPickerPath(item.Label)
	if dir == "" && item.Detail != "" && item.Detail != "File" && item.Detail != "Folder" &&
		item.Detail != ct.Tokens.T(i18n.KeyChatFileLabel) && item.Detail != ct.Tokens.T(i18n.KeyChatFolderLabel) {
		dir = item.Detail
	}
	row.Children(func() {
		ui.Box().Style(s.TextColor(ct.MutedInk), s.NoShrink(true)).Children(func() {
			switch item.Kind {
			case "file":
				icons.RenderFileIcon(name, 14)
			case "dir":
				icons.RenderFolderIcon(name, false, 14)
			default:
				icons.Render(pickerIconName(item.Kind), 14)
			}
		})
		spans := []ui.Span{
			{
				Text:  name,
				Style: s.Of(ct.sansStyle(ct.UISize, s.Medium), s.TextColor(ct.StrongInk)),
			},
		}
		if dir != "" {
			spans = append(spans, ui.Span{
				Text:  "  " + dir,
				Style: s.Of(ct.sansStyle(ct.CaptionSize, s.Regular), s.TextColor(ct.MutedInk)),
			})
		}
		ui.Spans(spans).Style(s.Grow(1), s.MinWidth(0), s.SingleLine(true))
	})
}

func splitPickerPath(raw string) (name, dir string) {
	clean := strings.TrimSuffix(strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/"), "/")
	if idx := strings.LastIndexByte(clean, '/'); idx >= 0 {
		return clean[idx+1:], clean[:idx+1]
	}
	return clean, ""
}

func formatAtInsertText(path string) string {
	clean := strings.TrimPrefix(strings.TrimSpace(path), "@")
	if strings.ContainsAny(clean, " \t") {
		return `@"` + clean + `"`
	}
	return "@" + clean
}

// ScanWorkspacePickerItems walks root with bounded depth/entry caps, skipping .git and vendor/build dirs.
func ScanWorkspacePickerItems(root string) []PickerItem {
	cleanRoot := strings.TrimSpace(root)
	if cleanRoot == "" {
		return nil
	}
	const (
		maxDepth   = 8
		maxEntries = 1000
	)
	skipDirs := map[string]bool{
		".git": true, ".work": true, "node_modules": true,
		"third_party": true, "vendor": true, "dist": true, "target": true,
	}
	var items []PickerItem
	_ = filepath.WalkDir(cleanRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == cleanRoot {
			return nil
		}
		name := d.Name()
		if name == ".git" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() && (skipDirs[name] || strings.HasPrefix(name, ".")) {
			return filepath.SkipDir
		}
		rel, relErr := filepath.Rel(cleanRoot, path)
		if relErr != nil || rel == "." {
			return nil
		}
		slashRel := filepath.ToSlash(rel)
		depth := strings.Count(slashRel, "/")
		if depth >= maxDepth {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		kind := "file"
		detail := "File"
		if d.IsDir() {
			kind = "dir"
			detail = "Folder"
		}
		items = append(items, PickerItem{
			ID:         kind + ":" + slashRel,
			Kind:       kind,
			Label:      slashRel,
			Detail:     detail,
			InsertText: formatAtInsertText(slashRel),
		})
		if len(items) >= maxEntries {
			return fs.SkipAll
		}
		return nil
	})
	slices.SortFunc(items, func(a, b PickerItem) int {
		if a.Kind != b.Kind {
			if a.Kind == "file" {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Label, b.Label)
	})
	PreparePickerItems(items)
	return items
}

func pickerIconName(kind string) string {
	switch kind {
	case "dir":
		return icons.Folder
	case "file":
		return icons.FileCode
	case "skill":
		return icons.Agent
	default:
		return icons.Terminal
	}
}
