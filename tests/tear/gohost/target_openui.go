package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"sync"
	"time"

	chatui "github.com/Rycen7822/NeoWarp/internal/desktop/chat"
	"github.com/Rycen7822/NeoWarp/internal/desktop/chat/openui"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/procutil"
	"github.com/egoist/mygo/ui"
)

func runProbeAndExit(name string) {
	switch name {
	case "sync_deadlock":
		lib := openui.DefaultNeoWarpLibrary()
		doc1 := openui.ParseBatch(lib, "$x = \"v1\"\nroot = Text(\"Val: \" + $x)")
		doc2 := openui.ParseBatch(lib, "$x = \"v2\"\nroot = Text(\"Val: \" + $x)")
		rt := openui.NewRuntime(nil)
		rt.SyncDocument(doc1)
		toks := kit.ResolveTokensOrDefault(kit.Tokens{})
		tt := ui.NewTester(func() {
			openui.RenderDocument(openui.RenderProps{
				Tokens:  toks,
				Doc:     doc1,
				Runtime: rt,
			})
		}, 400, 300)
		defer tt.Close()
		tt.Frame()
		rt.SyncDocument(doc2)
		os.Exit(0)
	default:
		fmt.Fprintf(os.Stderr, "unknown probe %q\n", name)
		os.Exit(2)
	}
}

func init() {
	registerTarget("openui_stream", openOpenUITarget)
}

type openuiTarget struct {
	mu      sync.Mutex
	lib     *openui.LibrarySpec
	sp      *openui.StreamParser
	rawBuf  strings.Builder
	ended   bool
	bugMode string
}

type openuiAction struct {
	Op      string   `json:"op"`
	Program string   `json:"program,omitempty"`
	Splits  []int    `json:"splits,omitempty"`
	Delta   string   `json:"delta,omitempty"`
	Depth   int      `json:"depth,omitempty"`
	Patch   string   `json:"patch,omitempty"`
	RawMD   string   `json:"rawMd,omitempty"`
	URL     string   `json:"url,omitempty"`
	Chunks  []string `json:"chunks,omitempty"`
}

type openuiReply struct {
	OK             bool     `json:"ok"`
	Error          string   `json:"error,omitempty"`
	StreamMatches  bool     `json:"streamMatches"`
	JSONMarshalOK  bool     `json:"jsonMarshalOk"`
	MarshalError   string   `json:"marshalError,omitempty"`
	SummaryBytes   int      `json:"summaryBytes"`
	SerializeBytes int      `json:"serializeBytes"`
	RoundTripOK    bool     `json:"roundTripOk"`
	RoundTripDiff  string   `json:"roundTripDiff,omitempty"`
	RootText       string   `json:"rootText,omitempty"`
	ErrorCount     int      `json:"errorCount"`
	Deadlocked     bool     `json:"deadlocked,omitempty"`
	OpenUISegValid bool     `json:"openuiSegValid,omitempty"`
	EmittedURLs    []string `json:"emittedUrls,omitempty"`
	StaleQueryUsed bool     `json:"staleQueryUsed,omitempty"`
	MathElements   int      `json:"mathElements,omitempty"`
	RenderOK       bool     `json:"renderOk,omitempty"`
	ReactiveErrors int      `json:"reactiveErrors,omitempty"`
}

type openuiSnap struct {
	BufferLen  int  `json:"bufferLen"`
	Ended      bool `json:"ended"`
	HasRoot    bool `json:"hasRoot"`
	ErrorCount int  `json:"errorCount"`
}

func openOpenUITarget(_ context.Context, req openRequest) (targetInstance, error) {
	lib := openui.DefaultNeoWarpLibrary()
	return &openuiTarget{
		lib:     lib,
		sp:      openui.NewStreamParser(lib),
		bugMode: req.Bug,
	}, nil
}

func (t *openuiTarget) Act(_ context.Context, raw json.RawMessage) (any, error) {
	var a openuiAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "feed_chunks":
		return t.opFeedChunks(a), nil
	case "stream_write":
		return t.opStreamWrite(a.Delta), nil
	case "stream_end":
		return t.opStreamEnd(), nil
	case "stream_snapshot":
		return t.opStreamSnapshot(), nil
	case "check_dag_blowup":
		return t.opDAGBlowup(a.Depth), nil
	case "check_string_blowup":
		return t.opStringBlowup(a.Depth), nil
	case "check_mathtree_blowup":
		return t.opMathTreeBlowup(a.Depth), nil
	case "check_left_deep_sum":
		return t.opLeftDeepSum(a.Depth), nil
	case "check_round_extreme":
		return t.opRoundExtreme(a.Program), nil
	case "check_split_fence_md":
		return t.opSplitFenceMD(a.RawMD), nil
	case "check_split_newline_esc":
		return t.opSplitNewlineEsc(), nil
	case "check_roundtrip":
		return t.opRoundTrip(a.Program), nil
	case "check_sync_deadlock":
		return t.opSyncDeadlock(), nil
	case "check_query_rerun_fail":
		return t.opQueryRerunFail(), nil
	case "check_query_dep_order":
		return t.opQueryDepOrder(), nil
	case "check_open_url_policy":
		return t.opOpenURLPolicy(a.URL), nil
	case "check_merge_patch":
		return t.opMergePatch(a.Program, a.Patch), nil
	case "check_render_doc":
		return t.opRenderDoc(a.Program), nil
	default:
		return nil, fmt.Errorf("unknown openui op %q", a.Op)
	}
}

func (t *openuiTarget) opFeedChunks(a openuiAction) openuiReply {
	chunks := a.Chunks
	if len(chunks) == 0 {
		chunks = sliceByOffsets(a.Program, a.Splits)
	}
	full := strings.Join(chunks, "")
	sp := openui.NewStreamParser(t.lib)
	for _, ch := range chunks {
		d := sp.WriteChunk(ch)
		if _, err := json.Marshal(d.Summarize()); err != nil {
			return openuiReply{
				OK:            true,
				StreamMatches: false,
				JSONMarshalOK: false,
				MarshalError:  err.Error(),
			}
		}
	}
	streamDoc := sp.End()
	batchDoc := openui.ParseBatch(t.lib, full)

	streamBytes, sErr := json.Marshal(streamDoc.Summarize())
	if sErr != nil {
		return openuiReply{OK: true, JSONMarshalOK: false, MarshalError: "stream: " + sErr.Error()}
	}
	batchBytes, bErr := json.Marshal(batchDoc.Summarize())
	if bErr != nil {
		return openuiReply{OK: true, JSONMarshalOK: false, MarshalError: "batch: " + bErr.Error()}
	}
	var sv, bv any
	_ = json.Unmarshal(streamBytes, &sv)
	_ = json.Unmarshal(batchBytes, &bv)
	matches := reflect.DeepEqual(sv, bv)
	if t.bugMode == "planted_stream_mismatch" {
		matches = false
	}
	errMsg := ""
	if !matches {
		errMsg = fmt.Sprintf("stream=%s != batch=%s", string(streamBytes), string(batchBytes))
	}
	return openuiReply{
		OK:            true,
		StreamMatches: matches,
		JSONMarshalOK: true,
		SummaryBytes:  len(streamBytes),
		ErrorCount:    len(streamDoc.Errors),
		Error:         errMsg,
	}
}

func (t *openuiTarget) opStreamWrite(delta string) openuiReply {
	t.mu.Lock()
	if t.ended {
		t.rawBuf.Reset()
		t.ended = false
	}
	t.rawBuf.WriteString(delta)
	doc := t.sp.WriteChunk(delta)
	t.mu.Unlock()

	b, err := json.Marshal(doc.Summarize())
	if err != nil {
		return openuiReply{OK: true, JSONMarshalOK: false, MarshalError: err.Error()}
	}
	return openuiReply{
		OK:            true,
		StreamMatches: true,
		JSONMarshalOK: true,
		SummaryBytes:  len(b),
		ErrorCount:    len(doc.Errors),
	}
}

func (t *openuiTarget) opStreamEnd() openuiReply {
	t.mu.Lock()
	t.ended = true
	full := t.rawBuf.String()
	streamDoc := t.sp.End()
	t.mu.Unlock()

	batchDoc := openui.ParseBatch(t.lib, full)
	sb, sErr := json.Marshal(streamDoc.Summarize())
	if sErr != nil {
		return openuiReply{OK: true, JSONMarshalOK: false, MarshalError: sErr.Error()}
	}
	bb, bErr := json.Marshal(batchDoc.Summarize())
	if bErr != nil {
		return openuiReply{OK: true, JSONMarshalOK: false, MarshalError: bErr.Error()}
	}
	var sv, bv any
	_ = json.Unmarshal(sb, &sv)
	_ = json.Unmarshal(bb, &bv)
	matches := reflect.DeepEqual(sv, bv)
	if t.bugMode == "planted_stream_mismatch" {
		matches = false
	}
	errMsg := ""
	if !matches {
		errMsg = fmt.Sprintf("stream=%s != batch=%s", string(sb), string(bb))
	}
	return openuiReply{
		OK:            true,
		StreamMatches: matches,
		JSONMarshalOK: true,
		SummaryBytes:  len(sb),
		ErrorCount:    len(streamDoc.Errors),
		Error:         errMsg,
	}
}

func (t *openuiTarget) opStreamSnapshot() openuiReply {
	doc := t.sp.Snapshot()
	b, err := json.Marshal(doc.Summarize())
	if err != nil {
		return openuiReply{OK: true, JSONMarshalOK: false, MarshalError: err.Error()}
	}
	return openuiReply{
		OK:            true,
		StreamMatches: true,
		JSONMarshalOK: true,
		SummaryBytes:  len(b),
		ErrorCount:    len(doc.Errors),
	}
}

func (t *openuiTarget) opDAGBlowup(depth int) openuiReply {
	if depth <= 0 || depth > 16 {
		depth = 15
	}
	lines := make([]string, 0, depth+2)
	lines = append(lines, `n0 = Text("x")`)
	for i := 1; i <= depth; i++ {
		lines = append(lines, fmt.Sprintf("n%d = Stack([n%d, n%d])", i, i-1, i-1))
	}
	lines = append(lines, fmt.Sprintf("root = n%d", depth))
	doc := openui.ParseBatch(t.lib, strings.Join(lines, "\n"))
	sb, sErr := json.Marshal(doc.Summarize())
	if sErr != nil {
		return openuiReply{OK: true, JSONMarshalOK: false, MarshalError: sErr.Error()}
	}
	ser := openui.SerializeTree(doc.Root, t.lib, doc.StateDefaults)
	return openuiReply{
		OK:             true,
		JSONMarshalOK:  true,
		SummaryBytes:   len(sb),
		SerializeBytes: len(ser),
		ErrorCount:     len(doc.Errors),
	}
}

func (t *openuiTarget) opStringBlowup(depth int) openuiReply {
	if depth <= 0 || depth > 18 {
		depth = 18
	}
	lines := make([]string, 0, depth+2)
	lines = append(lines, `s0 = "0123456789abcdef"`)
	for i := 1; i <= depth; i++ {
		lines = append(lines, fmt.Sprintf("s%d = s%d + s%d", i, i-1, i-1))
	}
	lines = append(lines, fmt.Sprintf("root = Text(s%d)", depth))
	doc := openui.ParseBatch(t.lib, strings.Join(lines, "\n"))
	sb, sErr := json.Marshal(doc.Summarize())
	if sErr != nil {
		return openuiReply{OK: true, JSONMarshalOK: false, MarshalError: sErr.Error()}
	}
	return openuiReply{
		OK:            true,
		JSONMarshalOK: true,
		SummaryBytes:  len(sb),
		ErrorCount:    len(doc.Errors),
	}
}

func countArrayLeaves(v any) int {
	arr, ok := v.([]any)
	if !ok {
		return 1
	}
	total := 0
	for _, el := range arr {
		total += countArrayLeaves(el)
	}
	return total
}

func (t *openuiTarget) opMathTreeBlowup(depth int) openuiReply {
	if depth <= 0 || depth > 16 {
		depth = 15
	}
	lines := make([]string, 0, depth+3)
	lines = append(lines, "v0 = [-1]")
	for i := 1; i <= depth; i++ {
		lines = append(lines, fmt.Sprintf("v%d = [v%d, v%d]", i, i-1, i-1))
	}
	lines = append(lines, fmt.Sprintf("res = @Abs(v%d)", depth))
	lines = append(lines, `root = List(res)`)
	doc := openui.ParseBatch(t.lib, strings.Join(lines, "\n"))
	leaves := 0
	if doc.Root != nil {
		leaves = countArrayLeaves(doc.Root.Props["items"])
	}
	sb, sErr := json.Marshal(doc.Summarize())
	if sErr != nil {
		return openuiReply{OK: true, JSONMarshalOK: false, MarshalError: sErr.Error()}
	}
	return openuiReply{
		OK:            true,
		JSONMarshalOK: true,
		SummaryBytes:  len(sb),
		MathElements:  leaves,
		ErrorCount:    len(doc.Errors),
	}
}

func (t *openuiTarget) opLeftDeepSum(n int) openuiReply {
	if n <= 0 || n > 300 {
		n = 200
	}
	ones := make([]string, n)
	for i := range ones {
		ones[i] = "1"
	}
	src := fmt.Sprintf("total = %s\nroot = Stat(\"Sum\", total)", strings.Join(ones, " + "))
	doc := openui.ParseBatch(t.lib, src)
	valStr := ""
	if doc.Root != nil {
		valStr = fmt.Sprintf("%v", doc.Root.Props["value"])
	}
	return openuiReply{
		OK:            true,
		JSONMarshalOK: true,
		RootText:      valStr,
		ErrorCount:    len(doc.Errors),
	}
}

func (t *openuiTarget) opRoundExtreme(program string) openuiReply {
	if program == "" {
		program = `root = Stat("R", @Round(1.5, 400))`
	}
	doc := openui.ParseBatch(t.lib, program)
	b, err := json.Marshal(doc.Summarize())
	if err != nil {
		return openuiReply{
			OK:            true,
			JSONMarshalOK: false,
			MarshalError:  err.Error(),
			ErrorCount:    len(doc.Errors),
		}
	}
	valStr := ""
	if doc.Root != nil {
		valStr = fmt.Sprintf("%v", doc.Root.Props["value"])
	}
	return openuiReply{
		OK:            true,
		JSONMarshalOK: true,
		SummaryBytes:  len(b),
		RootText:      valStr,
		ErrorCount:    len(doc.Errors),
	}
}

func (t *openuiTarget) opSplitFenceMD(rawMD string) openuiReply {
	segs := chatui.SplitOpenUISegments(rawMD)
	ouiCount := 0
	allValid := true
	for _, seg := range segs {
		if seg.Kind == chatui.BodySegmentOpenUI {
			ouiCount++
			doc := openui.ParseBatch(t.lib, seg.Text)
			if doc.Root == nil || doc.Incomplete || len(doc.Errors) > 0 {
				allValid = false
			}
		}
	}
	return openuiReply{
		OK:             true,
		JSONMarshalOK:  true,
		OpenUISegValid: allValid && ouiCount > 0,
	}
}

func (t *openuiTarget) opSplitNewlineEsc() openuiReply {
	src := "a = \"foo\\\n\"\nroot = Text(\"ok\")"
	doc := openui.ParseBatch(t.lib, src)
	rootText := ""
	if doc.Root != nil {
		rootText = fmt.Sprintf("%v", doc.Root.Props["text"])
	}
	return openuiReply{
		OK:            true,
		JSONMarshalOK: true,
		RootText:      rootText,
		ErrorCount:    len(doc.Errors),
	}
}

func (t *openuiTarget) opRoundTrip(program string) openuiReply {
	doc := openui.ParseBatch(t.lib, program)
	if doc.Root == nil {
		return openuiReply{OK: true, JSONMarshalOK: true, RoundTripOK: true, ErrorCount: len(doc.Errors)}
	}
	ser := openui.SerializeTree(doc.Root, t.lib, doc.StateDefaults)
	rtDoc := openui.ParseBatch(t.lib, ser)
	b1, err1 := json.Marshal(doc.Summarize()["root"])
	b2, err2 := json.Marshal(rtDoc.Summarize()["root"])
	if err1 != nil || err2 != nil {
		return openuiReply{
			OK:            true,
			JSONMarshalOK: false,
			MarshalError:  fmt.Sprintf("e1=%v e2=%v", err1, err2),
		}
	}
	var v1, v2 any
	_ = json.Unmarshal(b1, &v1)
	_ = json.Unmarshal(b2, &v2)
	ok := reflect.DeepEqual(v1, v2)
	diff := ""
	if !ok {
		diff = fmt.Sprintf("orig=%s rt=%s ser=%q", string(b1), string(b2), ser)
	}
	return openuiReply{
		OK:             true,
		JSONMarshalOK:  true,
		RoundTripOK:    ok,
		RoundTripDiff:  diff,
		SerializeBytes: len(ser),
	}
}

func (t *openuiTarget) opSyncDeadlock() openuiReply {
	exe, err := os.Executable()
	if err != nil {
		return openuiReply{OK: false, Error: err.Error()}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 450*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-probe", "sync_deadlock")
	procutil.HideWindow(cmd)
	out, err := cmd.CombinedOutput()
	if ctx.Err() == context.DeadlineExceeded || strings.Contains(string(out), "deadlock") {
		return openuiReply{
			OK:            true,
			JSONMarshalOK: true,
			Deadlocked:    true,
			Error:         "RenderDocument + SyncDocument deadlocked",
		}
	}
	if err != nil {
		return openuiReply{OK: false, JSONMarshalOK: true, Error: err.Error()}
	}
	return openuiReply{OK: true, JSONMarshalOK: true, Deadlocked: false}
}

func (t *openuiTarget) opQueryRerunFail() openuiReply {
	src := strings.Join([]string{
		`$q = "ok"`,
		`data = Query("search", {q: $q}, "fallback")`,
		`root = Text(data)`,
	}, "\n")
	doc := openui.ParseBatch(t.lib, src)
	rt := openui.NewRuntime(func(_ string, args map[string]any) (any, error) {
		if args["q"] == "fail" {
			return nil, errors.New("backend failed")
		}
		return "live-ok", nil
	})
	rt.SyncDocument(doc)
	d1 := rt.EvaluateCurrent()
	firstText := ""
	if d1.Root != nil {
		firstText = fmt.Sprintf("%v", d1.Root.Props["text"])
	}
	rt.SetState("$q", "fail")
	d2 := rt.EvaluateCurrent()
	secondText := ""
	if d2.Root != nil {
		secondText = fmt.Sprintf("%v", d2.Root.Props["text"])
	}
	return openuiReply{
		OK:             true,
		JSONMarshalOK:  true,
		RootText:       firstText + " -> " + secondText,
		StaleQueryUsed: firstText == "live-ok" && secondText == "live-ok",
	}
}

func (t *openuiTarget) opQueryDepOrder() openuiReply {
	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()
	src := strings.Join([]string{
		`$id = "1"`,
		`q2 = Query("fetchDetail", {id: $id, key: q1}, "none")`,
		`q1 = Query("fetchKey", {id: $id}, "init")`,
		`root = Text(q2)`,
	}, "\n")
	doc := openui.ParseBatch(t.lib, src)
	staleArgSeen := false
	rt := openui.NewRuntime(func(tool string, args map[string]any) (any, error) {
		if tool == "fetchKey" {
			return "k-" + fmt.Sprintf("%v", args["id"]), nil
		}
		if tool == "fetchDetail" {
			id := fmt.Sprintf("%v", args["id"])
			key := fmt.Sprintf("%v", args["key"])
			if key != "k-"+id {
				staleArgSeen = true
			}
			return "detail-" + id + "-" + key, nil
		}
		return nil, nil
	})
	rt.SyncDocument(doc)
	rt.SetState("$id", "2")
	return openuiReply{
		OK:             true,
		JSONMarshalOK:  true,
		StaleQueryUsed: staleArgSeen,
	}
}

func (t *openuiTarget) opOpenURLPolicy(rawURL string) openuiReply {
	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()
	src := fmt.Sprintf(`root = Button("Go", Action([@OpenUrl(%q)]))`, rawURL)
	doc := openui.ParseBatch(t.lib, src)
	rt := openui.NewRuntime(nil)
	rt.SyncDocument(doc)
	var emitted []string
	if doc.Root != nil {
		if plan, ok := doc.Root.Props["action"].(*openui.ActionPlan); ok {
			rt.DispatchAction(plan, "", func(ev openui.ActionEvent) {
				if u, ok := ev.Params["url"].(string); ok {
					emitted = append(emitted, u)
				}
			})
		}
	}
	return openuiReply{
		OK:            true,
		JSONMarshalOK: true,
		EmittedURLs:   emitted,
	}
}

func (t *openuiTarget) opMergePatch(baseSrc, patchSrc string) openuiReply {
	merged, _ := openui.MergePatch(baseSrc, patchSrc)
	doc := openui.ParseBatch(t.lib, merged)
	b, err := json.Marshal(doc.Summarize())
	if err != nil {
		return openuiReply{OK: true, JSONMarshalOK: false, MarshalError: err.Error()}
	}
	return openuiReply{
		OK:            true,
		JSONMarshalOK: true,
		SummaryBytes:  len(b),
		ErrorCount:    len(doc.Errors),
	}
}

func (t *openuiTarget) opRenderDoc(program string) openuiReply {
	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()
	doc := openui.ParseBatch(t.lib, program)
	rt := openui.NewRuntime(nil)
	rt.SyncDocument(doc)
	toks := kit.ResolveTokensOrDefault(kit.Tokens{})
	tt := ui.NewTester(func() {
		openui.RenderDocument(openui.RenderProps{
			Tokens:  toks,
			Doc:     doc,
			Runtime: rt,
		})
	}, 800, 600)
	defer tt.Close()
	tt.Frame()
	reErrs := len(tt.Untracked()) + len(tt.OwnedWrites()) + len(tt.StoreWrites()) + len(tt.StaticEffects())
	return openuiReply{
		OK:             true,
		JSONMarshalOK:  true,
		RenderOK:       true,
		ReactiveErrors: reErrs,
		ErrorCount:     len(doc.Errors),
	}
}

func (t *openuiTarget) Observe(_ context.Context) (any, error) {
	t.mu.Lock()
	bufLen := t.rawBuf.Len()
	ended := t.ended
	t.mu.Unlock()
	snap := t.sp.Snapshot()
	return openuiSnap{
		BufferLen:  bufLen,
		Ended:      ended,
		HasRoot:    snap != nil && snap.Root != nil,
		ErrorCount: len(snap.Errors),
	}, nil
}

func (t *openuiTarget) Close() error { return nil }

func sliceByOffsets(s string, splits []int) []string {
	if len(s) == 0 {
		return []string{""}
	}
	if len(splits) == 0 {
		return []string{s}
	}
	n := len(s)
	pts := make([]int, 0, len(splits))
	for _, p := range splits {
		if p < 0 {
			p = 0
		}
		if p > n {
			p = n
		}
		pts = append(pts, p)
	}
	for i := 0; i < len(pts); i++ {
		for j := i + 1; j < len(pts); j++ {
			if pts[j] < pts[i] {
				pts[i], pts[j] = pts[j], pts[i]
			}
		}
	}
	var out []string
	prev := 0
	for _, p := range pts {
		if p > prev {
			out = append(out, s[prev:p])
			prev = p
		}
	}
	if prev < n {
		out = append(out, s[prev:])
	}
	if len(out) == 0 {
		return []string{s}
	}
	return out
}
