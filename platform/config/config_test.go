package config

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestDefaultSettingsInvariants(t *testing.T) {
	if SchemaVersion != 1 {
		t.Fatalf("expected SchemaVersion constant == 1, got %d", SchemaVersion)
	}
	s := DefaultSettings()
	if s.SchemaVersion != SchemaVersion {
		t.Fatalf("expected DefaultSettings().SchemaVersion == %d, got %d", SchemaVersion, s.SchemaVersion)
	}
	if s.Theme.ID != "windows_terminal_campbell" {
		t.Fatalf("expected Campbell default theme, got %q", s.Theme.ID)
	}
	if !s.Locale.Valid() || s.Locale != LocaleEN {
		t.Fatalf("expected default locale %q, got %q", LocaleEN, s.Locale)
	}
	if s.UIFont == s.TerminalFont {
		t.Fatalf("UIFont and TerminalFont must remain independent: %+v", s.UIFont)
	}
	if s.UIFont.Family != "" || s.UIFont.Size != DefaultUIFontSize {
		t.Fatalf("unexpected default UIFont: %+v", s.UIFont)
	}
	wantTermSize := DefaultTerminalFontSizeUnix
	if runtime.GOOS == "windows" {
		wantTermSize = DefaultTerminalFontSizeWindows
	}
	if s.TerminalFont.Family != "Hack" || s.TerminalFont.Size != wantTermSize ||
		s.TerminalFont.LineHeight != 1.2 {
		t.Fatalf("unexpected default TerminalFont: %+v", s.TerminalFont)
	}
	if s.Layout.Width != 1280 || s.Layout.Height != 800 || s.Layout.SidebarWidth != DefaultSidebarWidth {
		t.Fatalf("unexpected default WindowLayout: %+v", s.Layout)
	}
}

func TestSettingsJSONRoundTripAndLocales(t *testing.T) {
	if !LocaleEN.Valid() || !LocaleZhCN.Valid() || Locale("fr").Valid() {
		t.Fatal("Locale.Valid must accept en and zh-CN only")
	}

	orig := DefaultSettings()
	orig.Locale = LocaleZhCN
	orig.Keybindings = []Keybinding{
		{Action: "terminal.find", Chord: "Ctrl+F", When: "terminalFocus"},
	}
	orig.Layout.Tabs = []TabLayout{
		{Title: "Ubuntu", Host: "wsl", WSLDistro: "Ubuntu-24.04-F", Shell: "zsh", CWD: "/home/dev"},
	}

	raw, err := json.Marshal(orig)
	if err != nil {
		t.Fatalf("marshal Settings: %v", err)
	}
	var decoded Settings
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal Settings: %v", err)
	}
	if decoded.SchemaVersion != orig.SchemaVersion || decoded.Locale != orig.Locale ||
		decoded.Theme != orig.Theme || decoded.UIFont != orig.UIFont ||
		decoded.TerminalFont != orig.TerminalFont || len(decoded.Keybindings) != 1 ||
		len(decoded.Layout.Tabs) != 1 || decoded.Layout.Tabs[0] != orig.Layout.Tabs[0] {
		t.Fatalf("Settings JSON round-trip mismatch:\n got: %+v\nwant: %+v", decoded, orig)
	}
}

func TestResolveDataDirOverrideAndIsolation(t *testing.T) {
	customDir := filepath.Join(t.TempDir(), "custom-ade-data")
	t.Setenv(EnvDataDir, customDir)

	got, err := ResolveDataDir()
	if err != nil {
		t.Fatalf("ResolveDataDir with override: %v", err)
	}
	if got != filepath.Clean(customDir) {
		t.Fatalf("expected override %q, got %q", customDir, got)
	}

	t.Setenv(EnvDataDir, "")
	defaultDir, err := ResolveDataDir()
	if err != nil {
		t.Fatalf("ResolveDataDir default: %v", err)
	}
	if filepath.Base(defaultDir) != DefaultDataDirName {
		t.Fatalf("expected default data dir basename %q, got %q", DefaultDataDirName, defaultDir)
	}
	slash := strings.ToLower(filepath.ToSlash(defaultDir))
	if strings.Contains(slash, "/neowarp/neowarp") {
		t.Fatalf("data dir %q must remain isolated from legacy Rust 0.2.x directory", defaultDir)
	}
}

func TestFileStoreAtomicWriteReloadAndSeparation(t *testing.T) {
	dir := t.TempDir()
	store, err := NewFileStore(dir)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	ctx := context.Background()

	initial, err := store.Load(ctx)
	if err != nil {
		t.Fatalf("Load fresh install: %v", err)
	}
	if !reflect.DeepEqual(initial, DefaultSettings()) {
		t.Fatalf("fresh Load mismatch:\n got: %+v\nwant: %+v", initial, DefaultSettings())
	}

	want := DefaultSettings()
	want.Locale = LocaleZhCN
	want.Theme = ThemeRef{ID: "dark", CustomPath: "/themes/custom.json"}
	want.UIFont = FontSpec{Family: "Segoe UI", Size: 13, Weight: 500}
	want.TerminalFont = FontSpec{Family: "JetBrains Mono", Size: 15, Weight: 400, LineHeight: 1.3}
	want.Keybindings = []Keybinding{
		{Action: ActionFindBar, Chord: "Ctrl+F", When: "terminalFocus"},
		{Action: ActionSettings, Chord: "Ctrl+,"},
	}
	want.Layout = WindowLayout{
		X:            80,
		Y:            40,
		Width:        1440,
		Height:       900,
		Maximized:    true,
		SidebarOpen:  true,
		SidebarWidth: 360,
		ActiveTab:    1,
		Tabs: []TabLayout{
			{Title: "Local", Host: "local", Shell: "pwsh", CWD: `D:\dev\NeoWarp-go`},
			{Title: "Ubuntu", Host: "wsl", WSLDistro: "Ubuntu-24.04", Shell: "zsh", CWD: "/home/dev"},
		},
	}

	if err := store.Save(ctx, want); err != nil {
		t.Fatalf("Save: %v", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".tmp-") {
			t.Fatalf("unexpected leftover temp file: %s", entry.Name())
		}
	}

	rawSettings, err := os.ReadFile(store.Path())
	if err != nil {
		t.Fatalf("read settings.json: %v", err)
	}
	var settingsMap map[string]any
	if err := json.Unmarshal(rawSettings, &settingsMap); err != nil {
		t.Fatalf("unmarshal settings.json: %v", err)
	}
	if _, hasLayout := settingsMap["layout"]; hasLayout {
		t.Fatal("settings.json should store settings separately from layout.json")
	}

	rawLayout, err := os.ReadFile(store.LayoutPath())
	if err != nil {
		t.Fatalf("read layout.json: %v", err)
	}
	var layoutMap map[string]any
	if err := json.Unmarshal(rawLayout, &layoutMap); err != nil {
		t.Fatalf("unmarshal layout.json: %v", err)
	}
	if layoutMap["schema_version"] != float64(SchemaVersion) {
		t.Fatalf("expected layout.json schema_version=%d, got %v", SchemaVersion, layoutMap["schema_version"])
	}

	got, err := store.Load(ctx)
	if err != nil {
		t.Fatalf("Load after Save: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("reload mismatch:\n got: %+v\nwant: %+v", got, want)
	}

	beforeSettingsBytes := append([]byte(nil), rawSettings...)
	updatedLayout := want.Layout
	updatedLayout.Width = 1600
	updatedLayout.SidebarOpen = false
	if err := store.SaveLayout(ctx, updatedLayout); err != nil {
		t.Fatalf("SaveLayout: %v", err)
	}
	afterSettingsBytes, err := os.ReadFile(store.Path())
	if err != nil {
		t.Fatalf("reread settings.json: %v", err)
	}
	if string(afterSettingsBytes) != string(beforeSettingsBytes) {
		t.Fatal("SaveLayout unexpectedly modified settings.json")
	}
	loadedLayout, err := store.LoadLayout(ctx)
	if err != nil {
		t.Fatalf("LoadLayout: %v", err)
	}
	if loadedLayout.Width != 1600 || loadedLayout.SidebarOpen {
		t.Fatalf("unexpected updated layout: %+v", loadedLayout)
	}
}

func TestFileStoreRejectsFutureAndInvalidSchemaVersion(t *testing.T) {
	ctx := context.Background()

	t.Run("future settings schema version preserved untouched", func(t *testing.T) {
		dir := t.TempDir()
		store, err := NewFileStore(dir)
		if err != nil {
			t.Fatalf("NewFileStore: %v", err)
		}
		futureJSON := []byte("{\n  \"schema_version\": 99,\n  \"locale\": \"en\"\n}\n")
		if err := os.WriteFile(store.Path(), futureJSON, 0o600); err != nil {
			t.Fatalf("write future settings: %v", err)
		}

		_, err = store.Load(ctx)
		if !errors.Is(err, ErrUnsupportedSchemaVersion) {
			t.Fatalf("expected ErrUnsupportedSchemaVersion, got %v", err)
		}

		stillThere, readErr := os.ReadFile(store.Path())
		if readErr != nil {
			t.Fatalf("future settings file was removed or moved: %v", readErr)
		}
		if string(stillThere) != string(futureJSON) {
			t.Fatal("future settings file contents were modified")
		}
		entries, _ := os.ReadDir(dir)
		for _, entry := range entries {
			if strings.Contains(entry.Name(), ".corrupt.") {
				t.Fatalf("future schema file must not be marked corrupt: %s", entry.Name())
			}
		}
	})

	t.Run("future layout schema version rejected cleanly", func(t *testing.T) {
		dir := t.TempDir()
		store, err := NewFileStore(dir)
		if err != nil {
			t.Fatalf("NewFileStore: %v", err)
		}
		if err := os.WriteFile(store.LayoutPath(), []byte(`{"schema_version": 2, "width": 1280}`), 0o600); err != nil {
			t.Fatalf("write future layout: %v", err)
		}
		if _, err := store.Load(ctx); !errors.Is(err, ErrUnsupportedSchemaVersion) {
			t.Fatalf("expected ErrUnsupportedSchemaVersion for layout, got %v", err)
		}
	})

	t.Run("missing or zero schema version rejected", func(t *testing.T) {
		dir := t.TempDir()
		store, err := NewFileStore(dir)
		if err != nil {
			t.Fatalf("NewFileStore: %v", err)
		}
		if err := os.WriteFile(store.Path(), []byte(`{"locale":"en"}`), 0o600); err != nil {
			t.Fatalf("write missing version: %v", err)
		}
		if _, err := store.Load(ctx); !errors.Is(err, ErrUnsupportedSchemaVersion) {
			t.Fatalf("expected ErrUnsupportedSchemaVersion for missing version, got %v", err)
		}
	})

	t.Run("Save rejects unsupported future schema version and invalid locale", func(t *testing.T) {
		store, err := NewFileStore(t.TempDir())
		if err != nil {
			t.Fatalf("NewFileStore: %v", err)
		}
		badVer := DefaultSettings()
		badVer.SchemaVersion = SchemaVersion + 1
		if err := store.Save(ctx, badVer); !errors.Is(err, ErrUnsupportedSchemaVersion) {
			t.Fatalf("expected ErrUnsupportedSchemaVersion on Save, got %v", err)
		}

		badLoc := DefaultSettings()
		badLoc.Locale = Locale("fr-FR")
		if err := store.Save(ctx, badLoc); !errors.Is(err, ErrInvalidSettings) {
			t.Fatalf("expected ErrInvalidSettings for invalid locale on Save, got %v", err)
		}
	})
}

func TestFileStorePreservesCorruptFilesAsBackup(t *testing.T) {
	dir := t.TempDir()
	store, err := NewFileStore(dir)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	fixedNow := time.Date(2026, 12, 12, 5, 30, 0, 0, time.UTC)
	store.now = func() time.Time { return fixedNow }

	corruptBody := []byte(`{"schema_version": 1, "locale": "en", broken`)
	if err := os.WriteFile(store.Path(), corruptBody, 0o600); err != nil {
		t.Fatalf("write corrupt settings: %v", err)
	}

	got, err := store.Load(context.Background())
	if !errors.Is(err, ErrCorruptFile) {
		t.Fatalf("expected ErrCorruptFile, got %v", err)
	}
	var ce *CorruptFileError
	if !errors.As(err, &ce) {
		t.Fatalf("expected *CorruptFileError, got %T", err)
	}
	if !strings.Contains(filepath.Base(ce.BackupPath), "settings.json.corrupt.20261212T053000Z") {
		t.Fatalf("unexpected corrupt backup path: %s", ce.BackupPath)
	}

	backedUp, readErr := os.ReadFile(ce.BackupPath)
	if readErr != nil {
		t.Fatalf("read corrupt backup: %v", readErr)
	}
	if string(backedUp) != string(corruptBody) {
		t.Fatalf("backup content mismatch: got %q, want %q", string(backedUp), string(corruptBody))
	}

	if got.SchemaVersion != SchemaVersion || got.Theme.ID != DefaultThemeID {
		t.Fatalf("expected valid defaults on corrupt fallback, got %+v", got)
	}

	if err := store.Save(context.Background(), got); err != nil {
		t.Fatalf("Save clean settings: %v", err)
	}
	corruptLayout := []byte("null")
	if err := os.WriteFile(store.LayoutPath(), corruptLayout, 0o600); err != nil {
		t.Fatalf("write corrupt layout: %v", err)
	}
	_, err = store.Load(context.Background())
	if !errors.Is(err, ErrCorruptFile) {
		t.Fatalf("expected ErrCorruptFile for corrupt layout.json, got %v", err)
	}
	var lce *CorruptFileError
	if !errors.As(err, &lce) || !strings.Contains(filepath.Base(lce.BackupPath), "layout.json.corrupt.") {
		t.Fatalf("unexpected layout corrupt backup error: %v", err)
	}
}

func TestKeymapDefaultsCrossPlatformAndNoConflicts(t *testing.T) {
	platforms := []struct {
		goos        string
		wantFind    string
		wantPalette string
		wantRich    string
		wantSetting string
		wantNewTab  string
		wantClose   string
		wantUndo    string
		wantSplitV  string
		wantSplitH  string
	}{
		{
			goos:        "windows",
			wantFind:    "Ctrl+F",
			wantPalette: "Ctrl+Shift+P",
			wantRich:    "Ctrl+G",
			wantSetting: "Ctrl+,",
			wantNewTab:  "Ctrl+Shift+T",
			wantClose:   "Ctrl+Shift+W",
			wantUndo:    "Ctrl+Alt+Shift+T",
			wantSplitV:  "Ctrl+Shift+D",
			wantSplitH:  "Ctrl+Shift+E",
		},
		{
			goos:        "linux",
			wantFind:    "Ctrl+F",
			wantPalette: "Ctrl+Shift+P",
			wantRich:    "Ctrl+G",
			wantSetting: "Ctrl+,",
			wantNewTab:  "Ctrl+Shift+T",
			wantClose:   "Ctrl+Shift+W",
			wantUndo:    "Ctrl+Alt+Shift+T",
			wantSplitV:  "Ctrl+Shift+D",
			wantSplitH:  "Ctrl+Shift+E",
		},
		{
			goos:        "darwin",
			wantFind:    "Cmd+F",
			wantPalette: "Cmd+Shift+P",
			wantRich:    "Ctrl+G",
			wantSetting: "Cmd+,",
			wantNewTab:  "Cmd+T",
			wantClose:   "Cmd+W",
			wantUndo:    "Cmd+Shift+T",
			wantSplitV:  "Cmd+D",
			wantSplitH:  "Cmd+Shift+D",
		},
	}

	for _, tc := range platforms {
		t.Run(tc.goos, func(t *testing.T) {
			km, err := NewKeymapForOS(tc.goos, nil)
			if err != nil {
				t.Fatalf("NewKeymapForOS(%s): %v", tc.goos, err)
			}
			if conflicts := km.Conflicts(); len(conflicts) != 0 {
				t.Fatalf("default keymap for %s has conflicts: %+v", tc.goos, conflicts)
			}

			checks := map[string]string{
				ActionFindBar:             tc.wantFind,
				ActionCommandPalette:      tc.wantPalette,
				ActionRichInput:           tc.wantRich,
				ActionSettings:            tc.wantSetting,
				ActionReasoningEffortDown: "Alt+,",
				ActionReasoningEffortUp:   "Alt+.",
				ActionNewTab:              tc.wantNewTab,
				ActionCloseTab:            tc.wantClose,
				ActionUndoCloseTab:        tc.wantUndo,
				ActionSplitV:              tc.wantSplitV,
				ActionSplitH:              tc.wantSplitH,
			}
			for action, wantChord := range checks {
				kb, ok := km.BindingFor(action)
				if !ok {
					t.Fatalf("missing default binding for %s", action)
				}
				if kb.Chord != wantChord {
					t.Fatalf("%s on %s: got %q, want %q", action, tc.goos, kb.Chord, wantChord)
				}
				looked, ok := km.Lookup(wantChord, "")
				if !ok || looked.Action != action {
					t.Fatalf("Lookup(%q) on %s = (%+v, %v), want %s", wantChord, tc.goos, looked, ok, action)
				}
			}
		})
	}
}

func TestNormalizeChordAndOverridesAndConflicts(t *testing.T) {
	cases := []struct {
		raw  string
		goos string
		want string
	}{
		{"shift+ctrl+p", "windows", "Ctrl+Shift+P"},
		{"  Control + Option + Shift + t ", "linux", "Ctrl+Alt+Shift+T"},
		{"command+comma", "darwin", "Cmd+,"},
		{"Mod+f", "darwin", "Cmd+F"},
		{"Mod+f", "windows", "Ctrl+F"},
		{"ctrl++", "windows", "Ctrl++"},
		{"ctrl+plus", "windows", "Ctrl++"},
		{"shift+esc", "linux", "Shift+Escape"},
		{"alt+f12", "windows", "Alt+F12"},
		{"alt+，", "windows", "Alt+,"},
		{"alt+。", "windows", "Alt+."},
	}
	for _, tc := range cases {
		got, err := NormalizeChordForOS(tc.raw, tc.goos)
		if err != nil {
			t.Fatalf("NormalizeChordForOS(%q, %q) unexpected error: %v", tc.raw, tc.goos, err)
		}
		if got != tc.want {
			t.Fatalf("NormalizeChordForOS(%q, %q) = %q, want %q", tc.raw, tc.goos, got, tc.want)
		}
	}

	invalid := []string{"", "   ", "Ctrl+Shift", "Ctrl+", "Ctrl+A+B", "Ctrl+UnknownKey", "++"}
	for _, raw := range invalid {
		if _, err := NormalizeChordForOS(raw, "windows"); !errors.Is(err, ErrInvalidChord) {
			t.Fatalf("NormalizeChordForOS(%q): expected ErrInvalidChord, got %v", raw, err)
		}
	}

	overrides := []Keybinding{
		{Action: ActionNewTab, Chord: "ctrl+f"},
		{Action: ActionCloseTab, Chord: "unbound"},
		{Action: "editor.find", Chord: "ctrl+f", When: "editorFocus"},
		{Action: "custom.export", Chord: "shift+alt+ctrl+x", When: ""},
	}
	km, err := NewKeymapForOS("windows", overrides)
	if err != nil {
		t.Fatalf("NewKeymapForOS with overrides: %v", err)
	}

	if _, ok := km.BindingFor(ActionCloseTab); ok {
		t.Fatal("expected ActionCloseTab to be unbound")
	}
	if kb, ok := km.BindingFor("custom.export"); !ok || kb.Chord != "Ctrl+Alt+Shift+X" {
		t.Fatalf("unexpected custom.export binding: %+v (%v)", kb, ok)
	}

	if kb, ok := km.Lookup("CTRL+F", "editorFocus"); !ok || kb.Action != "editor.find" {
		t.Fatalf("expected scoped Lookup to resolve editor.find, got (%+v, %v)", kb, ok)
	}

	conflicts := km.Conflicts()
	if len(conflicts) != 1 {
		t.Fatalf("expected exactly 1 conflict, got %+v", conflicts)
	}
	wantConflict := KeybindingConflict{
		Chord:   "Ctrl+F",
		When:    "",
		Actions: []string{ActionNewTab, ActionFindBar},
	}
	if !reflect.DeepEqual(conflicts[0], wantConflict) {
		t.Fatalf("conflict mismatch:\n got: %+v\nwant: %+v", conflicts[0], wantConflict)
	}
}

func TestExtendedSettingsRoundTripAndClamping(t *testing.T) {
	store, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	ctx := context.Background()
	st := DefaultSettings()
	st.LightTheme = ThemeRef{ID: "light"}
	st.DarkTheme = ThemeRef{ID: "dark"}
	st.OpenWindowsAtCustomSize = true
	st.CustomWindowCols = 140
	st.CustomWindowRows = 45
	st.UIZoom = 150
	st.InputPosition = InputPositionTop
	st.DimInactivePanes = BoolPtr(false)
	st.FocusFollowsMouse = true
	st.MinimumContrast = 4.5
	st.CursorType = CursorBar
	st.CursorBlink = BoolPtr(false)
	st.ShowTabIndicators = BoolPtr(false)
	st.TabClosePosition = TabCloseLeft
	st.NewTabPlacement = NewTabAfterCurrent
	st.TerminalPadding = IntPtr(12)
	st.OpenFilesExternally = true
	st.EditorLineNumbers = LineNumbersRelative
	st.PreviewWordWrap = true
	st.ReviewWordWrap = true
	st.ReviewDiffLayout = DiffLayoutSplit
	st.AutoCollapseDiffLines = IntPtr(0)
	st.RestoreSessionOnStartup = BoolPtr(false)
	st.ScrollMultiplier = 5.5
	st.ScrollbackMiB = 8
	st.StartupShell = "pwsh"
	st.WorkingDirMode = WorkingDirHome
	st.UndoCloseEnabled = BoolPtr(false)
	st.UndoCloseMax = 35
	st.OptionAsAlt = true
	st.MiddleClickPaste = BoolPtr(false)
	st.RightClickAction = RightClickCopyOrPaste
	st.CopyOnSelect = BoolPtr(false)
	st.ClipboardPolicy = ClipboardDeny
	st.ShowExitMessage = true
	st.SecretRedactionEnabled = BoolPtr(false)
	st.CustomSecretPatterns = []SecretPattern{{Name: "Custom", Pattern: `MY_TOK_[0-9]+`}}

	if err := store.Save(ctx, st); err != nil {
		t.Fatalf("Save: %v", err)
	}
	got, err := store.Load(ctx)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.EffectiveUIZoom() != 150 || got.InputPosition != InputPositionTop || got.DimInactivePanesEnabled() ||
		!got.FocusFollowsMouse || got.MinimumContrast != 4.5 ||
		got.EffectiveCursorType() != CursorBar || got.CursorBlinkEnabled() ||
		got.ShowTabIndicatorsEnabled() || got.EffectiveTabClosePosition() != TabCloseLeft ||
		got.EffectiveNewTabPlacement() != NewTabAfterCurrent || got.EffectiveTerminalPadding() != 12 ||
		!got.OpenFilesExternally || got.EffectiveEditorLineNumbers() != LineNumbersRelative ||
		!got.PreviewWordWrap || !got.ReviewWordWrap ||
		got.EffectiveReviewDiffLayout() != DiffLayoutSplit || got.EffectiveAutoCollapseDiffLines() != 0 ||
		got.RestoreSessionEnabled() || got.EffectiveScrollMultiplier() != 5.5 ||
		got.EffectiveScrollbackMiB() != 8 || got.StartupShell != "pwsh" ||
		got.EffectiveWorkingDirMode() != WorkingDirHome || got.UndoCloseTabEnabled() ||
		got.EffectiveUndoCloseMax() != 35 || !got.OptionAsAlt || got.MiddleClickPasteEnabled() ||
		got.EffectiveRightClickAction() != RightClickCopyOrPaste || got.CopyOnSelectEnabled() ||
		got.EffectiveClipboardPolicy() != ClipboardDeny || !got.ShowExitMessage ||
		got.SecretRedactionOn() || len(got.CustomSecretPatterns) != 1 {
		t.Fatalf("round-trip mismatch: %+v", got)
	}

	outOfRange := DefaultSettings()
	outOfRange.TerminalPadding = IntPtr(99)
	outOfRange.AutoCollapseDiffLines = IntPtr(99999)
	outOfRange.ScrollMultiplier = 99
	outOfRange.ScrollbackMiB = 99
	outOfRange.UndoCloseMax = 99
	if err := store.Save(ctx, outOfRange); err != nil {
		t.Fatalf("Save out-of-range: %v", err)
	}
	clamped, err := store.Load(ctx)
	if err != nil {
		t.Fatalf("Load clamped: %v", err)
	}
	if clamped.EffectiveTerminalPadding() != 24 || clamped.EffectiveAutoCollapseDiffLines() != 10000 ||
		clamped.EffectiveScrollMultiplier() != DefaultScrollMultiplier ||
		clamped.EffectiveScrollbackMiB() != DefaultScrollbackMiB ||
		clamped.EffectiveUndoCloseMax() != DefaultUndoCloseMax {
		t.Fatalf("clamping mismatch: %+v", clamped)
	}
}

func TestChatAndBotSettingsDefaultsRoundTripAndNormalization(t *testing.T) {
	ctx := context.Background()
	store, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}

	def := DefaultSettings()
	if def.EffectiveChatDefaultAgent() != "" || !def.ChatQueueFollowUpsEnabled() ||
		def.EffectiveChatContentWidth() != ChatContentWidthDefault ||
		def.EffectiveChatExpandHeight() != ChatExpandHeightLarge ||
		def.EffectiveChatStepsExpandHeight() != ChatExpandHeightLarge ||
		def.EffectiveChatThinkingExpandHeight() != ChatExpandHeightLarge ||
		def.EffectiveChatToolOutputExpandHeight() != ChatExpandHeightLarge ||
		def.EffectiveChatInlineDiffExpandHeight() != ChatExpandHeightLarge ||
		def.EffectiveChatFontScale() != DefaultChatFontScale ||
		def.BotsEnabled || def.BotsKeepDaemonAlive || def.BotsAutoApproveUIActions ||
		def.AgentSelfControlPluginEnabled || def.AgentSelfControlExternalClients ||
		def.EffectiveAgentSelfControlExternalClients() {
		t.Fatalf("unexpected Chat/Bot defaults: %+v", def)
	}
	rawDef, err := json.Marshal(def)
	if err != nil {
		t.Fatalf("marshal defaults: %v", err)
	}
	for _, key := range []string{
		"chat_default_agent",
		"chat_queue_follow_ups",
		"chat_content_width",
		"chat_expand_height",
		"chat_steps_expand_height",
		"chat_thinking_expand_height",
		"chat_tool_output_expand_height",
		"chat_inline_diff_expand_height",
		"chat_font_scale",
		"bots_enabled",
		"bots_keep_daemon_alive",
		"bots_auto_approve_ui_actions",
		"agent_self_control_plugin_enabled",
		"agent_self_control_external_clients",
	} {
		if strings.Contains(string(rawDef), key) {
			t.Fatalf("default JSON should omit %q via omitempty, got %s", key, string(rawDef))
		}
	}

	want := DefaultSettings()
	want.ChatDefaultAgent = "  acp:antigravity  "
	want.ChatQueueFollowUps = BoolPtr(false)
	want.ChatContentWidth = ChatContentWidthWide
	want.ChatExpandHeight = ChatExpandHeightFull
	want.ChatStepsExpandHeight = ChatExpandHeightFull
	want.ChatThinkingExpandHeight = ChatExpandHeightFull
	want.ChatToolOutputExpandHeight = ChatExpandHeightCompact
	want.ChatInlineDiffExpandHeight = ChatExpandHeightFull
	want.ChatFontScale = 115
	want.BotsEnabled = true
	want.BotsKeepDaemonAlive = true
	want.BotsAutoApproveUIActions = true
	want.AgentSelfControlPluginEnabled = true
	want.AgentSelfControlExternalClients = true
	if err := store.Save(ctx, want); err != nil {
		t.Fatalf("Save chat/bot settings: %v", err)
	}
	got, err := store.Load(ctx)
	if err != nil {
		t.Fatalf("Load chat/bot settings: %v", err)
	}
	if got.ChatDefaultAgent != "acp:antigravity" || got.EffectiveChatDefaultAgent() != "acp:antigravity" ||
		got.ChatQueueFollowUpsEnabled() || got.EffectiveChatContentWidth() != ChatContentWidthWide ||
		got.EffectiveChatExpandHeight() != ChatExpandHeightFull ||
		got.EffectiveChatStepsExpandHeight() != ChatExpandHeightFull ||
		got.EffectiveChatThinkingExpandHeight() != ChatExpandHeightLarge ||
		got.ChatThinkingExpandHeight != ChatExpandHeightLarge ||
		got.EffectiveChatToolOutputExpandHeight() != ChatExpandHeightCompact ||
		got.EffectiveChatInlineDiffExpandHeight() != ChatExpandHeightLarge ||
		got.ChatInlineDiffExpandHeight != ChatExpandHeightLarge ||
		got.EffectiveChatFontScale() != 115 || !got.BotsEnabled ||
		!got.BotsKeepDaemonAlive || !got.BotsAutoApproveUIActions ||
		!got.AgentSelfControlPluginEnabled || !got.AgentSelfControlExternalClients ||
		!got.EffectiveAgentSelfControlExternalClients() {
		t.Fatalf("chat/bot round-trip mismatch: %+v", got)
	}

	masterOff := DefaultSettings()
	masterOff.AgentSelfControlExternalClients = true
	if err := store.Save(ctx, masterOff); err != nil {
		t.Fatalf("Save master-off self-control settings: %v", err)
	}
	loadedMasterOff, err := store.Load(ctx)
	if err != nil {
		t.Fatalf("Load master-off self-control settings: %v", err)
	}
	if loadedMasterOff.AgentSelfControlPluginEnabled || !loadedMasterOff.AgentSelfControlExternalClients ||
		loadedMasterOff.EffectiveAgentSelfControlExternalClients() {
		t.Fatalf("unexpected master-off self-control state: %+v", loadedMasterOff)
	}

	cases := []struct {
		name       string
		width      string
		expand     string
		fontScale  int
		wantWidth  string
		wantExpand string
		wantScale  int
	}{
		{
			name:       "full width compact expand lower clamp",
			width:      "full",
			expand:     "compact",
			fontScale:  50,
			wantWidth:  ChatContentWidthFull,
			wantExpand: ChatExpandHeightCompact,
			wantScale:  MinChatFontScale,
		},
		{
			name:       "invalid width and expand upper clamp",
			width:      "ultra",
			expand:     "huge",
			fontScale:  200,
			wantWidth:  ChatContentWidthDefault,
			wantExpand: ChatExpandHeightLarge,
			wantScale:  MaxChatFontScale,
		},
		{
			name:       "negative font scale defaults with full expand",
			width:      "wide",
			expand:     "full",
			fontScale:  -10,
			wantWidth:  ChatContentWidthWide,
			wantExpand: ChatExpandHeightFull,
			wantScale:  DefaultChatFontScale,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := DefaultSettings()
			st.ChatContentWidth = tc.width
			st.ChatExpandHeight = tc.expand
			st.ChatFontScale = tc.fontScale
			if err := store.Save(ctx, st); err != nil {
				t.Fatalf("Save: %v", err)
			}
			loaded, err := store.Load(ctx)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if loaded.EffectiveChatContentWidth() != tc.wantWidth ||
				loaded.EffectiveChatExpandHeight() != tc.wantExpand ||
				loaded.EffectiveChatStepsExpandHeight() != tc.wantExpand ||
				loaded.EffectiveChatToolOutputExpandHeight() != tc.wantExpand ||
				loaded.EffectiveChatFontScale() != tc.wantScale {
				t.Fatalf("got width=%q expand=%q scale=%d, want width=%q expand=%q scale=%d",
					loaded.EffectiveChatContentWidth(), loaded.EffectiveChatExpandHeight(), loaded.EffectiveChatFontScale(),
					tc.wantWidth, tc.wantExpand, tc.wantScale)
			}
			wantBounded := tc.wantExpand
			if wantBounded == ChatExpandHeightFull {
				wantBounded = ChatExpandHeightLarge
			}
			if loaded.EffectiveChatThinkingExpandHeight() != wantBounded {
				t.Fatalf("legacy fallback thinking expand = %q, want %q",
					loaded.EffectiveChatThinkingExpandHeight(), wantBounded)
			}
			if loaded.EffectiveChatInlineDiffExpandHeight() != wantBounded {
				t.Fatalf("legacy fallback inline diff expand = %q, want %q",
					loaded.EffectiveChatInlineDiffExpandHeight(), wantBounded)
			}
		})
	}

	pxSettings := DefaultSettings()
	pxSettings.ChatContentWidth = "848"
	pxSettings.ChatStepsExpandHeight = "340"
	pxSettings.ChatThinkingExpandHeight = "440"
	pxSettings.ChatToolOutputExpandHeight = "376"
	pxSettings.ChatInlineDiffExpandHeight = "416"
	if err := store.Save(ctx, pxSettings); err != nil {
		t.Fatalf("Save numeric px chat sizes: %v", err)
	}
	loadedPX, err := store.Load(ctx)
	if err != nil {
		t.Fatalf("Load numeric px chat sizes: %v", err)
	}
	if loadedPX.EffectiveChatContentWidth() != "848" ||
		loadedPX.EffectiveChatStepsExpandHeight() != "340" ||
		loadedPX.EffectiveChatThinkingExpandHeight() != "440" ||
		loadedPX.EffectiveChatToolOutputExpandHeight() != "376" ||
		loadedPX.EffectiveChatInlineDiffExpandHeight() != "416" {
		t.Fatalf("numeric px chat sizes round-trip mismatch: %+v", loadedPX)
	}

	clampSettings := DefaultSettings()
	clampSettings.ChatContentWidth = "1200"
	clampSettings.ChatStepsExpandHeight = "100"
	clampSettings.ChatThinkingExpandHeight = "999"
	clampSettings.ChatToolOutputExpandHeight = "10"
	clampSettings.ChatInlineDiffExpandHeight = "1200"
	if err := store.Save(ctx, clampSettings); err != nil {
		t.Fatalf("Save clamped chat sizes: %v", err)
	}
	loadedClamp, err := store.Load(ctx)
	if err != nil {
		t.Fatalf("Load clamped chat sizes: %v", err)
	}
	if loadedClamp.EffectiveChatContentWidth() != "960" ||
		loadedClamp.EffectiveChatStepsExpandHeight() != "220" ||
		loadedClamp.EffectiveChatThinkingExpandHeight() != "560" ||
		loadedClamp.EffectiveChatToolOutputExpandHeight() != "256" ||
		loadedClamp.EffectiveChatInlineDiffExpandHeight() != "960" {
		t.Fatalf("clamped chat sizes mismatch: %+v", loadedClamp)
	}
	if px, full := ResolveChatExpandHeightPX(ChatExpandHeightLarge, ChatStepsExpandSpec); px != 480 || full {
		t.Fatalf("large steps height = (%d, %v), want (480, false)", px, full)
	}
	if px, full := ResolveChatExpandHeightPX(ChatExpandHeightLarge, ChatToolOutputExpandSpec); px != 520 || full {
		t.Fatalf("large tool output height = (%d, %v), want (520, false)", px, full)
	}
	if px, full := ResolveChatExpandHeightPX(ChatExpandHeightLarge, ChatInlineDiffExpandSpec); px != 560 || full {
		t.Fatalf("large inline diff height = (%d, %v), want (560, false)", px, full)
	}
	if px, full := ResolveChatContentWidthPX(ChatContentWidthDefault); px != 700 || full {
		t.Fatalf("default content width = (%d, %v), want (700, false)", px, full)
	}
}

func TestFileStoreNormalizesNonFiniteFloatsOnSave(t *testing.T) {
	ctx := context.Background()
	def := DefaultSettings()
	badFloats := []struct {
		name string
		val  float32
	}{
		{name: "nan", val: float32(math.NaN())},
		{name: "pos_inf", val: float32(math.Inf(1))},
		{name: "neg_inf", val: float32(math.Inf(-1))},
	}

	for _, tc := range badFloats {
		t.Run(tc.name, func(t *testing.T) {
			store, err := NewFileStore(t.TempDir())
			if err != nil {
				t.Fatalf("NewFileStore: %v", err)
			}
			st := DefaultSettings()
			st.MinimumContrast = tc.val
			st.ScrollMultiplier = tc.val
			st.UIFont.Size = tc.val
			st.UIFont.LineHeight = tc.val
			st.TerminalFont.Size = tc.val
			st.TerminalFont.LineHeight = tc.val
			if err := store.Save(ctx, st); err != nil {
				t.Fatalf("Save(%s): %v", tc.name, err)
			}
			got, err := store.Load(ctx)
			if err != nil {
				t.Fatalf("Load(%s): %v", tc.name, err)
			}
			if got.MinimumContrast != 0 || got.ScrollMultiplier != DefaultScrollMultiplier ||
				got.UIFont.Size != def.UIFont.Size || got.UIFont.LineHeight != def.UIFont.LineHeight ||
				got.TerminalFont.Size != def.TerminalFont.Size ||
				got.TerminalFont.LineHeight != def.TerminalFont.LineHeight {
				t.Fatalf("non-finite floats not normalized: got=%+v", got)
			}
		})
	}
}

func TestLiveUIAndRightBoardSettingsRoundTripAndClamping(t *testing.T) {
	ctx := context.Background()
	store, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}

	def := DefaultSettings()
	if def.EffectiveLiveUIMinRefreshSec() != DefaultLiveUIMinRefreshSec ||
		def.EffectiveLiveUIMaxPoints() != DefaultLiveUIMaxPoints ||
		def.EffectiveLiveUIIdleSlowdownSec() != DefaultLiveUIIdleSlowdownSec ||
		!def.EffectiveLiveUIAutoPauseInactive() ||
		!def.EffectiveLiveUILoopbackHTTPEnabled() ||
		def.Layout.RightBoardOpen || def.Layout.RightBoardWidth != 0 {
		t.Fatalf("unexpected LiveUI/RightBoard defaults: %+v", def)
	}

	rawDef, err := json.Marshal(def)
	if err != nil {
		t.Fatalf("marshal defaults: %v", err)
	}
	for _, key := range []string{
		"live_ui_min_refresh_sec",
		"live_ui_max_points",
		"live_ui_idle_slowdown_sec",
		"live_ui_auto_pause_inactive",
		"live_ui_loopback_http_enabled",
		"right_board_open",
		"right_board_width",
	} {
		if strings.Contains(string(rawDef), key) {
			t.Fatalf("default JSON should omit %q via omitempty, got %s", key, string(rawDef))
		}
	}

	want := DefaultSettings()
	want.LiveUIMinRefreshSec = 5
	want.LiveUIMaxPoints = 500
	want.LiveUIIdleSlowdownSec = IntPtr(0)
	want.LiveUIAutoPauseInactive = BoolPtr(false)
	want.LiveUILoopbackHTTPEnabled = BoolPtr(false)
	want.Layout.RightBoardOpen = true
	want.Layout.RightBoardWidth = 420

	if err := store.Save(ctx, want); err != nil {
		t.Fatalf("Save live UI settings: %v", err)
	}
	got, err := store.Load(ctx)
	if err != nil {
		t.Fatalf("Load live UI settings: %v", err)
	}
	if got.EffectiveLiveUIMinRefreshSec() != 5 ||
		got.EffectiveLiveUIMaxPoints() != 500 ||
		got.EffectiveLiveUIIdleSlowdownSec() != 0 ||
		got.EffectiveLiveUIAutoPauseInactive() ||
		got.EffectiveLiveUILoopbackHTTPEnabled() ||
		!got.Layout.RightBoardOpen || got.Layout.RightBoardWidth != 420 {
		t.Fatalf("live UI / right board round-trip mismatch: %+v", got)
	}

	cases := []struct {
		name         string
		minRefresh   int
		maxPoints    int
		idleSlowdown *int
		wantRefresh  int
		wantPoints   int
		wantIdle     int
	}{
		{
			name:         "zero and nil use defaults",
			minRefresh:   0,
			maxPoints:    0,
			idleSlowdown: nil,
			wantRefresh:  1,
			wantPoints:   240,
			wantIdle:     30,
		},
		{
			name:         "negative values fallback or clamp",
			minRefresh:   -3,
			maxPoints:    -10,
			idleSlowdown: IntPtr(-5),
			wantRefresh:  1,
			wantPoints:   240,
			wantIdle:     0,
		},
		{
			name:         "below min clamps to lower bound",
			minRefresh:   1,
			maxPoints:    10,
			idleSlowdown: IntPtr(0),
			wantRefresh:  1,
			wantPoints:   30,
			wantIdle:     0,
		},
		{
			name:         "above max clamps to upper bound",
			minRefresh:   120,
			maxPoints:    5000,
			idleSlowdown: IntPtr(999),
			wantRefresh:  60,
			wantPoints:   1000,
			wantIdle:     600,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := DefaultSettings()
			st.LiveUIMinRefreshSec = tc.minRefresh
			st.LiveUIMaxPoints = tc.maxPoints
			st.LiveUIIdleSlowdownSec = tc.idleSlowdown
			if gotR, gotP, gotI := st.EffectiveLiveUIMinRefreshSec(), st.EffectiveLiveUIMaxPoints(),
				st.EffectiveLiveUIIdleSlowdownSec(); gotR != tc.wantRefresh || gotP != tc.wantPoints || gotI != tc.wantIdle {
				t.Fatalf("got (%d, %d, %d), want (%d, %d, %d)",
					gotR, gotP, gotI, tc.wantRefresh, tc.wantPoints, tc.wantIdle)
			}
		})
	}
}

func TestHotUpdateAutoSwapSettingDefaultsAndRoundTrip(t *testing.T) {
	ctx := context.Background()
	store, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}

	def := DefaultSettings()
	if def.HotUpdateAutoSwap {
		t.Fatal("HotUpdateAutoSwap must default to false")
	}
	rawDef, err := json.Marshal(def)
	if err != nil {
		t.Fatalf("marshal defaults: %v", err)
	}
	if strings.Contains(string(rawDef), "hot_update_auto_swap") {
		t.Fatalf("default JSON should omit hot_update_auto_swap via omitempty, got %s", string(rawDef))
	}

	enabled := DefaultSettings()
	enabled.HotUpdateAutoSwap = true
	if err := store.Save(ctx, enabled); err != nil {
		t.Fatalf("Save enabled: %v", err)
	}
	loaded, err := store.Load(ctx)
	if err != nil {
		t.Fatalf("Load enabled: %v", err)
	}
	if !loaded.HotUpdateAutoSwap {
		t.Fatal("expected HotUpdateAutoSwap=true after save/load round-trip")
	}

	loaded.HotUpdateAutoSwap = false
	if err := store.Save(ctx, loaded); err != nil {
		t.Fatalf("Save disabled: %v", err)
	}
	reloaded, err := store.Load(ctx)
	if err != nil {
		t.Fatalf("Load disabled: %v", err)
	}
	if reloaded.HotUpdateAutoSwap {
		t.Fatal("expected HotUpdateAutoSwap=false after disabling")
	}
}

func TestChannelConfigCloneNormalizeEqualityAndRoundTrip(t *testing.T) {
	ctx := context.Background()
	store, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}

	def := DefaultSettings()
	rawDef, err := json.Marshal(def)
	if err != nil {
		t.Fatalf("marshal defaults: %v", err)
	}
	if strings.Contains(string(rawDef), `"channels"`) {
		t.Fatalf("default JSON should omit channels via omitempty, got %s", string(rawDef))
	}

	orig := DefaultSettings()
	orig.Channels = map[string]ChannelConfig{
		" Demo ": {
			Enabled: true,
			Settings: map[string]any{
				" domain ": "primary",
				"nested":   map[string]any{"retry": float64(3)},
				"   ":      "dropped",
			},
			AllowedSenders:      []string{" user-1 ", "user-2", "user-1", ""},
			ReplyTimeoutMinutes: 60,
		},
		"": {Enabled: true},
	}

	cloned := orig.Clone()
	cloned.Channels[" Demo "].Settings["nested"].(map[string]any)["retry"] = float64(99)
	cloned.Channels[" Demo "].AllowedSenders[0] = "mutated"
	if orig.Channels[" Demo "].Settings["nested"].(map[string]any)["retry"] != float64(3) ||
		orig.Channels[" Demo "].AllowedSenders[0] != " user-1 " {
		t.Fatal("Settings.Clone must deep-copy Channels maps and slices")
	}

	if err := store.Save(ctx, orig); err != nil {
		t.Fatalf("Save channels: %v", err)
	}
	loaded, err := store.Load(ctx)
	if err != nil {
		t.Fatalf("Load channels: %v", err)
	}
	got, ok := loaded.ChannelConfig("DEMO")
	if !ok || !got.Enabled {
		t.Fatalf("ChannelConfig(DEMO) = (%+v, %v)", got, ok)
	}
	if !reflect.DeepEqual(got.AllowedSenders, []string{"user-1", "user-2"}) {
		t.Fatalf("normalized AllowedSenders = %v", got.AllowedSenders)
	}
	if got.Settings["domain"] != "primary" {
		t.Fatalf("normalized Settings = %+v", got.Settings)
	}
	if _, hasBlank := got.Settings[""]; hasBlank {
		t.Fatalf("blank setting key should be stripped: %+v", got.Settings)
	}
	if got.EffectiveReplyTimeoutMinutes() != 60 {
		t.Fatalf("EffectiveReplyTimeoutMinutes = %d, want 60", got.EffectiveReplyTimeoutMinutes())
	}
	if NormalizeChannelReplyTimeoutMinutes(0) != DefaultChannelReplyTimeoutMinutes ||
		NormalizeChannelReplyTimeoutMinutes(1) != MinChannelReplyTimeoutMinutes ||
		NormalizeChannelReplyTimeoutMinutes(999) != MaxChannelReplyTimeoutMinutes {
		t.Fatal("NormalizeChannelReplyTimeoutMinutes clamping failed")
	}

	equiv := map[string]ChannelConfig{
		"demo": {
			Enabled:             true,
			Settings:            map[string]any{"domain": "primary", "nested": map[string]any{"retry": float64(3)}},
			AllowedSenders:      []string{"user-1", "user-2"},
			ReplyTimeoutMinutes: 60,
		},
	}
	if !ChannelsEqual(orig.Channels, equiv) {
		t.Fatalf("expected ChannelsEqual true:\n a=%+v\n b=%+v", orig.Channels, equiv)
	}
	equiv["demo"] = ChannelConfig{Enabled: false}
	if ChannelsEqual(orig.Channels, equiv) {
		t.Fatal("expected ChannelsEqual false for differing config")
	}
}

func TestBotPluginConfigNormalizeCloneAndRoundTrip(t *testing.T) {
	ctx := context.Background()
	store, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	orig := DefaultSettings()
	orig.BotPlugins = map[string]BotPluginConfig{
		" Demo-Bridge ": {
			Enabled:  true,
			Settings: map[string]any{"mode": "auto", "": "ignored"},
		},
	}
	cloned := orig.Clone()
	cloned.BotPlugins[" Demo-Bridge "].Settings["mode"] = "mutated"
	if orig.BotPlugins[" Demo-Bridge "].Settings["mode"] == "mutated" {
		t.Fatal("Settings.Clone must deep-copy BotPlugins settings map")
	}
	if err := store.Save(ctx, orig); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := store.Load(ctx)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	got, ok := loaded.BotPlugins["demo-bridge"]
	if !ok || !got.Enabled || got.Settings["mode"] != "auto" {
		t.Fatalf("unexpected round-tripped BotPlugins: %+v", loaded.BotPlugins)
	}
	if _, hasBlank := got.Settings[""]; hasBlank {
		t.Fatalf("blank key should be stripped: %+v", got.Settings)
	}
}

func TestFactoryPluginConfigDefaultsNormalizeAndRoundTrip(t *testing.T) {
	ctx := context.Background()
	store, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}

	def := DefaultSettings()
	eff := def.EffectiveFactoryPlugin()
	if eff.Enabled || eff.SafetyPreset != FactorySafetyBalanced ||
		eff.AllowWorkerApprovals || eff.AllowFeishuL3Approval ||
		eff.StrictDurability || eff.LitestreamMode ||
		eff.DefaultMaxConcurrent != DefaultFactoryMaxConcurrent ||
		eff.DefaultMonthlyWeightedTokens != 0 || eff.DefaultMonthlyTurns != 0 ||
		eff.PricingTablePath != "" {
		t.Fatalf("unexpected FactoryPlugin defaults: %+v", eff)
	}

	rawDef, err := json.Marshal(def)
	if err != nil {
		t.Fatalf("marshal defaults: %v", err)
	}
	if strings.Contains(string(rawDef), `"factory_plugin"`) {
		t.Fatalf("default JSON should omit factory_plugin via omitzero, got %s", string(rawDef))
	}

	st := DefaultSettings()
	st.FactoryPlugin = FactoryPluginConfig{
		Enabled:                      true,
		SafetyPreset:                 " STRICT ",
		AllowWorkerApprovals:         true,
		AllowFeishuL3Approval:        false,
		StrictDurability:             true,
		LitestreamMode:               true,
		DefaultMaxConcurrent:         999,
		DefaultMonthlyWeightedTokens: -50,
		DefaultMonthlyTurns:          250,
		PricingTablePath:             "  D:/pricing.json  ",
	}
	norm := st.FactoryPlugin.Normalized()
	if norm.SafetyPreset != FactorySafetyStrict || norm.DefaultMaxConcurrent != MaxFactoryMaxConcurrent ||
		norm.DefaultMonthlyWeightedTokens != 0 || norm.DefaultMonthlyTurns != 250 ||
		norm.PricingTablePath != "D:/pricing.json" {
		t.Fatalf("unexpected Normalized(): %+v", norm)
	}
	if !st.FactoryPlugin.Equal(norm) {
		t.Fatal("expected Equal true between raw and normalized config")
	}

	st.FactoryPlugin = norm
	if err := store.Save(ctx, st); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := store.Load(ctx)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	got := loaded.EffectiveFactoryPlugin()
	if !got.Enabled || got.SafetyPreset != FactorySafetyStrict || !got.AllowWorkerApprovals ||
		got.AllowFeishuL3Approval || !got.StrictDurability || !got.LitestreamMode ||
		got.DefaultMaxConcurrent != MaxFactoryMaxConcurrent || got.DefaultMonthlyTurns != 250 ||
		got.PricingTablePath != "D:/pricing.json" {
		t.Fatalf("round-trip FactoryPlugin mismatch: %+v", got)
	}
	if NormalizeFactorySafetyPreset("invalid") != FactorySafetyBalanced {
		t.Fatal("invalid safety preset must normalize to balanced")
	}
}

func TestWindowLayoutSidebarCollapsePersistenceAndNormalization(t *testing.T) {
	ctx := context.Background()
	store, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	base := DefaultSettings()
	if err := store.Save(ctx, base); err != nil {
		t.Fatalf("Save base: %v", err)
	}
	beforeSettings, err := os.ReadFile(store.Path())
	if err != nil {
		t.Fatalf("read settings.json: %v", err)
	}

	layout := base.Layout
	layout.SidebarOpen = true
	layout.BotsCollapsed = true
	layout.FactoriesCollapsed = true
	layout.ProjectsCollapsed = true
	layout.CollapsedBots = []string{" bot-b ", "", "bot-a", "bot-b", "   "}
	layout.CollapsedProjects = []string{"proj-z", " proj-a ", "proj-z", ""}
	if err := store.SaveLayout(ctx, layout); err != nil {
		t.Fatalf("SaveLayout: %v", err)
	}

	afterSettings, err := os.ReadFile(store.Path())
	if err != nil {
		t.Fatalf("reread settings.json: %v", err)
	}
	if string(afterSettings) != string(beforeSettings) {
		t.Fatal("SaveLayout must not modify settings.json")
	}

	got, err := store.LoadLayout(ctx)
	if err != nil {
		t.Fatalf("LoadLayout: %v", err)
	}
	if !got.BotsCollapsed || !got.FactoriesCollapsed || !got.ProjectsCollapsed {
		t.Fatalf("section collapse flags not preserved: %+v", got)
	}
	if !reflect.DeepEqual(got.CollapsedBots, []string{"bot-a", "bot-b"}) {
		t.Fatalf("CollapsedBots = %#v, want [bot-a bot-b]", got.CollapsedBots)
	}
	if !reflect.DeepEqual(got.CollapsedProjects, []string{"proj-a", "proj-z"}) {
		t.Fatalf("CollapsedProjects = %#v, want [proj-a proj-z]", got.CollapsedProjects)
	}

	loaded, err := store.Load(ctx)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !reflect.DeepEqual(loaded.Layout, got) {
		t.Fatalf("Load().Layout mismatch:\n got: %+v\nwant: %+v", loaded.Layout, got)
	}

	got.CollapsedBots = []string{"   ", ""}
	got.CollapsedProjects = []string{}
	got.BotsCollapsed = false
	got.FactoriesCollapsed = false
	got.ProjectsCollapsed = false
	if err := store.SaveLayout(ctx, got); err != nil {
		t.Fatalf("SaveLayout cleared: %v", err)
	}
	cleared, err := store.LoadLayout(ctx)
	if err != nil {
		t.Fatalf("LoadLayout cleared: %v", err)
	}
	if cleared.CollapsedBots != nil || cleared.CollapsedProjects != nil {
		t.Fatalf("blank slices must normalize to nil: bots=%#v projects=%#v",
			cleared.CollapsedBots, cleared.CollapsedProjects)
	}
	rawLayout, err := os.ReadFile(store.LayoutPath())
	if err != nil {
		t.Fatalf("read layout.json: %v", err)
	}
	for _, omitted := range []string{
		`"bots_collapsed"`,
		`"factories_collapsed"`,
		`"projects_collapsed"`,
		`"collapsed_bots"`,
		`"collapsed_projects"`,
	} {
		if strings.Contains(string(rawLayout), omitted) {
			t.Fatalf("expected cleared layout.json to omit %s, got %s", omitted, string(rawLayout))
		}
	}
}
