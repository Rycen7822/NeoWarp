package triggers

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
)

// Default trigger claim scopes and retention windows.
const (
	DefaultClaimScope      = "trigger"
	CronClaimScope         = "cron"
	WebhookClaimScope      = "webhook"
	DefaultCronClaimTTL    = 2 * time.Hour
	DefaultWebhookClaimTTL = 24 * time.Hour
	DefaultSignatureHeader = "X-Hub-Signature-256"
	DefaultPurgeBatchLimit = 1000
)

// Sentinel errors returned by the opt-in trigger dispatcher.
var (
	ErrCronDisabled      = errors.New("triggers: cron is disabled for factory")
	ErrWebhookDisabled   = errors.New("triggers: webhook is disabled for factory")
	ErrDuplicateEvent    = errors.New("triggers: event already claimed")
	ErrInvalidSignature  = errors.New("triggers: invalid webhook HMAC-SHA256 signature")
	ErrInvalidCronExpr   = errors.New("triggers: invalid cron expression")
	ErrForbiddenHeader   = errors.New("triggers: credential header forwarding is forbidden")
	ErrSecretUnavailable = errors.New("triggers: webhook secret unavailable")
	ErrInvalidRequest    = errors.New("triggers: invalid request")
	ErrWebhookNotFound   = errors.New("triggers: webhook not registered")
)

var forbiddenHeaders = map[string]struct{}{
	"authorization":       {},
	"cookie":              {},
	"proxy-authorization": {},
	"set-cookie":          {},
}

// SecretResolver resolves a named webhook HMAC secret for a factory.
type SecretResolver func(ctx context.Context, factoryID, secretName string) ([]byte, error)

// DispatchEvent is the sanitized event delivered to the factory execution handler.
type DispatchEvent struct {
	Kind           string            `json:"kind"`
	FactoryID      string            `json:"factory_id"`
	TriggerName    string            `json:"trigger_name"`
	ClaimKey       string            `json:"claim_key"`
	DeliveryID     string            `json:"delivery_id,omitempty"`
	Stage          string            `json:"stage,omitempty"`
	Worker         string            `json:"worker,omitempty"`
	Prompt         string            `json:"prompt,omitempty"`
	Headers        map[string]string `json:"headers,omitempty"`
	Body           []byte            `json:"body,omitempty"`
	DispatchedAtMS int64             `json:"dispatched_at_ms"`
}

// DispatchHandler starts work for an admitted cron or webhook event.
type DispatchHandler func(ctx context.Context, ev DispatchEvent) error

// DispatchResult summarizes the outcome of evaluating one trigger firing.
type DispatchResult struct {
	Dispatched bool   `json:"dispatched"`
	Duplicate  bool   `json:"duplicate,omitempty"`
	Skipped    bool   `json:"skipped,omitempty"`
	ClaimKey   string `json:"claim_key,omitempty"`
	Trigger    string `json:"trigger,omitempty"`
	FactoryID  string `json:"factory_id,omitempty"`
}

// DispatcherOptions configures the opt-in Cron and Webhook trigger dispatcher.
type DispatcherOptions struct {
	Now     func() time.Time
	Secrets SecretResolver
	Handler DispatchHandler
}

// CronJob registers one opt-in scheduled automation for a factory.
type CronJob struct {
	ID             string
	FactoryID      string
	AutomationName string
	ScheduleExpr   string
	Stage          string
	Worker         string
	Prompt         string
	ClaimTTL       time.Duration
}

// WebhookConfig registers one opt-in inbound webhook receiver for a factory.
type WebhookConfig struct {
	FactoryID        string
	Name             string
	SecretName       string
	SignatureHeader  string
	DeliveryIDHeader string
	ForwardHeaders   []string
	ClaimTTL         time.Duration
	Enabled          bool
}

// WebhookRequest holds one inbound HTTP webhook delivery for verification and dispatch.
type WebhookRequest struct {
	FactoryID   string
	WebhookName string
	Headers     http.Header
	Body        []byte
}

type registeredCron struct {
	job      CronJob
	schedule *CronSchedule
}

// Dispatcher coordinates opt-in per-factory Cron and Webhook triggers with zero idle work.
type Dispatcher struct {
	st      *store.Store
	now     func() time.Time
	secrets SecretResolver
	handler DispatchHandler

	mu       sync.RWMutex
	crons    map[string]registeredCron
	webhooks map[string]WebhookConfig
}

// NewDispatcher creates a Dispatcher without starting any background goroutines or listeners.
func NewDispatcher(st *store.Store, opts DispatcherOptions) *Dispatcher {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Dispatcher{
		st:       st,
		now:      nowFn,
		secrets:  opts.Secrets,
		handler:  opts.Handler,
		crons:    make(map[string]registeredCron),
		webhooks: make(map[string]WebhookConfig),
	}
}

// IsForbiddenHeader reports whether name is a credential header blocked from forwarding.
func IsForbiddenHeader(name string) bool {
	_, ok := forbiddenHeaders[strings.ToLower(strings.TrimSpace(name))]
	return ok
}

// SanitizeForwardHeaders rejects any credential headers and returns a clean copy.
func SanitizeForwardHeaders(in http.Header, allowlist []string) (map[string]string, error) {
	for k := range in {
		if IsForbiddenHeader(k) {
			return nil, fmt.Errorf("%w: %s", ErrForbiddenHeader, k)
		}
	}
	if len(allowlist) > 0 {
		for _, name := range allowlist {
			if IsForbiddenHeader(name) {
				return nil, fmt.Errorf("%w: %s", ErrForbiddenHeader, name)
			}
		}
		out := make(map[string]string, len(allowlist))
		for _, name := range allowlist {
			if v := strings.TrimSpace(in.Get(name)); v != "" {
				out[http.CanonicalHeaderKey(name)] = v
			}
		}
		return out, nil
	}
	out := make(map[string]string, len(in))
	for k, vals := range in {
		if len(vals) == 0 {
			continue
		}
		out[http.CanonicalHeaderKey(k)] = strings.Join(vals, ", ")
	}
	return out, nil
}

// VerifyHMACSHA256 verifies a hex or sha256=<hex> HMAC-SHA256 signature in constant time.
func VerifyHMACSHA256(secret, body []byte, sigHeader string) bool {
	if len(secret) == 0 {
		return false
	}
	raw := strings.TrimSpace(sigHeader)
	if raw == "" {
		return false
	}
	if strings.HasPrefix(strings.ToLower(raw), "sha256=") {
		raw = raw[len("sha256="):]
	}
	got, err := hex.DecodeString(strings.TrimSpace(raw))
	if err != nil || len(got) != sha256.Size {
		return false
	}
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write(body)
	return hmac.Equal(got, mac.Sum(nil))
}

// SignHMACSHA256 computes a sha256=<hex> HMAC signature for body using secret.
func SignHMACSHA256(secret, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// SetOptIn updates per-factory cron_enabled and webhook_enabled flags in control.db.
func (d *Dispatcher) SetOptIn(ctx context.Context, factoryID string, cronEnabled, webhookEnabled bool) error {
	if d == nil || d.st == nil {
		return fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	if strings.TrimSpace(factoryID) == "" {
		return fmt.Errorf("%w: factory_id is required", ErrInvalidRequest)
	}
	nowMS := d.now().UTC().UnixMilli()
	return d.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		res, err := tx.ExecContext(
			wctx,
			`UPDATE factories SET cron_enabled = ?, webhook_enabled = ?, updated_at_ms = ? WHERE id = ?`,
			boolToInt(cronEnabled), boolToInt(webhookEnabled), nowMS, factoryID,
		)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return store.ErrNotFound
		}
		return nil
	})
}

// IsCronEnabled checks whether cron_enabled=1 for factoryID in control.db.
func (d *Dispatcher) IsCronEnabled(ctx context.Context, factoryID string) (bool, error) {
	return d.readFactoryFlag(ctx, factoryID, "cron_enabled")
}

// IsWebhookEnabled checks whether webhook_enabled=1 for factoryID in control.db.
func (d *Dispatcher) IsWebhookEnabled(ctx context.Context, factoryID string) (bool, error) {
	return d.readFactoryFlag(ctx, factoryID, "webhook_enabled")
}

func (d *Dispatcher) readFactoryFlag(ctx context.Context, factoryID, column string) (bool, error) {
	if d == nil || d.st == nil {
		return false, fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	if strings.TrimSpace(factoryID) == "" {
		return false, nil
	}
	var enabled int
	err := d.st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		q := "SELECT " + column + " FROM factories WHERE id = ? AND status = 'active'"
		qErr := tx.QueryRowContext(rctx, q, factoryID).Scan(&enabled)
		if errors.Is(qErr, sql.ErrNoRows) {
			enabled = 0
			return nil
		}
		return qErr
	})
	return enabled == 1, err
}

// ClaimEvent atomically claims key in SQLite event_claims for ttl using the default scope.
func (d *Dispatcher) ClaimEvent(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	return d.ClaimEventScoped(ctx, DefaultClaimScope, key, ttl)
}

// ClaimEventScoped atomically claims (scope, key) in SQLite event_claims until ttl elapses.
func (d *Dispatcher) ClaimEventScoped(ctx context.Context, scope, key string, ttl time.Duration) (bool, error) {
	if d == nil || d.st == nil {
		return false, fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	scope = strings.TrimSpace(scope)
	key = strings.TrimSpace(key)
	if scope == "" || key == "" || ttl <= 0 {
		return false, fmt.Errorf("%w: scope, key, and positive ttl are required", ErrInvalidRequest)
	}
	nowMS := d.now().UTC().UnixMilli()
	expiresMS := nowMS + ttl.Milliseconds()
	if expiresMS <= nowMS {
		expiresMS = nowMS + 1
	}
	claimed := false
	err := d.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		res, execErr := tx.ExecContext(
			wctx,
			`INSERT INTO event_claims (scope, claim_key, claimed_at_ms, expires_at_ms)
			 VALUES (?, ?, ?, ?)
			 ON CONFLICT(scope, claim_key) DO UPDATE SET
			     claimed_at_ms = excluded.claimed_at_ms,
			     expires_at_ms = excluded.expires_at_ms
			 WHERE event_claims.expires_at_ms <= excluded.claimed_at_ms`,
			scope, key, nowMS, expiresMS,
		)
		if execErr != nil {
			return execErr
		}
		rows, err := res.RowsAffected()
		if err != nil {
			return err
		}
		claimed = rows > 0
		return nil
	})
	return claimed, err
}

// ReleaseClaim deletes a claimed key so failed dispatches can be retried cleanly.
func (d *Dispatcher) ReleaseClaim(ctx context.Context, scope, key string) error {
	if d == nil || d.st == nil {
		return fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	return d.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		_, err := tx.ExecContext(wctx, `DELETE FROM event_claims WHERE scope = ? AND claim_key = ?`, scope, key)
		return err
	})
}

// PurgeExpiredClaims deletes up to limit expired rows from event_claims.
func (d *Dispatcher) PurgeExpiredClaims(ctx context.Context, limit int) (int64, error) {
	if d == nil || d.st == nil {
		return 0, fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	if limit <= 0 {
		limit = DefaultPurgeBatchLimit
	}
	nowMS := d.now().UTC().UnixMilli()
	var purged int64
	err := d.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		res, execErr := tx.ExecContext(
			wctx,
			`DELETE FROM event_claims
			 WHERE (scope, claim_key) IN (
			     SELECT scope, claim_key FROM event_claims WHERE expires_at_ms <= ? ORDER BY expires_at_ms LIMIT ?
			 )`,
			nowMS, limit,
		)
		if execErr != nil {
			return execErr
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		purged = n
		return nil
	})
	return purged, err
}

// RegisterCron parses and registers an opt-in cron job without activating background polling.
func (d *Dispatcher) RegisterCron(job CronJob) error {
	if strings.TrimSpace(job.ID) == "" || strings.TrimSpace(job.FactoryID) == "" {
		return fmt.Errorf("%w: cron id and factory_id are required", ErrInvalidRequest)
	}
	sched, err := ParseCron(job.ScheduleExpr)
	if err != nil {
		return err
	}
	if job.ClaimTTL <= 0 {
		job.ClaimTTL = DefaultCronClaimTTL
	}
	d.mu.Lock()
	d.crons[job.FactoryID+":"+job.ID] = registeredCron{job: job, schedule: sched}
	d.mu.Unlock()
	return nil
}

// RegisterWebhook validates and registers an opt-in webhook definition for a factory.
func (d *Dispatcher) RegisterWebhook(cfg WebhookConfig) error {
	if strings.TrimSpace(cfg.FactoryID) == "" || strings.TrimSpace(cfg.Name) == "" {
		return fmt.Errorf("%w: factory_id and webhook name are required", ErrInvalidRequest)
	}
	if strings.TrimSpace(cfg.SecretName) == "" {
		return fmt.Errorf("%w: secret_name is required", ErrInvalidRequest)
	}
	if cfg.DeliveryIDHeader != "" && IsForbiddenHeader(cfg.DeliveryIDHeader) {
		return fmt.Errorf("%w: deliveryIdHeader %q", ErrForbiddenHeader, cfg.DeliveryIDHeader)
	}
	for _, h := range cfg.ForwardHeaders {
		if IsForbiddenHeader(h) {
			return fmt.Errorf("%w: forward header %q", ErrForbiddenHeader, h)
		}
	}
	if strings.TrimSpace(cfg.SignatureHeader) == "" {
		cfg.SignatureHeader = DefaultSignatureHeader
	}
	if cfg.ClaimTTL <= 0 {
		cfg.ClaimTTL = DefaultWebhookClaimTTL
	}
	d.mu.Lock()
	d.webhooks[cfg.FactoryID+":"+cfg.Name] = cfg
	d.mu.Unlock()
	return nil
}

// TickCron evaluates due cron jobs at now, firing only factories with cron_enabled=1.
func (d *Dispatcher) TickCron(ctx context.Context, now time.Time) ([]DispatchResult, error) {
	d.mu.RLock()
	if len(d.crons) == 0 {
		d.mu.RUnlock()
		return nil, nil
	}
	jobs := make([]registeredCron, 0, len(d.crons))
	for _, item := range d.crons {
		jobs = append(jobs, item)
	}
	d.mu.RUnlock()

	utc := now.UTC()
	slotMin := utc.Truncate(time.Minute).Unix() / 60
	var results []DispatchResult
	for _, item := range jobs {
		enabled, err := d.IsCronEnabled(ctx, item.job.FactoryID)
		if err != nil {
			return results, err
		}
		if !enabled {
			results = append(results, DispatchResult{
				Skipped:   true,
				Trigger:   item.job.ID,
				FactoryID: item.job.FactoryID,
			})
			continue
		}
		if !item.schedule.Matches(utc) {
			continue
		}
		claimKey := fmt.Sprintf("cron:%s:%s:%d", item.job.FactoryID, item.job.ID, slotMin)
		claimed, err := d.ClaimEventScoped(ctx, CronClaimScope, claimKey, item.job.ClaimTTL)
		if err != nil {
			return results, err
		}
		if !claimed {
			results = append(results, DispatchResult{
				Duplicate: true,
				ClaimKey:  claimKey,
				Trigger:   item.job.ID,
				FactoryID: item.job.FactoryID,
			})
			continue
		}
		ev := DispatchEvent{
			Kind:           CronClaimScope,
			FactoryID:      item.job.FactoryID,
			TriggerName:    item.job.AutomationName,
			ClaimKey:       claimKey,
			Stage:          item.job.Stage,
			Worker:         item.job.Worker,
			Prompt:         item.job.Prompt,
			DispatchedAtMS: utc.UnixMilli(),
		}
		if d.handler != nil {
			if err := d.handler(ctx, ev); err != nil {
				_ = d.ReleaseClaim(ctx, CronClaimScope, claimKey)
				return results, err
			}
		}
		results = append(results, DispatchResult{
			Dispatched: true,
			ClaimKey:   claimKey,
			Trigger:    item.job.ID,
			FactoryID:  item.job.FactoryID,
		})
	}
	return results, nil
}

// HandleWebhook enforces opt-in, header safety, HMAC-SHA256, and deliveryId idempotency.
func (d *Dispatcher) HandleWebhook(ctx context.Context, req WebhookRequest) (DispatchResult, error) {
	if strings.TrimSpace(req.FactoryID) == "" || strings.TrimSpace(req.WebhookName) == "" {
		return DispatchResult{}, fmt.Errorf("%w: factory_id and webhook_name are required", ErrInvalidRequest)
	}
	d.mu.RLock()
	cfg, ok := d.webhooks[req.FactoryID+":"+req.WebhookName]
	d.mu.RUnlock()
	if !ok {
		return DispatchResult{}, ErrWebhookNotFound
	}
	enabled, err := d.IsWebhookEnabled(ctx, req.FactoryID)
	if err != nil {
		return DispatchResult{}, err
	}
	if !enabled || !cfg.Enabled {
		return DispatchResult{Skipped: true, FactoryID: req.FactoryID, Trigger: req.WebhookName}, ErrWebhookDisabled
	}

	safeHeaders, err := SanitizeForwardHeaders(req.Headers, cfg.ForwardHeaders)
	if err != nil {
		return DispatchResult{}, err
	}
	if d.secrets == nil {
		return DispatchResult{}, ErrSecretUnavailable
	}
	secret, err := d.secrets(ctx, req.FactoryID, cfg.SecretName)
	if err != nil || len(secret) == 0 {
		return DispatchResult{}, fmt.Errorf("%w: %s", ErrSecretUnavailable, cfg.SecretName)
	}
	sigVal := req.Headers.Get(cfg.SignatureHeader)
	if !VerifyHMACSHA256(secret, req.Body, sigVal) {
		return DispatchResult{}, ErrInvalidSignature
	}

	var deliveryID string
	if cfg.DeliveryIDHeader != "" {
		deliveryID = strings.TrimSpace(req.Headers.Get(cfg.DeliveryIDHeader))
		if deliveryID == "" {
			return DispatchResult{}, fmt.Errorf("%w: missing %s header", ErrInvalidRequest, cfg.DeliveryIDHeader)
		}
	} else {
		sum := sha256.Sum256(req.Body)
		deliveryID = "sha256:" + hex.EncodeToString(sum[:])
	}

	claimKey := fmt.Sprintf("webhook:%s:%s:%s", req.FactoryID, req.WebhookName, deliveryID)
	claimed, err := d.ClaimEventScoped(ctx, WebhookClaimScope, claimKey, cfg.ClaimTTL)
	if err != nil {
		return DispatchResult{}, err
	}
	if !claimed {
		return DispatchResult{
			Duplicate: true,
			ClaimKey:  claimKey,
			Trigger:   req.WebhookName,
			FactoryID: req.FactoryID,
		}, ErrDuplicateEvent
	}

	ev := DispatchEvent{
		Kind:           WebhookClaimScope,
		FactoryID:      req.FactoryID,
		TriggerName:    req.WebhookName,
		ClaimKey:       claimKey,
		DeliveryID:     deliveryID,
		Headers:        safeHeaders,
		Body:           append([]byte(nil), req.Body...),
		DispatchedAtMS: d.now().UTC().UnixMilli(),
	}
	if d.handler != nil {
		if err := d.handler(ctx, ev); err != nil {
			_ = d.ReleaseClaim(ctx, WebhookClaimScope, claimKey)
			return DispatchResult{}, err
		}
	}
	return DispatchResult{
		Dispatched: true,
		ClaimKey:   claimKey,
		Trigger:    req.WebhookName,
		FactoryID:  req.FactoryID,
	}, nil
}

// CronSchedule holds a parsed standard 5-field UTC cron schedule.
type CronSchedule struct {
	minutes [60]bool
	hours   [24]bool
	dom     [32]bool
	months  [13]bool
	dow     [7]bool
}

// ParseCron parses a 5-field cron expression or @hourly/@daily/@weekly shorthand.
func ParseCron(expr string) (*CronSchedule, error) {
	trimmed := strings.TrimSpace(expr)
	switch trimmed {
	case "@hourly":
		trimmed = "0 * * * *"
	case "@daily", "@midnight":
		trimmed = "0 0 * * *"
	case "@weekly":
		trimmed = "0 0 * * 0"
	}
	fields := strings.Fields(trimmed)
	if len(fields) != 5 {
		return nil, fmt.Errorf("%w: expected 5 fields, got %d", ErrInvalidCronExpr, len(fields))
	}
	s := &CronSchedule{}
	if err := parseCronField(fields[0], 0, 59, s.minutes[:]); err != nil {
		return nil, err
	}
	if err := parseCronField(fields[1], 0, 23, s.hours[:]); err != nil {
		return nil, err
	}
	if err := parseCronField(fields[2], 1, 31, s.dom[:]); err != nil {
		return nil, err
	}
	if err := parseCronField(fields[3], 1, 12, s.months[:]); err != nil {
		return nil, err
	}
	if err := parseCronDOW(fields[4], s.dow[:]); err != nil {
		return nil, err
	}
	return s, nil
}

// Matches reports whether t satisfies the 5-field cron schedule.
func (s *CronSchedule) Matches(t time.Time) bool {
	if s == nil {
		return false
	}
	return s.minutes[t.Minute()] &&
		s.hours[t.Hour()] &&
		s.dom[t.Day()] &&
		s.months[int(t.Month())] &&
		s.dow[int(t.Weekday())]
}

func parseCronField(field string, minVal, maxVal int, bits []bool) error {
	for _, part := range strings.Split(field, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return fmt.Errorf("%w: empty field part", ErrInvalidCronExpr)
		}
		step := 1
		rangePart := part
		if strings.Contains(part, "/") {
			segs := strings.Split(part, "/")
			if len(segs) != 2 {
				return fmt.Errorf("%w: invalid step %q", ErrInvalidCronExpr, part)
			}
			v, err := strconv.Atoi(segs[1])
			if err != nil || v <= 0 {
				return fmt.Errorf("%w: invalid step %q", ErrInvalidCronExpr, part)
			}
			step = v
			rangePart = segs[0]
		}
		start, end := minVal, maxVal
		switch {
		case rangePart == "*":
		case strings.Contains(rangePart, "-"):
			bounds := strings.Split(rangePart, "-")
			if len(bounds) != 2 {
				return fmt.Errorf("%w: invalid range %q", ErrInvalidCronExpr, part)
			}
			lo, err1 := strconv.Atoi(bounds[0])
			hi, err2 := strconv.Atoi(bounds[1])
			if err1 != nil || err2 != nil || lo < minVal || hi > maxVal || lo > hi {
				return fmt.Errorf("%w: out of bounds range %q", ErrInvalidCronExpr, part)
			}
			start, end = lo, hi
		default:
			val, err := strconv.Atoi(rangePart)
			if err != nil || val < minVal || val > maxVal {
				return fmt.Errorf("%w: invalid value %q", ErrInvalidCronExpr, part)
			}
			start = val
			if !strings.Contains(part, "/") {
				end = val
			}
		}
		for i := start; i <= end; i += step {
			bits[i] = true
		}
	}
	return nil
}

func parseCronDOW(field string, bits []bool) error {
	var tmp [8]bool
	if err := parseCronField(field, 0, 7, tmp[:]); err != nil {
		return err
	}
	for i := 0; i < 7; i++ {
		bits[i] = tmp[i]
	}
	if tmp[7] {
		bits[0] = true
	}
	return nil
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
