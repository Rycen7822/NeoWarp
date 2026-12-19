package chat

import (
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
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

// DetectPickerTrigger inspects text before caretRune and returns the active
// @ or / trigger token if present.
func DetectPickerTrigger(text string, caretRune int) (PickerMode, int, string, bool) {
	runes := []rune(text)
	caretRune = min(max(caretRune, 0), len(runes))
	start := caretRune
	for start > 0 && !unicode.IsSpace(runes[start-1]) {
		start--
	}
	if start >= caretRune {
		return PickerNone, 0, "", false
	}
	switch runes[start] {
	case '@':
		return PickerAt, start, string(runes[start+1 : caretRune]), true
	case '/':
		if start == 0 || runes[start-1] == '\n' {
			return PickerSlash, start, string(runes[start+1 : caretRune]), true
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
		if picker.Open.Peek() {
			picker.Close()
		}
		return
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
	picker.Open.Set(len(items) > 0)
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
	items := p.Items.Peek()
	if len(items) == 0 {
		p.Close()
		return ComposerKeyResult{}, false
	}
	switch key {
	case ui.KeyEscape:
		p.Close()
		return ComposerKeyResult{Action: ComposerKeyHandled}, true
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
	p := t.Palette
	sel := ui.NewSelector[int](picker.SelectedIndex)

	ui.Show(picker.Open, func() {
		ui.AttachTo(composerBox, ui.Placement{
			Side:       ui.SideTop,
			Align:      s.Start,
			Offset:     6,
			MatchWidth: true,
		}, func(panel ui.Element) {
			panel.Role(ui.RoleListBox).Label("Composer suggestions").KeepFocus().
				OnPressOutside(func() { picker.Close() }).
				Style(chatPopoverAttrs(t, 6, 4)...)
			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Padding(2, 6, 6, 6),
				s.BorderWidth(0, 0, float32(t.Ruler.PanelSeparatorWidth), 0),
				s.BorderColor(kit.Color(p.Outline)),
			).Children(func() {
				ui.Dynamic(func() {
					if picker.Mode.Get() == PickerAt {
						kit.MicroLabel(t, "Files & folders")
						return
					}
					kit.MicroLabel(t, "Commands & skills")
				})
				ui.Spacer()
				ui.Row().Style(s.Align(s.Center), s.Gap(4)).Children(func() {
					pickerKeycap(t, "\u2191\u2193")
					pickerKeycap(t, "Tab")
					pickerKeycap(t, "Esc")
				})
			})
			ui.Column().Style(s.Width(s.Fill), s.MaxHeight(220), s.Overflow(s.Scroll), s.Gap(2)).Children(func() {
				ui.Dynamic(func() {
					items := picker.Items.Get()
					for i, it := range items {
						idx := i
						item := it
						row := ui.Row().Role(ui.RoleOption).Label(item.Label).KeepFocus().Style(
							s.Width(s.Fill),
							s.MinHeight(kit.ControlHeight),
							s.Align(s.Center),
							s.Gap(8),
							s.Padding(7, 10),
							s.Radius(kit.RadiusSM),
							s.Cursor(s.CursorPointer),
							s.Dynamic(func() s.Attr {
								if sel.Is(idx) {
									return s.Of(
										s.Background(kit.Color(p.Surface2)),
										s.TextColor(kit.Color(p.TextMain)),
									)
								}
								return s.Of(
									s.Background(s.Transparent),
									s.TextColor(kit.Color(p.TextMain)),
									s.Hover(s.Background(kit.Color(p.Surface2))),
								)
							}),
						)
						row.OnClick(func() {
							picker.Close()
							if onAccept != nil {
								onAccept(item)
							}
						})
						row.Children(func() {
							ui.Box().Style(
								s.Width(2),
								s.Height(16),
								s.NoShrink(true),
								s.Dynamic(func() s.Attr {
									if sel.Is(idx) {
										return s.Background(kit.AccentFill(p))
									}
									return s.Background(s.Transparent)
								}),
							)
							ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
								icons.Render(pickerIconName(item.Kind), 15)
							})
							ui.Text(item.Label).Style(
								kit.ApplyUIFont(t.UIFont),
								s.FontSize(kit.CompactFontSize(t.UIFont)),
								s.FontWeight(s.Medium),
								s.TextColor(kit.Color(p.TextMain)),
								s.SingleLine(true),
								s.MinWidth(0),
								s.Shrink(1),
							)
							if item.Detail != "" {
								ui.Spacer()
								compactText(t, item.Detail, kit.Color(p.TextSub), s.SingleLine(true), s.NoShrink(true))
							}
						})
					}
				})
			})
		})
	})
}

func pickerKeycap(t kit.Tokens, label string) {
	p := t.Palette
	ui.Box().Style(
		s.Align(s.Center),
		s.Justify(s.Center),
		s.MinHeight(22),
		s.Padding(2, 6),
		s.Radius(kit.RadiusXS),
		s.Background(kit.Color(p.Surface2)),
		s.BorderWidth(1),
		s.BorderColor(kit.Color(p.Outline)),
		s.NoShrink(true),
	).Children(func() {
		ui.Text(label).Style(
			kit.MonoMicroAttrs(t, label),
			s.TextColor(kit.Color(p.TextSub)),
			s.NoWrap(true),
		)
	})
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
		maxDepth   = 3
		maxEntries = 240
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
			InsertText: "@" + slashRel,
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
