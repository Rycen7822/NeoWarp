package wsl

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/Rycen7822/NeoWarp/internal/runner"
	"github.com/Rycen7822/NeoWarp/internal/runner/mux"
	"github.com/Rycen7822/NeoWarp/protocol/runnerv1"
)

func encodeUTF16LE(s string, withBOM bool) []byte {
	u16 := utf16.Encode([]rune(s))
	out := make([]byte, 0, len(u16)*2+2)
	if withBOM {
		out = append(out, 0xFF, 0xFE)
	}
	for _, v := range u16 {
		out = binary.LittleEndian.AppendUint16(out, v)
	}
	return out
}

type fakeCmdRunner struct {
	mu      sync.Mutex
	calls   [][]string
	outputs map[string][]byte
	errs    map[string]error
}

func (f *fakeCmdRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	call := append([]string{name}, args...)
	f.calls = append(f.calls, call)
	key := strings.Join(args, " ")
	if err, ok := f.errs[key]; ok {
		return nil, err
	}
	return f.outputs[key], nil
}

func TestWSLProbeUTF16AndLocalizedFallback(t *testing.T) {
	verbose := "  NAME                   STATE           VERSION\r\n" +
		"* Ubuntu-22.04           Running         2\r\n" +
		"  Debian                 Stopped         2\r\n" +
		"  My Distro              Running         2\r\n"

	for _, tc := range []struct {
		name string
		raw  []byte
	}{
		{"utf16le_bom", encodeUTF16LE(verbose, true)},
		{"utf16le_nobom", encodeUTF16LE(verbose, false)},
		{"utf8", []byte(verbose)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeCmdRunner{outputs: map[string][]byte{"--list --verbose": tc.raw}}
			p := NewProbe("wsl.exe", fake)

			st, err := p.DistroState(context.Background(), "ubuntu-22.04")
			if err != nil || st != runner.DistroRunning {
				t.Fatalf("Ubuntu-22.04 = (%q, %v), want running", st, err)
			}
			st, err = p.DistroState(context.Background(), "Debian")
			if err != nil || st != runner.DistroStopped {
				t.Fatalf("Debian = (%q, %v), want stopped", st, err)
			}
			st, err = p.DistroState(context.Background(), "My Distro")
			if err != nil || st != runner.DistroRunning {
				t.Fatalf("My Distro = (%q, %v), want running", st, err)
			}
			st, err = p.DistroState(context.Background(), "Missing")
			if err != nil || st != runner.DistroUnknown {
				t.Fatalf("Missing = (%q, %v), want unknown", st, err)
			}
			// Never runs --shutdown or --terminate.
			for _, call := range fake.calls {
				joined := strings.Join(call, " ")
				if strings.Contains(joined, "shutdown") || strings.Contains(joined, "terminate") {
					t.Fatalf("forbidden WSL lifecycle flag in probe call: %v", call)
				}
			}
		})
	}

	// Localized Windows output fallback via --list --running --quiet and --list --quiet.
	localized := "  NAME      STATE   VERSION\r\n* Ubuntu    运行中  2\r\n  Debian    已停止  2\r\n"
	fakeLoc := &fakeCmdRunner{
		outputs: map[string][]byte{
			"--list --verbose":         encodeUTF16LE(localized, false),
			"--list --running --quiet": encodeUTF16LE("Ubuntu\r\n", false),
			"--list --quiet":           encodeUTF16LE("Ubuntu\r\nDebian\r\n", false),
		},
	}
	pLoc := NewProbe("wsl.exe", fakeLoc)
	if st, err := pLoc.DistroState(context.Background(), "Ubuntu"); err != nil || st != runner.DistroRunning {
		t.Fatalf("localized Ubuntu = (%q, %v), want running", st, err)
	}
	if st, err := pLoc.DistroState(context.Background(), "Debian"); err != nil || st != runner.DistroStopped {
		t.Fatalf("localized Debian = (%q, %v), want stopped", st, err)
	}
}

type fakeDeployExec struct {
	mu       sync.Mutex
	calls    [][]string
	staged   map[string][]byte
	homePath string
	failNext error
}

func (f *fakeDeployExec) ExecWithStdin(
	_ context.Context,
	name string,
	args []string,
	stdin io.Reader,
) ([]byte, []byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, append([]string{name}, args...))
	if f.failNext != nil {
		err := f.failNext
		f.failNext = nil
		return nil, []byte("simulated error"), err
	}
	if len(args) >= 7 && args[6] == "neowarp-check" {
		tag := args[7]
		if _, ok := f.staged[tag]; ok {
			return []byte(f.homePath + "/.cache/neowarp/bin/" + tag + "/neowarp-runner\n"), nil, nil
		}
		return nil, nil, errors.New("not staged")
	}
	if len(args) >= 7 && args[6] == "neowarp-deploy" {
		tag := args[7]
		data, err := io.ReadAll(stdin)
		if err != nil {
			return nil, nil, err
		}
		f.staged[tag] = data
		return []byte(f.homePath + "/.cache/neowarp/bin/" + tag + "/neowarp-runner\n"), nil, nil
	}
	if len(args) >= 7 && args[6] == "neowarp-cleanup" {
		keep := args[7:]
		var removed []string
		for tag := range f.staged {
			if !slices.Contains(keep, tag) {
				delete(f.staged, tag)
				removed = append(removed, tag)
			}
		}
		return []byte(strings.Join(removed, "\n") + "\n"), nil, nil
	}
	return nil, nil, errors.New("unexpected exec call")
}

func TestContentHashDeployerExt4AndCleanup(t *testing.T) {
	bin := []byte("#!/bin/sh\necho fake-static-linux-runner\n")
	sum := sha256.Sum256(bin)
	hexSum := hex.EncodeToString(sum[:])

	if _, err := NewDeployer(Artifact{Version: "1.0.0", Binary: bin, SHA256: "deadbeef"}, DeployOptions{}); !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("bad checksum err = %v, want ErrChecksumMismatch", err)
	}

	fake := &fakeDeployExec{
		staged:   map[string][]byte{"0.9.0-oldoldoldold": []byte("old")},
		homePath: "/home/dev",
	}
	dep, err := NewDeployer(Artifact{Version: "1.0.0", Binary: bin, SHA256: hexSum}, DeployOptions{
		Executor:    fake,
		AutoCleanup: true,
	})
	if err != nil {
		t.Fatalf("NewDeployer: %v", err)
	}
	wantTag := "1.0.0-" + hexSum[:12]
	if dep.Tag() != wantTag {
		t.Fatalf("Tag = %q, want %q", dep.Tag(), wantTag)
	}

	gotPath, err := dep.Deploy(context.Background(), "Ubuntu")
	if err != nil {
		t.Fatalf("Deploy: %v", err)
	}
	wantPath := "/home/dev/.cache/neowarp/bin/" + wantTag + "/neowarp-runner"
	if gotPath != wantPath {
		t.Fatalf("Deploy path = %q, want %q", gotPath, wantPath)
	}
	if !bytes.Equal(fake.staged[wantTag], bin) {
		t.Fatal("staged binary bytes do not match artifact")
	}
	if _, stillHasOld := fake.staged["0.9.0-oldoldoldold"]; stillHasOld {
		t.Fatal("expected AutoCleanup to remove unreferenced old version")
	}

	// Second deploy hits fast check path without re-streaming binary.
	callsBefore := len(fake.calls)
	gotPath2, err := dep.Deploy(context.Background(), "Ubuntu")
	if err != nil || gotPath2 != wantPath {
		t.Fatalf("second Deploy = (%q, %v)", gotPath2, err)
	}
	for _, call := range fake.calls[callsBefore:] {
		if slices.Contains(call, "neowarp-deploy") {
			t.Fatalf("second deploy unexpectedly re-streamed binary: %v", call)
		}
	}

	// Refuse /mnt/ DrvFs execution paths!
	if err := ValidateExt4RunnerPath("/mnt/c/Users/me/.cache/neowarp/bin/"+wantTag+"/neowarp-runner", wantTag); !errors.Is(err, ErrForbiddenDrvFS) {
		t.Fatalf("ValidateExt4RunnerPath(/mnt/...) = %v, want ErrForbiddenDrvFS", err)
	}
	badLauncher := WSLLauncher{}
	if _, err := badLauncher.Launch(context.Background(), "Ubuntu", "/mnt/c/bin/neowarp-runner"); !errors.Is(err, ErrForbiddenDrvFS) {
		t.Fatalf("WSLLauncher(/mnt/...) = %v, want ErrForbiddenDrvFS", err)
	}
}

func TestStageLocalCacheAtomicAndCleanup(t *testing.T) {
	home := t.TempDir()
	v1 := Artifact{Version: "1.0.0", Binary: []byte("runner-v1-bytes")}
	v2 := Artifact{Version: "1.1.0", Binary: []byte("runner-v2-bytes")}
	v3 := Artifact{Version: "1.2.0", Binary: []byte("runner-v3-bytes")}

	p1, err := StageLocalCache(home, v1)
	if err != nil {
		t.Fatalf("StageLocalCache v1: %v", err)
	}
	p2, err := StageLocalCache(home, v2)
	if err != nil {
		t.Fatalf("StageLocalCache v2: %v", err)
	}
	p3, err := StageLocalCache(home, v3)
	if err != nil {
		t.Fatalf("StageLocalCache v3: %v", err)
	}
	tag3, _ := v3.Tag()

	// Keep tag3 and pretend p2 is currently executed by a running process; only v1 should be cleaned up.
	removed, err := CleanupLocalCache(home, []string{tag3}, []string{p2})
	if err != nil {
		t.Fatalf("CleanupLocalCache: %v", err)
	}
	tag1, _ := v1.Tag()
	if !slices.Equal(removed, []string{tag1}) {
		t.Fatalf("removed = %v, want [%s]", removed, tag1)
	}
	if _, err := os.Stat(p1); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected v1 removed, stat err = %v", err)
	}
	if _, err := os.Stat(p2); err != nil {
		t.Fatalf("expected in-use v2 preserved, stat err = %v", err)
	}
	if _, err := os.Stat(p3); err != nil {
		t.Fatalf("expected kept v3 preserved, stat err = %v", err)
	}
	if !strings.Contains(filepath.ToSlash(p3), "/.cache/neowarp/bin/"+tag3+"/neowarp-runner") {
		t.Fatalf("unexpected staged path layout: %s", p3)
	}
}

type fakeProc struct {
	r      *io.PipeReader
	w      *io.PipeWriter
	srvMux *mux.Mux

	done   chan struct{}
	once   sync.Once
	killed atomic.Bool
}

func (p *fakeProc) Read(b []byte) (int, error)  { return p.r.Read(b) }
func (p *fakeProc) Write(b []byte) (int, error) { return p.w.Write(b) }
func (p *fakeProc) Close() error {
	_ = p.w.Close()
	_ = p.r.Close()
	p.once.Do(func() { close(p.done) })
	return nil
}
func (p *fakeProc) Wait() error {
	<-p.done
	return nil
}
func (p *fakeProc) Kill() error {
	p.killed.Store(true)
	return p.Close()
}
func (p *fakeProc) crash() {
	_ = p.srvMux.Close()
	p.once.Do(func() { close(p.done) })
}

type fakeLauncher struct {
	mu       sync.Mutex
	launches int
	lastProc *fakeProc
}

func (l *fakeLauncher) Launch(_ context.Context, distro, runnerPath string) (Process, error) {
	cToSR, cToSW := io.Pipe()
	sToCR, sToCW := io.Pipe()

	srvConn := mux.NewStdioTransport(cToSR, sToCW, multiCloser{cToSR, sToCW})
	srv := mux.New(srvConn, mux.Options{LogWriter: io.Discard})
	srv.Handle(runnerv1.MethodHello, func(_ context.Context, raw json.RawMessage) (any, error) {
		return runnerv1.HelloResult{
			ProtocolVersion: runnerv1.Version1,
			Runner:          "fake-wsl-runner",
			Capabilities:    []string{"watch", "git", "jobs"},
			PID:             1000 + l.launches,
			MaxFrameBytes:   runnerv1.MaxFrameBytes,
		}, nil
	})
	srv.Start()

	proc := &fakeProc{r: sToCR, w: cToSW, srvMux: srv, done: make(chan struct{})}
	l.mu.Lock()
	l.launches++
	l.lastProc = proc
	l.mu.Unlock()
	return proc, nil
}

type multiCloser []io.Closer

func (mc multiCloser) Close() error {
	for _, c := range mc {
		_ = c.Close()
	}
	return nil
}

type fakeProbe struct {
	mu    sync.Mutex
	state runner.DistroState
	calls int
}

func (p *fakeProbe) DistroState(_ context.Context, _ string) (runner.DistroState, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	return p.state, nil
}

func TestSupervisorRefCountSharingAndLossClassification(t *testing.T) {
	launcher := &fakeLauncher{}
	probe := &fakeProbe{state: runner.DistroRunning}

	events := make(chan StateEvent, 16)
	sup := NewSupervisor(SupervisorOptions{
		Launcher:            launcher,
		Probe:               probe,
		MuxOptions:          mux.Options{LogWriter: io.Discard},
		RetryInitialBackoff: 15 * time.Millisecond,
		RetryMaxBackoff:     30 * time.Millisecond,
		ShutdownTimeout:     500 * time.Millisecond,
		OnStateChange: func(ev StateEvent) {
			events <- ev
		},
	})
	defer sup.Close()

	// Two leases share one runner process and increment refcount.
	l1, err := sup.Acquire(context.Background(), "Ubuntu")
	if err != nil {
		t.Fatalf("Acquire 1: %v", err)
	}
	waitForState(t, events, StateConnected, 2*time.Second)

	l2, err := sup.Acquire(context.Background(), "ubuntu")
	if err != nil {
		t.Fatalf("Acquire 2: %v", err)
	}
	if sup.RefCount("Ubuntu") != 2 {
		t.Fatalf("RefCount = %d, want 2", sup.RefCount("Ubuntu"))
	}
	launcher.mu.Lock()
	if launcher.launches != 1 {
		t.Fatalf("launches = %d, want 1 shared process", launcher.launches)
	}
	firstProc := launcher.lastProc
	launcher.mu.Unlock()

	// Case 1: Runner crashes while distro is Running -> LossRunnerExited -> automatic restart!
	firstProc.crash()
	waitForState(t, events, StateReconnecting, 2*time.Second)
	waitForState(t, events, StateConnected, 2*time.Second)

	launcher.mu.Lock()
	launchesAfterRestart := launcher.launches
	secondProc := launcher.lastProc
	launcher.mu.Unlock()
	if launchesAfterRestart != 2 {
		t.Fatalf("expected auto-restart on LossRunnerExited, launches = %d", launchesAfterRestart)
	}
	if _, cause := sup.State("Ubuntu"); cause != runner.LossRunnerExited {
		t.Fatalf("lastLoss = %v, want LossRunnerExited", cause)
	}

	// Case 2: Distro stops (vmIdleTimeout / wsl --shutdown) -> LossVMStopped -> NO retry loop!
	probe.mu.Lock()
	probe.state = runner.DistroStopped
	probe.calls = 0
	probe.mu.Unlock()

	secondProc.crash()
	waitForState(t, events, StateVMStopped, 2*time.Second)

	time.Sleep(120 * time.Millisecond)
	launcher.mu.Lock()
	launchesWhileStopped := launcher.launches
	launcher.mu.Unlock()
	probe.mu.Lock()
	probeCallsWhileStopped := probe.calls
	probe.mu.Unlock()
	if launchesWhileStopped != 2 {
		t.Fatalf("unexpected retry while VM stopped: launches=%d, want 2", launchesWhileStopped)
	}
	if probeCallsWhileStopped != 1 {
		t.Fatalf("unexpected polling while VM stopped: probe calls=%d, want 1", probeCallsWhileStopped)
	}
	if _, err := l1.Mux(); !errors.Is(err, ErrVMStopped) {
		t.Fatalf("Lease.Mux while stopped = %v, want ErrVMStopped", err)
	}

	// Explicit Reconnect succeeds once distro is running again.
	probe.mu.Lock()
	probe.state = runner.DistroRunning
	probe.mu.Unlock()
	if _, err := sup.Reconnect(context.Background(), "Ubuntu"); err != nil {
		t.Fatalf("Reconnect: %v", err)
	}
	if st, _ := sup.State("Ubuntu"); st != StateConnected {
		t.Fatalf("State after Reconnect = %s, want connected", st)
	}

	// Releasing first lease keeps runner alive; releasing last lease shuts down cleanly.
	if err := l1.Release(); err != nil {
		t.Fatalf("l1.Release: %v", err)
	}
	if sup.RefCount("Ubuntu") != 1 {
		t.Fatalf("RefCount after 1st release = %d, want 1", sup.RefCount("Ubuntu"))
	}
	if err := l2.Release(); err != nil {
		t.Fatalf("l2.Release: %v", err)
	}
	if sup.RefCount("Ubuntu") != 0 {
		t.Fatalf("RefCount after last release = %d, want 0", sup.RefCount("Ubuntu"))
	}
	if st, _ := sup.State("Ubuntu"); st != StateDisconnected {
		t.Fatalf("State after last release = %s, want disconnected", st)
	}
}

func waitForState(t *testing.T, ch <-chan StateEvent, want TransportState, timeout time.Duration) {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case ev := <-ch:
			if ev.State == want {
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for supervisor state %s", want)
		}
	}
}

func TestClientJobExitedUnblocksOnMuxDisconnect(t *testing.T) {
	cToSR, cToSW := io.Pipe()
	sToCR, sToCW := io.Pipe()

	clientMux := mux.New(mux.NewStdioTransport(sToCR, cToSW, multiCloser{sToCR, cToSW}), mux.Options{LogWriter: io.Discard})
	serverMux := mux.New(mux.NewStdioTransport(cToSR, sToCW, multiCloser{cToSR, sToCW}), mux.Options{LogWriter: io.Discard})
	defer clientMux.Close()
	defer serverMux.Close()

	serverMux.Handle(runnerv1.MethodJobStart, func(_ context.Context, _ json.RawMessage) (any, error) {
		return runnerv1.JobStartResult{PID: 5555, ProcessStartTime: 123456}, nil
	})
	serverMux.Start()
	clientMux.Start()

	cli := NewClient(clientMux, nil)
	h, err := cli.StartJob(context.Background(), "job-disconnect", 1, runner.JobSpec{
		OperationID: "op-disconnect",
		Argv:        []string{"sleep", "60"},
	}, false)
	if err != nil {
		t.Fatalf("StartJob: %v", err)
	}
	defer h.Output.Close()

	// Drop the runner transport abruptly without ever sending job.exited.
	_ = serverMux.Close()

	select {
	case ev, ok := <-h.Exited:
		if !ok {
			t.Fatal("expected JobLost event before Exited channel closed")
		}
		if ev.JobID != "job-disconnect" || ev.State != string(runner.JobLost) {
			t.Fatalf("unexpected disconnect job event: %+v, want state=lost", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("<-h.Exited deadlocked after mux disconnect")
	}

	// Ensure Exited channel is closed after delivering JobLost.
	select {
	case _, ok := <-h.Exited:
		if ok {
			t.Fatal("expected Exited channel to be closed after JobLost")
		}
	case <-time.After(time.Second):
		t.Fatal("Exited channel not closed after JobLost")
	}

	// Late StartJob after disconnect must fail immediately rather than registering a leaked waiter.
	if _, err := cli.StartJob(context.Background(), "job-late", 1, runner.JobSpec{
		OperationID: "op-late",
		Argv:        []string{"echo", "hi"},
	}, false); err == nil {
		t.Fatal("expected StartJob to fail after mux disconnect")
	}
}
