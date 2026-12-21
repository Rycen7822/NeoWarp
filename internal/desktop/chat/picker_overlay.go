package chat

import (
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// PickerMode distinguishes @ file/dir mention pickers from / command/skill pickers.
type PickerMode uint8

const (
	PickerNone PickerMode = iota
	PickerAt
	PickerSlash

	MaxAtPickerResults    = 20
	MaxSlashPickerResults = 50
)

// PickerItem is one selectable completion entry in the @ or / overlay.
type PickerItem struct {
	ID         string
	Kind       string
	Label      string
	Detail     string
	InsertText string
}

// PickerState owns reactive state for the non-focus-stealing @ / overlay.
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

// Close hides the picker overlay and resets its selection index.
func (p *PickerState) Close() {
	if p == nil {
		return
	}
	p.Open.Set(false)
	p.Mode.Set(PickerNone)
	p.Query.Set("")
	p.SelectedIndex.Set(0)
}

// Dismiss hides the picker overlay and suppresses reopening for the current trigger token.
func (p *PickerState) Dismiss() {
	if p == nil {
		return
	}
	if mode := p.Mode.Peek(); mode != PickerNone {
		p.dismissedKey = pickerTriggerKey(mode, p.TriggerStart.Peek())
	}
	p.Close()
}

// ClearDismissed resets any Escape-dismissed token suppression.
func (p *PickerState) ClearDismissed() {
	if p != nil {
		p.dismissedKey = ""
	}
}

// DetectPickerTrigger inspects text before caretRune and returns the active
// @ or / trigger token if present.
func DetectPickerTrigger(text string, caretRune int) (PickerMode, int, string, bool) {
	runes := []rune(text)
	caretRune = min(max(caretRune, 0), len(runes))
	for i := caretRune - 1; i >= 0; i-- {
		r := runes[i]
		if unicode.IsSpace(r) {
			break
		}
		if r == '@' && (i == 0 || isMentionBoundary(runes[i-1])) {
			return PickerAt, i, string(runes[i+1 : caretRune]), true
		}
		if r == '/' && (i == 0 || runes[i-1] == '\n') {
			return PickerSlash, i, string(runes[i+1 : caretRune]), true
		}
	}
	return PickerNone, 0, "", false
}

// FilterPickerItems performs case-insensitive prefix/substring matching and
// caps results to 20 (@) or 50 (/).
func FilterPickerItems(mode PickerMode, query string, candidates []PickerItem) []PickerItem {
	limit := MaxAtPickerResults
	if mode == PickerSlash {
		limit = MaxSlashPickerResults
	}
	q := strings.ToLower(strings.TrimSpace(query))
	var prefixHits, subHits []PickerItem
	for _, it := range candidates {
		lbl := strings.ToLower(it.Label)
		det := strings.ToLower(it.Detail)
		if q == "" {
			prefixHits = append(prefixHits, it)
			continue
		}
		if strings.HasPrefix(lbl, q) || strings.HasPrefix(strings.TrimPrefix(lbl, "/"), q) {
			prefixHits = append(prefixHits, it)
		} else if strings.Contains(lbl, q) || strings.Contains(det, q) {
			subHits = append(subHits, it)
		}
	}
	out := append(prefixHits, subHits...)
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// SyncPickerFromText updates picker state based on draft text, caret position,
// and an optional candidate provider.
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
		if picker.Open.Peek() {
			picker.Close()
		}
		return
	}
	key := pickerTriggerKey(mode, start)
	if picker.dismissedKey == key {
		if picker.Open.Peek() {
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

// RenderPickerOverlay attaches a non-focus-stealing @ / completion overlay
// directly above composerBox using ui.AttachTo and ui.NewSelector.
func RenderPickerOverlay(
	t kit.Tokens,
	composerBox ui.Element,
	picker *PickerState,
	onAccept func(item PickerItem),
) {
	if picker == nil {
		return
	}
	ct := resolveChatTokens(t, DefaultFontScale)
	sel := ui.NewSelector[int](picker.SelectedIndex)

	ui.Show(picker.Open, func() {
		ui.AttachTo(composerBox, ui.Placement{
			Side:       ui.SideTop,
			Align:      s.Start,
			Offset:     4,
			MatchWidth: true,
		}, func(panel ui.Element) {
			panel.Role(ui.RoleListBox).Label("Composer suggestions").KeepFocus().
				OnPressOutside(func() { picker.Close() }).
				Style(append(ct.popoverCardStyle(0, 0), s.Padding(4))...)
			ui.Column().Style(
				s.Width(s.Fill),
				s.MaxHeight(288),
				s.Overflow(s.Scroll),
				s.Gap(1),
			).Children(func() {
				ui.Dynamic(func() {
					mode := picker.Mode.Get()
					items := picker.Items.Get()
					if len(items) == 0 {
						emptyMsg := t.T(i18n.KeyChatNoResults)
						if mode == PickerAt {
							emptyMsg = t.T(i18n.KeyChatNoMatchingFiles)
						}
						ui.Text(emptyMsg).Style(
							ct.sansStyle(ct.CaptionSize, s.Regular),
							s.TextColor(ct.MutedInk),
							s.Padding(8, 10),
						)
						return
					}
					lastGroup := ""
					for i, it := range items {
						idx := i
						item := it
						if mode == PickerSlash {
							grp := pickerSlashGroup(item.Kind)
							if grp != lastGroup {
								lastGroup = grp
								renderPickerGroupHeading(ct, grp, idx > 0)
							}
							renderSlashPickerRow(ct, sel, idx, item, picker, onAccept)
							continue
						}
						renderAtPickerRow(ct, sel, idx, item, picker, onAccept)
					}
				})
			})
		})
	})
}

func pickerSlashGroup(kind string) string {
	if strings.EqualFold(strings.TrimSpace(kind), "skill") {
		return "Skills"
	}
	return "Commands"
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
	ui.Watch(func() bool { return sel.Is(idx) }, func(selected, _ bool) {
		if selected {
			row.ScrollIntoView(ui.ScrollIntoViewOptions{NearestContainer: true})
		}
	})
	row.OnClick(func() {
		picker.ClearDismissed()
		picker.Close()
		if onAccept != nil {
			onAccept(item)
		}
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
	isSkill := strings.EqualFold(strings.TrimSpace(item.Kind), "skill")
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
				if isSkill {
					ui.Spacer()
					ui.Text(ct.Tokens.T(i18n.KeyChatSkill)).Style(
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
			icons.Render(pickerIconName(item.Kind), 14)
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

// ScanWorkspacePickerItems walks root with bounded depth and entry caps to
// produce @ file and folder completion entries, skipping VCS metadata (.git
// directories and worktree .git files) and vendor/build directories.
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
