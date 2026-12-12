package redact

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestStreamWriterChunkBoundariesPEMAndZeroSuffixLeakage(t *testing.T) {
	envShort := "suffix_9999"
	envLong := "prefix_super_secret_suffix_9999"
	ghTok := "ghp_1234567890abcdefghijklmnopqrstuvwxyz"
	apiKey := "sk-proj-abcdefghijklmnopqrstuvwxyz1234567890"
	dsnPass := "pg_stream_secret_5544"
	bearerTok := "bearer_real_prefix_suffix_9999"
	cookieVal := "sid=cookie_real_val_suffix_9999"
	pemBody := "MIIEpAIBAAKCAQEAstreamSecretLine1234567890"

	p, err := NewPipeline(Config{
		InjectedEnv: map[string]string{
			"SHORT_TOKEN":  envShort,
			"LONGER_TOKEN": envLong,
		},
	})
	if err != nil {
		t.Fatalf("NewPipeline: %v", err)
	}

	fullStream := strings.Join([]string{
		"start 🚀 " + envLong + " middle " + envShort + " 结束",
		"Authorization: Bearer " + bearerTok,
		"Authorization: Basic dXNlcjpzdHJlYW1wYXNzMTIz",
		"Cookie: " + cookieVal,
		"gh=" + ghTok + " openai=" + apiKey,
		"dsn=postgres://app:" + dsnPass + "@db.local:5432/prod",
		`{"password": "json_stream_password_9999", "x-api-key": "json_stream_key_8888"}`,
		"-----BEGIN RSA PRIVATE KEY-----",
		pemBody,
		"ABCD==",
		"-----END RSA PRIVATE KEY-----",
		"-----BEGIN EC PRIVATE KEY-----",
		"MHcCAQEEItruncatedStreamSecret1234567890",
		"normal trailing log line",
	}, "\n") + "\n"

	// Test multiple adversarial chunk sizes: 1-byte (splits every secret AND every UTF-8 rune),
	// 7-byte (awkward prime chunks), and full-buffer write.
	for _, chunkSize := range []int{1, 7, 31, len(fullStream)} {
		var dst bytes.Buffer
		agg := NewAuditAggregator()
		sw, err := p.NewStdoutWriter(&dst, agg)
		if err != nil {
			t.Fatalf("NewStdoutWriter: %v", err)
		}
		raw := []byte(fullStream)
		for i := 0; i < len(raw); i += chunkSize {
			end := i + chunkSize
			if end > len(raw) {
				end = len(raw)
			}
			n, wErr := sw.Write(raw[i:end])
			if wErr != nil || n != end-i {
				t.Fatalf("chunk=%d Write failed: n=%d err=%v", chunkSize, n, wErr)
			}
		}
		if err := sw.Close(); err != nil {
			t.Fatalf("chunk=%d Close: %v", chunkSize, err)
		}
		// Writing after Close must fail.
		if _, err := sw.Write([]byte("more")); !errors.Is(err, ErrWriterClosed) {
			t.Fatalf("Write after Close = %v, want ErrWriterClosed", err)
		}

		out := dst.String()
		if !utf8.ValidString(out) {
			t.Fatalf("chunk=%d produced invalid UTF-8 output", chunkSize)
		}
		mustNotLeak := []string{
			envLong, envShort, "prefix_super_secret_",
			bearerTok, "bearer_real_prefix_",
			"dXNlcjpzdHJlYW1wYXNzMTIz",
			cookieVal, "cookie_real_val_",
			ghTok, apiKey, dsnPass,
			"json_stream_password_9999", "json_stream_key_8888",
			pemBody, "ABCD==", "MHcCAQEEItruncatedStreamSecret1234567890",
		}
		for _, secret := range mustNotLeak {
			if strings.Contains(out, secret) {
				t.Errorf("chunk=%d leaked secret %q in:\n%s", chunkSize, secret, out)
			}
		}
		if !strings.Contains(out, "start 🚀") || !strings.Contains(out, "结束") ||
			!strings.Contains(out, "normal trailing log line") {
			t.Errorf("chunk=%d corrupted non-secret UTF-8 context:\n%s", chunkSize, out)
		}

		stats := sw.Stats()
		if stats.Source != SourceStdout || stats.TotalMatches == 0 ||
			stats.EnvValueMatches == 0 || stats.PatternMatches == 0 {
			t.Errorf("chunk=%d unexpected stream stats: %+v", chunkSize, stats)
		}
		aggJSON, err := json.Marshal(agg.Total())
		if err != nil {
			t.Fatalf("marshal agg stats: %v", err)
		}
		for _, secret := range mustNotLeak {
			if strings.Contains(string(aggJSON), secret) {
				t.Fatalf("AuditAggregator leaked secret %q in %s", secret, string(aggJSON))
			}
		}
	}
}

func TestStreamWriterHugeSingleLineOverlapSafety(t *testing.T) {
	secret := "ghp_1234567890abcdefghijklmnopqrstuvwxyz"
	p, err := NewPipeline(Config{})
	if err != nil {
		t.Fatalf("NewPipeline: %v", err)
	}
	var dst bytes.Buffer
	sw, err := p.NewStreamWriter(&dst, SourceStderr, StreamWriterOptions{
		MaxBufferBytes: 512,
		OverlapBytes:   128,
	})
	if err != nil {
		t.Fatalf("NewStreamWriter: %v", err)
	}

	// Build a single newline-free payload spanning multiple MaxBufferBytes windows,
	// placing secrets right around window boundaries.
	var sb strings.Builder
	for i := 0; i < 6; i++ {
		sb.WriteString(strings.Repeat("word ", 75))
		sb.WriteString("tok=")
		sb.WriteString(secret)
		sb.WriteString(" 中文🚀 ")
	}
	if _, err := sw.Write([]byte(sb.String())); err != nil {
		t.Fatalf("Write huge line: %v", err)
	}
	if err := sw.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	out := dst.String()
	if !utf8.ValidString(out) {
		t.Fatal("huge single-line flush broke UTF-8 validity")
	}
	if strings.Contains(out, secret) || strings.Contains(out, "ghp_") {
		t.Fatalf("huge single-line flush leaked secret in output")
	}
	if sw.Stats().TotalMatches != 6 {
		t.Fatalf("expected 6 secret matches, got %d", sw.Stats().TotalMatches)
	}
}

func TestStreamWriterHeaderSplitAndAuditStatsMapKeyRedactionRegressions(t *testing.T) {
	// Regression #3a: huge newline-free line with "Authorization: Bearer <secret>"
	// positioned right across the MaxBufferBytes split window must NOT split between
	// "Bearer " and "<secret>" and leak the bearer token.
	bearerSecret := "opaque_bearer_secret_9988776655"
	p, err := NewPipeline(Config{
		InjectedEnv: map[string]string{
			"KEY_SECRET": "secret_inside_map_key_4455",
		},
	})
	if err != nil {
		t.Fatalf("NewPipeline: %v", err)
	}

	// Try multiple offsets around the split window (512 - 128 = 384) to hit
	// the exact space after "Authorization:" and after "Bearer".
	for pad := 350; pad <= 400; pad++ {
		var dst bytes.Buffer
		sw, err := p.NewStreamWriter(&dst, SourceStdout, StreamWriterOptions{
			MaxBufferBytes: 512,
			OverlapBytes:   128,
		})
		if err != nil {
			t.Fatalf("NewStreamWriter: %v", err)
		}
		prefix := strings.Repeat("a ", pad/2)
		line := prefix + "Authorization: Bearer " + bearerSecret + " " + strings.Repeat("z ", 120)
		if _, err := sw.Write([]byte(line)); err != nil {
			t.Fatalf("pad=%d Write: %v", pad, err)
		}
		if err := sw.Close(); err != nil {
			t.Fatalf("pad=%d Close: %v", pad, err)
		}
		if strings.Contains(dst.String(), bearerSecret) {
			t.Fatalf("pad=%d leaked bearer secret across split boundary: %q", pad, dst.String())
		}
	}

	// Regression #3b: raw secret embedded inside a map/JSON key must NEVER leak
	// into AuditStats.MatchesByRule (for RedactJSON, RedactAny, or RedactEventPayload).
	secretKey := "password_secret_inside_map_key_4455"
	rawJSON := []byte(`{"` + secretKey + `": "secret_val_123"}`)
	redJSON, jStats, err := p.RedactJSON(context.Background(), SourceEvent, rawJSON)
	if err != nil {
		t.Fatalf("RedactJSON: %v", err)
	}
	jStatsBytes, err := json.Marshal(jStats)
	if err != nil {
		t.Fatalf("marshal jStats: %v", err)
	}
	if strings.Contains(string(redJSON), "secret_inside_map_key_4455") ||
		strings.Contains(string(jStatsBytes), "secret_inside_map_key_4455") {
		t.Fatalf("secret map key leaked into RedactJSON output/stats: out=%s stats=%s", string(redJSON), string(jStatsBytes))
	}

	evRes, err := p.RedactEventPayload(context.Background(), "evt", map[string]string{
		secretKey: "secret_val_456",
	}, rawJSON)
	if err != nil {
		t.Fatalf("RedactEventPayload: %v", err)
	}
	evStatsBytes, err := json.Marshal(evRes.Stats)
	if err != nil {
		t.Fatalf("marshal evStats: %v", err)
	}
	if strings.Contains(string(evStatsBytes), "secret_inside_map_key_4455") {
		t.Fatalf("secret map key leaked into RedactEventPayload AuditStats: %s", string(evStatsBytes))
	}
	for k := range evRes.Fields {
		if strings.Contains(k, "secret_inside_map_key_4455") {
			t.Fatalf("secret map key leaked into RedactEventPayload Fields key: %q", k)
		}
	}
}

func TestStructuredJSONEventsExperimentLogsAndCrashDumps(t *testing.T) {
	envSecret := "injected_env_secret_778899"
	p, err := NewPipeline(Config{
		InjectedEnv: map[string]string{
			"OPENAI_API_KEY": envSecret,
		},
	})
	if err != nil {
		t.Fatalf("NewPipeline: %v", err)
	}
	ctx := context.Background()

	// 1. Structured JSON event with nested objects, short sensitive password,
	// Authorization header value, DSN, and large integer timestamp.
	rawEvent := `{
		"id": 9007199254740993,
		"password": "pw12",
		"headers": {
			"Authorization": "Bearer nested_bearer_tok_12345",
			"Cookie": "sid=nested_cookie_987",
			"X-API-Key": "nested_header_key_456"
		},
		"nested": {
			"dsn": "redis://:redis_pw_999@127.0.0.1:6379/0",
			"note": "env leaked ` + envSecret + ` ok"
		},
		"safe_count": 42
	}`
	res, err := p.RedactEventPayload(ctx, "agent.step", map[string]string{
		"message":       "ran with " + envSecret,
		"authorization": "Basic dXNlcjpwYXNz",
		"status":        "ok",
	}, []byte(rawEvent))
	if err != nil {
		t.Fatalf("RedactEventPayload: %v", err)
	}
	if !json.Valid(res.PayloadJSON) {
		t.Fatalf("redacted PayloadJSON is not valid JSON: %s", string(res.PayloadJSON))
	}
	if !strings.Contains(string(res.PayloadJSON), "9007199254740993") {
		t.Fatalf("large JSON integer was mangled: %s", string(res.PayloadJSON))
	}
	for _, secret := range []string{
		envSecret, "pw12", "nested_bearer_tok_12345",
		"nested_cookie_987", "nested_header_key_456",
		"redis_pw_999", "dXNlcjpwYXNz",
	} {
		if strings.Contains(string(res.PayloadJSON), secret) ||
			strings.Contains(res.Fields["message"], secret) ||
			strings.Contains(res.Fields["authorization"], secret) {
			t.Fatalf("event payload leaked %q: fields=%+v payload=%s", secret, res.Fields, string(res.PayloadJSON))
		}
	}
	if res.Fields["status"] != "ok" {
		t.Fatalf("safe event field altered: %q", res.Fields["status"])
	}
	if res.Stats.Source != SourceEvent || res.Stats.TotalMatches < 7 {
		t.Fatalf("unexpected event stats: %+v", res.Stats)
	}

	// 2. Malformed JSON falls back to byte redaction without failing open.
	badJSON := []byte(`{"token": "ghp_1234567890abcdefghijklmnopqrstuvwxyz", broken`)
	redBad, badStats, err := p.RedactJSON(ctx, SourceEvent, badJSON)
	if err != nil {
		t.Fatalf("RedactJSON fallback: %v", err)
	}
	if strings.Contains(string(redBad), "ghp_") || badStats.TotalMatches == 0 {
		t.Fatalf("malformed JSON fallback leaked secret: %q stats=%+v", string(redBad), badStats)
	}

	// 3. Experiment log batch redaction.
	expLines, expStats, err := p.RedactExperimentLog(ctx, []string{
		"epoch=1 loss=0.42",
		"api_key=" + envSecret,
		"dsn=amqp://u:amqp_secret_pw@mq.local:5672/",
	})
	if err != nil {
		t.Fatalf("RedactExperimentLog: %v", err)
	}
	if expLines[0] != "epoch=1 loss=0.42" ||
		strings.Contains(expLines[1], envSecret) ||
		strings.Contains(expLines[2], "amqp_secret_pw") ||
		expStats.Source != SourceExperimentLog || expStats.TotalMatches < 2 {
		t.Fatalf("unexpected experiment log result: lines=%v stats=%+v", expLines, expStats)
	}

	// 4. Crash dump with invalid UTF-8 bytes and secret.
	rawCrash := append([]byte{0xff, 0xfe}, []byte("panic: Authorization: Bearer crash_tok_8888 ")...)
	crashRes, err := p.RedactCrashDump(ctx, rawCrash)
	if err != nil {
		t.Fatalf("RedactCrashDump: %v", err)
	}
	if !utf8.Valid(crashRes.Data) || !crashRes.Stats.UTF8Sanitized ||
		strings.Contains(string(crashRes.Data), "crash_tok_8888") {
		t.Fatalf("unexpected crash dump redaction: %q stats=%+v", string(crashRes.Data), crashRes.Stats)
	}

	// 5. AuditAggregator merges across all sources cleanly.
	agg := NewAuditAggregator()
	agg.Record(res.Stats)
	agg.Record(expStats)
	agg.Record(crashRes.Stats)
	bySrc := agg.BySource()
	if len(bySrc) != 3 || agg.Total().TotalMatches != res.Stats.TotalMatches+expStats.TotalMatches+crashRes.Stats.TotalMatches {
		t.Fatalf("unexpected aggregator totals: total=%+v bySrc=%+v", agg.Total(), bySrc)
	}
}
