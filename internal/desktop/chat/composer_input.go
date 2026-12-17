package chat

import (
	"fmt"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
)

const (
	// DefaultMaxHistoryItems matches warp_input.go's 500-entry history cap.
	DefaultMaxHistoryItems = 500
	// DefaultMaxHistoryBytes matches warp_input.go's 4 MiB history byte cap.
	DefaultMaxHistoryBytes = 4 << 20
	// MaxHistoryEntryBytes caps any single recalled prompt entry at 64 KiB.
	MaxHistoryEntryBytes = 64 << 10
	// AttachmentThumbMaxSidePX bounds decoded pasted image thumbnails to 128px.
	AttachmentThumbMaxSidePX = 128
)

// HistoryRing stores recently sent chat prompts in a bounded FIFO ring capped
// by both entry count (500) and cumulative UTF-8 bytes (4 MiB).
type HistoryRing struct {
	mu         sync.Mutex
	maxItems   int
	maxBytes   int
	entries    []string
	totalBytes int
	cursor     int
	savedDraft string
}

// NewHistoryRing creates a bounded prompt history ring.
func NewHistoryRing(maxItems, maxBytes int) *HistoryRing {
	if maxItems <= 0 {
		maxItems = DefaultMaxHistoryItems
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxHistoryBytes
	}
	return &HistoryRing{
		maxItems: maxItems,
		maxBytes: maxBytes,
		cursor:   -1,
	}
}

// Push records a non-empty prompt and resets the recall cursor.
func (h *HistoryRing) Push(entry string) {
	if h == nil {
		return
	}
	trimmed := strings.TrimSpace(entry)
	if trimmed == "" || len(trimmed) > MaxHistoryEntryBytes {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if n := len(h.entries); n > 0 && h.entries[n-1] == trimmed {
		h.cursor = -1
		h.savedDraft = ""
		return
	}
	h.entries = append(h.entries, trimmed)
	h.totalBytes += len(trimmed)
	for len(h.entries) > h.maxItems || (h.totalBytes > h.maxBytes && len(h.entries) > 1) {
		h.totalBytes -= len(h.entries[0])
		h.entries = h.entries[1:]
	}
	h.cursor = -1
	h.savedDraft = ""
}

// Up recalls the next older prompt, saving currentDraft when first entering
// history browsing.
func (h *HistoryRing) Up(currentDraft string) (string, bool) {
	if h == nil {
		return "", false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.entries) == 0 {
		return "", false
	}
	if h.cursor < 0 {
		h.savedDraft = currentDraft
		h.cursor = len(h.entries) - 1
	} else if h.cursor > 0 {
		h.cursor--
	}
	return h.entries[h.cursor], true
}

// Down recalls the next newer prompt, restoring the saved draft past newest.
func (h *HistoryRing) Down() (string, bool) {
	if h == nil {
		return "", false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cursor < 0 {
		return "", false
	}
	if h.cursor+1 < len(h.entries) {
		h.cursor++
		return h.entries[h.cursor], true
	}
	restored := h.savedDraft
	h.cursor = -1
	h.savedDraft = ""
	return restored, true
}

// Browsing reports whether the user is currently navigating recalled history.
func (h *HistoryRing) Browsing() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cursor >= 0
}

// ResetCursor exits history browsing mode.
func (h *HistoryRing) ResetCursor() {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.cursor = -1
	h.savedDraft = ""
	h.mu.Unlock()
}

// Len returns the number of entries retained in the ring.
func (h *HistoryRing) Len() int {
	if h == nil {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.entries)
}

// Bytes returns the cumulative byte length retained in the ring.
func (h *HistoryRing) Bytes() int {
	if h == nil {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.totalBytes
}

// ComposerKeyAction is the resolved outcome of HandleComposerKey.
type ComposerKeyAction uint8

const (
	ComposerKeyUnhandled ComposerKeyAction = iota
	ComposerKeyHandled
	ComposerKeyInsertNewline
	ComposerKeySubmit
	ComposerKeyHistoryRecall
	ComposerKeyPickerAccept
)

// ComposerKeyResult describes what the composer should perform for a key press.
type ComposerKeyResult struct {
	Action       ComposerKeyAction
	DeliveryMode DeliveryMode
	RecalledText string
	AcceptedItem PickerItem
	ReplaceStart int
	ReplaceEnd   int
}

// HandleComposerKey implements Helper #2 keyboard routing for TextArea:
// open picker navigation first, Enter -> send/queue, Shift+Enter -> newline,
// Ctrl/Cmd+Enter -> invert queue/steer, and empty-draft first-line Up/Down
// bounded history recall.
func HandleComposerKey(
	key ui.Key,
	mods ui.Modifiers,
	text string,
	caretRune int,
	busy bool,
	queueFollowUps bool,
	history *HistoryRing,
	picker *PickerState,
) ComposerKeyResult {
	if picker != nil && picker.Open.Peek() {
		if res, ok := handlePickerKey(picker, key, mods, caretRune); ok {
			return res
		}
	}

	if key == ui.KeyEnter {
		if mods == ui.Shift {
			return ComposerKeyResult{Action: ComposerKeyInsertNewline}
		}
		if mods == 0 {
			mode := DeliverySend
			if busy {
				if queueFollowUps {
					mode = DeliveryQueue
				} else {
					mode = DeliverySteer
				}
			}
			return ComposerKeyResult{Action: ComposerKeySubmit, DeliveryMode: mode}
		}
		if mods == ui.Ctrl || mods == ui.Cmd {
			mode := DeliverySend
			if busy {
				if queueFollowUps {
					mode = DeliverySteer
				} else {
					mode = DeliveryQueue
				}
			}
			return ComposerKeyResult{Action: ComposerKeySubmit, DeliveryMode: mode}
		}
	}

	if mods == 0 && (key == ui.KeyUp || key == ui.KeyDown) && history != nil {
		atFirstLine := isCaretOnFirstLine(text, caretRune)
		emptyOrBrowsing := strings.TrimSpace(text) == "" || history.Browsing()
		if key == ui.KeyUp && atFirstLine && emptyOrBrowsing {
			if recalled, ok := history.Up(text); ok {
				return ComposerKeyResult{Action: ComposerKeyHistoryRecall, RecalledText: recalled}
			}
		}
		if key == ui.KeyDown && history.Browsing() {
			if recalled, ok := history.Down(); ok {
				return ComposerKeyResult{Action: ComposerKeyHistoryRecall, RecalledText: recalled}
			}
		}
	}

	return ComposerKeyResult{Action: ComposerKeyUnhandled}
}

func isCaretOnFirstLine(text string, caretRune int) bool {
	if caretRune <= 0 {
		return true
	}
	idx := 0
	for _, r := range text {
		if idx >= caretRune {
			return true
		}
		if r == '\n' {
			return false
		}
		idx++
	}
	return true
}

// ComputeComposerPillRanges finds @file and /command tokens in draft text and
// returns MyGo ui.TextRange spans styled as rounded semantic pills.
func ComputeComposerPillRanges(text string, tokens kit.Tokens) []ui.TextRange {
	if text == "" {
		return nil
	}
	t := kit.ResolveTokensOrDefault(tokens)
	p := t.Palette
	runes := []rune(text)
	var out []ui.TextRange
	for i := 0; i < len(runes); i++ {
		ch := runes[i]
		if ch != '@' && ch != '/' {
			continue
		}
		if i > 0 && !unicode.IsSpace(runes[i-1]) {
			continue
		}
		j := i + 1
		for j < len(runes) && !unicode.IsSpace(runes[j]) {
			j++
		}
		if j-i < 2 {
			continue
		}
		bg := kit.Color(p.AccentOverlay)
		fg := kit.Color(p.Raw.Accent.Solid())
		if ch == '/' {
			bg = kit.Color(p.Surface3)
			fg = kit.Color(p.TextMain)
		}
		out = append(out, ui.TextRange{
			Start:       i,
			End:         j,
			Color:       fg,
			Weight:      s.Medium,
			Background:  bg,
			Radius:      float32(t.Ruler.ControlRadius),
			BorderWidth: 1,
			BorderColor: kit.Color(p.Outline),
			PaddingX:    3,
		})
		i = j
	}
	return out
}

// HandleComposerPaste intercepts clipboard PNG images and local file lists
// inside TextArea.OnPaste, decoding scaled 128px thumbnails and calling
// ReleasePixels before invoking backend attachment callbacks.
func HandleComposerPaste(
	c *ui.Context,
	state *SessionState,
	actions ChatActions,
	pastedText string,
) bool {
	if c == nil || state == nil {
		return false
	}
	data := c.Clipboard().Data(transfer.PNG, transfer.FileList)
	if pngBytes, err := data.Read(transfer.PNG); err == nil && len(pngBytes) > 0 {
		attachDecodedImage(state, actions, pngBytes)
		return true
	}
	if files, err := data.Files(); err == nil && len(files) > 0 && strings.TrimSpace(pastedText) == "" {
		if actions != nil {
			actions.AttachFiles(files)
		}
		for _, fp := range files {
			state.AddAttachment(Attachment{
				ID:   state.NextAttachmentID("file"),
				Name: baseName(fp),
				Path: fp,
			})
		}
		return true
	}
	return false
}

func attachDecodedImage(state *SessionState, actions ChatActions, raw []byte) {
	bmp, _ := ui.DecodeBitmapScaled(raw, AttachmentThumbMaxSidePX)
	if bmp != nil {
		bmp.ReleasePixels()
	}
	id := state.NextAttachmentID("img")
	name := fmt.Sprintf("pasted-%s.png", id)
	state.AddAttachment(Attachment{
		ID:        id,
		Name:      name,
		MimeType:  "image/png",
		SizeBytes: int64(len(raw)),
		Thumb:     bmp,
	})
	if actions != nil {
		actions.AttachImageBytes(name, "image/png", raw)
	}
}

func baseName(path string) string {
	path = strings.ReplaceAll(path, `\`, "/")
	if idx := strings.LastIndexByte(path, '/'); idx >= 0 && idx+1 < len(path) {
		return path[idx+1:]
	}
	return path
}

// CopyMessageMarkdown copies a message's raw Markdown source onto the window
// clipboard with both text/markdown and text/plain representations.
func CopyMessageMarkdown(c *ui.Context, markdownText string) {
	if c == nil || markdownText == "" {
		return
	}
	item := transfer.NewItem(
		transfer.Bytes(transfer.Markdown, []byte(markdownText)),
		transfer.Bytes(transfer.Text, []byte(markdownText)),
	)
	c.Clipboard().SetData(transfer.New(item))
}

func runeCount(s string) int {
	return utf8.RuneCountInString(s)
}
