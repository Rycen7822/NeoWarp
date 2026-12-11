package desktop

import (
	"fmt"
	"io"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/terminal"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

const (
	// DefaultTerminalScrollback caps per-terminal scrollback at 4 MiB (§4.1).
	DefaultTerminalScrollback = 4 * 1024 * 1024

	// DefaultTerminalImageLimit disables Kitty graphics image storage by default (§4.1).
	DefaultTerminalImageLimit int64 = -1

	// DefaultWindowWidth and DefaultWindowHeight set the initial shell geometry.
	DefaultWindowWidth  = 1120
	DefaultWindowHeight = 720

	defaultSplitPercent float32 = 55
)

// ViewMode selects the top-level layout hosted inside the P0b native shell.
type ViewMode string

const (
	ModeSplit    ViewMode = "split"
	ModeTerminal ViewMode = "terminal"
	ModeEditor   ViewMode = "editor"
	ModeDiff     ViewMode = "diff"
)

// InspectorPane selects the secondary pane shown beside the terminal in ModeSplit.
type InspectorPane string

const (
	PaneEditor InspectorPane = "editor"
	PaneDiff   InspectorPane = "diff"
)

// ShellConfig configures the minimal P0b native desktop shell.
type ShellConfig struct {
	// Terminal reuses a caller-provided terminal instance when non-nil.
	Terminal *terminal.Terminal
	// TerminalConn attaches the terminal to a custom stream (used by tests).
	TerminalConn io.ReadWriteCloser
	// TerminalCommand overrides the default shell command when Terminal is nil.
	TerminalCommand []string
	// TerminalDir sets the working directory of the spawned shell.
	TerminalDir string
	// InitialMode sets the starting view mode (defaults to ModeSplit).
	InitialMode ViewMode
	// EditorText seeds the code editor buffer (uses a default sample when empty).
	EditorText string
	// DiffOld and DiffNew seed the DiffView buffers (use default samples when empty).
	DiffOld string
	DiffNew string
}

// Shell owns the reactive UI state and native view composition for the P0b
// NeoWarp desktop verification shell.
type Shell struct {
	uiTheme      *ui.Theme
	termTheme    *terminal.Theme
	editorTheme  *editor.Theme
	term         *terminal.Terminal
	ownsTerminal bool

	editorState *editor.State
	diffState   *editor.DiffState

	mode         *ui.Signal[ViewMode]
	inspector    *ui.Signal[InspectorPane]
	splitPercent *ui.Signal[float32]

	findOpen   *ui.Signal[bool]
	findQuery  *ui.Signal[string]
	findStatus *ui.Signal[terminal.SearchStatus]
	focusFind  func()
	focusTerm  func()
}

// DefaultTerminalOptions returns the baseline NeoWarp terminal configuration:
// Campbell theme, 4 MiB scrollback budget, and ImageLimit disabled (-1).
func DefaultTerminalOptions(
	onKey func(ui.Modifiers, ui.Key) bool,
	onSearch func(terminal.SearchStatus),
) terminal.Options {
	return terminal.Options{
		Theme:         CampbellTerminalTheme(),
		Scrollback:    DefaultTerminalScrollback,
		ImageLimit:    DefaultTerminalImageLimit,
		CopyOnSelect:  terminal.CopyOnSelectClipboard,
		NoBlink:       true,
		NoExitMessage: true,
		OnKey:         onKey,
		OnSearch:      onSearch,
	}
}

// NewShell constructs a minimal native shell hosting a Ghostty VT terminal,
// ui/editor code editor, editor.DiffView, and native terminal FindBar.
func NewShell(cfg ShellConfig) (*Shell, error) {
	uiTheme := CampbellUITheme()
	termTheme := CampbellTerminalTheme()
	editorTheme := CampbellEditorTheme(uiTheme)

	mode := cfg.InitialMode
	if mode == "" {
		mode = ModeSplit
	}

	editorText := cfg.EditorText
	if editorText == "" {
		editorText = defaultEditorSample
	}
	diffOld := cfg.DiffOld
	diffNew := cfg.DiffNew
	if diffOld == "" && diffNew == "" {
		diffOld = defaultDiffOldSample
		diffNew = defaultDiffNewSample
	}

	sh := &Shell{
		uiTheme:     uiTheme,
		termTheme:   termTheme,
		editorTheme: editorTheme,
		editorState: &editor.State{Buffer: editor.NewBuffer(editorText), Theme: editorTheme},
		diffState: &editor.DiffState{
			Old:      editor.NewBuffer(diffOld),
			New:      editor.NewBuffer(diffNew),
			Layout:   editor.DiffSplit,
			Editable: false,
			Theme:    editorTheme,
		},
		mode:         ui.NewSignal(mode),
		inspector:    ui.NewSignal(PaneEditor),
		splitPercent: ui.NewSignal(defaultSplitPercent),
		findOpen:     ui.NewSignal(false),
		findQuery:    ui.NewSignal(""),
		findStatus:   ui.NewSignal(terminal.SearchStatus{}),
	}

	if cfg.Terminal != nil {
		sh.term = cfg.Terminal
		return sh, nil
	}

	opts := DefaultTerminalOptions(sh.handleTerminalKey, sh.HandleSearchStatus)
	opts.Theme = termTheme
	opts.Conn = cfg.TerminalConn
	opts.Command = cfg.TerminalCommand
	opts.Dir = cfg.TerminalDir

	term, err := terminal.New(opts)
	if err != nil {
		return nil, fmt.Errorf("create native terminal: %w", err)
	}
	sh.term = term
	sh.ownsTerminal = true
	return sh, nil
}

// Close releases resources owned by the shell.
func (sh *Shell) Close() error {
	if sh.ownsTerminal && sh.term != nil {
		return sh.term.Close()
	}
	return nil
}

// Terminal returns the hosted native terminal instance.
func (sh *Shell) Terminal() *terminal.Terminal { return sh.term }

// EditorState returns the hosted ui/editor state.
func (sh *Shell) EditorState() *editor.State { return sh.editorState }

// DiffState returns the hosted editor.DiffView state.
func (sh *Shell) DiffState() *editor.DiffState { return sh.diffState }

// Mode returns the currently active top-level view mode.
func (sh *Shell) Mode() ViewMode { return sh.mode.Peek() }

// SetMode switches the active top-level view mode.
func (sh *Shell) SetMode(mode ViewMode) { sh.mode.Set(mode) }

// Inspector returns the active secondary pane in ModeSplit.
func (sh *Shell) Inspector() InspectorPane { return sh.inspector.Peek() }

// SetInspector switches the secondary pane in ModeSplit.
func (sh *Shell) SetInspector(pane InspectorPane) { sh.inspector.Set(pane) }

func (sh *Shell) hasTerminalVisible() bool {
	m := sh.mode.Peek()
	return m == ModeSplit || m == ModeTerminal
}

func (sh *Shell) handleTerminalKey(mods ui.Modifiers, key ui.Key) bool {
	if isFindShortcut(mods, key) {
		sh.OpenFind()
		return true
	}
	return false
}

// MainWindowOptions builds the MyGo WindowOptions for NeoWarp's main window.
// It asserts the zero-WebView invariant and strictly sets Content: ui.View(...).
func MainWindowOptions(sh *Shell) (mygo.WindowOptions, error) {
	if err := EnsureZeroWebView(); err != nil {
		return mygo.WindowOptions{}, err
	}
	if sh == nil {
		return mygo.WindowOptions{}, fmt.Errorf("neowarp: nil shell")
	}
	return mygo.WindowOptions{
		Title:          "NeoWarp",
		Width:          DefaultWindowWidth,
		Height:         DefaultWindowHeight,
		TitleBarStyle:  mygo.TitleBarHidden,
		TitleBarHeight: TitleBarHeight,
		Content:        NewWindowContent(sh.View),
	}, nil
}

// Run verifies the zero-WebView startup boundary, loads libghostty-vt, builds
// the minimal P0b native shell, and starts the MyGo desktop event loop.
func Run(cfg ShellConfig) error {
	if err := EnsureZeroWebView(); err != nil {
		return err
	}
	if cfg.Terminal == nil {
		if err := terminal.Load(); err != nil {
			return fmt.Errorf("load libghostty-vt: %w", err)
		}
	}
	sh, err := NewShell(cfg)
	if err != nil {
		return err
	}
	winOpts, err := MainWindowOptions(sh)
	if err != nil {
		_ = sh.Close()
		return err
	}

	mygo.App.WhenReady(func() {
		win := mygo.NewWindow(winOpts)
		win.OnClosed(func() {
			_ = sh.Close()
		})
	})
	if err := mygo.App.Run(); err != nil {
		_ = sh.Close()
		return err
	}
	return nil
}

// View renders the minimal P0b native desktop shell inside a MyGo ui.View tree.
func (sh *Shell) View() {
	c := ui.Current()
	bar := c.TitleBar()

	ui.Themed(sh.uiTheme).Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Background(s.Palette.Background),
	).Children(func() {
		ui.Shortcut(ui.Cmd, ui.KeyF, func() {
			if sh.hasTerminalVisible() {
				sh.OpenFind()
			}
		})

		sh.renderTitleBar(bar)

		ui.Box().Style(
			s.Grow(1),
			s.Width(s.Fill),
			s.MinHeight(0),
			s.Background(s.Palette.Background),
		).Children(func() {
			ui.Dynamic(func() {
				mode := sh.mode.Get()
				ui.Untrack(func() struct{} {
					switch mode {
					case ModeTerminal:
						sh.renderTerminalPane()
					case ModeEditor:
						sh.renderEditorPane()
					case ModeDiff:
						sh.renderDiffPane()
					default:
						ui.SplitPercent(
							sh.splitPercent,
							sh.renderTerminalPane,
							sh.renderInspectorPane,
						).Limits(ui.SplitLimits{
							FirstMin:  200,
							SecondMin: 200,
						}).Style(
							s.Width(s.Fill),
							s.Height(s.Fill),
						)
					}
					return struct{}{}
				})
			})
		})
	})
}

func (sh *Shell) renderTitleBar(bar ui.Reader[ui.TitleBar]) {
	ui.Row().DragWindow().Style(s.Dynamic(func() s.Attr {
		b := bar.Get()
		h := max(b.Height, float32(TitleBarHeight))
		return s.Of(
			s.Width(s.Fill),
			s.Height(h),
			s.NoShrink(true),
			s.Background(s.Palette.Surface),
			s.Padding(0, b.Right+8, 0, max(b.Left, float32(10))),
			s.Align(s.Center),
			s.Gap(8),
			s.BorderWidth(0, 0, 1, 0),
			s.BorderColor(s.Palette.Border),
		)
	})).Children(func() {
		ui.Box().Style(
			s.Width(8),
			s.Height(8),
			s.Radius(4),
			s.NoShrink(true),
			s.Background(s.Palette.Accent),
		)
		ui.Text("NeoWarp").Style(
			s.FontSize(12),
			s.TextColor(s.Palette.Text),
			s.NoWrap(true),
		)

		ui.Row().Style(s.Align(s.Center), s.Gap(4)).Children(func() {
			sh.modeTab("Split", ModeSplit)
			sh.modeTab("Terminal", ModeTerminal)
			sh.modeTab("Editor", ModeEditor)
			sh.modeTab("Diff", ModeDiff)
		})

		ui.Spacer()

		ui.Button("Find").Style(
			s.Padding(2, 8),
			s.FontSize(11),
			s.MinHeight(24),
		).OnClick(sh.ToggleFind)
	})
}

func (sh *Shell) modeTab(label string, target ViewMode) {
	ui.Button(label).Style(s.Dynamic(func() s.Attr {
		active := sh.mode.Get() == target
		bg := s.Palette.Surface
		border := s.Palette.Border
		textColor := s.Palette.TextMuted
		if active {
			bg = s.Palette.SurfacePressed
			border = s.Palette.Accent
			textColor = s.Palette.Text
		}
		return s.Of(
			s.Padding(2, 10),
			s.MinHeight(24),
			s.FontSize(11),
			s.Background(bg),
			s.BorderColor(border),
			s.TextColor(textColor),
		)
	})).OnClick(func() {
		sh.mode.Set(target)
	})
}

func (sh *Shell) renderTerminalPane() {
	ui.Column().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
	).Children(func() {
		sh.renderFindBar()
		if sh.term == nil {
			ui.Box().Style(s.Grow(1), s.Width(s.Fill), s.Padding(12)).Children(func() {
				ui.Text("Terminal unavailable").Style(s.TextColor(s.Palette.TextMuted))
			})
			return
		}
		tv := terminal.View(sh.term).Style(
			s.Grow(1),
			s.Width(s.Fill),
			s.MinHeight(0),
		)
		sh.focusTerm = func() { tv.Focus() }
		ui.OnCleanup(func() { sh.focusTerm = nil })
	})
}

func (sh *Shell) renderInspectorPane() {
	ui.Column().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
	).Children(func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Height(TitleBarHeight),
			s.NoShrink(true),
			s.Align(s.Center),
			s.Gap(6),
			s.Padding(0, 10),
			s.Background(s.Palette.Surface),
			s.BorderWidth(0, 0, 1, 0),
			s.BorderColor(s.Palette.Border),
		).Children(func() {
			sh.inspectorTab("Code", PaneEditor)
			sh.inspectorTab("DiffView", PaneDiff)
		})

		ui.Box().Style(s.Grow(1), s.Width(s.Fill), s.MinHeight(0)).Children(func() {
			ui.Dynamic(func() {
				pane := sh.inspector.Get()
				ui.Untrack(func() struct{} {
					if pane == PaneDiff {
						sh.renderDiffPane()
					} else {
						sh.renderEditorPane()
					}
					return struct{}{}
				})
			})
		})
	})
}

func (sh *Shell) inspectorTab(label string, target InspectorPane) {
	ui.Button(label).Style(s.Dynamic(func() s.Attr {
		active := sh.inspector.Get() == target
		bg := s.Palette.Surface
		border := s.Palette.Border
		textColor := s.Palette.TextMuted
		if active {
			bg = s.Palette.SurfacePressed
			border = s.Palette.Accent
			textColor = s.Palette.Text
		}
		return s.Of(
			s.Padding(2, 8),
			s.MinHeight(24),
			s.FontSize(11),
			s.Background(bg),
			s.BorderColor(border),
			s.TextColor(textColor),
		)
	})).OnClick(func() {
		sh.inspector.Set(target)
	})
}

func (sh *Shell) renderEditorPane() {
	editor.View(sh.editorState).Style(
		s.Grow(1),
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
	)
}

func (sh *Shell) renderDiffPane() {
	editor.DiffView(sh.diffState).Style(
		s.Grow(1),
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
	)
}

const defaultEditorSample = `package desktop

// NeoWarp ADE P0b native verification shell.
const (
	TitleBarHeight    = 34
	TerminalScrollMiB = 4
)
`

const defaultDiffOldSample = `package desktop

// Legacy baseline configuration.
const (
	TitleBarHeight    = 32
	TerminalScrollMiB = 10
	ImageLimit        = 0
)
`

const defaultDiffNewSample = `package desktop

// NeoWarp ADE P0b native verification baseline.
const (
	TitleBarHeight    = 34
	TerminalScrollMiB = 4
	ImageLimit        = -1
)
`
