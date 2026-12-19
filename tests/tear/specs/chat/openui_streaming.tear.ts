import { assert, choice, g, generated, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type Act =
  | { op: "feed_chunks"; program: string; splits: number[] }
  | { op: "stream_write"; delta: string }
  | { op: "stream_snapshot" }
  | { op: "stream_end" }
  | { op: "check_roundtrip"; program: string }
  | { op: "check_open_url_policy"; url: string }
  | { op: "check_merge_patch"; program: string; patch: string }
  | { op: "check_render_doc"; program: string }
  | { op: "check_dag_blowup"; depth: number }
  | { op: "check_string_blowup"; depth: number }
  | { op: "check_mathtree_blowup"; depth: number }
  | { op: "check_left_deep_sum"; depth: number }
  | { op: "check_round_extreme"; program: string }
  | { op: "check_split_fence_md"; rawMd: string }
  | { op: "check_split_newline_esc" }
  | { op: "check_sync_deadlock" }
  | { op: "check_query_rerun_fail" }
  | { op: "check_query_dep_order" };

interface Reply {
  ok: boolean;
  panicked?: boolean;
  panic?: string;
  error?: string;
  streamMatches?: boolean;
  jsonMarshalOk?: boolean;
  marshalError?: string;
  summaryBytes?: number;
  serializeBytes?: number;
  roundTripOk?: boolean;
  roundTripDiff?: string;
  rootText?: string;
  errorCount?: number;
  deadlocked?: boolean;
  openuiSegValid?: boolean;
  emittedUrls?: string[];
  staleQueryUsed?: boolean;
  renderOk?: boolean;
  reactiveErrors?: number;
  mathElements?: number;
}

interface Snap {
  bufferLen: number;
  ended: boolean;
  hasRoot: boolean;
  errorCount: number;
}

const openuiFuzzHost = createGoHost<Act, Reply, Snap>("openui_stream");
const openuiSpecHost = createGoHost<Act, Reply, Snap>("openui_stream");

const FUZZ_CORPUS: string[] = [
  `$name = "中文测试😀"\nroot = Card("标题", [Text("Hi " + $name + "\\n\\"ok\\"")])`,
  `]]>openui:context\nignored = 1\n]]>openui:content\r\n\`\`\`openui\r\n` +
    `// lead comment\r\na = true\r\nb = a\r\n? Text("yes")\r\n: Text("no")\r\n` +
    `root = Stack([b]) # tail comment\r\n\`\`\`\r\n]]>openui:end`,
  `x = 1\nx = 2\nflag = true\nv = flag ? -x : (x + 3)\n` +
    `arr = [{k: "a"}, {k: "b"}]\nroot = Stack([Text(arr[1].k), Stat("V", v)])`,
  `root = Stack([Text("unterminated), Badge("ok", "bad-tone"`,
  `a = b\nb = a\nroot = Stack([a, UnknownWidget(1, 2), Text("safe")])`,
  `root = Markdown("line1\n\`\`\`go\nx = 1\n\`\`\`\nline2")`,
  `cond = false\nres = cond\n// mid comment\n? Text("T")\n: Text("F")\nroot = Stack([res])`,
  `items = [{n: "b", v: 2.345}, {n: "a", v: 1.678}]\nsorted = @Sort(items, "n", "asc")\n` +
    `rows = @Each(sorted, "it", Text(it.n + ":" + @Round(it.v, 1)))\nroot = Stack(rows)`,
  `root = Text("hi \\uD83D\\uDE00 \\"quoted\\" \\\\ end")`,
  `root = Stack([Text("bad\\"), Stat("n", 1e+), Text("ok")])`,
  `$a = 10\n$b = "hello"\nroot = Form("f1", [FormControl("Name", Input("name", "ph", $b)), ` +
    `Button("Go", Action([@Set($a, $a + 1), @ToAssistant("done")]), "primary")])`,
  `root = Tabs([TabItem("t1", "One", [Text("A")]), TabItem("t2", "Two", [Text("B")])], "t2")`,
  `root = Table([Col("K", ["a", "b"]), Col("V", [1, 2])])`,
  `root = BarChart(["Q1", "Q2"], [Series("Rev", [10, 20])], "Sales")`,
  `root = Text(${"(".repeat(140)}"deep"${")".repeat(140)})`,
];

const STREAM_CHUNKS: string[] = [
  `$s = "中文`,
  `😀"\r\n`,
  `a = true\r`,
  `\n? Text($s)\n`,
  `: Text("no")\n`,
  `// comment line\n`,
  `# hash comment\n`,
  `root = Stack([a, Badge("ok")])\n`,
  `root = Text("redefined")\n`,
  `x = ([{`,
  `}])\n`,
];

export const openuiStreamingFuzzTest = test<Act, { ops: number }, { openui: typeof openuiFuzzHost }>({
  id: "openui-streaming-equivalence-fuzz",
  description:
    "Verify OpenUI Lang 1.0 chunked streaming equivalence, concurrent parsing, " +
    "SerializeTree round-trip, @OpenUrl policy, and headless RenderDocument hygiene",
  bug: "planted_stream_mismatch",
  maxSteps: 14,
  concurrency: 3,
  hosts: { openui: openuiFuzzHost },
  state: () => ({ ops: 0 }),
  choices(): Choice<Act>[] {
    return [
      generated(
        "feed_chunks",
        g.object({
          op: g.constant("feed_chunks" as const),
          program: g.oneOf(...FUZZ_CORPUS.map((p) => g.constant(p))),
          splits: g.array(g.int(0, 260), { min: 1, max: 20 }),
        }),
        6,
      ),
      generated(
        "stream_write",
        g.object({
          op: g.constant("stream_write" as const),
          delta: g.oneOf(...STREAM_CHUNKS.map((d) => g.constant(d))),
        }),
        4,
      ),
      choice<Act>({ op: "stream_snapshot" }, 2),
      choice<Act>({ op: "stream_end" }, 3),
      choice<Act>({ op: "check_roundtrip", program: FUZZ_CORPUS[0] }, 1),
      choice<Act>({ op: "check_roundtrip", program: FUZZ_CORPUS[2] }, 1),
      choice<Act>({ op: "check_roundtrip", program: FUZZ_CORPUS[7] }, 1),
      choice<Act>({ op: "check_roundtrip", program: FUZZ_CORPUS[10] }, 1),
      choice<Act>({ op: "check_open_url_policy", url: "javascript:alert(1)" }, 1),
      choice<Act>({ op: "check_open_url_policy", url: "file:///etc/passwd" }, 1),
      choice<Act>({ op: "check_open_url_policy", url: "data:text/html,<h1>x</h1>" }, 1),
      choice<Act>({ op: "check_open_url_policy", url: "https://example.com/ok" }, 1),
      choice<Act>(
        {
          op: "check_merge_patch",
          program: `root = Stack([a, b])\na = Text("A")\nb = Text("B")`,
          patch: `b = null\nc = Text("C")\nroot = Stack([a, c])`,
        },
        1,
      ),
      choice<Act>({ op: "check_render_doc", program: FUZZ_CORPUS[0] }, 1),
      choice<Act>({ op: "check_render_doc", program: FUZZ_CORPUS[10] }, 1),
      choice<Act>({ op: "check_render_doc", program: FUZZ_CORPUS[11] }, 1),
      choice<Act>({ op: "check_render_doc", program: FUZZ_CORPUS[12] }, 1),
      choice<Act>({ op: "check_render_doc", program: FUZZ_CORPUS[13] }, 1),
    ];
  },
  act(w, a) {
    w.state.ops += 1;
    w.hosts.openui.send(a);
  },
  reply(_w, sent, raw) {
    const r = raw as Reply;
    assert(!r.panicked, "no-panic", `${sent.action.op} panicked: ${r.panic ?? ""}`);
    assert(r.ok, "action-ok", `${sent.action.op} failed: ${r.error ?? ""}`);
    assert(
      r.jsonMarshalOk !== false,
      "json-marshal-safe",
      `${sent.action.op} unserializable: ${r.marshalError ?? ""}`,
    );
    switch (sent.action.op) {
      case "feed_chunks":
      case "stream_end":
        assert(r.streamMatches === true, "stream-equals-batch", `StreamParser != ParseBatch: ${r.error ?? ""}`);
        break;
      case "check_roundtrip":
        assert(r.roundTripOk === true, "serialize-roundtrip", `SerializeTree mismatch: ${r.roundTripDiff ?? ""}`);
        break;
      case "check_open_url_policy":
        if (sent.action.url.startsWith("https://")) {
          assert((r.emittedUrls?.length ?? 0) === 1, "openurl-allows-https", "expected https allowed");
        } else {
          assert(
            (r.emittedUrls?.length ?? 0) === 0,
            "openurl-blocks-unsafe",
            `unsafe URL allowed: ${JSON.stringify(r.emittedUrls)}`,
          );
        }
        break;
      case "check_render_doc":
        assert(r.renderOk === true, "render-ok", "RenderDocument failed");
        assert((r.reactiveErrors ?? 0) === 0, "render-reactive-clean", `reactive errors: ${r.reactiveErrors}`);
        break;
    }
  },
  check(w) {
    assert(w.snapshots.openui.bufferLen >= 0, "snap-valid", "invalid snapshot");
  },
});

export const openuiBoundsAndSpecTest = test<Act, { ops: number }, { openui: typeof openuiSpecHost }>({
  id: "openui-bounds-and-spec-invariants",
  description:
    "Guard OpenUI Lang 1.0 bounds/DoS/deadlock/query-order invariants (BUG-OUI-1..4,6..10) " +
    "and Query re-run failure retention spec",
  bug: "planted_stream_mismatch",
  maxSteps: 10,
  concurrency: 2,
  hosts: { openui: openuiSpecHost },
  state: () => ({ ops: 0 }),
  choices(): Choice<Act>[] {
    return [
      generated(
        "feed_chunks",
        g.object({
          op: g.constant("feed_chunks" as const),
          program: g.oneOf(...FUZZ_CORPUS.slice(0, 10).map((p) => g.constant(p))),
          splits: g.array(g.int(0, 180), { min: 1, max: 14 }),
        }),
        4,
      ),
      choice<Act>({ op: "check_round_extreme", program: `root = Stat("R", @Round(1.5, 400))` }, 1),
      choice<Act>({ op: "check_round_extreme", program: `root = Stat("R", @Round(1.5, -400))` }, 1),
      choice<Act>({ op: "check_left_deep_sum", depth: 200 }, 1),
      choice<Act>({ op: "check_dag_blowup", depth: 15 }, 1),
      choice<Act>({ op: "check_string_blowup", depth: 18 }, 1),
      choice<Act>({ op: "check_mathtree_blowup", depth: 15 }, 1),
      choice<Act>(
        {
          op: "check_split_fence_md",
          rawMd: "Intro\n```openui\nroot = Markdown(\"```go\nfmt.Println(1)\n```\")\n```\nOutro",
        },
        1,
      ),
      choice<Act>({ op: "check_split_newline_esc" }, 1),
      choice<Act>({ op: "check_sync_deadlock" }, 1),
      choice<Act>({ op: "check_query_rerun_fail" }, 2),
      choice<Act>({ op: "check_query_dep_order" }, 1),
    ];
  },
  act(w, a) {
    w.state.ops += 1;
    w.hosts.openui.send(a);
  },
  reply(_w, sent, raw) {
    const r = raw as Reply;
    assert(!r.panicked, "no-panic", `${sent.action.op} panicked: ${r.panic ?? ""}`);
    assert(r.ok, "action-ok", `${sent.action.op} failed: ${r.error ?? ""}`);
    assert(
      r.jsonMarshalOk !== false,
      "json-marshal-safe",
      `${sent.action.op} produced unserializable value: ${r.marshalError ?? ""}`,
    );
    switch (sent.action.op) {
      case "feed_chunks":
        assert(r.streamMatches === true, "stream-equals-batch", `StreamParser != ParseBatch: ${r.error ?? ""}`);
        break;
      case "check_left_deep_sum":
        assert(
          r.rootText === String(sent.action.depth) || (r.errorCount ?? 0) > 0,
          "left-deep-sum-no-silent-zero",
          `Left-deep sum silently returned ${JSON.stringify(r.rootText)} with 0 errors`,
        );
        break;
      case "check_dag_blowup":
        assert(
          (r.summaryBytes ?? 0) <= 512 * 1024 && (r.serializeBytes ?? 0) <= 512 * 1024,
          "dag-node-count-bounded",
          `DAG exceeded bounds: summaryBytes=${r.summaryBytes} serializeBytes=${r.serializeBytes}`,
        );
        break;
      case "check_string_blowup":
        assert(
          (r.summaryBytes ?? 0) <= 1024 * 1024,
          "string-concat-bounded",
          `String concat exceeded bounds: summaryBytes=${r.summaryBytes}`,
        );
        break;
      case "check_mathtree_blowup":
        assert(
          (r.mathElements ?? 0) <= 10000 && (r.summaryBytes ?? 0) <= 512 * 1024,
          "mathtree-respects-budget",
          `applyMathTree exceeded budget: elements=${r.mathElements} summaryBytes=${r.summaryBytes}`,
        );
        break;
      case "check_split_fence_md":
        assert(r.openuiSegValid === true, "split-openui-fence-safe", "SplitOpenUISegments broke nested fence");
        break;
      case "check_split_newline_esc":
        assert(
          r.rootText === "ok" && (r.errorCount ?? 0) === 0,
          "split-newline-escape",
          `Expected rootText="ok" with 0 errors, got ${JSON.stringify(r.rootText)} errs=${r.errorCount}`,
        );
        break;
      case "check_sync_deadlock":
        assert(!r.deadlocked, "sync-document-no-deadlock", "RenderDocument + SyncDocument deadlocked");
        break;
      case "check_query_rerun_fail":
        assert(
          r.staleQueryUsed === true,
          "query-rerun-fail-retains-latest",
          `Expected failed Query re-run to retain latest result, got rootText=${JSON.stringify(r.rootText)}`,
        );
        break;
      case "check_query_dep_order":
        assert(!r.staleQueryUsed, "query-dep-order-no-stale-call", "Dependent query ran with stale upstream value");
        break;
    }
  },
  check(w) {
    assert(w.snapshots.openui.bufferLen >= 0, "snap-valid", "invalid snapshot");
  },
});
