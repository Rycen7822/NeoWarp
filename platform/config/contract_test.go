package config

import (
	"encoding/json"
	"runtime"
	"testing"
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
