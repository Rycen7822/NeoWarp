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

func TestPipelineEnvAndPatternRedactionAcrossSources(t *testing.T) {
	envShort := "supersecret"
	envLong := "supersecret_extended_9988"
	ghTok := "ghp_1234567890abcdefghijklmnopqrstuvwxyz"
	apiKey := "sk-proj-abcdefghijklmnopqrstuvwxyz1234567890"
	awsKey := "AKIA1234567890ABCDEF"
	jwtTok := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJ1c2VyMTIzNDUifQ.signature_payload_998877"

	p, err := NewPipeline(Config{
		InjectedEnv: map[string]string{
			"SHORT_TOKEN":  envShort,
			"LONGER_TOKEN": envLong,
			"SAFE_PATH":    "/usr/local/bin",
		},
	})
	if err != nil {
		t.Fatalf("NewPipeline failed: %v", err)
	}

	pemBlock := "-----BEGIN RSA PRIVATE KEY-----\nMIIEpAIBAAKCAQEAsecretline1234567890\n-----END RSA PRIVATE KEY-----"
	truncatedPEM := "-----BEGIN EC PRIVATE KEY-----\nMHcCAQEEIAbcdefghijklmnopqrstuvwxyz1234567890\nnormal log line after"

	payload := strings.Join([]string{
		"env_long=" + envLong,
		"env_short=" + envShort,
		"gh=" + ghTok,
		"openai=" + apiKey,
		"aws=" + awsKey,
		"jwt=" + jwtTok,
		"Authorization: Bearer bearer_secret_token_987654321",
		"X-API-Key: header_api_key_secret_12345",
		"Cookie: session_id=abc123def456",
		"url=https://admin:topsecretpass@example.com/repo.git",
		"password=my_inline_password_1234",
		pemBlock,
		truncatedPEM,
	}, "\n")

	sources := []SourceKind{SourceStdout, SourceStderr, SourceExperimentLog, SourceCrashDump, SourceEvent}
	for _, src := range sources {
		res, err := p.RedactString(context.Background(), src, payload)
		if err != nil {
			t.Fatalf("RedactString(%s) failed: %v", src, err)
		}
		if !utf8.ValidString(res.Text) {
			t.Fatalf("output for %s is not valid UTF-8", src)
		}
		mustNotLeak := []string{
			envLong, envShort, ghTok, apiKey, awsKey, jwtTok,
			"bearer_secret_token_987654321",
			"header_api_key_secret_12345",
			"session_id=abc123def456",
			"topsecretpass",
			"my_inline_password_1234",
			"MIIEpAIBAAKCAQEAsecretline1234567890",
			"MHcCAQEEIAbcdefghijklmnopqrstuvwxyz1234567890",
		}
		for _, secret := range mustNotLeak {
			if strings.Contains(res.Text, secret) {
				t.Errorf("source %s leaked secret %q in output:\n%s", src, secret, res.Text)
			}
		}
		if !strings.Contains(res.Text, "normal log line after") {
			t.Errorf("source %s over-redacted normal text after truncated PEM", src)
		}
		if res.Stats.Source != src || res.Stats.TotalMatches == 0 ||
			res.Stats.EnvValueMatches < 2 || res.Stats.PatternMatches == 0 ||
			res.Stats.BytesScanned != int64(len(payload)) || res.Stats.BytesRedacted == 0 {
			t.Errorf("unexpected audit stats for %s: %+v", src, res.Stats)
		}
		statsJSON, err := json.Marshal(res.Stats)
		if err != nil {
			t.Fatalf("marshal stats: %v", err)
		}
		for _, secret := range mustNotLeak {
			if strings.Contains(string(statsJSON), secret) {
				t.Fatalf("AuditStats leaked secret %q in %s", secret, string(statsJSON))
			}
		}
	}
}

func TestUTF8SafetyAndCrashDumpBinaryBytes(t *testing.T) {
	utf8Secret := "密钥_secret_αβγ_2026"
	p, err := NewPipeline(Config{
		ExplicitSecrets: []string{utf8Secret},
	})
	if err != nil {
		t.Fatalf("NewPipeline failed: %v", err)
	}

	input := "日志前缀🚀" + utf8Secret + "结尾中文🎉 ghp_1234567890abcdefghijklmnop 🔥"
	res, err := p.RedactString(context.Background(), SourceExperimentLog, input)
	if err != nil {
		t.Fatalf("RedactString failed: %v", err)
	}
	if !utf8.ValidString(res.Text) {
		t.Fatal("redacted output is invalid UTF-8")
	}
	if !strings.Contains(res.Text, "日志前缀🚀") || !strings.Contains(res.Text, "结尾中文🎉") || !strings.Contains(res.Text, "🔥") {
		t.Fatalf("multi-byte UTF-8 context corrupted: %q", res.Text)
	}
	if strings.Contains(res.Text, utf8Secret) || strings.Contains(res.Text, "ghp_") {
		t.Fatalf("secret leaked in UTF-8 text: %q", res.Text)
	}

	rawCrash := append([]byte{0xff, 0xfe}, []byte("crash Authorization: Bearer secret_crash_tok_9999 ")...)
	rawCrash = append(rawCrash, 0xc3, 0x28)
	bRes, err := p.RedactBytes(context.Background(), SourceCrashDump, rawCrash)
	if err != nil {
		t.Fatalf("RedactBytes failed: %v", err)
	}
	if !utf8.Valid(bRes.Data) {
		t.Fatal("crash dump output must be valid UTF-8")
	}
	if !bRes.Stats.UTF8Sanitized {
		t.Fatal("expected UTF8Sanitized=true for malformed byte stream")
	}
	if strings.Contains(string(bRes.Data), "secret_crash_tok_9999") {
		t.Fatalf("crash dump leaked bearer token: %q", string(bRes.Data))
	}
}

func TestRedactEventFieldsAndValidation(t *testing.T) {
	p, err := NewPipeline(Config{
		InjectedEnv: map[string]string{"DB_PASSWORD": "db_prod_password_7788"},
	})
	if err != nil {
		t.Fatalf("NewPipeline failed: %v", err)
	}

	fields := map[string]string{
		"message": "connected with db_prod_password_7788",
		"header":  "Authorization: Basic dXNlcjpwYXNzMTIzNDU=",
		"safe":    "status=ok",
	}
	out, stats, err := p.RedactEventFields(context.Background(), fields)
	if err != nil {
		t.Fatalf("RedactEventFields failed: %v", err)
	}
	if strings.Contains(out["message"], "db_prod_password_7788") {
		t.Fatalf("event field leaked env password: %q", out["message"])
	}
	if strings.Contains(out["header"], "dXNlcjpwYXNzMTIzNDU=") {
		t.Fatalf("event field leaked auth header: %q", out["header"])
	}
	if out["safe"] != "status=ok" {
		t.Fatalf("safe field altered: %q", out["safe"])
	}
	if stats.Source != SourceEvent || stats.TotalMatches != 2 {
		t.Fatalf("unexpected event audit stats: %+v", stats)
	}

	if _, err := p.RedactString(context.Background(), SourceKind("unknown"), "hi"); !errors.Is(err, ErrInvalidSource) {
		t.Fatalf("expected ErrInvalidSource, got %v", err)
	}

	if _, err := NewPipeline(Config{CustomRules: []PatternRule{{Name: ""}}}); !errors.Is(err, ErrInvalidPatternRule) {
		t.Fatalf("expected ErrInvalidPatternRule, got %v", err)
	}
}

func TestSecurityAuditRegressionsRedaction(t *testing.T) {
	p, err := NewPipeline(Config{
		InjectedEnv: map[string]string{"PARTIAL_TOKEN": "suffix_9999"},
	})
	if err != nil {
		t.Fatalf("NewPipeline failed: %v", err)
	}
	partialInput := "Cookie: session=REAL_SECRET_9999; k=suffix_9999\nAuthorization: Bearer real_secret_suffix_9999"
	res, err := p.RedactString(context.Background(), SourceStdout, partialInput)
	if err != nil {
		t.Fatalf("RedactString failed: %v", err)
	}
	for _, leaked := range []string{"REAL_SECRET_9999", "real_secret_", "suffix_9999"} {
		if strings.Contains(res.Text, leaked) {
			t.Fatalf("partial redaction bypass leaked %q in %q", leaked, res.Text)
		}
	}

	jsonPayload := `{"password": "prod_password_9999", "Authorization": "Bearer json_bearer_tok_9999", ` +
		`"x-api-key": "json_api_key_9999", "Cookie": "sid=json_cookie_9999"}`
	jRes, err := p.RedactString(context.Background(), SourceEvent, jsonPayload)
	if err != nil {
		t.Fatalf("RedactString JSON failed: %v", err)
	}
	for _, leaked := range []string{"prod_password_9999", "json_bearer_tok_9999", "json_api_key_9999", "json_cookie_9999"} {
		if strings.Contains(jRes.Text, leaked) {
			t.Fatalf("JSON secret %q leaked in %q", leaked, jRes.Text)
		}
	}

	dsnPayload := strings.Join([]string{
		"postgres://dbuser:pg_secret_123@db.internal:5432/prod",
		"redis://:redis_secret_456@127.0.0.1:6379/0",
		"mongodb+srv://admin:mongo_secret_789@cluster.example.net/app",
		"amqp://guest:amqp_secret_000@mq.local:5672/",
	}, "\n")
	dRes, err := p.RedactString(context.Background(), SourceExperimentLog, dsnPayload)
	if err != nil {
		t.Fatalf("RedactString DSN failed: %v", err)
	}
	for _, leaked := range []string{"pg_secret_123", "redis_secret_456", "mongo_secret_789", "amqp_secret_000"} {
		if strings.Contains(dRes.Text, leaked) {
			t.Fatalf("DSN secret %q leaked in %q", leaked, dRes.Text)
		}
	}
}

func TestIsSensitiveEnvKeyAndDefaultPatternRules(t *testing.T) {
	sensitive := []string{
		"OPENAI_API_KEY", "SIGNING_KEY", "DB_CONN_STR", "SLACK_WEBHOOK_URL",
		"CSRF_TOKEN", "DB_PASS", "DB_PWD", "SENTRY_DSN", "TLS_CERT", "apiKey",
		"x-api-key", "JWT", "SSH_PRIVATE",
	}
	for _, k := range sensitive {
		if !IsSensitiveEnvKey(k) {
			t.Errorf("IsSensitiveEnvKey(%q) = false, want true", k)
		}
	}
	benign := []string{
		"", "PATH", "HOME", "PWD", "OLDPWD", "MONKEY", "KEYBOARD_LAYOUT",
		"COMPASS_DIR", "CONCERT_MODE", "NEOWARP_MODE", "SAFE_PATH",
	}
	for _, k := range benign {
		if IsSensitiveEnvKey(k) {
			t.Errorf("IsSensitiveEnvKey(%q) = true, want false", k)
		}
	}

	rules := DefaultPatternRules()
	if len(rules) == 0 {
		t.Fatal("DefaultPatternRules returned empty slice")
	}
	origName := rules[0].Name
	rules[0].Name = "mutated"
	if DefaultPatternRules()[0].Name != origName {
		t.Fatal("DefaultPatternRules returned aliased slice")
	}

	p, err := NewPipeline(Config{})
	if err != nil {
		t.Fatalf("NewPipeline: %v", err)
	}
	sample := "gl=glpat-CanaryGitLabToken123456 hf=hf_CanaryHuggingFace1234567890"
	res, err := p.RedactString(context.Background(), SourceEvent, sample)
	if err != nil {
		t.Fatalf("RedactString: %v", err)
	}
	for _, secret := range []string{"glpat-CanaryGitLabToken123456", "hf_CanaryHuggingFace1234567890"} {
		if strings.Contains(res.Text, secret) {
			t.Fatalf("leaked %q in %q", secret, res.Text)
		}
	}
}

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
	bearerSecret := "opaque_bearer_secret_9988776655"
	p, err := NewPipeline(Config{
		InjectedEnv: map[string]string{
			"KEY_SECRET": "secret_inside_map_key_4455",
		},
	})
	if err != nil {
		t.Fatalf("NewPipeline: %v", err)
	}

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

	badJSON := []byte(`{"token": "ghp_1234567890abcdefghijklmnopqrstuvwxyz", broken`)
	redBad, badStats, err := p.RedactJSON(ctx, SourceEvent, badJSON)
	if err != nil {
		t.Fatalf("RedactJSON fallback: %v", err)
	}
	if strings.Contains(string(redBad), "ghp_") || badStats.TotalMatches == 0 {
		t.Fatalf("malformed JSON fallback leaked secret: %q stats=%+v", string(redBad), badStats)
	}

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

	rawCrash := append([]byte{0xff, 0xfe}, []byte("panic: Authorization: Bearer crash_tok_8888 ")...)
	crashRes, err := p.RedactCrashDump(ctx, rawCrash)
	if err != nil {
		t.Fatalf("RedactCrashDump: %v", err)
	}
	if !utf8.Valid(crashRes.Data) || !crashRes.Stats.UTF8Sanitized ||
		strings.Contains(string(crashRes.Data), "crash_tok_8888") {
		t.Fatalf("unexpected crash dump redaction: %q stats=%+v", string(crashRes.Data), crashRes.Stats)
	}

	agg := NewAuditAggregator()
	agg.Record(res.Stats)
	agg.Record(expStats)
	agg.Record(crashRes.Stats)
	bySrc := agg.BySource()
	if len(bySrc) != 3 || agg.Total().TotalMatches != res.Stats.TotalMatches+expStats.TotalMatches+crashRes.Stats.TotalMatches {
		t.Fatalf("unexpected aggregator totals: total=%+v bySrc=%+v", agg.Total(), bySrc)
	}
}

func TestRedactAuditRegressionsSpoofedEscapedDigestAndStreaming(t *testing.T) {
	ctx := context.Background()
	p, err := NewPipeline(Config{
		InjectedEnv: map[string]string{
			"DB_PASS": "pg,secret;998877",
		},
	})
	if err != nil {
		t.Fatalf("NewPipeline: %v", err)
	}

	byteCases := []struct {
		name        string
		input       string
		mustNotLeak []string
		expectJSON  bool
		viaJSON     bool
		viaEvent    bool
		eventField  string
	}{
		{
			name:        "spoofed_redacted_json_key",
			input:       `{"password":"[REDACTED:REAL_PW_9911]"}`,
			mustNotLeak: []string{"REAL_PW_9911"},
			expectJSON:  true,
			viaJSON:     true,
		},
		{
			name:        "spoofed_framed_json_key",
			input:       `{"password":"[REDACTED:a]RAW_BYPASS_XYZ[REDACTED:b]"}`,
			mustNotLeak: []string{"RAW_BYPASS_XYZ"},
			expectJSON:  true,
			viaJSON:     true,
		},
		{
			name:        "spoofed_framed_event_field",
			input:       "[REDACTED:a]RAW_EVENT_XYZ[REDACTED:b]",
			mustNotLeak: []string{"RAW_EVENT_XYZ"},
			viaEvent:    true,
			eventField:  "api_key",
		},
		{
			name:        "spoofed_redacted_cookie",
			input:       `Cookie: [REDACTED:x]; session=REAL_COOKIE_SECRET_7766; end=]`,
			mustNotLeak: []string{"REAL_COOKIE_SECRET_7766"},
		},
		{
			name:        "escaped_json_auth_and_api_key",
			input:       `err="{\"Authorization\": \"Bearer ESC_BEARER_5544\", \"x-api-key\": \"ESC_APIKEY_3322\"}"`,
			mustNotLeak: []string{"ESC_BEARER_5544", "ESC_APIKEY_3322"},
		},
		{
			name:        "cookie_json_with_escaped_quote",
			input:       `{"Cookie": "a=\"1\"; session=COOKIE_AFTER_ESC_4433"}`,
			mustNotLeak: []string{"COOKIE_AFTER_ESC_4433"},
			expectJSON:  true,
		},
		{
			name:        "digest_auth_header",
			input:       `Authorization: Digest username="admin", realm="api", response="DIGEST_SECRET_889900"`,
			mustNotLeak: []string{"DIGEST_SECRET_889900"},
		},
		{
			name:        "digest_auth_json",
			input:       `{"Authorization": "Digest username=\"admin\", response=\"DIGEST_JSON_7766\"", "ok": true}`,
			mustNotLeak: []string{"DIGEST_JSON_7766"},
			expectJSON:  true,
		},
	}

	for _, tc := range byteCases {
		t.Run(tc.name, func(t *testing.T) {
			var out string
			switch {
			case tc.viaJSON:
				b, _, err := p.RedactJSON(ctx, SourceEvent, []byte(tc.input))
				if err != nil {
					t.Fatalf("RedactJSON: %v", err)
				}
				out = string(b)
			case tc.viaEvent:
				res, err := p.RedactEventPayload(ctx, "auth.login", map[string]string{tc.eventField: tc.input}, nil)
				if err != nil {
					t.Fatalf("RedactEventPayload: %v", err)
				}
				out = res.Fields[tc.eventField]
			default:
				res, err := p.RedactBytes(ctx, SourceStdout, []byte(tc.input))
				if err != nil {
					t.Fatalf("RedactBytes: %v", err)
				}
				out = string(res.Data)
			}
			if tc.expectJSON && !json.Valid([]byte(out)) {
				t.Fatalf("output is not valid JSON: %s", out)
			}
			for _, secret := range tc.mustNotLeak {
				if strings.Contains(out, secret) {
					t.Fatalf("leaked %q in %s", secret, out)
				}
			}
		})
	}

	t.Run("stream_oversize_pem_suppresses_body_and_preserves_trailing", func(t *testing.T) {
		var dst bytes.Buffer
		sw, err := p.NewStreamWriter(&dst, SourceStdout, StreamWriterOptions{MaxBufferBytes: 256, OverlapBytes: 32})
		if err != nil {
			t.Fatalf("NewStreamWriter: %v", err)
		}
		var sb strings.Builder
		sb.WriteString("-----BEGIN RSA PRIVATE KEY-----\n")
		for i := 0; i < 6; i++ {
			sb.WriteString(strings.Repeat("A", 64) + "\n")
		}
		sb.WriteString("MIIEPEMTAILSECRETMARKER6677ABCDEF0123456789\n")
		sb.WriteString("-----END RSA PRIVATE KEY-----\n")
		sb.WriteString("after-pem-safe-line\n")
		raw := []byte(sb.String())
		for i := 0; i < len(raw); i += 32 {
			end := i + 32
			if end > len(raw) {
				end = len(raw)
			}
			if _, err := sw.Write(raw[i:end]); err != nil {
				t.Fatalf("Write: %v", err)
			}
		}
		if err := sw.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		out := dst.String()
		for _, bad := range []string{"PEMTAILSECRETMARKER6677", "END RSA PRIVATE KEY", strings.Repeat("A", 32)} {
			if strings.Contains(out, bad) {
				t.Fatalf("oversize PEM leaked %q in %q", bad, out)
			}
		}
		if !strings.Contains(out, "[REDACTED:PRIVATE_KEY]") || !strings.Contains(out, "after-pem-safe-line") {
			t.Fatalf("unexpected oversize PEM output: %q", out)
		}
	})

	streamCases := []struct {
		name        string
		maxBuf      int
		overlap     int
		chunkSize   int
		payload     string
		mustNotLeak []string
	}{
		{
			name:        "newline_free_comma_semicolon_env_secret",
			maxBuf:      128,
			overlap:     32,
			chunkSize:   256,
			payload:     strings.Repeat("x", 92) + "pg,secret;998877" + strings.Repeat("y", 40),
			mustNotLeak: []string{"pg,secret;998877", "secret;998877"},
		},
		{
			name:        "newline_free_straddling_sk_proj_key",
			maxBuf:      160,
			overlap:     40,
			chunkSize:   16,
			payload:     strings.Repeat("x", 100) + "sk-" + "proj-ABCDEFGHIJKLMNOPQRSTUVWXYZ1234567890abcd" + strings.Repeat("y", 40),
			mustNotLeak: []string{"ABCDEFGHIJKLMNOPQRSTUVWXYZ123456", "sk-" + "proj-"},
		},
		{
			name:      "newline_free_long_jwt_over_overlap",
			maxBuf:    256,
			overlap:   64,
			chunkSize: 64,
			payload: strings.Repeat("z", 120) +
				"eyJ" + strings.Repeat("A", 40) + ".eyJ" + strings.Repeat("B", 50) +
				"JWTPAYLOADSECRET1122." + strings.Repeat("C", 40) + strings.Repeat("w", 120),
			mustNotLeak: []string{"JWTPAYLOADSECRET1122"},
		},
	}

	for _, tc := range streamCases {
		t.Run(tc.name, func(t *testing.T) {
			var dst bytes.Buffer
			sw, err := p.NewStreamWriter(&dst, SourceStdout, StreamWriterOptions{
				MaxBufferBytes: tc.maxBuf,
				OverlapBytes:   tc.overlap,
			})
			if err != nil {
				t.Fatalf("NewStreamWriter: %v", err)
			}
			raw := []byte(tc.payload)
			for i := 0; i < len(raw); i += tc.chunkSize {
				end := i + tc.chunkSize
				if end > len(raw) {
					end = len(raw)
				}
				if _, err := sw.Write(raw[i:end]); err != nil {
					t.Fatalf("Write: %v", err)
				}
			}
			if err := sw.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			out := dst.String()
			for _, bad := range tc.mustNotLeak {
				if strings.Contains(out, bad) {
					t.Fatalf("stream %s leaked %q in %q", tc.name, bad, out)
				}
			}
		})
	}
}
