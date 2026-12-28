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

	"github.com/Rycen7822/NeoWarp/platform/buildinfo"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
)

type edgeConfig struct {
	ShowVersion     bool
	Check           bool
	DataDir         string
	Pipe            string
	Socket          string
	BinaryHash      string
	PrimaryEndpoint string
	IdleTimeout     time.Duration
}

type edgeCheckReport struct {
	OK           bool   `json:"ok"`
	Version      string `json:"version"`
	Role         string `json:"role"`
	GOOS         string `json:"goos"`
	BinaryHash   string `json:"binary_hash"`
	DataDir      string `json:"data_dir"`
	EndpointKind string `json:"endpoint_kind"`
	EndpointAddr string `json:"endpoint_addr"`
	SecurityACL  string `json:"security_acl"`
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

func resolveEdgeEndpoint(cfg edgeConfig, dataDir string) (ipc.Endpoint, error) {
	if strings.TrimSpace(cfg.Pipe) != "" {
		return ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: strings.TrimSpace(cfg.Pipe)}, nil
	}
	if strings.TrimSpace(cfg.Socket) != "" {
		return ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: strings.TrimSpace(cfg.Socket)}, nil
	}
	return ipc.NamedEndpoint(dataDir, "edge")
}

func parsePrimaryOverride(raw string) *ipc.Endpoint {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	kind := ipc.TransportUnixSocket
	if runtime.GOOS == "windows" || strings.HasPrefix(trimmed, `\\.\pipe\`) {
		kind = ipc.TransportNamedPipe
	}
	return &ipc.Endpoint{Kind: kind, Address: trimmed}
}

func parseFlags(args []string, stderr io.Writer) (edgeConfig, error) {
	fs := flag.NewFlagSet("neowarp-edge", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var cfg edgeConfig
	fs.BoolVar(&cfg.ShowVersion, "version", false, "print version and exit")
	fs.BoolVar(&cfg.Check, "check", false, "run headless self-check and exit")
	fs.StringVar(&cfg.DataDir, "data-dir", "", "persistent data directory")
	fs.StringVar(&cfg.Pipe, "pipe", "", "Windows named pipe path override")
	fs.StringVar(&cfg.Socket, "socket", "", "Unix domain socket path override")
	fs.StringVar(&cfg.BinaryHash, "binary-hash", "", "precomputed executable SHA-256 hex digest")
	fs.StringVar(&cfg.PrimaryEndpoint, "primary-endpoint", "", "optional primary neowarpd IPC endpoint override")
	fs.DurationVar(&cfg.IdleTimeout, "idle-timeout", 30*time.Second, "idle exit timeout when zero active workloads remain (0 disables)")
	if err := fs.Parse(args); err != nil {
		return edgeConfig{}, err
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
		_, _ = fmt.Fprintf(stdout, "neowarp-edge %s\n", effectiveVersion())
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
		_, _ = fmt.Fprintf(stderr, "neowarp-edge: %v\n", err)
		return 1
	}
	ep, err := resolveEdgeEndpoint(cfg, dataDir)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "neowarp-edge: %v\n", err)
		return 1
	}
	if cfg.Check {
		if info, statErr := os.Stat(dataDir); statErr == nil && !info.IsDir() {
			_, _ = fmt.Fprintf(stderr, "neowarp-edge: data-dir %s is not a directory\n", dataDir)
			return 1
		} else if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
			_, _ = fmt.Fprintf(stderr, "neowarp-edge: stat data-dir: %v\n", statErr)
			return 1
		}
		acl, aclErr := ipc.CheckSecurityDescriptor()
		if aclErr != nil {
			_, _ = fmt.Fprintf(stderr, "neowarp-edge: security descriptor check: %v\n", aclErr)
			return 1
		}
		rep := edgeCheckReport{
			OK:           true,
			Version:      effectiveVersion(),
			Role:         "edge",
			GOOS:         runtime.GOOS,
			BinaryHash:   binHash,
			DataDir:      dataDir,
			EndpointKind: string(ep.Kind),
			EndpointAddr: ep.Address,
			SecurityACL:  acl,
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
		return 0
	}

	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		_, _ = fmt.Fprintf(stderr, "neowarp-edge: mkdir data-dir: %v\n", err)
		return 1
	}
	lock, err := ipc.AcquireNamedInstanceLock(dataDir, "edge")
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "neowarp-edge: acquire lock: %v\n", err)
		return 1
	}
	defer func() { _ = lock.Release() }()

	ln, err := ipc.Listen(ep)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "neowarp-edge: listen: %v\n", err)
		return 1
	}
	defer func() { _ = ln.Close() }()

	ctx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	srv := newEdgeServer(edgeServerConfig{
		DataDir:         dataDir,
		Version:         effectiveVersion(),
		BinaryHash:      binHash,
		PrimaryEndpoint: parsePrimaryOverride(cfg.PrimaryEndpoint),
		IdleTimeout:     cfg.IdleTimeout,
		OnIdleExit:      cancel,
		OnShutdown:      cancel,
	})
	defer srv.Close()

	leasePath, _ := ipc.WriteHostLease(dataDir, ipc.HostLease{
		Role:            "edge",
		Version:         effectiveVersion(),
		BinaryHash:      binHash,
		EndpointKind:    string(ep.Kind),
		EndpointAddress: ep.Address,
	})
	defer ipc.RemoveHostLease(leasePath)

	if err := srv.IPCServer().Serve(runCtx, ln); err != nil {
		_, _ = fmt.Fprintf(stderr, "neowarp-edge: serve: %v\n", err)
		return 1
	}
	return 0
}
