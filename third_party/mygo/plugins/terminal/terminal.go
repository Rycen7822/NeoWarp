// Package terminal is a terminal for MyGo's native UI: a view that runs a
// shell, or any program, in a pseudo-terminal, with the terminal emulator
// of Ghostty, libghostty-vt, and draws it with package ui.
//
//	term, err := terminal.New(terminal.Options{})
//	...
//	mygo.NewWindow(mygo.WindowOptions{Title: "Terminal", Content: ui.View(func() {
//		terminal.View(term).Style(s.Width(s.Fill), s.Height(s.Fill)).Focus()
//	})})
//
// It does what terminals do: colors, styles and Unicode (wide characters,
// emoji, grapheme clusters), the scrollback with reflow on resize, the
// alternate screen of full-screen programs, the keyboard as legacy
// sequences or the Kitty keyboard protocol, mouse reporting, bracketed
// paste, focus reports, synchronized output, hyperlinks (OSC 8), titles,
// the working directory (OSC 7) and the clipboard (OSC 52, OSC 5522),
// which programs write through by default and read as Options.ClipboardRead
// allows. Selecting with the pointer copies as Ghostty does: a drag selects
// cells, a double click words and a triple click lines; Option (macOS) or
// Alt drags a rectangle.
//
// libghostty-vt is a native library loaded at run time, with no cgo: `mygo
// build` and `mygo dev` put the build this package binds into the app, and
// programs run without them, as with `go run` and `go test`, download it
// once into the user's cache. See LibraryPath.
package terminal

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/plugins/terminal/internal/pty"
	"github.com/egoist/mygo/plugins/terminal/internal/vt"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
)

const (
	// DefaultInputQueueLimit is the default byte cap on normal input/paste.
	DefaultInputQueueLimit = 1 << 20 // 1 MiB
	// DefaultQueryQueueLimit is the default byte cap on VT protocol replies.
	DefaultQueryQueueLimit = 64 << 10 // 64 KiB
	// defaultPriorityQueueLimit bounds interactive control keys (e.g. Ctrl-C).
	defaultPriorityQueueLimit = 16 << 10 // 16 KiB
	// defaultInputChunkSize caps normal queue chunks so priority keys preempt
	// large pastes without head-of-line blocking.
	defaultInputChunkSize = 4 << 10 // 4 KiB
	// defaultBlinkIdleTimeout matches ui's caret idle blink cutoff.
	defaultBlinkIdleTimeout = 30 * time.Second
)

// syncHoldTimeout is how long a synchronized update (mode 2026) holds frames.
var syncHoldTimeout = time.Second

var (
	// ErrTerminalClosed is returned when sending input to a closed terminal.
	ErrTerminalClosed = errors.New("terminal: closed")
	// ErrInputCanceled is returned when pending input is canceled.
	ErrInputCanceled = errors.New("terminal: input canceled")
	// ErrInputQueueFull is returned when a non-blocking write exceeds the cap.
	ErrInputQueueFull = errors.New("terminal: input queue full")
)

// Padding is the room around a terminal's grid, in DIPs (Options.Padding).
type Padding struct{ X, Y float32 }

// PaddingColor is what the padding around a terminal's grid shows
// (Options.PaddingColor), as Ghostty's window-padding-color.
type PaddingColor int

const (
	// PaddingBackground shows the terminal's background, or nothing when
	// it is Transparent.
	PaddingBackground PaddingColor = iota
	// PaddingExtend extends the backgrounds of the cells nearest to the
	// padding into it: a row's beside it, the top and the bottom rows'
	// above and below the grid, as Ghostty's extend: those of rows whose
	// every cell has a background of its own, as a full-screen program
	// painting its own background has, so that a shell's highlights, a
	// program's tabs or the box it draws keep to their cells. A lone
	// character in inverse video, as a program draws its own cursor,
	// keeps its background in its cell.
	PaddingExtend
	// PaddingExtendAlways extends the backgrounds of every row's cells
	// nearest to the padding, as Ghostty's extend-always, but for a lone
	// character in inverse video's.
	PaddingExtendAlways
)

// Options configure a terminal.
type Options struct {
	// Command is the program the terminal runs and its arguments. Empty
	// runs the user's shell as a login shell, as terminal apps do: $SHELL,
	// else /bin/zsh on macOS and /bin/sh elsewhere; PowerShell on Windows.
	Command []string
	// Dir is the working directory of the program: the user's home
	// directory when empty.
	Dir string
	// Env adds to the environment of the program, as "KEY=value". The
	// terminal sets TERM=xterm-256color and COLORTERM=truecolor, and LANG
	// to a UTF-8 locale when no locale is set, as when the app starts from
	// the Finder.
	Env []string
	// ShellIntegration marks a local zsh's prompt so resizing can clear its
	// old layout before zsh redraws it, including right and multiline prompts.
	// User startup files are sourced normally and are never modified. Other
	// local shells are unchanged. With Conn, the source must supply OSC 133
	// prompt markers and redraw its prompt on resize.
	ShellIntegration bool
	// Conn connects the terminal to something other than a program, such
	// as a remote shell: what the terminal reads from it shows, and what
	// is typed is written to it. Command, Dir and Env are then ignored. A
	// Conn with a method Resize(cols, rows int) error is told the size;
	// one with ResizePixels(cols, rows, cellWidth, cellHeight int) error
	// is told it with the size of a cell in pixels instead, which the
	// other end needs to answer a program's size queries and to read
	// pointer reports in pixels (mode 1016) as this terminal sends them.
	// A Conn with UseTheme(theme *Theme) error is told the colors the view
	// shows, for the other end to answer a program's questions about them
	// (Terminal.UseTheme).
	Conn io.ReadWriteCloser
	// ResizeByConn leaves the size of the screen to whoever reads Conn:
	// the view tells Conn the size it fits, with its Resize, and the
	// screen takes a size only as Terminal.Resize sets it. A client of a
	// server that keeps the session's terminal, as a multiplexer's, calls
	// Resize where the server's output says the server resized, so that
	// its screen lays out each byte at the size the server's did. Resized
	// at once, as the view resizes it otherwise, the screen would lay out
	// at the new size the output the program wrote for the one before,
	// which the server laid out at that one: a line would wrap here and
	// not there, and the program's next redraw, which moves the cursor
	// from where it thinks it is, would land elsewhere, as the server's
	// screen would show to the next client attaching.
	ResizeByConn bool
	// Cols, Rows, CellWidth, CellHeight set initial VT grid metrics when > 0.
	Cols, Rows            int
	CellWidth, CellHeight int
	// NoExitMessage leaves out the dim line the terminal writes on its
	// screen when the program ends, "[Process exited]" ("[Disconnected]"
	// with Conn), for an app that says so itself or closes the view.
	// OnExit, Done and ExitCode are the same either way.
	NoExitMessage bool

	// Font is the font of the text: the system's monospaced font at 13
	// DIPs when zero.
	Font Font
	// Theme sets the colors, and DarkTheme those in dark windows when set,
	// as Ghostty's theme = light:…,dark:… does (GhosttyTheme returns
	// Ghostty's themes). Without either, the terminal follows the window's
	// light or dark appearance, with LightTheme and DarkTheme. Until a
	// view shows the terminal, or UseTheme gives it other colors, programs
	// asking its colors get Theme's.
	Theme, DarkTheme *Theme
	// Cursor is the shape of the cursor, which programs may change, and
	// NoBlink keeps it from blinking unless a program asks it to.
	Cursor  CursorStyle
	NoBlink bool
	// CursorPainter, when set, paints the cursor in place of the view's
	// own, as an animated one does (SetCursorPainter changes it).
	CursorPainter CursorPainter
	// Scrollback is about how many bytes of output the terminal keeps above
	// the screen: 10 MB when zero, none when negative.
	Scrollback int
	// ScrollMultiplier scales how far the wheel and the touchpad scroll, as
	// Ghostty's mouse-scroll-multiplier. SetScrollMultiplier changes it.
	ScrollMultiplier ScrollMultiplier
	// OptionAsAlt makes Option on macOS the Alt key of programs (Meta),
	// rather than the key that types accented letters and symbols.
	OptionAsAlt bool
	// CopyOnSelect copies what the pointer selects as the selection
	// ends, and what Select All selects: CopyOnSelectClipboard to the
	// clipboard, as Ghostty's copy-on-select = clipboard. Ghostty's
	// primary, the selection clipboard of Linux, is not there: ui has
	// none. SetCopyOnSelect changes it.
	CopyOnSelect CopyOnSelect
	// Keybinds bind keys to actions over DefaultKeybinds, as Ghostty's
	// keybind option: a binding replaces the defaults of its key and
	// modifiers, and one to ActionNone unbinds them, so that the program
	// gets the key. NoDefaultKeybinds starts from none, as Ghostty's
	// keybind = clear. OnKey sees keys first; see View.
	Keybinds          []Keybind
	NoDefaultKeybinds bool
	// RightClick is what a secondary click does, as Ghostty's
	// right-click-action: show the context menu when zero. A program that
	// takes the mouse gets the click instead, unless Shift is held.
	RightClick RightClickAction
	// MiddleClickPaste pastes the clipboard on a middle-button press
	// through the same path as the paste keys and clears the selection.
	// A program that takes the mouse gets the click unless Shift is held.
	MiddleClickPaste bool
	// NoClipboardWrite keeps programs from writing to the clipboard (OSC
	// 52, OSC 5522), as Ghostty's clipboard-write = deny. Writes go
	// through unless it is set; reads are governed by ClipboardRead.
	NoClipboardWrite bool
	// ClipboardRead is what programs get when they read the clipboard
	// (OSC 52 with "?", OSC 5522): ClipboardDeny by default, so reads
	// stay refused — refused with EPERM for OSC 5522 — until an app opts
	// in, where Ghostty asks by default: a terminal that can ask needs a
	// view, and one nobody shows leaves reads pending. What a paste
	// offered a program is answered whatever the policy (see PasteData).
	ClipboardRead ClipboardAccess
	// Transparent leaves the terminal's background undrawn, so that what
	// is under the view shows through, as the window's material or an
	// element's translucent background, as Ghostty's background-opacity
	// does: cells with a background color of their own still draw it, and
	// so does the terminal a background a program set (OSC 11).
	// Give the theme the background the view shows on, which the text
	// under a block cursor takes.
	Transparent bool
	// Padding is the room around the grid, in DIPs, across (X) and down
	// (Y), as Ghostty's window-padding-x and window-padding-y: 6 across
	// and 4 down when zero; a negative value leaves none.
	Padding Padding
	// PaddingColor is what the padding shows, as Ghostty's
	// window-padding-color: the background (PaddingBackground, the zero
	// value), or the backgrounds of the cells nearest to it
	// (PaddingExtend, PaddingExtendAlways), so that a full-screen
	// program's colors reach the edges of the view.
	PaddingColor PaddingColor
	// MinimumContrast is the least contrast text has with its background,
	// as Ghostty's minimum-contrast: a WCAG ratio from 1 (none, as when
	// zero) to 21 (black on white). Text with less, as a program's light
	// gray on a light theme, darkens or lightens as little as reaches it,
	// keeping its hue. SetMinimumContrast changes it.
	MinimumContrast float32
	// NoLigatures disables font ligatures in the terminal grid so printable
	// ASCII runs can use direct glyph lookup without per-line shaping.
	NoLigatures bool
	// ImageLimit is the most bytes the images programs show take (the
	// Kitty graphics protocol), as Ghostty's image-storage-limit: 320 MB
	// when zero; a negative limit refuses images, for programs to show
	// something else.
	ImageLimit int64
	// InputQueueLimit bounds bytes buffered in the normal input/paste queue:
	// DefaultInputQueueLimit (1 MiB) when zero or negative.
	InputQueueLimit int
	// QueryQueueLimit bounds bytes buffered in the separate reserved queue
	// for VT protocol query responses: DefaultQueryQueueLimit (64 KiB) when
	// zero or negative.
	QueryQueueLimit int
	// OnQueryOverflow runs on a terminal goroutine when a VT protocol query
	// response is dropped atomically because the reserved query queue is full.
	OnQueryOverflow func(droppedBytes int)
	// DisconnectOnQueryFlood closes the terminal's PTY/Conn on protocol query
	// overflow rather than only rejecting the overflowing reply.
	DisconnectOnQueryFlood bool
	// BlinkIdleTimeout stops cursor blinking after this idle duration while
	// the window stays active, leaving the cursor steadily visible: 30s when
	// zero, disabled when negative.
	BlinkIdleTimeout time.Duration

	// OnTitle, OnExit, OnBell and OnNotify run on a goroutine of the
	// terminal when a program sets the title, when the program (or Conn)
	// ends, when it rings the bell, and when it asks for a desktop
	// notification (OSC 9, OSC 777). Calls to the terminal are safe in
	// them.
	OnTitle  func(title string)
	OnExit   func(code int)
	OnBell   func()
	OnNotify func(title, body string)
	// OnPasteStatus tells how a paste goes that a program reads itself
	// (mode 5522, see PasteData), on a goroutine of the terminal: offered,
	// then sending as the program reads, then sent; or not taken when the
	// program has not read it 5 seconds after the offer was written, as a
	// program that does not read pastes, or one far away over a slow link.
	// A paste of no text to a program that reads neither the clipboard nor
	// bracketed pastes, which pastes nothing, tells PasteNoText. An app
	// shows a large image's progress, or why nothing pasted, this way.
	OnPasteStatus func(p PasteProgress)
	// OnClipboardRequest asks the app before a program reads the
	// clipboard, when ClipboardRead is ClipboardAsk; without it the
	// terminal draws its own prompt in the view. It runs on the main
	// thread, with what the program asked for; Allow or Deny answers the
	// request, in the hook or later and from any goroutine, and the first
	// of them wins. A request the hook leaves unanswered stays pending,
	// as does a read of a terminal no view shows.
	OnClipboardRequest func(req ClipboardRequest)
	// OnCopy runs on the main thread after the terminal writes text to the
	// clipboard: the user's copy (ActionCopy's keys, the context menu, a
	// secondary click), a selection Options.CopyOnSelect copied, or a
	// program's (OSC 52), as by tells. An app may say so, as Ghostty's
	// app-notifications = clipboard-copy does with a toast.
	OnCopy func(text string, by CopySource)
	// OnSearch runs on the main thread as the status of the search
	// changes (Terminal.Search): as matches are found and selected, and
	// once the search ends, with a zero status. A find bar shows its
	// "1 of 3" this way.
	OnSearch func(s SearchStatus)
	// OnHoverLink runs on the main thread as the link Command (Control
	// elsewhere) is held over in the view changes, as HoveredLink tells
	// it: "" once there is none. An app shows a preview of the link with
	// it, over the view.
	OnHoverLink func(link string, path bool, at ui.Rect)

	// OpenLink takes what a Command+click (Control+click elsewhere)
	// opens: a hyperlink (OSC 8), a URL printed as text, or, only with
	// OpenLink set, a file path printed as text (absolute, ~/, ./ or ../,
	// one with a slash, a Windows one from its drive, as D:\dev\main.go,
	// or a file name with an extension), as printed, a :line:col suffix
	// included; a relative one is the program's, as of Dir. It runs on
	// the main thread and reports whether it opened the link; a hyperlink
	// or a URL it leaves, or every one when it is nil, opens with the
	// system (Context.OpenURL), and a path it leaves does nothing.
	OpenLink func(link string) bool
	// OnPaste sees a paste of the clipboard (ActionPaste's keys, a Paste
	// menu item, a secondary click with RightClickPaste) before the
	// program gets it, on the main thread, with every format the
	// clipboard holds, read as the paste starts. It reports whether it
	// took the paste; a paste taken sends nothing, as when an app uploads
	// the clipboard's files or image (d.Files, transfer.PNG) for a remote
	// program, then pastes their paths with Paste.
	OnPaste func(d transfer.Data) bool
	// OnDrop sees the paths of files dropped on the terminal before it
	// pastes them, escaped for a shell, on the main thread, and reports
	// whether it took the drop; a drop taken sends nothing, as when an app
	// uploads the files for a remote program, then pastes their paths
	// there with Paste.
	OnDrop func(paths []string) bool
	// OnKey sees a key press before Keybinds and before the terminal
	// encodes it, on the main thread, and reports whether it took the key;
	// a key taken sends nothing, neither the text it types nor its
	// release. Unlike a shortcut of an element around the view, which runs
	// with the next frame, it keeps its place among the keys typed after
	// it, as does what it sends with Send. A key that only types text may
	// come as its text alone, as on Linux, which OnKey does not see.
	OnKey func(mods ui.Modifiers, key ui.Key) bool
	// OnScroll sees the wheel scroll the view by whole rows, negative up
	// (a mouse wheel's notch is three, or on Windows as many as its "lines
	// to scroll" setting asks), before the terminal scrolls its
	// scrollback, on the main thread, and reports whether it took the
	// scroll; a scroll taken moves nothing. It
	// is not asked while a program takes the wheel: as the mouse, unless
	// Shift is held, or, on a full-screen program's screen, as arrow keys
	// (alternate scroll, which "\x1b[?1007l" turns off). It suits a Conn
	// whose history lives at the other end, as a remote multiplexer
	// streaming only its screen.
	OnScroll func(rows int) bool
	// OnZoom sees a zoom, on the main thread: the wheel with Control held
	// (Command on macOS), before OnScroll and a program that takes the
	// mouse, or a key bound to a font size action. It reports whether it
	// took the zoom, as an app that sizes all its text at once does; a
	// zoom it leaves, or every one without it, changes the terminal's font
	// size, a DIP a step, as Ghostty's increase_font_size:1 does, and back
	// to Font's size on a reset. Returning true from every zoom turns
	// zooming off.
	OnZoom func(z Zoom) bool
	// OnClear sees the user's clear on the main thread, before the
	// terminal clears: ClearScreen for ActionClearScreen's keys and the
	// context menu's Clear. It reports
	// whether it took the clear; a clear taken clears nothing here. A
	// terminal that shows a server's (see Mirror) takes it, for the
	// server's terminal to clear (Terminal.ClearScreen), which the next
	// frame shows: cleared here
	// alone, the server's frames, drawn from a screen still full, would
	// bring rows back wrong. It is not asked on a full-screen program's
	// screen, which ActionClearScreen leaves alone.
	OnClear func(c Clear) bool
}

// Clear is what the user clears (Options.OnClear).
type Clear int

const (
	// ClearScreen clears the scrollback and the screen above the cursor's
	// line (ActionClearScreen and the context menu's Clear,
	// Terminal.ClearScreen).
	ClearScreen Clear = iota
	// ClearScrollback clears the scrollback (Terminal.ClearScrollback).
	//
	// Deprecated: the context menu's Clear, which asked it as Clear
	// Scrollback, clears as ActionClearScreen does: OnClear is asked
	// ClearScreen.
	ClearScrollback
)

// CopySource is what copied text to the clipboard (Options.OnCopy).
type CopySource int

const (
	// CopyUser is the user's copy: ActionCopy's keys, the context menu's
	// Copy, or a secondary click that copies (RightClickCopy,
	// RightClickCopyOrPaste).
	CopyUser CopySource = iota
	// CopySelect is a selection Options.CopyOnSelect copied as it ended,
	// or as Select All made it.
	CopySelect
	// CopyProgram is a program's write to the clipboard (OSC 52).
	CopyProgram
)

// ClipboardAccess is what programs get when they read the clipboard
// (Options.ClipboardRead).
type ClipboardAccess int

const (
	// ClipboardDeny refuses a read: an empty clipboard for OSC 52, an
	// EPERM status for the Kitty protocol's OSC 5522. It is the zero
	// value, so reads stay refused until an app opts in.
	ClipboardDeny ClipboardAccess = iota
	// ClipboardAllow answers a read with what the clipboard holds.
	ClipboardAllow
	// ClipboardAsk asks the app first: Options.OnClipboardRequest when
	// set, else the terminal's own prompt in the view.
	ClipboardAsk
	// ClipboardForward leaves OSC 52 reads to the terminals that show
	// this one's Mirror frames, which pass them on: the terminal answering
	// is theirs, with their clipboard and their policy. This one answers
	// nothing, and refuses the Kitty protocol's reads (OSC 5522).
	ClipboardForward
)

// CursorStyle is the shape of the cursor.
type CursorStyle int

const (
	CursorBlock CursorStyle = iota
	CursorBar
	CursorUnderline
)

// ScrollMultiplier scales scrolling (Options.ScrollMultiplier), as
// Ghostty's mouse-scroll-multiplier = precision:…,discrete:….
type ScrollMultiplier struct {
	// Precision scales a touchpad's scrolling, and other scrolling by
	// distance: 1 when zero.
	Precision float32
	// Discrete is how many rows a notch of a mouse wheel scrolls: 3 when
	// zero. On Windows, which sends notches as lines of its "lines to
	// scroll" setting, it scales those as 3 would be the setting's.
	Discrete float32
}

// rows turns the DIPs a scroll event moved into the rows it scrolls, with
// cells ch DIPs high, on goos.
func (m ScrollMultiplier) rows(dy, ch float32, precise bool, goos string) float32 {
	if precise {
		if m.Precision > 0 {
			dy *= m.Precision
		}
		return dy / ch
	}
	rows := wheelRows(dy, goos)
	if m.Discrete > 0 {
		rows *= m.Discrete / 3
	}
	return rows
}

// CopyOnSelect is where a selection is copied as it ends
// (Options.CopyOnSelect).
type CopyOnSelect int

const (
	// CopyOnSelectNone copies nothing, as Ghostty's none.
	CopyOnSelectNone CopyOnSelect = iota
	// CopyOnSelectClipboard copies to the clipboard, as Ghostty's
	// clipboard.
	CopyOnSelectClipboard
)

// RightClickAction is what a secondary click does (Options.RightClick), as
// Ghostty's right-click-action.
type RightClickAction int

const (
	// RightClickContextMenu shows the context menu: Copy, Paste, Select
	// All and Clear.
	RightClickContextMenu RightClickAction = iota
	// RightClickPaste lets go of the selection and pastes.
	RightClickPaste
	// RightClickCopy copies the selection and lets go of it.
	RightClickCopy
	// RightClickCopyOrPaste copies the selection and lets go of it, or
	// pastes when there is none, as Windows Terminal's secondary click.
	RightClickCopyOrPaste
	// RightClickIgnore does nothing.
	RightClickIgnore
)

// Zoom is a change of the font's size the user asks for (Options.OnZoom).
type Zoom struct {
	// Steps is how many steps, larger positive: a notch of the wheel
	// rolled up, or a press of a key bound to ActionIncreaseFontSize, is
	// 1. A trackpad's moves add up to notches.
	Steps int
	// Reset asks for the size of Font back (ActionResetFontSize).
	Reset bool
}

// PasteStatus is how a paste a program reads itself goes (OnPasteStatus).
type PasteStatus int

const (
	// PasteOffered: the program was told what the paste holds.
	PasteOffered PasteStatus = iota
	// PasteSending: the program reads it, and Sent of Total went so far.
	PasteSending
	// PasteSent: all of it went.
	PasteSent
	// PasteNotTaken: the program has not read it 5 seconds after it was
	// offered. It may still, as long as no other paste comes.
	PasteNotTaken
	// PasteNoText: the paste had no text, as only an image, and the
	// program reads neither the clipboard nor bracketed pastes (mode
	// 2004), so nothing was pasted. A program that takes bracketed
	// pastes gets an empty one.
	PasteNoText
)

// PasteProgress is how a paste a program reads itself goes
// (OnPasteStatus).
type PasteProgress struct {
	Status PasteStatus
	// Sent and Total count the bytes of the reply written to the program,
	// encoded as the protocol sends them (base64 and its packets), for
	// PasteSending and PasteSent: Total is known once the program reads.
	Sent, Total int64
}

// ClipboardRequest is a program's read of the clipboard that the app is
// asked about (Options.OnClipboardRequest).
type ClipboardRequest struct {
	// Mimes are the MIME types the program asked for, in order of
	// preference; empty when it asked only for what is available.
	Mimes []string
	// List tells that it asked for the types available (the Kitty
	// protocol's targets listing), which is answered without asking.
	List bool
	// Primary is the selection clipboard of X11 (OSC 52's "s"/"p").
	Primary bool
	// Text is what the clipboard held as text when the request was seen,
	// for a prompt about it.
	Text string

	req *clipboardRequest
}

// Allow answers the request with what the clipboard holds.
func (r *ClipboardRequest) Allow() { r.answer(1) }

// Deny refuses the request.
func (r *ClipboardRequest) Deny() { r.answer(2) }

// answer records the first of Allow and Deny, from any goroutine, and
// asks for the frame that answers the request.
func (r *ClipboardRequest) answer(a int8) {
	if r == nil || r.req == nil {
		return
	}
	t := r.req.t
	t.mu.Lock()
	first := r.req.answer == 0
	if first {
		r.req.answer = a
	}
	t.mu.Unlock()
	if first {
		t.redraw()
	}
}

// Terminal is a terminal emulator and the program it runs. Its methods are
// safe from any goroutine.
type Terminal struct {
	opts Options
	in   inputQueue

	// quoting is how dropped files' paths are quoted, for the program's
	// shell.
	quoting quoting

	// painterGen counts the changes of Options.CursorPainter (t.mu).
	painterGen int

	// mu guards the emulator, which the reader changes and frames read.
	mu   sync.Mutex
	term *vt.Terminal
	// altScreen tracks alternate screen mode without acquiring t.mu.
	altScreen      atomic.Bool
	lastOutputNano atomic.Int64
	size           gridSize
	asked          gridSize // what the view last asked Conn for, with ResizeByConn
	events         events
	closed         bool
	clipOut        []string // what programs copied, for the view to write

	// input follows ConPTY's win32-input-mode (DEC private mode 9001),
	// which keys are sent in while it is on (encodeWin32Key).
	input win32InputMode
	// prompt is guarded by mu too; shellDir is immutable after New and removed
	// once the program exits, including a terminal closed before it starts.
	prompt   promptTracker
	shellDir string

	// clipForward are reads of the clipboard for a Mirror to pass on, with
	// ClipboardForward: whether each is of the primary selection. The
	// first Mirror to frame takes them, as one terminal answers a read.
	clipForward []bool
	// mirrors are the terminal's Mirrors, each of which passes on what
	// programs copy.
	mirrors []*Mirror
	// clipReads are reads of the clipboard waiting for the main thread to
	// answer them: a frame takes them, reads the clipboard and writes the
	// reply (see view.answerReads).
	clipReads []*clipboardRequest
	// offer is what the last paste offered a program that reads the
	// clipboard itself (mode 5522), until it reads it; replying tells
	// that what WritePTY gets next is the reply to its read, which it
	// sends in pieces that report their progress. The answers of reads
	// the main thread writes hold t.mu too (view.finishRead).
	offer    *pasteOffer
	replying bool
	// binds are the keys bound to actions; fontSize is the size zooms
	// set, 0 for the font's.
	binds    []Keybind
	fontSize float32
	// src is the program's pseudo-terminal, or Conn: nil until the
	// program starts, from launch, its options.
	src    io.ReadWriteCloser
	proc   *pty.PTY
	launch *pty.Options
	timer  *time.Timer // starts the program when no view does
	// fg is the process group last seen in the foreground of proc's
	// terminal (see resetLeftModes).
	fg int

	srcOnce sync.Once
	srcErr  error
	// connMu guards the size and the theme Conn is told, from a goroutine
	// at a time, and those it was told.
	connMu               sync.Mutex
	connSize, connSent   gridSize
	connTheme, themeSent *Theme
	connBusy             bool

	// rmu guards what frames draw from: the render state, which a
	// program's synchronized update (mode 2026) holds.
	rmu       sync.Mutex
	rs        *vt.RenderState
	held      bool
	heldSince time.Time

	draw     atomic.Pointer[func()] // asks for a frame of the view
	done     chan struct{}
	doneOnce sync.Once
	code     atomic.Int64

	// find is the search, while one goes (Search).
	find search

	// curTheme is the view's theme, for the program's questions; t.mu
	// guards it. v is the view's state, on the main thread.
	curTheme *Theme
	v        *view

	// Configured limits and Mirror event-driven / diagnostic state (t.mu).
	scrollbackLimit  int
	imageLimit       int64
	mirrorGen        uint64
	rsEpoch          uint64
	syncTimer        *time.Timer
	mirrorFrames     uint64
	mirrorCleanSkips uint64
	mirrorRestarts   uint64
	mirrorBytes      uint64
}

// NativeHandleCounts holds process-wide live libghostty-vt FFI handle counts
// managed by package terminal.
type NativeHandleCounts struct {
	Terminals     int64
	RenderStates  int64
	KeyEncoders   int64
	MouseEncoders int64
	Gestures      int64
}

// Total returns the sum of all active tracked native handles.
func (h NativeHandleCounts) Total() int64 {
	return h.Terminals + h.RenderStates + h.KeyEncoders + h.MouseEncoders + h.Gestures
}

var (
	liveTerminals     atomic.Int64
	liveRenderStates  atomic.Int64
	liveKeyEncoders   atomic.Int64
	liveMouseEncoders atomic.Int64
	liveGestures      atomic.Int64
)

// NativeHandleStats returns live package-wide native libghostty-vt handle
// reference counts for leak detection and diagnostics.
func NativeHandleStats() NativeHandleCounts {
	return NativeHandleCounts{
		Terminals:     liveTerminals.Load(),
		RenderStates:  liveRenderStates.Load(),
		KeyEncoders:   liveKeyEncoders.Load(),
		MouseEncoders: liveMouseEncoders.Load(),
		Gestures:      liveGestures.Load(),
	}
}

func newTrackedTerminal(cols, rows int, fx vt.Effects) (*vt.Terminal, error) {
	term, err := vt.NewTerminal(cols, rows, fx)
	if err != nil {
		return nil, err
	}
	liveTerminals.Add(1)
	return term, nil
}

func freeTrackedTerminal(term *vt.Terminal) {
	if term != nil {
		term.Free()
		liveTerminals.Add(-1)
	}
}

func newTrackedRenderState() (*vt.RenderState, error) {
	rs, err := vt.NewRenderState()
	if err != nil {
		return nil, err
	}
	liveRenderStates.Add(1)
	return rs, nil
}

func freeTrackedRenderState(rs *vt.RenderState) {
	if rs != nil {
		rs.Free()
		liveRenderStates.Add(-1)
	}
}

func newTrackedKeyEncoder() (*vt.KeyEncoder, error) {
	e, err := vt.NewKeyEncoder()
	if err != nil {
		return nil, err
	}
	liveKeyEncoders.Add(1)
	return e, nil
}

func freeTrackedKeyEncoder(e *vt.KeyEncoder) {
	if e != nil {
		e.Free()
		liveKeyEncoders.Add(-1)
	}
}

func newTrackedMouseEncoder() (*vt.MouseEncoder, error) {
	e, err := vt.NewMouseEncoder()
	if err != nil {
		return nil, err
	}
	liveMouseEncoders.Add(1)
	return e, nil
}

func freeTrackedMouseEncoder(e *vt.MouseEncoder) {
	if e != nil {
		e.Free()
		liveMouseEncoders.Add(-1)
	}
}

func newTrackedGesture(interval uint64, dragPx float64) (*vt.Gesture, error) {
	g, err := vt.NewGesture(interval, dragPx)
	if err != nil {
		return nil, err
	}
	liveGestures.Add(1)
	return g, nil
}

func freeTrackedGesture(g *vt.Gesture, term *vt.Terminal) {
	if g != nil {
		g.Free(term)
		liveGestures.Add(-1)
	}
}

// Diagnostics is a point-in-time snapshot of a Terminal's queues, scrollback,
// Mirror subscribers, view caches, and active native FFI handle ref counts.
type Diagnostics struct {
	// Normal input/paste queue metrics.
	InputQueueBytes       int
	InputQueueItems       int
	InputQueueLimit       int
	InputHighWaterBytes   int
	InputPendingBytes     int
	InputBackpressureWait uint64
	InputDroppedCount     uint64
	InputDroppedBytes     uint64
	InputCanceledBytes    uint64

	// Interactive priority control-key lane metrics.
	PriorityQueueBytes int
	PriorityQueueItems int
	PriorityQueueLimit int

	// Reserved VT protocol query response queue metrics.
	QueryQueueBytes     int
	QueryQueueItems     int
	QueryQueueLimit     int
	QueryHighWaterBytes int
	QueryDroppedCount   uint64
	QueryDroppedBytes   uint64

	// Scrollback and terminal dimensions.
	ScrollbackRows  int
	ScrollbackLimit int
	Cols            int
	Rows            int
	ImageLimit      int64
	Closed          bool

	// Mirror subscriber metrics.
	MirrorCount         int
	MirrorFramesEmitted uint64
	MirrorCleanSkips    uint64
	MirrorFullRestarts  uint64
	MirrorBytesEmitted  uint64

	// View attachment and cache metrics.
	ViewAttached      bool
	ViewShapedEntries int
	ViewLineCaches    int
	ViewSpareCaches   int
	ViewBitmapCaches  int

	// Active native libghostty-vt handle counts owned by this Terminal.
	ActiveTerminals     int
	ActiveRenderStates  int
	ActiveKeyEncoders   int
	ActiveMouseEncoders int
	ActiveGestures      int
	ActiveSearches      int
	ActiveNativeHandles int
}

// gridSize is the size of the screen in cells and of a cell in pixels.
type gridSize struct{ cols, rows, cellW, cellH int }

// events are what a program did while the reader wrote its output, for
// the callbacks, which run once the lock is released.
type events struct {
	title             bool
	bells             int
	notify            [][2]string
	queryOverflow     bool
	queryDroppedBytes int
}

// New makes a terminal running opts.Command, or connected to opts.Conn.
// The program starts once a view shows the terminal, at the size of the
// view, or half a second later at 80×24 when none does.
func New(opts Options) (*Terminal, error) {
	if err := Load(); err != nil {
		return nil, err
	}
	opts.Font.Features = append([]string(nil), opts.Font.Features...)
	t := &Terminal{opts: opts, done: make(chan struct{})}
	t.in.configure(opts.InputQueueLimit, opts.QueryQueueLimit)
	t.binds = keybinds(&opts)
	initCols, initRows := opts.Cols, opts.Rows
	if initCols <= 0 {
		initCols = 80
	}
	if initRows <= 0 {
		initRows = 24
	}
	initCellW, initCellH := opts.CellWidth, opts.CellHeight
	if initCellW <= 0 {
		initCellW = 8
	}
	if initCellH <= 0 {
		initCellH = 16
	}
	t.size = gridSize{initCols, initRows, initCellW, initCellH}
	var err error
	t.term, err = newTrackedTerminal(initCols, initRows, vt.Effects{
		WritePTY: func(p []byte) {
			if !t.replying {
				if !t.in.pushQuery(p) {
					t.events.queryOverflow = true
					t.events.queryDroppedBytes += len(p)
				}
				return
			}
			t.replying = false
			t.sendReply(p)
		},
		Bell:         func() { t.events.bells++ },
		TitleChanged: func() { t.events.title = true },
		RenderHold:   t.renderHold,
		Clipboard: func(text string, primary bool) bool {
			if primary || t.opts.NoClipboardWrite {
				return false
			}
			t.clipOut = queue(t.clipOut, text)
			for _, m := range t.mirrors {
				m.clipOut = queue(m.clipOut, text)
			}
			t.redraw()
			return true
		},
		ClipboardRead: t.clipboardRead,
		Size:          func() (int, int, int, int) { return t.size.cols, t.size.rows, t.size.cellW, t.size.cellH },
		Dark:          func() bool { return t.curTheme == nil || t.curTheme.dark() },
		Notify: func(title, body string) {
			t.events.notify = append(t.events.notify, [2]string{title, body})
		},
	})
	if err != nil {
		return nil, err
	}
	t.term.SetTerminfoName("xterm-256color")
	switch {
	case opts.ImageLimit == 0:
		t.imageLimit = 320 << 20
		t.term.SetImageLimit(320 << 20)
	case opts.ImageLimit > 0:
		t.imageLimit = opts.ImageLimit
		t.term.SetImageLimit(uint64(opts.ImageLimit))
	default:
		t.imageLimit = opts.ImageLimit
	}
	// Grapheme clusters take the cells of their width, as in Ghostty:
	// emoji with modifiers and joined emoji take two.
	t.term.SetModeDefault(vt.ModeGraphemes, true)
	switch {
	case opts.Scrollback < 0:
		t.scrollbackLimit = 0
		t.term.SetScrollback(0)
	case opts.Scrollback > 0:
		t.scrollbackLimit = opts.Scrollback
		t.term.SetScrollback(opts.Scrollback)
	default:
		t.scrollbackLimit = 10 << 20
		t.term.SetScrollback(10 << 20)
	}
	t.term.SetDefaultCursor(vtCursor(opts.Cursor), !opts.NoBlink)
	if t.rs, err = newTrackedRenderState(); err != nil {
		freeTrackedTerminal(t.term)
		t.term = nil
		return nil, err
	}
	// Programs asking the colors before a view shows the terminal, or in
	// one no view shows, get the theme asked for.
	t.UseTheme(opts.Theme)
	if opts.Conn != nil {
		t.src = opts.Conn
		t.quoting = quotingFor(runtime.GOOS, "")
		if opts.ShellIntegration {
			t.term.Write([]byte(promptRedraw))
		}
		t.run()
		return t, nil
	}
	path, args, err := command(opts.Command)
	if err != nil {
		freeTrackedRenderState(t.rs)
		freeTrackedTerminal(t.term)
		return nil, err
	}
	t.quoting = quotingFor(runtime.GOOS, path)
	dir := opts.Dir
	if dir == "" {
		dir, _ = os.UserHomeDir()
	}
	t.launch = &pty.Options{Path: path, Args: args, Dir: dir, Env: environment(opts.Env)}
	if opts.ShellIntegration && filepath.Base(path) == "zsh" {
		t.launch.Env, t.shellDir, err = zshEnvironment(t.launch.Env)
		if err != nil {
			freeTrackedRenderState(t.rs)
			freeTrackedTerminal(t.term)
			return nil, err
		}
		t.term.Write([]byte(promptRedraw))
	} else {
		// Other shells may not redraw their prompts: theirs stay.
		t.opts.ShellIntegration = false
	}
	if runtime.GOOS == "windows" {
		// ConPTY keeps a screen of its own, which a resize pulling rows
		// back from the scrollback would disagree with.
		t.term.SetResizePullBack(false)
	}
	// The program starts once a view knows the size of the screen, so
	// that it draws its first screen at that size; a terminal no view
	// shows starts after half a second, at 80×24.
	t.mu.Lock()
	t.timer = time.AfterFunc(500*time.Millisecond, func() {
		t.mu.Lock()
		o := t.launch
		t.launch = nil
		t.mu.Unlock()
		t.start(o)
	})
	t.mu.Unlock()
	return t, nil
}

// run reads the output and writes the input of the program, or Conn.
func (t *Terminal) run() {
	go t.read()
	go t.in.run(t.src)
}

// start starts the program of launch, which the caller took, in a
// pseudo-terminal of the screen's size.
func (t *Terminal) start(o *pty.Options) {
	if o == nil {
		return
	}
	t.mu.Lock()
	s := t.size
	t.mu.Unlock()
	o.Cols, o.Rows, o.Width, o.Height = s.cols, s.rows, s.cols*s.cellW, s.rows*s.cellH
	proc, err := pty.Start(*o)
	if err != nil {
		t.write([]byte("\x1b[31m" + err.Error() + "\x1b[0m"))
		t.code.Store(-1)
		t.finish()
		return
	}
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		proc.Close()
		t.finish()
		return
	}
	t.proc, t.src = proc, proc
	if t.size != s {
		// Resized while it started.
		proc.Resize(t.size.cols, t.size.rows, t.size.cols*t.size.cellW, t.size.rows*t.size.cellH)
	}
	t.mu.Unlock()
	go func() {
		code, _ := proc.Wait()
		t.code.Store(int64(code))
		// What the program wrote before exiting is still to be read; then
		// hang up whatever else has the terminal, as terminal apps do.
		select {
		case <-t.done:
		case <-time.After(100 * time.Millisecond):
			proc.Close()
		}
	}()
	t.run()
}

// command returns the program to run and its arguments, with args[0] its
// name: the user's shell as a login shell ("-zsh") when cmd is empty.
func command(cmd []string) (path string, args []string, err error) {
	if len(cmd) > 0 {
		path, err = exec.LookPath(cmd[0])
		if err != nil {
			return "", nil, err
		}
		return path, cmd, nil
	}
	if runtime.GOOS == "windows" {
		for _, name := range []string{"pwsh.exe", "powershell.exe", os.Getenv("COMSPEC"), "cmd.exe"} {
			if p, err := exec.LookPath(name); name != "" && err == nil {
				return p, []string{name}, nil
			}
		}
		return "", nil, errors.New("terminal: no shell found")
	}
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/sh"
		if runtime.GOOS == "darwin" {
			shell = "/bin/zsh"
		}
	}
	return shell, []string{"-" + filepath.Base(shell)}, nil
}

// environment returns the environment of the program: this process's with
// the terminal's variables and extra.
func environment(extra []string) []string {
	env := os.Environ()
	set := func(kv string) {
		k, _, _ := strings.Cut(kv, "=")
		for i, e := range env {
			if strings.HasPrefix(e, k+"=") {
				env[i] = kv
				return
			}
		}
		env = append(env, kv)
	}
	set("TERM=xterm-256color")
	set("COLORTERM=truecolor")
	if runtime.GOOS != "windows" && os.Getenv("LANG") == "" && os.Getenv("LC_ALL") == "" && os.Getenv("LC_CTYPE") == "" {
		set("LANG=en_US.UTF-8")
	}
	for _, kv := range extra {
		set(kv)
	}
	return env
}

// read processes the program's output until it ends.
func (t *Terminal) read() {
	buf := make([]byte, 64<<10)
	for {
		n, err := t.src.Read(buf)
		if n > 0 {
			t.write(buf[:n])
		}
		if err != nil {
			break
		}
	}
	t.ended()
}

// write processes output, then runs the callbacks of what it did.
func (t *Terminal) write(p []byte) {
	t.mu.Lock()
	var ev events
	var title string
	var mirrorCBs []func()
	if t.term != nil && !t.closed {
		if t.opts.ShellIntegration {
			t.prompt.feed(p)
		}
		t.resetLeftModes()
		if runtime.GOOS == "windows" {
			t.input.track(p)
		}
		t.term.Write(p)
		t.lastOutputNano.Store(time.Now().UnixNano())
		t.altScreen.Store(t.term.AltScreen())
		ev, t.events = t.events, events{}
		if ev.title {
			title = t.term.Title()
		}
		mirrorCBs = t.notifyMirrorsLocked()
	}
	t.mu.Unlock()
	t.fire(ev, title)
	runMirrorCallbacks(mirrorCBs)
	t.redraw()
}

// leftModes turns off what a program asks of the terminal for itself, as
// a full-screen one does: reports of the mouse, of focus and of keys in
// the kitty keyboard protocol or with modifyOtherKeys, and a hidden
// cursor. The shell's own bracketed pastes stay.
const leftModes = "\x1b[?9;1000;1002;1003;1004;1005;1006;1015;1016l\x1b[=0;1u\x1b[>4;0m\x1b[?25h"

// resetLeftModes turns off leftModes when the program's shell takes its
// terminal back from a job, which a program killed (or crashed) leaves on:
// otherwise the shell gets the mouse's and keys' reports as text. A job
// that ends well turned them off already. It runs with t.mu held, before
// the output that follows, so that the shell sets what it wants again.
func (t *Terminal) resetLeftModes() {
	if t.proc == nil {
		return
	}
	fg := t.proc.Foreground()
	if fg == 0 {
		return
	}
	if fg != t.fg && fg == t.proc.Pid() && t.fg != 0 {
		t.term.Write([]byte(leftModes))
	}
	t.fg = fg
}

func (t *Terminal) fire(ev events, title string) {
	o := &t.opts
	if ev.title && o.OnTitle != nil {
		o.OnTitle(title)
	}
	for range ev.bells {
		if o.OnBell != nil {
			o.OnBell()
		}
	}
	for _, n := range ev.notify {
		if o.OnNotify != nil {
			o.OnNotify(n[0], n[1])
		}
	}
	if ev.queryOverflow {
		if o.OnQueryOverflow != nil {
			o.OnQueryOverflow(ev.queryDroppedBytes)
		}
		if o.DisconnectOnQueryFlood {
			t.closeSrc()
		}
	}
}

// ended marks the program ended, once its output did.
func (t *Terminal) ended() {
	t.closeSrc()
	if t.proc != nil {
		code, _ := t.proc.Wait()
		t.code.Store(int64(code))
	}
	t.mu.Lock()
	var mirrorCBs []func()
	if t.term != nil && !t.closed && !t.opts.NoExitMessage {
		msg := "[Process exited]"
		if code := t.code.Load(); code != 0 {
			msg = fmt.Sprintf("[Process exited with code %d]", code)
		}
		if t.opts.Conn != nil {
			msg = "[Disconnected]"
		}
		if x, _ := t.term.Cursor(); x > 0 {
			msg = "\r\n" + msg
		}
		t.term.Write([]byte("\x1b[0;2m" + msg + "\x1b[0m"))
		mirrorCBs = t.notifyMirrorsLocked()
	}
	t.mu.Unlock()
	runMirrorCallbacks(mirrorCBs)
	t.finish()
}

// finish closes Done and calls OnExit, once.
func (t *Terminal) finish() {
	t.doneOnce.Do(func() {
		if t.shellDir != "" {
			os.RemoveAll(t.shellDir)
		}
		close(t.done)
		t.in.close()
		if t.opts.OnExit != nil {
			t.opts.OnExit(int(t.code.Load()))
		}
		t.redraw()
	})
}

// Done is closed once the program exited (or Conn ended).
func (t *Terminal) Done() <-chan struct{} { return t.done }

// ExitCode returns the exit code of the program once it exited: 128 plus
// the signal's number for a program a signal killed, -1 for one that
// could not start.
func (t *Terminal) ExitCode() int { return int(t.code.Load()) }

// Title returns the title the program set (OSC 0, OSC 2).
func (t *Terminal) Title() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.term == nil {
		return ""
	}
	return t.term.Title()
}

// Dir returns the working directory the shell reported (OSC 7, which the
// shells of macOS report), or "".
func (t *Terminal) Dir() string {
	t.mu.Lock()
	pwd := ""
	if t.term != nil {
		pwd = t.term.Pwd()
	}
	t.mu.Unlock()
	return fileURLPath(pwd)
}

// SetFont changes the font, as Options.Font, and the size a reset zooms
// back to; the font takes its size, as zooming did not happen.
func (t *Terminal) SetFont(f Font) {
	f.Features = append([]string(nil), f.Features...)
	t.mu.Lock()
	t.opts.Font, t.fontSize = f, 0
	t.mu.Unlock()
	t.redraw()
}

// font returns the font, at the size zooms set; t.mu is held.
func (t *Terminal) font() Font {
	f := t.opts.Font
	if t.fontSize > 0 {
		f.Size = t.fontSize
	}
	return f
}

// zoom changes the font's size as z asks, a DIP a step, from 1 DIP, as
// Ghostty does.
func (t *Terminal) zoom(z Zoom) {
	t.mu.Lock()
	switch {
	case z.Reset:
		t.fontSize = 0
	case z.Steps != 0:
		f := t.font()
		size := f.key(1).size
		t.fontSize = max(size+float32(z.Steps), 1)
	}
	t.mu.Unlock()
	t.redraw()
}

// SetCopyOnSelect changes where a selection is copied as it ends, as
// Options.CopyOnSelect, as when the user changes a setting.
func (t *Terminal) SetCopyOnSelect(c CopyOnSelect) {
	t.mu.Lock()
	t.opts.CopyOnSelect = c
	t.mu.Unlock()
}

// SetScrollMultiplier changes how far the wheel and the touchpad scroll,
// as Options.ScrollMultiplier.
func (t *Terminal) SetScrollMultiplier(m ScrollMultiplier) {
	t.mu.Lock()
	t.opts.ScrollMultiplier = m
	t.mu.Unlock()
}

// SetMinimumContrast changes the least contrast of text with its
// background, as Options.MinimumContrast.
func (t *Terminal) SetMinimumContrast(ratio float32) {
	t.mu.Lock()
	t.opts.MinimumContrast = ratio
	t.mu.Unlock()
	t.redraw()
}

// SetNoLigatures toggles font ligatures on the terminal grid and redraws.
func (t *Terminal) SetNoLigatures(off bool) {
	t.mu.Lock()
	t.opts.NoLigatures = off
	t.mu.Unlock()
	t.redraw()
}

// SetCursor updates the default cursor shape live and redraws.
func (t *Terminal) SetCursor(style CursorStyle) {
	t.mu.Lock()
	t.opts.Cursor = style
	if t.term != nil && !t.closed {
		t.term.SetDefaultCursor(vtCursor(style), !t.opts.NoBlink)
	}
	t.mu.Unlock()
	t.redraw()
}

// SetNoBlink updates the default cursor blink policy live and redraws.
func (t *Terminal) SetNoBlink(noBlink bool) {
	t.mu.Lock()
	t.opts.NoBlink = noBlink
	if t.term != nil && !t.closed {
		t.term.SetDefaultCursor(vtCursor(t.opts.Cursor), !noBlink)
	}
	t.mu.Unlock()
	t.redraw()
}

// SetOptionAsAlt updates macOS Option-as-Alt encoding live.
func (t *Terminal) SetOptionAsAlt(v bool) {
	t.mu.Lock()
	t.opts.OptionAsAlt = v
	t.mu.Unlock()
}

// SetMiddleClickPaste updates middle-click paste handling live.
func (t *Terminal) SetMiddleClickPaste(v bool) {
	t.mu.Lock()
	t.opts.MiddleClickPaste = v
	t.mu.Unlock()
}

// SetRightClickAction updates secondary-click behavior live.
func (t *Terminal) SetRightClickAction(a RightClickAction) {
	t.mu.Lock()
	t.opts.RightClick = a
	t.mu.Unlock()
}

// SetClipboardPolicy updates OSC 52/5522 clipboard write/read permissions live.
func (t *Terminal) SetClipboardPolicy(noWrite bool, read ClipboardAccess) {
	t.mu.Lock()
	t.opts.NoClipboardWrite = noWrite
	t.opts.ClipboardRead = read
	t.mu.Unlock()
}

// SetShowExitMessage toggles the dim process-exit banner live.
func (t *Terminal) SetShowExitMessage(show bool) {
	t.mu.Lock()
	t.opts.NoExitMessage = !show
	t.mu.Unlock()
}

// SetKeybinds replaces custom terminal keybindings live.
func (t *Terminal) SetKeybinds(binds []Keybind, noDefaults bool) {
	t.mu.Lock()
	t.opts.Keybinds = append([]Keybind(nil), binds...)
	t.opts.NoDefaultKeybinds = noDefaults
	t.binds = keybinds(&t.opts)
	t.mu.Unlock()
}

// UseTheme gives a terminal no view shows the colors of one that does, as
// a server's for the window showing its session: programs asking the
// colors (OSC 4, 10, 11, 12), or whether they are dark (CSI ? 996 n), get
// them. A view's own theme takes over in a terminal it shows.
func (t *Terminal) UseTheme(theme *Theme) {
	t.mu.Lock()
	if theme == nil || t.term == nil {
		t.mu.Unlock()
		return
	}
	theme.apply(t.term)
	t.schemeChanged(t.curTheme, theme)
	t.curTheme = theme
	mirrorCBs := t.notifyMirrorsLocked()
	t.mu.Unlock()
	runMirrorCallbacks(mirrorCBs)
}

// schemeChanged tells a program that asked to be told (mode 2031) that the
// colors went from light to dark or back, from old to theme, as Ghostty
// does; t.mu is held.
func (t *Terminal) schemeChanged(old, theme *Theme) {
	if old == nil || old == theme || old.dark() == theme.dark() || !t.term.Mode(vt.ModeColorScheme) {
		return
	}
	n := 2
	if theme.dark() {
		n = 1
	}
	t.in.pushQuery([]byte(fmt.Sprintf("\x1b[?997;%dn", n)))
}

// SetTheme changes the colors, as Options.Theme and DarkTheme.
func (t *Terminal) SetTheme(theme, dark *Theme) {
	t.mu.Lock()
	t.opts.Theme, t.opts.DarkTheme = theme, dark
	t.mu.Unlock()
	t.redraw()
}

// Size returns the size of the screen in cells.
func (t *Terminal) Size() (cols, rows int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.size.cols, t.size.rows
}

// Text returns the text of the screen and its scrollback, with the lines a
// program's long output wrapped joined.
func (t *Terminal) Text() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.term == nil {
		return ""
	}
	return t.term.Text()
}

// Resize sets the size of the screen in cells, for a terminal no view
// shows, as one a server keeps for a session while no window does: a view
// sets the size of the terminal it shows.
func (t *Terminal) Resize(cols, rows int) {
	t.mu.Lock()
	cbs := t.resize(gridSize{max(cols, 1), max(rows, 1), t.size.cellW, t.size.cellH})
	t.mu.Unlock()
	runMirrorCallbacks(cbs)
}

// ResizePixels is Resize with the size of a cell in pixels, for a terminal
// no view shows that stands for one that does, as a server's for the
// window showing its session: programs asking the size in pixels get it,
// and it is what pointer reports in pixels (mode 1016) count in. A zero
// cell size keeps the one before.
func (t *Terminal) ResizePixels(cols, rows, cellWidth, cellHeight int) {
	t.mu.Lock()
	if cellWidth <= 0 || cellHeight <= 0 {
		cellWidth, cellHeight = t.size.cellW, t.size.cellH
	}
	cbs := t.resize(gridSize{max(cols, 1), max(rows, 1), cellWidth, cellHeight})
	t.mu.Unlock()
	runMirrorCallbacks(cbs)
}

// Snapshot returns what the terminal shows as escape sequences: its
// scrollback and screen with their styles, the cursor and the modes
// programs set. Fed to a new terminal of the same size, it shows the same,
// as a terminal attaching again to a session a server keeps.
func (t *Terminal) Snapshot() []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.term == nil {
		return nil
	}
	return t.term.VT()
}

// Send sends data to the program as if typed. Interactive control sequences
// (such as Ctrl-C) route through the priority lane so they preempt pending
// bulk pastes. Large payloads stream in bounded chunks without blocking the
// caller.
func (t *Terminal) Send(data []byte) {
	if len(data) == 0 {
		return
	}
	if isPriorityControl(data) {
		t.in.pushPriority(data)
		return
	}
	t.in.pushNormal(data)
}

// SendPriority enqueues an interactive control sequence ahead of normal and
// bulk-paste traffic. It never blocks and returns false only if closed or if
// the priority lane is full.
func (t *Terminal) SendPriority(data []byte) bool {
	if len(data) == 0 {
		return true
	}
	return t.in.pushPriority(data)
}

// SendContext writes data in bounded chunks through the normal input queue,
// applying cancelable backpressure when the queue reaches InputQueueLimit.
// It never holds the VT lock while waiting and returns immediately if ctx is
// canceled, CancelInput is called, or the terminal closes.
func (t *Terminal) SendContext(ctx context.Context, data []byte) error {
	if len(data) == 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if isPriorityControl(data) {
		if !t.in.pushPriority(data) {
			if t.in.isClosed() {
				return ErrTerminalClosed
			}
			return ErrInputQueueFull
		}
		return nil
	}
	return t.in.pushContext(ctx, data)
}

// PasteContext encodes text (using bracketed paste when active) and streams
// it through SendContext with cancelable backpressure.
func (t *Terminal) PasteContext(ctx context.Context, text string) error {
	if text == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	t.mu.Lock()
	if t.term == nil || t.closed {
		t.mu.Unlock()
		return ErrTerminalClosed
	}
	bracketed := t.term.Mode(vt.ModeBracketedPaste)
	t.term.ScrollToBottom()
	t.mu.Unlock()
	data := vt.EncodePaste(text, bracketed)
	t.redraw()
	var trailer []byte
	if bracketed && bytes.HasSuffix(data, []byte("\x1b[201~")) {
		data = data[:len(data)-len("\x1b[201~")]
		trailer = []byte("\x1b[201~")
	}
	return t.in.pushContextWithTrailer(ctx, data, trailer)
}

// HasPendingInput reports whether normal input or a chunked send is queued.
func (t *Terminal) HasPendingInput() bool {
	return t.in.hasPending()
}

// CancelInput cancels any in-progress chunked paste and discards buffered
// normal input queue bytes, returning the total number of bytes canceled.
// Priority control keys and VT protocol replies are preserved.
func (t *Terminal) CancelInput() int64 {
	return t.in.cancelPending()
}

// Feed shows data as if the program wrote it: text and escape sequences.
func (t *Terminal) Feed(data []byte) { t.write(data) }

// ClearScreen clears the scrollback and the screen above the cursor's line,
// which moves to the top, as ActionClearScreen does and Kitty's
// clear_terminal to_cursor: the prompt the shell shows stays, and the
// shell, which moves its cursor from where it is, goes on drawing there. A
// full-screen program's screen, which this would break, is left alone, as
// in Ghostty; it reports whether it cleared. A server calls it for a
// window that shows its terminal (Options.OnClear).
func (t *Terminal) ClearScreen() bool {
	t.mu.Lock()
	if t.term == nil || t.term.AltScreen() {
		t.mu.Unlock()
		return false
	}
	t.term.SetSelection(nil)
	t.term.ScrollToBottom()
	x, y := t.term.Cursor()
	seq := "\x1b[3J"
	if y > 0 {
		// Delete the rows above the cursor's from the top, then put the
		// cursor back on its line, now the first.
		seq += "\x1b[H\x1b[" + strconv.Itoa(y) + "M\x1b[1;" + strconv.Itoa(x+1) + "H"
	}
	// Under the lock, so that no output comes between the cursor read and
	// the rows deleted.
	t.term.Write([]byte(seq))
	proc := t.proc
	mirrorCBs := t.notifyMirrorsLocked()
	t.mu.Unlock()
	if proc != nil {
		// ConPTY's console clears its own screen too, else it draws its
		// next frames with the prompt where it was.
		proc.ClearScreen()
	}
	runMirrorCallbacks(mirrorCBs)
	t.redraw()
	return true
}

// ClearScrollback clears the scrollback, leaving the screen as it is.
func (t *Terminal) ClearScrollback() { t.write([]byte("\x1b[3J")) }

// LastOutputAt returns the timestamp of the most recent terminal output write.
func (t *Terminal) LastOutputAt() time.Time {
	ns := t.lastOutputNano.Load()
	if ns == 0 {
		return time.Time{}
	}
	return time.Unix(0, ns)
}

// Compress compresses idle scrollback pages in bounded lock-polite batches.
func (t *Terminal) Compress() bool {
	compressed := false
	for batch := 0; batch < 64; batch++ {
		t.mu.Lock()
		if t.closed || t.term == nil {
			t.mu.Unlock()
			return compressed
		}
		startNano := t.lastOutputNano.Load()
		more := false
		for step := 0; step < 16; step++ {
			more = t.term.Compress()
			compressed = true
			if !more {
				break
			}
		}
		mutated := t.lastOutputNano.Load() != startNano
		t.mu.Unlock()
		if !more || mutated {
			return compressed
		}
	}
	return compressed
}

// SetScrollbackLimit updates the native scrollback memory limit in bytes.
func (t *Terminal) SetScrollbackLimit(bytes int) {
	if bytes < 0 {
		bytes = 0
	}
	t.mu.Lock()
	t.scrollbackLimit = bytes
	redraw := t.term != nil && !t.closed
	if redraw {
		t.term.SetScrollback(bytes)
	}
	t.mu.Unlock()
	if redraw {
		t.redraw()
	}
}

// Close closes the terminal: the program is hung up (SIGHUP), or Conn
// closed, and the terminal frees its memory. A view of it then shows
// nothing.
func (t *Terminal) Close() error {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return nil
	}
	t.closed = true
	t.altScreen.Store(false)
	t.offer = nil
	t.clipReads = nil
	src, proc, waiting := t.src, t.proc, t.launch != nil
	t.launch = nil
	if t.timer != nil {
		t.timer.Stop()
	}
	t.stopSyncTimerLocked()
	t.mu.Unlock()
	var err error
	switch {
	case src != nil:
		err = t.closeSrc()
	case waiting:
		// The program never started; one starting finishes itself.
		t.code.Store(-1)
		t.finish()
	}
	if proc != nil {
		// A program that ignores the hangup is killed after a moment.
		go func() {
			select {
			case <-proc.Exited():
			case <-time.After(2 * time.Second):
				proc.Kill()
			}
		}()
	}
	t.in.close()
	// Unbind future invalidations immediately and free native FFI handles
	// deterministically even if the view was unmounted before Close().
	draw := t.draw.Swap(nil)
	t.mu.Lock()
	t.rmu.Lock()
	t.stopSyncTimerLocked()
	t.endSearch()
	var detachCtx *ui.Context
	var v *view
	if t.v != nil {
		v = t.v
		v.release(t.term)
		if draw == nil && !v.mounted.Load() {
			v.detachClosedLocked()
		} else if draw == nil {
			// View is still tearing down on the UI thread (e.g. DetachView
			// called just before Close): schedule UI-thread cleanup if needed.
			detachCtx = v.posts.Swap(nil)
			v.queued.Store(false)
		}
	}
	mirrorCBs := t.closeMirrorsLocked()
	t.altScreen.Store(false)
	freeTrackedTerminal(t.term)
	t.term = nil
	freeTrackedRenderState(t.rs)
	t.rs = nil
	t.rmu.Unlock()
	t.mu.Unlock()
	runMirrorCallbacks(mirrorCBs)
	if draw != nil {
		// One final main-thread refresh clears timers, caches, and rows,
		// then detaches v.posts/v.c so destroyed views never wake windows.
		(*draw)()
	} else if detachCtx != nil && v != nil {
		detachCtx.Post(func() {
			v.detachOnMain()
		})
	}
	return err
}

// Diagnostics returns live queue occupancy, scrollback usage, Mirror metrics,
// view cache stats, and active native FFI handle counts for this terminal.
func (t *Terminal) Diagnostics() Diagnostics {
	qs := t.in.snapshot()
	d := Diagnostics{
		InputQueueBytes:       qs.bytes,
		InputQueueItems:       qs.items,
		InputQueueLimit:       qs.limit,
		InputHighWaterBytes:   qs.highWater,
		InputPendingBytes:     qs.bulkPending,
		InputBackpressureWait: qs.backpressureWaits,
		InputDroppedCount:     qs.droppedCount,
		InputDroppedBytes:     qs.droppedBytes,
		InputCanceledBytes:    qs.canceledBytes,
		PriorityQueueBytes:    qs.prioBytes,
		PriorityQueueItems:    qs.prioItems,
		PriorityQueueLimit:    qs.prioLimit,
		QueryQueueBytes:       qs.queryBytes,
		QueryQueueItems:       qs.queryItems,
		QueryQueueLimit:       qs.queryLimit,
		QueryHighWaterBytes:   qs.queryHighWater,
		QueryDroppedCount:     qs.queryDroppedCount,
		QueryDroppedBytes:     qs.queryDroppedBytes,
		ViewAttached:          t.draw.Load() != nil,
	}
	t.mu.Lock()
	d.ScrollbackLimit = t.scrollbackLimit
	d.ImageLimit = t.imageLimit
	d.Cols = t.size.cols
	d.Rows = t.size.rows
	d.Closed = t.closed
	d.MirrorCount = len(t.mirrors)
	d.MirrorFramesEmitted = t.mirrorFrames
	d.MirrorCleanSkips = t.mirrorCleanSkips
	d.MirrorFullRestarts = t.mirrorRestarts
	d.MirrorBytesEmitted = t.mirrorBytes
	if t.term != nil {
		d.ActiveTerminals = 1
		d.ScrollbackRows = t.term.ScrollbackRows()
		d.Cols, d.Rows = t.term.Size()
	}
	if t.rs != nil {
		d.ActiveRenderStates++
	}
	if t.find.s != nil {
		d.ActiveSearches = 1
	}
	for _, m := range t.mirrors {
		if m.rs != nil {
			d.ActiveRenderStates++
		}
		if m.mouse != nil {
			d.ActiveMouseEncoders++
		}
	}
	v := t.v
	if v != nil {
		if v.keys != nil {
			d.ActiveKeyEncoders = 1
		}
		if v.mouse != nil {
			d.ActiveMouseEncoders++
		}
		if v.gesture != nil {
			d.ActiveGestures = 1
		}
	}
	t.mu.Unlock()
	if v != nil {
		d.ViewShapedEntries = int(v.statShaped.Load())
		d.ViewLineCaches = int(v.statLines.Load())
		d.ViewSpareCaches = int(v.statSpare.Load())
		d.ViewBitmapCaches = int(v.statBitmaps.Load())
	}
	d.ActiveNativeHandles = d.ActiveTerminals + d.ActiveRenderStates +
		d.ActiveKeyEncoders + d.ActiveMouseEncoders + d.ActiveGestures + d.ActiveSearches
	return d
}

// Stats is an alias for Diagnostics.
func (t *Terminal) Stats() Diagnostics { return t.Diagnostics() }

// closeSrc closes the program's pseudo-terminal, or Conn, once.
func (t *Terminal) closeSrc() error {
	t.srcOnce.Do(func() { t.srcErr = t.src.Close() })
	return t.srcErr
}

// sizedConn reports whether Conn is told the size (Options.Conn).
func sizedConn(c any) bool {
	switch c.(type) {
	case interface{ Resize(cols, rows int) error }, interface {
		ResizePixels(cols, rows, cellWidth, cellHeight int) error
	}:
		return true
	}
	return false
}

// resizeConn tells Conn the size of the screen, from a goroutine, the
// latest size only once it told the one before.
func (t *Terminal) resizeConn(c any, s gridSize) {
	t.connMu.Lock()
	t.connSize = s
	t.connMu.Unlock()
	t.tellConn(c)
}

// themeConn tells Conn the view's theme as resizeConn the size, when
// Conn has UseTheme.
func (t *Terminal) themeConn(theme *Theme) {
	if _, ok := t.src.(interface{ UseTheme(*Theme) error }); !ok {
		return
	}
	t.connMu.Lock()
	t.connTheme = theme
	t.connMu.Unlock()
	t.tellConn(t.src)
}

// tellConn tells Conn the latest size and theme it was not told, from a
// goroutine.
func (t *Terminal) tellConn(c any) {
	t.connMu.Lock()
	defer t.connMu.Unlock()
	if t.connBusy {
		return
	}
	t.connBusy = true
	go func() {
		for {
			t.connMu.Lock()
			s, theme := t.connSize, t.connTheme
			resize, rethemed := s != t.connSent, theme != t.themeSent
			if !resize && !rethemed {
				t.connBusy = false
				t.connMu.Unlock()
				return
			}
			t.connSent, t.themeSent = s, theme
			t.connMu.Unlock()
			if rethemed {
				if c, ok := c.(interface{ UseTheme(*Theme) error }); ok {
					c.UseTheme(theme)
				}
			}
			if !resize {
				continue
			}
			switch c := c.(type) {
			case interface {
				ResizePixels(cols, rows, cellWidth, cellHeight int) error
			}:
				c.ResizePixels(s.cols, s.rows, s.cellW, s.cellH)
			case interface{ Resize(cols, rows int) error }:
				c.Resize(s.cols, s.rows)
			}
		}
	}()
}

// resize sets the size of the screen, from the view; t.mu is held.
// It returns Mirror callbacks to invoke after unlocking t.mu.
func (t *Terminal) resize(s gridSize) []func() {
	if t.term == nil {
		return nil
	}
	if o := t.launch; o != nil {
		t.launch = nil
		t.timer.Stop()
		defer func() { go t.start(o) }() // at this size
	}
	if s == t.size {
		return nil
	}
	// zsh redraws its prompt on SIGWINCH. Clear it at the old width first:
	// reflowing right-prompt padding would otherwise create extra prompt rows
	// that zsh's cursor movements cannot erase. Command output still reflows.
	// Ghostty clears it on a resize, which to the same size does nothing:
	// the rows change first, or grow by one when they stay.
	if t.opts.ShellIntegration && t.prompt.atPrompt && !t.term.AltScreen() && s.cols != t.size.cols {
		rows := s.rows
		if rows == t.size.rows {
			rows++
		}
		t.term.Resize(t.size.cols, rows, s.cellW, s.cellH)
	}
	t.size = s
	t.term.Resize(s.cols, s.rows, s.cellW, s.cellH)
	switch src := t.src.(type) {
	case *pty.PTY:
		src.Resize(s.cols, s.rows, s.cols*s.cellW, s.rows*s.cellH)
	default:
		if !t.opts.ResizeByConn && sizedConn(src) { // else the size came from the Conn's reader
			t.resizeConn(src, s)
		}
	}
	return t.notifyMirrorsLocked()
}

// viewResize gives the screen the size the view fits, s, or with
// Options.ResizeByConn asks Conn for it, the screen keeping its size and
// taking the cells' new metrics only; t.mu is held.
func (t *Terminal) viewResize(s gridSize) []func() {
	if !t.opts.ResizeByConn || !sizedConn(t.src) {
		return t.resize(s)
	}
	if t.term == nil {
		return nil
	}
	if s.cellW != t.size.cellW || s.cellH != t.size.cellH {
		t.size.cellW, t.size.cellH = s.cellW, s.cellH
		t.term.Resize(t.size.cols, t.size.rows, s.cellW, s.cellH)
	}
	// New metrics are asked for too: the other end needs the cells' size
	// in pixels.
	if s != t.asked {
		t.asked = s
		t.resizeConn(t.src, s)
	}
	return nil
}

// renderHold starts or ends a program's synchronized update, during which
// frames show the screen as it was when it started; t.mu is held.
func (t *Terminal) renderHold(held bool) {
	t.rmu.Lock()
	if held && t.rs != nil {
		t.rs.Update(t.term)
		t.rsEpoch++
		t.heldSince = time.Now()
	}
	t.held = held
	t.rmu.Unlock()
	if held {
		if len(t.mirrors) > 0 {
			t.armSyncTimerLocked()
		}
	} else {
		t.stopSyncTimerLocked()
	}
}

// redraw asks the view for a frame.
func (t *Terminal) redraw() {
	if f := t.draw.Load(); f != nil {
		(*f)()
	}
}

// fileURLPath returns the path of a file URL, as shells report their
// directory (file://host/path), or s when it is not one.
func fileURLPath(s string) string {
	rest, ok := strings.CutPrefix(s, "file://")
	if !ok {
		return s
	}
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		rest = rest[i:]
	}
	return unescapePath(rest)
}

func unescapePath(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			if v, ok := unhex(s[i+1]); ok {
				if w, ok := unhex(s[i+2]); ok {
					b.WriteByte(v<<4 | w)
					i += 2
					continue
				}
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func unhex(c byte) (byte, bool) {
	switch {
	case '0' <= c && c <= '9':
		return c - '0', true
	case 'a' <= c && c <= 'f':
		return c - 'a' + 10, true
	case 'A' <= c && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

// inputQueue writes what is typed to the program from a goroutine of its own:
// a program that does not read its input must not block the reader, which
// answers its queries. Three strictly bounded lanes prevent unbounded memory
// growth and head-of-line blocking:
//  1. prio: interactive control keys (Ctrl-C, Ctrl-\, Ctrl-Z, Ctrl-D)
//  2. query: reserved VT protocol query responses (atomic, never truncated)
//  3. queue: normal interactive input and chunked bulk pastes (default 1 MiB)
type inputQueue struct {
	mu     sync.Mutex
	cond   *sync.Cond
	queue  []queued // normal lane (field name preserved for package tests)
	prio   []queued // interactive control-key priority lane
	query  []queued // reserved VT protocol query response lane
	closed bool

	limit      int
	queryLimit int
	prioLimit  int
	chunkSize  int

	bytes             int
	highWaterBytes    int
	prioBytes         int
	queryBytes        int
	queryHighWater    int
	bulkPendingBytes  int
	bulkActive        bool
	bulkGen           uint64
	streamActive      bool
	streamGen         uint64
	nextStreamID      uint64
	openStreamID      uint64
	openTrailer       []byte
	waiters           int
	cancelGen         uint64
	backpressureWaits uint64
	droppedCount      uint64
	droppedBytes      uint64
	canceledBytes     uint64
	queryDroppedCount uint64
	queryDroppedBytes uint64
	prioDroppedCount  uint64
	prioDroppedBytes  uint64
}

// queued is input to write, and what to run once it is written.
type queued struct {
	p         []byte
	done      func()
	keep      bool
	isTrailer bool
	streamID  uint64
	trailer   []byte
}

type inputQueueSnapshot struct {
	bytes             int
	items             int
	limit             int
	highWater         int
	bulkPending       int
	backpressureWaits uint64
	droppedCount      uint64
	droppedBytes      uint64
	canceledBytes     uint64
	prioBytes         int
	prioItems         int
	prioLimit         int
	queryBytes        int
	queryItems        int
	queryLimit        int
	queryHighWater    int
	queryDroppedCount uint64
	queryDroppedBytes uint64
}

func (q *inputQueue) configure(inputLimit, queryLimit int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if inputLimit <= 0 {
		inputLimit = DefaultInputQueueLimit
	}
	if queryLimit <= 0 {
		queryLimit = DefaultQueryQueueLimit
	}
	q.limit = inputLimit
	q.queryLimit = queryLimit
	q.prioLimit = defaultPriorityQueueLimit
	q.chunkSize = max(min(defaultInputChunkSize, inputLimit), 1)
}

func (q *inputQueue) init() {
	if q.cond == nil {
		q.cond = sync.NewCond(&q.mu)
	}
	if q.limit <= 0 {
		q.limit = DefaultInputQueueLimit
	}
	if q.queryLimit <= 0 {
		q.queryLimit = DefaultQueryQueueLimit
	}
	if q.prioLimit <= 0 {
		q.prioLimit = defaultPriorityQueueLimit
	}
	if q.chunkSize <= 0 {
		q.chunkSize = max(min(defaultInputChunkSize, q.limit), 1)
	}
}

func (q *inputQueue) isClosed() bool {
	q.mu.Lock()
	closed := q.closed
	q.mu.Unlock()
	return closed
}

func (q *inputQueue) snapshot() inputQueueSnapshot {
	q.mu.Lock()
	q.init()
	s := inputQueueSnapshot{
		bytes:             q.bytes,
		items:             len(q.queue),
		limit:             q.limit,
		highWater:         q.highWaterBytes,
		bulkPending:       q.bulkPendingBytes,
		backpressureWaits: q.backpressureWaits,
		droppedCount:      q.droppedCount,
		droppedBytes:      q.droppedBytes,
		canceledBytes:     q.canceledBytes,
		prioBytes:         q.prioBytes,
		prioItems:         len(q.prio),
		prioLimit:         q.prioLimit,
		queryBytes:        q.queryBytes,
		queryItems:        len(q.query),
		queryLimit:        q.queryLimit,
		queryHighWater:    q.queryHighWater,
		queryDroppedCount: q.queryDroppedCount,
		queryDroppedBytes: q.queryDroppedBytes,
	}
	q.mu.Unlock()
	return s
}

// isPriorityControl reports whether p is an interactive interrupt/control key
// that must preempt normal and bulk-paste traffic.
func isPriorityControl(p []byte) bool {
	if len(p) == 1 {
		switch p[0] {
		case 0x03, 0x04, 0x1a, 0x1c: // Ctrl-C, Ctrl-D, Ctrl-Z, Ctrl-\
			return true
		}
		return false
	}
	return bytes.Equal(p, []byte("\x1b[99;5u")) || bytes.Equal(p, []byte("\x1b[27;5;99~"))
}

// push queues normal input or routes control keys to the priority lane.
func (q *inputQueue) push(p []byte) {
	if len(p) == 0 {
		return
	}
	if isPriorityControl(p) {
		q.pushPriority(p)
		return
	}
	q.pushNormal(p)
}

// pushPriority atomically enqueues an interactive control sequence.
func (q *inputQueue) pushPriority(p []byte) bool {
	if len(p) == 0 {
		return true
	}
	q.mu.Lock()
	q.init()
	if q.closed {
		q.mu.Unlock()
		return false
	}
	if len(p) > q.prioLimit || q.prioBytes+len(p) > q.prioLimit {
		q.prioDroppedCount++
		q.prioDroppedBytes += uint64(len(p))
		q.mu.Unlock()
		return false
	}
	cp := append([]byte(nil), p...)
	q.prio = append(q.prio, queued{p: cp})
	q.prioBytes += len(cp)
	q.wakeLocked()
	q.mu.Unlock()
	return true
}

func (q *inputQueue) wakeLocked() {
	if q.waiters > 0 {
		q.cond.Broadcast()
	} else {
		q.cond.Signal()
	}
}

// pushQuery atomically enqueues a VT protocol query response into the reserved
// query queue. If the entire response does not fit, it is rejected whole so
// half a VT sequence is never written to the PTY.
func (q *inputQueue) pushQuery(p []byte) bool {
	if len(p) == 0 {
		return true
	}
	q.mu.Lock()
	q.init()
	if q.closed {
		q.mu.Unlock()
		return false
	}
	if len(p) > q.queryLimit || q.queryBytes+len(p) > q.queryLimit {
		q.queryDroppedCount++
		q.queryDroppedBytes += uint64(len(p))
		q.mu.Unlock()
		return false
	}
	cp := append([]byte(nil), p...)
	q.query = append(q.query, queued{p: cp})
	q.queryBytes += len(cp)
	if q.queryBytes > q.queryHighWater {
		q.queryHighWater = q.queryBytes
	}
	q.wakeLocked()
	q.mu.Unlock()
	return true
}

// enqueueChunksLocked splits p into chunkSize pieces and appends them to
// q.queue; caller must hold q.mu and ensure q.bytes+len(p) <= q.limit.
func (q *inputQueue) enqueueChunksLocked(p []byte, done func()) {
	for len(p) > 0 {
		n := min(len(p), q.chunkSize)
		chunk := append([]byte(nil), p[:n]...)
		p = p[n:]
		var cb func()
		if len(p) == 0 {
			cb = done
		}
		q.queue = append(q.queue, queued{p: chunk, done: cb})
		q.bytes += n
	}
	if q.bytes > q.highWaterBytes {
		q.highWaterBytes = q.bytes
	}
	q.wakeLocked()
}

// pushNormal enqueues normal input without blocking the caller. If a single
// large paste exceeds the available room in the bounded queue and no bulk
// paste is already active, the prefix is enqueued immediately and the tail
// streams in bounded chunks on a single cancelable background goroutine.
func (q *inputQueue) pushNormal(p []byte) bool {
	if len(p) == 0 {
		return true
	}
	q.mu.Lock()
	q.init()
	if q.closed {
		q.mu.Unlock()
		return false
	}
	if q.streamActive || q.bulkActive {
		q.droppedCount++
		q.droppedBytes += uint64(len(p))
		q.mu.Unlock()
		return false
	}
	avail := q.limit - q.bytes
	if len(p) <= avail {
		q.enqueueChunksLocked(p, nil)
		q.mu.Unlock()
		return true
	}
	if len(p) > q.chunkSize && !q.bulkActive && avail > 0 {
		// Fit whole chunks up to the cap now; stream remainder with backpressure.
		fit := min(len(p), avail)
		q.enqueueChunksLocked(p[:fit], nil)
		tail := append([]byte(nil), p[fit:]...)
		q.bulkActive = true
		q.bulkGen = q.cancelGen
		q.bulkPendingBytes = len(tail)
		gen := q.cancelGen
		q.mu.Unlock()
		go q.feedBulk(tail, gen)
		return true
	}
	q.droppedCount++
	q.droppedBytes += uint64(len(p))
	q.mu.Unlock()
	return false
}

// feedBulk streams a large paste tail in bounded chunks, releasing memory as
// chunks enter the queue and stopping immediately on CancelInput or Close.
func (q *inputQueue) feedBulk(rem []byte, gen uint64) {
	q.mu.Lock()
	defer func() {
		if q.bulkGen == gen {
			q.bulkActive = false
			q.bulkPendingBytes = 0
			q.cond.Broadcast()
		}
		q.mu.Unlock()
	}()
	for len(rem) > 0 {
		n := min(len(rem), q.chunkSize)
		for !q.closed && gen == q.cancelGen && q.bytes+n > q.limit {
			q.waiters++
			q.backpressureWaits++
			q.cond.Wait()
			q.waiters--
		}
		if q.closed || gen != q.cancelGen {
			if q.closed && gen == q.cancelGen {
				q.canceledBytes += uint64(len(rem))
			}
			return
		}
		chunk := append([]byte(nil), rem[:n]...)
		rem = rem[n:]
		q.queue = append(q.queue, queued{p: chunk})
		q.bytes += n
		if q.bytes > q.highWaterBytes {
			q.highWaterBytes = q.bytes
		}
		q.bulkPendingBytes = len(rem)
		q.wakeLocked()
	}
}

// pushDone queues p, and done to run once it is written, on the queue's
// goroutine. Never blocks callers (some hold t.mu).
func (q *inputQueue) pushDone(p []byte, done func()) {
	q.mu.Lock()
	q.init()
	if q.closed {
		q.mu.Unlock()
		return
	}
	if len(p) == 0 {
		q.queue = append(q.queue, queued{done: done})
		q.wakeLocked()
		q.mu.Unlock()
		return
	}
	if q.bytes+len(p) > q.limit {
		q.droppedCount++
		q.droppedBytes += uint64(len(p))
		q.mu.Unlock()
		return
	}
	q.enqueueChunksLocked(p, done)
	q.mu.Unlock()
}

func (q *inputQueue) pushContext(ctx context.Context, p []byte) error {
	return q.pushContextWithTrailer(ctx, p, nil)
}

func (q *inputQueue) pushContextWithTrailer(ctx context.Context, p, trailer []byte) error {
	if len(p) == 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	stop := context.AfterFunc(ctx, func() {
		q.mu.Lock()
		q.init()
		q.cond.Broadcast()
		q.mu.Unlock()
	})
	defer stop()

	q.mu.Lock()
	q.init()
	gen := q.cancelGen
	for !q.closed && ctx.Err() == nil && gen == q.cancelGen && (q.streamActive || q.bulkActive) {
		q.waiters++
		q.backpressureWaits++
		q.cond.Wait()
		q.waiters--
	}
	switch {
	case q.closed:
		q.canceledBytes += uint64(len(p))
		q.mu.Unlock()
		return ErrTerminalClosed
	case ctx.Err() != nil:
		q.canceledBytes += uint64(len(p))
		q.mu.Unlock()
		return ctx.Err()
	case gen != q.cancelGen:
		q.canceledBytes += uint64(len(p))
		q.mu.Unlock()
		return ErrInputCanceled
	}
	q.nextStreamID++
	sid := q.nextStreamID
	q.streamActive = true
	q.streamGen = sid
	wroteAny := false
	releaseStream := func(appendTrailer bool) {
		if q.streamGen == sid {
			if appendTrailer && gen == q.cancelGen && wroteAny && len(trailer) > 0 && !q.closed {
				cp := append([]byte(nil), trailer...)
				q.queue = append(q.queue, queued{p: cp, streamID: sid, isTrailer: true})
				q.bytes += len(cp)
				if q.bytes > q.highWaterBytes {
					q.highWaterBytes = q.bytes
				}
			}
			q.streamActive = false
			q.streamGen = 0
			q.cond.Broadcast()
		}
	}
	for len(p) > 0 {
		n := min(len(p), q.chunkSize)
		for !q.closed && ctx.Err() == nil && gen == q.cancelGen && q.bytes+n > q.limit {
			q.waiters++
			q.backpressureWaits++
			q.cond.Wait()
			q.waiters--
		}
		switch {
		case q.closed:
			q.canceledBytes += uint64(len(p))
			releaseStream(false)
			q.mu.Unlock()
			return ErrTerminalClosed
		case ctx.Err() != nil:
			q.canceledBytes += uint64(len(p))
			releaseStream(true)
			q.mu.Unlock()
			return ctx.Err()
		case gen != q.cancelGen:
			q.canceledBytes += uint64(len(p))
			releaseStream(false)
			q.mu.Unlock()
			return ErrInputCanceled
		}
		chunk := append([]byte(nil), p[:n]...)
		p = p[n:]
		q.queue = append(q.queue, queued{p: chunk, streamID: sid, trailer: trailer})
		q.bytes += n
		wroteAny = true
		if q.bytes > q.highWaterBytes {
			q.highWaterBytes = q.bytes
		}
		q.wakeLocked()
	}
	releaseStream(true)
	q.mu.Unlock()
	return nil
}

func (q *inputQueue) hasPending() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return false
	}
	if q.bulkPendingBytes > 0 || q.streamActive {
		return true
	}
	for _, item := range q.queue {
		if len(item.p) > 0 && !item.keep {
			return true
		}
	}
	return false
}

// cancelPending cancels any active bulk paste and discards buffered normal
// queue bytes while keeping zero-byte completion markers and closing trailers.
func (q *inputQueue) cancelPending() int64 {
	q.mu.Lock()
	q.init()
	q.cancelGen++
	bulkPending := q.bulkPendingBytes
	q.bulkActive = false
	q.bulkPendingBytes = 0
	q.streamActive = false
	q.streamGen = 0
	kept := q.queue[:0]
	keptBytes := 0
	hasOpenTrailer := false
	for _, item := range q.queue {
		if item.keep || (len(item.p) == 0 && item.done != nil) {
			if item.isTrailer && item.streamID == q.openStreamID && q.openStreamID != 0 {
				hasOpenTrailer = true
			}
			kept = append(kept, item)
			keptBytes += len(item.p)
		}
	}
	canceled := int64(q.bytes - keptBytes + bulkPending)
	if canceled < 0 {
		canceled = 0
	}
	q.canceledBytes += uint64(canceled)
	for i := len(kept); i < len(q.queue); i++ {
		q.queue[i] = queued{}
	}
	if len(kept) == 0 {
		q.queue = nil
	} else {
		q.queue = kept
	}
	if q.openStreamID != 0 && len(q.openTrailer) > 0 && !hasOpenTrailer && !q.closed {
		cp := append([]byte(nil), q.openTrailer...)
		q.queue = append(q.queue, queued{p: cp, keep: true, isTrailer: true, streamID: q.openStreamID})
		keptBytes += len(cp)
	}
	q.bytes = keptBytes
	if q.bytes > q.highWaterBytes {
		q.highWaterBytes = q.bytes
	}
	q.cond.Broadcast()
	q.mu.Unlock()
	return canceled
}

func (q *inputQueue) close() {
	q.mu.Lock()
	q.init()
	q.closed = true
	q.cancelGen++
	q.streamActive = false
	q.streamGen = 0
	q.openStreamID = 0
	q.openTrailer = nil
	q.bulkActive = false
	q.bulkPendingBytes = 0
	q.queue = nil
	q.prio = nil
	q.query = nil
	q.bytes = 0
	q.prioBytes = 0
	q.queryBytes = 0
	q.cond.Broadcast()
	q.mu.Unlock()
}

func popQueued(s *[]queued) queued {
	q := *s
	item := q[0]
	q[0] = queued{}
	q = q[1:]
	if len(q) == 0 {
		if cap(q) > 64 {
			q = nil
		} else {
			q = q[:0]
		}
	}
	*s = q
	return item
}

func (q *inputQueue) run(w io.Writer) {
	for {
		q.mu.Lock()
		q.init()
		for len(q.prio) == 0 && len(q.query) == 0 && len(q.queue) == 0 && !q.closed {
			q.cond.Wait()
		}
		if q.closed {
			q.mu.Unlock()
			return
		}
		var item queued
		switch {
		case len(q.prio) > 0:
			item = popQueued(&q.prio)
			q.prioBytes -= len(item.p)
		case len(q.query) > 0:
			item = popQueued(&q.query)
			q.queryBytes -= len(item.p)
		default:
			item = popQueued(&q.queue)
			q.bytes -= len(item.p)
			if item.isTrailer {
				if item.streamID == q.openStreamID {
					q.openStreamID = 0
					q.openTrailer = nil
				}
			} else if item.streamID != 0 && len(item.trailer) > 0 {
				q.openStreamID = item.streamID
				q.openTrailer = item.trailer
			}
			if q.waiters > 0 {
				q.cond.Broadcast()
			}
		}
		q.mu.Unlock()
		if len(item.p) == 0 {
			// Only something to run, in its place among the writes.
		} else if _, err := w.Write(item.p); err != nil {
			q.close()
			return
		}
		if item.done != nil {
			item.done()
		}
	}
}

func vtCursor(s CursorStyle) vt.CursorStyle {
	switch s {
	case CursorBar:
		return vt.CursorBar
	case CursorUnderline:
		return vt.CursorUnderline
	}
	return vt.CursorBlock
}
