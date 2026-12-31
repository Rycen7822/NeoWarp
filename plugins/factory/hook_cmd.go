package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
	"github.com/Rycen7822/NeoWarp/plugins/factory/policy"
)

const (
	hookEndpointFilename = "hook-server.json"
	hookMaxStdinBytes    = 1 << 20
)

type hookEndpointFile struct {
	Endpoint string `json:"endpoint"`
	Token    string `json:"token"`
	PID      int    `json:"pid"`
}

func writeHookEndpointFile(factoryDataDir string, hs *policy.HookServer) (string, error) {
	if hs == nil || strings.TrimSpace(factoryDataDir) == "" {
		return "", nil
	}
	fp := filepath.Join(factoryDataDir, hookEndpointFilename)
	raw, err := json.Marshal(hookEndpointFile{
		Endpoint: hs.Endpoint(),
		Token:    hs.AuthToken(),
		PID:      os.Getpid(),
	})
	if err != nil {
		return "", err
	}
	tmpPath := fp + ".tmp"
	if err := os.WriteFile(tmpPath, raw, 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(tmpPath, fp); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	return fp, nil
}

type hookInputEnvelope struct {
	policy.HookRequest
	HookEventName string         `json:"hook_event_name,omitempty"`
	ToolInput     map[string]any `json:"tool_input,omitempty"`
	ToolUseID     string         `json:"tool_use_id,omitempty"`
}

func runHook(args []string) int {
	return runHookIO(args, os.Stdin, os.Stdout, os.Stderr)
}

func runHookIO(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("hook", flag.ContinueOnError)
	fs.SetOutput(stderr)
	endpointFlag := fs.String("endpoint", "", "running factory HookServer URI (http://127.0.0.1:<port> or unix://<path>)")
	tokenFlag := fs.String("token", "", "256-bit HookServer shared token")
	dataDirFlag := fs.String("data-dir", "", "NeoWarp data directory containing factory/hook-server.json")
	eventFlag := fs.String("event", "", "override or default hook event (e.g. PreToolUse, Stop)")
	onFailureFlag := fs.String("on-failure", "", "hook failure policy (block|warn|ignore)")
	sessionFlag := fs.String("session-id", "", "optional session identifier")
	runIDFlag := fs.String("run-id", "", "optional blueprint or stage run identifier")
	stageIDFlag := fs.String("stage-id", "", "optional stage key")
	stageRoleFlag := fs.String("stage-role", "", "optional worker role")
	safetyFlag := fs.String("safety-preset", "", "optional safety preset (strict|balanced|permissive)")
	timeoutFlag := fs.Duration("timeout", 10*time.Second, "RPC timeout to running HookServer")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	raw, err := io.ReadAll(io.LimitReader(stdin, hookMaxStdinBytes+1))
	if err != nil {
		return writeHookOutcome(stdout, stderr, hookFailClosedResponse(
			policy.HookRequest{Event: policy.HookEvent(strings.TrimSpace(*eventFlag)), OnFailure: parseHookFailPolicy(*onFailureFlag)},
			"HOOK_READ_ERROR", fmt.Errorf("read hook stdin: %w", err),
		))
	}
	if len(raw) > hookMaxStdinBytes {
		return writeHookOutcome(stdout, stderr, hookFailClosedResponse(
			policy.HookRequest{Event: policy.HookEvent(strings.TrimSpace(*eventFlag)), OnFailure: parseHookFailPolicy(*onFailureFlag)},
			"HOOK_INPUT_TOO_LARGE", errors.New("hook payload exceeds 1 MiB limit"),
		))
	}

	req, err := decodeHookRequest(raw, hookFlagDefaults{
		event:        strings.TrimSpace(*eventFlag),
		onFailure:    parseHookFailPolicy(*onFailureFlag),
		sessionID:    strings.TrimSpace(*sessionFlag),
		runID:        strings.TrimSpace(*runIDFlag),
		stageID:      strings.TrimSpace(*stageIDFlag),
		stageRole:    strings.TrimSpace(*stageRoleFlag),
		safetyPreset: strings.TrimSpace(*safetyFlag),
	})
	if err != nil {
		return writeHookOutcome(stdout, stderr, hookFailClosedResponse(req, "HOOK_INVALID_JSON", err))
	}

	endpoint, token, err := resolveHookEndpoint(*endpointFlag, *tokenFlag, *dataDirFlag)
	if err != nil {
		return writeHookOutcome(stdout, stderr, hookFailClosedResponse(req, "HOOK_ENDPOINT_UNAVAILABLE", err))
	}

	timeout := *timeoutFlag
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	resp, callErr := policy.CallHookServer(ctx, endpoint, token, req)
	if callErr != nil && !resp.Allowed {
		fmt.Fprintf(stderr, "factory hook blocked: %v\n", callErr)
	}
	return writeHookOutcome(stdout, stderr, resp)
}

type hookFlagDefaults struct {
	event        string
	onFailure    policy.HookFailurePolicy
	sessionID    string
	runID        string
	stageID      string
	stageRole    string
	safetyPreset string
}

func decodeHookRequest(raw []byte, def hookFlagDefaults) (policy.HookRequest, error) {
	var env hookInputEnvelope
	trimmed := strings.TrimSpace(string(raw))
	if trimmed != "" {
		if err := json.Unmarshal([]byte(trimmed), &env); err != nil {
			req := policy.HookRequest{
				Event:     policy.HookEvent(def.event),
				OnFailure: def.onFailure,
			}
			return req, fmt.Errorf("invalid hook JSON payload: %w", err)
		}
	}
	req := env.HookRequest
	if req.Event == "" && env.HookEventName != "" {
		req.Event = policy.HookEvent(strings.TrimSpace(env.HookEventName))
	}
	if req.Event == "" && def.event != "" {
		req.Event = policy.HookEvent(def.event)
	}
	if req.Arguments == nil && env.ToolInput != nil {
		req.Arguments = env.ToolInput
	}
	if req.ToolRequestID == "" && env.ToolUseID != "" {
		req.ToolRequestID = strings.TrimSpace(env.ToolUseID)
	}
	if req.OnFailure == "" && def.onFailure != "" {
		req.OnFailure = def.onFailure
	}
	if req.OnFailure == "" && req.Event == policy.HookPreToolUse {
		req.OnFailure = policy.HookOnFailureBlock
	}
	if req.SessionID == "" {
		req.SessionID = firstString(def.sessionID, os.Getenv("NEOWARP_SESSION_ID"))
	}
	if req.RunID == "" {
		req.RunID = firstString(def.runID, os.Getenv("FACTORY_RUN_ID"))
	}
	if req.StageID == "" {
		req.StageID = firstString(def.stageID, os.Getenv("FACTORY_STAGE_ID"))
	}
	if req.StageRole == "" {
		req.StageRole = firstString(def.stageRole, os.Getenv("FACTORY_STAGE_ROLE"))
	}
	if req.SafetyPreset == "" && def.safetyPreset != "" {
		req.SafetyPreset = model.SafetyPreset(strings.ToLower(def.safetyPreset))
	}
	if req.Event == "" {
		return req, errors.New("hook event is required")
	}
	return req, nil
}

func resolveHookEndpoint(flagEndpoint, flagToken, flagDataDir string) (string, string, error) {
	endpoint := firstString(
		flagEndpoint,
		firstString(os.Getenv("FACTORY_HOOK_ENDPOINT"), os.Getenv("NEOWARP_FACTORY_HOOK_ENDPOINT")),
	)
	token := firstString(
		flagToken,
		firstString(os.Getenv("FACTORY_HOOK_TOKEN"), os.Getenv("NEOWARP_FACTORY_HOOK_TOKEN")),
	)
	if endpoint != "" {
		return endpoint, token, nil
	}

	dataDir := firstString(
		flagDataDir,
		firstString(os.Getenv("NEOWARP_DATA_DIR"), os.Getenv("NEOWARP_ADE_DATA_DIR")),
	)
	if dataDir == "" {
		return "", "", errors.New("hook server endpoint unavailable (set FACTORY_HOOK_ENDPOINT or NEOWARP_DATA_DIR)")
	}
	fp := filepath.Join(dataDir, "factory", hookEndpointFilename)
	raw, err := os.ReadFile(fp)
	if err != nil {
		return "", "", fmt.Errorf("factory hook server is not running (%w)", err)
	}
	var meta hookEndpointFile
	if err := json.Unmarshal(raw, &meta); err != nil || strings.TrimSpace(meta.Endpoint) == "" {
		return "", "", errors.New("corrupt factory hook server metadata")
	}
	if token == "" {
		token = strings.TrimSpace(meta.Token)
	}
	return strings.TrimSpace(meta.Endpoint), token, nil
}

func parseHookFailPolicy(raw string) policy.HookFailurePolicy {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(policy.HookOnFailureBlock):
		return policy.HookOnFailureBlock
	case string(policy.HookOnFailureWarn):
		return policy.HookOnFailureWarn
	case string(policy.HookOnFailureIgnore):
		return policy.HookOnFailureIgnore
	default:
		return ""
	}
}

func hookFailClosedResponse(req policy.HookRequest, findingID string, err error) policy.HookResponse {
	onFail := req.OnFailure
	if onFail == "" && (req.Event == "" || req.Event == policy.HookPreToolUse) {
		onFail = policy.HookOnFailureBlock
	}
	if onFail == policy.HookOnFailureBlock {
		return policy.HookResponse{
			Event:     req.Event,
			Allowed:   false,
			Action:    policy.InspectionDeny,
			FindingID: findingID,
			Reason:    fmt.Sprintf("hook failed closed (on_failure=block): %v", err),
		}
	}
	return policy.HookResponse{
		Event:    req.Event,
		Allowed:  true,
		Action:   policy.InspectionAllow,
		Warnings: []string{fmt.Sprintf("hook warning: %v", err)},
	}
}

func writeHookOutcome(stdout, stderr io.Writer, resp policy.HookResponse) int {
	_ = json.NewEncoder(stdout).Encode(resp)
	if !resp.Allowed {
		if resp.Reason != "" {
			fmt.Fprintln(stderr, resp.Reason)
		}
		return 2
	}
	return 0
}
