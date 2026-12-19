package desktop

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/chat/journal"
	"github.com/Rycen7822/NeoWarp/internal/desktop/approvals"
	chatui "github.com/Rycen7822/NeoWarp/internal/desktop/chat"
	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/pdf"
	"github.com/Rycen7822/NeoWarp/internal/desktop/research"
	"github.com/Rycen7822/NeoWarp/internal/extensions"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/internal/procutil"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/protocol/researchv1"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/Rycen7822/NeoWarp/protocol/viewsv1"
	"github.com/egoist/mygo/ui"
)

const adeTestPluginJS = `const JSONRPC = "2.0";
function writeFrame(msg) {
  process.stdout.write(JSON.stringify(msg) + "\n");
}
let buf = "";
process.stdin.setEncoding("utf8");
process.stdin.on("data", (chunk) => {
  buf += chunk;
  let nl;
  while ((nl = buf.indexOf("\n")) !== -1) {
    const line = buf.slice(0, nl).trim();
    buf = buf.slice(nl + 1);
    if (!line) continue;
    const req = JSON.parse(line);
    const reply = (result) => writeFrame({ jsonrpc: JSONRPC, id: req.id, result });
    if (req.method === "plugin.initialize") {
      reply({ ok: true, pid: process.pid });
    } else if (req.method === "plugin.activate") {
      reply({ activated: true, pid: process.pid });
    } else if (req.method === "plugin.deactivate") {
      reply({ deactivated: true });
    } else if (req.method === "plugin.command.invoke") {
      reply({ ok: true, pid: process.pid, command: req.params?.command ?? "" });
    } else {
      writeFrame({ jsonrpc: JSONRPC, id: req.id, error: { code: -32601, message: "unknown" } });
    }
  }
});
process.stdin.on("end", () => process.exit(0));
`

func writeADETestPlugin(t *testing.T, dir, pluginID string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir plugin dir: %v", err)
	}
	manifest := fmt.Sprintf(`{
		"id": %q,
		"version": "1.0.0",
		"apiVersion": "1",
		"runtime": "node",
		"entry": "plugin.mjs",
		"activation": ["onCommand:ade.ping"],
		"capabilities": ["workspace.read"],
		"lifecycle": {
			"group": "ade-test",
			"idleTimeoutMs": 5000,
			"isolation": "dedicated"
		},
		"limits": {
			"concurrentRequests": 4,
			"queueBytes": 65536
		}
	}`, pluginID)
	if err := os.WriteFile(filepath.Join(dir, extensions.ManifestFileName), []byte(manifest), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.mjs"), []byte(adeTestPluginJS), 0o644); err != nil {
		t.Fatalf("write plugin.mjs: %v", err)
	}
}

func buildTestPDF(title, author string, pageTexts []string) ([]byte, string) {
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.7\n")
	buf.WriteString("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")

	kids := make([]string, len(pageTexts))
	for i := range pageTexts {
		kids[i] = fmt.Sprintf("%d 0 R", 3+i*2)
	}
	buf.WriteString(fmt.Sprintf(
		"2 0 obj\n<< /Type /Pages /Kids [%s] /Count %d >>\nendobj\n",
		strings.Join(kids, " "), len(pageTexts),
	))

	objNum := 3
	for _, txt := range pageTexts {
		contentObj := objNum + 1
		buf.WriteString(fmt.Sprintf(
			"%d 0 obj\n<< /Type /Page /Parent 2 0 R /Contents %d 0 R >>\nendobj\n",
			objNum, contentObj,
		))
		rawStream := []byte(fmt.Sprintf("BT /F1 12 Tf (%s) Tj ET", txt))
		var zbuf bytes.Buffer
		zw := zlib.NewWriter(&zbuf)
		_, _ = zw.Write(rawStream)
		_ = zw.Close()
		comp := zbuf.Bytes()
		buf.WriteString(fmt.Sprintf(
			"%d 0 obj\n<< /Length %d /Filter /FlateDecode >>\nstream\n",
			contentObj, len(comp),
		))
		buf.Write(comp)
		buf.WriteString("\nendstream\nendobj\n")
		objNum += 2
	}

	buf.WriteString(fmt.Sprintf(
		"%d 0 obj\n<< /Title (%s) /Author (%s) /Creator (NeoWarpADETest) >>\nendobj\n",
		objNum, title, author,
	))
	buf.WriteString("%%EOF\n")
	raw := buf.Bytes()
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:])
}

func TestNoHardcodedRGBOrWebViewInADEHost(t *testing.T) {
	hexRe := regexp.MustCompile(`#[0-9A-Fa-f]{3,8}\b`)
	for _, filename := range []string{"ade_host.go", "ade_daemon.go"} {
		data, err := os.ReadFile(filename)
		if err != nil {
			t.Fatalf("read %s: %v", filename, err)
		}
		src := string(data)
		if m := hexRe.FindString(src); m != "" {
			t.Fatalf("%s contains hardcoded hex color literal %q", filename, m)
		}
		for _, forbidden := range []string{".Hex(", "s.RGB(", "style.RGB(", "s.RGBA(", "style.RGBA(", "theme.RGB("} {
			if strings.Contains(src, forbidden) {
				t.Fatalf("%s contains forbidden color constructor %q", filename, forbidden)
			}
		}

		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, filename, data, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", filename, err)
		}
		for _, imp := range file.Imports {
			p := strings.Trim(imp.Path.Value, `"`)
			if strings.Contains(strings.ToLower(p), "webview") || strings.Contains(strings.ToLower(p), "webkit") {
				t.Fatalf("%s imports forbidden webview package %q", filename, p)
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if sel.Sel.Name == "WebView" || sel.Sel.Name == "NewWebView" {
					t.Fatalf("%s references forbidden selector .%s", filename, sel.Sel.Name)
				}
			}
			return true
		})
	}
}

func TestBasicTerminalStartupZeroOverhead(t *testing.T) {
	loadGhosttyForTest(t)

	dataDir := t.TempDir()
	wsDir := t.TempDir()
	pluginRoot := t.TempDir()
	writeADETestPlugin(t, filepath.Join(pluginRoot, "demo-plugin"), "thirdparty.ade.zero")

	sh, err := NewShell(ShellConfig{
		DataDir:     dataDir,
		TerminalDir: wsDir,
		ConnFactory: pipeConnFactory,
		InitialMode: ModeTerminal,
		PluginDiscoveryRoots: []extensions.DiscoveryRoot{
			{Path: pluginRoot, Origin: extensions.OriginThirdParty},
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1280, 720)
	tt.Frame()
	assertReactiveClean(t, tt)

	ade := sh.ADE()
	if ade == nil {
		t.Fatal("Shell.ADE() returned nil")
	}

	diag := sh.ADEDiagnostics()
	if !diag.BasicModeClean {
		t.Fatalf("expected BasicModeClean=true in basic terminal mode, got %+v", diag)
	}
	if diag.RegisteredPlugins != 1 {
		t.Fatalf("RegisteredPlugins = %d, want 1 (manifest discovery only)", diag.RegisteredPlugins)
	}
	if diag.OptionalProcesses != 0 || diag.LiveNodeProcesses != 0 {
		t.Fatalf("expected 0 optional/node procs at startup, got optional=%d node=%d",
			diag.OptionalProcesses, diag.LiveNodeProcesses)
	}
	if ade.ExtensionHost().SpawnCount() != 0 {
		t.Fatalf("ExtensionHost.SpawnCount() = %d, want 0 in basic mode", ade.ExtensionHost().SpawnCount())
	}
	if diag.ActiveRuntimeRefs != 0 || diag.ActiveTimers != 0 {
		t.Fatalf("expected ActiveRuntimeRefs=0 ActiveTimers=0, got refs=%d timers=%d",
			diag.ActiveRuntimeRefs, diag.ActiveTimers)
	}
	if diag.SQLiteConnections != 0 || diag.PythonKernels != 0 ||
		diag.BrowserWorkers != 0 || diag.ResearchGoroutines != 0 {
		t.Fatalf("expected zero heavy subsystems in basic mode, got %+v", diag)
	}
	if diag.ResearchActive || ade.ResearchWorkbench() != nil {
		t.Fatal("ResearchWorkbench must remain nil/inactive in basic terminal mode")
	}
	if diag.PDFActive || ade.PDFService() != nil {
		t.Fatal("PDFService must remain nil/inactive in basic terminal mode")
	}
	if diag.DaemonConnected || ade.DaemonClient() != nil {
		t.Fatal("Daemon IPC client must remain nil/disconnected in basic terminal mode")
	}
	if diag.DeclarativeStreams != 0 {
		t.Fatalf("DeclarativeStreams = %d, want 0", diag.DeclarativeStreams)
	}
}

func TestADEHostLiveOnDemandActivationAndTeardown(t *testing.T) {
	loadGhosttyForTest(t)

	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Fatalf("local node binary required for live ADE plugin activation test: %v", err)
	}

	ctx := context.Background()
	dataDir := t.TempDir()
	wsDir := t.TempDir()
	pluginDir := filepath.Join(t.TempDir(), "live-plugin")
	const pluginID = "thirdparty.ade.live"
	writeADETestPlugin(t, pluginDir, pluginID)

	pdfBytes, pdfDigest := buildTestPDF(
		"NeoWarp ADE Evaluation",
		"NeoWarp Team",
		[]string{"Page One Introduction", "Page Two Native Vector Charts", "Page Three Teardown"},
	)
	pdfRel := filepath.Join("docs", "report.pdf")
	pdfAbs := filepath.Join(wsDir, pdfRel)
	if err := os.MkdirAll(filepath.Dir(pdfAbs), 0o755); err != nil {
		t.Fatalf("mkdir docs: %v", err)
	}
	if err := os.WriteFile(pdfAbs, pdfBytes, 0o600); err != nil {
		t.Fatalf("write pdf: %v", err)
	}

	var pdfViewerCalled bool
	var pdfViewerTitle string
	var pdfLaunchedSpec pdf.SystemOpenSpec

	rtMgr, err := extensions.NewRuntimeManager(extensions.RuntimeManagerOptions{
		AllowSystemNode: true,
		SystemNodePath:  nodeBin,
	})
	if err != nil {
		t.Fatalf("NewRuntimeManager: %v", err)
	}

	sh, err := NewShell(ShellConfig{
		DataDir:     dataDir,
		TerminalDir: wsDir,
		ConnFactory: pipeConnFactory,
		InitialMode: ModeSplit,
		ExtensionHostOptions: extensions.HostOptions{
			Runtime: rtMgr,
		},
		PDFNativeViewer: func(
			_ context.Context,
			insp *pdf.Inspection,
			excerpt researchv1.PDFExcerptResult,
		) error {
			pdfViewerCalled = true
			pdfViewerTitle = insp.Metadata.Title
			if excerpt.TotalPages != 3 {
				t.Errorf("PDF viewer TotalPages = %d, want 3", excerpt.TotalPages)
			}
			return nil
		},
		PDFSystemLauncher: func(_ context.Context, spec pdf.SystemOpenSpec) error {
			pdfLaunchedSpec = spec
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	ade := sh.ADE()
	tt := ui.NewTester(sh.View, 1440, 860)
	tt.Frame()

	if d := sh.ADEDiagnostics(); !d.BasicModeClean || d.OptionalProcesses != 0 {
		t.Fatalf("expected clean baseline before activation, got %+v", d)
	}

	dh := sh.OpenDeclarativePane()
	if dh.Registry().ChartRenderer() == nil {
		t.Fatal("DeclarativeHost must register the P4 native ChartRenderer hook")
	}
	chartPayload, err := json.Marshal(viewsv1.ChartSpec{
		Type:  viewsv1.ChartLine,
		Title: "Training Loss vs Step",
		XAxis: viewsv1.AxisSpec{Label: "Step"},
		YAxis: viewsv1.AxisSpec{Label: "Loss", Unit: "nats"},
		Series: []viewsv1.ChartSeries{{
			Name:  "run-001",
			RunID: "run-001",
			Points: []viewsv1.ChartPoint{
				{X: 0, Y: 2.4},
				{X: 100, Y: 1.3},
				{X: 200, Y: 0.72},
			},
		}},
	})
	if err != nil {
		t.Fatalf("marshal ChartSpec: %v", err)
	}
	if err := dh.ApplyEnvelope(viewsv1.ViewEnvelope{
		APIVersion: viewsv1.APIVersion,
		ViewID:     "ade-chart-1",
		Kind:       viewsv1.KindChart,
		Title:      "Metrics Chart",
		Revision:   1,
		Payload:    chartPayload,
	}); err != nil {
		t.Fatalf("ApplyEnvelope(KindChart): %v", err)
	}
	tt.Frame()
	if dh.NativeChartRenderCount() == 0 {
		t.Fatal("expected P4 native chart renderer hook to render inside DeclarativeHost")
	}
	layout, layoutErr := dh.ChartState().Layout()
	if layoutErr != nil {
		t.Fatalf("native ChartState.Layout error: %v", layoutErr)
	}
	if len(layout.Lines) != 1 || len(layout.HitTargets) != 3 {
		t.Fatalf("unexpected P4 chart layout: lines=%d hitTargets=%d", len(layout.Lines), len(layout.HitTargets))
	}

	mdPayload, _ := json.Marshal(viewsv1.MarkdownSpec{
		Content:  "# Live Report\n",
		StreamID: "stream-ade-1",
	})
	if err := dh.ApplyEnvelope(viewsv1.ViewEnvelope{
		APIVersion: viewsv1.APIVersion,
		ViewID:     "ade-md-1",
		Kind:       viewsv1.KindMarkdown,
		Title:      "Streaming Report",
		Revision:   1,
		Payload:    mdPayload,
	}); err != nil {
		t.Fatalf("ApplyEnvelope(KindMarkdown): %v", err)
	}
	if err := dh.AppendStreamChunk(viewsv1.StreamChunk{
		StreamID: "stream-ade-1",
		Kind:     viewsv1.StreamKindMarkdown,
		ChunkSeq: 0,
		Data:     "Incremental token output.\n",
	}); err != nil {
		t.Fatalf("AppendStreamChunk: %v", err)
	}
	tt.Frame()
	if d := sh.ADEDiagnostics(); d.DeclarativeStreams != 1 {
		t.Fatalf("DeclarativeStreams = %d, want 1", d.DeclarativeStreams)
	}

	eng, err := ade.PolicyEngine()
	if err != nil {
		t.Fatalf("PolicyEngine: %v", err)
	}
	decApprove, err := eng.EvaluateWithPreview(ctx, policy.ActionRequest{
		RequestID:    "req-l2-push",
		RunID:        "run-ade-1",
		StepID:       "step-push",
		Action:       policy.ActionGitPushAutomationBranch,
		WorktreeRoot: wsDir,
		PlanDigest:   "plan-v1",
		PlanMaxLevel: policy.LevelL2,
		GitOp: &policy.GitOpSpec{
			Kind:         policy.GitOpPush,
			WorktreeRoot: wsDir,
			TargetBranch: "neowarp/ade-test",
			Remote:       "origin",
		},
	}, nil, policy.ApprovalPreview{
		Summary:        "Push automation branch neowarp/ade-test",
		CommandPreview: "git push origin neowarp/ade-test",
	})
	if err != nil || decApprove.Outcome != policy.DecisionRequireApproval {
		t.Fatalf("Evaluate L2 push = (%+v, %v), want RequireApproval", decApprove, err)
	}

	decDeny, err := eng.EvaluateWithPreview(ctx, policy.ActionRequest{
		RequestID:    "req-l3-merge",
		RunID:        "run-ade-1",
		StepID:       "step-merge",
		Action:       policy.ActionMergePR,
		WorktreeRoot: wsDir,
	}, nil, policy.ApprovalPreview{
		Summary:        "Merge pull request #42",
		CommandPreview: "gh pr merge 42 --merge",
	})
	if err != nil || decDeny.Outcome != policy.DecisionRequireApproval {
		t.Fatalf("Evaluate L3 merge = (%+v, %v), want RequireApproval", decDeny, err)
	}

	sh.OpenApprovalsPane()
	tt.Frame()
	if got := len(ade.ApprovalsState().Pending.Peek()); got != 2 {
		t.Fatalf("Approvals pending = %d, want 2", got)
	}

	ade.ApprovalsState().SelectRequest("req-l2-push")
	tt.Frame()
	if err := tt.Click("Approve"); err != nil {
		t.Fatalf("click Approve button in Approvals Panel: %v", err)
	}
	tt.Frame()
	ade.ApprovalsState().SelectRequest("req-l3-merge")
	tt.Frame()
	if err := tt.Click("Deny"); err != nil {
		t.Fatalf("click Deny button in Approvals Panel: %v", err)
	}
	tt.Frame()
	if got := len(eng.PendingApprovals()); got != 0 {
		t.Fatalf("policy.Engine pending after Approve+Deny = %d, want 0", got)
	}
	if got := len(eng.ActiveGrants("run-ade-1")); got != 1 {
		t.Fatalf("policy.Engine active grants = %d, want 1", got)
	}
	if got := len(ade.ApprovalsState().ActiveGrants.Peek()); got != 1 {
		t.Fatalf("ApprovalsPanel ActiveGrants = %d, want 1", got)
	}

	rwb := sh.OpenResearchWorkbench()
	if rwb == nil || !rwb.Active() {
		t.Fatal("expected ResearchWorkbench active after OpenResearchWorkbench")
	}
	if err := rwb.Table.SetColumns([]researchv1.ComparisonColumn{
		{Key: "loss", Label: "Loss", Kind: researchv1.ColumnMetric, Unit: "nats"},
		{Key: "acc", Label: "Accuracy", Kind: researchv1.ColumnMetric, Unit: "%"},
	}); err != nil {
		t.Fatalf("Research Table.SetColumns: %v", err)
	}
	const totalRows = 10000
	rows := make([]researchv1.ComparisonRow, totalRows)
	for i := range totalRows {
		rows[i] = researchv1.ComparisonRow{
			RowIndex:   i,
			RunID:      fmt.Sprintf("run-%05d", i),
			Label:      fmt.Sprintf("exp-%05d", i),
			Status:     researchv1.RunStatusSucceeded,
			IsBaseline: i == 0,
			Cells: map[string]researchv1.MetricCell{
				"loss": researchv1.NewMetricCell(1.5-float64(i)*0.0001, "nats", nil, true),
				"acc":  researchv1.NewMetricCell(80.0+float64(i)*0.001, "%", nil, true),
			},
		}
	}
	rwb.Table.SetRows(rows)
	rwb.SetSection(research.SectionExperiments)
	tt.Frame()
	if got := rwb.Table.TotalRows(); got != totalRows {
		t.Fatalf("Research Table.TotalRows() = %d, want %d", got, totalRows)
	}
	vis := rwb.Table.VisibleRows()
	if len(vis) == 0 || len(vis) >= 100 {
		t.Fatalf("expected O(visible_rows) viewport materialization (<100), got %d", len(vis))
	}
	if d := sh.ADEDiagnostics(); !d.ResearchActive {
		t.Fatalf("expected ResearchActive=true, got %+v", d)
	}

	if ade.PDFService() != nil {
		t.Fatal("PDFService must remain nil before first PDF inspection")
	}
	excerpt, err := ade.ExtractPDFExcerpt(ctx, researchv1.PDFReadRequest{
		Version:       researchv1.Version1,
		SchemaVersion: researchv1.SchemaVersion,
		Mode:          researchv1.PDFModeOnDemandNative,
		Path:          pdfRel,
		SHA256:        pdfDigest,
		PageStart:     2,
		PageEnd:       3,
	})
	if err != nil {
		t.Fatalf("ExtractPDFExcerpt: %v", err)
	}
	if !pdfViewerCalled || pdfViewerTitle != "NeoWarp ADE Evaluation" {
		t.Fatalf("PDF native viewer hook not invoked cleanly: called=%v title=%q", pdfViewerCalled, pdfViewerTitle)
	}
	if !strings.Contains(excerpt.Text, "Page Two Native Vector Charts") {
		t.Fatalf("unexpected PDF excerpt text: %q", excerpt.Text)
	}
	if err := ade.OpenPDFInSystemReader(ctx, researchv1.PDFReadRequest{
		Version:                   researchv1.Version1,
		SchemaVersion:             researchv1.SchemaVersion,
		Mode:                      researchv1.PDFModeSystemReaderLaunch,
		Path:                      pdfRel,
		SHA256:                    pdfDigest,
		RequireExplicitUserAction: false,
	}); !errors.Is(err, researchv1.ErrInvalidAdapterSpec) && !errors.Is(err, pdf.ErrExplicitActionRequired) {
		t.Fatalf("expected explicit-action error when RequireExplicitUserAction=false, got %v", err)
	}
	if err := ade.OpenPDFInSystemReader(ctx, researchv1.PDFReadRequest{
		Version:                   researchv1.Version1,
		SchemaVersion:             researchv1.SchemaVersion,
		Mode:                      researchv1.PDFModeSystemReaderLaunch,
		Path:                      pdfRel,
		SHA256:                    pdfDigest,
		RequireExplicitUserAction: true,
	}); err != nil {
		t.Fatalf("OpenPDFInSystemReader: %v", err)
	}
	if pdfLaunchedSpec.Target == "" {
		t.Fatal("expected PDFSystemLauncher to receive validated target path")
	}
	if d := sh.ADEDiagnostics(); !d.PDFActive || d.PDFActiveDocuments != 1 {
		t.Fatalf("expected PDFActive=true PDFActiveDocuments=1, got %+v", d)
	}

	if _, err := ade.RegisterPluginDir(pluginDir, extensions.OriginThirdParty); err != nil {
		t.Fatalf("RegisterPluginDir: %v", err)
	}
	if got := ade.ExtensionHost().LiveProcessCount(); got != 0 {
		t.Fatalf("registering plugin spawned %d Node procs, want 0", got)
	}
	actStart := time.Now()
	if _, err := ade.ActivatePlugin(ctx, pluginID); err != nil {
		t.Fatalf("ActivatePlugin(%s): %v", pluginID, err)
	}
	actLatency := time.Since(actStart)
	t.Logf("live local Node plugin activation latency: %dms", actLatency.Milliseconds())
	if actLatency > 1000*time.Millisecond {
		t.Fatalf("live Node plugin activation latency %v exceeded 1000ms budget", actLatency)
	}
	var cmdOut struct {
		OK      bool   `json:"ok"`
		PID     int    `json:"pid"`
		Command string `json:"command"`
	}
	if err := ade.ExtensionHost().InvokeCommand(ctx, pluginID, "ade.ping", nil, &cmdOut); err != nil {
		t.Fatalf("InvokeCommand: %v", err)
	}
	if !cmdOut.OK || cmdOut.PID <= 0 || !procutil.IsProcessAlive(cmdOut.PID) {
		t.Fatalf("unexpected live plugin response: %+v", cmdOut)
	}
	if d := sh.ADEDiagnostics(); d.LiveNodeProcesses != 1 || d.OptionalProcesses != 1 || d.ActiveRuntimeRefs != 1 {
		t.Fatalf("expected 1 live Node proc and 1 runtime ref, got %+v", d)
	}

	ipcEp, err := ipc.DefaultEndpoint(dataDir)
	if err != nil {
		t.Fatalf("ipc.DefaultEndpoint: %v", err)
	}
	ln, err := ipc.Listen(ipcEp)
	if err != nil {
		t.Fatalf("ipc.Listen(%s): %v", ipcEp.Address, err)
	}
	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "neowarpd-test"})
	srvCtx, srvCancel := context.WithCancel(ctx)
	srvDone := make(chan struct{})
	go func() {
		defer close(srvDone)
		_ = srv.Serve(srvCtx, ln)
	}()
	defer func() {
		srvCancel()
		_ = ln.Close()
		<-srvDone
	}()

	client, err := ade.ConnectDaemon(ctx, &ipcEp)
	if err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}
	hello, err := client.Hello(ctx, "neowarp-desktop", "1.0.0-test")
	if err != nil || hello.Server != "neowarpd-test" {
		t.Fatalf("daemon Hello = (%+v, %v), want server=neowarpd-test", hello, err)
	}
	if d := sh.ADEDiagnostics(); !d.DaemonConnected {
		t.Fatalf("expected DaemonConnected=true, got %+v", d)
	}

	assertReactiveClean(t, tt)

	if err := sh.DeactivateAllOptional(ctx); err != nil {
		t.Fatalf("DeactivateAllOptional: %v", err)
	}
	tt.Frame()
	assertReactiveClean(t, tt)

	if procutil.IsProcessAlive(cmdOut.PID) {
		t.Fatalf("Node plugin PID %d is still alive after DeactivateAllOptional", cmdOut.PID)
	}
	if got := ade.ExtensionHost().LiveProcessCount(); got != 0 {
		t.Fatalf("ExtensionHost.LiveProcessCount() = %d after DeactivateAllOptional, want 0", got)
	}

	after := sh.ADEDiagnostics()
	if !after.BasicModeClean {
		t.Fatalf("expected BasicModeClean=true after DeactivateAllOptional, got %+v", after)
	}
	if after.OptionalProcesses != 0 || after.LiveNodeProcesses != 0 ||
		after.ActiveRuntimeRefs != 0 || after.ActiveTimers != 0 {
		t.Fatalf("expected zero procs/refs/timers after teardown, got %+v", after)
	}
	if after.ResearchActive || ade.ResearchWorkbench() != nil {
		t.Fatalf("expected ResearchActive=false after teardown, got %+v", after)
	}
	if after.PDFActive || ade.PDFService() != nil || after.PDFActiveDocuments != 0 {
		t.Fatalf("expected PDFService closed after teardown, got %+v", after)
	}
	if after.DaemonConnected || ade.DaemonClient() != nil {
		t.Fatalf("expected DaemonConnected=false after teardown, got %+v", after)
	}
	if after.DeclarativeStreams != 0 {
		t.Fatalf("expected DeclarativeStreams=0 after teardown, got %+v", after)
	}
}

func TestDeclarativeHostRejectedChartUpdatesLeaveStateUntouched(t *testing.T) {
	dh := declarative.NewDeclarativeHost(kit.Tokens{}, declarative.HostCallbacks{})
	tt := ui.NewTester(func() {
		dh.View(nil)
	}, 960, 640)
	tt.Frame()

	makeChartPayload := func(title string, pts []viewsv1.ChartPoint) json.RawMessage {
		raw, err := json.Marshal(viewsv1.ChartSpec{
			Type:  viewsv1.ChartLine,
			Title: title,
			XAxis: viewsv1.AxisSpec{Label: "Step"},
			YAxis: viewsv1.AxisSpec{Label: "Loss"},
			Series: []viewsv1.ChartSeries{{
				Name:   "s1",
				Points: pts,
			}},
		})
		if err != nil {
			t.Fatalf("marshal chart: %v", err)
		}
		return raw
	}

	if err := dh.ApplyEnvelope(viewsv1.ViewEnvelope{
		APIVersion: viewsv1.APIVersion,
		ViewID:     "c1",
		Kind:       viewsv1.KindChart,
		Title:      "Metrics",
		Revision:   1,
		Payload: makeChartPayload("Chart Rev 1", []viewsv1.ChartPoint{
			{X: 0, Y: 1.0}, {X: 1, Y: 0.8},
		}),
	}); err != nil {
		t.Fatalf("ApplyEnvelope rev 1: %v", err)
	}
	if err := dh.ApplyPatch(viewsv1.ViewPatch{
		APIVersion:   viewsv1.APIVersion,
		ViewID:       "c1",
		Kind:         viewsv1.KindChart,
		BaseRevision: 1,
		Revision:     2,
		Payload: makeChartPayload("Chart Rev 2", []viewsv1.ChartPoint{
			{X: 0, Y: 1.0}, {X: 1, Y: 0.7}, {X: 2, Y: 0.4},
		}),
	}); err != nil {
		t.Fatalf("ApplyPatch rev 2: %v", err)
	}
	tt.Frame()

	assertChartRev2Intact := func(stage string) {
		t.Helper()
		layout, err := dh.ChartState().Layout()
		if err != nil {
			t.Fatalf("%s: ChartState.Layout error: %v", stage, err)
		}
		if layout.Title != "Chart Rev 2" || len(layout.HitTargets) != 3 {
			t.Fatalf("%s: chart mutated unexpectedly: title=%q targets=%d",
				stage, layout.Title, len(layout.HitTargets))
		}
		tt.Frame()
		if !tt.HasText("Chart Rev 2") {
			t.Fatalf("%s: rendered chart missing 'Chart Rev 2'", stage)
		}
		if tt.HasText("Stale Chart") || tt.HasText("Frozen Reject") {
			t.Fatalf("%s: rendered rejected chart title", stage)
		}
	}
	assertChartRev2Intact("baseline rev 2")

	err := dh.ApplyPatch(viewsv1.ViewPatch{
		APIVersion:   viewsv1.APIVersion,
		ViewID:       "c1",
		Kind:         viewsv1.KindChart,
		BaseRevision: 1,
		Revision:     2,
		Payload: makeChartPayload("Stale Chart", []viewsv1.ChartPoint{
			{X: 0, Y: 99.0},
		}),
	})
	var revConflict *declarative.RevisionConflictError
	if !errors.As(err, &revConflict) {
		t.Fatalf("expected RevisionConflictError for stale patch, got %v", err)
	}
	assertChartRev2Intact("after stale patch")

	if err := dh.ApplyPatch(viewsv1.ViewPatch{
		APIVersion:   viewsv1.APIVersion,
		ViewID:       "other-view",
		Kind:         viewsv1.KindChart,
		BaseRevision: 2,
		Revision:     3,
		Payload: makeChartPayload("Stale Chart", []viewsv1.ChartPoint{
			{X: 0, Y: 50.0},
		}),
	}); err == nil {
		t.Fatal("expected error for mismatched ViewID patch")
	}
	assertChartRev2Intact("after mismatched ViewID patch")

	dh.Controller().MarkCrashed("plugin crashed")
	if err := dh.ApplyPatch(viewsv1.ViewPatch{
		APIVersion:   viewsv1.APIVersion,
		ViewID:       "c1",
		Kind:         viewsv1.KindChart,
		BaseRevision: 2,
		Revision:     3,
		Payload: makeChartPayload("Frozen Reject", []viewsv1.ChartPoint{
			{X: 0, Y: 42.0},
		}),
	}); !errors.Is(err, declarative.ErrViewFrozen) {
		t.Fatalf("expected ErrViewFrozen for frozen patch, got %v", err)
	}
	assertChartRev2Intact("after frozen patch")

	if err := dh.ApplyEnvelope(viewsv1.ViewEnvelope{
		APIVersion: viewsv1.APIVersion,
		ViewID:     "c1",
		Kind:       viewsv1.KindChart,
		Title:      "Bad",
		Revision:   4,
		Payload:    json.RawMessage(`{"type":"bogus","series":[]}`),
	}); err == nil {
		t.Fatal("expected error for invalid ChartSpec envelope")
	}
	assertChartRev2Intact("after invalid envelope")

	assertReactiveClean(t, tt)
}

type fakeIPCConn struct {
	closed   atomic.Bool
	closeCh  chan struct{}
	closeErr error
}

func newFakeIPCConn(closeErr error) *fakeIPCConn {
	return &fakeIPCConn{
		closeCh:  make(chan struct{}),
		closeErr: closeErr,
	}
}

func (f *fakeIPCConn) Read([]byte) (int, error) {
	<-f.closeCh
	return 0, io.EOF
}

func (f *fakeIPCConn) Write(p []byte) (int, error) {
	if f.closed.Load() {
		return 0, io.ErrClosedPipe
	}
	return len(p), nil
}

func (f *fakeIPCConn) Close() error {
	if f.closed.CompareAndSwap(false, true) {
		close(f.closeCh)
	}
	return f.closeErr
}

const adeDelayedActivatePluginJS = `const JSONRPC = "2.0";
function writeFrame(msg) {
  process.stdout.write(JSON.stringify(msg) + "\n");
}
let buf = "";
process.stdin.setEncoding("utf8");
process.stdin.on("data", (chunk) => {
  buf += chunk;
  let nl;
  while ((nl = buf.indexOf("\n")) !== -1) {
    const line = buf.slice(0, nl).trim();
    buf = buf.slice(nl + 1);
    if (!line) continue;
    const req = JSON.parse(line);
    const reply = (result) => writeFrame({ jsonrpc: JSONRPC, id: req.id, result });
    if (req.method === "plugin.initialize") {
      reply({ ok: true, pid: process.pid });
    } else if (req.method === "plugin.activate") {
      setTimeout(() => reply({ activated: true, pid: process.pid }), 150);
    } else if (req.method === "plugin.deactivate") {
      reply({ deactivated: true });
    } else {
      reply({ ok: true, pid: process.pid });
    }
  }
});
process.stdin.on("end", () => process.exit(0));
`

func TestADEHostConcurrentDeactivateDuringInFlightConnectAndActivate(t *testing.T) {
	loadGhosttyForTest(t)

	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Fatalf("local node binary required: %v", err)
	}

	ctx := context.Background()
	dataDir := t.TempDir()

	dialEntered := make(chan struct{})
	releaseDial := make(chan struct{})
	racingConn := newFakeIPCConn(nil)

	ade, err := NewADEHost(ADEHostConfig{
		DataDir: dataDir,
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			close(dialEntered)
			<-releaseDial
			return ipc.NewClient(racingConn, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewADEHost: %v", err)
	}
	defer func() { _ = ade.Close(ctx) }()

	ep := ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: `\\.\pipe\neowarp-race-test`}
	connectErrCh := make(chan error, 1)
	go func() {
		_, cerr := ade.ConnectDaemon(ctx, &ep)
		connectErrCh <- cerr
	}()

	<-dialEntered
	if err := ade.DeactivateAllOptional(ctx); err != nil {
		t.Fatalf("DeactivateAllOptional during dial: %v", err)
	}
	close(releaseDial)

	if cerr := <-connectErrCh; !errors.Is(cerr, ErrDeactivated) {
		t.Fatalf("ConnectDaemon after concurrent deactivate = %v, want ErrDeactivated", cerr)
	}
	if !racingConn.closed.Load() {
		t.Fatal("expected racing IPC connection to be closed immediately")
	}
	if d := ade.Diagnostics(); d.DaemonConnected || !d.BasicModeClean {
		t.Fatalf("expected DaemonConnected=false BasicModeClean=true after race, got %+v", d)
	}

	pluginDir := filepath.Join(t.TempDir(), "slow-plugin")
	const slowID = "thirdparty.ade.slow"
	writeADETestPlugin(t, pluginDir, slowID)
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.mjs"), []byte(adeDelayedActivatePluginJS), 0o644); err != nil {
		t.Fatalf("write delayed plugin.mjs: %v", err)
	}
	rtMgr, err := extensions.NewRuntimeManager(extensions.RuntimeManagerOptions{
		AllowSystemNode: true,
		SystemNodePath:  nodeBin,
	})
	if err != nil {
		t.Fatalf("NewRuntimeManager: %v", err)
	}
	adeSlow, err := NewADEHost(ADEHostConfig{
		DataDir:              dataDir,
		ExtensionHostOptions: extensions.HostOptions{Runtime: rtMgr},
	})
	if err != nil {
		t.Fatalf("NewADEHost slow: %v", err)
	}
	defer func() { _ = adeSlow.Close(ctx) }()
	if _, err := adeSlow.RegisterPluginDir(pluginDir, extensions.OriginThirdParty); err != nil {
		t.Fatalf("RegisterPluginDir slow: %v", err)
	}

	actErrCh := make(chan error, 1)
	go func() {
		_, aerr := adeSlow.ActivatePlugin(ctx, slowID)
		actErrCh <- aerr
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if adeSlow.ExtensionHost().SpawnCount() > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := adeSlow.DeactivateAllOptional(ctx); err != nil {
		t.Fatalf("DeactivateAllOptional during activate: %v", err)
	}
	actErr := <-actErrCh
	if actErr != nil && !errors.Is(actErr, ErrDeactivated) && !errors.Is(actErr, extensions.ErrPluginDisabled) {
		t.Logf("concurrent ActivatePlugin returned: %v", actErr)
	}
	if d := adeSlow.Diagnostics(); d.LiveNodeProcesses != 0 || d.ActiveRuntimeRefs != 0 ||
		d.OptionalProcesses != 0 || !d.BasicModeClean {
		t.Fatalf("expected 0 live Node procs and BasicModeClean=true after race, got %+v", d)
	}

	closeBoom := errors.New("simulated daemon disconnect close failure")
	errConn := newFakeIPCConn(closeBoom)
	sh, err := NewShell(ShellConfig{
		DataDir:     dataDir,
		ConnFactory: pipeConnFactory,
		InitialMode: ModeSplit,
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			return ipc.NewClient(errConn, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell partial-error test: %v", err)
	}
	defer func() { _ = sh.Close() }()

	if _, err := sh.ADE().ConnectDaemon(ctx, &ep); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}
	sh.OpenResearchWorkbench()
	tt := ui.NewTester(sh.View, 1280, 720)
	tt.Frame()
	if sh.Inspector() != PaneResearch || !sh.ADEDiagnostics().ResearchActive {
		t.Fatalf("expected PaneResearch active, inspector=%q diag=%+v", sh.Inspector(), sh.ADEDiagnostics())
	}

	if err := sh.DeactivateAllOptional(ctx); !errors.Is(err, closeBoom) {
		t.Fatalf("expected partial teardown error %v, got %v", closeBoom, err)
	}
	if sh.Inspector() != PaneEditor {
		t.Fatalf("expected inspector reset to PaneEditor even on partial error, got %q", sh.Inspector())
	}
	tt.Frame()
	if d := sh.ADEDiagnostics(); d.ResearchActive || sh.ADE().ResearchWorkbench() != nil || !d.BasicModeClean {
		t.Fatalf("next frame re-opened ResearchWorkbench after partial teardown error: %+v", d)
	}
	assertReactiveClean(t, tt)
}

type fakeDaemonProc struct {
	closed atomic.Bool
	done   chan struct{}
	onStop func()
}

func newFakeDaemonProc(onStop func()) *fakeDaemonProc {
	return &fakeDaemonProc{done: make(chan struct{}), onStop: onStop}
}

func (f *fakeDaemonProc) Done() <-chan struct{} {
	return f.done
}

func (f *fakeDaemonProc) Crash() {
	if f.closed.CompareAndSwap(false, true) {
		if f.onStop != nil {
			f.onStop()
		}
		close(f.done)
	}
}

func (f *fakeDaemonProc) Close() error {
	f.Crash()
	return nil
}

func TestADEHostBotsDisabledBasicModeClean(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()

	botDir := filepath.Join(dataDir, "bots", "planner")
	if err := os.MkdirAll(botDir, 0o755); err != nil {
		t.Fatalf("mkdir bots dir: %v", err)
	}
	soulPath := filepath.Join(botDir, "SOUL.md")
	const soulContent = "# Planner Bot\nKeep disk data intact.\n"
	if err := os.WriteFile(soulPath, []byte(soulContent), 0o600); err != nil {
		t.Fatalf("write SOUL.md: %v", err)
	}

	var suspendCalls atomic.Int32
	var suspendTrue atomic.Bool
	var shutdownCalls atomic.Int32
	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "neowarpd-test"})
	srv.Register(rpcv1.MethodBotRuntimeSuspend, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Suspended bool `json:"suspended"`
		}
		_ = json.Unmarshal(raw, &p)
		suspendCalls.Add(1)
		suspendTrue.Store(p.Suspended)
		return map[string]any{"suspended": p.Suspended}, nil
	})
	srv.Register(rpcv1.MethodDaemonShutdown, func(_ context.Context, _ json.RawMessage) (any, error) {
		shutdownCalls.Add(1)
		return map[string]any{"ok": true}, nil
	})
	defer srv.CloseConnections()

	var daemonUp atomic.Bool
	var spawnCount atomic.Int32
	var lastProc atomic.Pointer[fakeDaemonProc]

	newTestHost := func(keepAlive bool) *ADEHost {
		ade, err := NewADEHost(ADEHostConfig{
			DataDir:             dataDir,
			BotsKeepDaemonAlive: keepAlive,
			DaemonSpawner: func(_ context.Context, _ string, _ ipc.Endpoint) (io.Closer, error) {
				spawnCount.Add(1)
				daemonUp.Store(true)
				p := newFakeDaemonProc(func() { daemonUp.Store(false) })
				lastProc.Store(p)
				return p, nil
			},
			DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
				if !daemonUp.Load() {
					return nil, errors.New("daemon not running")
				}
				cSide, sSide := net.Pipe()
				go func() {
					_ = srv.ServeConn(ctx, sSide)
				}()
				return ipc.NewClient(cSide, cfg), nil
			},
		})
		if err != nil {
			t.Fatalf("NewADEHost: %v", err)
		}
		return ade
	}

	ep := ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: `\\.\pipe\neowarp-bots-clean-test`}
	ade := newTestHost(false)
	defer func() { _ = ade.Close(ctx) }()

	if d := ade.Diagnostics(); !d.BasicModeClean || d.OptionalProcesses != 0 ||
		d.BotsActive || d.ChatActive || d.BotsDaemonSpawned || d.DaemonConnected {
		t.Fatalf("startup diagnostics not clean: %+v", d)
	}
	if ade.BotsModule() != nil || spawnCount.Load() != 0 {
		t.Fatalf("expected lazy bots module and 0 spawns at startup")
	}

	if mod := ade.EnableBots(nil); mod == nil {
		t.Fatal("EnableBots returned nil")
	}
	if _, err := ade.EnsureDaemonRunning(ctx, &ep); err != nil {
		t.Fatalf("EnsureDaemonRunning: %v", err)
	}
	if spawnCount.Load() != 1 {
		t.Fatalf("spawnCount = %d, want 1", spawnCount.Load())
	}
	if d := ade.Diagnostics(); d.BasicModeClean || !d.BotsActive || !d.BotsDaemonSpawned ||
		!d.DaemonConnected || d.OptionalProcesses != 1 {
		t.Fatalf("expected active bots + spawned daemon diagnostics, got %+v", d)
	}
	proc1 := lastProc.Load()

	if err := ade.DisableBots(ctx); err != nil {
		t.Fatalf("DisableBots: %v", err)
	}
	if suspendCalls.Load() != 1 || !suspendTrue.Load() {
		t.Fatalf("expected bot.runtime.suspend(true), calls=%d suspended=%v",
			suspendCalls.Load(), suspendTrue.Load())
	}
	if shutdownCalls.Load() != 1 {
		t.Fatalf("expected daemon.shutdown on DisableBots, got %d", shutdownCalls.Load())
	}
	if !proc1.closed.Load() {
		t.Fatal("expected spawned daemon process handle closed on DisableBots")
	}
	if ade.BotsModule() != nil || ade.BotsEnabled() {
		t.Fatal("expected BotsModule nil and BotsEnabled false after DisableBots")
	}
	if d := ade.Diagnostics(); !d.BasicModeClean || d.OptionalProcesses != 0 ||
		d.BotsActive || d.BotsDaemonSpawned || d.DaemonConnected {
		t.Fatalf("expected BasicModeClean=true after DisableBots, got %+v", d)
	}
	gotSoul, err := os.ReadFile(soulPath)
	if err != nil || string(gotSoul) != soulContent {
		t.Fatalf("expected disk bot files preserved after DisableBots, got err=%v content=%q", err, string(gotSoul))
	}

	ade.SetBotsKeepDaemonAlive(true)
	_ = ade.EnableBots(nil)
	if _, err := ade.EnsureDaemonRunning(ctx, &ep); err != nil {
		t.Fatalf("EnsureDaemonRunning keepAlive disable check: %v", err)
	}
	procDisableKA := lastProc.Load()
	if err := ade.DisableBots(ctx); err != nil {
		t.Fatalf("DisableBots with BotsKeepDaemonAlive=true: %v", err)
	}
	if !procDisableKA.closed.Load() {
		t.Fatal("expected DisableBots to stop daemon even when BotsKeepDaemonAlive=true")
	}
	if d := ade.Diagnostics(); !d.BasicModeClean || d.BotsDaemonSpawned || d.DaemonConnected {
		t.Fatalf("expected BasicModeClean=true after DisableBots with keepAlive=true, got %+v", d)
	}

	_ = ade.EnableBots(nil)
	if _, err := ade.EnsureDaemonRunning(ctx, &ep); err != nil {
		t.Fatalf("EnsureDaemonRunning crash check: %v", err)
	}
	spawnsBeforeCrash := spawnCount.Load()
	procCrash := lastProc.Load()
	procCrash.Crash()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if d := ade.Diagnostics(); !d.BotsDaemonSpawned && !d.DaemonConnected {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if d := ade.Diagnostics(); d.BotsDaemonSpawned || d.DaemonConnected {
		t.Fatalf("expected unexpected daemon exit to clear daemonProc/client, got %+v", d)
	}
	if _, err := ade.EnsureDaemonRunning(ctx, &ep); err != nil {
		t.Fatalf("EnsureDaemonRunning respawn after crash: %v", err)
	}
	if spawnCount.Load() != spawnsBeforeCrash+1 {
		t.Fatalf("expected daemon respawn after crash, spawns=%d want=%d",
			spawnCount.Load(), spawnsBeforeCrash+1)
	}

	proc2 := lastProc.Load()
	prevShutdowns := shutdownCalls.Load()
	if err := ade.Close(ctx); err != nil {
		t.Fatalf("Close with BotsKeepDaemonAlive: %v", err)
	}
	if proc2.closed.Load() || shutdownCalls.Load() != prevShutdowns {
		t.Fatalf("expected spawned daemon preserved when BotsKeepDaemonAlive=true, closed=%v shutdowns=%d",
			proc2.closed.Load(), shutdownCalls.Load())
	}
	if ade.DaemonConnected() || ade.BotsModule() != nil {
		t.Fatal("expected local client disconnected and bots module cleared on Close")
	}
	_ = proc2.Close()

	adeShared := newTestHost(false)
	defer func() { _ = adeShared.Close(ctx) }()
	if sess := adeShared.OpenChatSession("chat-1", "Chat 1"); sess == nil {
		t.Fatal("OpenChatSession returned nil")
	}
	_ = adeShared.EnableBots(nil)
	if _, err := adeShared.EnsureDaemonRunning(ctx, &ep); err != nil {
		t.Fatalf("EnsureDaemonRunning shared: %v", err)
	}
	proc3 := lastProc.Load()
	if err := adeShared.DisableBots(ctx); err != nil {
		t.Fatalf("DisableBots while chat active: %v", err)
	}
	if !adeShared.DaemonConnected() || proc3.closed.Load() {
		t.Fatal("expected shared daemon preserved when Chat session is still active")
	}
	if adeShared.BotsEnabled() || adeShared.BotsModule() != nil {
		t.Fatal("expected Bots disabled even while Chat keeps daemon alive")
	}
	if err := adeShared.DeactivateAllOptional(ctx); err != nil {
		t.Fatalf("DeactivateAllOptional shared: %v", err)
	}
	if !proc3.closed.Load() {
		t.Fatal("expected spawned daemon closed after DeactivateAllOptional")
	}
	if d := adeShared.Diagnostics(); !d.BasicModeClean || d.ChatActive || d.BotsActive || d.DaemonConnected {
		t.Fatalf("expected BasicModeClean=true after DeactivateAllOptional, got %+v", d)
	}
}

func TestADEHostEnsureDaemonRunningRaceAndDisableBotsGen(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	ep := ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: `\\.\pipe\neowarp-ensure-race`}

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "neowarpd-test"})
	srv.Register(rpcv1.MethodBotRuntimeSuspend, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"suspended": true}, nil
	})
	defer srv.CloseConnections()

	var spawnCount atomic.Int32
	spawnEntered := make(chan struct{})
	releaseSpawn := make(chan struct{})
	var procPtr atomic.Pointer[fakeDaemonProc]
	var daemonUp atomic.Bool

	ade, err := NewADEHost(ADEHostConfig{
		DataDir: dataDir,
		DaemonSpawner: func(_ context.Context, _ string, _ ipc.Endpoint) (io.Closer, error) {
			if spawnCount.Add(1) == 1 {
				close(spawnEntered)
				<-releaseSpawn
			}
			daemonUp.Store(true)
			p := newFakeDaemonProc(func() { daemonUp.Store(false) })
			procPtr.Store(p)
			return p, nil
		},
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			if !daemonUp.Load() {
				return nil, errors.New("not ready")
			}
			cSide, sSide := net.Pipe()
			go func() {
				_ = srv.ServeConn(ctx, sSide)
			}()
			return ipc.NewClient(cSide, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewADEHost: %v", err)
	}
	defer func() { _ = ade.Close(ctx) }()

	_ = ade.EnableBots(nil)
	ctx1, cancel1 := context.WithCancel(ctx)
	errCh1 := make(chan error, 1)
	go func() {
		_, e := ade.EnsureDaemonRunning(ctx1, &ep)
		errCh1 <- e
	}()
	<-spawnEntered

	errCh2 := make(chan error, 1)
	cliCh2 := make(chan *ipc.Client, 1)
	go func() {
		c, e := ade.EnsureDaemonRunning(ctx, &ep)
		cliCh2 <- c
		errCh2 <- e
	}()
	time.Sleep(20 * time.Millisecond)

	cancel1()
	if err1 := <-errCh1; !errors.Is(err1, context.Canceled) {
		t.Fatalf("canceled caller1 err = %v, want context.Canceled", err1)
	}
	close(releaseSpawn)

	if err2 := <-errCh2; err2 != nil {
		t.Fatalf("caller2 EnsureDaemonRunning err = %v", err2)
	}
	if c2 := <-cliCh2; c2 == nil {
		t.Fatal("caller2 expected non-nil client")
	}
	if spawnCount.Load() != 1 {
		t.Fatalf("spawnCount = %d, want 1", spawnCount.Load())
	}
	if p := procPtr.Load(); p == nil || p.closed.Load() {
		t.Fatal("spawned daemon must remain open while caller2 succeeded")
	}
	if err := ade.DisableBots(ctx); err != nil {
		t.Fatalf("DisableBots: %v", err)
	}

	spawnEntered2 := make(chan struct{})
	releaseSpawn2 := make(chan struct{})
	var proc2 atomic.Pointer[fakeDaemonProc]
	ade2, err := NewADEHost(ADEHostConfig{
		DataDir: dataDir,
		DaemonSpawner: func(_ context.Context, _ string, _ ipc.Endpoint) (io.Closer, error) {
			close(spawnEntered2)
			<-releaseSpawn2
			p := newFakeDaemonProc(nil)
			proc2.Store(p)
			return p, nil
		},
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, _ ipc.ClientConfig) (*ipc.Client, error) {
			return nil, errors.New("not running")
		},
	})
	if err != nil {
		t.Fatalf("NewADEHost ade2: %v", err)
	}
	defer func() { _ = ade2.Close(ctx) }()

	_ = ade2.EnableBots(nil)
	inFlightErr := make(chan error, 1)
	go func() {
		_, e := ade2.EnsureDaemonRunning(ctx, &ep)
		inFlightErr <- e
	}()
	<-spawnEntered2
	if err := ade2.DisableBots(ctx); err != nil {
		t.Fatalf("DisableBots during in-flight spawn: %v", err)
	}
	close(releaseSpawn2)
	if err := <-inFlightErr; !errors.Is(err, ErrDeactivated) {
		t.Fatalf("in-flight EnsureDaemonRunning after DisableBots = %v, want ErrDeactivated", err)
	}
	if p := proc2.Load(); p == nil || !p.closed.Load() {
		t.Fatal("expected late-returned spawned process to be closed immediately")
	}
	if d := ade2.Diagnostics(); !d.BasicModeClean || d.DaemonConnected || d.BotsDaemonSpawned {
		t.Fatalf("expected BasicModeClean=true after DisableBots race, got %+v", d)
	}
}

func TestADEHostDisableBotsErrKeepAliveAndBotsBridge(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	wsDir := t.TempDir()
	ep := ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: `\\.\pipe\neowarp-bridge-test`}

	var suspendShouldFail atomic.Bool
	var keepAliveCalls atomic.Int32
	var lastKeepAlive atomic.Bool

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "neowarpd-test"})
	srv.Register(rpcv1.MethodBotRuntimeSuspend, func(_ context.Context, _ json.RawMessage) (any, error) {
		if suspendShouldFail.Load() {
			return nil, &rpcv1.Error{Code: rpcv1.CodeInternalError, Message: "suspend boom"}
		}
		return map[string]any{"suspended": true}, nil
	})
	srv.Register(rpcv1.MethodBotRuntimeKeepAlive, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p rpcv1.BotRuntimeKeepAliveParams
		_ = json.Unmarshal(raw, &p)
		keepAliveCalls.Add(1)
		lastKeepAlive.Store(p.KeepAlive)
		return map[string]any{"keep_alive": p.KeepAlive}, nil
	})
	srv.Register(rpcv1.MethodDaemonShutdown, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodBotList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{
			"bots": []map[string]any{
				{"id": "bot-1", "slug": "ops", "name": "Ops", "agent": "codex", "permission_mode": "ask", "paused": false},
			},
		}, nil
	})
	srv.Register(rpcv1.MethodBotGet, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"id": "bot-1", "name": "Ops", "agent": "codex"}, nil
	})
	srv.Register(rpcv1.MethodChatSessionSend, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"message_id": "msg-glue-1"}, nil
	})
	srv.Register(rpcv1.MethodBotItemSet, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"uid": "item-1", "version": 3, "status": "done"}, nil
	})
	defer srv.CloseConnections()

	var daemonUp atomic.Bool
	ade, err := NewADEHost(ADEHostConfig{
		DataDir:       dataDir,
		WorkspaceRoot: wsDir,
		DaemonSpawner: func(_ context.Context, _ string, _ ipc.Endpoint) (io.Closer, error) {
			daemonUp.Store(true)
			return newFakeDaemonProc(func() { daemonUp.Store(false) }), nil
		},
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			if !daemonUp.Load() {
				return nil, errors.New("not running")
			}
			cSide, sSide := net.Pipe()
			go func() {
				_ = srv.ServeConn(ctx, sSide)
			}()
			return ipc.NewClient(cSide, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewADEHost: %v", err)
	}
	defer func() { _ = ade.Close(ctx) }()

	if d := ade.Diagnostics(); !d.BasicModeClean {
		t.Fatalf("NewADEHost with BotsBridge must remain BasicModeClean, got %+v", d)
	}

	manifest := extensions.PluginManifest{
		ID:           "local.glue",
		Version:      "1.0.0",
		APIVersion:   rpcv1.APIVersion,
		Runtime:      rpcv1.RuntimeNode,
		Entry:        "index.mjs",
		Activation:   []string{"command:local.glue"},
		Capabilities: []rpcv1.Capability{rpcv1.CapBotsRead, rpcv1.CapBotsDeliver},
		Lifecycle:    rpcv1.LifecycleConfig{Group: "glue", IdleTimeoutMs: 5000},
		Limits:       rpcv1.LimitsConfig{ConcurrentRequests: 4, QueueBytes: 65536},
	}

	if _, err := ade.ExtensionHost().Proxy().Dispatch(ctx, manifest, rpcv1.MethodHostBotsList, nil); err == nil {
		t.Fatal("host.bots.list must fail while bots are disabled")
	}

	_ = ade.EnableBots(nil)
	if _, err := ade.EnsureDaemonRunning(ctx, &ep); err != nil {
		t.Fatalf("EnsureDaemonRunning: %v", err)
	}
	ade.SetBotsKeepDaemonAlive(true)
	if keepAliveCalls.Load() != 1 || !lastKeepAlive.Load() {
		t.Fatalf("SetBotsKeepDaemonAlive(true) mid-session did not push keep_alive RPC: calls=%d val=%v",
			keepAliveCalls.Load(), lastKeepAlive.Load())
	}

	listOut, err := ade.ExtensionHost().Proxy().Dispatch(ctx, manifest, rpcv1.MethodHostBotsList, nil)
	if err != nil {
		t.Fatalf("host.bots.list via ADEHost proxy: %v", err)
	}
	if got := listOut.(extensions.BotsListResult); len(got.Bots) != 1 || got.Bots[0].ID != "bot-1" {
		t.Fatalf("unexpected BotsListResult: %+v", got)
	}
	delOut, err := ade.ExtensionHost().Proxy().Dispatch(
		ctx, manifest, rpcv1.MethodHostBotsDeliverMessage,
		json.RawMessage(`{"botId":"bot-1","text":"hi"}`),
	)
	if err != nil || !delOut.(extensions.BotDeliverMessageResult).Accepted {
		t.Fatalf("host.bots.deliverMessage via ADEHost proxy: out=%+v err=%v", delOut, err)
	}
	updOut, err := ade.ExtensionHost().Proxy().Dispatch(
		ctx, manifest, rpcv1.MethodHostBotsItemUpdate,
		json.RawMessage(`{"itemUid":"item-1","status":"done"}`),
	)
	if err != nil || !updOut.(extensions.BotItemUpdateResult).Updated {
		t.Fatalf("host.bots.itemUpdate via ADEHost proxy: out=%+v err=%v", updOut, err)
	}

	suspendShouldFail.Store(true)
	if err := ade.DisableBots(ctx); err == nil {
		t.Fatal("expected DisableBots to surface bot.runtime.suspend error")
	}
	if d := ade.Diagnostics(); !d.BasicModeClean || d.DaemonConnected || d.BotsActive {
		t.Fatalf("DisableBots must still clean local state on suspend RPC error, got %+v", d)
	}
}

func TestADEHostStreamDecoderMismatchAndCrashReset(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	ep := ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: "inproc-ade-stream-test"}

	var resyncCalls atomic.Int32
	var srvMu sync.Mutex
	var srvConns []net.Conn
	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "neowarpd-stream-test"})
	srv.Register(rpcv1.MethodDaemonStatus, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatSubscribe, func(rctx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &p)
		_ = srv.SubscribeConn(rctx, "chat:"+p.SessionID)
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatHistoryPage, func(_ context.Context, _ json.RawMessage) (any, error) {
		resyncCalls.Add(1)
		return map[string]any{
			"items": []map[string]any{{
				"item_id":         "m1",
				"kind":            string(journal.ItemKindMessage),
				"role":            "assistant",
				"lifecycle_state": "completed",
				"payload_json":    `{"text":"Hello world [resynced]"}`,
			}},
		}, nil
	})

	var allowDial atomic.Bool
	allowDial.Store(true)
	ade, err := NewADEHost(ADEHostConfig{
		DataDir: dataDir,
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			if !allowDial.Load() {
				return nil, io.EOF
			}
			c1, c2 := net.Pipe()
			srvMu.Lock()
			srvConns = append(srvConns, c2)
			srvMu.Unlock()
			go func() {
				_ = srv.ServeConn(context.Background(), c2)
			}()
			return ipc.NewClient(c1, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewADEHost: %v", err)
	}
	defer func() { _ = ade.Close(ctx) }()

	sess := ade.OpenChatSession("c1", "Chat 1")
	client, err := ade.ConnectDaemon(ctx, &ep)
	if err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}
	if err := client.Call(ctx, rpcv1.MethodChatSubscribe, map[string]any{"session_id": "c1"}, nil); err != nil {
		t.Fatalf("chat.subscribe: %v", err)
	}

	enc := journal.NewTextAppendEncoder(journal.TextAppendCaps{TextAppend: true, ToolOutputAppend: true})
	ev1 := enc.Encode(journal.WireEvent{
		Type:  journal.WireEventBatch,
		Epoch: "ep-1",
		Items: []journal.WireItem{{
			ItemID:         "m1",
			Kind:           journal.ItemKindMessage,
			Role:           "assistant",
			LifecycleState: "running",
			Text:           "Hello ",
		}},
		TurnRunning: true,
	})
	_ = srv.NotifyTopic("chat:c1", rpcv1.MethodChatEvent, map[string]any{"session_id": "c1", "event": ev1})
	ev2 := enc.Encode(journal.WireEvent{
		Type:  journal.WireEventBatch,
		Epoch: "ep-1",
		Items: []journal.WireItem{{
			ItemID:         "m1",
			Kind:           journal.ItemKindMessage,
			Role:           "assistant",
			LifecycleState: "running",
			Text:           "Hello world",
		}},
		TurnRunning: true,
	})
	_ = srv.NotifyTopic("chat:c1", rpcv1.MethodChatEvent, map[string]any{"session_id": "c1", "event": ev2})
	waitRowText := func(want string) string {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if r := sess.Row("m1"); r != nil && r.Text.Peek() == want {
				return want
			}
			time.Sleep(10 * time.Millisecond)
		}
		if r := sess.Row("m1"); r != nil {
			return r.Text.Peek()
		}
		return ""
	}
	if got := waitRowText("Hello world"); got != "Hello world" {
		t.Fatalf("row m1 text = %q, want %q", got, "Hello world")
	}

	badEv := journal.WireEvent{
		Type:  journal.WireEventBatch,
		Epoch: "ep-1",
		Items: []journal.WireItem{{
			ItemID:         "m1",
			Kind:           journal.ItemKindMessage,
			Role:           "assistant",
			LifecycleState: "running",
			TextAppend:     &journal.TextAppend{From: 999, Text: "LOST"},
		}},
		TurnRunning: true,
	}
	_ = srv.NotifyTopic("chat:c1", rpcv1.MethodChatEvent, map[string]any{"session_id": "c1", "event": badEv})

	if got := waitRowText("Hello world [resynced]"); got != "Hello world [resynced]" {
		t.Fatalf("row m1 after mismatch/resync = %q, want resynced text", got)
	}
	if resyncCalls.Load() == 0 {
		t.Fatal("expected async chat.history.page resync on decoder mismatch")
	}

	srvMu.Lock()
	conns := srvConns
	srvConns = nil
	srvMu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && ade.DaemonConnected() {
		time.Sleep(10 * time.Millisecond)
	}
	if ade.DaemonConnected() || ade.DaemonClient() != nil {
		t.Fatal("expected external daemon disconnect to clear daemonClient")
	}

	client2, err := ade.ConnectDaemon(ctx, &ep)
	if err != nil {
		t.Fatalf("reconnect ConnectDaemon: %v", err)
	}
	_ = client2.Call(ctx, rpcv1.MethodChatSubscribe, map[string]any{"session_id": "c1"}, nil)
	resyncBeforeStale := resyncCalls.Load()
	staleEv := journal.WireEvent{
		Type:  journal.WireEventBatch,
		Epoch: "ep-1",
		Items: []journal.WireItem{{
			ItemID:         "m1",
			Kind:           journal.ItemKindMessage,
			Role:           "assistant",
			LifecycleState: "running",
			TextAppend:     &journal.TextAppend{From: len("Hello world"), Text: "STALE_STITCH"},
		}},
		TurnRunning: true,
	}
	_ = srv.NotifyTopic("chat:c1", rpcv1.MethodChatEvent, map[string]any{"session_id": "c1", "event": staleEv})
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && resyncCalls.Load() == resyncBeforeStale {
		time.Sleep(10 * time.Millisecond)
	}
	if resyncCalls.Load() == resyncBeforeStale {
		t.Fatal("expected post-crash stale TextAppend to mismatch and trigger resync")
	}
	if r := sess.Row("m1"); r == nil || strings.Contains(r.Text.Peek(), "STALE_STITCH") || r.Text.Peek() == "" {
		t.Fatalf("post-crash append stitched onto stale base or wiped text: %v", r)
	}
}

func TestADEHostSuspendRaceAndDemandAndClosedGuards(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	ep := ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: "inproc-ade-suspend-test"}

	var remoteSuspended atomic.Bool
	suspendStarted := make(chan struct{})
	releaseSuspend := make(chan struct{})
	var firstSuspend atomic.Bool

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "neowarpd-suspend-test"})
	srv.Register(rpcv1.MethodBotRuntimeSuspend, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Suspended bool `json:"suspended"`
		}
		_ = json.Unmarshal(raw, &p)
		if p.Suspended && firstSuspend.CompareAndSwap(false, true) {
			close(suspendStarted)
			<-releaseSuspend
		}
		remoteSuspended.Store(p.Suspended)
		return map[string]any{"suspended": p.Suspended}, nil
	})
	defer srv.CloseConnections()

	ade, err := NewADEHost(ADEHostConfig{
		DataDir: dataDir,
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			c1, c2 := net.Pipe()
			go func() {
				_ = srv.ServeConn(context.Background(), c2)
			}()
			return ipc.NewClient(c1, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewADEHost: %v", err)
	}

	if _, err := ade.EnsureDaemonRunning(ctx, &ep); !errors.Is(err, ErrDeactivated) {
		t.Fatalf("EnsureDaemonRunning with no bots/chat = %v, want ErrDeactivated", err)
	}

	_ = ade.OpenChatSession("c1", "Chat 1")
	_ = ade.EnableBots(nil)
	if _, err := ade.EnsureDaemonRunning(ctx, &ep); err != nil {
		t.Fatalf("EnsureDaemonRunning: %v", err)
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = ade.DisableBots(ctx)
	}()
	<-suspendStarted

	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = ade.EnableBots(nil)
	}()
	time.Sleep(15 * time.Millisecond)
	close(releaseSuspend)
	wg.Wait()

	if !ade.BotsEnabled() {
		t.Fatal("expected BotsEnabled=true after concurrent DisableBots -> EnableBots")
	}
	if remoteSuspended.Load() {
		t.Fatal("remote daemon stuck in suspended=true after concurrent DisableBots -> EnableBots")
	}

	appState := ade.ApprovalsState()
	appState.SetPending([]approvals.RequestItem{{RequestID: "req-1", Summary: "Test"}})
	tt := ui.NewTester(func() {
		ade.RenderApprovalsPanel(kit.Tokens{}, "owner")
	}, 480, 320)
	defer tt.Close()
	tt.Frame()

	if err := ade.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	tt.Frame()
	if len(appState.Pending.Peek()) != 0 {
		t.Fatalf("expected ApprovalsState cleared via Post on Close, got %d", len(appState.Pending.Peek()))
	}
	assertReactiveClean(t, tt)

	if mod := ade.EnableBots(nil); mod != nil {
		t.Fatal("EnableBots must return nil after ADEHost.Close")
	}
	if sess := ade.OpenChatSession("c-after", "Closed"); sess != nil {
		t.Fatal("OpenChatSession must return nil after ADEHost.Close")
	}
	var dummy *chatui.SessionState
	if ade.ChatSession("c-after") != dummy {
		t.Fatal("closed ADEHost must not materialize chat sessions")
	}
	if d := ade.Diagnostics(); !d.BasicModeClean || d.BotsActive || d.ChatActive {
		t.Fatalf("closed ADEHost must remain BasicModeClean, got %+v", d)
	}
}
