package chat

import (
	"image"
	"runtime"
	"strings"
	"testing"

	"github.com/Rycen7822/NeoWarp/internal/desktop/chat/openui"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

func TestSplitOpenUISegmentsNestedFencesAndQuotes(t *testing.T) {
	lib := openui.DefaultNeoWarpLibrary()

	cases := []struct {
		name         string
		raw          string
		wantKinds    []BodySegmentKind
		wantValidOUI bool
	}{
		{
			name: "multiline-double-quoted-nested-fence",
			raw:  "Intro\n```openui\nroot = Markdown(\"```go\nfmt.Println(1)\n```\")\n```\nOutro",
			wantKinds: []BodySegmentKind{
				BodySegmentMarkdown,
				BodySegmentOpenUI,
				BodySegmentMarkdown,
			},
			wantValidOUI: true,
		},
		{
			name: "standalone-fence-lines-inside-quoted-string",
			raw:  "Intro\n```openui\nroot = Markdown(\"\n```go\nfmt.Println(1)\n```\n\")\n```\nOutro",
			wantKinds: []BodySegmentKind{
				BodySegmentMarkdown,
				BodySegmentOpenUI,
				BodySegmentMarkdown,
			},
			wantValidOUI: true,
		},
		{
			name: "four-backtick-outer-openui-fence",
			raw:  "Before\n````openui\n// Don't break on apostrophe\nroot = Markdown(\"```go\nfmt.Println(2)\n```\")\n````\nAfter",
			wantKinds: []BodySegmentKind{
				BodySegmentMarkdown,
				BodySegmentOpenUI,
				BodySegmentMarkdown,
			},
			wantValidOUI: true,
		},
		{
			name: "four-backtick-markdown-fence-hides-openui-example",
			raw:  "````markdown\n```openui\nroot = Text(\"doc example\")\n```\n````",
			wantKinds: []BodySegmentKind{
				BodySegmentMarkdown,
			},
			wantValidOUI: false,
		},
		{
			name: "openui-js-block-stays-markdown",
			raw:  "```openui-js\nconst x = 1\n```\n```openui\nroot = Text(\"live\")\n```",
			wantKinds: []BodySegmentKind{
				BodySegmentMarkdown,
				BodySegmentOpenUI,
			},
			wantValidOUI: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			segs := SplitOpenUISegments(tc.raw)
			if len(segs) != len(tc.wantKinds) {
				t.Fatalf("segment count got %d want %d: %+v", len(segs), len(tc.wantKinds), segs)
			}
			ouiCount := 0
			for i, wantKind := range tc.wantKinds {
				if segs[i].Kind != wantKind {
					t.Fatalf("seg[%d].Kind got %v want %v (text=%q)", i, segs[i].Kind, wantKind, segs[i].Text)
				}
				if segs[i].Kind == BodySegmentOpenUI {
					ouiCount++
					doc := openui.ParseBatch(lib, segs[i].Text)
					if doc.Root == nil || doc.Incomplete || len(doc.Errors) > 0 {
						t.Fatalf("OpenUI segment failed parse: root=%+v incomplete=%v errs=%+v text=%q",
							doc.Root, doc.Incomplete, doc.Errors, segs[i].Text)
					}
				}
			}
			if tc.wantValidOUI && ouiCount == 0 {
				t.Fatalf("expected at least one OpenUI segment, got %+v", segs)
			}
		})
	}
}

func TestImageLRUByteCapAndMarkdownMetaWeakCleanup(t *testing.T) {
	opts := &markdown.Options{}
	lru := NewImageLRU(opts, 64)
	lru.SetMaxBytes(90_000)

	mkImg := func() ui.ImageSource {
		return ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 100, 100)))
	}
	lru.Put("img://1", mkImg())
	lru.Put("img://2", mkImg())
	if lru.Len() != 2 {
		t.Fatalf("Len after 2 images = %d, want 2", lru.Len())
	}
	evicted := lru.Put("img://3", mkImg())
	if lru.Len() != 2 || len(evicted) != 1 || evicted[0] != "img://1" {
		t.Fatalf("byte-cap eviction = (len=%d evicted=%v), want (len=2 evicted=[img://1])", lru.Len(), evicted)
	}
	lru.Clear()
	if lru.Len() != 0 {
		t.Fatalf("Len after Clear = %d, want 0", lru.Len())
	}

	tok := testChatTokens()
	ct := resolveChatTokens(tok, DefaultFontScale)
	metaLen := func() int {
		chatMarkdownMetaMu.RLock()
		defer chatMarkdownMetaMu.RUnlock()
		return len(chatMarkdownMetas)
	}
	before := metaLen()
	for i := 0; i < 40; i++ {
		_ = buildReasoningMarkdownOptions(tok, ct, nil)
	}
	for i := 0; i < 4; i++ {
		runtime.GC()
	}
	if after := metaLen(); after > before+2 {
		t.Fatalf("chatMarkdownMetas leaked entries: before=%d after=%d", before, after)
	}
}

func TestInjectFindMarksPreservesCodeAndLinksAndTableWrapsCleanly(t *testing.T) {
	src := "Intro migration note with `migration.go` and [migration docs](https://example.com/migration)\n" +
		"```go\nvar migration = 1\n```\n" +
		"| Col A | Col B | Col C | Col D |\n|---|---|---|---|\n| row1 | migration hit | c3 | long fourth column text |"
	marked := injectFindMarks(src, "migration")
	if !strings.Contains(marked, "Intro <mark>migration</mark> note") {
		t.Fatalf("expected prose marked, got:\n%s", marked)
	}
	if !strings.Contains(marked, "`migration.go`") {
		t.Fatalf("inline code must not be corrupted by mark tags:\n%s", marked)
	}
	if !strings.Contains(marked, "](https://example.com/migration)") {
		t.Fatalf("link destination URL must not be corrupted:\n%s", marked)
	}
	if !strings.Contains(marked, "var migration = 1") {
		t.Fatalf("fenced code block must not be modified:\n%s", marked)
	}
	if !strings.Contains(marked, "| <mark>migration</mark> hit |") {
		t.Fatalf("expected table cell text marked, got:\n%s", marked)
	}

	state := NewSessionState("s-tbl", "Table Test")
	state.AppendRow(NewMessageRow("a1", "t1", RoleAssistant, src, false))
	tt := ui.NewTester(func() {
		ChatView(ChatViewProps{Tokens: testChatTokens(), State: state})
	}, 460, 640)
	defer tt.Close()
	tt.Frame()
	if !tt.HasText("Col D") || !tt.HasText("long fourth column text") {
		t.Fatalf("expected 4th column visible without clipping at 460px, texts=%v", tt.Texts())
	}
	assertReactiveClean(t, tt)
}
