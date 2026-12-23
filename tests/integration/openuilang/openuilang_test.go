package openuilang_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Rycen7822/NeoWarp/core/openuilang"
)

func TestStatementNames(t *testing.T) {
	src := "```openui\n" +
		"# header comment\n" +
		"root = Stack([title, chart])\n" +
		"$tab = \"loss\"\n" +
		"feed = Query(\"stream.parse\", {source: \"file\"}, {}, 1)\n" +
		"title = Text(\"Train\")\n" +
		"title = Text(\"Train v2\")\n" +
		"chart = LineChart(feed.labels, [feed.columns.loss])\n" +
		"```\n"

	got := openuilang.StatementNames(src)
	want := []string{"root", "$tab", "feed", "title", "chart"}
	if !slices.Equal(got, want) {
		t.Fatalf("StatementNames() = %v, want %v", got, want)
	}

	if empty := openuilang.StatementNames("   \n// only comments\nnot valid syntax\n"); len(empty) != 0 {
		t.Fatalf("expected empty StatementNames for invalid source, got %v", empty)
	}
}

func TestPrepareSourceFencedSingleQuotedDoubleQuote(t *testing.T) {
	src := "Here's your view:\n" +
		"```openui\n" +
		"# comment with one \" quote and don't break\n" +
		"root = Text('single with one \" double')\n" +
		"```\n"
	got := openuilang.PrepareSource(src)
	want := `root = Text('single with one " double')`
	if got != want {
		t.Fatalf("PrepareSource() = %q, want %q", got, want)
	}
	if !openuilang.HasRoot(src) {
		t.Fatalf("HasRoot(%q) = false, want true", src)
	}

	multi := "```text\nIt's a plain note\n```\n```openui\nroot = Text('single with one \" double')\n```\n"
	gotMulti := openuilang.PrepareSource(multi)
	if strings.Contains(gotMulti, "```") || !openuilang.HasRoot(multi) {
		t.Fatalf("multi-fence PrepareSource leaked fence or lost root: %q", gotMulti)
	}
}

func TestHasRoot(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want bool
	}{
		{
			name: "valid root component",
			src:  "root = Stack([title])\ntitle = Text(\"hi\")",
			want: true,
		},
		{
			name: "fenced valid root",
			src:  "```openui\nroot = Card([Text(\"ok\")])\n```",
			want: true,
		},
		{
			name: "missing root",
			src:  "title = Text(\"hi\")",
			want: false,
		},
		{
			name: "root set to null",
			src:  "root = null",
			want: false,
		},
		{
			name: "root overridden to null",
			src:  "root = Stack([a])\na = Text(\"1\")\nroot = null",
			want: false,
		},
		{
			name: "root assigned Query is not a value root",
			src:  "root = Query(\"stream.parse\", {}, {}, 1)",
			want: false,
		},
		{
			name: "empty source",
			src:  "   ",
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := openuilang.HasRoot(tc.src); got != tc.want {
				t.Fatalf("HasRoot(%q) = %v, want %v", tc.src, got, tc.want)
			}
		})
	}
}

func TestMergePatch(t *testing.T) {
	base := strings.Join([]string{
		"root = Stack([title, metric, orphan])",
		"$filter = \"all\"",
		"feed = Query(\"stream.parse\", {path: \"train.log\"}, {}, 1)",
		"save = Mutation(\"notes.save\", {filter: $filter})",
		"title = Text(\"Old\")",
		"metric = KPI(\"Loss\", feed.latest.loss)",
		"orphan = Text(\"Drop me\")",
	}, "\n")

	patch := strings.Join([]string{
		"root = Stack([title, metric])",
		"title = Text(\"New\")",
		"orphan = null",
	}, "\n")

	merged, names := openuilang.MergePatch(base, patch)
	wantNames := []string{"root", "$filter", "feed", "save", "title", "metric"}
	if !slices.Equal(names, wantNames) {
		t.Fatalf("MergePatch names = %v, want %v", names, wantNames)
	}
	if !strings.Contains(merged, `title = Text("New")`) {
		t.Fatalf("expected updated title in merged source:\n%s", merged)
	}
	if strings.Contains(merged, "orphan") {
		t.Fatalf("expected deleted/unreachable orphan to be removed:\n%s", merged)
	}
	if !strings.Contains(merged, "$filter") || !strings.Contains(merged, "feed = Query") || !strings.Contains(merged, "save = Mutation") {
		t.Fatalf("expected state/query/mutation statements to survive GC:\n%s", merged)
	}
}

func TestMergePatchChecked(t *testing.T) {
	base := "root = Stack([title, note])\ntitle = Text(\"v1\")\nnote = Text(\"keep\")"

	t.Run("incremental patch succeeds", func(t *testing.T) {
		merged, names, err := openuilang.MergePatchChecked(base, "title = Text(\"v2\")")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !slices.Equal(names, []string{"root", "title", "note"}) {
			t.Fatalf("names = %v, want [root title note]", names)
		}
		if !strings.Contains(merged, `title = Text("v2")`) {
			t.Fatalf("expected patched title in:\n%s", merged)
		}
	})

	t.Run("delete non-root statement succeeds", func(t *testing.T) {
		merged, names, err := openuilang.MergePatchChecked(base, "root = Stack([title])\nnote = null")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !slices.Equal(names, []string{"root", "title"}) {
			t.Fatalf("names = %v, want [root title]", names)
		}
		if strings.Contains(merged, "note =") {
			t.Fatalf("expected deleted note removed:\n%s", merged)
		}
	})

	t.Run("create from empty base succeeds with root", func(t *testing.T) {
		merged, names, err := openuilang.MergePatchChecked("", "root = Text(\"fresh\")")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !slices.Equal(names, []string{"root"}) || merged != `root = Text("fresh")` {
			t.Fatalf("got (%q, %v), want (%q, [root])", merged, names, `root = Text("fresh")`)
		}
	})

	t.Run("fails closed on empty or comments-only patch", func(t *testing.T) {
		for _, empty := range []string{"", "   \n# comment\n// line comment\n"} {
			merged, names, err := openuilang.MergePatchChecked(base, empty)
			if !errors.Is(err, openuilang.ErrEmptyPatch) {
				t.Fatalf("patch %q: err = %v, want ErrEmptyPatch", empty, err)
			}
			if merged != "" || names != nil {
				t.Fatalf("patch %q: expected empty return on error, got (%q, %v)", empty, merged, names)
			}
		}
	})

	t.Run("fails closed on invalid syntax without partial merge", func(t *testing.T) {
		invalidPatches := []string{
			"not an assignment",
			"x = ",
			"title = Text(\"v2\")\nbad = ",
			"title = Text(\"v2\")\nnot an assignment",
			"title = Text(\"v2\")\ncard = Card([Text(\"unclosed\"",
			"title = Text(\"v2\") )",
			"title = Text(1 + )",
			"cfg = {a: }",
		}
		for _, bad := range invalidPatches {
			merged, names, err := openuilang.MergePatchChecked(base, bad)
			if !errors.Is(err, openuilang.ErrInvalidPatch) {
				t.Fatalf("patch %q: err = %v, want ErrInvalidPatch", bad, err)
			}
			if merged != "" || names != nil {
				t.Fatalf("patch %q: expected empty return on error, got (%q, %v)", bad, merged, names)
			}
		}
	})

	t.Run("delete and re-insert preserves single statement order", func(t *testing.T) {
		merged, names, err := openuilang.MergePatchChecked(
			base,
			"title = null\ntitle = Text(\"v3\")\n$tab = \"all\"\nfeed = Query(\"q\", {}, {}, 1)",
		)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		wantNames := []string{"root", "title", "note", "$tab", "feed"}
		if !slices.Equal(names, wantNames) {
			t.Fatalf("names = %v, want %v", names, wantNames)
		}
		if strings.Count(merged, "title = ") != 1 {
			t.Fatalf("expected title emitted once, got:\n%s", merged)
		}
	})

	t.Run("fails closed when root is deleted or missing", func(t *testing.T) {
		cases := []struct {
			base  string
			patch string
		}{
			{base: base, patch: "root = null"},
			{base: base, patch: "root = Text(\"tmp\")\nroot = null"},
			{base: "", patch: "title = Text(\"no root\")"},
			{base: "root = null\ntitle = Text(\"v1\")", patch: "title = Text(\"v2\")"},
			{base: base, patch: "root = Query(\"stream.parse\", {}, {}, 1)"},
		}
		for _, tc := range cases {
			merged, names, err := openuilang.MergePatchChecked(tc.base, tc.patch)
			if !errors.Is(err, openuilang.ErrMissingRoot) {
				t.Fatalf("base=%q patch=%q: err = %v, want ErrMissingRoot", tc.base, tc.patch, err)
			}
			if merged != "" || names != nil {
				t.Fatalf("expected empty return on error, got (%q, %v)", merged, names)
			}
		}
	})
}
