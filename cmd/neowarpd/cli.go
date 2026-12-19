package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/bots/control"
	"github.com/Rycen7822/NeoWarp/internal/bots/items"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/policy"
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
		case "bot", "worker", "orchestration", "file":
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
		_, _ = fmt.Fprintln(stderr, "usage: neowarpd <bot|worker|orchestration|file> <subcommand> [flags]")
		return 2
	}
	domainCmd := rest[0]
	subArgs := rest[1:]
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

	client, err := dialAndHelloControlPlane(ctx, target, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "neowarpd connect failed: %v\n", err)
		return 1
	}
	defer func() { _ = client.Close() }()

	var result json.RawMessage
	if err := client.Call(ctx, method, params, &result); err != nil {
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

func dialAndHelloControlPlane(ctx context.Context, target cliTargetConfig, stderr io.Writer) (*ipc.Client, error) {
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		client, err := dialControlPlaneClient(ctx, target, stderr)
		if err != nil {
			lastErr = err
		} else {
			if _, herr := client.Hello(ctx, "neowarpd-cli", version); herr == nil {
				return client, nil
			} else {
				_ = client.Close()
				lastErr = herr
			}
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(15 * time.Millisecond):
		}
	}
	return nil, lastErr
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
		return buildBotCall(args[0], args[1:], target, stderr)
	case "worker":
		return buildWorkerCall(args[0], args[1:], target, stderr)
	case "orchestration":
		return buildOrchestrationCall(args[0], args[1:], target, stderr)
	case "file":
		return buildFileCall(args[0], args[1:], target, stderr)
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

func resolveCLIInitiator(explicit string) (policy.InitiatorKind, error) {
	botEnv := isBotProcessEnv()
	raw := strings.TrimSpace(explicit)
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv("NEOWARP_BOT_INITIATOR"))
	}
	if raw != "" {
		kind := policy.InitiatorKind(raw)
		if !kind.Valid() {
			return "", fmt.Errorf("invalid initiator %q", raw)
		}
		if botEnv && kind == policy.InitiatorPerson {
			return "", errors.New("bot/worker subprocess cannot claim initiator \"person\"")
		}
		return kind, nil
	}
	if strings.TrimSpace(os.Getenv("NEOWARP_BOT_CLI")) != "" {
		return policy.InitiatorHandoff, nil
	}
	return policy.InitiatorEvent, nil
}

func buildFileCall(sub string, args []string, target *cliTargetConfig, stderr io.Writer) (string, any, error) {
	var req control.UIActionRequest
	var initiator string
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
	req.Initiator = initKind
	return rpcv1.MethodBotUIAction, req, nil
}
