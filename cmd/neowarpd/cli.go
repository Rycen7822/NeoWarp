package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/core/bots/control"
	"github.com/Rycen7822/NeoWarp/core/bots/items"
	"github.com/Rycen7822/NeoWarp/core/controlspec"
	"github.com/Rycen7822/NeoWarp/core/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

type cliTargetConfig struct {
	Pipe    string
	Socket  string
	DataDir string
	Timeout time.Duration
	JSON    bool
}

func isTargetValueFlag(name string) bool {
	switch name {
	case "pipe", "socket", "data-dir", "timeout":
		return true
	default:
		return false
	}
}

func parseOptionalBoolNext(args []string, i int) (bool, bool) {
	if i+1 >= len(args) {
		return false, false
	}
	b, err := strconv.ParseBool(args[i+1])
	if err != nil {
		return false, false
	}
	return b, true
}

func isControlPlaneSubcommand(args []string) bool {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return false
		}
		if strings.HasPrefix(arg, "-") {
			name, _, hasEq := splitFlagToken(arg)
			if !hasEq {
				if isTargetValueFlag(name) && i+1 < len(args) {
					i++
				} else if name == "json" {
					if _, consumed := parseOptionalBoolNext(args, i); consumed {
						i++
					}
				}
			}
			continue
		}
		switch arg {
		case "bot", "worker", "orchestration", "file",
			"warehouse", "canvas", "board", "feed",
			"terminal", "tab", "view", "ui", "workspace", "chat", "approval",
			"agent-context", "skills", "daemon", "hot-update":
			return true
		default:
			return false
		}
	}
	return false
}

func runControlPlaneCLI(args []string, stdout, stderr io.Writer) int {
	target, rest, err := extractGlobalTargetFlags(args)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "neowarpd cli error: %v\n", err)
		return 2
	}
	if len(rest) == 0 {
		_, _ = fmt.Fprintln(stderr, "usage: neowarpd <command> [subcommand] [flags]")
		return 2
	}
	domainCmd := rest[0]
	subArgs := rest[1:]
	if domainCmd == "agent-context" || domainCmd == "skills" {
		return runDiscoveryCLI(domainCmd, subArgs, target, stdout, stderr)
	}
	method, params, err := buildControlPlaneCall(domainCmd, subArgs, &target, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "neowarpd %s error: %v\n", domainCmd, err)
		return 2
	}

	timeout := target.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	result, err := callControlPlaneWithHandoffRetry(ctx, target, method, params, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "neowarpd %s failed: %v\n", method, err)
		return 1
	}
	var pretty any
	if len(result) > 0 && json.Unmarshal(result, &pretty) == nil {
		enc := json.NewEncoder(stdout)
		if target.JSON {
			enc.SetIndent("", "  ")
		}
		_ = enc.Encode(pretty)
		return 0
	}
	_, _ = fmt.Fprintln(stdout, "{}")
	return 0
}

const cliHandoffRetryWindow = 8 * time.Second

func callControlPlaneWithHandoffRetry(
	ctx context.Context,
	target cliTargetConfig,
	method string,
	params any,
	stderr io.Writer,
) (json.RawMessage, error) {
	startedAt := time.Now()
	prepared := prepareCLIIdempotentParams(method, params)
	origWaitMS := extractCLIWaitTimeoutMS(method, prepared)

	var retryWindowStart time.Time
	inHandoffRecovery := false
	backoff := 50 * time.Millisecond
	waitRetry := func(lastErr error) error {
		if time.Since(retryWindowStart) >= cliHandoffRetryWindow {
			return lastErr
		}
		if !sleepCLIContext(ctx, backoff) {
			return ctx.Err()
		}
		backoff = min(backoff*2, 300*time.Millisecond)
		return nil
	}

	for {
		var (
			client  *ipc.Client
			spawned bool
			dialErr error
		)
		if inHandoffRecovery {
			client, dialErr = dialOnceControlPlane(ctx, target, stderr)
		} else {
			client, spawned, dialErr = dialOrSpawnControlPlane(ctx, target, stderr)
		}
		if dialErr != nil {
			if !inHandoffRecovery || ctx.Err() != nil ||
				errors.Is(dialErr, context.Canceled) || errors.Is(dialErr, context.DeadlineExceeded) ||
				strings.Contains(dialErr.Error(), controlspec.PluginDisabledNotice) {
				return nil, dialErr
			}
			if err := waitRetry(dialErr); err != nil {
				return nil, err
			}
			continue
		}

		if spawned && callNeedsDesktopBridge(method, prepared) {
			waitForDesktopAttachment(ctx, client, 3*time.Second)
		}

		attemptParams := adjustCLIWaitTimeout(method, prepared, origWaitMS, startedAt)
		var result json.RawMessage
		callErr := client.Call(ctx, method, attemptParams, &result)
		_ = client.Close()
		if callErr == nil {
			return result, nil
		}
		if ctx.Err() != nil {
			return nil, callErr
		}
		draining := isCLIDrainingRPCError(callErr)
		disconnected := !draining && isCLITransientDisconnectError(callErr)
		if !draining && !(disconnected && isCLISafeRetryOnDisconnect(method, prepared)) {
			return nil, callErr
		}
		if !inHandoffRecovery {
			inHandoffRecovery = true
			retryWindowStart = time.Now()
		}
		if err := waitRetry(callErr); err != nil {
			return nil, err
		}
	}
}

func sleepCLIContext(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func newCLIAutoMutationID() string {
	var raw [12]byte
	_, _ = rand.Read(raw[:])
	return "cli-auto-" + hex.EncodeToString(raw[:])
}

func isCLIBotOrchMutationMethod(method string) bool {
	switch method {
	case rpcv1.MethodBotOrchRunCreate,
		rpcv1.MethodBotOrchWorkerStart,
		rpcv1.MethodBotOrchSend,
		rpcv1.MethodBotOrchReply,
		rpcv1.MethodBotOrchGateCreate,
		rpcv1.MethodBotOrchGateResolve,
		rpcv1.MethodBotOrchApprove,
		rpcv1.MethodBotOrchDeny:
		return true
	default:
		return false
	}
}

func prepareCLIIdempotentParams(method string, params any) any {
	switch {
	case isCLIBotOrchMutationMethod(method):
		if m, ok := params.(map[string]any); ok {
			if strings.TrimSpace(firstArgString(m, "request_id")) == "" {
				cp := maps.Clone(m)
				cp["request_id"] = newCLIAutoMutationID()
				return cp
			}
		}
	case method == rpcv1.MethodControlExecute:
		if p, ok := params.(controlExecuteParams); ok {
			if strings.HasPrefix(p.Operation, "bot.orchestration.") && !isCLIReadOrWaitControlOp(p.Operation) &&
				strings.TrimSpace(p.ClientMutationID) == "" {
				mutID := newCLIAutoMutationID()
				p.ClientMutationID = mutID
				p.Arguments = maps.Clone(p.Arguments)
				if p.Arguments == nil {
					p.Arguments = map[string]any{}
				}
				if strings.TrimSpace(firstArgString(p.Arguments, "client_mutation_id")) == "" {
					p.Arguments["client_mutation_id"] = mutID
				}
				return p
			}
		}
	}
	return params
}

func extractCLIWaitTimeoutMS(method string, params any) int64 {
	if method == rpcv1.MethodBotOrchCheck {
		if m, ok := params.(map[string]any); ok && argBool(m, "wait") {
			return argInt64(m, "timeout_ms")
		}
	}
	return 0
}

func adjustCLIWaitTimeout(method string, params any, origWaitMS int64, startedAt time.Time) any {
	if method != rpcv1.MethodBotOrchCheck || origWaitMS <= 0 {
		return params
	}
	m, ok := params.(map[string]any)
	if !ok {
		return params
	}
	rem := origWaitMS - time.Since(startedAt).Milliseconds()
	if rem < 1000 {
		rem = 1000
	}
	cp := maps.Clone(m)
	cp["timeout_ms"] = rem
	return cp
}

func isCLIDrainingRPCError(err error) bool {
	var rpcErr *rpcv1.Error
	if errors.As(err, &rpcErr) && rpcErr.Code == rpcv1.CodePluginDraining {
		return true
	}
	return strings.Contains(strings.ToLower(err.Error()), "daemon is draining")
}

func isCLITransientDisconnectError(err error) bool {
	if err == nil {
		return false
	}
	var rpcErr *rpcv1.Error
	if errors.As(err, &rpcErr) && rpcErr.Code == rpcv1.CodeCancelled {
		return true
	}
	if errors.Is(err, ipc.ErrClientClosed) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	low := strings.ToLower(err.Error())
	for _, tok := range []string{
		"broken pipe",
		"pipe has been ended",
		"pipe is being closed",
		"connection reset",
		"eof",
		"client closed",
	} {
		if strings.Contains(low, tok) {
			return true
		}
	}
	return false
}

func isCLIReadOrWaitControlOp(opName string) bool {
	switch opName {
	case "chat.list", "chat.read", "approval.list", "daemon.status",
		"skills.list", "agent.context",
		"bot.orchestration.run_status", "bot.orchestration.inbox", "bot.orchestration.check",
		"bot.orchestration.worker_show", "bot.orchestration.worker_read", "bot.orchestration.worker_list",
		"bot.orchestration.gate_list",
		"canvas.list", "canvas.get", "board.list", "board.get", "warehouse.list", "warehouse.get":
		return true
	default:
		return false
	}
}

func isCLISafeRetryOnDisconnect(method string, params any) bool {
	switch {
	case isCLIBotOrchMutationMethod(method):
		if m, ok := params.(map[string]any); ok {
			return strings.TrimSpace(firstArgString(m, "request_id")) != ""
		}
		return false
	case method == rpcv1.MethodControlExecute:
		p, ok := params.(controlExecuteParams)
		if !ok {
			return false
		}
		if isCLIReadOrWaitControlOp(p.Operation) {
			return true
		}
		return strings.HasPrefix(p.Operation, "bot.orchestration.") && strings.TrimSpace(p.ClientMutationID) != ""
	}
	switch method {
	case rpcv1.MethodDaemonStatus,
		rpcv1.MethodControlCatalog,
		rpcv1.MethodBotOrchCheck,
		rpcv1.MethodBotOrchInbox,
		rpcv1.MethodBotOrchWorkerShow,
		rpcv1.MethodBotOrchWorkerRead,
		rpcv1.MethodBotOrchWorkerList,
		rpcv1.MethodBotOrchGateList,
		methodBotUIPromptList:
		return true
	default:
		return false
	}
}

func extractGlobalTargetFlags(args []string) (cliTargetConfig, []string, error) {
	target := cliTargetConfig{JSON: true}
	var rest []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "-") {
			rest = append(rest, args[i:]...)
			break
		}
		name, val, hasEq := splitFlagToken(arg)
		switch {
		case isTargetValueFlag(name):
			if !hasEq {
				if i+1 >= len(args) {
					return cliTargetConfig{}, nil, fmt.Errorf("missing value for %s", arg)
				}
				i++
				val = args[i]
			}
			if err := applyTargetFlag(&target, name, val); err != nil {
				return cliTargetConfig{}, nil, err
			}
		case name == "json":
			if hasEq {
				b, err := strconv.ParseBool(val)
				if err != nil {
					return cliTargetConfig{}, nil, fmt.Errorf("invalid --json value %q: %w", val, err)
				}
				target.JSON = b
			} else if b, consumed := parseOptionalBoolNext(args, i); consumed {
				target.JSON = b
				i++
			} else {
				target.JSON = true
			}
		default:
			return cliTargetConfig{}, nil, fmt.Errorf("unknown global flag %s", arg)
		}
	}
	return target, rest, nil
}

func applyTargetFlag(target *cliTargetConfig, name, val string) error {
	switch name {
	case "pipe":
		target.Pipe = val
	case "socket":
		target.Socket = val
	case "data-dir":
		target.DataDir = val
	case "timeout":
		d, err := time.ParseDuration(val)
		if err != nil {
			return err
		}
		target.Timeout = d
	}
	return nil
}

func splitFlagToken(tok string) (name, val string, hasEq bool) {
	trimmed := strings.TrimLeft(tok, "-")
	if idx := strings.IndexByte(trimmed, '='); idx >= 0 {
		return trimmed[:idx], trimmed[idx+1:], true
	}
	return trimmed, "", false
}

func bindTargetFlags(fs *flag.FlagSet, target *cliTargetConfig) {
	fs.StringVar(&target.Pipe, "pipe", target.Pipe, "Windows named pipe path override")
	fs.StringVar(&target.Socket, "socket", target.Socket, "Unix domain socket path override")
	fs.StringVar(&target.DataDir, "data-dir", target.DataDir, "persistent daemon data directory")
	fs.DurationVar(&target.Timeout, "timeout", target.Timeout, "RPC request timeout")
	fs.BoolVar(&target.JSON, "json", target.JSON, "emit JSON output")
}

func parseSubFlags(name string, args []string, target *cliTargetConfig, stderr io.Writer, setup func(*flag.FlagSet)) ([]string, error) {
	fs := flag.NewFlagSet("neowarpd "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	bindTargetFlags(fs, target)
	if setup != nil {
		setup(fs)
	}
	reordered := reorderFlagsBeforePositionals(fs, args)
	if err := fs.Parse(reordered); err != nil {
		return nil, err
	}
	return fs.Args(), nil
}

func parseSubFlagsWithID(
	name string,
	args []string,
	target *cliTargetConfig,
	stderr io.Writer,
	idFlag, idUsage string,
	id *string,
	setup func(*flag.FlagSet),
) error {
	pos, err := parseSubFlags(name, args, target, stderr, func(fs *flag.FlagSet) {
		fs.StringVar(id, idFlag, "", idUsage)
		if setup != nil {
			setup(fs)
		}
	})
	if err != nil {
		return err
	}
	if *id == "" && len(pos) > 0 {
		*id = pos[0]
	}
	return nil
}

func reorderFlagsBeforePositionals(fs *flag.FlagSet, args []string) []string {
	var flags, pos []string
	hasEndOfFlags := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			hasEndOfFlags = true
			pos = append(pos, args[i+1:]...)
			break
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			name, _, hasEq := splitFlagToken(arg)
			if name == "json" && !hasEq {
				if _, consumed := parseOptionalBoolNext(args, i); consumed {
					flags = append(flags, arg+"="+args[i+1])
					i++
					continue
				}
			}
			if (name == "open" || name == "start" || name == "refresh") && !hasEq && i+1 < len(args) {
				if strings.EqualFold(args[i+1], "true") || strings.EqualFold(args[i+1], "false") {
					flags = append(flags, arg+"="+strings.ToLower(args[i+1]))
					i++
					continue
				}
			}
			flags = append(flags, arg)
			if !hasEq {
				if f := fs.Lookup(name); f != nil {
					if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); !ok || !bf.IsBoolFlag() {
						if i+1 < len(args) {
							i++
							flags = append(flags, args[i])
						}
					}
				}
			}
			continue
		}
		pos = append(pos, arg)
	}
	if hasEndOfFlags {
		flags = append(flags, "--")
	}
	return append(flags, pos...)
}

var cliSpawnDaemonFn = defaultSpawnCLIDaemon

func dialOnceControlPlane(ctx context.Context, target cliTargetConfig, stderr io.Writer) (*ipc.Client, error) {
	client, err := dialControlPlaneClient(ctx, target, stderr)
	if err != nil {
		return nil, err
	}
	if _, herr := client.Hello(ctx, "neowarpd-cli", version); herr != nil {
		_ = client.Close()
		return nil, herr
	}
	return client, nil
}

func dialOrSpawnControlPlane(
	ctx context.Context,
	target cliTargetConfig,
	stderr io.Writer,
) (*ipc.Client, bool, error) {
	if client, err := dialOnceControlPlane(ctx, target, stderr); err == nil {
		return client, false, nil
	}
	allowed, err := cliAutoSpawnAllowed(ctx, target)
	if err != nil {
		return nil, false, err
	}
	if !allowed {
		return nil, false, errors.New(controlspec.PluginDisabledNotice)
	}
	if err := cliSpawnDaemonFn(target); err != nil {
		return nil, false, err
	}
	deadline := time.Now().Add(3 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		client, derr := dialOnceControlPlane(ctx, target, stderr)
		if derr == nil {
			return client, true, nil
		}
		lastErr = derr
		select {
		case <-ctx.Done():
			return nil, false, ctx.Err()
		case <-time.After(35 * time.Millisecond):
		}
	}
	if lastErr == nil {
		lastErr = errors.New("timed out waiting for spawned neowarpd")
	}
	return nil, false, lastErr
}

func cliAutoSpawnAllowed(ctx context.Context, target cliTargetConfig) (bool, error) {
	if isBotProcessEnv() {
		return true, nil
	}
	dataDir, err := resolveDataDir(target.DataDir)
	if err != nil {
		return false, err
	}
	fs, err := config.NewFileStore(dataDir)
	if err != nil {
		return false, err
	}
	settings, err := fs.Load(ctx)
	if err != nil {
		return false, nil
	}
	return settings.AgentSelfControlPluginEnabled, nil
}

func buildDaemonSpawnCmd(bin string, target cliTargetConfig) (*exec.Cmd, error) {
	dataDir, err := resolveDataDir(target.DataDir)
	if err != nil {
		return nil, err
	}
	args := []string{"-data-dir", dataDir}
	if p := strings.TrimSpace(target.Pipe); p != "" {
		args = append(args, "-pipe", p)
	}
	if s := strings.TrimSpace(target.Socket); s != "" {
		args = append(args, "-socket", s)
	}
	cmd := exec.Command(bin, args...)
	procutil.HideWindow(cmd)
	return cmd, nil
}

func defaultSpawnCLIDaemon(target cliTargetConfig) error {
	bin, err := os.Executable()
	if err != nil || strings.TrimSpace(bin) == "" {
		bin = "neowarpd"
	}
	cmd, err := buildDaemonSpawnCmd(bin, target)
	if err != nil {
		return err
	}
	return cmd.Start()
}

func callNeedsDesktopBridge(method string, params any) bool {
	if method == rpcv1.MethodBotUIAction {
		return true
	}
	if method != rpcv1.MethodControlExecute {
		return false
	}
	if p, ok := params.(controlExecuteParams); ok {
		op, found := controlspec.LookupByName(p.Operation)
		if !found {
			return false
		}
		switch op.Group {
		case "terminal", "tab", "file", "ui", "view":
			return true
		}
	}
	return false
}

func waitForDesktopAttachment(ctx context.Context, client *ipc.Client, maxWait time.Duration) {
	deadline := time.Now().Add(maxWait)
	for time.Now().Before(deadline) {
		var doc controlspec.AgentContextDocument
		if client.Call(ctx, rpcv1.MethodControlCatalog, map[string]any{}, &doc) == nil && doc.DesktopAttached {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func dialControlPlaneClient(ctx context.Context, target cliTargetConfig, stderr io.Writer) (*ipc.Client, error) {
	ep, err := resolveCLIEndpoint(target)
	if err != nil {
		return nil, err
	}
	cfg := ipc.ClientConfig{}
	if stderr != nil {
		cfg.OnNotification = func(method string, params json.RawMessage) {
			if method != rpcv1.MethodBotOrchKeepalive {
				return
			}
			var ev control.KeepaliveEvent
			if json.Unmarshal(params, &ev) == nil && ev.Keepalive {
				_, _ = fmt.Fprintf(stderr, "neowarpd: waiting (%ds elapsed)\n", ev.ElapsedMS/1000)
			}
		}
	}
	return ipc.Dial(ctx, ep, cfg)
}

func resolveCLIEndpoint(target cliTargetConfig) (ipc.Endpoint, error) {
	if strings.TrimSpace(target.Pipe) != "" {
		return ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: strings.TrimSpace(target.Pipe)}, nil
	}
	if strings.TrimSpace(target.Socket) != "" {
		return ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: strings.TrimSpace(target.Socket)}, nil
	}
	if envEP := strings.TrimSpace(os.Getenv("NEOWARP_IPC_ENDPOINT")); envEP != "" {
		if strings.HasPrefix(envEP, `\\.\pipe\`) || runtime.GOOS == "windows" {
			return ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: envEP}, nil
		}
		return ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: envEP}, nil
	}
	dataDir, err := resolveDataDir(target.DataDir)
	if err != nil {
		return ipc.Endpoint{}, err
	}
	return ipc.DefaultEndpoint(dataDir)
}

func buildControlPlaneCall(
	domainCmd string,
	args []string,
	target *cliTargetConfig,
	stderr io.Writer,
) (string, any, error) {
	if len(args) == 0 {
		return "", nil, fmt.Errorf("missing subcommand for %s", domainCmd)
	}
	switch domainCmd {
	case "bot":
		if args[0] == "orchestration" || args[0] == "collab" {
			return buildControlSpecCall(append([]string{"bot"}, args...), target, stderr)
		}
		return buildBotCall(args[0], args[1:], target, stderr)
	case "worker":
		return buildWorkerCall(args[0], args[1:], target, stderr)
	case "orchestration":
		return buildOrchestrationCall(args[0], args[1:], target, stderr)
	case "file":
		return buildFileCall(args[0], args[1:], target, stderr)
	case "warehouse":
		return buildWarehouseCall(args[0], args[1:], target, stderr)
	case "canvas":
		return buildCanvasCall(args[0], args[1:], target, stderr)
	case "board":
		return buildBoardCall(args[0], args[1:], target, stderr)
	case "feed":
		return buildFeedCall(args[0], args[1:], target, stderr)
	case "hot-update":
		if len(args) == 0 {
			return "", nil, errors.New("usage: neowarpd hot-update trigger [--delay-ms <ms>] [--force]")
		}
		return buildHotUpdateCall(args[0], args[1:], target, stderr)
	case "terminal", "tab", "view", "ui", "workspace", "chat", "approval", "daemon":
		return buildControlSpecCall(append([]string{domainCmd}, args...), target, stderr)
	default:
		return "", nil, fmt.Errorf("unsupported command %q", domainCmd)
	}
}

func buildBotCall(sub string, args []string, target *cliTargetConfig, stderr io.Writer) (string, any, error) {
	switch sub {
	case "create":
		var slug, name, agent, model, effort, perm, tpl, soul string
		var allowWorker bool
		if _, err := parseSubFlags("bot create", args, target, stderr, func(fs *flag.FlagSet) {
			fs.StringVar(&slug, "slug", "", "bot slug")
			fs.StringVar(&name, "name", "", "display name")
			fs.StringVar(&agent, "agent", "", "agent kind")
			fs.StringVar(&model, "model", "", "default model")
			fs.StringVar(&effort, "effort", "", "default effort")
			fs.StringVar(&perm, "permission-mode", "ask", "permission mode")
			fs.StringVar(&tpl, "template", "", "starter template id")
			fs.StringVar(&soul, "soul", "", "initial SOUL.md content")
			fs.BoolVar(&allowWorker, "allow-worker-approvals", false, "allow worker approvals")
		}); err != nil {
			return "", nil, err
		}
		return rpcv1.MethodBotCreate, map[string]any{
			"slug": slug, "name": name, "agent": agent, "model": model, "effort": effort,
			"permission_mode": perm, "template_id": tpl, "soul": soul,
			"allow_worker_approvals": allowWorker,
		}, nil
	case "list":
		if _, err := parseSubFlags("bot list", args, target, stderr, nil); err != nil {
			return "", nil, err
		}
		return rpcv1.MethodBotList, map[string]any{}, nil
	case "get":
		var botID string
		if err := parseSubFlagsWithID("bot get", args, target, stderr, "bot", "bot id or slug", &botID, nil); err != nil {
			return "", nil, err
		}
		return rpcv1.MethodBotGet, map[string]any{"bot_id": botID}, nil
	case "update":
		var botID, name, agent, model, perm string
		var paused, setPaused bool
		if err := parseSubFlagsWithID(
			"bot update", args, target, stderr, "bot", "bot id or slug", &botID,
			func(fs *flag.FlagSet) {
				fs.StringVar(&name, "name", "", "display name")
				fs.StringVar(&agent, "agent", "", "agent kind")
				fs.StringVar(&model, "model", "", "default model")
				fs.StringVar(&perm, "permission-mode", "", "permission mode")
				fs.BoolVar(&paused, "paused", false, "pause bot")
				fs.BoolVar(&setPaused, "set-paused", false, "apply --paused value")
			},
		); err != nil {
			return "", nil, err
		}
		payload := map[string]any{"bot_id": botID}
		if name != "" {
			payload["name"] = name
		}
		if agent != "" {
			payload["agent"] = agent
		}
		if model != "" {
			payload["model"] = model
		}
		if perm != "" {
			payload["permission_mode"] = perm
		}
		if setPaused || paused {
			payload["paused"] = paused
		}
		return rpcv1.MethodBotUpdate, payload, nil
	case "delete":
		var botID string
		var removeFiles bool
		if err := parseSubFlagsWithID(
			"bot delete", args, target, stderr, "bot", "bot id or slug", &botID,
			func(fs *flag.FlagSet) {
				fs.BoolVar(&removeFiles, "remove-files", false, "delete local bot folder")
			},
		); err != nil {
			return "", nil, err
		}
		return rpcv1.MethodBotDelete, map[string]any{"bot_id": botID, "remove_files": removeFiles}, nil
	case "suspend":
		var resume bool
		if _, err := parseSubFlags("bot suspend", args, target, stderr, func(fs *flag.FlagSet) {
			fs.BoolVar(&resume, "resume", false, "resume bots runtime instead of suspending")
		}); err != nil {
			return "", nil, err
		}
		return rpcv1.MethodBotRuntimeSuspend, map[string]any{"suspended": !resume}, nil
	case "chats":
		if len(args) == 0 || args[0] != "open" {
			return "", nil, errors.New("usage: neowarpd bot chats open [--bot <id> --chat <id> --focus=false]")
		}
		var botID, chatID, initiator string
		var focus bool
		if _, err := parseSubFlags("bot chats open", args[1:], target, stderr, func(fs *flag.FlagSet) {
			fs.StringVar(&botID, "bot", "", "bot id")
			fs.StringVar(&chatID, "chat", "", "chat session id")
			fs.StringVar(&initiator, "initiator", "", "policy initiator kind")
			fs.BoolVar(&focus, "focus", false, "focus opened chat tab")
		}); err != nil {
			return "", nil, err
		}
		initKind, err := resolveCLIInitiator(initiator)
		if err != nil {
			return "", nil, err
		}
		return rpcv1.MethodBotUIAction, control.UIActionRequest{
			Kind:      control.UIActionBotChatsOpen,
			BotID:     botID,
			ChatID:    chatID,
			Focus:     focus,
			Initiator: initKind,
		}, nil
	case "import":
		var sourceApp, rootDir, archivePath, slug, name, agent, model, expectedSHA string
		var planOnly, detect bool
		if _, err := parseSubFlags("bot import", args, target, stderr, func(fs *flag.FlagSet) {
			fs.StringVar(&sourceApp, "source-app", "", "source app (orca|openclaw|hermes|openbot|folder)")
			fs.StringVar(&rootDir, "root", "", "external bot root directory")
			fs.StringVar(&archivePath, "archive", "", "bot package .tar.gz archive path")
			fs.StringVar(&slug, "slug", "", "target bot slug")
			fs.StringVar(&name, "name", "", "target bot display name")
			fs.StringVar(&agent, "agent", "", "target agent kind")
			fs.StringVar(&model, "model", "", "target default model")
			fs.StringVar(&expectedSHA, "sha256", "", "expected archive SHA-256 hex digest")
			fs.BoolVar(&planOnly, "plan", false, "dry-run import plan without creating bot")
			fs.BoolVar(&detect, "detect", false, "detect local external bot sources")
		}); err != nil {
			return "", nil, err
		}
		if strings.TrimSpace(archivePath) != "" && strings.TrimSpace(rootDir) != "" {
			return "", nil, errors.New("specify either --archive or --root, not both")
		}
		if strings.TrimSpace(archivePath) != "" {
			return rpcv1.MethodBotImportArchive, rpcv1.BotImportArchiveParams{
				ArchivePath:    archivePath,
				Slug:           slug,
				Name:           name,
				Agent:          agent,
				Model:          model,
				ExpectedSHA256: expectedSHA,
			}, nil
		}
		if strings.TrimSpace(rootDir) != "" {
			if planOnly {
				return rpcv1.MethodBotImportPlan, rpcv1.BotImportPlanParams{
					App:     sourceApp,
					Label:   name,
					RootDir: rootDir,
				}, nil
			}
			return rpcv1.MethodBotImportExecute, rpcv1.BotImportExecuteParams{
				App:     sourceApp,
				RootDir: rootDir,
				Slug:    slug,
				Name:    name,
				Agent:   agent,
				Model:   model,
			}, nil
		}
		if detect {
			return rpcv1.MethodBotImportDetect, rpcv1.BotImportDetectParams{}, nil
		}
		return "", nil, errors.New("bot import requires --archive, --root, or --detect")
	case "export":
		var botID, outPath string
		var includeMemory bool
		if err := parseSubFlagsWithID(
			"bot export", args, target, stderr, "bot", "bot id or slug", &botID,
			func(fs *flag.FlagSet) {
				fs.StringVar(&outPath, "out", "", "output .tar.gz archive path")
				fs.BoolVar(&includeMemory, "include-memory", false, "include memory topics in export")
			},
		); err != nil {
			return "", nil, err
		}
		if strings.TrimSpace(botID) == "" || strings.TrimSpace(outPath) == "" {
			return "", nil, errors.New("bot export requires --bot and --out")
		}
		return rpcv1.MethodBotExportPackage, rpcv1.BotExportPackageParams{
			BotID:         botID,
			OutputPath:    outPath,
			IncludeMemory: includeMemory,
		}, nil
	case "item":
		if len(args) == 0 {
			return "", nil, errors.New("missing bot item subcommand")
		}
		return buildBotItemCall(args[0], args[1:], target, stderr)
	case "session":
		if len(args) == 0 || args[0] != "list" {
			return "", nil, errors.New("usage: neowarpd bot session list [--bot <id>] [--running-only] [--updated-within-seconds <n>]")
		}
		var botID string
		var runningOnly bool
		var updatedWithin int64
		if _, err := parseSubFlags("bot session list", args[1:], target, stderr, func(fs *flag.FlagSet) {
			fs.StringVar(&botID, "bot", "", "bot id or slug")
			fs.BoolVar(&runningOnly, "running-only", false, "only running sessions")
			fs.Int64Var(&updatedWithin, "updated-within-seconds", 0, "only sessions active within N seconds")
		}); err != nil {
			return "", nil, err
		}
		payload := map[string]any{}
		if strings.TrimSpace(botID) != "" {
			payload["bot_id"] = strings.TrimSpace(botID)
		}
		if runningOnly {
			payload["running_only"] = true
		}
		if updatedWithin > 0 {
			payload["updated_within_seconds"] = updatedWithin
		}
		return rpcv1.MethodBotSessionList, payload, nil
	default:
		return "", nil, fmt.Errorf("unknown bot subcommand %q", sub)
	}
}

func buildBotItemCall(sub string, args []string, target *cliTargetConfig, stderr io.Writer) (string, any, error) {
	switch sub {
	case "add":
		var botID, title, desc, doneMeans, status, urgency string
		if _, err := parseSubFlags("bot item add", args, target, stderr, func(fs *flag.FlagSet) {
			fs.StringVar(&botID, "bot", "", "bot id")
			fs.StringVar(&title, "title", "", "item title")
			fs.StringVar(&desc, "description", "", "item description")
			fs.StringVar(&doneMeans, "done-means", "", "done criteria")
			fs.StringVar(&status, "status", "in-progress", "initial status")
			fs.StringVar(&urgency, "urgency", "normal", "urgency")
		}); err != nil {
			return "", nil, err
		}
		return rpcv1.MethodBotItemAdd, map[string]any{
			"bot_id": botID, "title": title, "description": desc,
			"done_means": doneMeans, "status": status, "urgency": urgency,
		}, nil
	case "list":
		var botID string
		var includeClosed bool
		var limit int
		if _, err := parseSubFlags("bot item list", args, target, stderr, func(fs *flag.FlagSet) {
			fs.StringVar(&botID, "bot", "", "bot id")
			fs.BoolVar(&includeClosed, "include-closed", false, "include closed items")
			fs.IntVar(&limit, "limit", 50, "max items")
		}); err != nil {
			return "", nil, err
		}
		return rpcv1.MethodBotItemList, map[string]any{
			"bot_id": botID, "include_closed": includeClosed, "limit": limit,
		}, nil
	case "show":
		var uid string
		if err := parseSubFlagsWithID("bot item show", args, target, stderr, "item", "item uid", &uid, nil); err != nil {
			return "", nil, err
		}
		return rpcv1.MethodBotItemShow, map[string]any{"item_uid": uid}, nil
	case "set":
		var uid, status, title, note, comment, reason string
		var expectedVer int64
		var force bool
		if err := parseSubFlagsWithID(
			"bot item set", args, target, stderr, "item", "item uid", &uid,
			func(fs *flag.FlagSet) {
				fs.StringVar(&status, "status", "", "target status")
				fs.StringVar(&title, "title", "", "new title")
				fs.StringVar(&note, "note", "", "waiting note")
				fs.StringVar(&comment, "comment", "", "comment text")
				fs.StringVar(&reason, "reason", "", "reason")
				fs.Int64Var(&expectedVer, "expected-version", 0, "optimistic lock version")
				fs.BoolVar(&force, "force", false, "bypass close guard with reason")
			},
		); err != nil {
			return "", nil, err
		}
		payload := map[string]any{
			"item_uid": uid, "expected_version": expectedVer,
			"note": note, "comment": comment, "reason": reason, "force": force,
		}
		if status != "" {
			payload["status"] = status
		}
		if title != "" {
			payload["title"] = title
		}
		return rpcv1.MethodBotItemSet, payload, nil
	case "comment":
		var uid, text, why string
		if err := parseSubFlagsWithID(
			"bot item comment", args, target, stderr, "item", "item uid", &uid,
			func(fs *flag.FlagSet) {
				fs.StringVar(&text, "text", "", "comment text")
				fs.StringVar(&why, "why", "", "context")
			},
		); err != nil {
			return "", nil, err
		}
		return rpcv1.MethodBotItemComment, map[string]any{"item_uid": uid, "text": text, "why": why}, nil
	case "done":
		var uid, note, reason string
		var expectedVer int64
		var force bool
		if err := parseSubFlagsWithID(
			"bot item done", args, target, stderr, "item", "item uid", &uid,
			func(fs *flag.FlagSet) {
				fs.StringVar(&note, "note", "", "completion note")
				fs.StringVar(&reason, "reason", "", "force reason")
				fs.Int64Var(&expectedVer, "expected-version", 0, "expected version")
				fs.BoolVar(&force, "force", false, "bypass close guard")
			},
		); err != nil {
			return "", nil, err
		}
		return rpcv1.MethodBotItemDone, map[string]any{
			"item_uid": uid, "expected_version": expectedVer, "note": note, "reason": reason, "force": force,
		}, nil
	case "cancel":
		var uid, reason string
		var expectedVer int64
		var force bool
		if err := parseSubFlagsWithID(
			"bot item cancel", args, target, stderr, "item", "item uid", &uid,
			func(fs *flag.FlagSet) {
				fs.StringVar(&reason, "reason", "", "cancellation reason")
				fs.Int64Var(&expectedVer, "expected-version", 0, "expected version")
				fs.BoolVar(&force, "force", false, "bypass close guard")
			},
		); err != nil {
			return "", nil, err
		}
		return rpcv1.MethodBotItemCancel, map[string]any{
			"item_uid": uid, "expected_version": expectedVer, "reason": reason, "force": force,
		}, nil
	case "link":
		var uid, kind, ref, label string
		if err := parseSubFlagsWithID(
			"bot item link", args, target, stderr, "item", "item uid", &uid,
			func(fs *flag.FlagSet) {
				fs.StringVar(&kind, "kind", "", "link kind")
				fs.StringVar(&ref, "ref", "", "link reference")
				fs.StringVar(&label, "label", "", "link label")
			},
		); err != nil {
			return "", nil, err
		}
		return rpcv1.MethodBotItemLink, map[string]any{
			"item_uid": uid,
			"links":    []items.LinkInput{{Kind: items.LinkKind(kind), Ref: ref, Label: label}},
		}, nil
	default:
		return "", nil, fmt.Errorf("unknown bot item subcommand %q", sub)
	}
}

func buildWorkerCall(sub string, args []string, target *cliTargetConfig, stderr io.Writer) (string, any, error) {
	switch sub {
	case "start":
		var botID, runID, itemUID, agent, spec, wtID, reqID string
		var createWT, keepOpen bool
		if _, err := parseSubFlags("worker start", args, target, stderr, func(fs *flag.FlagSet) {
			fs.StringVar(&botID, "bot", "", "bot id")
			fs.StringVar(&runID, "run", "", "orchestration run id")
			fs.StringVar(&itemUID, "item", "", "work item uid")
			fs.StringVar(&agent, "agent", "", "worker agent")
			fs.StringVar(&spec, "spec", "", "worker task spec")
			fs.StringVar(&wtID, "worktree", "", "existing worktree id")
			fs.BoolVar(&createWT, "create-worktree", false, "provision isolated background worktree")
			fs.BoolVar(&keepOpen, "keep-open", false, "disable 2m auto-release")
			fs.StringVar(&reqID, "retry-request", "", "idempotency request id")
		}); err != nil {
			return "", nil, err
		}
		return rpcv1.MethodBotOrchWorkerStart, map[string]any{
			"bot_id": botID, "run_id": runID, "item_uid": itemUID, "agent": agent, "spec": spec,
			"worktree_id": wtID, "create_worktree": createWT, "keep_open": keepOpen, "request_id": reqID,
		}, nil
	case "show":
		var id string
		if err := parseSubFlagsWithID("worker show", args, target, stderr, "dispatch", "dispatch id", &id, nil); err != nil {
			return "", nil, err
		}
		return rpcv1.MethodBotOrchWorkerShow, map[string]any{"dispatch_id": id}, nil
	case "read":
		var id, source string
		var cursor, limit int
		if err := parseSubFlagsWithID(
			"worker read", args, target, stderr, "dispatch", "dispatch id", &id,
			func(fs *flag.FlagSet) {
				fs.StringVar(&source, "source", "auto", "auto|transcript|terminal")
				fs.IntVar(&cursor, "cursor", 0, "byte offset")
				fs.IntVar(&limit, "limit", 32768, "max bytes")
			},
		); err != nil {
			return "", nil, err
		}
		return rpcv1.MethodBotOrchWorkerRead, map[string]any{
			"dispatch_id": id, "source": source, "cursor": cursor, "limit": limit,
		}, nil
	case "list":
		var botID, runID string
		if _, err := parseSubFlags("worker list", args, target, stderr, func(fs *flag.FlagSet) {
			fs.StringVar(&botID, "bot", "", "bot id")
			fs.StringVar(&runID, "run", "", "run id")
		}); err != nil {
			return "", nil, err
		}
		return rpcv1.MethodBotOrchWorkerList, map[string]any{"bot_id": botID, "run_id": runID}, nil
	case "stop", "abandon", "release", "keep-open":
		var id, reqID string
		if err := parseSubFlagsWithID(
			"worker "+sub, args, target, stderr, "dispatch", "dispatch id", &id,
			func(fs *flag.FlagSet) {
				fs.StringVar(&reqID, "retry-request", "", "idempotency request id")
			},
		); err != nil {
			return "", nil, err
		}
		methodMap := map[string]string{
			"stop":      rpcv1.MethodBotOrchWorkerStop,
			"abandon":   rpcv1.MethodBotOrchWorkerAbandon,
			"release":   rpcv1.MethodBotOrchWorkerRelease,
			"keep-open": rpcv1.MethodBotOrchWorkerKeepOpen,
		}
		return methodMap[sub], map[string]any{"dispatch_id": id, "request_id": reqID}, nil
	case "done":
		var id, outcome, subject, body, reqID string
		if err := parseSubFlagsWithID(
			"worker done", args, target, stderr, "dispatch", "dispatch id", &id,
			func(fs *flag.FlagSet) {
				fs.StringVar(&outcome, "outcome", "succeeded", "succeeded|failed")
				fs.StringVar(&subject, "subject", "", "report subject")
				fs.StringVar(&body, "body", "", "non-empty settlement report")
				fs.StringVar(&reqID, "retry-request", "", "idempotency request id")
			},
		); err != nil {
			return "", nil, err
		}
		return rpcv1.MethodBotOrchWorkerDone, map[string]any{
			"dispatch_id": id, "outcome": outcome, "subject": subject, "body": body, "request_id": reqID,
		}, nil
	default:
		return "", nil, fmt.Errorf("unknown worker subcommand %q", sub)
	}
}

func buildOrchestrationCall(sub string, args []string, target *cliTargetConfig, stderr io.Writer) (string, any, error) {
	if strings.HasPrefix(sub, "worker-") {
		return buildWorkerCall(strings.TrimPrefix(sub, "worker-"), args, target, stderr)
	}
	switch sub {
	case "run-create":
		var botID, objective, sessID, reqID string
		if _, err := parseSubFlags("orchestration run-create", args, target, stderr, func(fs *flag.FlagSet) {
			fs.StringVar(&botID, "bot", "", "bot id")
			fs.StringVar(&objective, "objective", "", "run objective")
			fs.StringVar(&sessID, "session", "", "coordinator chat session id")
			fs.StringVar(&reqID, "retry-request", "", "idempotency request id")
		}); err != nil {
			return "", nil, err
		}
		return rpcv1.MethodBotOrchRunCreate, map[string]any{
			"bot_id": botID, "objective": objective, "coordinator_session_id": sessID, "request_id": reqID,
		}, nil
	case "send":
		var runID, from, to, subject, body, msgType, priority, deliveryMode, reqID string
		if _, err := parseSubFlags("orchestration send", args, target, stderr, func(fs *flag.FlagSet) {
			fs.StringVar(&runID, "run", "", "run id")
			fs.StringVar(&from, "from", "", "sender handle")
			fs.StringVar(&to, "to", "", "recipient handle")
			fs.StringVar(&subject, "subject", "", "message subject")
			fs.StringVar(&body, "body", "", "message body")
			fs.StringVar(&msgType, "type", "status", "message type")
			fs.StringVar(&priority, "priority", "normal", "normal|high|urgent")
			fs.StringVar(&deliveryMode, "delivery", "queue", "queue|immediate")
			fs.StringVar(&reqID, "retry-request", "", "idempotency request id")
		}); err != nil {
			return "", nil, err
		}
		return rpcv1.MethodBotOrchSend, map[string]any{
			"run_id": runID, "from_handle": from, "to_handle": to, "subject": subject, "body": body,
			"type": msgType, "priority": priority, "delivery": deliveryMode, "request_id": reqID,
		}, nil
	case "check":
		var runID, mailbox, reqID string
		var peek, all, wait bool
		var waitTimeout time.Duration
		var limit int
		if _, err := parseSubFlags("orchestration check", args, target, stderr, func(fs *flag.FlagSet) {
			fs.StringVar(&runID, "run", "", "run id")
			fs.StringVar(&mailbox, "mailbox", "", "mailbox handle")
			fs.BoolVar(&peek, "peek", false, "peek without consuming")
			fs.BoolVar(&all, "all", false, "include read messages")
			fs.BoolVar(&wait, "wait", false, "block until message arrives")
			fs.DurationVar(&waitTimeout, "wait-timeout", 0, "wait timeout")
			fs.IntVar(&limit, "limit", 50, "max messages")
			fs.StringVar(&reqID, "retry-request", "", "idempotency request id")
		}); err != nil {
			return "", nil, err
		}
		if wait {
			if waitTimeout > 0 {
				minTimeout := waitTimeout + 15*time.Second
				if target.Timeout < minTimeout {
					target.Timeout = minTimeout
				}
			} else if target.Timeout <= 0 {
				target.Timeout = 30 * time.Minute
			}
		}
		return rpcv1.MethodBotOrchCheck, map[string]any{
			"run_id": runID, "mailbox_handle": mailbox, "peek": peek, "all": all,
			"wait": wait, "timeout_ms": waitTimeout.Milliseconds(), "limit": limit, "request_id": reqID,
		}, nil
	case "reply":
		var msgID, from, body, reqID string
		if _, err := parseSubFlags("orchestration reply", args, target, stderr, func(fs *flag.FlagSet) {
			fs.StringVar(&msgID, "message", "", "original message id")
			fs.StringVar(&from, "from", "", "sender handle")
			fs.StringVar(&body, "body", "", "reply body")
			fs.StringVar(&reqID, "retry-request", "", "idempotency request id")
		}); err != nil {
			return "", nil, err
		}
		return rpcv1.MethodBotOrchReply, map[string]any{
			"message_id": msgID, "from_handle": from, "body": body, "request_id": reqID,
		}, nil
	case "inbox":
		var runID, mailbox string
		var limit int
		if _, err := parseSubFlags("orchestration inbox", args, target, stderr, func(fs *flag.FlagSet) {
			fs.StringVar(&runID, "run", "", "run id")
			fs.StringVar(&mailbox, "mailbox", "", "mailbox handle")
			fs.IntVar(&limit, "limit", 50, "max messages")
		}); err != nil {
			return "", nil, err
		}
		return rpcv1.MethodBotOrchInbox, map[string]any{
			"run_id": runID, "mailbox_handle": mailbox, "limit": limit,
		}, nil
	case "gate-create":
		var runID, taskID, from, to, question, reqID string
		if _, err := parseSubFlags("orchestration gate-create", args, target, stderr, func(fs *flag.FlagSet) {
			fs.StringVar(&runID, "run", "", "run id")
			fs.StringVar(&taskID, "task", "", "task id")
			fs.StringVar(&from, "from", "", "sender handle")
			fs.StringVar(&to, "to", "", "recipient handle")
			fs.StringVar(&question, "question", "", "gate question")
			fs.StringVar(&reqID, "retry-request", "", "idempotency request id")
		}); err != nil {
			return "", nil, err
		}
		return rpcv1.MethodBotOrchGateCreate, map[string]any{
			"run_id": runID, "task_id": taskID, "from_handle": from, "to_handle": to,
			"question": question, "request_id": reqID,
		}, nil
	case "gate-resolve":
		var gateID, resolution, by, reqID string
		if _, err := parseSubFlags("orchestration gate-resolve", args, target, stderr, func(fs *flag.FlagSet) {
			fs.StringVar(&gateID, "gate", "", "gate id")
			fs.StringVar(&resolution, "resolution", "", "resolution text")
			fs.StringVar(&by, "by", "", "resolver identity")
			fs.StringVar(&reqID, "retry-request", "", "idempotency request id")
		}); err != nil {
			return "", nil, err
		}
		return rpcv1.MethodBotOrchGateResolve, map[string]any{
			"gate_id": gateID, "resolution": resolution, "resolved_by": by, "request_id": reqID,
		}, nil
	case "gate-list":
		var runID, taskID, status string
		if _, err := parseSubFlags("orchestration gate-list", args, target, stderr, func(fs *flag.FlagSet) {
			fs.StringVar(&runID, "run", "", "run id")
			fs.StringVar(&taskID, "task", "", "task id")
			fs.StringVar(&status, "status", "", "open|resolved")
		}); err != nil {
			return "", nil, err
		}
		return rpcv1.MethodBotOrchGateList, map[string]any{
			"run_id": runID, "task_id": taskID, "status": status,
		}, nil
	case "approve", "deny":
		var botID, dispatchID, approvalID, action, reason, reqID string
		if _, err := parseSubFlags("orchestration "+sub, args, target, stderr, func(fs *flag.FlagSet) {
			fs.StringVar(&botID, "bot", "", "bot id")
			fs.StringVar(&dispatchID, "dispatch", "", "worker dispatch id")
			fs.StringVar(&approvalID, "approval", "", "pending approval id")
			fs.StringVar(&action, "action", "", "policy action kind")
			fs.StringVar(&reason, "reason", "", "decision reason")
			fs.StringVar(&reqID, "retry-request", "", "idempotency request id")
		}); err != nil {
			return "", nil, err
		}
		method := rpcv1.MethodBotOrchApprove
		if sub == "deny" {
			method = rpcv1.MethodBotOrchDeny
		}
		return method, map[string]any{
			"bot_id": botID, "dispatch_id": dispatchID, "approval_id": approvalID,
			"action": action, "reason": reason, "request_id": reqID,
		}, nil
	default:
		return "", nil, fmt.Errorf("unknown orchestration subcommand %q", sub)
	}
}

func isBotProcessEnv() bool {
	return strings.TrimSpace(os.Getenv("NEOWARP_BOT_CLI")) != "" ||
		strings.TrimSpace(os.Getenv("NEOWARP_BOT_ID")) != "" ||
		strings.TrimSpace(os.Getenv("NEOWARP_WORKER_ID")) != "" ||
		strings.TrimSpace(os.Getenv("NEOWARP_BOT_DISPATCH_ID")) != ""
}

func isAgentProcessEnv() bool {
	return isBotProcessEnv() || strings.TrimSpace(os.Getenv("NEOWARP_SESSION_ID")) != ""
}

func resolveCLIInitiator(explicit string) (policy.InitiatorKind, error) {
	agentEnv := isAgentProcessEnv()
	raw := strings.TrimSpace(explicit)
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv("NEOWARP_BOT_INITIATOR"))
	}
	if raw != "" {
		kind := policy.InitiatorKind(raw)
		if !kind.Valid() {
			return "", fmt.Errorf("invalid initiator %q", raw)
		}
		if agentEnv && kind == policy.InitiatorPerson {
			return "", errors.New("agent/bot/worker subprocess cannot claim initiator \"person\"")
		}
		return kind, nil
	}
	if strings.TrimSpace(os.Getenv("NEOWARP_BOT_CLI")) != "" {
		return policy.InitiatorHandoff, nil
	}
	return policy.InitiatorEvent, nil
}

func detectCLIPreset(explicit string) (controlspec.Preset, error) {
	if p := strings.TrimSpace(explicit); p != "" {
		preset := controlspec.Preset(p)
		if !preset.Valid() {
			return "", fmt.Errorf("invalid preset %q", p)
		}
		if preset.IsBotOrPlugin() && !isBotProcessEnv() {
			return "", fmt.Errorf("non-bot caller cannot escalate to preset %q", preset)
		}
		return preset, nil
	}
	if isBotProcessEnv() {
		return controlspec.PresetBot, nil
	}
	if strings.TrimSpace(os.Getenv("NEOWARP_SESSION_ID")) != "" {
		return controlspec.PresetChatAgent, nil
	}
	return controlspec.PresetTerminalCLI, nil
}

func runDiscoveryCLI(
	domainCmd string,
	args []string,
	target cliTargetConfig,
	stdout, stderr io.Writer,
) int {
	var presetFlag, projectID, workspaceID, sessionID, topic string
	var pos []string
	var err error
	if domainCmd == "agent-context" {
		pos, err = parseSubFlags("agent-context", args, &target, stderr, func(fs *flag.FlagSet) {
			fs.StringVar(&presetFlag, "preset", "", "caller preset")
			fs.StringVar(&projectID, "project-id", strings.TrimSpace(os.Getenv("NEOWARP_PROJECT_ID")), "project id")
			fs.StringVar(&workspaceID, "workspace-id", strings.TrimSpace(os.Getenv("NEOWARP_WORKSPACE_ID")), "workspace id")
			fs.StringVar(&sessionID, "session-id", strings.TrimSpace(os.Getenv("NEOWARP_SESSION_ID")), "session id")
		})
	} else {
		if len(args) == 0 {
			_, _ = fmt.Fprintln(stderr, "usage: neowarpd skills <list|get> [topic]")
			return 2
		}
		sub := args[0]
		if sub != "list" && sub != "get" {
			_, _ = fmt.Fprintf(stderr, "neowarpd skills error: unknown subcommand %q (want list|get)\n", sub)
			return 2
		}
		pos, err = parseSubFlags("skills "+sub, args[1:], &target, stderr, func(fs *flag.FlagSet) {
			fs.StringVar(&presetFlag, "preset", "", "caller preset")
			fs.StringVar(&topic, "topic", "", "skill topic")
		})
		if err == nil && sub == "get" && topic == "" && len(pos) > 0 {
			topic = pos[0]
		}
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "neowarpd %s error: %v\n", domainCmd, err)
		return 2
	}
	preset, err := detectCLIPreset(presetFlag)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "neowarpd %s error: %v\n", domainCmd, err)
		return 2
	}
	caps := loadCLICapabilities(target, preset, projectID, workspaceID, sessionID)

	if domainCmd == "agent-context" {
		docBytes, rerr := controlspec.RenderAgentContext(caps)
		if rerr != nil {
			_, _ = fmt.Fprintf(stderr, "neowarpd agent-context failed: %v\n", rerr)
			return 1
		}
		_, _ = fmt.Fprintln(stdout, string(docBytes))
		return 0
	}
	if args[0] == "list" {
		enc := json.NewEncoder(stdout)
		if target.JSON {
			enc.SetIndent("", "  ")
		}
		_ = enc.Encode(map[string]any{"topics": controlspec.AvailableSkillTopics(caps)})
		return 0
	}
	if topic == "" {
		topic = controlspec.DefaultSkillTopic
	}
	md, rerr := controlspec.RenderSkillGuide(topic, caps)
	if rerr != nil {
		_, _ = fmt.Fprintf(stderr, "neowarpd skills get failed: %v\n", rerr)
		return 1
	}
	_, _ = fmt.Fprint(stdout, md)
	return 0
}

func loadCLICapabilities(
	target cliTargetConfig,
	preset controlspec.Preset,
	projectID, workspaceID, sessionID string,
) controlspec.Capabilities {
	probeCtx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	if client, err := dialOnceControlPlane(probeCtx, target, nil); err == nil {
		defer func() { _ = client.Close() }()
		var doc controlspec.AgentContextDocument
		if client.Call(probeCtx, rpcv1.MethodControlCatalog, map[string]any{
			"preset":       string(preset),
			"project_id":   projectID,
			"workspace_id": workspaceID,
			"session_id":   sessionID,
		}, &doc) == nil {
			return doc.Capabilities
		}
	}
	caps := controlspec.Capabilities{
		Version:          version,
		Preset:           preset,
		WSLBridgeEnabled: runtime.GOOS == "windows",
		ProjectID:        projectID,
		WorkspaceID:      workspaceID,
		SessionID:        sessionID,
	}
	if dataDir, err := resolveDataDir(target.DataDir); err == nil {
		if fs, ferr := config.NewFileStore(dataDir); ferr == nil {
			if settings, lerr := fs.Load(context.Background()); lerr == nil {
				caps.BotsEnabled = settings.BotsEnabled
				caps.SelfControlPluginEnabled = settings.AgentSelfControlPluginEnabled
				caps.ExternalClientsEnabled = settings.EffectiveAgentSelfControlExternalClients()
			}
		}
	}
	return caps
}

func buildControlSpecCall(
	tokens []string,
	target *cliTargetConfig,
	stderr io.Writer,
) (string, any, error) {
	op, flagArgs, ok := matchControlSpecCLI(tokens)
	if !ok {
		return "", nil, fmt.Errorf("unknown subcommand %q", strings.Join(tokens, " "))
	}
	if op.Name == "daemon.status" {
		if _, err := parseSubFlags("daemon status", flagArgs, target, stderr, nil); err != nil {
			return "", nil, err
		}
		return rpcv1.MethodDaemonStatus, map[string]any{}, nil
	}

	var presetFlag, initiatorFlag, retryReq, approvalID string
	var replayOnly bool
	strVals := map[string]*string{}
	intVals := map[string]*int{}
	floatVals := map[string]*float64{}
	boolVals := map[string]*bool{}
	objVals := map[string]*string{}
	visited := map[string]bool{}

	props, _ := op.InputSchema["properties"].(map[string]any)
	_, err := parseSubFlags(strings.Join(op.CLIPath, " "), flagArgs, target, stderr, func(fs *flag.FlagSet) {
		fs.StringVar(&presetFlag, "preset", "", "caller preset")
		fs.StringVar(&initiatorFlag, "initiator", "", "policy initiator kind")
		fs.StringVar(&retryReq, "retry-request", "", "idempotency mutation id")
		fs.StringVar(&approvalID, "approval-id", "", "approved confirmation id")
		fs.StringVar(&approvalID, "approval_id", "", "approved confirmation id")
		fs.BoolVar(&replayOnly, "replay-only", false, "replay existing idempotency receipt only")

		for propName, rawDef := range props {
			if propName == "replay_only" || propName == "approval_id" {
				continue
			}
			def, _ := rawDef.(map[string]any)
			typ, _ := def["type"].(string)
			desc, _ := def["description"].(string)
			kebab := strings.ReplaceAll(propName, "_", "-")
			bindNames := []string{kebab}
			if kebab != propName {
				bindNames = append(bindNames, propName)
			}
			switch typ {
			case "string":
				v := new(string)
				strVals[propName] = v
				for _, fn := range bindNames {
					if fs.Lookup(fn) == nil {
						fs.StringVar(v, fn, "", desc)
					}
				}
			case "integer":
				v := new(int)
				intVals[propName] = v
				for _, fn := range bindNames {
					if fs.Lookup(fn) == nil {
						fs.IntVar(v, fn, 0, desc)
					}
				}
			case "number":
				v := new(float64)
				floatVals[propName] = v
				for _, fn := range bindNames {
					if fs.Lookup(fn) == nil {
						fs.Float64Var(v, fn, 0, desc)
					}
				}
			case "boolean":
				v := new(bool)
				boolVals[propName] = v
				for _, fn := range bindNames {
					if fs.Lookup(fn) == nil {
						fs.BoolVar(v, fn, false, desc)
					}
				}
			case "object":
				v := new(string)
				objVals[propName] = v
				for _, fn := range bindNames {
					if fs.Lookup(fn) == nil {
						fs.StringVar(v, fn, "", desc+" (JSON)")
					}
				}
			}
		}
	})
	if err != nil {
		return "", nil, err
	}
	for _, tok := range flagArgs {
		if tok == "--" {
			break
		}
		if strings.HasPrefix(tok, "-") && tok != "-" {
			name, _, _ := splitFlagToken(tok)
			visited[strings.ReplaceAll(name, "-", "_")] = true
		}
	}

	argsMap := map[string]any{}
	for k, v := range strVals {
		if visited[k] || strings.TrimSpace(*v) != "" {
			argsMap[k] = *v
		}
	}
	for k, v := range intVals {
		if visited[k] {
			argsMap[k] = *v
		}
	}
	for k, v := range floatVals {
		if visited[k] {
			argsMap[k] = *v
		}
	}
	for k, v := range boolVals {
		if visited[k] {
			argsMap[k] = *v
		}
	}
	for k, v := range objVals {
		if trimmed := strings.TrimSpace(*v); trimmed != "" {
			var decoded map[string]any
			if jerr := json.Unmarshal([]byte(trimmed), &decoded); jerr != nil {
				return "", nil, fmt.Errorf("invalid JSON for --%s: %w", strings.ReplaceAll(k, "_", "-"), jerr)
			}
			argsMap[k] = decoded
		}
	}
	if retryReq != "" && firstArgString(argsMap, "client_mutation_id") == "" {
		argsMap["client_mutation_id"] = strings.TrimSpace(retryReq)
	}
	if replayOnly {
		argsMap["replay_only"] = true
	}
	if op.Name == "approval.resolve" && approvalID != "" {
		argsMap["approval_id"] = strings.TrimSpace(approvalID)
	}

	if reqs, ok := op.InputSchema["required"].([]string); ok {
		for _, r := range reqs {
			if _, exists := argsMap[r]; !exists {
				return "", nil, fmt.Errorf("%s requires --%s", op.Name, strings.ReplaceAll(r, "_", "-"))
			}
		}
	}

	preset, err := detectCLIPreset(presetFlag)
	if err != nil {
		return "", nil, err
	}
	initKind, err := resolveCLIInitiator(initiatorFlag)
	if err != nil {
		return "", nil, err
	}
	if op.Name == "approval.resolve" && !isAgentProcessEnv() &&
		strings.TrimSpace(initiatorFlag) == "" && strings.TrimSpace(os.Getenv("NEOWARP_BOT_INITIATOR")) == "" {
		initKind = policy.InitiatorPerson
	}
	return rpcv1.MethodControlExecute, controlExecuteParams{
		Operation:        op.Name,
		Arguments:        argsMap,
		Preset:           string(preset),
		Initiator:        string(initKind),
		SessionID:        strings.TrimSpace(os.Getenv("NEOWARP_SESSION_ID")),
		BotID:            strings.TrimSpace(os.Getenv("NEOWARP_BOT_ID")),
		WorkerID:         strings.TrimSpace(os.Getenv("NEOWARP_WORKER_ID")),
		ProjectID:        strings.TrimSpace(os.Getenv("NEOWARP_PROJECT_ID")),
		WorkspaceID:      strings.TrimSpace(os.Getenv("NEOWARP_WORKSPACE_ID")),
		TabID:            strings.TrimSpace(os.Getenv("NEOWARP_TAB_ID")),
		PaneID:           strings.TrimSpace(os.Getenv("NEOWARP_PANE_ID")),
		ClientMutationID: firstArgString(argsMap, "client_mutation_id"),
		ReplayOnly:       replayOnly,
		ApprovalID:       strings.TrimSpace(approvalID),
	}, nil
}

func matchControlSpecCLI(tokens []string) (controlspec.Operation, []string, bool) {
	maxSeg := min(len(tokens), 3)
	for n := maxSeg; n >= 1; n-- {
		if strings.HasPrefix(tokens[n-1], "-") {
			continue
		}
		if op, ok := controlspec.LookupByCLI(tokens[:n]); ok {
			return op, tokens[n:], true
		}
	}
	return controlspec.Operation{}, nil, false
}

func buildFileCall(sub string, args []string, target *cliTargetConfig, stderr io.Writer) (string, any, error) {
	var req control.UIActionRequest
	var initiator, presetFlag, retryReq, approvalID, projectID, workspaceID string
	var replayOnly bool
	var requirePath bool
	var extraFlags func(*flag.FlagSet)

	switch sub {
	case "open":
		req.Kind = control.UIActionFileOpen
		requirePath = true
		extraFlags = func(fs *flag.FlagSet) {
			fs.IntVar(&req.Line, "line", 0, "1-based line")
			fs.IntVar(&req.Column, "column", 0, "1-based column")
		}
	case "diff":
		req.Kind = control.UIActionFileDiff
		requirePath = true
		extraFlags = func(fs *flag.FlagSet) {
			fs.BoolVar(&req.Staged, "staged", false, "show staged diff")
		}
	case "open-changed":
		req.Kind = control.UIActionFileOpenChanged
		extraFlags = func(fs *flag.FlagSet) {
			fs.StringVar(&req.Mode, "mode", "diff", "edit|diff|both")
			fs.BoolVar(&req.Staged, "staged", false, "inspect staged files only")
		}
	default:
		return "", nil, fmt.Errorf("unknown file subcommand %q (want open|diff|open-changed)", sub)
	}

	pos, err := parseSubFlags("file "+sub, args, target, stderr, func(fs *flag.FlagSet) {
		if requirePath {
			fs.StringVar(&req.Path, "path", "", "file path")
		}
		fs.StringVar(&req.BotID, "bot", "", "bot id")
		fs.StringVar(&req.WorktreeRoot, "worktree-root", "", "worktree root directory")
		fs.StringVar(&initiator, "initiator", "", "policy initiator kind")
		fs.StringVar(&presetFlag, "preset", "", "caller preset")
		fs.StringVar(&retryReq, "retry-request", "", "idempotency mutation id")
		fs.BoolVar(&replayOnly, "replay-only", false, "replay existing idempotency receipt only")
		fs.StringVar(&approvalID, "approval-id", "", "approved confirmation id")
		fs.StringVar(&projectID, "project-id", "", "target project id")
		fs.StringVar(&workspaceID, "workspace-id", "", "target workspace id")
		extraFlags(fs)
		fs.BoolVar(&req.Focus, "focus", false, "focus opened tab (default false)")
	})
	if err != nil {
		return "", nil, err
	}
	if requirePath {
		if req.Path == "" && len(pos) > 0 {
			req.Path = pos[0]
		}
		if strings.TrimSpace(req.Path) == "" {
			return "", nil, fmt.Errorf("file %s requires a file path", sub)
		}
	}
	initKind, err := resolveCLIInitiator(initiator)
	if err != nil {
		return "", nil, err
	}
	preset, perr := detectCLIPreset(presetFlag)
	if perr != nil {
		return "", nil, perr
	}
	argsMap := map[string]any{
		"focus": req.Focus,
	}
	if req.Path != "" {
		argsMap["path"] = req.Path
	}
	if req.WorktreeRoot != "" {
		argsMap["worktree_root"] = req.WorktreeRoot
	}
	if req.Line > 0 {
		argsMap["line"] = req.Line
	}
	if req.Column > 0 {
		argsMap["column"] = req.Column
	}
	if req.Staged {
		argsMap["staged"] = true
	}
	if req.Mode != "" {
		argsMap["mode"] = req.Mode
	}
	if projectID != "" {
		argsMap["project_id"] = projectID
	}
	if workspaceID != "" {
		argsMap["workspace_id"] = workspaceID
	}
	if retryReq != "" {
		argsMap["client_mutation_id"] = strings.TrimSpace(retryReq)
	}
	if replayOnly {
		argsMap["replay_only"] = true
	}
	return rpcv1.MethodControlExecute, controlExecuteParams{
		Operation:        string(req.Kind),
		Arguments:        argsMap,
		Preset:           string(preset),
		Initiator:        string(initKind),
		SessionID:        strings.TrimSpace(os.Getenv("NEOWARP_SESSION_ID")),
		BotID:            firstNonEmptyStr(req.BotID, strings.TrimSpace(os.Getenv("NEOWARP_BOT_ID"))),
		WorkerID:         strings.TrimSpace(os.Getenv("NEOWARP_WORKER_ID")),
		ProjectID:        strings.TrimSpace(os.Getenv("NEOWARP_PROJECT_ID")),
		WorkspaceID:      strings.TrimSpace(os.Getenv("NEOWARP_WORKSPACE_ID")),
		ClientMutationID: strings.TrimSpace(retryReq),
		ReplayOnly:       replayOnly,
		ApprovalID:       strings.TrimSpace(approvalID),
	}, nil
}

const maxCLIOpenUIFileBytes = 256 * 1024

func resolveCLITextOrFile(inlineVal, filePath, inlineFlag, fileFlag string) (string, error) {
	inlineSet := strings.TrimSpace(inlineVal) != ""
	fileSet := strings.TrimSpace(filePath) != ""
	if inlineSet && fileSet {
		return "", fmt.Errorf("specify either --%s or --%s, not both", inlineFlag, fileFlag)
	}
	if !fileSet {
		return inlineVal, nil
	}
	cleanPath := strings.TrimSpace(filePath)
	linfo, err := os.Lstat(cleanPath)
	if err != nil {
		return "", fmt.Errorf("read --%s: %w", fileFlag, err)
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("--%s must not be a symlink", fileFlag)
	}
	if !linfo.Mode().IsRegular() {
		return "", fmt.Errorf("--%s must be a regular file", fileFlag)
	}
	if linfo.Size() > maxCLIOpenUIFileBytes {
		return "", fmt.Errorf("--%s exceeds %d byte limit", fileFlag, maxCLIOpenUIFileBytes)
	}
	f, err := os.Open(cleanPath)
	if err != nil {
		return "", fmt.Errorf("read --%s: %w", fileFlag, err)
	}
	defer func() { _ = f.Close() }()
	finfo, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("read --%s: %w", fileFlag, err)
	}
	if !finfo.Mode().IsRegular() || !os.SameFile(linfo, finfo) {
		return "", fmt.Errorf("--%s changed or is not a regular file", fileFlag)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxCLIOpenUIFileBytes+1))
	if err != nil {
		return "", fmt.Errorf("read --%s: %w", fileFlag, err)
	}
	if len(data) > maxCLIOpenUIFileBytes {
		return "", fmt.Errorf("--%s exceeds %d byte limit", fileFlag, maxCLIOpenUIFileBytes)
	}
	if !utf8.Valid(data) {
		return "", fmt.Errorf("--%s must be valid UTF-8 text", fileFlag)
	}
	return string(data), nil
}

func parseCLITags(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func buildWarehouseCall(sub string, args []string, target *cliTargetConfig, stderr io.Writer) (string, any, error) {
	defaultBot := strings.TrimSpace(os.Getenv("NEOWARP_BOT_ID"))
	switch sub {
	case "list":
		var query, tag, botID string
		if _, err := parseSubFlags("warehouse list", args, target, stderr, func(fs *flag.FlagSet) {
			fs.StringVar(&query, "query", "", "case-insensitive search query")
			fs.StringVar(&tag, "tag", "", "exact tag filter")
			fs.StringVar(&botID, "bot", defaultBot, "bot id")
		}); err != nil {
			return "", nil, err
		}
		return rpcv1.MethodWarehouseList, map[string]any{
			"query": query, "tag": tag, "bot_id": botID,
		}, nil
	case "get":
		var id, botID string
		if err := parseSubFlagsWithID(
			"warehouse get", args, target, stderr, "id", "warehouse template id", &id,
			func(fs *flag.FlagSet) {
				fs.StringVar(&botID, "bot", defaultBot, "bot id")
			},
		); err != nil {
			return "", nil, err
		}
		if strings.TrimSpace(id) == "" {
			return "", nil, errors.New("warehouse get requires template id")
		}
		return rpcv1.MethodWarehouseGet, map[string]any{"id": id, "bot_id": botID}, nil
	case "save":
		defaultSess := strings.TrimSpace(os.Getenv("NEOWARP_SESSION_ID"))
		var id, name, desc, tagsCSV, dataDesc, src, srcFile, fromCanvas, fromBoard, botID, sessID string
		if _, err := parseSubFlags("warehouse save", args, target, stderr, func(fs *flag.FlagSet) {
			fs.StringVar(&id, "id", "", "template slug")
			fs.StringVar(&name, "name", "", "template display name")
			fs.StringVar(&desc, "description", "", "one-line description")
			fs.StringVar(&tagsCSV, "tags", "", "comma-separated tags")
			fs.StringVar(&dataDesc, "data-description", "", "expected data/query bindings hint")
			fs.StringVar(&src, "source", "", "inline OpenUI source")
			fs.StringVar(&srcFile, "source-file", "", "path to UTF-8 OpenUI source file")
			fs.StringVar(&fromCanvas, "from-canvas", "", "copy OpenUI source from canvas id")
			fs.StringVar(&fromBoard, "from-board", "", "copy OpenUI source from board id")
			fs.StringVar(&botID, "bot", defaultBot, "bot id")
			fs.StringVar(&sessID, "session", defaultSess, "session id")
		}); err != nil {
			return "", nil, err
		}
		if strings.TrimSpace(fromCanvas) != "" && strings.TrimSpace(fromBoard) != "" {
			return "", nil, errors.New("specify either --from-canvas or --from-board, not both")
		}
		resolvedSrc, err := resolveCLITextOrFile(src, srcFile, "source", "source-file")
		if err != nil {
			return "", nil, err
		}
		payload := map[string]any{
			"id":               id,
			"name":             name,
			"description":      desc,
			"data_description": dataDesc,
			"openui_source":    resolvedSrc,
			"from_canvas_id":   fromCanvas,
			"from_board_id":    fromBoard,
			"bot_id":           botID,
			"session_id":       sessID,
		}
		if tags := parseCLITags(tagsCSV); len(tags) > 0 {
			payload["tags"] = tags
		}
		return rpcv1.MethodWarehouseSave, payload, nil
	case "delete":
		var id string
		if err := parseSubFlagsWithID("warehouse delete", args, target, stderr, "id", "warehouse template id", &id, nil); err != nil {
			return "", nil, err
		}
		if strings.TrimSpace(id) == "" {
			return "", nil, errors.New("warehouse delete requires template id")
		}
		return rpcv1.MethodWarehouseDelete, map[string]any{"id": id}, nil
	default:
		return "", nil, fmt.Errorf("unknown warehouse subcommand %q (want list|get|save|delete)", sub)
	}
}

func buildCanvasCall(sub string, args []string, target *cliTargetConfig, stderr io.Writer) (string, any, error) {
	defaultBot := strings.TrimSpace(os.Getenv("NEOWARP_BOT_ID"))
	defaultSess := strings.TrimSpace(os.Getenv("NEOWARP_SESSION_ID"))
	switch sub {
	case "list":
		var botID, sessID string
		if _, err := parseSubFlags("canvas list", args, target, stderr, func(fs *flag.FlagSet) {
			fs.StringVar(&botID, "bot", defaultBot, "bot id")
			fs.StringVar(&sessID, "session", defaultSess, "session id")
		}); err != nil {
			return "", nil, err
		}
		return rpcv1.MethodCanvasList, map[string]any{"bot_id": botID, "session_id": sessID}, nil
	case "get":
		var id, botID, sessID string
		if err := parseSubFlagsWithID(
			"canvas get", args, target, stderr, "id", "canvas id", &id,
			func(fs *flag.FlagSet) {
				fs.StringVar(&botID, "bot", defaultBot, "bot id")
				fs.StringVar(&sessID, "session", defaultSess, "session id")
			},
		); err != nil {
			return "", nil, err
		}
		if strings.TrimSpace(id) == "" {
			return "", nil, errors.New("canvas get requires canvas id")
		}
		return rpcv1.MethodCanvasGet, map[string]any{"id": id, "bot_id": botID, "session_id": sessID}, nil
	case "create":
		var id, title, subtitle, fromTpl, src, srcFile, patch, patchFile, boardID, botID, sessID string
		var open bool
		if _, err := parseSubFlags("canvas create", args, target, stderr, func(fs *flag.FlagSet) {
			fs.StringVar(&id, "id", "", "canvas slug")
			fs.StringVar(&title, "title", "", "canvas title")
			fs.StringVar(&subtitle, "subtitle", "", "canvas subtitle")
			fs.StringVar(&fromTpl, "from-warehouse", "", "warehouse template slug")
			fs.StringVar(&src, "source", "", "inline OpenUI source")
			fs.StringVar(&srcFile, "source-file", "", "path to UTF-8 OpenUI source file")
			fs.StringVar(&patch, "patch", "", "inline OpenUI MergePatch")
			fs.StringVar(&patchFile, "patch-file", "", "path to UTF-8 OpenUI MergePatch file")
			fs.StringVar(&boardID, "board", "", "linked board id")
			fs.BoolVar(&open, "open", true, "open canvas panel in desktop")
			fs.StringVar(&botID, "bot", defaultBot, "bot id")
			fs.StringVar(&sessID, "session", defaultSess, "session id")
		}); err != nil {
			return "", nil, err
		}
		resolvedSrc, err := resolveCLITextOrFile(src, srcFile, "source", "source-file")
		if err != nil {
			return "", nil, err
		}
		resolvedPatch, err := resolveCLITextOrFile(patch, patchFile, "patch", "patch-file")
		if err != nil {
			return "", nil, err
		}
		return rpcv1.MethodCanvasCreate, map[string]any{
			"id":             id,
			"bot_id":         botID,
			"session_id":     sessID,
			"title":          title,
			"subtitle":       subtitle,
			"from_warehouse": fromTpl,
			"openui_source":  resolvedSrc,
			"patch":          resolvedPatch,
			"board_id":       boardID,
			"open":           open,
		}, nil
	case "patch":
		var id, patch, patchFile, title, botID, sessID string
		var expectedRev int64
		var open bool
		if err := parseSubFlagsWithID(
			"canvas patch", args, target, stderr, "id", "canvas id", &id,
			func(fs *flag.FlagSet) {
				fs.StringVar(&patch, "patch", "", "inline OpenUI MergePatch")
				fs.StringVar(&patchFile, "patch-file", "", "path to UTF-8 OpenUI MergePatch file")
				fs.StringVar(&title, "title", "", "updated canvas title")
				fs.Int64Var(&expectedRev, "expected-rev", 0, "expected revision")
				fs.BoolVar(&open, "open", true, "open canvas panel in desktop")
				fs.StringVar(&botID, "bot", defaultBot, "bot id")
				fs.StringVar(&sessID, "session", defaultSess, "session id")
			},
		); err != nil {
			return "", nil, err
		}
		if strings.TrimSpace(id) == "" {
			return "", nil, errors.New("canvas patch requires canvas id")
		}
		resolvedPatch, err := resolveCLITextOrFile(patch, patchFile, "patch", "patch-file")
		if err != nil {
			return "", nil, err
		}
		if strings.TrimSpace(resolvedPatch) == "" {
			return "", nil, errors.New("canvas patch requires --patch or --patch-file")
		}
		return rpcv1.MethodCanvasPatch, map[string]any{
			"id":           id,
			"bot_id":       botID,
			"session_id":   sessID,
			"patch":        resolvedPatch,
			"title":        title,
			"expected_rev": expectedRev,
			"open":         open,
		}, nil
	case "undo":
		var id, botID, sessID string
		var open bool
		if err := parseSubFlagsWithID(
			"canvas undo", args, target, stderr, "id", "canvas id", &id,
			func(fs *flag.FlagSet) {
				fs.BoolVar(&open, "open", true, "open canvas panel in desktop")
				fs.StringVar(&botID, "bot", defaultBot, "bot id")
				fs.StringVar(&sessID, "session", defaultSess, "session id")
			},
		); err != nil {
			return "", nil, err
		}
		if strings.TrimSpace(id) == "" {
			return "", nil, errors.New("canvas undo requires canvas id")
		}
		return rpcv1.MethodCanvasUndo, map[string]any{
			"id": id, "bot_id": botID, "session_id": sessID, "open": open,
		}, nil
	case "delete":
		var id, botID, sessID string
		if err := parseSubFlagsWithID(
			"canvas delete", args, target, stderr, "id", "canvas id", &id,
			func(fs *flag.FlagSet) {
				fs.StringVar(&botID, "bot", defaultBot, "bot id")
				fs.StringVar(&sessID, "session", defaultSess, "session id")
			},
		); err != nil {
			return "", nil, err
		}
		if strings.TrimSpace(id) == "" {
			return "", nil, errors.New("canvas delete requires canvas id")
		}
		return rpcv1.MethodCanvasDelete, map[string]any{
			"id": id, "bot_id": botID, "session_id": sessID,
		}, nil
	default:
		return "", nil, fmt.Errorf("unknown canvas subcommand %q (want list|get|create|patch|undo|delete)", sub)
	}
}

func buildBoardCall(sub string, args []string, target *cliTargetConfig, stderr io.Writer) (string, any, error) {
	defaultBot := strings.TrimSpace(os.Getenv("NEOWARP_BOT_ID"))
	switch sub {
	case "list":
		if _, err := parseSubFlags("board list", args, target, stderr, nil); err != nil {
			return "", nil, err
		}
		return rpcv1.MethodBoardList, map[string]any{}, nil
	case "get":
		var id string
		if err := parseSubFlagsWithID("board get", args, target, stderr, "id", "board id", &id, nil); err != nil {
			return "", nil, err
		}
		if strings.TrimSpace(id) == "" {
			return "", nil, errors.New("board get requires board id")
		}
		return rpcv1.MethodBoardGet, map[string]any{"id": id}, nil
	case "pin":
		defaultSess := strings.TrimSpace(os.Getenv("NEOWARP_SESSION_ID"))
		var id, boardFlag, canvasID, fromTpl, src, srcFile, patch, patchFile, title, subtitle, botID, sessID string
		if _, err := parseSubFlags("board pin", args, target, stderr, func(fs *flag.FlagSet) {
			fs.StringVar(&id, "id", "", "board id")
			fs.StringVar(&boardFlag, "board", "", "existing board id to update")
			fs.StringVar(&canvasID, "canvas", "", "canvas id to pin")
			fs.StringVar(&fromTpl, "from-warehouse", "", "warehouse template slug to pin")
			fs.StringVar(&src, "source", "", "inline OpenUI source")
			fs.StringVar(&srcFile, "source-file", "", "path to UTF-8 OpenUI source file")
			fs.StringVar(&patch, "patch", "", "inline OpenUI MergePatch")
			fs.StringVar(&patchFile, "patch-file", "", "path to UTF-8 OpenUI MergePatch file")
			fs.StringVar(&title, "title", "", "board title")
			fs.StringVar(&subtitle, "subtitle", "", "board subtitle")
			fs.StringVar(&botID, "bot", defaultBot, "bot id")
			fs.StringVar(&sessID, "session", defaultSess, "session id")
		}); err != nil {
			return "", nil, err
		}
		if strings.TrimSpace(canvasID) != "" && strings.TrimSpace(fromTpl) != "" {
			return "", nil, errors.New("specify either --canvas or --from-warehouse, not both")
		}
		resolvedSrc, err := resolveCLITextOrFile(src, srcFile, "source", "source-file")
		if err != nil {
			return "", nil, err
		}
		resolvedPatch, err := resolveCLITextOrFile(patch, patchFile, "patch", "patch-file")
		if err != nil {
			return "", nil, err
		}
		return rpcv1.MethodBoardPin, map[string]any{
			"id":             firstNonEmptyStr(id, boardFlag),
			"bot_id":         botID,
			"session_id":     sessID,
			"canvas_id":      canvasID,
			"from_warehouse": fromTpl,
			"title":          title,
			"subtitle":       subtitle,
			"openui_source":  resolvedSrc,
			"patch":          resolvedPatch,
		}, nil
	case "patch":
		defaultSess := strings.TrimSpace(os.Getenv("NEOWARP_SESSION_ID"))
		var id, patch, patchFile, title, sessID string
		var expectedRev int64
		if err := parseSubFlagsWithID(
			"board patch", args, target, stderr, "id", "board id", &id,
			func(fs *flag.FlagSet) {
				fs.StringVar(&patch, "patch", "", "inline OpenUI MergePatch")
				fs.StringVar(&patchFile, "patch-file", "", "path to UTF-8 OpenUI MergePatch file")
				fs.StringVar(&title, "title", "", "updated board title")
				fs.Int64Var(&expectedRev, "expected-rev", 0, "expected revision")
				fs.StringVar(&sessID, "session", defaultSess, "session id")
			},
		); err != nil {
			return "", nil, err
		}
		if strings.TrimSpace(id) == "" {
			return "", nil, errors.New("board patch requires board id")
		}
		resolvedPatch, err := resolveCLITextOrFile(patch, patchFile, "patch", "patch-file")
		if err != nil {
			return "", nil, err
		}
		if strings.TrimSpace(resolvedPatch) == "" {
			return "", nil, errors.New("board patch requires --patch or --patch-file")
		}
		return rpcv1.MethodBoardPatch, map[string]any{
			"id":           id,
			"session_id":   sessID,
			"patch":        resolvedPatch,
			"title":        title,
			"expected_rev": expectedRev,
		}, nil
	case "claim":
		defaultSess := strings.TrimSpace(os.Getenv("NEOWARP_SESSION_ID"))
		var id, sessID string
		var force bool
		if err := parseSubFlagsWithID(
			"board claim", args, target, stderr, "id", "board id", &id,
			func(fs *flag.FlagSet) {
				fs.StringVar(&sessID, "session", defaultSess, "new owner session id")
				fs.BoolVar(&force, "force", false, "force claim even if previous owner exists")
			},
		); err != nil {
			return "", nil, err
		}
		if strings.TrimSpace(id) == "" {
			return "", nil, errors.New("board claim requires board id")
		}
		if force && isBotProcessEnv() {
			return "", nil, errors.New("board claim --force is restricted to human operators")
		}
		return rpcv1.MethodBoardClaim, map[string]any{
			"id":         id,
			"session_id": sessID,
			"force":      force,
		}, nil
	case "unpin":
		defaultSess := strings.TrimSpace(os.Getenv("NEOWARP_SESSION_ID"))
		var id, sessID string
		if err := parseSubFlagsWithID(
			"board unpin", args, target, stderr, "id", "board id", &id,
			func(fs *flag.FlagSet) {
				fs.StringVar(&sessID, "session", defaultSess, "session id")
			},
		); err != nil {
			return "", nil, err
		}
		if strings.TrimSpace(id) == "" {
			return "", nil, errors.New("board unpin requires board id")
		}
		return rpcv1.MethodBoardUnpin, map[string]any{"id": id, "session_id": sessID}, nil
	default:
		return "", nil, fmt.Errorf("unknown board subcommand %q (want list|get|pin|patch|claim|unpin)", sub)
	}
}

func buildFeedCall(sub string, args []string, target *cliTargetConfig, stderr io.Writer) (string, any, error) {
	defaultBot := strings.TrimSpace(os.Getenv("NEOWARP_BOT_ID"))
	defaultSess := strings.TrimSpace(os.Getenv("NEOWARP_SESSION_ID"))
	switch sub {
	case "attach":
		var id, canvasID, botID, sessID, mode, envID, wd, scriptDir, rtEnv string
		var intervalMS, memMB, cpuPct int
		var startNow bool
		pos, err := parseSubFlags("feed attach", args, target, stderr, func(fs *flag.FlagSet) {
			fs.StringVar(&id, "id", "", "feed slug")
			fs.StringVar(&canvasID, "canvas", "", "target canvas id")
			fs.StringVar(&botID, "bot", defaultBot, "bot id")
			fs.StringVar(&sessID, "session", defaultSess, "session id")
			fs.StringVar(&mode, "mode", "rpc", "feed mode (rpc|pull)")
			fs.StringVar(&envID, "env", "", "execution environment")
			fs.StringVar(&wd, "working-dir", "", "working directory")
			fs.StringVar(&scriptDir, "script-dir", "", "source script directory")
			fs.StringVar(&rtEnv, "runtime-env", "", "runtime environment")
			fs.IntVar(&intervalMS, "interval-ms", 2000, "poll interval in ms")
			fs.IntVar(&memMB, "memory-mb", 128, "memory limit in MB")
			fs.IntVar(&cpuPct, "cpu-pct", 10, "CPU limit percent")
			fs.BoolVar(&startNow, "start", true, "start immediately")
		})
		if err != nil {
			return "", nil, err
		}
		if strings.TrimSpace(canvasID) == "" || strings.TrimSpace(id) == "" || len(pos) == 0 {
			return "", nil, errors.New("feed attach requires --canvas, --id, and -- <command...>")
		}
		return rpcv1.MethodFeedAttach, map[string]any{
			"id":          id,
			"canvas_id":   canvasID,
			"bot_id":      botID,
			"session_id":  sessID,
			"mode":        mode,
			"env_id":      envID,
			"working_dir": wd,
			"script_dir":  scriptDir,
			"runtime_env": rtEnv,
			"command":     pos,
			"interval_ms": intervalMS,
			"memory_mb":   memMB,
			"cpu_pct":     cpuPct,
			"start":       startNow,
		}, nil
	case "consume":
		var canvasID, fromFeed, botID, sessID string
		if _, err := parseSubFlags("feed consume", args, target, stderr, func(fs *flag.FlagSet) {
			fs.StringVar(&canvasID, "canvas", "", "target canvas id")
			fs.StringVar(&fromFeed, "from", "", "source feed id")
			fs.StringVar(&botID, "bot", defaultBot, "bot id")
			fs.StringVar(&sessID, "session", defaultSess, "session id")
		}); err != nil {
			return "", nil, err
		}
		if strings.TrimSpace(canvasID) == "" || strings.TrimSpace(fromFeed) == "" {
			return "", nil, errors.New("feed consume requires --canvas and --from")
		}
		return rpcv1.MethodFeedConsume, map[string]any{
			"canvas_id":  canvasID,
			"from_feed":  fromFeed,
			"bot_id":     botID,
			"session_id": sessID,
		}, nil
	case "detach":
		var canvasID, feedID, botID, sessID string
		if _, err := parseSubFlags("feed detach", args, target, stderr, func(fs *flag.FlagSet) {
			fs.StringVar(&canvasID, "canvas", "", "target canvas id")
			fs.StringVar(&feedID, "id", "", "feed id or slug")
			fs.StringVar(&botID, "bot", defaultBot, "bot id")
			fs.StringVar(&sessID, "session", defaultSess, "session id")
		}); err != nil {
			return "", nil, err
		}
		if strings.TrimSpace(canvasID) == "" || strings.TrimSpace(feedID) == "" {
			return "", nil, errors.New("feed detach requires --canvas and --id")
		}
		return rpcv1.MethodFeedDetach, map[string]any{
			"canvas_id":  canvasID,
			"feed_id":    feedID,
			"bot_id":     botID,
			"session_id": sessID,
		}, nil
	case "list":
		var botID, sessID string
		var allBot bool
		if _, err := parseSubFlags("feed list", args, target, stderr, func(fs *flag.FlagSet) {
			fs.StringVar(&botID, "bot", defaultBot, "bot id")
			fs.StringVar(&sessID, "session", defaultSess, "session id")
			fs.BoolVar(&allBot, "all", false, "include other sessions' feeds in this bot (read-only)")
		}); err != nil {
			return "", nil, err
		}
		return rpcv1.MethodFeedList, map[string]any{
			"bot_id":             botID,
			"session_id":         sessID,
			"include_bot_shared": allBot,
		}, nil
	case "status", "read", "start", "stop", "restart":
		var id, sessID, metricsCSV string
		var refresh bool
		if err := parseSubFlagsWithID("feed "+sub, args, target, stderr, "id", "feed id", &id, func(fs *flag.FlagSet) {
			fs.StringVar(&sessID, "session", defaultSess, "session id")
			if sub == "read" {
				fs.BoolVar(&refresh, "refresh", false, "force immediate feed poll")
				fs.StringVar(&metricsCSV, "metrics", "", "comma-separated metric keys filter")
			}
		}); err != nil {
			return "", nil, err
		}
		if strings.TrimSpace(id) == "" {
			return "", nil, fmt.Errorf("feed %s requires feed id", sub)
		}
		methodMap := map[string]string{
			"status":  rpcv1.MethodFeedStatus,
			"read":    rpcv1.MethodFeedRead,
			"start":   rpcv1.MethodFeedStart,
			"stop":    rpcv1.MethodFeedStop,
			"restart": rpcv1.MethodFeedRestart,
		}
		payload := map[string]any{"id": id, "session_id": sessID}
		if sub == "read" {
			if refresh {
				payload["refresh"] = true
			}
			if metrics := parseCLITags(metricsCSV); len(metrics) > 0 {
				payload["metrics"] = metrics
			}
		}
		return methodMap[sub], payload, nil
	default:
		return "", nil, fmt.Errorf("unknown feed subcommand %q (want attach|consume|detach|list|status|read|start|stop|restart)", sub)
	}
}

func buildHotUpdateCall(sub string, args []string, target *cliTargetConfig, stderr io.Writer) (string, any, error) {
	switch sub {
	case "trigger":
		var force bool
		var delayMs int64
		if _, err := parseSubFlags("hot-update trigger", args, target, stderr, func(fs *flag.FlagSet) {
			fs.BoolVar(&force, "force", false, "bypass unhosted terminal activity guard")
			fs.Int64Var(&delayMs, "delay-ms", 0, "optional delay in ms before starting desktop hot-swap")
		}); err != nil {
			return "", nil, err
		}
		return rpcv1.MethodDaemonHotUpdateTrigger, rpcv1.DesktopHotSwapParams{
			Force:   force,
			DelayMs: delayMs,
		}, nil
	default:
		return "", nil, fmt.Errorf("unknown hot-update subcommand %q (want trigger)", sub)
	}
}
