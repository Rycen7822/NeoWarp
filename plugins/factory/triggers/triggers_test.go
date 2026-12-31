package triggers

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
)

func openTriggerStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), store.OpenOptions{DataDir: filepath.Join(t.TempDir(), "factory")})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("store.Close: %v", err)
		}
	})
	err = st.InWriteTx(context.Background(), func(ctx context.Context, tx *store.WriteTx) error {
		_, execErr := tx.ExecContext(
			ctx,
			`INSERT INTO factories (id, name, status, issue_prefix, created_at_ms, updated_at_ms)
			 VALUES ('fac-1', 'Opt-In Factory', 'active', 'OPT', 1000, 1000)`,
		)
		return execErr
	})
	if err != nil {
		t.Fatalf("seed factory: %v", err)
	}
	return st
}

func TestOptInDefaultDisabledZeroWorkForCronAndWebhook(t *testing.T) {
	ctx := context.Background()
	st := openTriggerStore(t)
	var dispatched atomic.Int64
	secret := []byte("top-secret-key")
	now := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)

	d := NewDispatcher(st, DispatcherOptions{
		Now: func() time.Time { return now },
		Secrets: func(context.Context, string, string) ([]byte, error) {
			return secret, nil
		},
		Handler: func(context.Context, DispatchEvent) error {
			dispatched.Add(1)
			return nil
		},
	})

	cronOn, err := d.IsCronEnabled(ctx, "fac-1")
	if err != nil || cronOn {
		t.Fatalf("expected cron disabled by default: enabled=%v err=%v", cronOn, err)
	}
	hookOn, err := d.IsWebhookEnabled(ctx, "fac-1")
	if err != nil || hookOn {
		t.Fatalf("expected webhook disabled by default: enabled=%v err=%v", hookOn, err)
	}

	if err := d.RegisterCron(CronJob{
		ID: "nightly", FactoryID: "fac-1", AutomationName: "triage", ScheduleExpr: "* * * * *",
	}); err != nil {
		t.Fatalf("RegisterCron: %v", err)
	}
	if err := d.RegisterWebhook(WebhookConfig{
		FactoryID: "fac-1", Name: "gh", SecretName: "GH_SECRET", DeliveryIDHeader: "X-GitHub-Delivery", Enabled: true,
	}); err != nil {
		t.Fatalf("RegisterWebhook: %v", err)
	}

	cronRes, err := d.TickCron(ctx, now)
	if err != nil || len(cronRes) != 1 || !cronRes[0].Skipped || cronRes[0].Dispatched {
		t.Fatalf("expected disabled cron skipped: res=%+v err=%v", cronRes, err)
	}

	body := []byte(`{"action":"opened"}`)
	hdr := http.Header{}
	hdr.Set("X-Hub-Signature-256", SignHMACSHA256(secret, body))
	hdr.Set("X-GitHub-Delivery", "deliv-1")
	_, err = d.HandleWebhook(ctx, WebhookRequest{FactoryID: "fac-1", WebhookName: "gh", Headers: hdr, Body: body})
	if !errors.Is(err, ErrWebhookDisabled) {
		t.Fatalf("expected ErrWebhookDisabled, got %v", err)
	}
	if dispatched.Load() != 0 {
		t.Fatalf("expected zero dispatches when opt-in disabled, got %d", dispatched.Load())
	}
}

func TestClaimEventAtomicTTLDeduplicationConcurrency(t *testing.T) {
	ctx := context.Background()
	st := openTriggerStore(t)
	var curNow atomic.Int64
	base := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	curNow.Store(base.UnixNano())

	d := NewDispatcher(st, DispatcherOptions{
		Now: func() time.Time { return time.Unix(0, curNow.Load()).UTC() },
	})

	const workers = 32
	var wins atomic.Int64
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			ok, err := d.ClaimEvent(ctx, "evt-race-1", 5*time.Minute)
			if err != nil {
				t.Errorf("ClaimEvent: %v", err)
				return
			}
			if ok {
				wins.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("expected exactly 1 atomic claim winner out of %d, got %d", workers, wins.Load())
	}

	curNow.Store(base.Add(4 * time.Minute).UnixNano())
	if ok, err := d.ClaimEvent(ctx, "evt-race-1", 5*time.Minute); err != nil || ok {
		t.Fatalf("expected claim still held at 4m: ok=%v err=%v", ok, err)
	}

	curNow.Store(base.Add(6 * time.Minute).UnixNano())
	if ok, err := d.ClaimEvent(ctx, "evt-race-1", 5*time.Minute); err != nil || !ok {
		t.Fatalf("expected expired claim retaken at 6m: ok=%v err=%v", ok, err)
	}

	curNow.Store(base.Add(20 * time.Minute).UnixNano())
	purged, err := d.PurgeExpiredClaims(ctx, 100)
	if err != nil || purged != 1 {
		t.Fatalf("expected 1 expired claim purged, got purged=%d err=%v", purged, err)
	}
}

func TestWebhookHMACDeliveryIdempotencyAndForbiddenHeaders(t *testing.T) {
	ctx := context.Background()
	st := openTriggerStore(t)
	secret := []byte("webhook-hmac-secret-123")
	var failNext atomic.Bool
	var seenEvents []DispatchEvent
	var mu sync.Mutex

	d := NewDispatcher(st, DispatcherOptions{
		Now: func() time.Time { return time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC) },
		Secrets: func(context.Context, string, string) ([]byte, error) {
			return secret, nil
		},
		Handler: func(_ context.Context, ev DispatchEvent) error {
			if failNext.Swap(false) {
				return errors.New("transient downstream failure")
			}
			mu.Lock()
			seenEvents = append(seenEvents, ev)
			mu.Unlock()
			return nil
		},
	})

	if err := d.SetOptIn(ctx, "fac-1", false, true); err != nil {
		t.Fatalf("SetOptIn: %v", err)
	}
	if err := d.RegisterWebhook(WebhookConfig{
		FactoryID: "fac-1", Name: "bad1", SecretName: "S", DeliveryIDHeader: "Authorization", Enabled: true,
	}); !errors.Is(err, ErrForbiddenHeader) {
		t.Fatalf("expected ErrForbiddenHeader for Authorization deliveryIdHeader, got %v", err)
	}
	if err := d.RegisterWebhook(WebhookConfig{
		FactoryID: "fac-1", Name: "bad2", SecretName: "S", ForwardHeaders: []string{"Cookie"}, Enabled: true,
	}); !errors.Is(err, ErrForbiddenHeader) {
		t.Fatalf("expected ErrForbiddenHeader for Cookie forward header, got %v", err)
	}

	if err := d.RegisterWebhook(WebhookConfig{
		FactoryID:        "fac-1",
		Name:             "github",
		SecretName:       "GH_WEBHOOK_SECRET",
		DeliveryIDHeader: "X-GitHub-Delivery",
		ForwardHeaders:   []string{"X-GitHub-Event", "X-GitHub-Delivery"},
		Enabled:          true,
	}); err != nil {
		t.Fatalf("RegisterWebhook: %v", err)
	}

	body := []byte(`{"pull_request":{"number":7}}`)
	sig := SignHMACSHA256(secret, body)

	badSigHdr := http.Header{}
	badSigHdr.Set("X-Hub-Signature-256", "sha256=0000000000000000000000000000000000000000000000000000000000000000")
	badSigHdr.Set("X-GitHub-Delivery", "d-bad-sig")
	if _, err := d.HandleWebhook(ctx, WebhookRequest{
		FactoryID: "fac-1", WebhookName: "github", Headers: badSigHdr, Body: body,
	}); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("expected ErrInvalidSignature, got %v", err)
	}

	for _, forbidden := range []string{"Authorization", "Cookie", "Proxy-Authorization", "Set-Cookie"} {
		h := http.Header{}
		h.Set("X-Hub-Signature-256", sig)
		h.Set("X-GitHub-Delivery", "d-forbid-"+forbidden)
		h.Set(forbidden, "secret-value")
		if _, err := d.HandleWebhook(ctx, WebhookRequest{
			FactoryID: "fac-1", WebhookName: "github", Headers: h, Body: body,
		}); !errors.Is(err, ErrForbiddenHeader) {
			t.Fatalf("expected ErrForbiddenHeader for inbound %s, got %v", forbidden, err)
		}
	}

	goodHdr := http.Header{}
	goodHdr.Set("X-Hub-Signature-256", sig)
	goodHdr.Set("X-GitHub-Delivery", "d-retry-1")
	goodHdr.Set("X-GitHub-Event", "pull_request")
	failNext.Store(true)
	if _, err := d.HandleWebhook(ctx, WebhookRequest{
		FactoryID: "fac-1", WebhookName: "github", Headers: goodHdr, Body: body,
	}); err == nil {
		t.Fatal("expected handler failure to propagate")
	}

	res, err := d.HandleWebhook(ctx, WebhookRequest{
		FactoryID: "fac-1", WebhookName: "github", Headers: goodHdr, Body: body,
	})
	if err != nil || !res.Dispatched {
		t.Fatalf("expected retry after released claim to succeed: res=%+v err=%v", res, err)
	}

	dupRes, err := d.HandleWebhook(ctx, WebhookRequest{
		FactoryID: "fac-1", WebhookName: "github", Headers: goodHdr, Body: body,
	})
	if !errors.Is(err, ErrDuplicateEvent) || !dupRes.Duplicate || dupRes.Dispatched {
		t.Fatalf("expected duplicate delivery rejected: res=%+v err=%v", dupRes, err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seenEvents) != 1 || seenEvents[0].DeliveryID != "d-retry-1" || seenEvents[0].Headers["X-Github-Event"] != "pull_request" {
		t.Fatalf("unexpected dispatched events: %+v", seenEvents)
	}
}

func TestCronScheduleParsingAndMinuteSlotDedup(t *testing.T) {
	ctx := context.Background()
	st := openTriggerStore(t)
	var fires atomic.Int64
	now := time.Date(2027, 1, 4, 9, 15, 10, 0, time.UTC)

	d := NewDispatcher(st, DispatcherOptions{
		Now: func() time.Time { return now },
		Handler: func(context.Context, DispatchEvent) error {
			fires.Add(1)
			return nil
		},
	})
	if err := d.SetOptIn(ctx, "fac-1", true, false); err != nil {
		t.Fatalf("SetOptIn: %v", err)
	}
	if _, err := ParseCron("bad cron"); !errors.Is(err, ErrInvalidCronExpr) {
		t.Fatalf("expected ErrInvalidCronExpr, got %v", err)
	}
	if err := d.RegisterCron(CronJob{
		ID: "workdays", FactoryID: "fac-1", AutomationName: "sync", ScheduleExpr: "*/15 9-17 * * 1-5",
	}); err != nil {
		t.Fatalf("RegisterCron: %v", err)
	}

	r1, err := d.TickCron(ctx, now)
	if err != nil || len(r1) != 1 || !r1[0].Dispatched {
		t.Fatalf("expected first tick dispatch: r1=%+v err=%v", r1, err)
	}
	r2, err := d.TickCron(ctx, now.Add(20*time.Second))
	if err != nil || len(r2) != 1 || !r2[0].Duplicate {
		t.Fatalf("expected same minute slot deduped: r2=%+v err=%v", r2, err)
	}
	r3, err := d.TickCron(ctx, now.Add(15*time.Minute))
	if err != nil || len(r3) != 1 || !r3[0].Dispatched {
		t.Fatalf("expected next matching 15m slot to dispatch: r3=%+v err=%v", r3, err)
	}
	if fires.Load() != 2 {
		t.Fatalf("expected 2 cron fires total, got %d", fires.Load())
	}
}
