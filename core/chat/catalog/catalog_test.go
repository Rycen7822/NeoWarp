package catalog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Rycen7822/NeoWarp/platform/store/migrations"
)

func openCatalogTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "catalog.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	for _, p := range []string{"PRAGMA journal_mode=WAL;", "PRAGMA synchronous=OFF;", "PRAGMA foreign_keys=ON;"} {
		if _, err := db.Exec(p); err != nil {
			t.Fatalf("exec %q: %v", p, err)
		}
	}
	if _, err := migrations.Apply(db); err != nil {
		t.Fatalf("migrations.Apply: %v", err)
	}
	return db
}

func TestComputeInputStampWrappersConfigAndEnv(t *testing.T) {
	root := t.TempDir()
	binDir := filepath.Join(root, "node_modules", ".bin")
	distDir := filepath.Join(root, "node_modules", "demo", "dist")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir binDir: %v", err)
	}
	if err := os.MkdirAll(distDir, 0o755); err != nil {
		t.Fatalf("mkdir distDir: %v", err)
	}
	cliJS := filepath.Join(distDir, "cli.js")
	pkgJSON := filepath.Join(root, "node_modules", "demo", "package.json")
	shimCmd := filepath.Join(binDir, "demo.cmd")
	cfgFile := filepath.Join(root, "config.toml")
	if err := os.WriteFile(cliJS, []byte("console.log('v1')"), 0o600); err != nil {
		t.Fatalf("write cliJS: %v", err)
	}
	if err := os.WriteFile(pkgJSON, []byte(`{"version":"1.0.0"}`), 0o600); err != nil {
		t.Fatalf("write pkgJSON: %v", err)
	}
	if err := os.WriteFile(shimCmd, []byte(`@echo off`+"\r\n"+`"%dp0%\..\demo\dist\cli.js" %*`), 0o600); err != nil {
		t.Fatalf("write shimCmd: %v", err)
	}
	if err := os.WriteFile(cfgFile, []byte("model = \"a\"\n"), 0o600); err != nil {
		t.Fatalf("write cfgFile: %v", err)
	}

	spec := InputStampSpec{
		ExecutablePath: shimCmd,
		ConfigPaths:    []string{cfgFile},
		Env:            []string{"UNRELATED_VAR=1", "OPENAI_API_KEY=secret-1"},
	}
	s1, err := ComputeInputStamp(spec)
	if err != nil || s1 == "" || strings.Contains(s1, "secret-1") {
		t.Fatalf("ComputeInputStamp(1) = (%q, %v)", s1, err)
	}

	specUnrelated := spec
	specUnrelated.Env = []string{"UNRELATED_VAR=2", "OPENAI_API_KEY=secret-1"}
	s2, err := ComputeInputStamp(specUnrelated)
	if err != nil || s2 != s1 {
		t.Fatalf("unrelated env changed stamp: %q vs %q", s2, s1)
	}

	if err := os.WriteFile(pkgJSON, []byte(`{"version":"1.0.1"}`), 0o600); err != nil {
		t.Fatalf("update pkgJSON: %v", err)
	}
	s3, err := ComputeInputStamp(spec)
	if err != nil || s3 == s1 {
		t.Fatalf("expected package.json bump through .cmd shim to invalidate stamp")
	}

	specAuth := spec
	specAuth.Env = []string{"OPENAI_API_KEY=secret-2"}
	s4, err := ComputeInputStamp(specAuth)
	if err != nil || s4 == s3 {
		t.Fatalf("expected auth env change to invalidate stamp")
	}

	jsBin := filepath.Join(root, "node_modules", "demo", "bin.js")
	if err := os.WriteFile(jsBin, []byte("#!/usr/bin/env node\nrequire('./dist/cli.js')\n"), 0o600); err != nil {
		t.Fatalf("write jsBin: %v", err)
	}
	shebang1, err := ComputeInputStamp(InputStampSpec{ExecutablePath: jsBin})
	if err != nil {
		t.Fatalf("ComputeInputStamp(shebang1): %v", err)
	}
	if err := os.WriteFile(cliJS, []byte("console.log('v2')"), 0o600); err != nil {
		t.Fatalf("update cliJS: %v", err)
	}
	shebang2, err := ComputeInputStamp(InputStampSpec{ExecutablePath: jsBin})
	if err != nil || shebang2 == shebang1 {
		t.Fatalf("expected #!/usr/bin/env node JS stub to track require('./dist/cli.js') target")
	}
}

func TestAdmissionPerAccountAndGlobalYield(t *testing.T) {
	ctx := context.Background()
	adm := NewAdmission(AdmissionOptions{
		AccountSlots: 2,
		GlobalSlots:  2,
		YieldAfter:   40 * time.Millisecond,
	})

	rel1, err := adm.Acquire(ctx, "acct-a")
	if err != nil {
		t.Fatalf("Acquire(1): %v", err)
	}
	defer rel1()
	rel2, err := adm.Acquire(ctx, "acct-a")
	if err != nil {
		t.Fatalf("Acquire(2): %v", err)
	}
	defer rel2()

	shortCtx, cancel := context.WithTimeout(ctx, 25*time.Millisecond)
	defer cancel()
	if _, err := adm.Acquire(shortCtx, "acct-a"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected 3rd slot for acct-a blocked, got %v", err)
	}

	otherCtx, cancelOther := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancelOther()
	relB, err := adm.Acquire(otherCtx, "acct-b")
	if err != nil {
		t.Fatalf("expected acct-b to acquire after stalled acct-a yields global slot: %v", err)
	}
	relB()
}

func TestServiceExpiryBackoffOfflineGuardLiveMergeAndLRU(t *testing.T) {
	ctx := context.Background()
	db := openCatalogTestDB(t)
	now := time.Date(2026, 12, 18, 6, 0, 0, 0, time.UTC)
	svc, err := NewService(ServiceOptions{
		DB:             db,
		Now:            func() time.Time { return now },
		PersistenceTTL: DefaultPersistenceTTL,
		MaxPersisted:   3,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	codexScope := Scope{ScopeKey: "codex:default", AccountKey: "codex", AgentKind: "codex", InputStamp: "st-1"}
	probeCalls := 0
	probe := ProbeFunc(func(_ context.Context, _ Scope) (ProbeResult, error) {
		probeCalls++
		return ProbeResult{
			Models:       []ModelInfo{{ID: "gpt-5", Efforts: []string{"low", "high"}, SupportsFast: true}},
			DefaultModel: "gpt-5",
		}, nil
	})
	e1, err := svc.GetOrProbe(ctx, codexScope, probe)
	if err != nil || e1.Status != StatusReady || probeCalls != 1 {
		t.Fatalf("GetOrProbe(1) = (%+v, %v) calls=%d", e1, err, probeCalls)
	}
	if _, err := svc.GetOrProbe(ctx, codexScope, probe); err != nil || probeCalls != 1 {
		t.Fatalf("expected cache hit within 15m, calls=%d err=%v", probeCalls, err)
	}

	now = now.Add(ExpiringListingTTL + time.Second)
	offlineProbe := ProbeFunc(func(_ context.Context, _ Scope) (ProbeResult, error) {
		probeCalls++
		return ProbeResult{
			Models:          []ModelInfo{{ID: "fallback-only"}},
			OfflineFallback: true,
		}, nil
	})
	e2, err := svc.GetOrProbe(ctx, codexScope, offlineProbe)
	if err != nil || probeCalls != 2 || len(e2.Models) != 1 || e2.Models[0].ID != "gpt-5" {
		t.Fatalf("expected offlineFallback to preserve verified gpt-5 catalog, got (%+v, %v) calls=%d", e2, err, probeCalls)
	}

	claudeScope := Scope{ScopeKey: "claude:default", AccountKey: "claude", AgentKind: "claude", InputStamp: "st-c"}
	claudeCalls := 0
	claudeProbe := ProbeFunc(func(_ context.Context, _ Scope) (ProbeResult, error) {
		claudeCalls++
		return ProbeResult{Models: []ModelInfo{{ID: "claude-sonnet"}}}, nil
	})
	if _, err := svc.GetOrProbe(ctx, claudeScope, claudeProbe); err != nil {
		t.Fatalf("claude probe: %v", err)
	}
	now = now.Add(20 * time.Minute)
	if _, err := svc.GetOrProbe(ctx, claudeScope, claudeProbe); err != nil || claudeCalls != 1 {
		t.Fatalf("claude should not expire at 15m clock, calls=%d err=%v", claudeCalls, err)
	}

	failScope := Scope{ScopeKey: "pi:fail", AccountKey: "pi", AgentKind: "pi", InputStamp: "st-p"}
	failCalls := 0
	failProbe := ProbeFunc(func(_ context.Context, _ Scope) (ProbeResult, error) {
		failCalls++
		return ProbeResult{}, errors.New("boom")
	})
	f1, err := svc.GetOrProbe(ctx, failScope, failProbe)
	if err != nil || f1.Status != StatusError || f1.RetryAfter.Sub(now) != MinFailureBackoff {
		t.Fatalf("first failure backoff = (%+v, %v)", f1, err)
	}
	now = now.Add(MinFailureBackoff + time.Second)
	f2, err := svc.GetOrProbe(ctx, failScope, failProbe)
	if err != nil || f2.RetryAfter.Sub(now) != 2*MinFailureBackoff || failCalls != 2 {
		t.Fatalf("second failure exponential backoff = (%+v, %v) calls=%d", f2, err, failCalls)
	}

	unavailScope := Scope{ScopeKey: "agy:unavail", AccountKey: "agy", AgentKind: "antigravity", InputStamp: "st-a"}
	if _, err := svc.GetOrProbe(ctx, unavailScope, ProbeFunc(func(_ context.Context, _ Scope) (ProbeResult, error) {
		return ProbeResult{UnavailableReason: "not_signed_in"}, nil
	})); err != nil {
		t.Fatalf("unavailable probe: %v", err)
	}
	merged, err := svc.MergeLiveModels(ctx, unavailScope, []ModelInfo{{ID: "gemini-pro"}})
	if err != nil || merged.Status != StatusUnavailable || len(merged.Models) != 0 {
		t.Fatalf("live merge must not overwrite probe-confirmed unavailable, got (%+v, %v)", merged, err)
	}

	emptyLiveScope := Scope{ScopeKey: "codex:empty-live", AccountKey: "codex", AgentKind: "codex", InputStamp: "st-e"}
	if _, err := svc.MergeLiveModels(ctx, emptyLiveScope, nil); err != nil {
		t.Fatalf("MergeLiveModels(empty): %v", err)
	}
	emptyProbeCalled := 0
	if _, err := svc.GetOrProbe(ctx, emptyLiveScope, ProbeFunc(func(_ context.Context, _ Scope) (ProbeResult, error) {
		emptyProbeCalled++
		return ProbeResult{Models: []ModelInfo{{ID: "real-model"}}}, nil
	})); err != nil || emptyProbeCalled != 1 {
		t.Fatalf("empty live merge must not suppress probe, calls=%d err=%v", emptyProbeCalled, err)
	}

	var rowCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM chat_model_catalog`).Scan(&rowCount); err != nil {
		t.Fatalf("count catalog rows: %v", err)
	}
	if rowCount != 3 {
		t.Fatalf("LRU eviction row count = %d, want maxPersisted=3", rowCount)
	}

	agyRichScope := Scope{ScopeKey: "agy:rich", AccountKey: "agy", AgentKind: "antigravity", InputStamp: "st-r"}
	_, err = svc.GetOrProbe(ctx, agyRichScope, ProbeFunc(func(_ context.Context, _ Scope) (ProbeResult, error) {
		return ProbeResult{Models: []ModelInfo{{ID: "m1"}, {ID: "m2"}}}, nil
	}))
	if err != nil {
		t.Fatalf("agy rich probe: %v", err)
	}
	agyRichScope.InputStamp = "st-r2"
	kept, err := svc.GetOrProbe(ctx, agyRichScope, ProbeFunc(func(_ context.Context, _ Scope) (ProbeResult, error) {
		return ProbeResult{Models: []ModelInfo{{ID: "m1"}}}, nil
	}))
	if err != nil || len(kept.Models) != 2 {
		t.Fatalf("expected antigravity to preserve richer listing, got (%+v, %v)", kept, err)
	}

	for i := 0; i < 4; i++ {
		now = now.Add(time.Second)
		sc := Scope{ScopeKey: fmt.Sprintf("lru:%d", i), AccountKey: "x", AgentKind: "claude", InputStamp: "s"}
		if _, err := svc.GetOrProbe(ctx, sc, ProbeFunc(func(_ context.Context, _ Scope) (ProbeResult, error) {
			return ProbeResult{Models: []ModelInfo{{ID: "x"}}}, nil
		})); err != nil {
			t.Fatalf("lru probe %d: %v", i, err)
		}
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM chat_model_catalog`).Scan(&rowCount); err != nil || rowCount != 3 {
		t.Fatalf("final LRU count = (%d, %v), want 3", rowCount, err)
	}
}

func TestServiceConcurrentGetOrProbeSingleFlightAndStaleOverwrite(t *testing.T) {
	ctx := context.Background()
	db := openCatalogTestDB(t)
	baseNow := time.Date(2026, 12, 18, 8, 0, 0, 0, time.UTC)
	svc, err := NewService(ServiceOptions{
		DB:             db,
		Now:            func() time.Time { return baseNow },
		PersistenceTTL: DefaultPersistenceTTL,
		MaxPersisted:   16,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	var calls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	sfScope := Scope{ScopeKey: "codex:sf", AccountKey: "acct-sf", AgentKind: "codex", InputStamp: "st-1"}
	sfProbe := ProbeFunc(func(_ context.Context, _ Scope) (ProbeResult, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-release
		return ProbeResult{Models: []ModelInfo{{ID: "gpt-sf"}}}, nil
	})

	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ent, gErr := svc.GetOrProbe(ctx, sfScope, sfProbe)
			if gErr != nil || ent.Status != StatusReady || len(ent.Models) != 1 || ent.Models[0].ID != "gpt-sf" {
				errs <- fmt.Errorf("unexpected singleflight result: ent=%+v err=%v", ent, gErr)
			}
		}()
	}
	<-started
	time.Sleep(30 * time.Millisecond)
	close(release)
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatal(e)
	}
	if calls.Load() != 1 {
		t.Fatalf("single-flight expected 1 probe call, got %d", calls.Load())
	}

	oldStarted := make(chan struct{})
	oldRelease := make(chan struct{})
	oldDone := make(chan Entry, 1)
	oldErr := make(chan error, 1)
	oldScope := Scope{ScopeKey: "claude:race", AccountKey: "acct-race", AgentKind: "claude", InputStamp: "st-old"}
	go func() {
		ent, gErr := svc.GetOrProbe(ctx, oldScope, ProbeFunc(func(_ context.Context, _ Scope) (ProbeResult, error) {
			close(oldStarted)
			<-oldRelease
			return ProbeResult{}, errors.New("stale probe failed")
		}))
		oldDone <- ent
		oldErr <- gErr
	}()
	<-oldStarted

	newScope := Scope{ScopeKey: "claude:race", AccountKey: "acct-race", AgentKind: "claude", InputStamp: "st-new"}
	newEnt, err := svc.GetOrProbe(ctx, newScope, ProbeFunc(func(_ context.Context, _ Scope) (ProbeResult, error) {
		return ProbeResult{Models: []ModelInfo{{ID: "claude-fresh"}}}, nil
	}))
	if err != nil || newEnt.Status != StatusReady || newEnt.InputStamp != "st-new" {
		t.Fatalf("newer probe failed: (%+v, %v)", newEnt, err)
	}
	close(oldRelease)
	<-oldDone
	if gErr := <-oldErr; gErr != nil {
		t.Fatalf("old probe unexpected error: %v", gErr)
	}

	checkEnt, err := svc.GetOrProbe(ctx, newScope, nil)
	if err != nil || checkEnt.Status != StatusReady || checkEnt.InputStamp != "st-new" ||
		len(checkEnt.Models) != 1 || checkEnt.Models[0].ID != "claude-fresh" {
		t.Fatalf("stale failed probe overwrote newer InputStamp/StatusReady: %+v err=%v", checkEnt, err)
	}

	liveStarted := make(chan struct{})
	liveRelease := make(chan struct{})
	liveDone := make(chan error, 1)
	liveScope := Scope{ScopeKey: "pi:live-race", AccountKey: "acct-live", AgentKind: "pi", InputStamp: "st-live"}
	go func() {
		_, gErr := svc.GetOrProbe(ctx, liveScope, ProbeFunc(func(_ context.Context, _ Scope) (ProbeResult, error) {
			close(liveStarted)
			<-liveRelease
			return ProbeResult{}, errors.New("transient failure")
		}))
		liveDone <- gErr
	}()
	<-liveStarted

	merged, err := svc.MergeLiveModels(ctx, liveScope, []ModelInfo{{ID: "pi-live-model"}})
	if err != nil || merged.Status != StatusReady {
		t.Fatalf("MergeLiveModels failed: (%+v, %v)", merged, err)
	}
	close(liveRelease)
	if gErr := <-liveDone; gErr != nil {
		t.Fatalf("live race probe err: %v", gErr)
	}
	afterLive, err := svc.GetOrProbe(ctx, liveScope, nil)
	if err != nil || afterLive.Status != StatusReady || len(afterLive.Models) != 1 || afterLive.Models[0].ID != "pi-live-model" {
		t.Fatalf("failed concurrent probe overwrote freshly persisted StatusReady: %+v err=%v", afterLive, err)
	}
}

func TestServiceAuditRegressionsUnavailableCancelMergeSupersedeAndLoad(t *testing.T) {
	ctx := context.Background()
	db := openCatalogTestDB(t)
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	svc, err := NewService(ServiceOptions{
		DB:             db,
		Now:            nowFn,
		PersistenceTTL: DefaultPersistenceTTL,
		MaxPersisted:   2,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	unavailScope := Scope{ScopeKey: "claude:unavail", AccountKey: "a1", AgentKind: "claude", InputStamp: "stA"}
	if _, err := svc.GetOrProbe(ctx, unavailScope, ProbeFunc(func(_ context.Context, _ Scope) (ProbeResult, error) {
		return ProbeResult{}, errors.New("boom")
	})); err != nil {
		t.Fatalf("seed transient failure: %v", err)
	}
	advance(MinFailureBackoff + time.Second)
	uEnt, err := svc.GetOrProbe(ctx, unavailScope, ProbeFunc(func(_ context.Context, _ Scope) (ProbeResult, error) {
		return ProbeResult{UnavailableReason: "signedOut"}, ErrProbeUnavailable
	}))
	if err != nil || uEnt.Status != StatusUnavailable || uEnt.UnavailableReason != "signedOut" {
		t.Fatalf("ErrProbeUnavailable must preserve UnavailableReason=signedOut, got (%+v, %v)", uEnt, err)
	}
	advance(MinFailureBackoff + time.Second)
	afterReset, err := svc.GetOrProbe(ctx, unavailScope, ProbeFunc(func(_ context.Context, _ Scope) (ProbeResult, error) {
		return ProbeResult{}, errors.New("boom-again")
	}))
	if err != nil || afterReset.RetryAfter.Sub(nowFn()) != MinFailureBackoff {
		t.Fatalf("ErrProbeUnavailable must reset failureStreak, got backoff=%v err=%v", afterReset.RetryAfter.Sub(nowFn()), err)
	}

	leaderCtx, leaderCancel := context.WithCancel(ctx)
	entered := make(chan struct{})
	release := make(chan struct{})
	cancelScope := Scope{ScopeKey: "codex:cancel", AccountKey: "a2", AgentKind: "codex", InputStamp: "stA"}
	leaderDone := make(chan error, 1)
	go func() {
		_, lErr := svc.GetOrProbe(leaderCtx, cancelScope, ProbeFunc(func(_ context.Context, _ Scope) (ProbeResult, error) {
			close(entered)
			<-release
			leaderCancel()
			return ProbeResult{Models: []ModelInfo{{ID: "m-ok"}}}, nil
		}))
		leaderDone <- lErr
	}()
	<-entered
	followerCh := make(chan error, 1)
	go func() {
		ent, fErr := svc.GetOrProbe(ctx, cancelScope, ProbeFunc(func(_ context.Context, _ Scope) (ProbeResult, error) {
			return ProbeResult{Models: []ModelInfo{{ID: "m-ok"}}}, nil
		}))
		if fErr == nil && ent.Status != StatusReady {
			fErr = fmt.Errorf("unexpected follower status %s", ent.Status)
		}
		followerCh <- fErr
	}()
	time.Sleep(15 * time.Millisecond)
	close(release)
	<-leaderDone
	if fErr := <-followerCh; fErr != nil {
		t.Fatalf("uncanceled follower failed after leader cancel before persist: %v", fErr)
	}

	raceScope := Scope{ScopeKey: "codex:live-unavail", AccountKey: "a3", AgentKind: "codex", InputStamp: "stA"}
	uEntered := make(chan struct{})
	uRelease := make(chan struct{})
	uResCh := make(chan Entry, 1)
	go func() {
		ent, _ := svc.GetOrProbe(ctx, raceScope, ProbeFunc(func(_ context.Context, _ Scope) (ProbeResult, error) {
			close(uEntered)
			<-uRelease
			return ProbeResult{UnavailableReason: "signedOut"}, nil
		}))
		uResCh <- ent
	}()
	<-uEntered
	if _, err := svc.MergeLiveModels(ctx, raceScope, []ModelInfo{{ID: "live-m"}}); err != nil {
		t.Fatalf("MergeLiveModels during unavailable probe: %v", err)
	}
	close(uRelease)
	if got := <-uResCh; got.Status != StatusUnavailable {
		t.Fatalf("concurrent MergeLiveModels clobbered probe-confirmed StatusUnavailable: %+v", got)
	}

	stampScope := Scope{ScopeKey: "codex:stamp", AccountKey: "a4", AgentKind: "codex", InputStamp: "stA"}
	if _, err := svc.GetOrProbe(ctx, stampScope, ProbeFunc(func(_ context.Context, _ Scope) (ProbeResult, error) {
		return ProbeResult{Models: []ModelInfo{{ID: "m1"}, {ID: "m2"}}}, nil
	})); err != nil {
		t.Fatalf("seed stA: %v", err)
	}
	stampScopeB := stampScope
	stampScopeB.InputStamp = "stB"
	mergedB, err := svc.MergeLiveModels(ctx, stampScopeB, []ModelInfo{{ID: "live-b"}})
	if err != nil {
		t.Fatalf("MergeLiveModels stB: %v", err)
	}
	for _, m := range mergedB.Models {
		if m.ID == "m1" || m.ID == "m2" {
			t.Fatalf("MergeLiveModels carried stale stA models into stB: %+v", mergedB)
		}
	}

	supScope := Scope{ScopeKey: "codex:sup", AccountKey: "a5", AgentKind: "codex", InputStamp: "stA"}
	if _, err := svc.GetOrProbe(ctx, supScope, ProbeFunc(func(_ context.Context, _ Scope) (ProbeResult, error) {
		return ProbeResult{}, errors.New("old-err")
	})); err != nil {
		t.Fatalf("seed sup err: %v", err)
	}
	advance(MinFailureBackoff + time.Second)
	f1In, f1Rel := make(chan struct{}), make(chan struct{})
	f2In, f2Rel := make(chan struct{}), make(chan struct{})
	f1Res := make(chan Entry, 1)
	go func() {
		ent, _ := svc.GetOrProbe(ctx, supScope, ProbeFunc(func(_ context.Context, _ Scope) (ProbeResult, error) {
			close(f1In)
			<-f1Rel
			return ProbeResult{Models: []ModelInfo{{ID: "m-stA"}}}, nil
		}))
		f1Res <- ent
	}()
	<-f1In
	supScopeB := supScope
	supScopeB.InputStamp = "stB"
	f2Done := make(chan error, 1)
	go func() {
		_, f2Err := svc.GetOrProbe(ctx, supScopeB, ProbeFunc(func(_ context.Context, _ Scope) (ProbeResult, error) {
			close(f2In)
			<-f2Rel
			return ProbeResult{Models: []ModelInfo{{ID: "m-stB"}}}, nil
		}))
		f2Done <- f2Err
	}()
	<-f2In
	close(f1Rel)
	gotSup := <-f1Res
	close(f2Rel)
	if f2Err := <-f2Done; f2Err != nil {
		t.Fatalf("f2 probe err: %v", f2Err)
	}
	if gotSup.Status == StatusError {
		t.Fatalf("superseded successful probe returned stale StatusError: %+v", gotSup)
	}

	svc.mu.Lock()
	memCount := len(svc.entries)
	svc.mu.Unlock()
	if memCount > svc.maxPersisted {
		t.Fatalf("in-memory catalog entries=%d exceeded maxPersisted=%d", memCount, svc.maxPersisted)
	}
}

func TestServiceLocalAndWSLScopeKeyIsolation(t *testing.T) {
	ctx := context.Background()
	db := openCatalogTestDB(t)
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	svc, err := NewService(ServiceOptions{
		DB:             db,
		Now:            func() time.Time { return now },
		PersistenceTTL: DefaultPersistenceTTL,
		MaxPersisted:   16,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	if got := CanonicalScopeKey("codex:default", ""); got != "codex:default" {
		t.Fatalf("local CanonicalScopeKey = %q", got)
	}
	if got := CanonicalScopeKey("codex:default", "Ubuntu-24.04"); got != "wsl:Ubuntu-24.04::codex:default" {
		t.Fatalf("wsl CanonicalScopeKey = %q", got)
	}
	if got := CanonicalScopeKey("wsl:Ubuntu-24.04::codex:default", "Ubuntu-24.04"); got != "wsl:Ubuntu-24.04::codex:default" {
		t.Fatalf("idempotent CanonicalScopeKey = %q", got)
	}

	localScope := Scope{ScopeKey: "codex:default", AccountKey: "acct-1", AgentKind: "codex", InputStamp: "st-1"}
	ubuntuScope := Scope{
		ScopeKey:   "codex:default",
		AccountKey: "acct-1",
		AgentKind:  "codex",
		WSLDistro:  "Ubuntu-24.04",
		InputStamp: "st-1",
	}
	debianScope := Scope{
		ScopeKey:   "codex:default",
		AccountKey: "acct-1",
		AgentKind:  "codex",
		WSLDistro:  "Debian",
		InputStamp: "st-1",
	}

	var seenScopes []Scope
	probe := ProbeFunc(func(_ context.Context, sc Scope) (ProbeResult, error) {
		seenScopes = append(seenScopes, sc)
		switch sc.WSLDistro {
		case "":
			return ProbeResult{Models: []ModelInfo{{ID: "local-gpt"}}, DefaultModel: "local-gpt"}, nil
		case "Ubuntu-24.04":
			return ProbeResult{Models: []ModelInfo{{ID: "ubuntu-gpt"}}, DefaultModel: "ubuntu-gpt"}, nil
		case "Debian":
			return ProbeResult{UnavailableReason: "not_installed"}, ErrProbeUnavailable
		default:
			return ProbeResult{}, fmt.Errorf("unexpected distro %q", sc.WSLDistro)
		}
	})

	localEnt, err := svc.GetOrProbe(ctx, localScope, probe)
	if err != nil || localEnt.Status != StatusReady || localEnt.ScopeKey != "codex:default" ||
		len(localEnt.Models) != 1 || localEnt.Models[0].ID != "local-gpt" {
		t.Fatalf("local GetOrProbe = (%+v, %v)", localEnt, err)
	}
	ubuntuEnt, err := svc.GetOrProbe(ctx, ubuntuScope, probe)
	if err != nil || ubuntuEnt.Status != StatusReady || ubuntuEnt.ScopeKey != "wsl:Ubuntu-24.04::codex:default" ||
		len(ubuntuEnt.Models) != 1 || ubuntuEnt.Models[0].ID != "ubuntu-gpt" {
		t.Fatalf("ubuntu GetOrProbe = (%+v, %v)", ubuntuEnt, err)
	}
	debianEnt, err := svc.GetOrProbe(ctx, debianScope, probe)
	if err != nil || debianEnt.Status != StatusUnavailable || debianEnt.ScopeKey != "wsl:Debian::codex:default" ||
		debianEnt.UnavailableReason != "not_installed" {
		t.Fatalf("debian GetOrProbe = (%+v, %v)", debianEnt, err)
	}
	if len(seenScopes) != 3 {
		t.Fatalf("expected 3 isolated probes, got %d", len(seenScopes))
	}
	for _, sc := range seenScopes {
		if sc.AccountKey != "acct-1" {
			t.Fatalf("probe AccountKey mutated: got %q, want acct-1", sc.AccountKey)
		}
	}

	if got, err := svc.GetOrProbe(ctx, localScope, probe); err != nil || got.Models[0].ID != "local-gpt" {
		t.Fatalf("local cached hit mismatch: (%+v, %v)", got, err)
	}
	if got, err := svc.GetOrProbe(ctx, ubuntuScope, probe); err != nil || got.Models[0].ID != "ubuntu-gpt" {
		t.Fatalf("ubuntu cached hit mismatch: (%+v, %v)", got, err)
	}
	if got, err := svc.GetOrProbe(ctx, debianScope, probe); err != nil || got.Status != StatusUnavailable {
		t.Fatalf("debian cached hit mismatch: (%+v, %v)", got, err)
	}
	if len(seenScopes) != 3 {
		t.Fatalf("expected cache hits with no extra probes, got %d", len(seenScopes))
	}

	if _, err := svc.MergeLiveModels(ctx, ubuntuScope, []ModelInfo{{ID: "ubuntu-live"}}); err != nil {
		t.Fatalf("MergeLiveModels ubuntu: %v", err)
	}
	afterLocal, err := svc.GetOrProbe(ctx, localScope, nil)
	if err != nil || len(afterLocal.Models) != 1 || afterLocal.Models[0].ID != "local-gpt" {
		t.Fatalf("WSL MergeLiveModels leaked into local cache: %+v err=%v", afterLocal, err)
	}
	afterUbuntu, err := svc.GetOrProbe(ctx, ubuntuScope, nil)
	if err != nil || len(afterUbuntu.Models) != 2 {
		t.Fatalf("expected ubuntu live merge to keep 2 models, got %+v err=%v", afterUbuntu, err)
	}

	var rowCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM chat_model_catalog`).Scan(&rowCount); err != nil || rowCount != 3 {
		t.Fatalf("chat_model_catalog rowCount = (%d, %v), want 3", rowCount, err)
	}
}

func TestForceRefreshPreservesInputStampAndAgyCanonicalization(t *testing.T) {
	ctx := context.Background()
	db := openCatalogTestDB(t)
	now := time.Date(2026, 4, 15, 14, 0, 0, 0, time.UTC)
	svc, err := NewService(ServiceOptions{DB: db, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	if !KeepsRicherListing("agy") || !KeepsRicherListing("antigravity") {
		t.Fatal("KeepsRicherListing must match both agy and antigravity")
	}
	if !ExpiresOnClock("agy") || !ExpiresOnClock("antigravity") ||
		ExpiringListingTTLFor("agy") != AntigravityExpiringListingTTL {
		t.Fatalf("agy must use %v clock TTL, got %v", AntigravityExpiringListingTTL, ExpiringListingTTLFor("agy"))
	}

	calls := 0
	probe := ProbeFunc(func(_ context.Context, _ Scope) (ProbeResult, error) {
		calls++
		if calls == 1 {
			return ProbeResult{Models: []ModelInfo{{ID: "m-v1"}, {ID: "m-v2"}}}, nil
		}
		return ProbeResult{Models: []ModelInfo{{ID: "m-v1"}}}, nil
	})

	baseScope := Scope{ScopeKey: "agy", AccountKey: "agy", AgentKind: "agy", InputStamp: ""}
	e1, err := svc.GetOrProbe(ctx, baseScope, probe)
	if err != nil || len(e1.Models) != 2 || calls != 1 {
		t.Fatalf("initial agy probe = (%+v, %v) calls=%d", e1, err, calls)
	}

	forcedScope := baseScope
	forcedScope.ForceRefresh = true
	e2, err := svc.GetOrProbe(ctx, forcedScope, probe)
	if err != nil || calls != 2 || e2.InputStamp != "" || len(e2.Models) != 2 {
		t.Fatalf("force refresh agy = (%+v, %v) calls=%d", e2, err, calls)
	}

	e3, err := svc.GetOrProbe(ctx, baseScope, probe)
	if err != nil || calls != 2 || e3.InputStamp != "" {
		t.Fatalf("subsequent non-force read must hit cache without stamp poisoning: (%+v, %v) calls=%d", e3, err, calls)
	}

	now = now.Add(ExpiringListingTTL + time.Second)
	if _, err := svc.GetOrProbe(ctx, baseScope, probe); err != nil || calls != 2 {
		t.Fatalf("agy must stay cached past 15m default TTL, calls=%d err=%v", calls, err)
	}

	now = now.Add(AntigravityExpiringListingTTL)
	if _, err := svc.GetOrProbe(ctx, baseScope, probe); err != nil || calls != 3 {
		t.Fatalf("agy must expire after 1h Antigravity clock TTL, calls=%d err=%v", calls, err)
	}

	if _, err := svc.MergeLiveModels(ctx, baseScope, []ModelInfo{{
		ID:            "gemini-4-neon",
		DisplayName:   "Gemini 4 Neon",
		Efforts:       []string{"low", "high", "xhigh"},
		ContextWindow: 512000,
	}}); err != nil {
		t.Fatalf("seed stale display name: %v", err)
	}
	if _, err := svc.MergeLiveModels(ctx, baseScope, []ModelInfo{{
		ID:          "gemini-4-neon",
		DisplayName: "Gemini Neon",
	}}); err != nil {
		t.Fatalf("merge renamed live model: %v", err)
	}
	svcReload, err := NewService(ServiceOptions{DB: db, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("NewService(reload): %v", err)
	}
	cached, ok, err := svcReload.GetCached(ctx, "agy", "")
	if err != nil || !ok {
		t.Fatalf("GetCached after reload = (%+v, %v, %v)", cached, ok, err)
	}
	var neon *ModelInfo
	for i := range cached.Models {
		if cached.Models[i].ID == "gemini-4-neon" {
			neon = &cached.Models[i]
			break
		}
	}
	if neon == nil || neon.DisplayName != "Gemini Neon" || len(neon.Efforts) != 3 || neon.ContextWindow != 512000 {
		t.Fatalf("MergeLiveModels must refresh DisplayName while preserving Efforts/ContextWindow: %+v", neon)
	}
}

func TestComputeInputStampTTLCacheAndInvalidation(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "tool.exe")
	cfg := filepath.Join(root, "cfg.json")
	if err := os.WriteFile(bin, []byte("binary-v1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg, []byte(`{"v":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-30 * time.Second)
	if err := os.Chtimes(bin, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(cfg, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	prevNow := stampNowFn
	stampNowFn = func() time.Time { return now }
	t.Cleanup(func() { stampNowFn = prevNow })

	spec := InputStampSpec{ExecutablePath: bin, ConfigPaths: []string{cfg}}
	s1, err := ComputeInputStamp(spec)
	if err != nil || s1 == "" {
		t.Fatalf("ComputeInputStamp(1) = (%q, %v)", s1, err)
	}

	now = now.Add(2 * time.Second)
	s2, err := ComputeInputStamp(spec)
	if err != nil || s2 != s1 {
		t.Fatalf("ComputeInputStamp(cached) = (%q, %v), want %q", s2, err, s1)
	}

	if err := os.WriteFile(cfg, []byte(`{"v":2,"extra":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s3, err := ComputeInputStamp(spec)
	if err != nil || s3 == s1 {
		t.Fatalf("modified config must invalidate TTL cache immediately: s1=%q s3=%q err=%v", s1, s3, err)
	}
}
