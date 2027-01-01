package factory_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Rycen7822/NeoWarp/core/factoryhost"
	factoryui "github.com/Rycen7822/NeoWarp/desktop/factory"
	"github.com/Rycen7822/NeoWarp/protocol/factoryv1"
)

var (
	sharedBinOnce      sync.Once
	sharedBinPath      string
	sharedManifestPath string
	sharedSkillsDir    string
	sharedBinDir       string
	sharedBinErr       error
)

func findRepoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			if _, perr := os.Stat(filepath.Join(dir, "plugins", "factory", "go.mod")); perr == nil {
				return dir
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("could not locate NeoWarp repo root with plugins/factory")
		}
		dir = parent
	}
}

func copyTestBinary(t *testing.T, src, dst string) {
	t.Helper()
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read cached binary %s: %v", src, err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(dst), err)
	}
	if err := os.WriteFile(dst, raw, 0o755); err != nil {
		t.Fatalf("write binary %s: %v", dst, err)
	}
}

func rewriteCachedManifestCommand(t *testing.T, rawManifest []byte, newBinPath string) []byte {
	t.Helper()
	if bytes.HasPrefix(rawManifest, []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatal("cached manifest must be UTF-8 without BOM")
	}
	var doc map[string]any
	if err := json.Unmarshal(rawManifest, &doc); err != nil {
		t.Fatalf("parse cached manifest: %v", err)
	}
	if _, ok := doc["command"].(string); !ok {
		t.Fatal("cached manifest missing string command field")
	}
	doc["command"] = newBinPath
	rendered, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	return append(rendered, '\n')
}

func buildPluginViaScript(t *testing.T, repoRoot, dataDir string) (string, string) {
	t.Helper()
	srcBin := ensureSharedPluginBinary(t)
	binDir := filepath.Join(dataDir, "plugins", "factory")
	manDir := filepath.Join(dataDir, "plugins", "factory.d")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir factory bin dir: %v", err)
	}
	if err := os.MkdirAll(manDir, 0o755); err != nil {
		t.Fatalf("mkdir factory.d dir: %v", err)
	}
	binPath := filepath.Join(binDir, filepath.Base(srcBin))
	copyTestBinary(t, srcBin, binPath)

	rawManifest, err := os.ReadFile(sharedManifestPath)
	if err != nil {
		t.Fatalf("read shared factory.json: %v", err)
	}
	rendered := rewriteCachedManifestCommand(t, rawManifest, binPath)
	manifestPath := filepath.Join(manDir, "factory.json")
	if err := os.WriteFile(manifestPath, rendered, 0o600); err != nil {
		t.Fatalf("write factory.json: %v", err)
	}

	skillsDst := filepath.Join(binDir, "skills")
	if err := os.CopyFS(skillsDst, os.DirFS(sharedSkillsDir)); err != nil {
		t.Fatalf("copy factory skills: %v", err)
	}
	return binPath, manifestPath
}

func ensureSharedPluginBinary(t *testing.T) string {
	t.Helper()
	repoRoot := findRepoRoot(t)
	sharedBinOnce.Do(func() {
		dir, err := os.MkdirTemp("", "neowarp-factory-int-*")
		if err != nil {
			sharedBinErr = err
			return
		}
		sharedBinDir = dir
		if runtime.GOOS == "windows" {
			script := filepath.Join(repoRoot, "scripts", "ci", "build_plugin_factory.ps1")
			cmd := exec.Command(
				"powershell.exe",
				"-NoProfile",
				"-NonInteractive",
				"-ExecutionPolicy", "Bypass",
				"-File", script,
				"-DataDir", dir,
			)
			cmd.Dir = repoRoot
			out, cerr := cmd.CombinedOutput()
			if cerr != nil {
				sharedBinErr = fmt.Errorf("build_plugin_factory.ps1: %w\n%s", cerr, string(out))
				return
			}
			sharedBinPath = filepath.Join(dir, "plugins", "factory", "neowarp-plugin-factory.exe")
			sharedManifestPath = filepath.Join(dir, "plugins", "factory.d", "factory.json")
			sharedSkillsDir = filepath.Join(dir, "plugins", "factory", "skills")
			return
		}
		binDir := filepath.Join(dir, "plugins", "factory")
		manDir := filepath.Join(dir, "plugins", "factory.d")
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			sharedBinErr = err
			return
		}
		if err := os.MkdirAll(manDir, 0o755); err != nil {
			sharedBinErr = err
			return
		}
		binPath := filepath.Join(binDir, "neowarp-plugin-factory")
		cmd := exec.Command("go", "build", "-trimpath", "-o", binPath, ".")
		cmd.Dir = filepath.Join(repoRoot, "plugins", "factory")
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOTOOLCHAIN=local")
		out, cerr := cmd.CombinedOutput()
		if cerr != nil {
			sharedBinErr = fmt.Errorf("go build plugins/factory: %w\n%s", cerr, string(out))
			return
		}
		tplRaw, err := os.ReadFile(filepath.Join(repoRoot, "plugins", "factory", "factory.json"))
		if err != nil {
			sharedBinErr = err
			return
		}
		var manifestDoc map[string]any
		if err := json.Unmarshal(tplRaw, &manifestDoc); err != nil {
			sharedBinErr = err
			return
		}
		manifestDoc["command"] = binPath
		manRaw, err := json.MarshalIndent(manifestDoc, "", "  ")
		if err != nil {
			sharedBinErr = err
			return
		}
		manPath := filepath.Join(manDir, "factory.json")
		if err := os.WriteFile(manPath, append(manRaw, '\n'), 0o600); err != nil {
			sharedBinErr = err
			return
		}
		skillsDst := filepath.Join(binDir, "skills")
		if err := os.CopyFS(skillsDst, os.DirFS(filepath.Join(repoRoot, "plugins", "factory", "skills"))); err != nil {
			sharedBinErr = err
			return
		}
		sharedBinPath = binPath
		sharedManifestPath = manPath
		sharedSkillsDir = skillsDst
	})
	if sharedBinErr != nil {
		t.Fatalf("build factory plugin binary: %v", sharedBinErr)
	}
	return sharedBinPath
}

func TestMain(m *testing.M) {
	code := m.Run()
	if sharedBinDir != "" {
		_ = os.RemoveAll(sharedBinDir)
	}
	cleanupSharedRunnerBuilds()
	os.Exit(code)
}

func writeFactoryManifestForBin(t *testing.T, dataDir, binPath string) string {
	t.Helper()
	manDir := factoryhost.PluginDir(dataDir)
	if err := os.MkdirAll(manDir, 0o755); err != nil {
		t.Fatalf("mkdir factory.d: %v", err)
	}
	m := factoryv1.Manifest{
		ProtocolVersion: factoryv1.ProtocolVersion,
		ID:              "factory",
		DisplayName:     "NeoWarp Software Factory",
		Command:         binPath,
		Args:            []string{"serve"},
		Capabilities: factoryv1.Capabilities{
			ControlPlane: true,
			Approvals:    true,
			Backup:       true,
		},
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	manifestPath := filepath.Join(manDir, "factory.json")
	if err := os.WriteFile(manifestPath, append(raw, '\n'), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	return manifestPath
}

func startConfiguredFactoryHost(
	t *testing.T,
	dataDir string,
	binPath string,
	cfg factoryv1.ConfigureParams,
	optsMod func(*factoryhost.HostOptions),
) *factoryhost.Host {
	t.Helper()
	writeFactoryManifestForBin(t, dataDir, binPath)
	opts := factoryhost.HostOptions{
		DataDir:         dataDir,
		StartupTimeout:  15 * time.Second,
		CallTimeout:     15 * time.Second,
		ShutdownTimeout: 3 * time.Second,
		BaseBackoff:     50 * time.Millisecond,
		MaxBackoff:      200 * time.Millisecond,
	}
	if optsMod != nil {
		optsMod(&opts)
	}
	h := factoryhost.NewHost(opts)
	t.Cleanup(func() {
		_ = h.Drain(context.Background())
	})
	loaded, err := h.LoadManifests(dataDir)
	if err != nil || loaded != 1 {
		t.Fatalf("LoadManifests = (%d, %v), want (1, nil)", loaded, err)
	}
	cfg.Enabled = true
	if cfg.DataDir == "" {
		cfg.DataDir = dataDir
	}
	if err := h.Configure(context.Background(), "factory", cfg); err != nil {
		t.Fatalf("Host.Configure: %v", err)
	}
	return h
}

func openControlDBReadOnly(t *testing.T, dbPath string) *sql.DB {
	t.Helper()
	slash := filepath.ToSlash(dbPath)
	if !strings.HasPrefix(slash, "/") {
		slash = "/" + slash
	}
	dsn := "file:" + slash + "?mode=ro&_pragma=query_only(ON)&_pragma=busy_timeout(3000)&_pragma=mmap_size(0)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("open control.db ro: %v", err)
	}
	db.SetMaxOpenConns(1)
	return db
}

func isBusyError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "SQLITE_BUSY") || strings.Contains(msg, "database is locked")
}

func TestFactoryPluginBuildHandshakeDrainCrashRecoveryAndManifestSecurity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repoRoot := findRepoRoot(t)
	dataDir := t.TempDir()

	binPath, manifestPath := buildPluginViaScript(t, repoRoot, dataDir)
	rawManifest, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("read rendered factory.json: %v", err)
	}
	if bytes.HasPrefix(rawManifest, []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatal("factory.json must be UTF-8 without BOM")
	}
	if _, err := os.Stat(binPath); err != nil {
		t.Fatalf("built binary missing at %s: %v", binPath, err)
	}

	secDir := t.TempDir()
	secManDir := factoryhost.PluginDir(secDir)
	if err := os.MkdirAll(secManDir, 0o755); err != nil {
		t.Fatal(err)
	}
	traversalJSON := `{"protocol_version":1,"id":"bad","command":"../escape/evil.exe"}`
	if err := os.WriteFile(filepath.Join(secManDir, "traversal.json"), []byte(traversalJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(outsideFile, rawManifest, 0o600); err != nil {
		t.Fatal(err)
	}
	symlinkCreated := os.Symlink(outsideFile, filepath.Join(secManDir, "symlink.json")) == nil
	discovered, derr := factoryhost.DiscoverManifests(secDir)
	if derr == nil || !errors.Is(derr, factoryhost.ErrInvalidManifest) {
		t.Fatalf("expected ErrInvalidManifest for traversal/symlink, got manifests=%d err=%v", len(discovered), derr)
	}
	if len(discovered) != 0 {
		t.Fatalf("expected zero valid manifests in secDir (symlink=%v), got %d", symlinkCreated, len(discovered))
	}

	var statusEvents atomic.Int32
	h := factoryhost.NewHost(factoryhost.HostOptions{
		DataDir:         dataDir,
		StartupTimeout:  15 * time.Second,
		CallTimeout:     15 * time.Second,
		ShutdownTimeout: 3 * time.Second,
		BaseBackoff:     50 * time.Millisecond,
		MaxBackoff:      200 * time.Millisecond,
		Handlers: factoryhost.ReverseHandlers{
			OnEvent: func(_ string, ev factoryv1.FactoryEventNotification) {
				if ev.Kind == factoryv1.EventPluginStatus {
					statusEvents.Add(1)
				}
			},
		},
	})
	loaded, err := h.LoadManifests(dataDir)
	if err != nil || loaded != 1 {
		t.Fatalf("LoadManifests = (%d, %v), want (1, nil)", loaded, err)
	}

	if err := h.Configure(ctx, "factory", factoryv1.ConfigureParams{
		Enabled:      true,
		DataDir:      dataDir,
		SafetyPreset: factoryv1.SafetyBalanced,
		Settings:     map[string]any{"lease_renew_interval_ms": 30},
	}); err != nil {
		t.Fatalf("Configure: %v", err)
	}

	st1, ok := h.Status("factory")
	if !ok || st1.State != factoryv1.StateConnected || st1.PID <= 0 || st1.BootEpoch < 1 {
		t.Fatalf("unexpected initial status: ok=%v st=%+v", ok, st1)
	}
	if st1.EffectiveSafetyPreset != factoryv1.SafetyBalanced {
		t.Fatalf("EffectiveSafetyPreset = %q, want balanced", st1.EffectiveSafetyPreset)
	}

	var regOut map[string]any
	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryRegister, map[string]any{
		"factory_id":   "fac-life",
		"name":         "Lifecycle Factory",
		"issue_prefix": "LIFE",
	}, &regOut); err != nil {
		t.Fatalf("factory.register: %v", err)
	}

	dbPath := filepath.Join(dataDir, "factory", "control.db")
	renewDeadline := time.Now().Add(2 * time.Second)
	var renewedOK bool
	var seqAfterRenew int64
	for time.Now().Before(renewDeadline) {
		ro := openControlDBReadOnly(t, dbPath)
		var startedAt, renewedAt int64
		qErr := ro.QueryRow(
			`SELECT started_at_ms, renewed_at_ms FROM controller_instances WHERE epoch = ?`, st1.BootEpoch,
		).Scan(&startedAt, &renewedAt)
		sErr := ro.QueryRow(`SELECT seq FROM sqlite_sequence WHERE name = 'controller_instances'`).Scan(&seqAfterRenew)
		_ = ro.Close()
		if qErr == nil && sErr == nil && renewedAt > startedAt {
			renewedOK = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !renewedOK {
		t.Fatalf("expected live periodic lease renewal to advance renewed_at_ms for epoch %d", st1.BootEpoch)
	}
	if seqAfterRenew != st1.BootEpoch {
		t.Fatalf("sqlite_sequence burned on renew: seq=%d want=%d", seqAfterRenew, st1.BootEpoch)
	}

	proc, err := os.FindProcess(st1.PID)
	if err != nil {
		t.Fatalf("FindProcess(%d): %v", st1.PID, err)
	}
	if err := proc.Kill(); err != nil {
		t.Fatalf("Kill plugin pid %d: %v", st1.PID, err)
	}

	recoverDeadline := time.Now().Add(6 * time.Second)
	var st2 factoryhost.RuntimeStatus
	for time.Now().Before(recoverDeadline) {
		cur, curOK := h.Status("factory")
		if curOK && cur.RestartCount >= 1 && cur.State == factoryv1.StateConnected &&
			cur.PID > 0 && cur.PID != st1.PID && cur.BootEpoch > st1.BootEpoch {
			st2 = cur
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if st2.PID == 0 || st2.BootEpoch <= st1.BootEpoch || st2.RestartCount < 1 {
		cur, _ := h.Status("factory")
		t.Fatalf("plugin did not recover after crash: before=%+v after=%+v", st1, cur)
	}

	var getOut map[string]any
	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryGet, map[string]any{
		"factory_id": "fac-life",
	}, &getOut); err != nil {
		t.Fatalf("factory.get after crash recovery: %v", err)
	}
	if getOut["factory_id"] != "fac-life" {
		t.Fatalf("unexpected factory.get payload after crash recovery: %+v", getOut)
	}
	if statusEvents.Load() < 2 {
		t.Fatalf("expected >=2 plugin.status notifications across restarts, got %d", statusEvents.Load())
	}

	if err := h.Drain(ctx); err != nil {
		t.Fatalf("Host.Drain: %v", err)
	}
	finalSt, _ := h.Status("factory")
	if finalSt.State != factoryv1.StateDisconnected {
		t.Fatalf("expected disconnected after Drain, got %+v", finalSt)
	}

	roCheck := openControlDBReadOnly(t, dbPath)
	var drainingAt, stoppedAt sql.NullInt64
	if err := roCheck.QueryRow(
		`SELECT draining_at_ms, stopped_at_ms FROM controller_instances WHERE epoch = ?`, st2.BootEpoch,
	).Scan(&drainingAt, &stoppedAt); err != nil {
		_ = roCheck.Close()
		t.Fatalf("query drained controller_instances row: %v", err)
	}
	_ = roCheck.Close()
	if !drainingAt.Valid || !stoppedAt.Valid {
		t.Fatalf("expected draining_at_ms and stopped_at_ms set on sxs_drain, got draining=%+v stopped=%+v", drainingAt, stoppedAt)
	}

	renamed := dbPath + ".renamed"
	if err := os.Rename(dbPath, renamed); err != nil {
		t.Fatalf("immediate rename of control.db after Drain failed: %v", err)
	}
	if err := os.Remove(renamed); err != nil {
		t.Fatalf("immediate remove of renamed control.db failed: %v", err)
	}
	for _, suf := range []string{"-wal", "-shm"} {
		if err := os.Remove(dbPath + suf); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("immediate remove of control.db%s failed: %v", suf, err)
		}
	}
}

func TestFactoryPluginHighConcurrencyCheckoutCASWakeupAndZeroBusy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	binPath := ensureSharedPluginBinary(t)
	dataDir := t.TempDir()
	h := startConfiguredFactoryHost(t, dataDir, binPath, factoryv1.ConfigureParams{
		SafetyPreset: factoryv1.SafetyBalanced,
	}, nil)

	var created factoryv1.IssueCreateResult
	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryIssueCreate, factoryv1.IssueCreateParams{
		FactoryID: "fac-cas",
		IssueID:   "iss-cas-1",
		Title:     "Contended Checkout Issue",
	}, &created); err != nil {
		t.Fatalf("issue.create: %v", err)
	}

	const contenders = 100
	const readers = 16

	stopReaders := make(chan struct{})
	var readerBusy atomic.Int64
	var readerErrs atomic.Int64
	var rwg sync.WaitGroup
	for r := range readers {
		rwg.Add(1)
		go func(idx int) {
			defer rwg.Done()
			for {
				select {
				case <-stopReaders:
					return
				default:
				}
				var out map[string]any
				err := h.Call(ctx, "factory", factoryv1.MethodFactoryIssueList, map[string]any{
					"factory_id": "fac-cas",
				}, &out)
				if err != nil {
					if isBusyError(err) {
						readerBusy.Add(1)
					}
					readerErrs.Add(1)
				}
				if idx%2 == 0 {
					var qOut factoryv1.QuotaSummaryResult
					if qerr := h.Call(ctx, "factory", factoryv1.MethodFactoryQuotaSummary, factoryv1.QuotaSummaryParams{
						FactoryID: "fac-cas",
					}, &qOut); qerr != nil {
						if isBusyError(qerr) {
							readerBusy.Add(1)
						}
						readerErrs.Add(1)
					}
				}
			}
		}(r)
	}

	startCh := make(chan struct{})
	var (
		wins        atomic.Int32
		conflicts   atomic.Int32
		busyErrs    atomic.Int32
		otherErrs   atomic.Int32
		winMu       sync.Mutex
		winnerAgent string
		winnerRun   string
		firstOther  error
	)

	var wg sync.WaitGroup
	for i := range contenders {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			agentID := fmt.Sprintf("agent-%03d", idx)
			runID := fmt.Sprintf("run-%03d", idx)
			<-startCh
			var res factoryv1.IssueCheckoutResult
			err := h.Call(ctx, "factory", factoryv1.MethodFactoryIssueCheckout, factoryv1.IssueCheckoutParams{
				FactoryID: "fac-cas",
				IssueID:   "iss-cas-1",
				AgentID:   agentID,
				RunID:     runID,
			}, &res)
			if err == nil {
				if res.CheckedOut && !res.Reentered {
					wins.Add(1)
					winMu.Lock()
					winnerAgent = res.HolderAgentID
					winnerRun = res.HolderRunID
					winMu.Unlock()
				} else {
					otherErrs.Add(1)
				}
				return
			}
			if isBusyError(err) {
				busyErrs.Add(1)
			}
			if factoryhost.StatusCode(err) == factoryv1.ErrCodeConflict {
				conflicts.Add(1)
				return
			}
			otherErrs.Add(1)
			winMu.Lock()
			if firstOther == nil {
				firstOther = err
			}
			winMu.Unlock()
		}(i)
	}
	close(startCh)
	wg.Wait()
	close(stopReaders)
	rwg.Wait()

	if busyErrs.Load() != 0 || readerBusy.Load() != 0 {
		t.Fatalf("detected SQLITE_BUSY under load: writerBusy=%d readerBusy=%d", busyErrs.Load(), readerBusy.Load())
	}
	if otherErrs.Load() != 0 || readerErrs.Load() != 0 {
		t.Fatalf("unexpected non-409 errors: other=%d (first=%v) readerErrs=%d", otherErrs.Load(), firstOther, readerErrs.Load())
	}
	if wins.Load() != 1 || conflicts.Load() != contenders-1 {
		t.Fatalf("100-concurrent checkout = (%d wins, %d conflicts), want (1, %d)", wins.Load(), conflicts.Load(), contenders-1)
	}

	var reenter factoryv1.IssueCheckoutResult
	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryIssueCheckout, factoryv1.IssueCheckoutParams{
		FactoryID: "fac-cas",
		IssueID:   "iss-cas-1",
		AgentID:   winnerAgent,
		RunID:     winnerRun,
	}, &reenter); err != nil {
		t.Fatalf("self-idempotent checkout failed: %v", err)
	}
	if !reenter.CheckedOut || !reenter.Reentered {
		t.Fatalf("expected Reentered=true on self checkout, got %+v", reenter)
	}

	var wake1 factoryv1.IssueWakeupResult
	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryIssueWakeup, factoryv1.IssueWakeupParams{
		FactoryID: "fac-cas",
		IssueID:   "iss-cas-1",
		AgentID:   "agent-deferred-1",
		Source:    "assignment",
		Reason:    "follow_up",
		Payload:   json.RawMessage(`{"step":1}`),
	}, &wake1); err != nil {
		t.Fatalf("deferred wakeup: %v", err)
	}
	if !wake1.Deferred || wake1.Status != "deferred_issue_execution" {
		t.Fatalf("expected deferred_issue_execution wakeup, got %+v", wake1)
	}

	var cancelRes struct {
		OK               bool   `json:"ok"`
		RunID            string `json:"run_id"`
		LockReleased     bool   `json:"lock_released"`
		Promoted         bool   `json:"promoted"`
		PromotedWakeupID string `json:"promoted_wakeup_id"`
		PromotedRunID    string `json:"promoted_run_id"`
	}
	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryRunCancel, map[string]any{
		"factory_id": "fac-cas",
		"run_id":     winnerRun,
		"reason":     "completed_in_test",
	}, &cancelRes); err != nil {
		t.Fatalf("factory.run.cancel: %v", err)
	}
	if !cancelRes.OK || !cancelRes.LockReleased || !cancelRes.Promoted ||
		cancelRes.PromotedWakeupID != wake1.WakeupID || cancelRes.PromotedRunID == "" {
		t.Fatalf("expected atomic deferred wakeup promotion on run cancel, got %+v", cancelRes)
	}

	dbPath := filepath.Join(dataDir, "factory", "control.db")
	ro := openControlDBReadOnly(t, dbPath)
	var orphanDeferred int
	if err := ro.QueryRow(
		`SELECT COUNT(*) FROM agent_wakeup_requests WHERE factory_id = 'fac-cas' AND status = 'deferred_issue_execution'`,
	).Scan(&orphanDeferred); err != nil {
		_ = ro.Close()
		t.Fatalf("count deferred wakeups: %v", err)
	}
	_ = ro.Close()
	if orphanDeferred != 0 {
		t.Fatalf("expected 0 orphan deferred wakeups after promotion, got %d", orphanDeferred)
	}
}

func TestFactoryPluginBudgetConcurrencyCommitBefore409USDAndDualBotL3(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	binPath := ensureSharedPluginBinary(t)
	dataDir := t.TempDir()
	h := startConfiguredFactoryHost(t, dataDir, binPath, factoryv1.ConfigureParams{
		SafetyPreset:         factoryv1.SafetyBalanced,
		AllowWorkerApprovals: true,
	}, nil)

	hardStop := true
	var upsertRes factoryv1.QuotaPolicyUpsertResult
	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryQuotaPolicyUpsert, factoryv1.QuotaPolicyUpsertParams{
		FactoryID:                  "fac-bud",
		ScopeType:                  factoryv1.ScopeFactory,
		ScopeID:                    "fac-bud",
		WindowKind:                 "calendar_month_utc",
		WeightedTokensLimit:        1000,
		TurnsLimit:                 10,
		WarnPercent:                80,
		HardStopEnabled:            &hardStop,
		DisplayUSDBudgetMicroCents: 1 * factoryv1.UnitsPerUSD,
	}, &upsertRes); err != nil || !upsertRes.OK {
		t.Fatalf("quota.policy.upsert = (%+v, %v)", upsertRes, err)
	}

	var usdRes factoryv1.QuotaReserveResult
	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryQuotaReserve, factoryv1.QuotaReserveParams{
		FactoryID:             "fac-bud",
		AgentID:               "agent-usd",
		RunID:                 "run-usd-1",
		WeightedTokens:        100,
		Turns:                 1,
		DisplayCostMicroCents: 50 * factoryv1.UnitsPerUSD,
	}, &usdRes); err != nil {
		t.Fatalf("USD reference overshoot must not block token/turn reserve: %v", err)
	}
	var settleRes factoryv1.QuotaSettleResult
	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryQuotaSettle, factoryv1.QuotaSettleParams{
		ReservationID:  usdRes.ReservationID,
		InputTokens:    60,
		OutputTokens:   40,
		ActualTurns:    1,
		CostMicroCents: 50 * factoryv1.UnitsPerUSD,
		CostStatus:     "exact",
	}, &settleRes); err != nil || !settleRes.OK || settleRes.WeightedTokens != 100 {
		t.Fatalf("quota.settle = (%+v, %v), want ok weighted=100", settleRes, err)
	}

	var preSum factoryv1.QuotaSummaryResult
	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryQuotaSummary, factoryv1.QuotaSummaryParams{
		FactoryID: "fac-bud",
	}, &preSum); err != nil || len(preSum.Scopes) != 1 {
		t.Fatalf("quota.summary pre-stress = (%+v, %v)", preSum, err)
	}
	if preSum.Scopes[0].Paused || preSum.Scopes[0].DisplayUSDUsedMicroCents != 50*factoryv1.UnitsPerUSD {
		t.Fatalf("USD display spend should not pause factory: %+v", preSum.Scopes[0])
	}

	const contenders = 100
	startCh := make(chan struct{})
	var (
		reserved   atomic.Int32
		conflicts  atomic.Int32
		busyErrs   atomic.Int32
		otherErrs  atomic.Int32
		warnCount  atomic.Int32
		errMu      sync.Mutex
		firstOther error
	)
	var wg sync.WaitGroup
	for i := range contenders {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-startCh
			var res factoryv1.QuotaReserveResult
			err := h.Call(ctx, "factory", factoryv1.MethodFactoryQuotaReserve, factoryv1.QuotaReserveParams{
				FactoryID:      "fac-bud",
				AgentID:        fmt.Sprintf("agent-%03d", idx),
				RunID:          fmt.Sprintf("run-bud-%03d", idx),
				WeightedTokens: 100,
				Turns:          1,
			}, &res)
			if err == nil {
				reserved.Add(1)
				if res.Warning {
					warnCount.Add(1)
				}
				return
			}
			if isBusyError(err) {
				busyErrs.Add(1)
			}
			if factoryhost.StatusCode(err) == factoryv1.ErrCodeConflict {
				conflicts.Add(1)
				return
			}
			otherErrs.Add(1)
			errMu.Lock()
			if firstOther == nil {
				firstOther = err
			}
			errMu.Unlock()
		}(i)
	}
	close(startCh)
	wg.Wait()

	if busyErrs.Load() != 0 || otherErrs.Load() != 0 {
		t.Fatalf("budget concurrency errors: busy=%d other=%d first=%v", busyErrs.Load(), otherErrs.Load(), firstOther)
	}
	if reserved.Load() != 9 || conflicts.Load() != contenders-9 {
		t.Fatalf("100-concurrent budget reserve = (%d ok, %d 409), want (9, %d)", reserved.Load(), conflicts.Load(), contenders-9)
	}
	if warnCount.Load() == 0 {
		t.Fatal("expected at least one 80% soft warning before hard stop")
	}

	var postSum factoryv1.QuotaSummaryResult
	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryQuotaSummary, factoryv1.QuotaSummaryParams{
		FactoryID: "fac-bud",
	}, &postSum); err != nil || len(postSum.Scopes) != 1 {
		t.Fatalf("quota.summary post-stress = (%+v, %v)", postSum, err)
	}
	sc := postSum.Scopes[0]
	if sc.WeightedTokensUsed+sc.WeightedTokensHeld != 1000 {
		t.Fatalf("zero-overshoot violated for tokens: used=%d held=%d limit=%d",
			sc.WeightedTokensUsed, sc.WeightedTokensHeld, sc.WeightedTokensLimit)
	}
	if sc.TurnsUsed+sc.TurnsHeld != 10 {
		t.Fatalf("zero-overshoot violated for turns: used=%d held=%d limit=%d",
			sc.TurnsUsed, sc.TurnsHeld, sc.TurnsLimit)
	}
	if !sc.Paused {
		t.Fatalf("Commit-Before-409 invariant failed: factory scope not paused after 409: %+v", sc)
	}

	var apprList factoryv1.ApprovalListResult
	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryApprovalList, factoryv1.ApprovalListParams{
		FactoryID: "fac-bud",
		Status:    "pending",
		RiskLevel: factoryv1.RiskL3,
	}, &apprList); err != nil {
		t.Fatalf("approval.list: %v", err)
	}
	if len(apprList.Approvals) != 1 || apprList.Approvals[0].ApprovalType != "budget_override_required" {
		t.Fatalf("Commit-Before-409 expected 1 pending L3 budget_override_required approval, got %+v", apprList.Approvals)
	}
	l3ApprovalID := apprList.Approvals[0].ApprovalID

	if _, err := h.DecideApproval(ctx, "factory", factoryv1.ApprovalDecideParams{
		ApprovalID: l3ApprovalID,
		Decision:   factoryv1.DecisionApprove,
		RiskLevel:  factoryv1.RiskL3,
		CallerKind: factoryv1.CallerBot,
		Actor:      "bot:supervisor",
	}); factoryhost.StatusCode(err) != factoryv1.ErrCodeForbidden || !errors.Is(err, factoryhost.ErrForbiddenBotL3) {
		t.Fatalf("Host-side L3 guard must reject bot with 403, got %v", err)
	}

	var spoofOut factoryv1.ApprovalDecideResult
	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryApprovalDecide, factoryv1.ApprovalDecideParams{
		ApprovalID: l3ApprovalID,
		Decision:   factoryv1.DecisionApprove,
		RiskLevel:  factoryv1.RiskL1,
		CallerKind: factoryv1.CallerBot,
		Actor:      "bot:spoofer",
	}, &spoofOut); factoryhost.StatusCode(err) != factoryv1.ErrCodeForbidden {
		t.Fatalf("Plugin-side L3 guard must reject bot even with spoofed RiskLevel=L1 (403), got %v", err)
	}

	decRes, err := h.DecideApproval(ctx, "factory", factoryv1.ApprovalDecideParams{
		ApprovalID:             l3ApprovalID,
		Decision:               factoryv1.DecisionApprove,
		RiskLevel:              factoryv1.RiskL3,
		CallerKind:             factoryv1.CallerHumanDesktop,
		Actor:                  "human:operator",
		IncreaseWeightedTokens: 500,
		IncreaseTurns:          5,
	})
	if err != nil || !decRes.OK || decRes.Status != "approved" || decRes.ResumeClaimID == "" {
		t.Fatalf("human L3 budget override failed: res=%+v err=%v", decRes, err)
	}

	dbPath := filepath.Join(dataDir, "factory", "control.db")
	ro := openControlDBReadOnly(t, dbPath)
	var claimCount int
	var nonNullResults int
	qErr1 := ro.QueryRow(
		`SELECT COUNT(*) FROM budget_resume_claims WHERE factory_id = 'fac-bud' AND run_id = ?`, decRes.ResumeClaimID,
	).Scan(&claimCount)
	qErr2 := ro.QueryRow(
		`SELECT COUNT(*) FROM stage_runs WHERE factory_id = 'fac-bud' AND result_jsonb IS NOT NULL`,
	).Scan(&nonNullResults)
	_ = ro.Close()
	if qErr1 != nil || qErr2 != nil || claimCount != 1 || nonNullResults != 0 {
		t.Fatalf("resume claim invariant failed: claimCount=%d nonNullResults=%d errs=(%v,%v)",
			claimCount, nonNullResults, qErr1, qErr2)
	}
}

func TestFactoryPluginEmergencyStopHotVacuumBackupAndUNCRejection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	binPath := ensureSharedPluginBinary(t)
	dataDir := t.TempDir()
	h := startConfiguredFactoryHost(t, dataDir, binPath, factoryv1.ConfigureParams{
		SafetyPreset: factoryv1.SafetyBalanced,
	}, nil)

	var regOut map[string]any
	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryRegister, map[string]any{
		"factory_id":   "fac-ops",
		"name":         "Ops Factory",
		"issue_prefix": "OPS",
	}, &regOut); err != nil {
		t.Fatalf("factory.register: %v", err)
	}

	for i := range 5 {
		issueID := fmt.Sprintf("iss-ops-%d", i)
		if err := h.Call(ctx, "factory", factoryv1.MethodFactoryIssueCreate, factoryv1.IssueCreateParams{
			FactoryID: "fac-ops",
			IssueID:   issueID,
			Title:     fmt.Sprintf("Ops Task %d", i),
		}, nil); err != nil {
			t.Fatalf("issue.create %d: %v", i, err)
		}
		if err := h.Call(ctx, "factory", factoryv1.MethodFactoryIssueCheckout, factoryv1.IssueCheckoutParams{
			FactoryID: "fac-ops",
			IssueID:   issueID,
			AgentID:   fmt.Sprintf("agent-ops-%d", i),
			RunID:     fmt.Sprintf("run-ops-%d", i),
		}, nil); err != nil {
			t.Fatalf("issue.checkout %d: %v", i, err)
		}
		if err := h.Call(ctx, "factory", factoryv1.MethodFactoryIssueWakeup, factoryv1.IssueWakeupParams{
			FactoryID: "fac-ops",
			IssueID:   issueID,
			AgentID:   "agent-ops-queued",
			Source:    "timer",
			Reason:    "follow_up",
		}, nil); err != nil {
			t.Fatalf("issue.wakeup %d: %v", i, err)
		}
	}

	var stopRes factoryv1.EmergencyStopResult
	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryEmergencyStop, factoryv1.EmergencyStopParams{
		FactoryID:  "fac-ops",
		Reason:     "integration red button",
		Actor:      "human:ops",
		CallerKind: factoryv1.CallerHumanDesktop,
	}, &stopRes); err != nil {
		t.Fatalf("emergency_stop: %v", err)
	}
	if !stopRes.OK || !stopRes.VerifiedStopped {
		t.Fatalf("expected verified_stopped=true, got %+v", stopRes)
	}
	if stopRes.CommitMs > 10 {
		t.Fatalf("Emergency STOP commit latency = %dms, want <= 10ms", stopRes.CommitMs)
	}
	if stopRes.CancelledWakeups < 5 || stopRes.TerminatedRuns < 5 {
		t.Fatalf("expected cancelled wakeups and runs >= 5, got %+v", stopRes)
	}

	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryEmergencyResume, factoryv1.EmergencyResumeParams{
		FactoryID:  "fac-ops",
		Actor:      "bot:rogue",
		CallerKind: factoryv1.CallerBot,
	}, nil); factoryhost.StatusCode(err) != factoryv1.ErrCodeForbidden {
		t.Fatalf("bot emergency_resume must return 403, got %v", err)
	}

	var resumeRes factoryv1.EmergencyResumeResult
	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryEmergencyResume, factoryv1.EmergencyResumeParams{
		FactoryID:  "fac-ops",
		Actor:      "human:ops",
		CallerKind: factoryv1.CallerHumanDesktop,
		Reason:     "all clear",
	}, &resumeRes); err != nil || !resumeRes.OK {
		t.Fatalf("human emergency_resume = (%+v, %v)", resumeRes, err)
	}

	loadDone := make(chan struct{})
	var loadErrs atomic.Int64
	var loadWG sync.WaitGroup
	for w := range 4 {
		loadWG.Add(1)
		go func(worker int) {
			defer loadWG.Done()
			seq := 0
			for {
				select {
				case <-loadDone:
					return
				default:
				}
				seq++
				err := h.Call(ctx, "factory", factoryv1.MethodFactoryIssueCreate, factoryv1.IssueCreateParams{
					FactoryID: "fac-ops",
					Title:     fmt.Sprintf("live-load-%d-%d", worker, seq),
				}, nil)
				if err != nil && isBusyError(err) {
					loadErrs.Add(1)
				}
				var listOut map[string]any
				if lerr := h.Call(ctx, "factory", factoryv1.MethodFactoryIssueList, map[string]any{
					"factory_id": "fac-ops",
				}, &listOut); lerr != nil && isBusyError(lerr) {
					loadErrs.Add(1)
				}
			}
		}(w)
	}

	time.Sleep(40 * time.Millisecond)
	snapPath := filepath.Join(t.TempDir(), "hot-control-snap.db")
	var snapRes factoryv1.BackupSnapshotResult
	snapErr := h.Call(ctx, "factory", factoryv1.MethodFactoryBackupSnapshot, factoryv1.BackupSnapshotParams{
		DestPath: snapPath,
	}, &snapRes)
	close(loadDone)
	loadWG.Wait()

	if snapErr != nil || !snapRes.OK || snapRes.SizeBytes <= 0 {
		t.Fatalf("hot VACUUM INTO backup failed: res=%+v err=%v", snapRes, snapErr)
	}
	if loadErrs.Load() != 0 {
		t.Fatalf("SQLITE_BUSY occurred during hot VACUUM INTO load: %d", loadErrs.Load())
	}
	if _, err := os.Stat(snapPath + "-wal"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("VACUUM INTO snapshot must be a single self-contained file without -wal, stat err=%v", err)
	}
	snapDB := openControlDBReadOnly(t, snapPath)
	var qc string
	var facCount int
	qcErr := snapDB.QueryRow("PRAGMA quick_check;").Scan(&qc)
	fcErr := snapDB.QueryRow("SELECT COUNT(*) FROM factories WHERE id = 'fac-ops'").Scan(&facCount)
	_ = snapDB.Close()
	if qcErr != nil || fcErr != nil || !strings.EqualFold(qc, "ok") || facCount != 1 {
		t.Fatalf("snapshot verification failed: quick_check=%q(%v) facCount=%d(%v)", qc, qcErr, facCount, fcErr)
	}

	for _, uncPath := range []string{
		`\\fileserver\share\neowarp-factory`,
		`\\wsl.localhost\Ubuntu-24.04\tmp\neowarp-factory`,
	} {
		uncHostDir := t.TempDir()
		writeFactoryManifestForBin(t, uncHostDir, binPath)
		uh := factoryhost.NewHost(factoryhost.HostOptions{
			DataDir:         uncPath,
			StartupTimeout:  5 * time.Second,
			CallTimeout:     5 * time.Second,
			ShutdownTimeout: 2 * time.Second,
		})
		if _, err := uh.LoadManifests(uncHostDir); err != nil {
			t.Fatalf("LoadManifests for UNC test: %v", err)
		}
		err := uh.Configure(ctx, "factory", factoryv1.ConfigureParams{
			Enabled: true,
			DataDir: uncPath,
		})
		_ = uh.Drain(ctx)
		if err == nil {
			t.Fatalf("UNC data_dir %q must be hard-rejected", uncPath)
		}
		if !strings.Contains(strings.ToLower(err.Error()), "network") &&
			!strings.Contains(strings.ToLower(err.Error()), "remote") {
			t.Fatalf("expected network/remote filesystem rejection error for %q, got: %v", uncPath, err)
		}
	}
}

func TestFactoryRegisterRootDirStarterTemplatesAndArchiveLifecycle(t *testing.T) {
	t.Parallel()
	binPath := ensureSharedPluginBinary(t)
	dataDir := t.TempDir()
	writeFactoryManifestForBin(t, dataDir, binPath)

	h := factoryhost.NewHost(factoryhost.HostOptions{
		DataDir:         dataDir,
		StartupTimeout:  10 * time.Second,
		CallTimeout:     10 * time.Second,
		ShutdownTimeout: 3 * time.Second,
	})
	if _, err := h.LoadManifests(dataDir); err != nil {
		t.Fatalf("LoadManifests: %v", err)
	}
	ctx := context.Background()
	if err := h.Configure(ctx, "factory", factoryv1.ConfigureParams{
		Enabled:      true,
		DataDir:      dataDir,
		SafetyPreset: factoryv1.SafetyBalanced,
	}); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	defer func() { _ = h.Drain(context.Background()) }()

	type regRes struct {
		FactoryID               string          `json:"factory_id"`
		Name                    string          `json:"name"`
		RootDir                 string          `json:"root_dir"`
		IssuePrefix             string          `json:"issue_prefix"`
		LatestBlueprintSnapshot json.RawMessage `json:"latest_blueprint_snapshot_json"`
	}
	type compRes struct {
		OK                    bool            `json:"ok"`
		Stages                []string        `json:"stages"`
		BlueprintSnapshotJSON json.RawMessage `json:"blueprint_snapshot_json"`
	}

	var firstID string
	for idx, tpl := range []string{factoryui.StarterTemplateStandard, factoryui.StarterTemplateQuickFix} {
		repoDir := t.TempDir()
		if created, err := factoryui.WriteStarterFactoryFiles(repoDir, "Demo App", tpl); err != nil || !created {
			t.Fatalf("WriteStarterFactoryFiles(%s): created=%v err=%v", tpl, created, err)
		}
		var reg regRes
		if err := h.Call(ctx, "factory", factoryv1.MethodFactoryRegister, map[string]any{
			"name":     "Demo App",
			"root_dir": repoDir,
		}, &reg); err != nil {
			t.Fatalf("factory.register(%s): %v", tpl, err)
		}
		if reg.RootDir != repoDir || reg.IssuePrefix == "" {
			t.Fatalf("expected persisted root_dir and auto issue_prefix, got %+v", reg)
		}
		if idx == 0 {
			firstID = reg.FactoryID
		}

		var compiled compRes
		if err := h.Call(ctx, "factory", factoryv1.MethodFactoryCompile, map[string]any{
			"factory_id": reg.FactoryID,
			"root_dir":   repoDir,
		}, &compiled); err != nil {
			t.Fatalf("factory.compile starter template %s failed: %v", tpl, err)
		}
		if !compiled.OK || len(compiled.Stages) < 2 || len(compiled.BlueprintSnapshotJSON) == 0 {
			t.Fatalf("expected compiled starter stages and snapshot for %s, got %+v", tpl, compiled)
		}

		var fetched regRes
		if err := h.Call(ctx, "factory", factoryv1.MethodFactoryGet, map[string]any{
			"factory_id": reg.FactoryID,
		}, &fetched); err != nil {
			t.Fatalf("factory.get(%s): %v", tpl, err)
		}
		if fetched.RootDir != repoDir || len(fetched.LatestBlueprintSnapshot) == 0 {
			t.Fatalf("factory.get missing root_dir or preview snapshot: %+v", fetched)
		}
	}

	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryDelete, map[string]any{
		"factory_id": firstID,
	}, nil); err != nil {
		t.Fatalf("factory.delete: %v", err)
	}
	var listed struct {
		Factories []regRes `json:"factories"`
	}
	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryList, map[string]any{}, &listed); err != nil {
		t.Fatalf("factory.list: %v", err)
	}
	if len(listed.Factories) != 1 || listed.Factories[0].FactoryID == firstID {
		t.Fatalf("expected archived factory hidden from default list, got %+v", listed.Factories)
	}
}
