package chat

import (
	"fmt"
	"strings"
	"sync"
	"unicode"

	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
)

const (
	DefaultMaxHistoryItems = kit.InputHistoryMaxItems
	DefaultMaxHistoryBytes = kit.InputHistoryMaxBytes
	// MaxHistoryEntryBytes caps any single recalled prompt entry at 64 KiB.
	MaxHistoryEntryBytes = kit.InputHistoryMaxEntryBytes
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

func (h *HistoryRing) Browsing() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cursor >= 0
}

func (h *HistoryRing) ResetCursor() {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.cursor = -1
	h.savedDraft = ""
	h.mu.Unlock()
}

func (h *HistoryRing) Len() int {
	if h == nil {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.entries)
}

func (h *HistoryRing) Bytes() int {
	if h == nil {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.totalBytes
}

type ComposerKeyAction uint8

const (
	ComposerKeyUnhandled ComposerKeyAction = iota
	ComposerKeyHandled
	ComposerKeyInsertNewline
	ComposerKeySubmit
	ComposerKeyHistoryRecall
	ComposerKeyPickerAccept
)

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
		if res, ok := handlePickerKey(picker, key, mods, text, caretRune); ok {
			return res
		}
	}

	if key == ui.KeyEnter {
		switch mods {
		case ui.Shift:
			return ComposerKeyResult{Action: ComposerKeyInsertNewline}
		case 0:
			return ComposerKeyResult{
				Action:       ComposerKeySubmit,
				DeliveryMode: resolveDeliveryMode(busy, queueFollowUps, false),
			}
		case ui.Ctrl, ui.Cmd:
			return ComposerKeyResult{
				Action:       ComposerKeySubmit,
				DeliveryMode: resolveDeliveryMode(busy, queueFollowUps, true),
			}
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
		if key == ui.KeyDown && history.Browsing() && isCaretOnLastLine(text, caretRune) {
			if recalled, ok := history.Down(); ok {
				return ComposerKeyResult{Action: ComposerKeyHistoryRecall, RecalledText: recalled}
			}
		}
	}

	return ComposerKeyResult{Action: ComposerKeyUnhandled}
}

func isCaretOnLastLine(text string, caretRune int) bool {
	idx := 0
	for _, r := range text {
		if idx >= caretRune && r == '\n' {
			return false
		}
		idx++
	}
	return true
}

func isMentionBoundary(r rune) bool {
	if unicode.IsSpace(r) {
		return true
	}
	if unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) {
		return true
	}
	if unicode.IsPunct(r) || unicode.IsSymbol(r) {
		switch r {
		case '.', '_', '-', '+':
			return false
		default:
			return true
		}
	}
	return false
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
// returns MyGo ui.TextRange spans styled as neutral rounded pills.
func ComputeComposerPillRanges(text string, tokens kit.Tokens) []ui.TextRange {
	if text == "" {
		return nil
	}
	ct := resolveChatTokens(tokens, DefaultFontScale)
	runes := []rune(text)
	var out []ui.TextRange
	for i := 0; i < len(runes); i++ {
		ch := runes[i]
		if ch != '@' && ch != '/' {
			continue
		}
		if ch == '@' {
			if i > 0 && !isMentionBoundary(runes[i-1]) {
				continue
			}
		} else if i > 0 && !unicode.IsSpace(runes[i-1]) {
			continue
		}
		j := i + 1
		if ch == '@' && j < len(runes) && runes[j] == '"' {
			j++
			for j < len(runes) && runes[j] != '"' && runes[j] != '\n' {
				j++
			}
			if j < len(runes) && runes[j] == '"' {
				j++
			}
		} else {
			for j < len(runes) && !unicode.IsSpace(runes[j]) {
				j++
			}
		}
		if j-i < 2 {
			continue
		}
		out = append(out, ui.TextRange{
			Start:       i,
			End:         j,
			Color:       ct.StrongInk,
			Weight:      s.Medium,
			Background:  ct.SecondaryFill,
			Radius:      9,
			BorderWidth: 1,
			BorderColor: ct.HairlineDefault,
			PaddingX:    6,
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
		attachDroppedFiles(state, actions, "file", files)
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

func resolveDeliveryMode(busy, queueFollowUps, invert bool) DeliveryMode {
	if !busy {
		return DeliverySend
	}
	if queueFollowUps != invert {
		return DeliveryQueue
	}
	return DeliverySteer
}
