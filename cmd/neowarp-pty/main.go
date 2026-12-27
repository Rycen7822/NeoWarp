package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/egoist/mygo/plugins/terminal/core"

	"github.com/Rycen7822/NeoWarp/platform/buildinfo"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/runtime/terminal/ptyhost"
)

type hostConfig struct {
	ShowVersion  bool
	Check        bool
	DataDir      string
	Pipe         string
	Socket       string
	ConPTYDLL    string
	IdleTimeout  time.Duration
	GraceTimeout time.Duration
}

type checkReport struct {
	OK              bool   `json:"ok"`
	Version         string `json:"version"`
	GOOS            string `json:"goos"`
	ProtocolVersion int    `json:"protocol_version"`
	BinaryHash      string `json:"binary_hash"`
	GhosttyVTLoaded bool   `json:"ghostty_vt_loaded"`
	EndpointKind    string `json:"endpoint_kind"`
	EndpointAddr    string `json:"endpoint_addr"`
}

func resolveVersionFromExe(exePath string) string {
	clean := filepath.ToSlash(strings.TrimSpace(exePath))
	if clean == "" {
		return ""
	}
	parts := strings.Split(clean, "/")
	for i := len(parts) - 2; i >= 1; i-- {
		if strings.EqualFold(parts[i-1], "versions") {
			ver := strings.TrimSpace(parts[i])
			if ver != "" && ver != "." && ver != ".." {
				return ver
			}
		}
	}
	return ""
}

func effectiveVersion() string {
	if v := strings.TrimSpace(os.Getenv("NEOWARP_ADE_ACTIVE_VERSION")); v != "" {
		return v
	}
	if exe, err := os.Executable(); err == nil {
		if v := resolveVersionFromExe(exe); v != "" {
			return v
		}
	}
	return buildinfo.Version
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
	roleName := "pty-" + short
	if cfg.Pipe != "" {
		return ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: cfg.Pipe}, roleName, nil
	}
	if cfg.Socket != "" {
		return ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: cfg.Socket}, roleName, nil
	}
	ep, err := ipc.NamedEndpoint(dataDir, roleName)
	return ep, roleName, err
}

func defaultConPTYDLL(explicit string) string {
	if clean := strings.TrimSpace(explicit); clean != "" {
		return clean
	}
	if envDLL := strings.TrimSpace(os.Getenv("NEOWARP_CONPTY_DLL")); envDLL != "" {
		return envDLL
	}
	if runtime.GOOS == "windows" {
		if exe, err := os.Executable(); err == nil {
			cand := filepath.Join(filepath.Dir(exe), "conpty.dll")
			if info, statErr := os.Stat(cand); statErr == nil && !info.IsDir() {
				return cand
			}
		}
	}
	return ""
}

func parseFlags(args []string, stderr io.Writer) (hostConfig, error) {
	fs := flag.NewFlagSet("neowarp-pty", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var cfg hostConfig
	fs.BoolVar(&cfg.ShowVersion, "version", false, "print version and exit")
	fs.BoolVar(&cfg.Check, "check", false, "run headless self-check and exit")
	fs.StringVar(&cfg.DataDir, "data-dir", "", "persistent data directory")
	fs.StringVar(&cfg.Pipe, "pipe", "", "Windows named pipe path override")
	fs.StringVar(&cfg.Socket, "socket", "", "Unix domain socket path override")
	fs.StringVar(&cfg.ConPTYDLL, "conpty-dll", "", "explicit ConPTY DLL path")
	fs.DurationVar(&cfg.IdleTimeout, "idle-timeout", 30*time.Second, "idle exit timeout when zero sessions remain")
	fs.DurationVar(&cfg.GraceTimeout, "grace-timeout", 30*time.Second, "detached session orphan grace timeout")
	if err := fs.Parse(args); err != nil {
		return hostConfig{}, err
	}
	return cfg, nil
}

func main() {
	os.Exit(runCLI(os.Args[1:], os.Stdout, os.Stderr))
}

func runCLI(args []string, stdout, stderr io.Writer) int {
	cfg, err := parseFlags(args, stderr)
	if err != nil {
		return 2
	}
	if cfg.ShowVersion {
		_, _ = fmt.Fprintf(stdout, "neowarp-pty %s\n", effectiveVersion())
		return 0
	}
	binHash := executableSHA256()
	dataDir, err := resolveDataDir(cfg.DataDir)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "neowarp-pty: %v\n", err)
		return 1
	}
	ep, roleName, err := resolveHostEndpoint(cfg, dataDir, binHash)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "neowarp-pty: %v\n", err)
		return 1
	}

	if cfg.Check {
		vtLoaded := core.Load(core.LoadOptions{}) == nil
		rep := checkReport{
			OK:              vtLoaded,
			Version:         effectiveVersion(),
			GOOS:            runtime.GOOS,
			ProtocolVersion: ptyhost.ProtocolVersion,
			BinaryHash:      binHash,
			GhosttyVTLoaded: vtLoaded,
			EndpointKind:    string(ep.Kind),
			EndpointAddr:    ep.Address,
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
		if !vtLoaded {
			return 1
		}
		return 0
	}

	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		_, _ = fmt.Fprintf(stderr, "neowarp-pty: mkdir data-dir: %v\n", err)
		return 1
	}
	if err := core.Load(core.LoadOptions{}); err != nil {
		_, _ = fmt.Fprintf(stderr, "neowarp-pty: load libghostty-vt: %v\n", err)
		return 1
	}
	lock, err := ipc.AcquireNamedInstanceLock(dataDir, roleName)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "neowarp-pty: acquire lock: %v\n", err)
		return 1
	}
	defer func() { _ = lock.Release() }()

	ln, err := ipc.Listen(ep)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "neowarp-pty: listen: %v\n", err)
		return 1
	}
	defer func() { _ = ln.Close() }()

	ctx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	srv := ptyhost.NewServer(ptyhost.ServerConfig{
		Version:          effectiveVersion(),
		BinaryHash:       binHash,
		GraceTimeout:     cfg.GraceTimeout,
		IdleTimeout:      cfg.IdleTimeout,
		DefaultConPTYDLL: defaultConPTYDLL(cfg.ConPTYDLL),
		OnIdleExit:       cancel,
	})
	defer srv.Close()

	leasePath, _ := ipc.WriteHostLease(dataDir, ipc.HostLease{
		Role:            "pty",
		Version:         effectiveVersion(),
		BinaryHash:      binHash,
		ProtocolVersion: ptyhost.ProtocolVersion,
		EndpointKind:    string(ep.Kind),
		EndpointAddress: ep.Address,
	})
	defer ipc.RemoveHostLease(leasePath)

	if err := srv.IPCServer().Serve(runCtx, ln); err != nil {
		_, _ = fmt.Fprintf(stderr, "neowarp-pty: serve: %v\n", err)
		return 1
	}
	return 0
}
