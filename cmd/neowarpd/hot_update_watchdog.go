package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/platform/pathguard"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/platform/sxs"
	"github.com/Rycen7822/NeoWarp/protocol/channelv1"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

// WatchdogPluginSwap describes one external channel plugin executable replaced during hot-swap.
type WatchdogPluginSwap struct {
	ChannelID    string `json:"channel_id"`
	SourceExe    string `json:"source_exe"`
	TargetExe    string `json:"target_exe"`
	SourceSHA256 string `json:"source_sha256,omitempty"`
}

// HotSwapWatchdogPlan configures an unattended transactional daemon + plugin hot-update.
type HotSwapWatchdogPlan struct {
	AppRoot           string               `json:"app_root"`
	DataDir           string               `json:"data_dir"`
	Pipe              string               `json:"pipe,omitempty"`
	Socket            string               `json:"socket,omitempty"`
	NewVersion        string               `json:"new_version"`
	NewDaemonExe      string               `json:"new_daemon_exe"`
	NewDaemonSHA256   string               `json:"new_daemon_sha256,omitempty"`
	PluginSwaps       []WatchdogPluginSwap `json:"plugin_swaps,omitempty"`
	RequireChannels   []string             `json:"require_channels,omitempty"`
	InitialDelayMs    int                  `json:"initial_delay_ms,omitempty"`
	IdleWaitTimeoutMs int                  `json:"idle_wait_timeout_ms,omitempty"`
	HealthTimeoutMs   int                  `json:"health_timeout_ms,omitempty"`
	StabilityDwellMs  int                  `json:"stability_dwell_ms,omitempty"`
	PollIntervalMs    int                  `json:"poll_interval_ms,omitempty"`
	StatusPath        string               `json:"status_path"`
}

// HotSwapWatchdogStatus is atomically persisted to StatusPath across all watchdog phases.
type HotSwapWatchdogStatus struct {
	Phase              string            `json:"phase"`
	PID                int               `json:"pid"`
	StartedAt          string            `json:"started_at"`
	UpdatedAt          string            `json:"updated_at"`
	CompletedAt        string            `json:"completed_at,omitempty"`
	PrevVersion        string            `json:"prev_version,omitempty"`
	NewVersion         string            `json:"new_version,omitempty"`
	PrevDaemonHash     string            `json:"prev_daemon_hash,omitempty"`
	NewDaemonHash      string            `json:"new_daemon_hash,omitempty"`
	ObservedDaemonHash string            `json:"observed_daemon_hash,omitempty"`
	ChannelStates      map[string]string `json:"channel_states,omitempty"`
	PluginBackups      map[string]string `json:"plugin_backups,omitempty"`
	RolledBack         bool              `json:"rolled_back,omitempty"`
	RollbackOK         bool              `json:"rollback_ok,omitempty"`
	Error              string            `json:"error,omitempty"`
}

type watchdogSpawnedProc interface {
	PID() int
	Alive() bool
	Kill() error
}

type watchdogOps struct {
	now               func() time.Time
	sleep             func(context.Context, time.Duration) error
	checkDaemonBin    func(ctx context.Context, exePath, dataDir string) error
	checkPluginBin    func(ctx context.Context, exePath string) error
	queryStatus       func(ctx context.Context) (rpcv1.DaemonStatusResult, error)
	listChannels      func(ctx context.Context) ([]rpcv1.ChannelSummary, error)
	drainDaemon       func(ctx context.Context, force bool) (rpcv1.DaemonDrainResult, error)
	spawnDaemon       func(ctx context.Context, exePath string) (watchdogSpawnedProc, error)
	switchSXSVersion  func(appRoot, version string) error
	readCurrentSXS    func(appRoot string) (sxs.CurrentPointer, error)
	fileSHA256        func(path string) (string, error)
	swapFileWithPrev  func(srcPath, targetPath string) (backupPath string, err error)
	restoreBackupFile func(backupPath, targetPath string) error
}

type osWatchdogProc struct {
	cmd  *exec.Cmd
	done chan struct{}
}

func (p *osWatchdogProc) PID() int {
	if p == nil || p.cmd == nil || p.cmd.Process == nil {
		return 0
	}
	return p.cmd.Process.Pid
}

func (p *osWatchdogProc) Alive() bool {
	if p == nil || p.done == nil {
		return false
	}
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

func (p *osWatchdogProc) Kill() error {
	if p == nil || p.cmd == nil || p.cmd.Process == nil {
		return nil
	}
	return p.cmd.Process.Kill()
}

func runHotSwapWatchdogCLI(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("hot-swap-watchdog", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var planPath string
	var detach bool
	fs.StringVar(&planPath, "plan", "", "path to HotSwapWatchdogPlan JSON file")
	fs.BoolVar(&detach, "detach", false, "run preflight then spawn detached watchdog process")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(planPath) == "" {
		_, _ = fmt.Fprintln(stderr, "hot-swap-watchdog: --plan is required")
		return 2
	}
	raw, err := os.ReadFile(planPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "hot-swap-watchdog: read plan: %v\n", err)
		return 1
	}
	var plan HotSwapWatchdogPlan
	if err := json.Unmarshal(raw, &plan); err != nil {
		_, _ = fmt.Fprintf(stderr, "hot-swap-watchdog: parse plan: %v\n", err)
		return 2
	}
	ctx := context.Background()
	ops := newDefaultWatchdogOps(plan)
	if detach {
		st, prepErr := preflightHotSwapWatchdog(ctx, plan, ops)
		if prepErr != nil {
			st.Phase = "failed"
			st.Error = prepErr.Error()
			st.CompletedAt = ops.now().UTC().Format(time.RFC3339)
			_ = writeWatchdogStatus(plan.StatusPath, st)
			_, _ = fmt.Fprintf(stderr, "hot-swap-watchdog preflight failed: %v\n", prepErr)
			return 1
		}
		exe, exeErr := os.Executable()
		if exeErr != nil {
			_, _ = fmt.Fprintf(stderr, "hot-swap-watchdog: resolve exe: %v\n", exeErr)
			return 1
		}
		absPlan, absErr := filepath.Abs(planPath)
		if absErr == nil {
			planPath = absPlan
		}
		cmd := exec.Command(exe, "hot-swap-watchdog", "--plan", planPath)
		procutil.PrepareDetached(cmd)
		cmd.Stdin = nil
		cmd.Stdout = nil
		cmd.Stderr = nil
		if logFile, logErr := procutil.OpenBoundedStderrLog(plan.DataDir, "hot-swap-watchdog.stderr.log", 1<<20); logErr == nil && logFile != nil {
			cmd.Stderr = logFile
			defer func() { _ = logFile.Close() }()
		}
		if startErr := cmd.Start(); startErr != nil {
			_, _ = fmt.Fprintf(stderr, "hot-swap-watchdog: spawn detached: %v\n", startErr)
			return 1
		}
		st.Phase = "armed"
		st.PID = cmd.Process.Pid
		st.UpdatedAt = ops.now().UTC().Format(time.RFC3339)
		_ = writeWatchdogStatus(plan.StatusPath, st)
		_ = cmd.Process.Release()
		_ = json.NewEncoder(stdout).Encode(map[string]any{
			"armed":       true,
			"pid":         st.PID,
			"status_path": plan.StatusPath,
			"prev_ver":    st.PrevVersion,
			"new_ver":     plan.NewVersion,
		})
		return 0
	}

	st, runErr := runHotSwapWatchdog(ctx, plan, ops)
	_ = json.NewEncoder(stdout).Encode(st)
	if runErr != nil {
		_, _ = fmt.Fprintf(stderr, "hot-swap-watchdog failed: %v\n", runErr)
		return 1
	}
	return 0
}

func resolveWatchdogEndpoint(plan HotSwapWatchdogPlan) (ipc.Endpoint, error) {
	if strings.TrimSpace(plan.Pipe) != "" {
		return ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: strings.TrimSpace(plan.Pipe)}, nil
	}
	if strings.TrimSpace(plan.Socket) != "" {
		return ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: strings.TrimSpace(plan.Socket)}, nil
	}
	return ipc.DefaultEndpoint(plan.DataDir)
}

const (
	watchdogRPCTimeout      = 5 * time.Second
	watchdogDrainRPCTimeout = 10 * time.Second
)

func newDefaultWatchdogOps(plan HotSwapWatchdogPlan) watchdogOps {
	callRPC := func(ctx context.Context, timeout time.Duration, method string, params, out any) error {
		ep, err := resolveWatchdogEndpoint(plan)
		if err != nil {
			return err
		}
		rctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		cli, err := ipc.Dial(rctx, ep, ipc.ClientConfig{})
		if err != nil {
			return err
		}
		defer func() { _ = cli.Close() }()
		return cli.Call(rctx, method, params, out)
	}
	return watchdogOps{
		now: time.Now,
		sleep: func(ctx context.Context, d time.Duration) error {
			if d <= 0 {
				return nil
			}
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-t.C:
				return nil
			}
		},
		checkDaemonBin: smokeCheckDaemonBinary,
		checkPluginBin: smokeCheckChannelPluginBinary,
		queryStatus: func(ctx context.Context) (rpcv1.DaemonStatusResult, error) {
			var res rpcv1.DaemonStatusResult
			err := callRPC(ctx, watchdogRPCTimeout, rpcv1.MethodDaemonStatus, nil, &res)
			return res, err
		},
		listChannels: func(ctx context.Context) ([]rpcv1.ChannelSummary, error) {
			var res rpcv1.ChannelListResult
			err := callRPC(ctx, watchdogRPCTimeout, rpcv1.MethodChannelList, nil, &res)
			return res.Channels, err
		},
		drainDaemon: func(ctx context.Context, force bool) (rpcv1.DaemonDrainResult, error) {
			var res rpcv1.DaemonDrainResult
			mode := "handoff"
			if force {
				mode = "force"
			}
			err := callRPC(ctx, watchdogDrainRPCTimeout, rpcv1.MethodDaemonDrain, rpcv1.DaemonDrainParams{
				TimeoutMs: 5000,
				Mode:      mode,
				Force:     force,
				Wait:      !force,
			}, &res)
			return res, err
		},
		spawnDaemon: func(_ context.Context, exePath string) (watchdogSpawnedProc, error) {
			args := []string{"-data-dir", plan.DataDir, "-keep-alive"}
			if strings.TrimSpace(plan.Pipe) != "" {
				args = append(args, "-pipe", strings.TrimSpace(plan.Pipe))
			} else if strings.TrimSpace(plan.Socket) != "" {
				args = append(args, "-socket", strings.TrimSpace(plan.Socket))
			}
			cmd := exec.Command(exePath, args...)
			procutil.PrepareDetached(cmd)
			cmd.Stdin = nil
			cmd.Stdout = nil
			cmd.Stderr = nil
			if logFile, logErr := procutil.OpenBoundedStderrLog(plan.DataDir, "neowarpd.stderr.log", 2<<20); logErr == nil && logFile != nil {
				cmd.Stderr = logFile
				defer func() { _ = logFile.Close() }()
			}
			if err := cmd.Start(); err != nil {
				return nil, err
			}
			done := make(chan struct{})
			go func() {
				_ = cmd.Wait()
				close(done)
			}()
			return &osWatchdogProc{cmd: cmd, done: done}, nil
		},
		switchSXSVersion: func(appRoot, version string) error {
			_, err := sxs.SwitchVersion(appRoot, version, sxs.SwitchOptions{})
			return err
		},
		readCurrentSXS:    sxs.ReadCurrentPointer,
		fileSHA256:        sxs.FileSHA256,
		swapFileWithPrev:  swapRunningBinaryWithBackup,
		restoreBackupFile: restoreRunningBinaryFromBackup,
	}
}

func smokeCheckDaemonBinary(ctx context.Context, exePath, dataDir string) error {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	args := []string{"-check"}
	if strings.TrimSpace(dataDir) != "" {
		args = append(args, "-data-dir", dataDir)
	}
	cmd := exec.CommandContext(cctx, exePath, args...)
	procutil.HideWindow(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("daemon -check failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	var parsed struct {
		OK bool `json:"ok"`
	}
	if jerr := json.Unmarshal(out, &parsed); jerr != nil || !parsed.OK {
		return fmt.Errorf("daemon -check invalid output: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

func smokeCheckChannelPluginBinary(ctx context.Context, exePath string) error {
	cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, exePath)
	procutil.HideWindow(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start plugin %s: %w", exePath, err)
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()
	reqBytes, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  channelv1.MethodChannelInitialize,
		"params": channelv1.InitializeParams{
			ProtocolVersion: channelv1.ProtocolVersion,
			Client:          "neowarp-watchdog",
		},
	})
	if _, err := stdin.Write(append(reqBytes, '\n')); err != nil {
		return fmt.Errorf("write plugin initialize: %w", err)
	}
	line, err := bufio.NewReader(stdout).ReadBytes('\n')
	if err != nil {
		return fmt.Errorf("read plugin initialize response: %w", err)
	}
	var resp struct {
		Result struct {
			ProtocolVersion int `json:"protocol_version"`
		} `json:"result"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(line, &resp); err != nil {
		return fmt.Errorf("decode plugin initialize response: %w", err)
	}
	if resp.Error != nil {
		return fmt.Errorf("plugin initialize error: %s", resp.Error.Message)
	}
	if resp.Result.ProtocolVersion != channelv1.ProtocolVersion {
		return fmt.Errorf("plugin protocol_version = %d, want %d", resp.Result.ProtocolVersion, channelv1.ProtocolVersion)
	}
	shutBytes, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  channelv1.MethodChannelShutdown,
		"params":  map[string]any{"reason": "watchdog_preflight"},
	})
	_, _ = stdin.Write(append(shutBytes, '\n'))
	_ = stdin.Close()
	return nil
}

func swapRunningBinaryWithBackup(srcPath, targetPath string) (string, error) {
	if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
		return "", err
	}
	data, err := os.ReadFile(srcPath)
	if err != nil {
		return "", fmt.Errorf("read source binary %s: %w", srcPath, err)
	}
	if len(data) == 0 {
		return "", fmt.Errorf("source binary %s is empty", srcPath)
	}
	tmpPath := fmt.Sprintf("%s.new.%d", targetPath, time.Now().UnixNano())
	if err := os.WriteFile(tmpPath, data, 0o755); err != nil {
		return "", fmt.Errorf("stage temp binary %s: %w", tmpPath, err)
	}
	backupPath := ""
	if _, statErr := os.Stat(targetPath); statErr == nil {
		cand := targetPath + ".prev"
		_ = os.Remove(cand)
		if rerr := os.Rename(targetPath, cand); rerr != nil {
			cand = fmt.Sprintf("%s.prev.%d", targetPath, time.Now().UnixNano())
			if rerr2 := os.Rename(targetPath, cand); rerr2 != nil {
				_ = os.Remove(tmpPath)
				return "", fmt.Errorf("backup running binary %s: %w", targetPath, rerr2)
			}
		}
		backupPath = cand
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		_ = os.Remove(tmpPath)
		if backupPath != "" {
			_ = os.Rename(backupPath, targetPath)
		}
		return "", fmt.Errorf("install new binary %s: %w", targetPath, err)
	}
	return backupPath, nil
}

func restoreRunningBinaryFromBackup(backupPath, targetPath string) error {
	if strings.TrimSpace(backupPath) == "" {
		return nil
	}
	data, err := os.ReadFile(backupPath)
	if err != nil {
		return fmt.Errorf("read backup binary %s: %w", backupPath, err)
	}
	tmpPath := fmt.Sprintf("%s.restore.%d", targetPath, time.Now().UnixNano())
	if err := os.WriteFile(tmpPath, data, 0o755); err != nil {
		return err
	}
	if _, statErr := os.Stat(targetPath); statErr == nil {
		badPath := fmt.Sprintf("%s.bad.%d", targetPath, time.Now().UnixNano())
		if rerr := os.Rename(targetPath, badPath); rerr != nil {
			_ = os.Remove(tmpPath)
			return fmt.Errorf("move bad binary aside %s: %w", targetPath, rerr)
		}
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func writeWatchdogStatus(statusPath string, st HotSwapWatchdogStatus) error {
	if strings.TrimSpace(statusPath) == "" {
		return nil
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return pathguard.WriteFileAtomic(statusPath, append(raw, '\n'), 0o644)
}

func preflightHotSwapWatchdog(
	ctx context.Context,
	plan HotSwapWatchdogPlan,
	ops watchdogOps,
) (HotSwapWatchdogStatus, error) {
	now := ops.now().UTC().Format(time.RFC3339)
	st := HotSwapWatchdogStatus{
		Phase:         "preflight",
		PID:           os.Getpid(),
		StartedAt:     now,
		UpdatedAt:     now,
		NewVersion:    strings.TrimSpace(plan.NewVersion),
		NewDaemonHash: strings.ToLower(strings.TrimSpace(plan.NewDaemonSHA256)),
		ChannelStates: make(map[string]string),
		PluginBackups: make(map[string]string),
	}
	if strings.TrimSpace(plan.NewDaemonExe) == "" {
		return st, errors.New("new_daemon_exe is required")
	}
	actualHash, err := ops.fileSHA256(plan.NewDaemonExe)
	if err != nil {
		return st, fmt.Errorf("hash new daemon binary: %w", err)
	}
	if st.NewDaemonHash != "" && !strings.EqualFold(st.NewDaemonHash, actualHash) {
		return st, fmt.Errorf("new daemon sha256 mismatch: got %s want %s", actualHash, st.NewDaemonHash)
	}
	st.NewDaemonHash = strings.ToLower(actualHash)

	if err := ops.checkDaemonBin(ctx, plan.NewDaemonExe, plan.DataDir); err != nil {
		return st, err
	}
	for _, ps := range plan.PluginSwaps {
		if strings.TrimSpace(ps.SourceExe) == "" || strings.TrimSpace(ps.TargetExe) == "" {
			return st, fmt.Errorf("invalid plugin swap entry for %q", ps.ChannelID)
		}
		if ps.SourceSHA256 != "" {
			got, herr := ops.fileSHA256(ps.SourceExe)
			if herr != nil {
				return st, fmt.Errorf("hash plugin %s: %w", ps.ChannelID, herr)
			}
			if !strings.EqualFold(got, strings.TrimSpace(ps.SourceSHA256)) {
				return st, fmt.Errorf("plugin %s sha256 mismatch", ps.ChannelID)
			}
		}
		if err := ops.checkPluginBin(ctx, ps.SourceExe); err != nil {
			return st, fmt.Errorf("preflight plugin %s: %w", ps.ChannelID, err)
		}
	}
	if strings.TrimSpace(plan.AppRoot) != "" && strings.TrimSpace(plan.NewVersion) != "" {
		ptr, perr := ops.readCurrentSXS(plan.AppRoot)
		if perr != nil {
			return st, fmt.Errorf("read current.json: %w", perr)
		}
		st.PrevVersion = strings.TrimSpace(ptr.Version)
	}
	if liveSt, serr := ops.queryStatus(ctx); serr == nil {
		st.PrevDaemonHash = strings.ToLower(strings.TrimSpace(liveSt.BinaryHash))
	}
	if chans, cerr := ops.listChannels(ctx); cerr == nil {
		for _, ch := range chans {
			st.ChannelStates[strings.ToLower(strings.TrimSpace(ch.ID))] = strings.ToLower(strings.TrimSpace(ch.State))
		}
	}
	return st, nil
}

func runHotSwapWatchdog(
	ctx context.Context,
	plan HotSwapWatchdogPlan,
	ops watchdogOps,
) (retSt HotSwapWatchdogStatus, retErr error) {
	st, err := preflightHotSwapWatchdog(ctx, plan, ops)
	save := func(phase string) {
		st.Phase = phase
		st.UpdatedAt = ops.now().UTC().Format(time.RFC3339)
		_ = writeWatchdogStatus(plan.StatusPath, st)
	}
	defer func() {
		if r := recover(); r != nil {
			st.Error = fmt.Sprintf("watchdog panic: %v", r)
			st.CompletedAt = ops.now().UTC().Format(time.RFC3339)
			save("failed")
			retSt = st
			retErr = errors.New(st.Error)
		}
	}()
	if err != nil {
		st.Error = err.Error()
		st.CompletedAt = ops.now().UTC().Format(time.RFC3339)
		save("failed")
		return st, err
	}

	pollInterval := time.Duration(plan.PollIntervalMs) * time.Millisecond
	if pollInterval <= 0 {
		pollInterval = 500 * time.Millisecond
	}
	if plan.InitialDelayMs > 0 {
		save("armed")
		if serr := ops.sleep(ctx, time.Duration(plan.InitialDelayMs)*time.Millisecond); serr != nil {
			st.Error = serr.Error()
			save("failed")
			return st, serr
		}
	}

	save("waiting_idle")
	idleTimeout := time.Duration(plan.IdleWaitTimeoutMs) * time.Millisecond
	if idleTimeout <= 0 {
		idleTimeout = 45 * time.Second
	}
	idleDeadline := ops.now().Add(idleTimeout)
	for ops.now().Before(idleDeadline) {
		live, qerr := ops.queryStatus(ctx)
		if qerr != nil {
			break
		}
		if live.ActiveChatTurns == 0 && live.ActiveOrchWorkers == 0 && live.PendingPrompts == 0 {
			break
		}
		if serr := ops.sleep(ctx, pollInterval); serr != nil {
			st.Error = serr.Error()
			save("failed")
			return st, serr
		}
	}

	prevDaemonExe := ""
	if strings.TrimSpace(plan.AppRoot) != "" && st.PrevVersion != "" {
		prevDaemonExe = filepath.Join(plan.AppRoot, "versions", st.PrevVersion, filepath.Base(plan.NewDaemonExe))
	}

	save("backing_up")
	swappedPlugins := make([]WatchdogPluginSwap, 0, len(plan.PluginSwaps))
	for _, ps := range plan.PluginSwaps {
		bak, berr := ops.swapFileWithPrev(ps.SourceExe, ps.TargetExe)
		if berr != nil {
			for i := len(swappedPlugins) - 1; i >= 0; i-- {
				prevSwap := swappedPlugins[i]
				_ = ops.restoreBackupFile(st.PluginBackups[prevSwap.ChannelID], prevSwap.TargetExe)
			}
			st.Error = berr.Error()
			st.CompletedAt = ops.now().UTC().Format(time.RFC3339)
			save("failed")
			return st, berr
		}
		st.PluginBackups[ps.ChannelID] = bak
		swappedPlugins = append(swappedPlugins, ps)
	}

	save("swapping")
	switchedSXS := false
	if strings.TrimSpace(plan.AppRoot) != "" && strings.TrimSpace(plan.NewVersion) != "" &&
		st.PrevVersion != plan.NewVersion {
		if serr := ops.switchSXSVersion(plan.AppRoot, plan.NewVersion); serr != nil {
			for i := len(swappedPlugins) - 1; i >= 0; i-- {
				prevSwap := swappedPlugins[i]
				_ = ops.restoreBackupFile(st.PluginBackups[prevSwap.ChannelID], prevSwap.TargetExe)
			}
			st.Error = fmt.Errorf("switch sxs version: %w", serr).Error()
			st.CompletedAt = ops.now().UTC().Format(time.RFC3339)
			save("failed")
			return st, serr
		}
		switchedSXS = true
	}

	_, _ = ops.drainDaemon(ctx, false)
	_ = ops.sleep(ctx, min(pollInterval, 400*time.Millisecond))

	spawned, spawnErr := ops.spawnDaemon(ctx, plan.NewDaemonExe)
	healthTimeout := time.Duration(plan.HealthTimeoutMs) * time.Millisecond
	if healthTimeout <= 0 {
		healthTimeout = 20 * time.Second
	}
	dwell := time.Duration(plan.StabilityDwellMs) * time.Millisecond
	if dwell <= 0 {
		dwell = 2 * time.Second
	}

	save("verifying")
	verifyErr := spawnErr
	if verifyErr == nil {
		verifyErr = verifyWatchdogHealth(ctx, &st, plan, ops, spawned, healthTimeout, dwell, pollInterval)
	}
	if verifyErr == nil {
		st.CompletedAt = ops.now().UTC().Format(time.RFC3339)
		save("succeeded")
		return st, nil
	}

	st.Error = verifyErr.Error()
	st.RolledBack = true
	save("rolling_back")

	_, _ = ops.drainDaemon(ctx, true)
	if spawned != nil && spawned.Alive() {
		_ = spawned.Kill()
	}
	if switchedSXS && st.PrevVersion != "" {
		_ = ops.switchSXSVersion(plan.AppRoot, st.PrevVersion)
	}
	for i := len(swappedPlugins) - 1; i >= 0; i-- {
		ps := swappedPlugins[i]
		_ = ops.restoreBackupFile(st.PluginBackups[ps.ChannelID], ps.TargetExe)
	}
	_ = ops.sleep(ctx, min(pollInterval, 400*time.Millisecond))

	rollbackOK := false
	if prevDaemonExe != "" {
		prevProc, perr := ops.spawnDaemon(ctx, prevDaemonExe)
		if perr == nil {
			rbPlan := plan
			rbPlan.NewDaemonSHA256 = st.PrevDaemonHash
			rbSt := st
			rbSt.NewDaemonHash = st.PrevDaemonHash
			if rerr := verifyWatchdogHealth(ctx, &rbSt, rbPlan, ops, prevProc, healthTimeout, min(dwell, pollInterval), pollInterval); rerr == nil {
				st.ChannelStates = rbSt.ChannelStates
				st.ObservedDaemonHash = rbSt.ObservedDaemonHash
				rollbackOK = true
			}
		}
	}
	st.RollbackOK = rollbackOK
	st.CompletedAt = ops.now().UTC().Format(time.RFC3339)
	save("rolled_back")
	return st, verifyErr
}

func verifyWatchdogHealth(
	ctx context.Context,
	st *HotSwapWatchdogStatus,
	plan HotSwapWatchdogPlan,
	ops watchdogOps,
	spawned watchdogSpawnedProc,
	timeout, dwell, pollInterval time.Duration,
) error {
	checkOnce := func() error {
		live, err := ops.queryStatus(ctx)
		if err != nil {
			if spawned != nil && !spawned.Alive() {
				return fmt.Errorf("spawned daemon exited unexpectedly: %w", err)
			}
			return fmt.Errorf("daemon.status unreachable: %w", err)
		}
		obsHash := strings.ToLower(strings.TrimSpace(live.BinaryHash))
		st.ObservedDaemonHash = obsHash
		if st.NewDaemonHash != "" && !strings.EqualFold(obsHash, st.NewDaemonHash) {
			if spawned != nil && !spawned.Alive() {
				return fmt.Errorf("spawned daemon exited; daemon hash mismatch: observed=%s want=%s", obsHash, st.NewDaemonHash)
			}
			return fmt.Errorf("daemon hash mismatch: observed=%s want=%s", obsHash, st.NewDaemonHash)
		}
		chans, cerr := ops.listChannels(ctx)
		if cerr != nil {
			return fmt.Errorf("channel.list unreachable: %w", cerr)
		}
		stateByID := make(map[string]string, len(chans))
		for _, ch := range chans {
			stateByID[strings.ToLower(strings.TrimSpace(ch.ID))] = strings.ToLower(strings.TrimSpace(ch.State))
		}
		st.ChannelStates = stateByID
		for _, reqID := range plan.RequireChannels {
			cid := strings.ToLower(strings.TrimSpace(reqID))
			if cid == "" {
				continue
			}
			if stateByID[cid] != string(channelv1.StateConnected) {
				return fmt.Errorf("channel %s state=%q, want connected", cid, stateByID[cid])
			}
		}
		return nil
	}

	deadline := ops.now().Add(timeout)
	var lastErr error
	for {
		lastErr = checkOnce()
		if lastErr == nil {
			if dwell > 0 {
				if serr := ops.sleep(ctx, dwell); serr != nil {
					return serr
				}
				if err := checkOnce(); err != nil {
					lastErr = err
				} else {
					return nil
				}
			} else {
				return nil
			}
		}
		if !ops.now().Before(deadline) {
			return lastErr
		}
		if serr := ops.sleep(ctx, pollInterval); serr != nil {
			return serr
		}
	}
}
