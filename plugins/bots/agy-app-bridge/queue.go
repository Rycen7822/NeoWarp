package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	maxMessageBytes  = 16 * 1024
	defaultMsgTTL    = 300 * time.Second
	defaultWaitMax   = 15 * time.Second
	defaultWaitMs    = 3000
	receiptRetention = 10 * time.Minute
)

type outboxMessage struct {
	MessageID      string `json:"message_id"`
	TargetID       string `json:"target_id"`
	ConversationID string `json:"conversation_id"`
	Mode           string `json:"mode"`
	Title          string `json:"title,omitempty"`
	Model          string `json:"model,omitempty"`
	Message        string `json:"message"`
	CreatedAt      string `json:"created_at"`
	ExpiresAt      string `json:"expires_at"`
	TimeoutSec     int    `json:"timeout_sec,omitempty"`
}

type receipt struct {
	MessageID      string `json:"message_id"`
	ConversationID string `json:"conversation_id"`
	Status         string `json:"status"`
	Stderr         string `json:"stderr,omitempty"`
	SentAt         string `json:"sent_at"`
}

type heartbeat struct {
	TargetID          string     `json:"target_id"`
	TargetKey         string     `json:"target_key,omitempty"`
	PID               int        `json:"pid,omitempty"`
	Runtime           string     `json:"runtime,omitempty"`
	AgentAPIAvailable bool       `json:"agentapi_available"`
	AgentAPIPath      string     `json:"agentapi_path,omitempty"`
	UpdatedAt         string     `json:"updated_at"`
	UpdatedAtTime     *time.Time `json:"-"`
}

func outboxDir(dataDir, targetKey string) string {
	return filepath.Join(queueRoot(dataDir), "outbox", targetKey)
}

func receiptsDir(dataDir, targetKey string) string {
	return filepath.Join(queueRoot(dataDir), "receipts", targetKey)
}

func heartbeatPath(dataDir, targetKey string) string {
	return filepath.Join(queueRoot(dataDir), "heartbeat", targetKey+".json")
}

func uninstallSignalPath(dataDir, targetKey string) string {
	return filepath.Join(queueRoot(dataDir), "control", targetKey+".uninstall")
}

func sessionsRequestPath(dataDir, targetKey string) string {
	return filepath.Join(queueRoot(dataDir), "requests", targetKey, "sessions.req")
}

func sessionsResponsePath(dataDir, targetKey string) string {
	return filepath.Join(queueRoot(dataDir), "responses", targetKey, "sessions.json")
}

func ensureQueueDirs(dataDir, targetKey string) error {
	dirs := []string{
		outboxDir(dataDir, targetKey),
		receiptsDir(dataDir, targetKey),
		filepath.Join(queueRoot(dataDir), "heartbeat"),
		filepath.Join(queueRoot(dataDir), "control"),
		filepath.Join(queueRoot(dataDir), "requests", targetKey),
		filepath.Join(queueRoot(dataDir), "responses", targetKey),
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	return nil
}

func writeUninstallSignal(dataDir, targetKey string) error {
	return writeFileAtomic(uninstallSignalPath(dataDir, targetKey), []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o600)
}

func clearUninstallSignal(dataDir, targetKey string) error {
	err := os.Remove(uninstallSignalPath(dataDir, targetKey))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func removeHeartbeat(dataDir, targetKey string) error {
	err := os.Remove(heartbeatPath(dataDir, targetKey))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func readHeartbeat(dataDir, targetKey string) (heartbeat, error) {
	raw, err := os.ReadFile(heartbeatPath(dataDir, targetKey))
	if err != nil {
		return heartbeat{}, err
	}
	var hb heartbeat
	if err := json.Unmarshal(raw, &hb); err != nil {
		return heartbeat{}, err
	}
	if ts, ok := parseFlexibleTime(hb.UpdatedAt); ok {
		hb.UpdatedAtTime = &ts
	}
	return hb, nil
}

func validateConversationID(raw string) (string, error) {
	id := strings.TrimSpace(raw)
	if id == "" || len(id) > 128 {
		return "", errors.New("conversation_id must be 1..128 characters")
	}
	if strings.HasPrefix(id, "-") || strings.Contains(id, "..") {
		return "", errors.New("conversation_id contains forbidden prefix or sequence")
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			continue
		}
		return "", fmt.Errorf("conversation_id contains invalid character %q", c)
	}
	return id, nil
}

func validateModel(raw string) (string, error) {
	m := strings.TrimSpace(raw)
	if m == "" {
		return "", nil
	}
	if len(m) > 96 || strings.HasPrefix(m, "-") {
		return "", errors.New("invalid model identifier")
	}
	for i := 0; i < len(m); i++ {
		c := m[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '/' || c == ':' {
			continue
		}
		return "", fmt.Errorf("model contains invalid character %q", c)
	}
	return m, nil
}

func validateDeliveryMode(raw, fallback string) (string, error) {
	m := strings.ToLower(strings.TrimSpace(raw))
	if m == "" {
		return normalizeDeliveryMode(fallback), nil
	}
	switch m {
	case deliveryModeAsUser, deliveryModeNotify:
		return m, nil
	default:
		return "", fmt.Errorf("unsupported delivery mode %q (want as_user or notify)", raw)
	}
}

func newMessageID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("msg-%d", time.Now().UTC().UnixNano())
	}
	return fmt.Sprintf("msg-%d-%s", time.Now().UTC().UnixMilli(), hex.EncodeToString(b[:]))
}

func enqueueMessage(dataDir, targetKey string, msg outboxMessage) (outboxMessage, error) {
	if msg.MessageID == "" {
		msg.MessageID = newMessageID()
	}
	if len(msg.Message) == 0 {
		return outboxMessage{}, errors.New("message cannot be empty")
	}
	if len(msg.Message) > maxMessageBytes {
		return outboxMessage{}, fmt.Errorf("message exceeds %d byte limit", maxMessageBytes)
	}
	now := time.Now().UTC()
	if msg.CreatedAt == "" {
		msg.CreatedAt = now.Format(time.RFC3339Nano)
	}
	if msg.ExpiresAt == "" {
		msg.ExpiresAt = now.Add(defaultMsgTTL).Format(time.RFC3339Nano)
	}
	if err := ensureQueueDirs(dataDir, targetKey); err != nil {
		return outboxMessage{}, err
	}
	raw, err := marshalPrettyJSON(msg)
	if err != nil {
		return outboxMessage{}, err
	}
	dst := filepath.Join(outboxDir(dataDir, targetKey), msg.MessageID+".json")
	if err := writeFileAtomic(dst, raw, 0o600); err != nil {
		return outboxMessage{}, err
	}
	return msg, nil
}

func waitReceipt(ctx context.Context, dataDir, targetKey, msgID string, wait time.Duration) (receipt, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if wait <= 0 {
		wait = time.Duration(defaultWaitMs) * time.Millisecond
	}
	if wait > defaultWaitMax {
		wait = defaultWaitMax
	}
	p := filepath.Join(receiptsDir(dataDir, targetKey), msgID+".json")
	deadline := time.Now().Add(wait)
	ticker := time.NewTicker(60 * time.Millisecond)
	defer ticker.Stop()
	for {
		if raw, err := os.ReadFile(p); err == nil {
			var r receipt
			if json.Unmarshal(raw, &r) == nil {
				return r, true, nil
			}
		}
		if time.Now().After(deadline) {
			return receipt{}, false, nil
		}
		select {
		case <-ctx.Done():
			return receipt{}, false, ctx.Err()
		case <-ticker.C:
		}
	}
}

func pruneExpired(dataDir, targetKey string, now time.Time) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if entries, err := os.ReadDir(outboxDir(dataDir, targetKey)); err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			p := filepath.Join(outboxDir(dataDir, targetKey), e.Name())
			raw, rerr := os.ReadFile(p)
			if rerr != nil {
				continue
			}
			var msg outboxMessage
			if json.Unmarshal(raw, &msg) != nil {
				continue
			}
			if exp, ok := parseFlexibleTime(msg.ExpiresAt); ok && now.After(exp) {
				_ = os.Remove(p)
			}
		}
	}
	if entries, err := os.ReadDir(receiptsDir(dataDir, targetKey)); err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			info, ierr := e.Info()
			if ierr == nil && now.Sub(info.ModTime()) > receiptRetention {
				_ = os.Remove(filepath.Join(receiptsDir(dataDir, targetKey), e.Name()))
			}
		}
	}
}

func parseFlexibleTime(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05-07:00",
		"2006-01-02 15:04:05",
	}
	for _, layout := range layouts {
		if ts, err := time.Parse(layout, s); err == nil {
			return ts.UTC(), true
		}
	}
	return time.Time{}, false
}
