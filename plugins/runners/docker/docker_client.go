package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultContainerImage   = "debian:bookworm-slim"
	defaultDockerBinary     = "docker"
	defaultMemoryLimit      = "2g"
	defaultCPULimit         = 2.0
	defaultContainerWorkDir = "/workspace"
	containerHookBinaryPath = "/usr/local/bin/neowarp-plugin-factory"
	defaultExecTimeout      = 5 * time.Minute
	probeDockerTimeout      = 5 * time.Second
	cleanupDockerTimeout    = 5 * time.Second
	killInContainerTimeout  = 2 * time.Second
	minDockerMajor          = 20
	minDockerMinor          = 10
	minProxyTokenBytes      = 32
	maxCPULimit             = 256.0
)

var (
	reMemoryLimit = regexp.MustCompile(`^[0-9]+[bBkKmMgG]?$`)
	reSafeSlug    = regexp.MustCompile(`[^a-zA-Z0-9_.-]+`)
	reDockerVer   = regexp.MustCompile(`^v?([0-9]+)\.([0-9]+)(?:\.([0-9]+))?`)
	elfMagic      = []byte{0x7f, 'E', 'L', 'F'}
)

var blockedContainerEnvKeys = map[string]struct{}{
	"GH_TOKEN":                       {},
	"GITHUB_TOKEN":                   {},
	"GH_ENTERPRISE_TOKEN":            {},
	"GITHUB_PAT":                     {},
	"GH_CONFIG_DIR":                  {},
	"GIT_ASKPASS":                    {},
	"GIT_CREDENTIALS":                {},
	"GIT_CONFIG_PARAMETERS":          {},
	"SSH_AUTH_SOCK":                  {},
	"SSH_AGENT_PID":                  {},
	"SSH_PRIVATE_KEY":                {},
	"AWS_ACCESS_KEY_ID":              {},
	"AWS_SECRET_ACCESS_KEY":          {},
	"AWS_SESSION_TOKEN":              {},
	"AWS_SHARED_CREDENTIALS_FILE":    {},
	"AWS_CONFIG_FILE":                {},
	"GOOGLE_APPLICATION_CREDENTIALS": {},
	"AZURE_CLIENT_SECRET":            {},
	"DOCKER_HOST":                    {},
	"DOCKER_CERT_PATH":               {},
	"DOCKER_TLS_VERIFY":              {},
	"DOCKER_CONFIG":                  {},
	"KUBECONFIG":                     {},
	"NPM_TOKEN":                      {},
	"PYPI_TOKEN":                     {},
	"NETRC":                          {},
}

var forbiddenHostPathSegments = []string{
	"/.config/gh",
	"/.ssh",
	"/.aws",
	"/.docker",
	"/.kube",
	"/docker.sock",
}

// CommandSpec describes one Docker CLI subprocess invocation.
type CommandSpec struct {
	Binary string
	Args   []string
	Env    []string
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
}

// CommandResult reports exit status and timeout outcome for a subprocess call.
type CommandResult struct {
	ExitCode int
	TimedOut bool
}

// DockerExecutor abstracts Docker CLI execution for unit tests and production use.
type DockerExecutor interface {
	Run(ctx context.Context, spec CommandSpec) (CommandResult, error)
}

// CLIDockerExecutor runs real Docker CLI commands with hidden windows and process-tree cleanup.
type CLIDockerExecutor struct{}

// Run executes spec via the host Docker CLI and kills the entire process tree on cancellation.
func (CLIDockerExecutor) Run(ctx context.Context, spec CommandSpec) (CommandResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return CommandResult{ExitCode: -1, TimedOut: errors.Is(err, context.DeadlineExceeded)}, err
	}
	bin := strings.TrimSpace(spec.Binary)
	if bin == "" {
		bin = defaultDockerBinary
	}
	cmd := exec.Command(bin, spec.Args...)
	if len(spec.Env) > 0 {
		cmd.Env = spec.Env
	}
	cmd.Stdin = spec.Stdin
	cmd.Stdout = spec.Stdout
	cmd.Stderr = spec.Stderr

	proc, err := startManagedProcess(cmd)
	if err != nil {
		return CommandResult{ExitCode: -1}, err
	}
	defer func() { _ = proc.Close() }()

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- proc.Wait()
	}()

	var waitErr error
	timedOut := false
	select {
	case waitErr = <-waitDone:
	case <-ctx.Done():
		timedOut = errors.Is(ctx.Err(), context.DeadlineExceeded)
		_ = proc.KillTree()
		waitErr = <-waitDone
		return CommandResult{ExitCode: -1, TimedOut: timedOut}, ctx.Err()
	}

	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			return CommandResult{ExitCode: exitErr.ExitCode()}, nil
		}
		return CommandResult{ExitCode: -1}, waitErr
	}
	return CommandResult{ExitCode: 0}, nil
}

// RunnerConfig holds validated defaults applied to provisioned Docker containers.
type RunnerConfig struct {
	DefaultImage   string
	DockerBinary   string
	DockerHost     string
	MemoryLimit    string
	CPULimit       float64
	NetworkMode    string
	HookBinaryPath string
}

type containerEnv struct {
	EnvID        string
	ContainerID  string
	WorkDir      string
	StageCommand []string
}

type streamEmitter func(StreamEventNotification)

type streamCaptureWriter struct {
	ring   *RingBuffer
	envID  string
	stage  string
	stream string
	seq    *atomic.Int64
	emit   streamEmitter
}

func (w *streamCaptureWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if w.ring != nil {
		_, _ = w.ring.Write(p)
	}
	if w.emit != nil {
		seq := w.seq.Add(1)
		w.emit(StreamEventNotification{
			EnvID:       w.envID,
			StageRunID:  w.stage,
			Seq:         seq,
			Stream:      w.stream,
			Kind:        "chunk",
			Data:        string(p),
			TimestampMs: time.Now().UTC().UnixMilli(),
		})
	}
	return len(p), nil
}

// DockerRunner manages isolated Tier 3 Docker container sandboxes for factoryrunner.v1.
type DockerRunner struct {
	exec DockerExecutor
	emit streamEmitter

	mu      sync.Mutex
	cfg     RunnerConfig
	envs    map[string]*containerEnv
	cancels map[string]map[string]context.CancelFunc
}

// NewDockerRunner creates a DockerRunner backed by exec (defaulting to CLIDockerExecutor).
func NewDockerRunner(exec DockerExecutor, emit streamEmitter) *DockerRunner {
	if exec == nil {
		exec = CLIDockerExecutor{}
	}
	return &DockerRunner{
		exec:    exec,
		emit:    emit,
		cfg:     defaultRunnerConfig(),
		envs:    make(map[string]*containerEnv),
		cancels: make(map[string]map[string]context.CancelFunc),
	}
}

func defaultRunnerConfig() RunnerConfig {
	return RunnerConfig{
		DefaultImage: defaultContainerImage,
		DockerBinary: defaultDockerBinary,
		MemoryLimit:  defaultMemoryLimit,
		CPULimit:     defaultCPULimit,
		NetworkMode:  "none",
	}
}

func defaultCapabilities() Capabilities {
	return Capabilities{
		PauseResume:   false,
		NetworkPolicy: true,
		SecretLookup:  true,
		Snapshot:      false,
	}
}

// Initialize validates protocol compatibility and probes the local Docker Engine fail-closed.
func (r *DockerRunner) Initialize(ctx context.Context, params InitializeParams) InitializeResult {
	res := InitializeResult{
		ProtocolVersion: ProtocolVersion,
		RunnerID:        RunnerID,
		RunnerVersion:   RunnerVersion,
		Compatible:      false,
		SandboxTier:     SandboxTier,
		Capabilities:    defaultCapabilities(),
	}
	if params.ProtocolVersion != 0 && params.ProtocolVersion != ProtocolVersion {
		res.Message = fmt.Sprintf("unsupported protocol_version %d", params.ProtocolVersion)
		return res
	}

	cfg, err := parseRunnerConfig(defaultRunnerConfig(), params.Settings)
	if err != nil {
		res.Message = fmt.Sprintf("invalid docker runner settings: %v", err)
		return res
	}
	r.mu.Lock()
	r.cfg = cfg
	r.mu.Unlock()

	probeCtx, cancel := context.WithTimeout(ctxOrBg(ctx), probeDockerTimeout)
	defer cancel()

	var stdout bytes.Buffer
	stderr := NewRingBuffer(DefaultStderrRingBytes)
	cmdRes, runErr := r.exec.Run(probeCtx, CommandSpec{
		Binary: cfg.DockerBinary,
		Args:   []string{"version", "--format", "{{.Server.Version}}"},
		Env:    dockerCLIEnv(cfg.DockerHost),
		Stdout: &stdout,
		Stderr: stderr,
	})
	if runErr != nil || cmdRes.ExitCode != 0 {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" && runErr != nil {
			detail = runErr.Error()
		}
		if detail == "" {
			detail = fmt.Sprintf("docker version exited with code %d", cmdRes.ExitCode)
		}
		res.Message = fmt.Sprintf("docker engine unreachable: %s", detail)
		return res
	}

	ver := strings.TrimSpace(stdout.String())
	if idx := strings.IndexAny(ver, "\r\n"); idx >= 0 {
		ver = strings.TrimSpace(ver[:idx])
	}
	res.UpstreamVersion = ver
	major, minor, ok := parseDockerVersion(ver)
	if !ok {
		res.Message = fmt.Sprintf("unrecognized docker server version %q", ver)
		return res
	}
	if major < minDockerMajor || (major == minDockerMajor && minor < minDockerMinor) {
		res.Message = fmt.Sprintf("docker engine %s below minimum %d.%d", ver, minDockerMajor, minDockerMinor)
		return res
	}

	res.Compatible = true
	return res
}

// PrepareEnv launches an isolated container bound to WorkspaceDir with network and secret guards.
func (r *DockerRunner) PrepareEnv(ctx context.Context, params PrepareEnvParams) (PrepareEnvResult, error) {
	envID := strings.TrimSpace(params.EnvID)
	if envID == "" {
		envID = "env-" + randomHex(8)
	}
	if strings.ContainsAny(envID, "\x00\r\n") {
		return PrepareEnvResult{}, errors.New("env_id contains control characters")
	}

	workspaceDir, err := validateWorkspaceDir(params.WorkspaceDir)
	if err != nil {
		return PrepareEnvResult{}, err
	}

	r.mu.Lock()
	if _, exists := r.envs[envID]; exists {
		r.mu.Unlock()
		return PrepareEnvResult{}, fmt.Errorf("env_id %q already provisioned", envID)
	}
	baseCfg := r.cfg
	r.mu.Unlock()

	cfg, err := parseRunnerConfig(baseCfg, params.Config)
	if err != nil {
		return PrepareEnvResult{}, err
	}

	image := strings.TrimSpace(params.Image)
	if image == "" {
		image = cfg.DefaultImage
	}
	if err := validateImageName(image); err != nil {
		return PrepareEnvResult{}, err
	}

	netMode, allowDomains, allowCIDRs, err := resolveNetworkPolicy(params.NetworkPolicy, cfg.NetworkMode)
	if err != nil {
		return PrepareEnvResult{}, err
	}

	hookPath, err := resolveHookBinary(cfg.HookBinaryPath, params.Config)
	if err != nil {
		return PrepareEnvResult{}, err
	}

	proxyURL, proxyToken, err := resolveMCPProxy(params.Config, params.Env)
	if err != nil {
		return PrepareEnvResult{}, err
	}

	stageCmd, err := parseStageCommand(params.Config)
	if err != nil {
		return PrepareEnvResult{}, err
	}

	sanitizedEnv := sanitizeContainerEnv(params.Env)
	sanitizedEnv["GIT_TERMINAL_PROMPT"] = "0"
	sanitizedEnv["GH_CONFIG_DIR"] = "/nonexistent"
	if hookPath != "" {
		sanitizedEnv["FACTORY_HOOK_BIN"] = containerHookBinaryPath
	}
	if proxyURL != "" {
		sanitizedEnv["FACTORY_MCP_PROXY_URL"] = proxyURL
		sanitizedEnv["FACTORY_MCP_PROXY_TOKEN"] = proxyToken
	}
	if len(allowDomains) > 0 {
		sanitizedEnv["FACTORY_NETWORK_ALLOW_DOMAINS"] = strings.Join(allowDomains, ",")
	}
	if len(allowCIDRs) > 0 {
		sanitizedEnv["FACTORY_NETWORK_ALLOW_CIDRS"] = strings.Join(allowCIDRs, ",")
	}

	containerName := buildContainerName(envID)
	mountSpec := workspaceDir + ":" + defaultContainerWorkDir
	if params.ReadOnly {
		mountSpec += ":ro"
	}

	args := []string{
		"run", "-d",
		"--init",
		"--name", containerName,
		"--network=" + netMode,
		"--cap-drop=ALL",
		"--security-opt=no-new-privileges:true",
		"--pids-limit=512",
		"--label=neowarp.factory.runner=" + RunnerID,
		"--label=neowarp.factory.env_id=" + envID,
		"-w", defaultContainerWorkDir,
		"-v", mountSpec,
	}
	if cfg.MemoryLimit != "" {
		args = append(args, "--memory="+cfg.MemoryLimit)
	}
	if cfg.CPULimit > 0 {
		args = append(args, "--cpus="+strconv.FormatFloat(cfg.CPULimit, 'f', -1, 64))
	}
	if hookPath != "" {
		args = append(args, "-v", hookPath+":"+containerHookBinaryPath+":ro")
	}
	if len(allowDomains) > 0 || len(allowCIDRs) > 0 {
		args = append(args, "--label=neowarp.factory.network_policy=allowlist")
	} else {
		args = append(args, "--label=neowarp.factory.network_policy=none")
	}
	args = appendSortedEnvFlags(args, sanitizedEnv)
	args = append(args, image, "sh", "-c", "trap 'exit 0' TERM INT; while :; do sleep 3600; done")

	var stdout bytes.Buffer
	stderr := NewRingBuffer(DefaultStderrRingBytes)
	cmdRes, runErr := r.exec.Run(ctxOrBg(ctx), CommandSpec{
		Binary: cfg.DockerBinary,
		Args:   args,
		Env:    dockerCLIEnv(cfg.DockerHost),
		Stdout: &stdout,
		Stderr: stderr,
	})
	if runErr != nil || cmdRes.ExitCode != 0 {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" && runErr != nil {
			detail = runErr.Error()
		}
		return PrepareEnvResult{}, fmt.Errorf("docker run failed (exit=%d): %s", cmdRes.ExitCode, detail)
	}

	cid := strings.TrimSpace(stdout.String())
	if idx := strings.IndexAny(cid, "\r\n"); idx >= 0 {
		cid = strings.TrimSpace(cid[:idx])
	}
	if cid == "" {
		cid = containerName
	}

	env := &containerEnv{
		EnvID:        envID,
		ContainerID:  cid,
		WorkDir:      defaultContainerWorkDir,
		StageCommand: stageCmd,
	}

	r.mu.Lock()
	if _, dup := r.envs[envID]; dup {
		r.mu.Unlock()
		r.forceRemoveContainer(cfg, cid)
		return PrepareEnvResult{}, fmt.Errorf("env_id %q already provisioned", envID)
	}
	r.envs[envID] = env
	r.mu.Unlock()

	return PrepareEnvResult{
		EnvID:       envID,
		WorkDir:     defaultContainerWorkDir,
		SandboxTier: SandboxTier,
	}, nil
}

// ExecStage executes a stage command inside a provisioned container and streams output events.
func (r *DockerRunner) ExecStage(ctx context.Context, params ExecStageParams) (ExecStageResult, error) {
	env, cfg, err := r.lookupEnv(params.EnvID)
	if err != nil {
		return ExecStageResult{}, err
	}

	stageCmd, err := resolveStageExecCommand(env, params.Harness)
	if err != nil {
		return ExecStageResult{}, err
	}

	stageProxyURL, stageProxyToken, err := resolveMCPProxy(nil, params.Env)
	if err != nil {
		return ExecStageResult{}, err
	}

	execID := randomHex(8)
	execEnv := sanitizeContainerEnv(params.Env)
	execEnv["NEOWARP_EXEC_ID"] = execID
	if stageProxyURL != "" {
		execEnv["FACTORY_MCP_PROXY_URL"] = stageProxyURL
		execEnv["FACTORY_MCP_PROXY_TOKEN"] = stageProxyToken
	}
	if params.StageRunID != "" {
		execEnv["FACTORY_STAGE_RUN_ID"] = params.StageRunID
	}
	if params.Harness != "" {
		execEnv["FACTORY_HARNESS"] = params.Harness
	}
	if params.Model != "" {
		execEnv["FACTORY_MODEL"] = params.Model
	}
	if params.SystemPrompt != "" {
		execEnv["FACTORY_SYSTEM_PROMPT"] = params.SystemPrompt
	}

	args := []string{"exec", "-i", "-w", env.WorkDir}
	args = appendSortedEnvFlags(args, execEnv)
	args = append(args, env.ContainerID)
	args = append(args, stageCmd...)

	timeout := defaultExecTimeout
	if params.TimeoutMs > 0 {
		timeout = time.Duration(params.TimeoutMs) * time.Millisecond
	}

	execCtx, cancel := r.registerExecContext(env.EnvID, execID, ctx, timeout)
	defer cancel()

	var seq atomic.Int64
	if params.AfterSeq > 0 {
		seq.Store(params.AfterSeq)
	}
	stdoutRing := NewRingBuffer(DefaultStdoutCapBytes)
	stderrRing := NewRingBuffer(DefaultStderrRingBytes)
	stdoutWriter := &streamCaptureWriter{
		ring: stdoutRing, envID: env.EnvID, stage: params.StageRunID,
		stream: "stdout", seq: &seq, emit: r.emit,
	}
	stderrWriter := &streamCaptureWriter{
		ring: stderrRing, envID: env.EnvID, stage: params.StageRunID,
		stream: "stderr", seq: &seq, emit: r.emit,
	}

	var stdin io.Reader
	if params.Prompt != "" {
		stdin = strings.NewReader(params.Prompt)
	}

	cmdRes, runErr := r.exec.Run(execCtx, CommandSpec{
		Binary: cfg.DockerBinary,
		Args:   args,
		Env:    dockerCLIEnv(cfg.DockerHost),
		Stdin:  stdin,
		Stdout: stdoutWriter,
		Stderr: stderrWriter,
	})

	timedOut := cmdRes.TimedOut || errors.Is(execCtx.Err(), context.DeadlineExceeded)
	if timedOut || execCtx.Err() != nil {
		r.killExecInContainer(cfg, env.ContainerID, execID)
	}

	out := stdoutRing.String()
	if out == "" && stderrRing.String() != "" && cmdRes.ExitCode != 0 {
		out = stderrRing.String()
	}

	res := ExecStageResult{
		ExitCode: cmdRes.ExitCode,
		Output:   out,
		LastSeq:  seq.Load(),
		TimedOut: timedOut,
	}
	if timedOut {
		res.ExitCode = -1
		return res, nil
	}
	if runErr != nil {
		res.ExitCode = -1
		return res, runErr
	}
	return res, nil
}

// ExecShell runs a bounded verification command inside a container with an 8 KiB stderr ring.
func (r *DockerRunner) ExecShell(ctx context.Context, params ExecShellParams) (ExecShellResult, error) {
	env, cfg, err := r.lookupEnv(params.EnvID)
	if err != nil {
		return ExecShellResult{}, err
	}
	cmdText := strings.TrimSpace(params.Command)
	if cmdText == "" {
		return ExecShellResult{}, errors.New("command is required")
	}

	workDir, err := resolveContainerWorkDir(params.WorkDir, env.WorkDir)
	if err != nil {
		return ExecShellResult{}, err
	}

	shellProxyURL, shellProxyToken, err := resolveMCPProxy(nil, params.Env)
	if err != nil {
		return ExecShellResult{}, err
	}

	execID := randomHex(8)
	execEnv := sanitizeContainerEnv(params.Env)
	execEnv["NEOWARP_EXEC_ID"] = execID
	if shellProxyURL != "" {
		execEnv["FACTORY_MCP_PROXY_URL"] = shellProxyURL
		execEnv["FACTORY_MCP_PROXY_TOKEN"] = shellProxyToken
	}

	args := []string{"exec", "-w", workDir}
	args = appendSortedEnvFlags(args, execEnv)
	args = append(args, env.ContainerID)
	if len(params.Args) > 0 {
		args = append(args, cmdText)
		args = append(args, params.Args...)
	} else {
		args = append(args, "sh", "-c", cmdText)
	}

	timeout := defaultExecTimeout
	if params.TimeoutMs > 0 {
		timeout = time.Duration(params.TimeoutMs) * time.Millisecond
	}
	maxStderr := params.MaxStderrBytes
	if maxStderr <= 0 {
		maxStderr = DefaultStderrRingBytes
	}

	execCtx, cancel := r.registerExecContext(env.EnvID, execID, ctx, timeout)
	defer cancel()

	var seq atomic.Int64
	stdoutRing := NewRingBuffer(DefaultStdoutCapBytes)
	stderrRing := NewRingBuffer(maxStderr)
	stdoutWriter := &streamCaptureWriter{
		ring: stdoutRing, envID: env.EnvID, stream: "stdout", seq: &seq, emit: r.emit,
	}
	stderrWriter := &streamCaptureWriter{
		ring: stderrRing, envID: env.EnvID, stream: "stderr", seq: &seq, emit: r.emit,
	}

	start := time.Now()
	cmdRes, runErr := r.exec.Run(execCtx, CommandSpec{
		Binary: cfg.DockerBinary,
		Args:   args,
		Env:    dockerCLIEnv(cfg.DockerHost),
		Stdout: stdoutWriter,
		Stderr: stderrWriter,
	})
	durMs := time.Since(start).Milliseconds()

	timedOut := cmdRes.TimedOut || errors.Is(execCtx.Err(), context.DeadlineExceeded)
	if timedOut || execCtx.Err() != nil {
		r.killExecInContainer(cfg, env.ContainerID, execID)
	}

	res := ExecShellResult{
		ExitCode:        cmdRes.ExitCode,
		Stdout:          stdoutRing.String(),
		StderrTail:      stderrRing.String(),
		StderrTruncated: stderrRing.Truncated(),
		TimedOut:        timedOut,
		DurationMs:      durMs,
	}
	if timedOut {
		res.ExitCode = -1
		return res, nil
	}
	if runErr != nil {
		res.ExitCode = -1
		return res, runErr
	}
	return res, nil
}

// ExportPatch extracts an offline bounded git diff patch from the mounted workspace container.
func (r *DockerRunner) ExportPatch(ctx context.Context, params ExportPatchParams) (ExportPatchResult, error) {
	env, cfg, err := r.lookupEnv(params.EnvID)
	if err != nil {
		return ExportPatchResult{}, err
	}
	baseRef := strings.TrimSpace(params.BaseRef)
	if baseRef == "" {
		baseRef = "HEAD"
	}
	if err := validateGitRef(baseRef); err != nil {
		return ExportPatchResult{}, err
	}
	maxBytes := params.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultPatchMaxBytes
	}

	gitBaseArgs := []string{
		"exec",
		"-w", env.WorkDir,
		"-e", "GIT_ALLOW_PROTOCOL=",
		"-e", "GIT_NO_LAZY_FETCH=1",
		"-e", "GIT_TERMINAL_PROMPT=0",
		env.ContainerID,
		"git", "-c", "core.hooksPath=/dev/null", "-c", "safe.directory=" + env.WorkDir,
	}

	baseSHA := r.runGitRevParse(ctx, cfg, gitBaseArgs, baseRef)
	headSHA := r.runGitRevParse(ctx, cfg, gitBaseArgs, "HEAD")

	diffArgs := append(append([]string(nil), gitBaseArgs...), "diff", "--binary", baseRef, "--")
	patchBuf := newCappedPrefixWriter(maxBytes)
	stderr := NewRingBuffer(DefaultStderrRingBytes)

	cmdRes, runErr := r.exec.Run(ctxOrBg(ctx), CommandSpec{
		Binary: cfg.DockerBinary,
		Args:   diffArgs,
		Env:    dockerCLIEnv(cfg.DockerHost),
		Stdout: patchBuf,
		Stderr: stderr,
	})
	if runErr != nil || cmdRes.ExitCode != 0 {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" && runErr != nil {
			detail = runErr.Error()
		}
		return ExportPatchResult{}, fmt.Errorf("offline git diff failed (exit=%d): %s", cmdRes.ExitCode, detail)
	}

	patch := patchBuf.String()
	sum := sha256.Sum256([]byte(patch))
	return ExportPatchResult{
		Patch:     patch,
		BaseSHA:   baseSHA,
		HeadSHA:   headSHA,
		SHA256:    hex.EncodeToString(sum[:]),
		Truncated: patchBuf.Truncated(),
	}, nil
}

// Destroy cancels in-flight execs and force-removes one tracked Docker container.
func (r *DockerRunner) Destroy(ctx context.Context, params DestroyParams) (DestroyResult, error) {
	envID := strings.TrimSpace(params.EnvID)
	if envID == "" {
		return DestroyResult{Destroyed: false}, errors.New("env_id is required")
	}
	r.mu.Lock()
	env, ok := r.envs[envID]
	cfg := r.cfg
	var toCancel []context.CancelFunc
	if ok {
		delete(r.envs, envID)
		for _, fn := range r.cancels[envID] {
			toCancel = append(toCancel, fn)
		}
		delete(r.cancels, envID)
	}
	r.mu.Unlock()

	for _, fn := range toCancel {
		fn()
	}
	if !ok {
		return DestroyResult{Destroyed: false}, nil
	}

	rmCtx, cancel := context.WithTimeout(ctxOrBg(ctx), cleanupDockerTimeout)
	defer cancel()
	stderr := NewRingBuffer(DefaultStderrRingBytes)
	cmdRes, runErr := r.exec.Run(rmCtx, CommandSpec{
		Binary: cfg.DockerBinary,
		Args:   []string{"rm", "-f", env.ContainerID},
		Env:    dockerCLIEnv(cfg.DockerHost),
		Stderr: stderr,
	})
	if runErr != nil || cmdRes.ExitCode != 0 {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" && runErr != nil {
			detail = runErr.Error()
		}
		return DestroyResult{Destroyed: false}, fmt.Errorf("docker rm -f %s failed: %s", env.ContainerID, detail)
	}
	return DestroyResult{Destroyed: true}, nil
}

// Shutdown cancels all active executions and force-removes every tracked container.
func (r *DockerRunner) Shutdown(ctx context.Context) error {
	r.mu.Lock()
	cfg := r.cfg
	envs := make([]*containerEnv, 0, len(r.envs))
	for id, env := range r.envs {
		envs = append(envs, env)
		delete(r.envs, id)
	}
	var toCancel []context.CancelFunc
	for envID, m := range r.cancels {
		for _, fn := range m {
			toCancel = append(toCancel, fn)
		}
		delete(r.cancels, envID)
	}
	r.mu.Unlock()

	for _, fn := range toCancel {
		fn()
	}

	sort.Slice(envs, func(i, j int) bool { return envs[i].EnvID < envs[j].EnvID })
	var errs []error
	for _, env := range envs {
		rmCtx, cancel := context.WithTimeout(ctxOrBg(ctx), cleanupDockerTimeout)
		stderr := NewRingBuffer(DefaultStderrRingBytes)
		cmdRes, runErr := r.exec.Run(rmCtx, CommandSpec{
			Binary: cfg.DockerBinary,
			Args:   []string{"rm", "-f", env.ContainerID},
			Env:    dockerCLIEnv(cfg.DockerHost),
			Stderr: stderr,
		})
		cancel()
		if runErr != nil || cmdRes.ExitCode != 0 {
			detail := strings.TrimSpace(stderr.String())
			if detail == "" && runErr != nil {
				detail = runErr.Error()
			}
			errs = append(errs, fmt.Errorf("docker rm -f %s: %s", env.ContainerID, detail))
		}
	}
	return errors.Join(errs...)
}

func (r *DockerRunner) lookupEnv(envID string) (*containerEnv, RunnerConfig, error) {
	id := strings.TrimSpace(envID)
	if id == "" {
		return nil, RunnerConfig{}, errors.New("env_id is required")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	env, ok := r.envs[id]
	if !ok {
		return nil, RunnerConfig{}, fmt.Errorf("unknown container env_id %q", id)
	}
	return env, r.cfg, nil
}

func (r *DockerRunner) registerExecContext(
	envID, execID string, parent context.Context, timeout time.Duration,
) (context.Context, context.CancelFunc) {
	execCtx, cancel := context.WithTimeout(ctxOrBg(parent), timeout)
	r.mu.Lock()
	if r.cancels[envID] == nil {
		r.cancels[envID] = make(map[string]context.CancelFunc)
	}
	r.cancels[envID][execID] = cancel
	r.mu.Unlock()

	return execCtx, func() {
		cancel()
		r.mu.Lock()
		if m := r.cancels[envID]; m != nil {
			delete(m, execID)
			if len(m) == 0 {
				delete(r.cancels, envID)
			}
		}
		r.mu.Unlock()
	}
}

func (r *DockerRunner) killExecInContainer(cfg RunnerConfig, containerID, execID string) {
	killCtx, cancel := context.WithTimeout(context.Background(), killInContainerTimeout)
	defer cancel()
	script := fmt.Sprintf(
		`for p in /proc/[0-9]*; do pid=${p#/proc/}; [ "$pid" = "$$" ] && continue; `+
			`grep -q "NEOWARP_EXEC_ID=%s" "$p/environ" 2>/dev/null && kill -9 "$pid" 2>/dev/null || true; done`,
		execID,
	)
	_, _ = r.exec.Run(killCtx, CommandSpec{
		Binary: cfg.DockerBinary,
		Args:   []string{"exec", containerID, "sh", "-c", script},
		Env:    dockerCLIEnv(cfg.DockerHost),
	})
}

func (r *DockerRunner) forceRemoveContainer(cfg RunnerConfig, containerID string) {
	rmCtx, cancel := context.WithTimeout(context.Background(), cleanupDockerTimeout)
	defer cancel()
	_, _ = r.exec.Run(rmCtx, CommandSpec{
		Binary: cfg.DockerBinary,
		Args:   []string{"rm", "-f", containerID},
		Env:    dockerCLIEnv(cfg.DockerHost),
	})
}

func (r *DockerRunner) runGitRevParse(ctx context.Context, cfg RunnerConfig, baseArgs []string, ref string) string {
	var stdout bytes.Buffer
	args := append(append([]string(nil), baseArgs...), "rev-parse", "--verify", ref)
	res, err := r.exec.Run(ctxOrBg(ctx), CommandSpec{
		Binary: cfg.DockerBinary,
		Args:   args,
		Env:    dockerCLIEnv(cfg.DockerHost),
		Stdout: &stdout,
	})
	if err != nil || res.ExitCode != 0 {
		return ""
	}
	return strings.TrimSpace(stdout.String())
}

func parseRunnerConfig(base RunnerConfig, raw map[string]any) (RunnerConfig, error) {
	cfg := base
	if len(raw) == 0 {
		return cfg, nil
	}
	if v, ok := stringSetting(raw, "default_image"); ok && v != "" {
		if err := validateImageName(v); err != nil {
			return RunnerConfig{}, err
		}
		cfg.DefaultImage = v
	}
	if v, ok := stringSetting(raw, "docker_binary"); ok && v != "" {
		if strings.ContainsAny(v, "\x00\r\n") {
			return RunnerConfig{}, errors.New("docker_binary contains control characters")
		}
		cfg.DockerBinary = v
	}
	if v, ok := stringSetting(raw, "docker_host"); ok {
		if strings.ContainsAny(v, "\x00\r\n") {
			return RunnerConfig{}, errors.New("docker_host contains control characters")
		}
		cfg.DockerHost = v
	}
	if v, ok := stringSetting(raw, "memory_limit"); ok && v != "" {
		if !reMemoryLimit.MatchString(v) {
			return RunnerConfig{}, fmt.Errorf("invalid memory_limit %q", v)
		}
		cfg.MemoryLimit = v
	}
	if v, ok := floatSetting(raw, "cpu_limit"); ok {
		if v <= 0 || v > maxCPULimit {
			return RunnerConfig{}, fmt.Errorf("invalid cpu_limit %v", v)
		}
		cfg.CPULimit = v
	}
	if v, ok := stringSetting(raw, "network_mode"); ok && v != "" {
		mode := strings.ToLower(v)
		if mode == "host" || strings.HasPrefix(mode, "container:") || strings.ContainsAny(mode, "\x00\r\n\t ") {
			return RunnerConfig{}, fmt.Errorf("forbidden network_mode %q", v)
		}
		cfg.NetworkMode = mode
	}
	if v, ok := stringSetting(raw, "hook_binary_path"); ok {
		cfg.HookBinaryPath = v
	}
	return cfg, nil
}

func resolveNetworkPolicy(policy *NetworkPolicy, cfgMode string) (string, []string, []string, error) {
	if policy == nil {
		return "none", nil, nil, nil
	}
	mode := strings.ToLower(strings.TrimSpace(policy.Mode))
	switch mode {
	case "", "none", "offline", "disabled", "deny":
		return "none", nil, nil, nil
	case "allowlist":
		domains, err := cleanNetworkEntries(policy.AllowDomains)
		if err != nil {
			return "", nil, nil, fmt.Errorf("invalid allow_domains: %w", err)
		}
		cidrs, err := cleanNetworkEntries(policy.AllowCIDRs)
		if err != nil {
			return "", nil, nil, fmt.Errorf("invalid allow_cidrs: %w", err)
		}
		if len(domains) == 0 && len(cidrs) == 0 {
			return "none", nil, nil, nil
		}
		netName := strings.TrimSpace(cfgMode)
		if netName == "" || netName == "none" {
			netName = "bridge"
		}
		if netName == "host" || strings.HasPrefix(netName, "container:") {
			return "", nil, nil, fmt.Errorf("forbidden network_mode %q", netName)
		}
		return netName, domains, cidrs, nil
	default:
		return "", nil, nil, fmt.Errorf("unsupported or forbidden network_policy mode %q", policy.Mode)
	}
}

func cleanNetworkEntries(entries []string) ([]string, error) {
	var out []string
	for _, raw := range entries {
		item := strings.TrimSpace(raw)
		if item == "" {
			continue
		}
		if strings.ContainsAny(item, ", \t\r\n\x00") {
			return nil, fmt.Errorf("invalid entry %q", raw)
		}
		out = append(out, item)
	}
	return out, nil
}

func resolveHookBinary(defaultPath string, cfg map[string]any) (string, error) {
	candidate := strings.TrimSpace(defaultPath)
	if v, ok := stringSetting(cfg, "hook_binary_path"); ok && v != "" {
		candidate = v
	}
	if candidate == "" {
		return "", nil
	}
	if strings.ContainsAny(candidate, "\x00\r\n") {
		return "", errors.New("hook_binary_path contains control characters")
	}
	abs, err := filepath.Abs(candidate)
	if err != nil {
		return "", fmt.Errorf("resolve hook_binary_path: %w", err)
	}
	if isForbiddenCredentialPath(abs) {
		return "", fmt.Errorf("hook_binary_path %q targets a forbidden credential path", candidate)
	}
	info, err := os.Lstat(abs)
	if err != nil {
		return "", fmt.Errorf("stat hook_binary_path: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("hook_binary_path must not be a symlink")
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("hook_binary_path must be a regular file")
	}
	f, err := os.Open(abs)
	if err != nil {
		return "", fmt.Errorf("open hook_binary_path: %w", err)
	}
	defer func() { _ = f.Close() }()
	var header [4]byte
	if _, err := io.ReadFull(f, header[:]); err != nil || !bytes.Equal(header[:], elfMagic) {
		return "", errors.New("hook_binary_path must be a Linux ELF binary")
	}
	return abs, nil
}

func resolveMCPProxy(cfg map[string]any, env map[string]string) (string, string, error) {
	proxyURL := strings.TrimSpace(env["FACTORY_MCP_PROXY_URL"])
	proxyToken := strings.TrimSpace(env["FACTORY_MCP_PROXY_TOKEN"])
	if v, ok := stringSetting(cfg, "mcp_proxy_url"); ok && v != "" {
		proxyURL = v
	}
	if v, ok := stringSetting(cfg, "mcp_proxy_token"); ok && v != "" {
		proxyToken = v
	}
	if nested, ok := cfg["session_mcp_proxy"].(map[string]any); ok {
		if v, ok := stringSetting(nested, "url"); ok && v != "" {
			proxyURL = v
		}
		if v, ok := stringSetting(nested, "token"); ok && v != "" {
			proxyToken = v
		}
	}
	if proxyURL == "" && proxyToken == "" {
		return "", "", nil
	}
	if proxyURL == "" || proxyToken == "" {
		return "", "", errors.New("session_mcp_proxy requires both FACTORY_MCP_PROXY_URL and FACTORY_MCP_PROXY_TOKEN")
	}
	if strings.ContainsAny(proxyURL, "\x00\r\n") {
		return "", "", errors.New("invalid FACTORY_MCP_PROXY_URL")
	}
	parsed, err := url.Parse(proxyURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", "", fmt.Errorf("invalid FACTORY_MCP_PROXY_URL %q", proxyURL)
	}
	if !isValid256BitToken(proxyToken) {
		return "", "", errors.New("FACTORY_MCP_PROXY_TOKEN must be a valid 256-bit secret token")
	}
	return proxyURL, proxyToken, nil
}

func isValid256BitToken(tok string) bool {
	if strings.ContainsAny(tok, " \t\r\n\x00") {
		return false
	}
	if decoded, err := hex.DecodeString(tok); err == nil && len(decoded) >= minProxyTokenBytes {
		return true
	}
	for _, enc := range []*base64.Encoding{
		base64.RawURLEncoding,
		base64.URLEncoding,
		base64.RawStdEncoding,
		base64.StdEncoding,
	} {
		if decoded, err := enc.DecodeString(tok); err == nil && len(decoded) >= minProxyTokenBytes {
			return true
		}
	}
	return false
}

func parseStageCommand(cfg map[string]any) ([]string, error) {
	if len(cfg) == 0 {
		return nil, nil
	}
	raw, ok := cfg["stage_command"]
	if !ok || raw == nil {
		return nil, nil
	}
	switch v := raw.(type) {
	case string:
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			return nil, nil
		}
		if strings.ContainsAny(trimmed, "\x00\r\n") || strings.HasPrefix(trimmed, "-") {
			return nil, errors.New("invalid stage_command")
		}
		return []string{trimmed}, nil
	case []any:
		var out []string
		for _, item := range v {
			s, ok := item.(string)
			if !ok || strings.ContainsAny(s, "\x00\r\n") {
				return nil, errors.New("invalid stage_command entry")
			}
			out = append(out, s)
		}
		if len(out) > 0 && strings.HasPrefix(strings.TrimSpace(out[0]), "-") {
			return nil, errors.New("invalid stage_command executable")
		}
		return out, nil
	default:
		return nil, errors.New("stage_command must be string or string list")
	}
}

func resolveStageExecCommand(env *containerEnv, harness string) ([]string, error) {
	if len(env.StageCommand) > 0 {
		return append([]string(nil), env.StageCommand...), nil
	}
	h := strings.TrimSpace(harness)
	if h == "" {
		return []string{"neowarp-agent"}, nil
	}
	if strings.HasPrefix(h, "-") || strings.ContainsAny(h, " \t\r\n\x00") {
		return nil, fmt.Errorf("invalid harness %q", harness)
	}
	return []string{h}, nil
}

func sanitizeContainerEnv(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for rawKey, val := range in {
		key := strings.TrimSpace(rawKey)
		if key == "" || strings.ContainsAny(key, "=\x00\r\n \t") || strings.ContainsRune(val, '\x00') {
			continue
		}
		upper := strings.ToUpper(key)
		if upper == "FACTORY_MCP_PROXY_URL" || upper == "FACTORY_MCP_PROXY_TOKEN" || upper == "FACTORY_HOOK_BIN" {
			continue
		}
		if _, blocked := blockedContainerEnvKeys[upper]; blocked {
			continue
		}
		out[key] = val
	}
	return out
}

func validateWorkspaceDir(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("workspace_dir is required")
	}
	if strings.ContainsAny(trimmed, "\x00\r\n") {
		return "", errors.New("workspace_dir contains control characters")
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", fmt.Errorf("resolve workspace_dir: %w", err)
	}
	if isForbiddenCredentialPath(abs) {
		return "", fmt.Errorf("workspace_dir %q targets a forbidden host credential directory", raw)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("stat workspace_dir: %w", err)
	}
	if !info.IsDir() {
		return "", errors.New("workspace_dir must be a directory")
	}
	return abs, nil
}

func isForbiddenCredentialPath(abs string) bool {
	slash := strings.ToLower(filepath.ToSlash(abs))
	for _, seg := range forbiddenHostPathSegments {
		if strings.HasSuffix(slash, seg) || strings.Contains(slash, seg+"/") {
			return true
		}
	}
	return false
}

func validateImageName(img string) error {
	if img == "" || strings.HasPrefix(img, "-") || strings.ContainsAny(img, " \t\r\n\x00") {
		return fmt.Errorf("invalid container image %q", img)
	}
	return nil
}

func validateGitRef(ref string) error {
	if ref == "" || strings.HasPrefix(ref, "-") || strings.ContainsAny(ref, " \t\r\n\x00") {
		return fmt.Errorf("invalid git base_ref %q", ref)
	}
	return nil
}

func resolveContainerWorkDir(reqDir, defaultDir string) (string, error) {
	d := strings.TrimSpace(reqDir)
	if d == "" {
		return defaultDir, nil
	}
	if strings.ContainsAny(d, "\x00\r\n") || strings.HasPrefix(d, "-") {
		return "", fmt.Errorf("invalid work_dir %q", reqDir)
	}
	return d, nil
}

func parseDockerVersion(raw string) (int, int, bool) {
	m := reDockerVer.FindStringSubmatch(strings.TrimSpace(raw))
	if len(m) < 3 {
		return 0, 0, false
	}
	major, err1 := strconv.Atoi(m[1])
	minor, err2 := strconv.Atoi(m[2])
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return major, minor, true
}

func dockerCLIEnv(dockerHost string) []string {
	base := os.Environ()
	host := strings.TrimSpace(dockerHost)
	if host == "" {
		return base
	}
	out := make([]string, 0, len(base)+1)
	for _, entry := range base {
		if k, _, ok := strings.Cut(entry, "="); ok && strings.EqualFold(k, "DOCKER_HOST") {
			continue
		}
		out = append(out, entry)
	}
	return append(out, "DOCKER_HOST="+host)
}

func appendSortedEnvFlags(args []string, env map[string]string) []string {
	if len(env) == 0 {
		return args
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		args = append(args, "-e", k+"="+env[k])
	}
	return args
}

func buildContainerName(envID string) string {
	slug := strings.Trim(reSafeSlug.ReplaceAllString(strings.ToLower(envID), "-"), "-.")
	if slug == "" {
		slug = "sandbox"
	}
	if len(slug) > 32 {
		slug = slug[:32]
	}
	return "neowarp-factory-" + slug + "-" + randomHex(4)
}

func randomHex(numBytes int) string {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return strconv.FormatInt(time.Now().UTC().UnixNano(), 16)
	}
	return hex.EncodeToString(buf)
}

func stringSetting(m map[string]any, key string) (string, bool) {
	if len(m) == 0 {
		return "", false
	}
	raw, ok := m[key]
	if !ok || raw == nil {
		return "", false
	}
	s, ok := raw.(string)
	if !ok {
		return "", false
	}
	return strings.TrimSpace(s), true
}

func floatSetting(m map[string]any, key string) (float64, bool) {
	if len(m) == 0 {
		return 0, false
	}
	raw, ok := m[key]
	if !ok || raw == nil {
		return 0, false
	}
	switch v := raw.(type) {
	case float64:
		return v, true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	default:
		return 0, false
	}
}

func ctxOrBg(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}
