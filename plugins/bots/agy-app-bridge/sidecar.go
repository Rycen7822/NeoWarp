package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"sort"
	"strings"
	"time"
)

const (
	sidecarPollInterval     = 350 * time.Millisecond
	sidecarIdleMaxInterval  = time.Second
	sidecarBackoffAfterIdle = 6
	sidecarShrinkAfterIdle  = 12
	sidecarMaxStderr        = 4096
	sidecarSendTimeout      = 15 * time.Second
	sidecarMaxSendWindow    = 60 * time.Second
)

var reBatAgyExe = regexp.MustCompile(`(?i)"([^"]+agy\.exe)"\s+agentapi`)

func runSidecar(ctx context.Context, configPath string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	absCfg, err := filepath.Abs(strings.TrimSpace(configPath))
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(absCfg)
	if err != nil {
		return err
	}
	var cfg bridgeConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return err
	}
	targetKey := strings.TrimSpace(cfg.TargetKey)
	if targetKey == "" {
		targetKey = targetIDLocal
	}
	qRoot := strings.TrimSpace(cfg.QueueRoot)
	if qRoot == "" {
		return errors.New("queue_root is required in bridge_config.json")
	}
	hbInterval := time.Duration(cfg.HeartbeatIntervalSec) * time.Second
	if hbInterval < 2*time.Second || hbInterval > 60*time.Second {
		hbInterval = defaultHeartbeatSec * time.Second
	}

	pluginRoot := filepath.Clean(filepath.Join(filepath.Dir(absCfg), "..", ".."))
	managedMarker := filepath.Join(pluginRoot, managedMarkerFile)
	qp := newQueuePaths(qRoot, targetKey)

	_ = os.MkdirAll(qp.outbox, 0o700)
	_ = os.MkdirAll(qp.receipts, 0o700)
	defer func() { _ = os.Remove(qp.heartbeat) }()

	var (
		lastHB       time.Time
		baseCmd      []string
		cmdPath      string
		idleTicks    int
		needsShrink  bool
		pollInterval = sidecarPollInterval
	)
	timer := time.NewTimer(pollInterval)
	defer func() {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
	}()

	for {
		if shouldStopSidecar(ctx, qp.uninstallSig, managedMarker) {
			return nil
		}
		didWork := false
		if lastHB.IsZero() || time.Since(lastHB) >= hbInterval {
			baseCmd, cmdPath = resolveAgentAPICommand()
			writeSidecarHeartbeat(qp.heartbeat, cfg, cmdPath)
			lastHB = time.Now()
		}
		if cfg.AntigravityDataDir != "" {
			if _, err := os.Stat(qp.sessionsReq); err == nil {
				handleSidecarSessionsReq(ctx, qp.sessionsReq, qp.sessionsResp, cfg.AntigravityDataDir)
				didWork = true
			}
		}
		if entries, err := os.ReadDir(qp.outbox); err == nil {
			var files []string
			for _, e := range entries {
				if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") && !strings.HasSuffix(e.Name(), ".tmp") {
					files = append(files, filepath.Join(qp.outbox, e.Name()))
				}
			}
			if len(files) > 0 {
				didWork = true
			}
			if len(files) > 0 && len(baseCmd) == 0 {
				baseCmd, cmdPath = resolveAgentAPICommand()
			}
			sort.Strings(files)
			for _, msgPath := range files {
				if shouldStopSidecar(ctx, qp.uninstallSig, managedMarker) {
					return nil
				}
				processSidecarMessage(ctx, msgPath, qp.receipts, baseCmd)
			}
		}
		if didWork {
			idleTicks = 0
			needsShrink = true
			pollInterval = sidecarPollInterval
		} else {
			idleTicks++
			if idleTicks >= sidecarBackoffAfterIdle && pollInterval < sidecarIdleMaxInterval {
				pollInterval = min(pollInterval*2, sidecarIdleMaxInterval)
			}
			if needsShrink && idleTicks >= sidecarShrinkAfterIdle {
				debug.FreeOSMemory()
				needsShrink = false
			}
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(pollInterval)
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
		}
	}
}

func shouldStopSidecar(ctx context.Context, uninstallSig, managedMarker string) bool {
	if ctx.Err() != nil {
		return true
	}
	if _, err := os.Stat(uninstallSig); err == nil {
		return true
	}
	if _, err := os.Stat(managedMarker); errors.Is(err, os.ErrNotExist) {
		return true
	}
	return false
}

func resolveAgentAPICommand() ([]string, string) {
	if cand, err := exec.LookPath("agentapi"); err == nil && strings.TrimSpace(cand) != "" {
		lower := strings.ToLower(cand)
		if runtime.GOOS == "windows" && (strings.HasSuffix(lower, ".bat") || strings.HasSuffix(lower, ".cmd")) {
			if agy := extractAgyExeFromBat(cand); agy != "" {
				return []string{agy, "agentapi"}, cand
			}
		}
		return []string{cand}, cand
	}
	if agy, err := exec.LookPath("agy"); err == nil && strings.TrimSpace(agy) != "" {
		return []string{agy, "agentapi"}, agy
	}
	return nil, ""
}

func extractAgyExeFromBat(batPath string) string {
	raw, err := os.ReadFile(batPath)
	if err != nil {
		return ""
	}
	m := reBatAgyExe.FindSubmatch(raw)
	if len(m) < 2 {
		return ""
	}
	cand := string(m[1])
	if info, err := os.Stat(cand); err == nil && !info.IsDir() {
		return cand
	}
	return ""
}

func writeSidecarHeartbeat(hbPath string, cfg bridgeConfig, cmdPath string) {
	hb := heartbeat{
		TargetID:          cfg.TargetID,
		TargetKey:         cfg.TargetKey,
		PID:               os.Getpid(),
		Runtime:           runtimePlugin,
		AgentAPIAvailable: cmdPath != "",
		AgentAPIPath:      cmdPath,
		UpdatedAt:         time.Now().UTC().Format(time.RFC3339Nano),
	}
	_ = writeJSONAtomic(hbPath, hb, 0o600)
}

func handleSidecarSessionsReq(ctx context.Context, reqPath, respPath, agyDataDir string) {
	limit := maxSessionLimit
	if raw, err := os.ReadFile(reqPath); err == nil {
		var req struct {
			Limit int `json:"limit"`
		}
		if json.Unmarshal(raw, &req) == nil && req.Limit > 0 {
			limit = min(req.Limit, maxSessionLimit*2)
		}
	}
	sessions, err := querySessionsSQLite(ctx, filepath.Join(agyDataDir, "conversation_summaries.db"), limit)
	doc := map[string]any{
		"server_now": time.Now().UTC().Format(time.RFC3339),
		"sessions":   sessions,
		"error":      "",
	}
	if err != nil {
		doc["error"] = err.Error()
		doc["sessions"] = []sessionSummary{}
	}
	_ = writeJSONAtomic(respPath, doc, 0o600)
	_ = os.Remove(reqPath)
}

func processSidecarMessage(ctx context.Context, msgPath, recDir string, baseCmd []string) {
	fallbackID := strings.TrimSuffix(filepath.Base(msgPath), ".json")
	defer func() { _ = os.Remove(msgPath) }()

	raw, err := os.ReadFile(msgPath)
	if err != nil {
		writeSidecarReceipt(recDir, fallbackID, "", "failed", fmt.Sprintf("read message: %v", err))
		return
	}
	var msg outboxMessage
	if err := json.Unmarshal(raw, &msg); err != nil {
		writeSidecarReceipt(recDir, fallbackID, "", "failed", fmt.Sprintf("invalid message json: %v", err))
		return
	}
	msgID := strings.TrimSpace(msg.MessageID)
	if msgID == "" {
		msgID = fallbackID
	}
	if exp, ok := parseFlexibleTime(msg.ExpiresAt); ok && time.Now().UTC().After(exp) {
		writeSidecarReceipt(recDir, msgID, msg.ConversationID, "expired", "message expired before delivery")
		return
	}
	convID, err := validateConversationID(msg.ConversationID)
	if err != nil || strings.TrimSpace(msg.Message) == "" {
		writeSidecarReceipt(recDir, msgID, msg.ConversationID, "failed", "missing or invalid conversation_id/message")
		return
	}
	if len(baseCmd) == 0 {
		writeSidecarReceipt(recDir, msgID, convID, "failed", "agentapi command not found in PATH")
		return
	}

	mode := normalizeDeliveryMode(msg.Mode)
	args := append([]string(nil), baseCmd[1:]...)
	args = append(args, "send-message")
	if mode == deliveryModeAsUser {
		args = append(args, "--as-user")
		if model, merr := validateModel(msg.Model); merr == nil && model != "" {
			args = append(args, "--model="+model)
		}
	} else if title := strings.TrimSpace(msg.Title); title != "" {
		args = append(args, "--title="+title)
	}
	args = append(args, convID, msg.Message)

	timeout := sidecarSendTimeout
	if msg.TimeoutSec > 0 {
		timeout = time.Duration(msg.TimeoutSec) * time.Second
		if timeout < 2*time.Second {
			timeout = 2 * time.Second
		}
		if timeout > sidecarMaxSendWindow {
			timeout = sidecarMaxSendWindow
		}
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, baseCmd[0], args...)
	hideCommandWindow(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			writeSidecarReceipt(recDir, msgID, convID, "failed", fmt.Sprintf("agentapi send-message timed out after %ds", int(timeout.Seconds())))
			return
		}
		errMsg := strings.TrimSpace(stderr.String())
		if errMsg == "" {
			errMsg = strings.TrimSpace(stdout.String())
		}
		if errMsg == "" {
			errMsg = err.Error()
		}
		writeSidecarReceipt(recDir, msgID, convID, "failed", truncateRunes(errMsg, sidecarMaxStderr))
		return
	}
	writeSidecarReceipt(recDir, msgID, convID, "sent", "")
}

func writeSidecarReceipt(recDir, msgID, convID, status, stderrText string) {
	rec := receipt{
		MessageID:      msgID,
		ConversationID: convID,
		Status:         status,
		Stderr:         stderrText,
		SentAt:         time.Now().UTC().Format(time.RFC3339Nano),
	}
	_ = writeJSONAtomic(filepath.Join(recDir, msgID+".json"), rec, 0o600)
}
