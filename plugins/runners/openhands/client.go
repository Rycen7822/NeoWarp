package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Runner metadata, deployment mode enums, and default compatibility settings.
const (
	RunnerID                = "openhands"
	RunnerVersion           = "0.1.0"
	DefaultMinServerVersion = "1.71.1"
	DefaultRequestTimeout   = 30 * time.Second

	ModeLocalDocker = "local_docker"
	ModeCloud       = "cloud"
	ModeMARSMicroVM = "mars_microvm"
)

// SecretLookupFunc resolves a scoped secret via host reverse-RPC without disk persistence.
type SecretLookupFunc func(ctx context.Context, req SecretLookupParams) (SecretLookupResult, error)

// StreamEventFunc forwards runner.stream_event notifications to the Factory host.
type StreamEventFunc func(ev StreamEventNotification)

// LookupSecret describes the OpenHands zero-plaintext secret reference payload.
type LookupSecret struct {
	Kind        string            `json:"kind"`
	URL         string            `json:"url"`
	Headers     map[string]string `json:"headers,omitempty"`
	Description string            `json:"description,omitempty"`
}

// ServerInfo mirrors GET /server_info returned by openhands-agent-server.
type ServerInfo struct {
	Version          string   `json:"version"`
	SDKVersion       string   `json:"sdk_version"`
	ProtocolVersion  int      `json:"protocol_version,omitempty"`
	ExecutionRuntime string   `json:"execution_runtime,omitempty"`
	Capabilities     []string `json:"capabilities,omitempty"`
}

type clientConfig struct {
	serverURL         string
	apiKey            string
	apiKeyEnv         string
	apiKeySecretRef   string
	deploymentMode    string
	minServerVersion  string
	wsAuthMode        string
	marsAgentConfigID string
	cloudOrgID        string
	requestTimeout    time.Duration
}

type sandboxEnv struct {
	envID           string
	workspaceDir    string
	workDir         string
	image           string
	mode            string
	readOnly        bool
	networkPolicy   *NetworkPolicy
	conversationID  string
	conversationURL string
	sandboxID       string
	marsSessionID   string
	sessionAPIKey   string
	snapshotID      string
	paused          bool
	lastSeq         int64
	secretRefs      []string
	activeCancel    context.CancelFunc
}

type sessionFrame struct {
	Type       string          `json:"type"`
	FromSeq    *int64          `json:"from_seq,omitempty"`
	ThroughSeq *int64          `json:"through_seq,omitempty"`
	Seq        int64           `json:"seq,omitempty"`
	Event      json.RawMessage `json:"event,omitempty"`
	ItemID     string          `json:"item_id,omitempty"`
	Kind       string          `json:"kind,omitempty"`
	Content    string          `json:"content,omitempty"`
	Reason     string          `json:"reason,omitempty"`
	Code       string          `json:"code,omitempty"`
	Detail     string          `json:"detail,omitempty"`
}

type parsedEvent struct {
	Kind            string
	ExecutionStatus string
	AssistantText   string
	InputTokens     int64
	OutputTokens    int64
	CachedTokens    int64
	HasStats        bool
}

// Client manages zero-fork OpenHands REST, framed WS, LookupSecret, and pause/resume calls.
type Client struct {
	mu           sync.Mutex
	httpClient   *http.Client
	cfg          clientConfig
	initialized  bool
	secretLookup SecretLookupFunc
	emitEvent    StreamEventFunc
	envs         map[string]*sandboxEnv
}

// NewClient constructs an idle OpenHands runner client with zero background polling loops.
func NewClient(httpClient *http.Client) *Client {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: DefaultRequestTimeout}
	}
	return &Client{
		httpClient: httpClient,
		cfg: clientConfig{
			deploymentMode:   ModeCloud,
			minServerVersion: DefaultMinServerVersion,
			wsAuthMode:       "first_frame",
			requestTimeout:   DefaultRequestTimeout,
		},
		envs: make(map[string]*sandboxEnv),
	}
}

// SetSecretLookup attaches the reverse-RPC host.secret.lookup callback.
func (c *Client) SetSecretLookup(fn SecretLookupFunc) {
	c.mu.Lock()
	c.secretLookup = fn
	c.mu.Unlock()
}

// SetEventEmitter attaches the runner.stream_event notification callback.
func (c *Client) SetEventEmitter(fn StreamEventFunc) {
	c.mu.Lock()
	c.emitEvent = fn
	c.mu.Unlock()
}

// Capabilities returns the declared factoryrunner.v1 capabilities of the OpenHands runner.
func (c *Client) Capabilities() Capabilities {
	return Capabilities{
		PauseResume:   true,
		NetworkPolicy: true,
		SecretLookup:  true,
		Snapshot:      true,
	}
}

// Initialize configures the client and fail-closed probes GET /server_info compatibility.
func (c *Client) Initialize(ctx context.Context, params InitializeParams) InitializeResult {
	cfg := parseClientConfig(params.Settings)
	tier := tierForMode(cfg.deploymentMode)
	res := InitializeResult{
		ProtocolVersion: ProtocolVersion,
		RunnerID:        RunnerID,
		RunnerVersion:   RunnerVersion,
		Compatible:      false,
		SandboxTier:     tier,
		Capabilities:    c.Capabilities(),
	}
	if params.ProtocolVersion != ProtocolVersion {
		res.Message = fmt.Sprintf("unsupported protocol_version %d (want %d)", params.ProtocolVersion, ProtocolVersion)
		return res
	}
	if cfg.serverURL == "" {
		res.Message = "server_url is required for OpenHands runner"
		return res
	}
	if cfg.apiKey == "" && cfg.apiKeySecretRef != "" {
		val, found, err := c.LookupSecret(ctx, "runner:openhands", cfg.apiKeySecretRef, "openhands_api_key")
		if err != nil {
			res.Message = fmt.Sprintf("secret lookup failed for %q: %v", cfg.apiKeySecretRef, err)
			return res
		}
		if !found || strings.TrimSpace(val) == "" {
			res.Message = fmt.Sprintf("secret %q not found", cfg.apiKeySecretRef)
			return res
		}
		cfg.apiKey = strings.TrimSpace(val)
	}

	probeCtx, cancel := context.WithTimeout(ctxOrBackground(ctx), cfg.requestTimeout)
	defer cancel()
	info, err := c.probeServerInfo(probeCtx, cfg)
	if err != nil {
		res.Message = fmt.Sprintf("fail-closed /server_info probe failed: %v", err)
		return res
	}
	if info.ProtocolVersion != 0 && info.ProtocolVersion != ProtocolVersion {
		res.Message = fmt.Sprintf("incompatible upstream protocol_version %d", info.ProtocolVersion)
		return res
	}
	version := extractServerVersion(info)
	if version == "" {
		res.Message = "fail-closed: /server_info omitted a valid semantic version"
		return res
	}
	res.UpstreamVersion = version
	cmp, ok := compareSemver(version, cfg.minServerVersion)
	if !ok {
		res.Message = fmt.Sprintf("fail-closed: unparseable server version %q (min %s)", version, cfg.minServerVersion)
		return res
	}
	if cmp < 0 {
		res.Message = fmt.Sprintf("fail-closed: server version %s is older than minimum %s", version, cfg.minServerVersion)
		return res
	}

	c.mu.Lock()
	c.cfg = cfg
	c.initialized = true
	c.mu.Unlock()

	res.Compatible = true
	res.Message = "ok"
	return res
}

// LookupSecret forwards a scoped secret request via reverse-RPC without writing to disk.
func (c *Client) LookupSecret(ctx context.Context, scope, key, purpose string) (string, bool, error) {
	c.mu.Lock()
	fn := c.secretLookup
	c.mu.Unlock()
	if fn == nil {
		return "", false, errors.New("host secret lookup reverse-RPC is not configured")
	}
	cleanKey := strings.TrimSpace(key)
	if cleanKey == "" {
		return "", false, errors.New("secret key is required")
	}
	res, err := fn(ctxOrBackground(ctx), SecretLookupParams{
		Scope:   strings.TrimSpace(scope),
		Key:     cleanKey,
		Purpose: strings.TrimSpace(purpose),
	})
	if err != nil {
		return "", false, err
	}
	return res.Value, res.Found, nil
}

// BuildLookupSecrets constructs OpenHands LookupSecret entries without embedding plaintext values.
func BuildLookupSecrets(names []string, baseURL, authToken string) map[string]LookupSecret {
	if len(names) == 0 {
		return nil
	}
	prefix := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	out := make(map[string]LookupSecret, len(names))
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}
		target := "/api/settings/secrets/" + url.PathEscape(name)
		if prefix != "" {
			target = prefix + target
		}
		entry := LookupSecret{Kind: "LookupSecret", URL: target}
		if authToken != "" {
			entry.Headers = map[string]string{"X-Session-API-Key": authToken}
		}
		out[name] = entry
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ServeLookupSecret returns an HTTP adapter that forwards allowlisted secret lookups via reverse-RPC.
func (c *Client) ServeLookupSecret(scope string, allowed map[string]struct{}, expectedToken string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if expectedToken != "" {
			provided := strings.TrimSpace(r.Header.Get("X-Session-API-Key"))
			if provided == "" {
				provided = strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
			}
			if subtle.ConstantTimeCompare([]byte(provided), []byte(expectedToken)) != 1 {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
		}
		key := strings.TrimSpace(strings.TrimPrefix(r.URL.Path, "/api/settings/secrets/"))
		if key == "" || strings.Contains(key, "/") {
			http.Error(w, "invalid secret key", http.StatusBadRequest)
			return
		}
		if len(allowed) > 0 {
			if _, ok := allowed[key]; !ok {
				http.Error(w, "forbidden secret key", http.StatusForbidden)
				return
			}
		}
		val, found, err := c.LookupSecret(r.Context(), scope, key, "openhands_lookup_secret")
		if err != nil {
			http.Error(w, "secret lookup failed", http.StatusBadGateway)
			return
		}
		if !found {
			http.Error(w, "secret not found", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"value": val})
	})
}

// PrepareEnv provisions an isolated OpenHands conversation or MARS microVM session.
func (c *Client) PrepareEnv(ctx context.Context, params PrepareEnvParams) (PrepareEnvResult, error) {
	cfg, err := c.requireConfig()
	if err != nil {
		return PrepareEnvResult{}, err
	}
	envID := strings.TrimSpace(params.EnvID)
	if envID == "" {
		return PrepareEnvResult{}, errors.New("env_id is required")
	}
	mode := cfg.deploymentMode
	if override := stringSetting(params.Config, "deployment_mode"); override != "" {
		mode = normalizeMode(override)
	}
	workDir := strings.TrimSpace(params.WorkspaceDir)
	if workDir == "" {
		workDir = "/workspace"
	}
	secretRefs := extractStringSlice(params.Config, "secret_refs")
	if len(secretRefs) == 0 {
		secretRefs = extractStringSlice(params.Config, "secrets")
	}

	env := &sandboxEnv{
		envID:         envID,
		workspaceDir:  params.WorkspaceDir,
		workDir:       workDir,
		image:         strings.TrimSpace(params.Image),
		mode:          mode,
		readOnly:      params.ReadOnly,
		networkPolicy: params.NetworkPolicy,
		secretRefs:    secretRefs,
	}

	if mode == ModeMARSMicroVM {
		configID := stringSetting(params.Config, "mars_agent_config_id")
		if configID == "" {
			configID = cfg.marsAgentConfigID
		}
		if configID != "" {
			sessID, err := c.createMARSSession(ctx, cfg, configID, envID)
			if err != nil {
				return PrepareEnvResult{}, err
			}
			env.marsSessionID = sessID
		}
	}

	created, err := c.createConversation(ctx, cfg, env, "", "", "", "")
	if err != nil {
		return PrepareEnvResult{}, err
	}
	env.conversationID = created.conversationID
	env.conversationURL = created.conversationURL
	env.sandboxID = created.sandboxID
	if env.sandboxID == "" {
		env.sandboxID = created.conversationID
	}
	if env.marsSessionID == "" {
		env.marsSessionID = created.marsSessionID
	}
	if env.marsSessionID == "" && mode == ModeMARSMicroVM {
		env.marsSessionID = created.conversationID
	}
	env.sessionAPIKey = created.sessionAPIKey

	c.mu.Lock()
	c.envs[envID] = env
	c.mu.Unlock()

	return PrepareEnvResult{
		EnvID:       envID,
		WorkDir:     workDir,
		SandboxTier: tierForMode(mode),
	}, nil
}

// ExecStage streams an OpenHands stage over framed WebSocket with first-frame auth and replay safety.
func (c *Client) ExecStage(ctx context.Context, params ExecStageParams) (ExecStageResult, error) {
	cfg, err := c.requireConfig()
	if err != nil {
		return ExecStageResult{}, err
	}
	envID := strings.TrimSpace(params.EnvID)
	if envID == "" {
		return ExecStageResult{}, errors.New("env_id is required")
	}

	runCtx := ctxOrBackground(ctx)
	var cancel context.CancelFunc
	if params.TimeoutMs > 0 {
		runCtx, cancel = context.WithTimeout(runCtx, time.Duration(params.TimeoutMs)*time.Millisecond)
	} else {
		runCtx, cancel = context.WithCancel(runCtx)
	}
	defer cancel()

	env, existing := c.getOrPrepareStageEnv(runCtx, cfg, envID, params)
	if env == nil {
		created, cerr := c.createConversation(
			runCtx, cfg, &sandboxEnv{envID: envID, workDir: "/workspace", mode: cfg.deploymentMode},
			params.StageRunID, params.Harness, params.Model, params.Prompt,
		)
		if cerr != nil {
			return ExecStageResult{}, cerr
		}
		env = &sandboxEnv{
			envID:           envID,
			workDir:         "/workspace",
			mode:            cfg.deploymentMode,
			conversationID:  created.conversationID,
			conversationURL: created.conversationURL,
			sandboxID:       firstNonEmpty(created.sandboxID, created.conversationID),
			marsSessionID:   created.marsSessionID,
			sessionAPIKey:   created.sessionAPIKey,
		}
		c.mu.Lock()
		c.envs[envID] = env
		c.mu.Unlock()
	} else if existing && params.AfterSeq <= 0 && strings.TrimSpace(params.Prompt) != "" {
		if err := c.postPromptEvent(runCtx, cfg, env, params); err != nil {
			return ExecStageResult{}, err
		}
	}

	c.setActiveCancel(envID, cancel)
	defer c.setActiveCancel(envID, nil)

	wsBase := firstNonEmpty(env.conversationURL, cfg.serverURL)
	wsURL, err := BuildSessionWSURL(wsBase, env.conversationID, params.AfterSeq)
	if err != nil {
		return ExecStageResult{}, err
	}
	token := firstNonEmpty(env.sessionAPIKey, cfg.apiKey)
	wsHeaders := http.Header{}
	if token != "" && cfg.wsAuthMode == "header" {
		wsHeaders.Set("Authorization", "Bearer "+token)
	}
	ws, err := DialWebSocket(runCtx, wsURL, wsHeaders)
	if err != nil {
		return ExecStageResult{}, err
	}
	defer ws.Close()

	if token != "" && cfg.wsAuthMode != "header" {
		authMsg := map[string]string{
			"type":            "auth",
			"session_api_key": token,
		}
		if err := ws.WriteJSON(authMsg); err != nil {
			return ExecStageResult{}, fmt.Errorf("send websocket auth frame: %w", err)
		}
	}

	res, err := c.consumeStageStream(runCtx, ws, envID, params.StageRunID, params.AfterSeq)
	c.mu.Lock()
	if cur, ok := c.envs[envID]; ok && res.LastSeq > cur.lastSeq {
		cur.lastSeq = res.LastSeq
	}
	c.mu.Unlock()
	return res, err
}

// ExecShell runs a bounded command via OpenHands Bash API with an 8 KiB stderr ring tail.
func (c *Client) ExecShell(ctx context.Context, params ExecShellParams) (ExecShellResult, error) {
	cfg, err := c.requireConfig()
	if err != nil {
		return ExecShellResult{}, err
	}
	if strings.TrimSpace(params.Command) == "" {
		return ExecShellResult{}, errors.New("command is required")
	}
	maxStderr := params.MaxStderrBytes
	if maxStderr <= 0 {
		maxStderr = DefaultStderrRingBytes
	}

	runCtx := ctxOrBackground(ctx)
	var cancel context.CancelFunc
	if params.TimeoutMs > 0 {
		runCtx, cancel = context.WithTimeout(runCtx, time.Duration(params.TimeoutMs)*time.Millisecond)
	} else {
		runCtx, cancel = context.WithTimeout(runCtx, cfg.requestTimeout)
	}
	defer cancel()

	cmdLine := formatShellCommand(params.Command, params.Args)
	workDir := strings.TrimSpace(params.WorkDir)
	var convID string
	if env := c.getEnv(params.EnvID); env != nil {
		convID = env.conversationID
		if workDir == "" {
			workDir = env.workDir
		}
	}

	payload := map[string]any{
		"command": cmdLine,
	}
	if workDir != "" {
		payload["work_dir"] = workDir
	}
	if convID != "" {
		payload["conversation_id"] = convID
	}
	if len(params.Env) > 0 {
		payload["env"] = params.Env
	}
	if params.TimeoutMs > 0 {
		payload["timeout"] = max(1, params.TimeoutMs/1000)
	}

	start := time.Now()
	var resp struct {
		ExitCode int    `json:"exit_code"`
		Stdout   string `json:"stdout"`
		Stderr   string `json:"stderr"`
		Output   string `json:"output"`
		TimedOut bool   `json:"timed_out"`
	}
	err = c.doJSON(runCtx, cfg, http.MethodPost, "/api/bash/execute_bash_command", payload, &resp)
	elapsed := time.Since(start).Milliseconds()
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return ExecShellResult{ExitCode: -1, TimedOut: true, DurationMs: elapsed}, nil
		}
		return ExecShellResult{}, err
	}

	stdout := resp.Stdout
	if stdout == "" && resp.Output != "" {
		stdout = resp.Output
	}
	ring := NewRingBuffer(maxStderr)
	_, _ = ring.Write([]byte(resp.Stderr))

	return ExecShellResult{
		ExitCode:        resp.ExitCode,
		Stdout:          stdout,
		StderrTail:      ring.String(),
		StderrTruncated: ring.Truncated(),
		TimedOut:        resp.TimedOut,
		DurationMs:      elapsed,
	}, nil
}

// Pause parks a Cloud or MARS sandbox with zero active compute and returns a snapshot_id.
func (c *Client) Pause(ctx context.Context, params PauseParams) (PauseResult, error) {
	cfg, err := c.requireConfig()
	if err != nil {
		return PauseResult{}, err
	}
	envID := strings.TrimSpace(params.EnvID)
	if envID == "" {
		return PauseResult{}, errors.New("env_id is required")
	}

	c.cancelActive(envID)
	env := c.getEnv(envID)
	mode := cfg.deploymentMode
	resourceID := envID
	if env != nil {
		mode = env.mode
		resourceID = pauseResourceID(mode, env)
	}
	endpoint := pauseEndpoint(mode, resourceID)

	var body any
	if strings.TrimSpace(params.Reason) != "" {
		body = map[string]string{"reason": params.Reason}
	}
	var upstream struct {
		SnapshotID string `json:"snapshot_id"`
		Paused     *bool  `json:"paused"`
	}
	if err := c.doJSON(ctxOrBackground(ctx), cfg, http.MethodPost, endpoint, body, &upstream); err != nil {
		return PauseResult{}, err
	}

	snapID := strings.TrimSpace(upstream.SnapshotID)
	if snapID == "" {
		snapID = fmt.Sprintf("ohsnap:%s:%s:%d", mode, resourceID, time.Now().UnixNano())
	}
	c.mu.Lock()
	if cur, ok := c.envs[envID]; ok {
		cur.paused = true
		cur.snapshotID = snapID
	}
	c.mu.Unlock()

	return PauseResult{Paused: true, SnapshotID: snapID}, nil
}

// Resume restores a previously paused sandbox from snapshot_id without starting any idle polling.
func (c *Client) Resume(ctx context.Context, params ResumeParams) (ResumeResult, error) {
	cfg, err := c.requireConfig()
	if err != nil {
		return ResumeResult{}, err
	}
	envID := strings.TrimSpace(params.EnvID)
	if envID == "" {
		return ResumeResult{}, errors.New("env_id is required")
	}

	env := c.getEnv(envID)
	mode := cfg.deploymentMode
	resourceID := envID
	snapID := strings.TrimSpace(params.SnapshotID)
	if env != nil {
		if env.snapshotID != "" && snapID != "" && env.snapshotID != snapID {
			return ResumeResult{}, fmt.Errorf("snapshot_id mismatch: got %q, want %q", snapID, env.snapshotID)
		}
		if snapID == "" {
			snapID = env.snapshotID
		}
		mode = env.mode
		resourceID = pauseResourceID(mode, env)
	} else if parsedMode, parsedRes, ok := parseSnapshotID(snapID); ok {
		mode = parsedMode
		resourceID = parsedRes
	}

	endpoint := resumeEndpoint(mode, resourceID)
	var body any
	if snapID != "" {
		body = map[string]string{"snapshot_id": snapID}
	}
	if err := c.doJSON(ctxOrBackground(ctx), cfg, http.MethodPost, endpoint, body, nil); err != nil {
		return ResumeResult{}, err
	}

	c.mu.Lock()
	if cur, ok := c.envs[envID]; ok {
		cur.paused = false
	}
	c.mu.Unlock()

	return ResumeResult{Resumed: true}, nil
}

// ExportPatch extracts an offline git diff capped at max_bytes with GIT_ALLOW_PROTOCOL disabled.
func (c *Client) ExportPatch(ctx context.Context, params ExportPatchParams) (ExportPatchResult, error) {
	if _, err := c.requireConfig(); err != nil {
		return ExportPatchResult{}, err
	}
	envID := strings.TrimSpace(params.EnvID)
	if envID == "" {
		return ExportPatchResult{}, errors.New("env_id is required")
	}
	baseRef := strings.TrimSpace(params.BaseRef)
	if baseRef != "" && !isSafeGitRef(baseRef) {
		return ExportPatchResult{}, fmt.Errorf("invalid base_ref %q", baseRef)
	}
	maxBytes := params.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultPatchMaxBytes
	}

	offlineEnv := map[string]string{
		"GIT_ALLOW_PROTOCOL":  "",
		"GIT_NO_LAZY_FETCH":   "1",
		"GIT_TERMINAL_PROMPT": "0",
	}

	headRes, err := c.ExecShell(ctx, ExecShellParams{
		EnvID:   envID,
		Command: "git",
		Args:    []string{"-c", "core.hooksPath=/dev/null", "rev-parse", "HEAD"},
		Env:     offlineEnv,
	})
	if err != nil {
		return ExportPatchResult{}, err
	}
	headSHA := strings.TrimSpace(headRes.Stdout)
	baseSHA := headSHA
	if baseRef != "" {
		baseRes, err := c.ExecShell(ctx, ExecShellParams{
			EnvID:   envID,
			Command: "git",
			Args:    []string{"-c", "core.hooksPath=/dev/null", "rev-parse", baseRef},
			Env:     offlineEnv,
		})
		if err != nil {
			return ExportPatchResult{}, err
		}
		if s := strings.TrimSpace(baseRes.Stdout); s != "" {
			baseSHA = s
		}
	}

	diffArgs := []string{"-c", "core.hooksPath=/dev/null", "diff", "--binary"}
	if baseRef != "" {
		diffArgs = append(diffArgs, baseRef)
	} else {
		diffArgs = append(diffArgs, "HEAD")
	}
	diffRes, err := c.ExecShell(ctx, ExecShellParams{
		EnvID:   envID,
		Command: "git",
		Args:    diffArgs,
		Env:     offlineEnv,
	})
	if err != nil {
		return ExportPatchResult{}, err
	}
	if diffRes.ExitCode != 0 {
		return ExportPatchResult{}, fmt.Errorf("git diff failed (exit %d): %s", diffRes.ExitCode, diffRes.StderrTail)
	}

	patch := diffRes.Stdout
	truncated := false
	if len(patch) > maxBytes {
		patch = patch[:maxBytes]
		truncated = true
	}
	sum := sha256.Sum256([]byte(patch))
	return ExportPatchResult{
		Patch:     patch,
		BaseSHA:   baseSHA,
		HeadSHA:   headSHA,
		SHA256:    hex.EncodeToString(sum[:]),
		Truncated: truncated,
	}, nil
}

// Destroy cancels any active stage stream and tears down the upstream sandbox cleanly.
func (c *Client) Destroy(ctx context.Context, params DestroyParams) (DestroyResult, error) {
	cfg, err := c.requireConfig()
	if err != nil {
		return DestroyResult{}, err
	}
	envID := strings.TrimSpace(params.EnvID)
	if envID == "" {
		return DestroyResult{}, errors.New("env_id is required")
	}

	c.mu.Lock()
	env := c.envs[envID]
	delete(c.envs, envID)
	c.mu.Unlock()

	if env != nil && env.activeCancel != nil {
		env.activeCancel()
	}

	mode := cfg.deploymentMode
	target := "/api/conversations/" + url.PathEscape(envID)
	if env != nil {
		mode = env.mode
		if mode == ModeMARSMicroVM {
			target = "/v2/agents/sessions/" + url.PathEscape(firstNonEmpty(env.marsSessionID, env.conversationID, envID))
		} else {
			target = "/api/conversations/" + url.PathEscape(firstNonEmpty(env.conversationID, envID))
		}
	} else if mode == ModeMARSMicroVM {
		target = "/v2/agents/sessions/" + url.PathEscape(envID)
	}

	err = c.doJSON(ctxOrBackground(ctx), cfg, http.MethodDelete, target, nil, nil)
	if err != nil && !isNotFoundStatus(err) {
		return DestroyResult{}, err
	}
	return DestroyResult{Destroyed: true}, nil
}

// Shutdown cancels active stage streams and closes idle HTTP transports cleanly.
func (c *Client) Shutdown(_ context.Context, _ ShutdownParams) ShutdownResult {
	c.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(c.envs))
	for _, env := range c.envs {
		if env.activeCancel != nil {
			cancels = append(cancels, env.activeCancel)
			env.activeCancel = nil
		}
	}
	c.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	c.httpClient.CloseIdleConnections()
	return ShutdownResult{OK: true}
}

func (c *Client) consumeStageStream(
	ctx context.Context,
	ws *WSConn,
	envID, stageRunID string,
	afterSeq int64,
) (ExecStageResult, error) {
	var (
		hasReplayTarget bool
		replayThrough   int64
		inReplay        = afterSeq > 0
		replayOwnsState bool
		replayStatus    string
		liveStatus      string
		lastSeq         = afterSeq
		deltaBuf        strings.Builder
		assistantOut    strings.Builder
		inputTokens     int64
		outputTokens    int64
		cachedTokens    int64
	)

	for {
		raw, err := ws.ReadMessage(ctx)
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return ExecStageResult{
					ExitCode:          -1,
					Output:            chooseStageOutput(assistantOut.String(), deltaBuf.String()),
					LastSeq:           lastSeq,
					InputTokens:       inputTokens,
					OutputTokens:      outputTokens,
					CachedInputTokens: cachedTokens,
					TimedOut:          true,
				}, nil
			}
			var closeErr *WSCloseError
			if errors.As(err, &closeErr) {
				if closeErr.Code == 4001 {
					return ExecStageResult{ExitCode: 1, LastSeq: lastSeq}, fmt.Errorf("openhands websocket auth refused: %w", closeErr)
				}
				if closeErr.Code == 1000 && liveStatus != "" {
					return finalizeStageResult(liveStatus, assistantOut.String(), deltaBuf.String(), lastSeq, inputTokens, outputTokens, cachedTokens), nil
				}
			}
			if errors.Is(err, io.EOF) && liveStatus != "" {
				return finalizeStageResult(liveStatus, assistantOut.String(), deltaBuf.String(), lastSeq, inputTokens, outputTokens, cachedTokens), nil
			}
			return ExecStageResult{ExitCode: 1, LastSeq: lastSeq}, err
		}

		var frame sessionFrame
		if err := json.Unmarshal(raw, &frame); err != nil {
			continue
		}

		switch frame.Type {
		case "sync":
			if frame.FromSeq == nil || frame.ThroughSeq == nil {
				hasReplayTarget = false
				inReplay = false
				replayOwnsState = false
				replayStatus = ""
			} else {
				hasReplayTarget = true
				replayThrough = *frame.ThroughSeq
				inReplay = lastSeq < replayThrough
				replayOwnsState = false
				replayStatus = ""
			}

		case "delta":
			deltaBuf.WriteString(frame.Content)
			streamName := frame.Kind
			if streamName == "" {
				streamName = "stdout"
			}
			c.emit(StreamEventNotification{
				EnvID:       envID,
				StageRunID:  stageRunID,
				Seq:         lastSeq,
				Stream:      streamName,
				Kind:        "delta",
				Data:        frame.Content,
				TimestampMs: time.Now().UnixMilli(),
			})

		case "item_started":
			c.emit(StreamEventNotification{
				EnvID:       envID,
				StageRunID:  stageRunID,
				Seq:         lastSeq,
				Kind:        "item_started",
				Data:        frame.ItemID,
				TimestampMs: time.Now().UnixMilli(),
			})

		case "item_aborted":
			deltaBuf.Reset()
			c.emit(StreamEventNotification{
				EnvID:       envID,
				StageRunID:  stageRunID,
				Seq:         lastSeq,
				Kind:        "item_aborted",
				Data:        frame.Reason,
				TimestampMs: time.Now().UnixMilli(),
			})

		case "durable":
			if frame.Seq > lastSeq {
				lastSeq = frame.Seq
			}
			isReplayFrame := hasReplayTarget && frame.Seq <= replayThrough
			ev := parseOpenHandsEvent(frame.Event)
			if ev.AssistantText != "" {
				assistantOut.Reset()
				assistantOut.WriteString(ev.AssistantText)
			}
			if ev.HasStats {
				inputTokens = ev.InputTokens
				outputTokens = ev.OutputTokens
				cachedTokens = ev.CachedTokens
			}
			c.emit(StreamEventNotification{
				EnvID:       envID,
				StageRunID:  stageRunID,
				Seq:         frame.Seq,
				Kind:        "durable",
				Data:        ev.ExecutionStatus,
				Payload:     frame.Event,
				TimestampMs: time.Now().UnixMilli(),
			})

			if isReplayFrame {
				if ev.ExecutionStatus != "" {
					replayStatus = ev.ExecutionStatus
				}
				if frame.Seq >= replayThrough {
					inReplay = false
					if replayStatus != "" {
						liveStatus = replayStatus
						replayOwnsState = true
					}
				}
			} else {
				inReplay = false
				if ev.ExecutionStatus != "" {
					liveStatus = ev.ExecutionStatus
					replayOwnsState = false
				}
			}

			if !inReplay && isTerminalExecutionStatus(liveStatus) {
				return finalizeStageResult(liveStatus, assistantOut.String(), deltaBuf.String(), lastSeq, inputTokens, outputTokens, cachedTokens), nil
			}

		case "transient":
			ev := parseOpenHandsEvent(frame.Event)
			if inReplay {
				continue
			}
			if ev.ExecutionStatus != "" {
				if replayOwnsState {
					replayOwnsState = false
					continue
				}
				liveStatus = ev.ExecutionStatus
			}
			if ev.HasStats {
				inputTokens = ev.InputTokens
				outputTokens = ev.OutputTokens
				cachedTokens = ev.CachedTokens
			}
			c.emit(StreamEventNotification{
				EnvID:       envID,
				StageRunID:  stageRunID,
				Seq:         lastSeq,
				Kind:        "transient",
				Data:        ev.ExecutionStatus,
				Payload:     frame.Event,
				TimestampMs: time.Now().UnixMilli(),
			})
			if isTerminalExecutionStatus(liveStatus) {
				return finalizeStageResult(liveStatus, assistantOut.String(), deltaBuf.String(), lastSeq, inputTokens, outputTokens, cachedTokens), nil
			}

		case "error":
			c.emit(StreamEventNotification{
				EnvID:       envID,
				StageRunID:  stageRunID,
				Seq:         lastSeq,
				Kind:        "error",
				Data:        frame.Detail,
				TimestampMs: time.Now().UnixMilli(),
			})
			if strings.Contains(strings.ToLower(frame.Code), "auth") {
				return ExecStageResult{ExitCode: 1, LastSeq: lastSeq}, fmt.Errorf("openhands session error (%s): %s", frame.Code, frame.Detail)
			}
		}
	}
}

type createdConversation struct {
	conversationID  string
	conversationURL string
	sandboxID       string
	marsSessionID   string
	sessionAPIKey   string
}

func (c *Client) createConversation(
	ctx context.Context,
	cfg clientConfig,
	env *sandboxEnv,
	stageRunID, harness, model, prompt string,
) (createdConversation, error) {
	wsKind := "LocalWorkspace"
	if env.mode == ModeLocalDocker || env.image != "" {
		wsKind = "DockerExecutionWorkspace"
	}
	workspace := map[string]any{
		"kind":        wsKind,
		"working_dir": env.workDir,
		"read_only":   env.readOnly,
	}
	if env.image != "" {
		workspace["image"] = env.image
	}
	tags := map[string]string{
		"factoryenvid": sanitizeTagValue(env.envID),
	}
	if stageRunID != "" {
		tags["stagerunid"] = sanitizeTagValue(stageRunID)
	}
	payload := map[string]any{
		"workspace": workspace,
		"tags":      tags,
	}
	if env.networkPolicy != nil {
		payload["network_policy"] = env.networkPolicy
	}
	if secrets := BuildLookupSecrets(env.secretRefs, "", cfg.apiKey); len(secrets) > 0 {
		payload["secrets"] = secrets
	}
	if harness != "" {
		payload["harness"] = harness
	}
	if model != "" {
		payload["model"] = model
	}
	if strings.TrimSpace(prompt) != "" {
		payload["initial_message"] = map[string]any{
			"role":    "user",
			"content": []map[string]string{{"type": "text", "text": prompt}},
		}
	}

	var resp struct {
		ID              string `json:"id"`
		ConversationID  string `json:"conversation_id"`
		ConversationURL string `json:"conversation_url"`
		SandboxID       string `json:"sandbox_id"`
		SessionID       string `json:"session_id"`
		SessionAPIKey   string `json:"session_api_key"`
	}
	if err := c.doJSON(ctx, cfg, http.MethodPost, "/api/conversations", payload, &resp); err != nil {
		return createdConversation{}, err
	}
	convID := firstNonEmpty(resp.ID, resp.ConversationID, env.envID)
	return createdConversation{
		conversationID:  convID,
		conversationURL: resp.ConversationURL,
		sandboxID:       firstNonEmpty(resp.SandboxID, convID),
		marsSessionID:   resp.SessionID,
		sessionAPIKey:   resp.SessionAPIKey,
	}, nil
}

func (c *Client) createMARSSession(ctx context.Context, cfg clientConfig, configID, name string) (string, error) {
	var resp struct {
		Session struct {
			ID string `json:"id"`
		} `json:"session"`
		ID string `json:"id"`
	}
	payload := map[string]string{
		"config_id": configID,
		"name":      name,
	}
	if err := c.doJSON(ctx, cfg, http.MethodPost, "/v2/agents/sessions", payload, &resp); err != nil {
		return "", err
	}
	return firstNonEmpty(resp.Session.ID, resp.ID, name), nil
}

func (c *Client) postPromptEvent(ctx context.Context, cfg clientConfig, env *sandboxEnv, params ExecStageParams) error {
	payload := map[string]any{
		"role":    "user",
		"content": []map[string]string{{"type": "text", "text": params.Prompt}},
	}
	if params.SystemPrompt != "" {
		payload["system_prompt"] = params.SystemPrompt
	}
	if params.Model != "" {
		payload["model"] = params.Model
	}
	if params.Harness != "" {
		payload["harness"] = params.Harness
	}
	endpoint := "/api/conversations/" + url.PathEscape(env.conversationID) + "/events"
	return c.doJSON(ctx, cfg, http.MethodPost, endpoint, payload, nil)
}

func (c *Client) probeServerInfo(ctx context.Context, cfg clientConfig) (ServerInfo, error) {
	var info ServerInfo
	if err := c.doJSON(ctx, cfg, http.MethodGet, "/server_info", nil, &info); err != nil {
		return ServerInfo{}, err
	}
	return info, nil
}

type httpStatusError struct {
	status int
	body   string
}

func (e *httpStatusError) Error() string {
	if e.body == "" {
		return fmt.Sprintf("HTTP %d", e.status)
	}
	return fmt.Sprintf("HTTP %d: %s", e.status, e.body)
}

func isNotFoundStatus(err error) bool {
	var st *httpStatusError
	return errors.As(err, &st) && (st.status == http.StatusNotFound || st.status == http.StatusGone)
}

func (c *Client) doJSON(ctx context.Context, cfg clientConfig, method, path string, body any, out any) error {
	fullURL := strings.TrimRight(cfg.serverURL, "/") + path
	var reqBody io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reqBody = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, reqBody)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if cfg.apiKey != "" {
		req.Header.Set("X-Session-API-Key", cfg.apiKey)
		if cfg.deploymentMode == ModeCloud || cfg.deploymentMode == ModeMARSMicroVM {
			req.Header.Set("Authorization", "Bearer "+cfg.apiKey)
		}
	}
	if cfg.cloudOrgID != "" {
		req.Header.Set("X-Org-Id", cfg.cloudOrgID)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(respBytes))
		if len(msg) > 512 {
			msg = msg[:512]
		}
		return &httpStatusError{status: resp.StatusCode, body: msg}
	}
	if out != nil && len(bytes.TrimSpace(respBytes)) > 0 {
		if err := json.Unmarshal(respBytes, out); err != nil {
			return fmt.Errorf("decode %s %s response: %w", method, path, err)
		}
	}
	return nil
}

func (c *Client) requireConfig() (clientConfig, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.initialized || c.cfg.serverURL == "" {
		return clientConfig{}, errors.New("openhands runner is not initialized")
	}
	return c.cfg, nil
}

func (c *Client) getEnv(envID string) *sandboxEnv {
	c.mu.Lock()
	defer c.mu.Unlock()
	env := c.envs[envID]
	if env == nil {
		return nil
	}
	cp := *env
	if env.networkPolicy != nil {
		np := *env.networkPolicy
		cp.networkPolicy = &np
	}
	return &cp
}

func (c *Client) getOrPrepareStageEnv(
	_ context.Context,
	cfg clientConfig,
	envID string,
	params ExecStageParams,
) (*sandboxEnv, bool) {
	if env := c.getEnv(envID); env != nil {
		return env, true
	}
	if params.AfterSeq > 0 {
		env := &sandboxEnv{
			envID:          envID,
			workDir:        "/workspace",
			mode:           cfg.deploymentMode,
			conversationID: envID,
			sandboxID:      envID,
			marsSessionID:  envID,
			lastSeq:        params.AfterSeq,
		}
		c.mu.Lock()
		c.envs[envID] = env
		c.mu.Unlock()
		return env, true
	}
	return nil, false
}

func (c *Client) setActiveCancel(envID string, cancel context.CancelFunc) {
	c.mu.Lock()
	if env, ok := c.envs[envID]; ok {
		env.activeCancel = cancel
	}
	c.mu.Unlock()
}

func (c *Client) cancelActive(envID string) {
	c.mu.Lock()
	var cancel context.CancelFunc
	if env, ok := c.envs[envID]; ok && env.activeCancel != nil {
		cancel = env.activeCancel
		env.activeCancel = nil
	}
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (c *Client) emit(ev StreamEventNotification) {
	c.mu.Lock()
	fn := c.emitEvent
	c.mu.Unlock()
	if fn != nil {
		fn(ev)
	}
}

func parseClientConfig(settings map[string]any) clientConfig {
	cfg := clientConfig{
		serverURL:        strings.TrimSpace(os.Getenv("OPENHANDS_SERVER_URL")),
		apiKeyEnv:        "OPENHANDS_API_KEY",
		deploymentMode:   ModeCloud,
		minServerVersion: DefaultMinServerVersion,
		wsAuthMode:       "first_frame",
		requestTimeout:   DefaultRequestTimeout,
	}
	if v := stringSetting(settings, "server_url"); v != "" {
		cfg.serverURL = v
	}
	if v := stringSetting(settings, "api_key_env"); v != "" {
		cfg.apiKeyEnv = v
	}
	if v := stringSetting(settings, "api_key_secret_ref"); v != "" {
		cfg.apiKeySecretRef = v
	}
	if v := stringSetting(settings, "api_key"); v != "" {
		cfg.apiKey = v
	} else if cfg.apiKeySecretRef == "" && cfg.apiKeyEnv != "" {
		cfg.apiKey = strings.TrimSpace(os.Getenv(cfg.apiKeyEnv))
	}
	if v := stringSetting(settings, "deployment_mode"); v != "" {
		cfg.deploymentMode = normalizeMode(v)
	}
	if v := stringSetting(settings, "min_server_version"); v != "" {
		cfg.minServerVersion = v
	}
	if v := stringSetting(settings, "ws_auth_mode"); v != "" {
		cfg.wsAuthMode = strings.ToLower(v)
	}
	if v := stringSetting(settings, "mars_agent_config_id"); v != "" {
		cfg.marsAgentConfigID = v
	}
	if v := stringSetting(settings, "cloud_org_id"); v != "" {
		cfg.cloudOrgID = v
	}
	if ms := intSetting(settings, "request_timeout_ms"); ms > 0 {
		cfg.requestTimeout = time.Duration(ms) * time.Millisecond
	}
	cfg.serverURL = sanitizeBaseURL(cfg.serverURL)
	return cfg
}

func sanitizeBaseURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return strings.TrimRight(trimmed, "/")
	}
	u.RawQuery = ""
	u.Fragment = ""
	return strings.TrimRight(u.String(), "/")
}

func normalizeMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case ModeLocalDocker, "docker", "local":
		return ModeLocalDocker
	case ModeMARSMicroVM, "mars", "microvm":
		return ModeMARSMicroVM
	default:
		return ModeCloud
	}
}

func tierForMode(mode string) int {
	switch normalizeMode(mode) {
	case ModeLocalDocker:
		return 3
	case ModeMARSMicroVM:
		return 5
	default:
		return 4
	}
}

func pauseResourceID(mode string, env *sandboxEnv) string {
	switch normalizeMode(mode) {
	case ModeMARSMicroVM:
		return firstNonEmpty(env.marsSessionID, env.conversationID, env.envID)
	case ModeCloud:
		return firstNonEmpty(env.sandboxID, env.conversationID, env.envID)
	default:
		return firstNonEmpty(env.conversationID, env.envID)
	}
}

func pauseEndpoint(mode, id string) string {
	escaped := url.PathEscape(id)
	switch normalizeMode(mode) {
	case ModeMARSMicroVM:
		return "/v2/agents/sessions/" + escaped + "/pause"
	case ModeCloud:
		return "/api/v1/sandboxes/" + escaped + "/pause"
	default:
		return "/api/conversations/" + escaped + "/pause"
	}
}

func resumeEndpoint(mode, id string) string {
	escaped := url.PathEscape(id)
	switch normalizeMode(mode) {
	case ModeMARSMicroVM:
		return "/v2/agents/sessions/" + escaped + "/resume"
	case ModeCloud:
		return "/api/v1/sandboxes/" + escaped + "/resume"
	default:
		return "/api/conversations/" + escaped + "/resume"
	}
}

func parseSnapshotID(snapID string) (string, string, bool) {
	parts := strings.Split(snapID, ":")
	if len(parts) < 4 || parts[0] != "ohsnap" {
		return "", "", false
	}
	if parts[1] == "" || parts[2] == "" {
		return "", "", false
	}
	return normalizeMode(parts[1]), parts[2], true
}

func extractServerVersion(info ServerInfo) string {
	v := strings.TrimSpace(info.Version)
	if v == "" {
		v = strings.TrimSpace(info.SDKVersion)
	}
	if strings.EqualFold(v, "unknown") {
		return ""
	}
	return v
}

type semver struct {
	major      int
	minor      int
	patch      int
	prerelease string
}

func parseSemver(raw string) (semver, bool) {
	s := strings.TrimPrefix(strings.TrimSpace(raw), "v")
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		s = s[:idx]
	}
	var pre string
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		pre = s[idx+1:]
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return semver{}, false
	}
	nums := make([]int, 3)
	for i, p := range parts {
		if p == "" {
			return semver{}, false
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return semver{}, false
		}
		nums[i] = n
	}
	return semver{major: nums[0], minor: nums[1], patch: nums[2], prerelease: pre}, true
}

func compareSemver(actual, required string) (int, bool) {
	a, okA := parseSemver(actual)
	r, okR := parseSemver(required)
	if !okA || !okR {
		return 0, false
	}
	for _, pair := range [][2]int{{a.major, r.major}, {a.minor, r.minor}, {a.patch, r.patch}} {
		if pair[0] > pair[1] {
			return 1, true
		}
		if pair[0] < pair[1] {
			return -1, true
		}
	}
	if a.prerelease != "" && r.prerelease == "" {
		return -1, true
	}
	if a.prerelease == "" && r.prerelease != "" {
		return 1, true
	}
	return strings.Compare(a.prerelease, r.prerelease), true
}

func parseOpenHandsEvent(raw json.RawMessage) parsedEvent {
	if len(bytes.TrimSpace(raw)) == 0 {
		return parsedEvent{}
	}
	var env struct {
		Kind       string          `json:"kind"`
		Key        string          `json:"key"`
		Value      json.RawMessage `json:"value"`
		LLMMessage *struct {
			Role    string `json:"role"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"llm_message"`
		Action *struct {
			Kind    string `json:"kind"`
			Message string `json:"message"`
		} `json:"action"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return parsedEvent{}
	}
	out := parsedEvent{Kind: env.Kind}
	if env.Kind == "ConversationStateUpdateEvent" {
		switch env.Key {
		case "execution_status":
			var st string
			if json.Unmarshal(env.Value, &st) == nil {
				out.ExecutionStatus = strings.ToLower(strings.TrimSpace(st))
			}
		case "full_state":
			var full struct {
				ExecutionStatus string          `json:"execution_status"`
				Stats           json.RawMessage `json:"stats"`
			}
			if json.Unmarshal(env.Value, &full) == nil {
				out.ExecutionStatus = strings.ToLower(strings.TrimSpace(full.ExecutionStatus))
				if in, outT, cached, ok := parseStatsUsage(full.Stats); ok {
					out.InputTokens, out.OutputTokens, out.CachedTokens, out.HasStats = in, outT, cached, true
				}
			}
		case "stats":
			if in, outT, cached, ok := parseStatsUsage(env.Value); ok {
				out.InputTokens, out.OutputTokens, out.CachedTokens, out.HasStats = in, outT, cached, true
			}
		}
	}
	if env.LLMMessage != nil && strings.EqualFold(env.LLMMessage.Role, "assistant") {
		var sb strings.Builder
		for _, part := range env.LLMMessage.Content {
			if part.Type == "" || part.Type == "text" {
				sb.WriteString(part.Text)
			}
		}
		out.AssistantText = sb.String()
	}
	if env.Action != nil && env.Action.Kind == "FinishAction" && env.Action.Message != "" {
		out.AssistantText = env.Action.Message
	}
	return out
}

func parseStatsUsage(raw json.RawMessage) (int64, int64, int64, bool) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return 0, 0, 0, false
	}
	var stats struct {
		UsageToMetrics map[string]struct {
			AccumulatedTokenUsage *struct {
				PromptTokens     int64 `json:"prompt_tokens"`
				CompletionTokens int64 `json:"completion_tokens"`
				CacheReadTokens  int64 `json:"cache_read_tokens"`
			} `json:"accumulated_token_usage"`
		} `json:"usage_to_metrics"`
	}
	if err := json.Unmarshal(raw, &stats); err != nil || len(stats.UsageToMetrics) == 0 {
		return 0, 0, 0, false
	}
	var in, outT, cached int64
	found := false
	for _, m := range stats.UsageToMetrics {
		if m.AccumulatedTokenUsage != nil {
			found = true
			in += m.AccumulatedTokenUsage.PromptTokens
			outT += m.AccumulatedTokenUsage.CompletionTokens
			cached += m.AccumulatedTokenUsage.CacheReadTokens
		}
	}
	return in, outT, cached, found
}

func isTerminalExecutionStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "finished", "stopped", "error", "stuck", "paused", "waiting_for_confirmation":
		return true
	default:
		return false
	}
}

func finalizeStageResult(
	status, assistantOut, deltaOut string,
	lastSeq, inTok, outTok, cachedTok int64,
) ExecStageResult {
	exitCode := 0
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "error", "stuck":
		exitCode = 1
	}
	return ExecStageResult{
		ExitCode:          exitCode,
		Output:            chooseStageOutput(assistantOut, deltaOut),
		LastSeq:           lastSeq,
		InputTokens:       inTok,
		OutputTokens:      outTok,
		CachedInputTokens: cachedTok,
	}
}

func chooseStageOutput(assistantOut, deltaOut string) string {
	if assistantOut != "" {
		return assistantOut
	}
	return deltaOut
}

func formatShellCommand(cmd string, args []string) string {
	if len(args) == 0 {
		return cmd
	}
	parts := make([]string, 0, 1+len(args))
	parts = append(parts, cmd)
	for _, a := range args {
		parts = append(parts, shellQuote(a))
	}
	return strings.Join(parts, " ")
}

func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	if !strings.ContainsAny(s, " \t\n\r'\"\\$`|&;<>()!*?[]{}~") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func isSafeGitRef(ref string) bool {
	if ref == "" || strings.HasPrefix(ref, "-") || strings.Contains(ref, "..") && strings.Contains(ref, " ") {
		return false
	}
	for i := 0; i < len(ref); i++ {
		c := ref[i]
		if c <= 0x20 || c == 0x7f || strings.ContainsRune(";'\"`$|&<>()\\", rune(c)) {
			return false
		}
	}
	return true
}

func sanitizeTagValue(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			b.WriteByte(c)
		}
	}
	if b.Len() == 0 {
		return "env"
	}
	return b.String()
}

func stringSetting(m map[string]any, key string) string {
	if len(m) == 0 {
		return ""
	}
	if v, ok := m[key]; ok {
		if s, ok := v.(string); ok {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func intSetting(m map[string]any, key string) int {
	if len(m) == 0 {
		return 0
	}
	v, ok := m[key]
	if !ok {
		return 0
	}
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		return 0
	}
}

func extractStringSlice(m map[string]any, key string) []string {
	if len(m) == 0 {
		return nil
	}
	raw, ok := m[key]
	if !ok || raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case []string:
		return append([]string(nil), v...)
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	case map[string]any:
		out := make([]string, 0, len(v))
		for k := range maps.Keys(v) {
			if strings.TrimSpace(k) != "" {
				out = append(out, strings.TrimSpace(k))
			}
		}
		return out
	default:
		return nil
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func ctxOrBackground(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}
