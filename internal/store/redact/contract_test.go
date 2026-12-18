package redact

import (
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
