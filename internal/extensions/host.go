package extensions

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/internal/procutil"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

const (
	defaultActivateTimeout = 10 * time.Second
	defaultDrainTimeout    = 2 * time.Second
	defaultKillGrace       = 500 * time.Millisecond

	methodSharedLoad     = "host.shared.load"
	methodSharedDispatch = "host.shared.dispatch"
	methodSharedProxy    = "host.shared.proxy"
)

// HostOptions configures the TypeScript plugin Host controller.
type HostOptions struct {
	Registry        *Registry
	Runtime         *RuntimeManager
	Proxy           *CapabilityProxy
	Versions        *VersionRefTracker
	WorkspaceID     string
	ActivateTimeout time.Duration
	DrainTimeout    time.Duration
	KillGrace       time.Duration
	MaxMessageBytes int
	// BaseEnv optionally overrides os.Environ() for deterministic testing before
	// strict scrubbing via BuildCleanNodeEnv.
	BaseEnv []string
	// OnLog receives stderr log lines from child Node processes.
	OnLog func(source string, line string)
	// OnCrash is invoked when a plugin's Node host process crashes unexpectedly.
	OnCrash func(pluginID string, err error)
}

// Host orchestrates plugin manifest registration, on-demand activation,
// shared vs dedicated Node.js host processes, capability proxying, and clean
// process-tree reclamation.
type Host struct {
	registry        *Registry
	runtime         *RuntimeManager
	proxy           *CapabilityProxy
	versions        *VersionRefTracker
	workspaceID     string
	activateTimeout time.Duration
	drainTimeout    time.Duration
	killGrace       time.Duration
	maxMessageBytes int
	baseEnv         []string
	onLog           func(source, line string)
	onCrash         func(pluginID string, err error)

	mu         sync.Mutex
	closed     bool
	plugins    map[string]*pluginRecord
	procs      map[string]*nodeHostProcess
	spawnCount atomic.Int64
	wg         sync.WaitGroup
}

type pluginRecord struct {
	state           LifecycleState
	runtimeRefs     int
	gen             uint64
	crashCount      int
	lastErr         string
	runtimeVerLease *VersionLease
	proc            *nodeHostProcess
	activatingDone  chan struct{}
	drainingDone    chan struct{}
	inFlight        chan struct{}
}

type nodeHostProcess struct {
	key         string
	shared      bool
	dedicatedID string
	cmd         *exec.Cmd
	pid         int
	job         *procutil.Job
	conn        *ipc.Client
	runnerFile  string
	done        chan struct{}

	mu         sync.Mutex
	plugins    map[string]PluginManifest
	closing    bool
	stopped    bool
	stderrDone chan struct{}
}

// NewHost creates a plugin Host controller. Constructing NewHost spawns ZERO
// Node.js processes.
func NewHost(opts HostOptions) (*Host, error) {
	reg := opts.Registry
	if reg == nil {
		reg = NewRegistry()
	}
	rt := opts.Runtime
	if rt == nil {
		var err error
		rt, err = NewRuntimeManager(RuntimeManagerOptions{AllowSystemNode: true})
		if err != nil {
			return nil, err
		}
	}
	proxy := opts.Proxy
	if proxy == nil {
		proxy = NewCapabilityProxy()
	}
	versions := opts.Versions
	if versions == nil {
		versions = NewVersionRefTracker()
	}
	actTimeout := opts.ActivateTimeout
	if actTimeout <= 0 {
		actTimeout = defaultActivateTimeout
	}
	drainTimeout := opts.DrainTimeout
	if drainTimeout <= 0 {
		drainTimeout = defaultDrainTimeout
	}
	killGrace := opts.KillGrace
	if killGrace <= 0 {
		killGrace = defaultKillGrace
	}
	maxMsg := opts.MaxMessageBytes
	if maxMsg <= 0 {
		maxMsg = rpcv1.MaxControlMessageBytes
	}

	return &Host{
		registry:        reg,
		runtime:         rt,
		proxy:           proxy,
		versions:        versions,
		workspaceID:     opts.WorkspaceID,
		activateTimeout: actTimeout,
		drainTimeout:    drainTimeout,
		killGrace:       killGrace,
		maxMessageBytes: maxMsg,
		baseEnv:         opts.BaseEnv,
		onLog:           opts.OnLog,
		onCrash:         opts.OnCrash,
		plugins:         make(map[string]*pluginRecord),
		procs:           make(map[string]*nodeHostProcess),
	}, nil
}

// Registry returns the manifest registry (data-only; zero Node spawns).
func (h *Host) Registry() *Registry { return h.registry }

// Runtime returns the Node runtime manager.
func (h *Host) Runtime() *RuntimeManager { return h.runtime }

// Proxy returns the capability manifest proxy.
func (h *Host) Proxy() *CapabilityProxy { return h.proxy }

// Versions returns the disk VersionRef tracker (strictly separated from RuntimeRef).
func (h *Host) Versions() *VersionRefTracker { return h.versions }

// SpawnCount returns the total number of Node.js host processes ever spawned.
func (h *Host) SpawnCount() int64 { return h.spawnCount.Load() }

// LiveProcessCount returns the current number of live child Node host processes.
func (h *Host) LiveProcessCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.procs)
}

// GroupRuntimeRefs returns the total RuntimeRef count across all plugins
// currently assigned to hostGroup.
func (h *Host) GroupRuntimeRefs(hostGroup string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	total := 0
	for id, rec := range h.plugins {
		reg, ok := h.registry.Get(id)
		if !ok {
			continue
		}
		if reg.Isolation.HostGroup == hostGroup {
			total += rec.runtimeRefs
		}
	}
	return total
}

// AcquireVersionRef pins a registered plugin's installed version files on disk
// WITHOUT spawning or activating any Node.js process.
func (h *Host) AcquireVersionRef(pluginID, owner string) (*VersionLease, error) {
	reg, ok := h.registry.Get(pluginID)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrPluginNotFound, pluginID)
	}
	return h.versions.Acquire(reg.Manifest.ID, reg.Manifest.Version, owner), nil
}

// Status returns a point-in-time snapshot of pluginID's lifecycle and refcounts.
func (h *Host) Status(pluginID string) (PluginStatus, error) {
	reg, ok := h.registry.Get(pluginID)
	if !ok {
		return PluginStatus{}, fmt.Errorf("%w: %s", ErrPluginNotFound, pluginID)
	}
	h.mu.Lock()
	rec := h.ensureRecordLocked(pluginID, reg.Manifest.Limits.ConcurrentRequests)
	st := PluginStatus{
		PluginID:    reg.Manifest.ID,
		Version:     reg.Manifest.Version,
		State:       rec.state,
		VersionRefs: h.versions.Count(reg.Manifest.ID, reg.Manifest.Version),
		RuntimeRefs: rec.runtimeRefs,
		Isolation:   reg.Isolation,
		CrashCount:  rec.crashCount,
		LastError:   rec.lastErr,
	}
	if rec.proc != nil {
		st.ProcessPID = rec.proc.pid
	}
	h.mu.Unlock()
	return st, nil
}

// Activate acquires a RuntimeRef on pluginID, activating its Node host process
// on demand if not already active. Callers must call lease.Release(ctx) when
// done.
func (h *Host) Activate(ctx context.Context, pluginID string) (*RuntimeLease, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	reg, ok := h.registry.Get(pluginID)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrPluginNotFound, pluginID)
	}

	for {
		h.mu.Lock()
		if h.closed {
			h.mu.Unlock()
			return nil, ErrHostClosed
		}
		rec := h.ensureRecordLocked(pluginID, reg.Manifest.Limits.ConcurrentRequests)

		if rec.state == StateDisabled {
			h.mu.Unlock()
			return nil, fmt.Errorf("%w: %s", ErrPluginDisabled, pluginID)
		}
		if rec.state == StateActive && rec.proc != nil {
			rec.runtimeRefs++
			gen := rec.gen
			h.mu.Unlock()
			return &RuntimeLease{host: h, pluginID: pluginID, gen: gen}, nil
		}
		if rec.state == StateActivating && rec.activatingDone != nil {
			waitCh := rec.activatingDone
			h.mu.Unlock()
			select {
			case <-waitCh:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if rec.state == StateDraining {
			drainCh := rec.drainingDone
			h.mu.Unlock()
			if drainCh != nil {
				select {
				case <-drainCh:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			} else {
				time.Sleep(5 * time.Millisecond)
			}
			continue
		}

		prevState := rec.state
		if !CanTransition(prevState, StateActivating) {
			h.mu.Unlock()
			return nil, fmt.Errorf("%w: %s -> %s", ErrInvalidStateTransition, prevState, StateActivating)
		}
		rec.state = StateActivating
		rec.lastErr = ""
		doneCh := make(chan struct{})
		rec.activatingDone = doneCh
		h.mu.Unlock()

		lease, err := h.activateCold(ctx, reg, rec, prevState)

		h.mu.Lock()
		rec.activatingDone = nil
		h.mu.Unlock()
		close(doneCh)

		return lease, err
	}
}

func (h *Host) activateCold(
	ctx context.Context,
	reg RegisteredPlugin,
	rec *pluginRecord,
	prevState LifecycleState,
) (*RuntimeLease, error) {
	actCtx, cancel := context.WithTimeout(ctx, h.activateTimeout)
	defer cancel()

	rt, err := h.runtime.ResolveForActivation(actCtx)
	if err != nil {
		h.failActivation(rec, prevState, err)
		return nil, err
	}

	verLease := h.versions.Acquire(reg.Manifest.ID, reg.Manifest.Version, "runtime:"+reg.Manifest.ID)

	proc, err := h.acquireHostProcess(actCtx, rt, reg)
	if err != nil {
		verLease.Release()
		h.failActivation(rec, StateCrashed, err)
		return nil, err
	}

	if err := h.handshakePlugin(actCtx, proc, reg); err != nil {
		verLease.Release()
		h.detachPluginFromProcess(actCtx, proc, reg.Manifest.ID)
		h.failActivation(rec, StateCrashed, err)
		return nil, err
	}

	h.mu.Lock()
	if h.closed || rec.state != StateActivating {
		h.mu.Unlock()
		verLease.Release()
		h.detachPluginFromProcess(actCtx, proc, reg.Manifest.ID)
		return nil, ErrHostClosed
	}
	rec.gen++
	rec.state = StateActive
	rec.runtimeRefs = 1
	rec.proc = proc
	rec.runtimeVerLease = verLease
	gen := rec.gen
	h.mu.Unlock()

	return &RuntimeLease{host: h, pluginID: reg.Manifest.ID, gen: gen}, nil
}

func (h *Host) acquireHostProcess(
	ctx context.Context,
	rt ResolvedRuntime,
	reg RegisteredPlugin,
) (*nodeHostProcess, error) {
	isShared := reg.Isolation.Effective == rpcv1.IsolationShared
	key := reg.Isolation.HostGroup

	for {
		h.mu.Lock()
		if h.closed {
			h.mu.Unlock()
			return nil, ErrHostClosed
		}
		existing := h.procs[key]
		if existing != nil {
			existing.mu.Lock()
			closing := existing.closing || existing.stopped
			if !closing && isShared {
				existing.plugins[reg.Manifest.ID] = cloneManifest(reg.Manifest)
				existing.mu.Unlock()
				h.mu.Unlock()
				return existing, nil
			}
			waitDone := existing.done
			existing.mu.Unlock()
			h.mu.Unlock()
			select {
			case <-waitDone:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}

		proc, err := h.spawnNodeProcessLocked(rt, reg, key, isShared)
		if err != nil {
			h.mu.Unlock()
			return nil, err
		}
		h.procs[key] = proc
		h.mu.Unlock()
		return proc, nil
	}
}

func (h *Host) spawnNodeProcessLocked(
	rt ResolvedRuntime,
	reg RegisteredPlugin,
	key string,
	isShared bool,
) (*nodeHostProcess, error) {
	committed := false
	var onErr []func()
	defer func() {
		if committed {
			return
		}
		for i := len(onErr) - 1; i >= 0; i-- {
			onErr[i]()
		}
	}()

	var args []string
	var runnerFile string
	if isShared {
		tmpFile, err := os.CreateTemp("", "neowarp-shared-host-*.mjs")
		if err != nil {
			return nil, fmt.Errorf("extensions: create shared host runner: %w", err)
		}
		runnerFile = tmpFile.Name()
		if _, err := tmpFile.WriteString(sharedHostRunnerJS); err != nil {
			_ = tmpFile.Close()
			_ = os.Remove(runnerFile)
			return nil, fmt.Errorf("extensions: write shared host runner: %w", err)
		}
		if err := tmpFile.Close(); err != nil {
			_ = os.Remove(runnerFile)
			return nil, err
		}
		onErr = append(onErr, func() { cleanupRunnerFile(runnerFile) })
		args = []string{runnerFile}
	} else {
		args = []string{reg.EntryPath}
	}

	cmd := exec.Command(rt.BinaryPath, args...)
	if !isShared {
		cmd.Dir = reg.RootDir
	}

	baseEnv := h.baseEnv
	if baseEnv == nil {
		baseEnv = os.Environ()
	}
	extraEnv := map[string]string{
		"NEOWARP_API_VERSION":       rpcv1.APIVersion,
		"NEOWARP_ISOLATION":         string(reg.Isolation.Effective),
		"NEOWARP_MAX_MESSAGE_BYTES": strconv.Itoa(h.maxMessageBytes),
	}
	if isShared {
		extraEnv["NEOWARP_HOST_GROUP"] = key
	} else {
		extraEnv["NEOWARP_PLUGIN_ID"] = reg.Manifest.ID
	}
	cmd.Env = BuildCleanNodeEnv(baseEnv, extraEnv)
	procutil.PrepareProcessGroup(cmd)

	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("extensions: stdin pipe: %w", err)
	}
	onErr = append(onErr, func() { _ = stdinW.Close() })
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		_ = stdinR.Close()
		return nil, fmt.Errorf("extensions: stdout pipe: %w", err)
	}
	onErr = append(onErr, func() { _ = stdoutR.Close() })
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		_ = stdinR.Close()
		_ = stdoutW.Close()
		return nil, fmt.Errorf("extensions: stderr pipe: %w", err)
	}
	onErr = append(onErr, func() { _ = stderrR.Close() })

	childPipesClosed := false
	closeChildPipes := func() {
		if childPipesClosed {
			return
		}
		childPipesClosed = true
		_ = stdinR.Close()
		_ = stdoutW.Close()
		_ = stderrW.Close()
	}
	onErr = append(onErr, closeChildPipes)

	cmd.Stdin = stdinR
	cmd.Stdout = stdoutW
	cmd.Stderr = stderrW

	job, err := procutil.NewJob()
	if err != nil {
		return nil, fmt.Errorf("extensions: %w", err)
	}
	onErr = append(onErr, func() { _ = job.Terminate(1) })

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("extensions: start node (%s): %w", rt.BinaryPath, err)
	}
	closeChildPipes()

	pid := cmd.Process.Pid
	if err := job.AssignProcess(pid); err != nil && !errors.Is(err, procutil.ErrJobClosed) {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, fmt.Errorf("extensions: attach process tree (%d): %w", pid, err)
	}
	committed = true

	h.spawnCount.Add(1)

	proc := &nodeHostProcess{
		key:        key,
		shared:     isShared,
		cmd:        cmd,
		pid:        pid,
		job:        job,
		runnerFile: runnerFile,
		done:       make(chan struct{}),
		stderrDone: make(chan struct{}),
		plugins: map[string]PluginManifest{
			reg.Manifest.ID: cloneManifest(reg.Manifest),
		},
	}
	if !isShared {
		proc.dedicatedID = reg.Manifest.ID
	}

	var pipeConn *ipc.StdioConn
	pipeConn = ipc.NewStdioConnWithClose(stdoutR, stdinW, func() error {
		return errors.Join(pipeConn.CloseWrite(), stdoutR.Close())
	})
	proc.conn = ipc.NewClient(pipeConn, ipc.ClientConfig{
		MaxMessageBytes: h.maxMessageBytes,
		OnRequest: func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			res, err := h.handleInboundPluginCall(ctx, proc, method, params)
			if err != nil {
				code, msg := mapToRPCError(err)
				return nil, &rpcv1.Error{Code: code, Message: msg}
			}
			return res, nil
		},
	})

	go h.drainStderr(proc, stderrR)
	h.wg.Add(1)
	go h.watchProcess(proc)

	return proc, nil
}

func (h *Host) handshakePlugin(
	ctx context.Context,
	proc *nodeHostProcess,
	reg RegisteredPlugin,
) error {
	initParams := rpcv1.PluginInitParams{
		APIVersion:      rpcv1.APIVersion,
		PluginID:        reg.Manifest.ID,
		WorkspaceID:     h.workspaceID,
		MaxMessageBytes: h.maxMessageBytes,
	}

	if proc.shared {
		loadParams := map[string]any{
			"pluginId":        reg.Manifest.ID,
			"entryPath":       reg.EntryPath,
			"apiVersion":      rpcv1.APIVersion,
			"workspaceId":     h.workspaceID,
			"maxMessageBytes": h.maxMessageBytes,
		}
		if err := proc.conn.Call(ctx, methodSharedLoad, loadParams, nil); err != nil {
			return fmt.Errorf("extensions: shared load %s: %w", reg.Manifest.ID, err)
		}
	}

	if err := h.callPlugin(ctx, proc, reg.Manifest.ID, rpcv1.MethodPluginInitialize, initParams, nil); err != nil {
		return fmt.Errorf("extensions: initialize %s: %w", reg.Manifest.ID, err)
	}
	if err := h.callPlugin(ctx, proc, reg.Manifest.ID, rpcv1.MethodPluginActivate, nil, nil); err != nil {
		return fmt.Errorf("extensions: activate %s: %w", reg.Manifest.ID, err)
	}
	return nil
}

// Invoke sends a JSON-RPC request to an active plugin, enforcing manifest
// concurrentRequests and queueBytes limits.
func (h *Host) Invoke(
	ctx context.Context,
	pluginID string,
	method string,
	params any,
	outResult any,
) error {
	if ctx == nil {
		ctx = context.Background()
	}
	reg, err := h.checkPluginPayloadLimit(pluginID, params)
	if err != nil {
		return err
	}

	h.mu.Lock()
	rec := h.plugins[pluginID]
	if rec == nil || rec.state != StateActive || rec.proc == nil {
		h.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrPluginNotActive, pluginID)
	}
	proc := rec.proc
	sem := rec.inFlight
	h.mu.Unlock()

	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	default:
		return fmt.Errorf("%w: %s (max=%d)",
			ErrConcurrentLimitExceeded, pluginID, reg.Manifest.Limits.ConcurrentRequests)
	}

	return h.callPlugin(ctx, proc, pluginID, method, params, outResult)
}

// InvokeCommand calls rpcv1.MethodPluginInvokeCommand on an active plugin.
func (h *Host) InvokeCommand(
	ctx context.Context,
	pluginID string,
	command string,
	args any,
	outResult any,
) error {
	payload := map[string]any{
		"command": command,
		"args":    args,
	}
	return h.Invoke(ctx, pluginID, rpcv1.MethodPluginInvokeCommand, payload, outResult)
}

// NotifyPlugin sends a JSON-RPC 2.0 notification to an active plugin without
// awaiting a response, enforcing manifest queueBytes limits.
func (h *Host) NotifyPlugin(pluginID, method string, params any) error {
	if _, err := h.checkPluginPayloadLimit(pluginID, params); err != nil {
		return err
	}

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return ErrHostClosed
	}
	rec := h.plugins[pluginID]
	if rec == nil || rec.state != StateActive || rec.proc == nil {
		h.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrPluginNotActive, pluginID)
	}
	proc := rec.proc
	h.mu.Unlock()

	return h.notifyPlugin(proc, pluginID, method, params)
}

// Disable transitions pluginID to StateDisabled, draining and shutting down any
// active runtime for that plugin. Disabled plugins cannot be activated until
// Enable is called.
func (h *Host) Disable(ctx context.Context, pluginID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	reg, ok := h.registry.Get(pluginID)
	if !ok {
		return fmt.Errorf("%w: %s", ErrPluginNotFound, pluginID)
	}

	h.mu.Lock()
	rec := h.ensureRecordLocked(pluginID, reg.Manifest.Limits.ConcurrentRequests)
	proc := rec.proc
	verLease := rec.runtimeVerLease
	wasActive := rec.state == StateActive
	rec.state = StateDisabled
	rec.runtimeRefs = 0
	rec.gen++
	rec.proc = nil
	rec.runtimeVerLease = nil
	h.mu.Unlock()

	if wasActive && proc != nil {
		drainCtx, cancel := context.WithTimeout(ctx, h.drainTimeout)
		_ = h.sendDeactivate(drainCtx, proc, pluginID)
		cancel()
		h.detachPluginFromProcess(ctx, proc, pluginID)
	}
	if verLease != nil {
		verLease.Release()
	}
	return nil
}

// Enable transitions a disabled plugin back to StateRegistered.
func (h *Host) Enable(pluginID string) error {
	reg, ok := h.registry.Get(pluginID)
	if !ok {
		return fmt.Errorf("%w: %s", ErrPluginNotFound, pluginID)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	rec := h.ensureRecordLocked(pluginID, reg.Manifest.Limits.ConcurrentRequests)
	if rec.state != StateDisabled {
		return fmt.Errorf("%w: %s -> %s", ErrInvalidStateTransition, rec.state, StateRegistered)
	}
	rec.state = StateRegistered
	rec.lastErr = ""
	return nil
}

// Close shuts down all active plugins and reaps all live Node.js host
// processes, guaranteeing LiveProcessCount() == 0 upon return.
func (h *Host) Close(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	h.closed = true
	procs := make([]*nodeHostProcess, 0, len(h.procs))
	for key, proc := range h.procs {
		proc.mu.Lock()
		proc.closing = true
		proc.mu.Unlock()
		procs = append(procs, proc)
		delete(h.procs, key)
	}
	var verLeases []*VersionLease
	for _, rec := range h.plugins {
		if rec.runtimeVerLease != nil {
			verLeases = append(verLeases, rec.runtimeVerLease)
			rec.runtimeVerLease = nil
		}
		if rec.state == StateActive || rec.state == StateDraining || rec.state == StateActivating {
			rec.state = StateDeactivated
		}
		rec.runtimeRefs = 0
		rec.proc = nil
	}
	h.mu.Unlock()

	for _, proc := range procs {
		h.terminateProcess(ctx, proc)
	}
	for _, vl := range verLeases {
		vl.Release()
	}
	h.wg.Wait()
	return nil
}

func (h *Host) releaseRuntimeLease(ctx context.Context, pluginID string, gen uint64) error {
	if ctx == nil {
		ctx = context.Background()
	}

	h.mu.Lock()
	rec := h.plugins[pluginID]
	if rec == nil || rec.gen != gen || rec.runtimeRefs <= 0 {
		h.mu.Unlock()
		return nil
	}
	rec.runtimeRefs--
	if rec.runtimeRefs > 0 {
		h.mu.Unlock()
		return nil
	}

	proc := rec.proc
	verLease := rec.runtimeVerLease
	rec.runtimeVerLease = nil
	rec.state = StateDraining
	drainCh := make(chan struct{})
	rec.drainingDone = drainCh
	h.mu.Unlock()

	drainCtx, cancel := context.WithTimeout(ctx, h.drainTimeout)
	deactivateErr := h.sendDeactivate(drainCtx, proc, pluginID)
	cancel()

	h.mu.Lock()
	if rec.gen == gen && rec.state == StateDraining {
		rec.state = StateDeactivated
		rec.proc = nil
	}
	if rec.drainingDone == drainCh {
		rec.drainingDone = nil
	}
	h.mu.Unlock()
	close(drainCh)

	if verLease != nil {
		verLease.Release()
	}
	if proc != nil {
		h.detachPluginFromProcess(ctx, proc, pluginID)
	}
	return deactivateErr
}

func (h *Host) sendDeactivate(ctx context.Context, proc *nodeHostProcess, pluginID string) error {
	if proc == nil {
		return nil
	}
	return h.callPlugin(ctx, proc, pluginID, rpcv1.MethodPluginDeactivate, nil, nil)
}

func (h *Host) detachPluginFromProcess(ctx context.Context, proc *nodeHostProcess, pluginID string) {
	if proc == nil {
		return
	}
	var shouldTerminate bool

	h.mu.Lock()
	proc.mu.Lock()
	delete(proc.plugins, pluginID)
	if len(proc.plugins) == 0 && !proc.closing && !proc.stopped {
		proc.closing = true
		shouldTerminate = true
		if h.procs[proc.key] == proc {
			delete(h.procs, proc.key)
		}
	}
	proc.mu.Unlock()
	h.mu.Unlock()

	if shouldTerminate {
		h.terminateProcess(ctx, proc)
	}
}

func (h *Host) terminateProcess(ctx context.Context, proc *nodeHostProcess) {
	if proc == nil {
		return
	}
	_ = proc.conn.CloseWrite()

	grace := h.killGrace
	if deadline, ok := ctx.Deadline(); ok {
		if rem := time.Until(deadline); rem > 0 && rem < grace {
			grace = rem
		}
	}

	timer := time.NewTimer(grace)
	defer timer.Stop()

	select {
	case <-proc.done:
	case <-timer.C:
		_ = proc.job.Terminate(1)
		<-proc.done
	}
}

func (h *Host) watchProcess(proc *nodeHostProcess) {
	defer h.wg.Done()
	defer close(proc.done)

	waitErr := proc.cmd.Wait()

	_ = proc.job.Terminate(1)
	<-proc.stderrDone
	cleanupRunnerFile(proc.runnerFile)

	proc.mu.Lock()
	wasClosing := proc.closing
	proc.stopped = true
	attachedIDs := make([]string, 0, len(proc.plugins))
	for id := range proc.plugins {
		attachedIDs = append(attachedIDs, id)
	}
	proc.plugins = nil
	proc.mu.Unlock()

	if wasClosing {
		_ = proc.conn.Close()
		proc.conn.Wait()
		return
	}

	crashErr := fmt.Errorf("%w: process pid=%d exited unexpectedly: %v",
		ErrPluginCrashed, proc.pid, waitErr)
	_ = proc.conn.CloseWithError(crashErr)
	proc.conn.Wait()

	var crashedPlugins []string
	var verLeases []*VersionLease

	h.mu.Lock()
	if h.procs[proc.key] == proc {
		delete(h.procs, proc.key)
	}
	for _, id := range attachedIDs {
		rec := h.plugins[id]
		if rec == nil || rec.proc != proc {
			continue
		}
		if rec.state != StateDisabled && rec.state != StateDeactivated {
			rec.state = StateCrashed
			rec.crashCount++
			rec.lastErr = crashErr.Error()
			rec.runtimeRefs = 0
			rec.gen++
			rec.proc = nil
			if rec.runtimeVerLease != nil {
				verLeases = append(verLeases, rec.runtimeVerLease)
				rec.runtimeVerLease = nil
			}
			crashedPlugins = append(crashedPlugins, id)
		}
	}
	h.mu.Unlock()

	for _, vl := range verLeases {
		vl.Release()
	}
	if h.onCrash != nil {
		for _, id := range crashedPlugins {
			h.onCrash(id, crashErr)
		}
	}
}

func (h *Host) handleInboundPluginCall(
	ctx context.Context,
	proc *nodeHostProcess,
	reqMethod string,
	reqParams json.RawMessage,
) (any, error) {
	var pluginID string
	var method string
	var params json.RawMessage

	if proc.shared {
		if reqMethod != methodSharedProxy {
			return nil, fmt.Errorf("%w: shared host must call via %s",
				ErrCapabilityDenied, methodSharedProxy)
		}
		var env struct {
			PluginID string          `json:"pluginId"`
			Method   string          `json:"method"`
			Params   json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(reqParams, &env); err != nil {
			return nil, &rpcv1.Error{
				Code:    rpcv1.CodeInvalidParams,
				Message: fmt.Sprintf("invalid shared proxy params: %v", err),
			}
		}
		pluginID = env.PluginID
		method = env.Method
		params = env.Params
	} else {
		pluginID = proc.dedicatedID
		method = reqMethod
		params = reqParams
	}

	proc.mu.Lock()
	manifest, loaded := proc.plugins[pluginID]
	proc.mu.Unlock()
	if !loaded {
		return nil, fmt.Errorf("%w: unknown or unloaded plugin %q", ErrCapabilityDenied, pluginID)
	}

	return h.proxy.Dispatch(ctx, manifest, method, params)
}

func (h *Host) failActivation(rec *pluginRecord, targetState LifecycleState, err error) {
	h.mu.Lock()
	if rec.state == StateActivating {
		rec.state = targetState
		rec.lastErr = err.Error()
	}
	h.mu.Unlock()
}

func (h *Host) checkPluginPayloadLimit(pluginID string, params any) (RegisteredPlugin, error) {
	reg, ok := h.registry.Get(pluginID)
	if !ok {
		return RegisteredPlugin{}, fmt.Errorf("%w: %s", ErrPluginNotFound, pluginID)
	}
	if params != nil {
		encoded, err := json.Marshal(params)
		if err != nil {
			return RegisteredPlugin{}, err
		}
		if len(encoded) > reg.Manifest.Limits.QueueBytes {
			return RegisteredPlugin{}, fmt.Errorf("%w: payload %d > %d",
				ErrQueueLimitExceeded, len(encoded), reg.Manifest.Limits.QueueBytes)
		}
	}
	return reg, nil
}

func wrapPluginCall(shared bool, pluginID, method string, params any) (string, any) {
	if !shared {
		return method, params
	}
	return methodSharedDispatch, map[string]any{
		"pluginId": pluginID,
		"method":   method,
		"params":   params,
	}
}

func (h *Host) callPlugin(
	ctx context.Context,
	proc *nodeHostProcess,
	pluginID string,
	method string,
	params any,
	outResult any,
) error {
	m, p := wrapPluginCall(proc.shared, pluginID, method, params)
	return proc.conn.Call(ctx, m, p, outResult)
}

func (h *Host) notifyPlugin(
	proc *nodeHostProcess,
	pluginID string,
	method string,
	params any,
) error {
	m, p := wrapPluginCall(proc.shared, pluginID, method, params)
	return proc.conn.Notify(context.Background(), m, p)
}

func (h *Host) drainStderr(proc *nodeHostProcess, r io.ReadCloser) {
	defer close(proc.stderrDone)
	defer func() { _ = r.Close() }()
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 16*1024), 256*1024)
	for scanner.Scan() {
		if h.onLog != nil {
			h.onLog(proc.key, scanner.Text())
		}
	}
}

func (h *Host) ensureRecordLocked(pluginID string, maxConc int) *pluginRecord {
	rec, ok := h.plugins[pluginID]
	if !ok {
		if maxConc <= 0 {
			maxConc = rpcv1.DefaultConcurrentRequests
		}
		rec = &pluginRecord{
			state:    StateRegistered,
			inFlight: make(chan struct{}, maxConc),
		}
		h.plugins[pluginID] = rec
	}
	return rec
}

func cleanupRunnerFile(path string) {
	if path != "" {
		_ = os.Remove(path)
	}
}
