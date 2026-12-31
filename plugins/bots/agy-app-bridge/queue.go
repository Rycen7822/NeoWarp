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

type queuePaths struct {
	root         string
	outbox       string
	receipts     string
	heartbeat    string
	uninstallSig string
	sessionsReq  string
	sessionsResp string
}

func newQueuePaths(root, targetKey string) queuePaths {
	return queuePaths{
		root:         root,
		outbox:       filepath.Join(root, "outbox", targetKey),
		receipts:     filepath.Join(root, "receipts", targetKey),
		heartbeat:    filepath.Join(root, "heartbeat", targetKey+".json"),
		uninstallSig: filepath.Join(root, "control", targetKey+".uninstall"),
		sessionsReq:  filepath.Join(root, "requests", targetKey, "sessions.req"),
		sessionsResp: filepath.Join(root, "responses", targetKey, "sessions.json"),
	}
}

func dataDirQueuePaths(dataDir, targetKey string) queuePaths {
	return newQueuePaths(queueRoot(dataDir), targetKey)
}

func (qp queuePaths) ensureDirs() error {
	dirs := []string{
		qp.outbox,
		qp.receipts,
		filepath.Dir(qp.heartbeat),
		filepath.Dir(qp.uninstallSig),
		filepath.Dir(qp.sessionsReq),
		filepath.Dir(qp.sessionsResp),
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	return nil
}

func removeIfExists(p string) error {
	err := os.Remove(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func writeUninstallSignal(dataDir, targetKey string) error {
	qp := dataDirQueuePaths(dataDir, targetKey)
	return writeFileAtomic(qp.uninstallSig, []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o600)
}

func readHeartbeat(dataDir, targetKey string) (heartbeat, error) {
	raw, err := os.ReadFile(dataDirQueuePaths(dataDir, targetKey).heartbeat)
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
	qp := dataDirQueuePaths(dataDir, targetKey)
	if err := qp.ensureDirs(); err != nil {
		return outboxMessage{}, err
	}
	dst := filepath.Join(qp.outbox, msg.MessageID+".json")
	if err := writeJSONAtomic(dst, msg, 0o600); err != nil {
		return outboxMessage{}, err
	}
	return msg, nil
}

func pollUntil(ctx context.Context, wait, interval time.Duration, check func() (bool, error)) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if interval <= 0 {
		interval = 50 * time.Millisecond
	}
	maxInterval := max(interval*4, 250*time.Millisecond)
	deadline := time.Now().Add(wait)
	cur := interval
	timer := time.NewTimer(cur)
	defer func() {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
	}()
	for polls := 0; ; polls++ {
		done, err := check()
		if err != nil || done {
			return done, err
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			return false, nil
		}
		if polls >= 4 && cur < maxInterval {
			cur = min(cur*2, maxInterval)
		}
		sleepFor := min(cur, rem)
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(sleepFor)
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-timer.C:
		}
	}
}

func waitReceipt(ctx context.Context, dataDir, targetKey, msgID string, wait time.Duration) (receipt, bool, error) {
	if wait <= 0 {
		wait = time.Duration(defaultWaitMs) * time.Millisecond
	}
	if wait > defaultWaitMax {
		wait = defaultWaitMax
	}
	p := filepath.Join(dataDirQueuePaths(dataDir, targetKey).receipts, msgID+".json")
	var got receipt
	ok, err := pollUntil(ctx, wait, 60*time.Millisecond, func() (bool, error) {
		raw, rerr := os.ReadFile(p)
		if rerr != nil {
			return false, nil
		}
		if json.Unmarshal(raw, &got) != nil {
			return false, nil
		}
		return true, nil
	})
	return got, ok, err
}

func pruneExpired(dataDir, targetKey string, now time.Time) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	qp := dataDirQueuePaths(dataDir, targetKey)
	if entries, err := os.ReadDir(qp.outbox); err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			p := filepath.Join(qp.outbox, e.Name())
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
	if entries, err := os.ReadDir(qp.receipts); err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			info, ierr := e.Info()
			if ierr == nil && now.Sub(info.ModTime()) > receiptRetention {
				_ = os.Remove(filepath.Join(qp.receipts, e.Name()))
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
