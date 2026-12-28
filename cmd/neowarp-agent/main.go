package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/acp"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/agui"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/claude"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/codex"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/extplugin"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/pi"
	"github.com/Rycen7822/NeoWarp/platform/buildinfo"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/runtime/agenthost"
)

type hostConfig struct {
	ShowVersion  bool
	Check        bool
	DataDir      string
	Pipe         string
	Socket       string
	BinaryHash   string
	IdleTimeout  time.Duration
	GraceTimeout time.Duration
}

type checkReport struct {
	OK              bool     `json:"ok"`
	Version         string   `json:"version"`
	Role            string   `json:"role"`
	GOOS            string   `json:"goos"`
	ProtocolVersion int      `json:"protocol_version"`
	BinaryHash      string   `json:"binary_hash"`
	DataDir         string   `json:"data_dir"`
	EndpointKind    string   `json:"endpoint_kind"`
	EndpointAddr    string   `json:"endpoint_addr"`
	SecurityACL     string   `json:"security_acl"`
	Providers       []string `json:"providers"`
}

func effectiveVersion() string {
	if v := strings.TrimSpace(os.Getenv("NEOWARP_ADE_ACTIVE_VERSION")); v != "" {
		return v
	}
	if exe, err := os.Executable(); err == nil {
		if v := ipc.ResolveExecutableVersion(exe); v != "" {
			return v
		}
	}
	return buildinfo.Version
}

func resolveBinaryHash(explicit string) string {
	trimmed := strings.TrimSpace(explicit)
	if len(trimmed) == 64 {
		if _, err := hex.DecodeString(trimmed); err == nil {
			return strings.ToLower(trimmed)
		}
	}
	return executableSHA256()
}

func applyDefaultHostRuntimeConfig() {
	if _, set := os.LookupEnv("GOGC"); !set {
		debug.SetGCPercent(35)
	}
	if _, set := os.LookupEnv("GOMEMLIMIT"); !set {
		debug.SetMemoryLimit(64 << 20)
	}
	if _, set := os.LookupEnv("GOMAXPROCS"); !set {
		runtime.GOMAXPROCS(min(runtime.NumCPU(), 2))
	}
}

func executableSHA256() string {
	exe, err := os.Executable()
	if err != nil || strings.TrimSpace(exe) == "" {
		return ""
	}
	f, err := os.Open(exe)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

func resolveDataDir(explicit string) (string, error) {
	if trimmed := strings.TrimSpace(explicit); trimmed != "" {
		return filepath.Abs(trimmed)
	}
	if envDir := strings.TrimSpace(os.Getenv("NEOWARP_ADE_DATA_DIR")); envDir != "" {
		return filepath.Abs(envDir)
	}
	base, err := os.UserConfigDir()
	if err != nil || base == "" {
		base = os.TempDir()
	}
	return filepath.Abs(filepath.Join(base, "neowarp-ade"))
}

func resolveHostEndpoint(cfg hostConfig, dataDir, binHash string) (ipc.Endpoint, string, error) {
	short := binHash
	if len(short) > 12 {
		short = short[:12]
	}
	if short == "" {
		short = "default"
	}
	roleName := "agent-" + short
	if strings.TrimSpace(cfg.Pipe) != "" {
		return ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: strings.TrimSpace(cfg.Pipe)}, roleName, nil
	}
	if strings.TrimSpace(cfg.Socket) != "" {
		return ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: strings.TrimSpace(cfg.Socket)}, roleName, nil
	}
	ep, err := ipc.NamedEndpoint(dataDir, roleName)
	return ep, roleName, err
}

func builtinAdapterFactory(provider string) (adapters.Adapter, error) {
	if adp, ok := extplugin.NewAdapter(provider); ok {
		return adp, nil
	}
	kind := strings.ToLower(strings.TrimSpace(provider))
	switch kind {
	case "", "codex":
		return &codex.Adapter{}, nil
	case "claude":
		return &claude.Adapter{}, nil
	case "pi":
		return &pi.Adapter{}, nil
	case "agui":
		return &agui.Adapter{
			Endpoint:   strings.TrimSpace(os.Getenv("NEOWARP_AGUI_URL")),
			AuthHeader: strings.TrimSpace(os.Getenv("AGUI_AUTH_HEADER")),
			AuthToken:  strings.TrimSpace(os.Getenv("AGUI_AUTH_TOKEN")),
		}, nil
	default:
		if kind == "agy" {
			kind = "antigravity"
		}
		if _, ok := acp.LookupSpec(kind); ok {
			return &acp.Adapter{Agent: kind}, nil
		}
		return nil, fmt.Errorf("neowarp-agent: unsupported chat provider %q", provider)
	}
}

func parseFlags(args []string, stderr io.Writer) (hostConfig, error) {
	fs := flag.NewFlagSet("neowarp-agent", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var cfg hostConfig
	fs.BoolVar(&cfg.ShowVersion, "version", false, "print version and exit")
	fs.BoolVar(&cfg.Check, "check", false, "run headless self-check and exit")
	fs.StringVar(&cfg.DataDir, "data-dir", "", "persistent data directory")
	fs.StringVar(&cfg.Pipe, "pipe", "", "Windows named pipe path override")
	fs.StringVar(&cfg.Socket, "socket", "", "Unix domain socket path override")
	fs.StringVar(&cfg.BinaryHash, "binary-hash", "", "precomputed executable SHA-256 hex digest")
	fs.DurationVar(&cfg.IdleTimeout, "idle-timeout", 30*time.Second, "idle exit timeout when zero sessions remain")
	fs.DurationVar(&cfg.GraceTimeout, "grace-timeout", 45*time.Second, "detached session orphan grace timeout")
	if err := fs.Parse(args); err != nil {
		return hostConfig{}, err
	}
	return cfg, nil
}

func main() {
	applyDefaultHostRuntimeConfig()
	os.Exit(runCLI(os.Args[1:], os.Stdout, os.Stderr))
}

func runCLI(args []string, stdout, stderr io.Writer) int {
	cfg, err := parseFlags(args, stderr)
	if err != nil {
		return 2
	}
	if cfg.ShowVersion {
		_, _ = fmt.Fprintf(stdout, "neowarp-agent %s\n", effectiveVersion())
		return 0
	}
	var binHash string
	if cfg.Check {
		binHash = executableSHA256()
	} else {
		binHash = resolveBinaryHash(cfg.BinaryHash)
	}
	dataDir, err := resolveDataDir(cfg.DataDir)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "neowarp-agent: %v\n", err)
		return 1
	}
	ep, roleName, err := resolveHostEndpoint(cfg, dataDir, binHash)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "neowarp-agent: %v\n", err)
		return 1
	}

	if cfg.Check {
		if info, statErr := os.Stat(dataDir); statErr == nil && !info.IsDir() {
			_, _ = fmt.Fprintf(stderr, "neowarp-agent: data-dir %s is not a directory\n", dataDir)
			return 1
		} else if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
			_, _ = fmt.Fprintf(stderr, "neowarp-agent: stat data-dir: %v\n", statErr)
			return 1
		}
		acl, aclErr := ipc.CheckSecurityDescriptor()
		if aclErr != nil {
			_, _ = fmt.Fprintf(stderr, "neowarp-agent: security descriptor check: %v\n", aclErr)
			return 1
		}
		if regErr := acp.ValidateRegistry(); regErr != nil {
			_, _ = fmt.Fprintf(stderr, "neowarp-agent: acp registry check: %v\n", regErr)
			return 1
		}
		rep := checkReport{
			OK:              true,
			Version:         effectiveVersion(),
			Role:            "agent",
			GOOS:            runtime.GOOS,
			ProtocolVersion: agenthost.ProtocolVersion,
			BinaryHash:      binHash,
			DataDir:         dataDir,
			EndpointKind:    string(ep.Kind),
			EndpointAddr:    ep.Address,
			SecurityACL:     acl,
			Providers:       []string{"codex", "claude", "acp", "pi", "agui"},
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
		return 0
	}

	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		_, _ = fmt.Fprintf(stderr, "neowarp-agent: mkdir data-dir: %v\n", err)
		return 1
	}
	_, _ = acp.SetOverlayDir(dataDir)
	_, _ = extplugin.SetPluginDir(dataDir)

	lock, err := ipc.AcquireNamedInstanceLock(dataDir, roleName)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "neowarp-agent: acquire lock: %v\n", err)
		return 1
	}
	defer func() { _ = lock.Release() }()

	ln, err := ipc.Listen(ep)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "neowarp-agent: listen: %v\n", err)
		return 1
	}
	defer func() { _ = ln.Close() }()

	ctx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	ver := effectiveVersion()
	srv := agenthost.NewServer(agenthost.ServerConfig{
		Version:        ver,
		BinaryHash:     binHash,
		Endpoint:       ep,
		GraceTimeout:   cfg.GraceTimeout,
		IdleTimeout:    cfg.IdleTimeout,
		AdapterFactory: builtinAdapterFactory,
		OnIdleExit:     cancel,
	})
	srv.RegisterReloadHook("extplugin", func(_ context.Context) (int, error) {
		return extplugin.Reload()
	})
	defer srv.Close()

	leasePath, _ := ipc.WriteHostLease(dataDir, ipc.HostLease{
		Role:            "agent",
		Version:         ver,
		BinaryHash:      binHash,
		ProtocolVersion: agenthost.ProtocolVersion,
		EndpointKind:    string(ep.Kind),
		EndpointAddress: ep.Address,
	})
	defer ipc.RemoveHostLease(leasePath)

	if err := srv.IPCServer().Serve(runCtx, ln); err != nil {
		_, _ = fmt.Fprintf(stderr, "neowarp-agent: serve: %v\n", err)
		return 1
	}
	return 0
}
