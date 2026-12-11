// Package config defines the versioned local JSON settings schema and atomic
// persistence interface for NeoWarp desktop mode. Basic terminal mode depends
// exclusively on this local JSON store with zero SQLite or daemon coupling.
package config

import (
	"context"
	"errors"
	"runtime"
)

const (
	// SchemaVersion is the current version of the local JSON settings schema.
	SchemaVersion = 1

	// DefaultThemeID is the default Windows Terminal Campbell theme identifier.
	DefaultThemeID = "windows_terminal_campbell"

	// Default UI and terminal font constants aligned with ui-tokens.json.
	DefaultUIFontSize              float32 = 12.0
	DefaultFontWeight                      = 400
	DefaultTerminalFontFamily              = "Hack"
	DefaultTerminalFontSizeWindows float32 = 16.0
	DefaultTerminalFontSizeUnix    float32 = 13.0
	DefaultTerminalLineHeight      float32 = 1.2
	DefaultWindowWidth                     = 1280
	DefaultWindowHeight                    = 800
	DefaultSidebarWidth                    = 320
)

// ErrUnsupportedSchemaVersion is returned when loading a settings file whose
// schema_version is newer than SchemaVersion or invalid.
var ErrUnsupportedSchemaVersion = errors.New("config: unsupported settings schema version")

// Locale selects the desktop UI display language.
type Locale string

const (
	LocaleEN   Locale = "en"
	LocaleZhCN Locale = "zh-CN"
)

// Valid reports whether l is a supported NeoWarp UI locale.
func (l Locale) Valid() bool {
	return l == LocaleEN || l == LocaleZhCN
}

// FontSpec configures a font family, logical size in DIPs, CSS weight
// (100..900, 400 = Normal), and optional line-height multiplier.
type FontSpec struct {
	Family     string  `json:"family"`
	Size       float32 `json:"size"`
	Weight     int     `json:"weight,omitempty"`
	LineHeight float32 `json:"line_height,omitempty"`
}

// ThemeRef selects a built-in theme by ID or a custom pure-color theme file.
type ThemeRef struct {
	ID         string `json:"id"`
	CustomPath string `json:"custom_path,omitempty"`
}

// Keybinding maps a normalized key chord (e.g. "Ctrl+F", "Ctrl+Shift+P") to a
// desktop command action identifier.
type Keybinding struct {
	Action string `json:"action"`
	Chord  string `json:"chord"`
	When   string `json:"when,omitempty"`
}

// TabLayout persists minimal tab restoration metadata in local JSON.
type TabLayout struct {
	Title     string `json:"title,omitempty"`
	Host      string `json:"host,omitempty"`
	WSLDistro string `json:"wsl_distro,omitempty"`
	Shell     string `json:"shell,omitempty"`
	CWD       string `json:"cwd,omitempty"`
}

// WindowLayout persists window bounds, shared sidebar width, and open tabs.
type WindowLayout struct {
	X            int         `json:"x,omitempty"`
	Y            int         `json:"y,omitempty"`
	Width        int         `json:"width"`
	Height       int         `json:"height"`
	Maximized    bool        `json:"maximized,omitempty"`
	SidebarOpen  bool        `json:"sidebar_open,omitempty"`
	SidebarWidth int         `json:"sidebar_width"`
	ActiveTab    int         `json:"active_tab,omitempty"`
	Tabs         []TabLayout `json:"tabs,omitempty"`
}

// Settings is the root versioned local JSON configuration document for NeoWarp.
// UIFont and TerminalFont are strictly independent per ADE §3.4.
type Settings struct {
	SchemaVersion int          `json:"schema_version"`
	Locale        Locale       `json:"locale"`
	Theme         ThemeRef     `json:"theme"`
	UIFont        FontSpec     `json:"ui_font"`
	TerminalFont  FontSpec     `json:"terminal_font"`
	Keybindings   []Keybinding `json:"keybindings,omitempty"`
	Layout        WindowLayout `json:"layout"`
}

// DefaultSettings returns a fresh v1 Settings value with Campbell theme,
// independent UI and terminal fonts, English locale, and 0.2.0 layout defaults.
func DefaultSettings() Settings {
	termSize := DefaultTerminalFontSizeUnix
	if runtime.GOOS == "windows" {
		termSize = DefaultTerminalFontSizeWindows
	}
	return Settings{
		SchemaVersion: SchemaVersion,
		Locale:        LocaleEN,
		Theme: ThemeRef{
			ID: DefaultThemeID,
		},
		UIFont: FontSpec{
			Family: "",
			Size:   DefaultUIFontSize,
			Weight: DefaultFontWeight,
		},
		TerminalFont: FontSpec{
			Family:     DefaultTerminalFontFamily,
			Size:       termSize,
			Weight:     DefaultFontWeight,
			LineHeight: DefaultTerminalLineHeight,
		},
		Layout: WindowLayout{
			Width:        DefaultWindowWidth,
			Height:       DefaultWindowHeight,
			SidebarWidth: DefaultSidebarWidth,
		},
	}
}

// ConfigStore loads and atomically persists local JSON settings without
// touching SQLite or starting any background service.
type ConfigStore interface {
	Path() string
	Load(ctx context.Context) (Settings, error)
	Save(ctx context.Context, settings Settings) error
}
