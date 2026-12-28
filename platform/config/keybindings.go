package config

import (
	"errors"
	"fmt"
	"runtime"
	"sort"
	"strings"
)

const (
	ActionNewTab              = "tab.new"
	ActionCloseTab            = "tab.close"
	ActionUndoCloseTab        = "tab.undo_close"
	ActionNextTab             = "tab.next"
	ActionPrevTab             = "tab.prev"
	ActionSplitH              = "pane.split_horizontal"
	ActionSplitV              = "pane.split_vertical"
	ActionClosePane           = "pane.close"
	ActionFindBar             = "terminal.find"
	ActionCommandPalette      = "app.command_palette"
	ActionRichInput           = "terminal.rich_input"
	ActionSettings            = "app.settings"
	ActionReasoningEffortDown = "chat.reasoning_effort_down"
	ActionReasoningEffortUp   = "chat.reasoning_effort_up"
)

var ErrInvalidChord = errors.New("config: invalid keybinding chord")

// ErrInvalidKeybinding is returned when a keybinding override has an empty action.
var ErrInvalidKeybinding = errors.New("config: invalid keybinding")

type KeybindingConflict struct {
	Chord   string
	When    string
	Actions []string
}

type Keymap struct {
	goos     string
	bindings []Keybinding
}

func DefaultKeybindings() []Keybinding {
	return DefaultKeybindingsForOS(runtime.GOOS)
}

// DefaultKeybindingsForOS returns built-in keybindings ("darwin" uses Cmd; Windows/Linux use Ctrl).
func DefaultKeybindingsForOS(targetOS string) []Keybinding {
	if strings.EqualFold(targetOS, "darwin") {
		return []Keybinding{
			{Action: ActionNewTab, Chord: "Cmd+T"},
			{Action: ActionCloseTab, Chord: "Cmd+W"},
			{Action: ActionUndoCloseTab, Chord: "Cmd+Shift+T"},
			{Action: ActionNextTab, Chord: "Ctrl+Tab"},
			{Action: ActionPrevTab, Chord: "Ctrl+Shift+Tab"},
			{Action: ActionSplitV, Chord: "Cmd+D"},
			{Action: ActionSplitH, Chord: "Cmd+Shift+D"},
			{Action: ActionClosePane, Chord: "Cmd+Shift+W"},
			{Action: ActionFindBar, Chord: "Cmd+F"},
			{Action: ActionCommandPalette, Chord: "Cmd+Shift+P"},
			{Action: ActionRichInput, Chord: "Ctrl+G"},
			{Action: ActionSettings, Chord: "Cmd+,"},
			{Action: ActionReasoningEffortDown, Chord: "Alt+,"},
			{Action: ActionReasoningEffortUp, Chord: "Alt+."},
		}
	}
	return []Keybinding{
		{Action: ActionNewTab, Chord: "Ctrl+Shift+T"},
		{Action: ActionCloseTab, Chord: "Ctrl+Shift+W"},
		{Action: ActionUndoCloseTab, Chord: "Ctrl+Alt+Shift+T"},
		{Action: ActionNextTab, Chord: "Ctrl+Tab"},
		{Action: ActionPrevTab, Chord: "Ctrl+Shift+Tab"},
		{Action: ActionSplitV, Chord: "Ctrl+Shift+D"},
		{Action: ActionSplitH, Chord: "Ctrl+Shift+E"},
		{Action: ActionClosePane, Chord: "Ctrl+Alt+W"},
		{Action: ActionFindBar, Chord: "Ctrl+F"},
		{Action: ActionCommandPalette, Chord: "Ctrl+Shift+P"},
		{Action: ActionRichInput, Chord: "Ctrl+G"},
		{Action: ActionSettings, Chord: "Ctrl+,"},
		{Action: ActionReasoningEffortDown, Chord: "Alt+,"},
		{Action: ActionReasoningEffortUp, Chord: "Alt+."},
	}
}

func NewKeymap(overrides []Keybinding) (*Keymap, error) {
	return NewKeymapForOS(runtime.GOOS, overrides)
}

// NewKeymapForOS merges normalized overrides onto targetOS defaults.
// An empty Chord, "-", or "unbound" unbinds the matching action.
func NewKeymapForOS(targetOS string, overrides []Keybinding) (*Keymap, error) {
	defaults := DefaultKeybindingsForOS(targetOS)
	merged := make([]Keybinding, 0, len(defaults)+len(overrides))
	for _, kb := range defaults {
		norm, err := NormalizeChordForOS(kb.Chord, targetOS)
		if err != nil {
			return nil, fmt.Errorf("default keybinding %q: %w", kb.Action, err)
		}
		kb.Chord = norm
		kb.When = strings.TrimSpace(kb.When)
		merged = append(merged, kb)
	}

	for _, ov := range overrides {
		action := strings.TrimSpace(ov.Action)
		if action == "" {
			return nil, fmt.Errorf("%w: empty action", ErrInvalidKeybinding)
		}
		when := strings.TrimSpace(ov.When)
		rawChord := strings.TrimSpace(ov.Chord)

		if rawChord == "" || rawChord == "-" || strings.EqualFold(rawChord, "unbound") {
			merged = removeMatchingBindings(merged, action, when)
			continue
		}

		normChord, err := NormalizeChordForOS(rawChord, targetOS)
		if err != nil {
			return nil, fmt.Errorf("%w: action %q chord %q: %v",
				ErrInvalidChord, action, ov.Chord, err)
		}

		replaced := false
		for i := range merged {
			if merged[i].Action == action && merged[i].When == when {
				merged[i].Chord = normChord
				replaced = true
				break
			}
		}
		if !replaced {
			merged = append(merged, Keybinding{
				Action: action,
				Chord:  normChord,
				When:   when,
			})
		}
	}

	return &Keymap{
		goos:     targetOS,
		bindings: merged,
	}, nil
}

func (km *Keymap) Bindings() []Keybinding {
	if km == nil {
		return nil
	}
	out := make([]Keybinding, len(km.bindings))
	copy(out, km.bindings)
	return out
}

func (km *Keymap) BindingFor(action string) (Keybinding, bool) {
	if km == nil {
		return Keybinding{}, false
	}
	for _, kb := range km.bindings {
		if kb.Action == action {
			return kb, true
		}
	}
	return Keybinding{}, false
}

// Lookup resolves chord within scope ("when"); scoped matches take precedence over global ("").
func (km *Keymap) Lookup(chord string, when string) (Keybinding, bool) {
	if km == nil {
		return Keybinding{}, false
	}
	norm, err := NormalizeChordForOS(chord, km.goos)
	if err != nil {
		return Keybinding{}, false
	}
	scope := strings.TrimSpace(when)
	if scope != "" {
		for _, kb := range km.bindings {
			if kb.Chord == norm && kb.When == scope {
				return kb, true
			}
		}
	}
	for _, kb := range km.bindings {
		if kb.Chord == norm && kb.When == "" {
			return kb, true
		}
	}
	return Keybinding{}, false
}

// Conflicts returns multi-action (Chord, When) slots sorted by Chord then When.
func (km *Keymap) Conflicts() []KeybindingConflict {
	if km == nil {
		return nil
	}
	type slot struct {
		chord string
		when  string
	}
	bySlot := make(map[slot][]string)
	for _, kb := range km.bindings {
		s := slot{chord: kb.Chord, when: kb.When}
		bySlot[s] = appendUnique(bySlot[s], kb.Action)
	}

	var conflicts []KeybindingConflict
	for s, actions := range bySlot {
		if len(actions) > 1 {
			sort.Strings(actions)
			conflicts = append(conflicts, KeybindingConflict{
				Chord:   s.chord,
				When:    s.when,
				Actions: actions,
			})
		}
	}
	sort.Slice(conflicts, func(i, j int) bool {
		if conflicts[i].Chord != conflicts[j].Chord {
			return conflicts[i].Chord < conflicts[j].Chord
		}
		return conflicts[i].When < conflicts[j].When
	})
	return conflicts
}

func NormalizeChord(raw string) (string, error) {
	return NormalizeChordForOS(raw, runtime.GOOS)
}

// NormalizeChordForOS canonicalizes chords as Ctrl+Cmd+Alt+Shift+<Key>.
// Portable Mod/Primary/Accel maps to Cmd on darwin and Ctrl elsewhere.
func NormalizeChordForOS(raw string, targetOS string) (string, error) {
	tokens, err := splitChordTokens(raw)
	if err != nil {
		return "", err
	}

	var hasCtrl, hasCmd, hasAlt, hasShift bool
	var key string

	for _, tok := range tokens {
		low := strings.ToLower(tok)
		switch low {
		case "ctrl", "control":
			hasCtrl = true
		case "cmd", "command", "meta", "super", "win", "gui":
			hasCmd = true
		case "alt", "option", "opt":
			hasAlt = true
		case "shift":
			hasShift = true
		case "mod", "primary", "accel":
			if strings.EqualFold(targetOS, "darwin") {
				hasCmd = true
			} else {
				hasCtrl = true
			}
		default:
			if key != "" {
				return "", fmt.Errorf("%w: multiple keys in %q", ErrInvalidChord, raw)
			}
			normKey, ok := normalizeKeyToken(tok)
			if !ok {
				return "", fmt.Errorf("%w: unrecognized key %q in %q", ErrInvalidChord, tok, raw)
			}
			key = normKey
		}
	}

	if key == "" {
		return "", fmt.Errorf("%w: missing key in %q", ErrInvalidChord, raw)
	}

	parts := make([]string, 0, 5)
	if hasCtrl {
		parts = append(parts, "Ctrl")
	}
	if hasCmd {
		parts = append(parts, "Cmd")
	}
	if hasAlt {
		parts = append(parts, "Alt")
	}
	if hasShift {
		parts = append(parts, "Shift")
	}
	parts = append(parts, key)
	return strings.Join(parts, "+"), nil
}

func splitChordTokens(raw string) ([]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, fmt.Errorf("%w: empty chord", ErrInvalidChord)
	}
	if trimmed == "+" {
		return []string{"+"}, nil
	}

	var tokens []string
	var cur strings.Builder
	for i := 0; i < len(trimmed); i++ {
		ch := trimmed[i]
		if ch != '+' {
			cur.WriteByte(ch)
			continue
		}
		tok := strings.TrimSpace(cur.String())
		if tok == "" {
			if i == len(trimmed)-1 {
				tokens = append(tokens, "+")
				cur.Reset()
				continue
			}
			return nil, fmt.Errorf("%w: empty token in %q", ErrInvalidChord, raw)
		}
		tokens = append(tokens, tok)
		cur.Reset()
		if i == len(trimmed)-1 {
			return nil, fmt.Errorf("%w: trailing separator in %q", ErrInvalidChord, raw)
		}
	}
	if rem := strings.TrimSpace(cur.String()); rem != "" {
		tokens = append(tokens, rem)
	}
	if len(tokens) == 0 {
		return nil, fmt.Errorf("%w: empty chord", ErrInvalidChord)
	}
	return tokens, nil
}

var namedKeyAliases = map[string]string{
	"comma":        ",",
	"，":            ",",
	"period":       ".",
	"dot":          ".",
	"。":            ".",
	"．":            ".",
	"plus":         "+",
	"minus":        "-",
	"equal":        "=",
	"equals":       "=",
	"slash":        "/",
	"backslash":    `\`,
	"bracketleft":  "[",
	"bracketright": "]",
	"semicolon":    ";",
	"quote":        "'",
	"backquote":    "`",
	"grave":        "`",
	"esc":          "Escape",
	"escape":       "Escape",
	"enter":        "Enter",
	"return":       "Enter",
	"ret":          "Enter",
	"tab":          "Tab",
	"space":        "Space",
	"spacebar":     "Space",
	"backspace":    "Backspace",
	"bs":           "Backspace",
	"delete":       "Delete",
	"del":          "Delete",
	"insert":       "Insert",
	"ins":          "Insert",
	"home":         "Home",
	"end":          "End",
	"pageup":       "PageUp",
	"pgup":         "PageUp",
	"pagedown":     "PageDown",
	"pgdn":         "PageDown",
	"up":           "Up",
	"arrowup":      "Up",
	"down":         "Down",
	"arrowdown":    "Down",
	"left":         "Left",
	"arrowleft":    "Left",
	"right":        "Right",
	"arrowright":   "Right",
}

func normalizeKeyToken(tok string) (string, bool) {
	if len(tok) == 1 {
		b := tok[0]
		if b >= 'a' && b <= 'z' {
			return string(b - ('a' - 'A')), true
		}
		if (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') {
			return tok, true
		}
		switch b {
		case ',', '.', '+', '-', '=', '/', '\\', '[', ']', ';', '\'', '`':
			return tok, true
		default:
			return "", false
		}
	}
	low := strings.ToLower(tok)
	if mapped, ok := namedKeyAliases[low]; ok {
		return mapped, true
	}
	if len(low) >= 2 && low[0] == 'f' {
		numStr := low[1:]
		n := 0
		valid := true
		for i := 0; i < len(numStr); i++ {
			if numStr[i] < '0' || numStr[i] > '9' {
				valid = false
				break
			}
			n = n*10 + int(numStr[i]-'0')
		}
		if valid && n >= 1 && n <= 24 {
			return fmt.Sprintf("F%d", n), true
		}
	}
	return "", false
}

func removeMatchingBindings(list []Keybinding, action, when string) []Keybinding {
	out := make([]Keybinding, 0, len(list))
	for _, kb := range list {
		if kb.Action == action && (when == "" || kb.When == when) {
			continue
		}
		out = append(out, kb)
	}
	return out
}

func appendUnique(list []string, item string) []string {
	for _, existing := range list {
		if existing == item {
			return list
		}
	}
	return append(list, item)
}
