package wsl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/procutil"
	"github.com/Rycen7822/NeoWarp/internal/runner"
	"github.com/Rycen7822/NeoWarp/internal/runner/mux"
	"github.com/Rycen7822/NeoWarp/protocol/runnerv1"
)

// Supervisor errors.
var (
	ErrSupervisorClosed = errors.New("wsl: supervisor closed")
	ErrLeaseReleased    = errors.New("wsl: lease already released")
	ErrVMStopped        = errors.New("wsl: distribution is stopped")
	ErrNotConnected     = errors.New("wsl: transport not connected")
)

// TransportState describes the lifecycle state of a per-distro shared transport.
type TransportState uint8

const (
	StateDisconnected TransportState = iota
	StateConnecting
	StateConnected
	StateReconnecting
	StateVMStopped
	StateFailed
)

func (s TransportState) String() string {
	switch s {
	case StateDisconnected:
		return "disconnected"
	case StateConnecting:
		return "connecting"
	case StateConnected:
		return "connected"
	case StateReconnecting:
		return "reconnecting"
	case StateVMStopped:
		return "vm_stopped"
	case StateFailed:
		return "failed"
	default:
		return fmt.Sprintf("TransportState(%d)", uint8(s))
	}
}

// StateEvent notifies observers of transport state transitions and loss classification.
type StateEvent struct {
	Distro    string
	State     TransportState
	LossCause runner.LossCause
	Err       error
}

// Process is one launched runner process exposing protocol-only stdio.
type Process interface {
	io.ReadWriteCloser
	Wait() error
	Kill() error
}

// Launcher spawns neowarp-runner inside a WSL distribution over stdio.
// Implementations must NEVER run `wsl --shutdown` or `wsl --terminate`.
type Launcher interface {
	Launch(ctx context.Context, distro, runnerPath string) (Process, error)
}

// WSLLauncher launches neowarp-runner via `wsl.exe --distribution <distro> --exec <runnerPath> -serve`.
type WSLLauncher struct {
	WSLExe    string
	LogWriter io.Writer
}

type execProcess struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser

	waitOnce sync.Once
	waitErr  error

	closeOnce sync.Once
}

func (p *execProcess) Read(b []byte) (int, error)  { return p.stdout.Read(b) }
func (p *execProcess) Write(b []byte) (int, error) { return p.stdin.Write(b) }

// Close closes stdin to request a clean Linux-side runner exit (never wsl --shutdown).
func (p *execProcess) Close() error {
	var err error
	p.closeOnce.Do(func() {
		err = p.stdin.Close()
		_ = p.stdout.Close()
	})
	return err
}

func (p *execProcess) Wait() error {
	p.waitOnce.Do(func() {
		p.waitErr = p.cmd.Wait()
	})
	return p.waitErr
}

func (p *execProcess) Kill() error {
	if p.cmd.Process == nil {
		return nil
	}
	return p.cmd.Process.Kill()
}

// Launch spawns the staged ext4 binary in -serve mode. Refuses /mnt/ paths.
func (l WSLLauncher) Launch(ctx context.Context, distro, runnerPath string) (Process, error) {
	if err := validateDistroName(distro); err != nil {
		return nil, err
	}
	if strings.HasPrefix(runnerPath, "/mnt/") || runnerPath == "/mnt" {
		return nil, fmt.Errorf("%w: %q", ErrForbiddenDrvFS, runnerPath)
	}
	if !strings.HasPrefix(runnerPath, "/") {
		return nil, fmt.Errorf("%w: non-absolute runner path %q", ErrInvalidArtifact, runnerPath)
	}
	exe := l.WSLExe
	if exe == "" {
		exe = "wsl.exe"
	}
	cmd := exec.Command(exe, "--distribution", distro, "--exec", runnerPath, "-serve")
	procutil.HideWindow(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	if l.LogWriter != nil {
		cmd.Stderr = l.LogWriter
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, fmt.Errorf("wsl: start runner in %s: %w", distro, err)
	}
	return &execProcess{cmd: cmd, stdin: stdin, stdout: stdout}, nil
}

// SupervisorOptions configures a per-distro shared transport Supervisor.
type SupervisorOptions struct {
	Deployer            RunnerDeployer
	Launcher            Launcher
	Probe               runner.WSLProbe
	MuxOptions          mux.Options
	ClientName          string
	ShutdownTimeout     time.Duration
	RetryInitialBackoff time.Duration
	RetryMaxBackoff     time.Duration
	MaxRunnerRetries    int
	MaxUnknownRetries   int
	OnStateChange       func(StateEvent)
}

func (o SupervisorOptions) withDefaults() SupervisorOptions {
	if o.Launcher == nil {
		o.Launcher = WSLLauncher{LogWriter: o.MuxOptions.LogWriter}
	}
	if o.Probe == nil {
		o.Probe = NewProbe("", nil)
	}
	if o.ClientName == "" {
		o.ClientName = "neowarp"
	}
	if o.ShutdownTimeout <= 0 {
		o.ShutdownTimeout = 5 * time.Second
	}
	if o.RetryInitialBackoff <= 0 {
		o.RetryInitialBackoff = 100 * time.Millisecond
	}
	if o.RetryMaxBackoff <= 0 {
		o.RetryMaxBackoff = 5 * time.Second
	}
	if o.MaxRunnerRetries <= 0 {
		o.MaxRunnerRetries = 5
	}
	if o.MaxUnknownRetries <= 0 {
		o.MaxUnknownRetries = 3
	}
	return o
}

// Supervisor manages one shared runner transport per WSL distribution with
// reference counting, clean last-ref shutdown, and WSLProbe loss classification.
type Supervisor struct {
	opts SupervisorOptions

	mu      sync.Mutex
	closed  bool
	entries map[string]*distroEntry
}

type distroEntry struct {
	sup    *Supervisor
	key    string
	distro string

	mu          sync.Mutex
	refs        int
	state       TransportState
	lastLoss    runner.LossCause
	lastErr     error
	activeMux   *mux.Mux
	activeProc  Process
	hello       runnerv1.HelloResult
	runnerPath  string
	connecting  chan struct{}
	connectErr  error
	stopMonitor context.CancelFunc
	monitorDone chan struct{}
	closed      bool
}

// Lease is one reference to a shared per-distro transport.
// Releasing the last Lease shuts down the distro's runner cleanly.
type Lease struct {
	entry *distroEntry
	once  sync.Once
}

// NewSupervisor creates a Supervisor with the given options.
func NewSupervisor(opts SupervisorOptions) *Supervisor {
	return &Supervisor{
		opts:    opts.withDefaults(),
		entries: make(map[string]*distroEntry),
	}
}

// Acquire obtains a reference-counted Lease on the shared transport for distro.
// Concurrent Acquire calls for the same distro share one connection and runner.
func (s *Supervisor) Acquire(ctx context.Context, distro string) (*Lease, error) {
	if err := validateDistroName(distro); err != nil {
		return nil, err
	}
	key := strings.ToLower(distro)

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, ErrSupervisorClosed
	}
	entry, ok := s.entries[key]
	if !ok {
		entry = &distroEntry{
			sup:    s,
			key:    key,
			distro: distro,
			state:  StateDisconnected,
		}
		s.entries[key] = entry
	}
	entry.mu.Lock()
	entry.refs++
	entry.mu.Unlock()
	s.mu.Unlock()

	if _, err := entry.ensureConnected(ctx, false); err != nil {
		_ = s.releaseEntry(entry)
		return nil, err
	}
	return &Lease{entry: entry}, nil
}

// Reconnect explicitly attempts to reconnect a distro whose transport is stopped
// (for example after LossVMStopped / vmIdleTimeout) or failed.
func (s *Supervisor) Reconnect(ctx context.Context, distro string) (*mux.Mux, error) {
	key := strings.ToLower(distro)
	s.mu.Lock()
	entry := s.entries[key]
	s.mu.Unlock()
	if entry == nil {
		return nil, ErrNotConnected
	}
	return entry.ensureConnected(ctx, true)
}

// State reports the current transport state and last classified loss cause for distro.
func (s *Supervisor) State(distro string) (TransportState, runner.LossCause) {
	key := strings.ToLower(distro)
	s.mu.Lock()
	entry := s.entries[key]
	s.mu.Unlock()
	if entry == nil {
		return StateDisconnected, runner.LossUnknown
	}
	entry.mu.Lock()
	defer entry.mu.Unlock()
	return entry.state, entry.lastLoss
}

// RefCount returns the active reference count for distro.
func (s *Supervisor) RefCount(distro string) int {
	key := strings.ToLower(distro)
	s.mu.Lock()
	entry := s.entries[key]
	s.mu.Unlock()
	if entry == nil {
		return 0
	}
	entry.mu.Lock()
	defer entry.mu.Unlock()
	return entry.refs
}

// Close shuts down every active per-distro runner cleanly (never wsl --shutdown).
func (s *Supervisor) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	entries := make([]*distroEntry, 0, len(s.entries))
	for k, e := range s.entries {
		entries = append(entries, e)
		delete(s.entries, k)
	}
	s.mu.Unlock()

	for _, e := range entries {
		e.shutdown()
	}
	return nil
}

func (s *Supervisor) releaseEntry(entry *distroEntry) error {
	s.mu.Lock()
	entry.mu.Lock()
	if entry.refs > 0 {
		entry.refs--
	}
	shouldShutdown := entry.refs == 0
	if shouldShutdown {
		if cur, ok := s.entries[entry.key]; ok && cur == entry {
			delete(s.entries, entry.key)
		}
	}
	entry.mu.Unlock()
	s.mu.Unlock()

	if shouldShutdown {
		entry.shutdown()
	}
	return nil
}

// Distro returns the distribution name of this lease.
func (l *Lease) Distro() string { return l.entry.distro }

// Hello returns the runner.hello handshake result for the current connection.
func (l *Lease) Hello() runnerv1.HelloResult {
	l.entry.mu.Lock()
	defer l.entry.mu.Unlock()
	return l.entry.hello
}

// State returns the current transport state of this distro.
func (l *Lease) State() TransportState {
	l.entry.mu.Lock()
	defer l.entry.mu.Unlock()
	return l.entry.state
}

// Mux returns the currently connected Mux for this distro, or ErrVMStopped / ErrNotConnected.
func (l *Lease) Mux() (*mux.Mux, error) {
	l.entry.mu.Lock()
	defer l.entry.mu.Unlock()
	if l.entry.closed {
		return nil, ErrLeaseReleased
	}
	if l.entry.activeMux != nil && l.entry.state == StateConnected {
		return l.entry.activeMux, nil
	}
	if l.entry.state == StateVMStopped {
		return nil, ErrVMStopped
	}
	return nil, ErrNotConnected
}

// Release drops this lease reference. Releasing the last lease for the distro
// cleanly shuts down the runner process without ever invoking wsl --shutdown.
func (l *Lease) Release() error {
	var err error
	l.once.Do(func() {
		err = l.entry.sup.releaseEntry(l.entry)
	})
	return err
}

func (e *distroEntry) emitState(state TransportState, cause runner.LossCause, err error) {
	if fn := e.sup.opts.OnStateChange; fn != nil {
		fn(StateEvent{
			Distro:    e.distro,
			State:     state,
			LossCause: cause,
			Err:       err,
		})
	}
}

func (e *distroEntry) ensureConnected(ctx context.Context, forceReconnect bool) (*mux.Mux, error) {
	for {
		e.mu.Lock()
		if e.closed {
			e.mu.Unlock()
			return nil, ErrSupervisorClosed
		}
		if e.activeMux != nil && e.state == StateConnected {
			m := e.activeMux
			e.mu.Unlock()
			return m, nil
		}
		if e.state == StateVMStopped && !forceReconnect {
			e.mu.Unlock()
			return nil, ErrVMStopped
		}
		if waitCh := e.connecting; waitCh != nil {
			e.mu.Unlock()
			select {
			case <-waitCh:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}

		// We own this connection attempt.
		waitCh := make(chan struct{})
		e.connecting = waitCh
		e.connectErr = nil
		e.state = StateConnecting
		oldStop := e.stopMonitor
		oldDone := e.monitorDone
		e.stopMonitor = nil
		e.monitorDone = nil
		e.mu.Unlock()
		if oldStop != nil {
			oldStop()
		}
		if oldDone != nil {
			<-oldDone
		}
		e.emitState(StateConnecting, runner.LossUnknown, nil)

		m, proc, hello, runnerPath, err := e.connectOnce(ctx)

		e.mu.Lock()
		e.connecting = nil
		e.connectErr = err
		if err != nil || e.closed || e.refs == 0 {
			if err == nil {
				err = ErrSupervisorClosed
			}
			e.lastErr = err
			if !e.closed {
				e.state = StateDisconnected
			}
			close(waitCh)
			e.mu.Unlock()
			if m != nil || proc != nil {
				e.stopProcess(m, proc)
			}
			return nil, err
		}

		monCtx, monCancel := context.WithCancel(context.Background())
		monDone := make(chan struct{})
		e.activeMux = m
		e.activeProc = proc
		e.hello = hello
		e.runnerPath = runnerPath
		e.state = StateConnected
		e.lastErr = nil
		e.stopMonitor = monCancel
		e.monitorDone = monDone
		close(waitCh)
		e.mu.Unlock()

		e.emitState(StateConnected, runner.LossUnknown, nil)
		go e.monitorLoop(monCtx, monDone, m, proc)
		return m, nil
	}
}

func (e *distroEntry) connectOnce(ctx context.Context) (*mux.Mux, Process, runnerv1.HelloResult, string, error) {
	runnerPath := ""
	if e.sup.opts.Deployer != nil {
		p, err := e.sup.opts.Deployer.Deploy(ctx, e.distro)
		if err != nil {
			return nil, nil, runnerv1.HelloResult{}, "", err
		}
		runnerPath = p
	}
	proc, err := e.sup.opts.Launcher.Launch(ctx, e.distro, runnerPath)
	if err != nil {
		return nil, nil, runnerv1.HelloResult{}, "", err
	}
	m := mux.New(proc, e.sup.opts.MuxOptions)
	m.Start()

	var hello runnerv1.HelloResult
	err = m.Call(ctx, runnerv1.MethodHello, runnerv1.HelloParams{
		ProtocolVersion: runnerv1.Version1,
		Client:          e.sup.opts.ClientName,
	}, &hello)
	if err != nil {
		e.stopProcess(m, proc)
		return nil, nil, runnerv1.HelloResult{}, "", fmt.Errorf("wsl: runner.hello failed: %w", err)
	}
	if hello.ProtocolVersion != runnerv1.Version1 {
		e.stopProcess(m, proc)
		return nil, nil, runnerv1.HelloResult{}, "", fmt.Errorf(
			"wsl: unsupported runner protocol version %d",
			hello.ProtocolVersion,
		)
	}
	return m, proc, hello, runnerPath, nil
}

func (e *distroEntry) monitorLoop(ctx context.Context, done chan struct{}, m *mux.Mux, proc Process) {
	defer close(done)

	curMux := m
	curProc := proc
	for {
		select {
		case <-ctx.Done():
			return
		case <-curMux.Done():
		}

		// Cleanly reap the exited process.
		e.stopProcess(curMux, curProc)

		e.mu.Lock()
		if e.closed || e.refs == 0 || ctx.Err() != nil {
			e.mu.Unlock()
			return
		}
		if e.activeMux == curMux {
			e.activeMux = nil
			e.activeProc = nil
		}
		e.mu.Unlock()

		// Probe distro state without starting a stopped distro.
		probeCtx, cancelProbe := context.WithTimeout(ctx, 5*time.Second)
		distroState, probeErr := e.sup.opts.Probe.DistroState(probeCtx, e.distro)
		cancelProbe()
		cause := runner.ClassifyLoss(distroState)

		e.mu.Lock()
		e.lastLoss = cause
		e.lastErr = probeErr
		if e.closed || e.refs == 0 || ctx.Err() != nil {
			e.mu.Unlock()
			return
		}
		if cause == runner.LossVMStopped {
			// VM stopped (vmIdleTimeout / wsl --shutdown): stop retrying immediately!
			e.state = StateVMStopped
			e.mu.Unlock()
			e.emitState(StateVMStopped, cause, probeErr)
			return
		}
		e.state = StateReconnecting
		e.mu.Unlock()
		e.emitState(StateReconnecting, cause, probeErr)

		maxRetries := e.sup.opts.MaxRunnerRetries
		if cause == runner.LossUnknown {
			maxRetries = e.sup.opts.MaxUnknownRetries
		}

		nextMux, nextProc, ok := e.retryLoop(ctx, cause, maxRetries)
		if !ok {
			return
		}
		curMux = nextMux
		curProc = nextProc
	}
}

func (e *distroEntry) retryLoop(
	ctx context.Context,
	initialCause runner.LossCause,
	maxRetries int,
) (*mux.Mux, Process, bool) {
	backoff := e.sup.opts.RetryInitialBackoff
	for attempt := 1; attempt <= maxRetries; attempt++ {
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, nil, false
		case <-timer.C:
		}

		e.mu.Lock()
		if e.closed || e.refs == 0 {
			e.mu.Unlock()
			return nil, nil, false
		}
		e.mu.Unlock()

		if attempt > 1 {
			probeCtx, cancelProbe := context.WithTimeout(ctx, 5*time.Second)
			ds, probeErr := e.sup.opts.Probe.DistroState(probeCtx, e.distro)
			cancelProbe()
			if runner.ClassifyLoss(ds) == runner.LossVMStopped {
				e.mu.Lock()
				e.lastLoss = runner.LossVMStopped
				e.state = StateVMStopped
				e.mu.Unlock()
				e.emitState(StateVMStopped, runner.LossVMStopped, probeErr)
				return nil, nil, false
			}
		}

		connCtx, cancelConn := context.WithTimeout(ctx, 15*time.Second)
		m, proc, hello, runnerPath, err := e.connectOnce(connCtx)
		cancelConn()
		if err == nil {
			e.mu.Lock()
			if e.closed || e.refs == 0 {
				e.mu.Unlock()
				e.stopProcess(m, proc)
				return nil, nil, false
			}
			e.activeMux = m
			e.activeProc = proc
			e.hello = hello
			e.runnerPath = runnerPath
			e.state = StateConnected
			e.lastErr = nil
			e.mu.Unlock()
			e.emitState(StateConnected, initialCause, nil)
			return m, proc, true
		}

		e.mu.Lock()
		e.lastErr = err
		e.mu.Unlock()
		backoff *= 2
		if backoff > e.sup.opts.RetryMaxBackoff {
			backoff = e.sup.opts.RetryMaxBackoff
		}
	}

	e.mu.Lock()
	if !e.closed {
		e.state = StateFailed
	}
	err := e.lastErr
	e.mu.Unlock()
	e.emitState(StateFailed, initialCause, err)
	return nil, nil, false
}

func (e *distroEntry) shutdown() {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return
	}
	e.closed = true
	e.state = StateDisconnected
	cancel := e.stopMonitor
	e.stopMonitor = nil
	monDone := e.monitorDone
	m := e.activeMux
	proc := e.activeProc
	e.activeMux = nil
	e.activeProc = nil
	e.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	e.stopProcess(m, proc)
	if monDone != nil {
		<-monDone
	}
	e.emitState(StateDisconnected, runner.LossUnknown, nil)
}

func (e *distroEntry) stopProcess(m *mux.Mux, proc Process) {
	if m != nil {
		_ = m.Close()
	}
	if proc == nil {
		return
	}
	_ = proc.Close()
	waitCh := make(chan error, 1)
	go func() {
		waitCh <- proc.Wait()
	}()
	timer := time.NewTimer(e.sup.opts.ShutdownTimeout)
	defer timer.Stop()
	select {
	case <-waitCh:
	case <-timer.C:
		_ = proc.Kill()
		<-waitCh
	}
}
