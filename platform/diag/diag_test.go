package diag

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestSecretSanitizerUTF8UTF16LEAndTokenPatterns(t *testing.T) {
	canaryUTF8 := "NW_CANARY_EXACT_SECRET_88421"
	canaryWide := "NW_CANARY_WIDE_TOKEN_99317"
	canaryCJK := "秘密令牌_CANARY_7721"

	san := NewSecretSanitizer(canaryUTF8, canaryWide, canaryCJK)

	sample := strings.Join([]string{
		"exact=" + canaryUTF8,
		"openai=sk-proj-TestCanaryOpenAIKey987654321",
		"ghp=ghp_CanaryGitHubPersonalToken12345678",
		"gho=gho_CanaryGitHubOAuthToken87654321",
		"aws=AKIAIOSFODNN7EXAMPLE",
		"auth=Bearer eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.abc123def456",
		"ANTHROPIC_API_KEY=my-raw-anthropic-canary-val",
		"OPENAI_API_KEY=\"quoted-openai-canary-val\"",
		"dsn=postgres://admin:SuperSecretDbPass99@localhost:5432/neowarp",
		"harmless=C:\\dev\\NeoWarp\\main.go:42",
	}, "\n")

	cleaned := san.SanitizeText(sample)
	mustNotContain := []string{
		canaryUTF8,
		"sk-proj-TestCanaryOpenAIKey987654321",
		"ghp_CanaryGitHubPersonalToken12345678",
		"gho_CanaryGitHubOAuthToken87654321",
		"AKIAIOSFODNN7EXAMPLE",
		"eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9",
		"my-raw-anthropic-canary-val",
		"quoted-openai-canary-val",
		"SuperSecretDbPass99",
	}
	for _, secret := range mustNotContain {
		if strings.Contains(cleaned, secret) {
			t.Errorf("SanitizeText leaked secret %q in:\n%s", secret, cleaned)
		}
	}
	if !strings.Contains(cleaned, "harmless=C:\\dev\\NeoWarp\\main.go:42") {
		t.Errorf("SanitizeText unexpectedly corrupted harmless diagnostic path:\n%s", cleaned)
	}

	if twice := san.SanitizeText(cleaned); twice != cleaned {
		t.Fatalf("SanitizeText is not idempotent:\nfirst:  %s\nsecond: %s", cleaned, twice)
	}

	var rawBuf bytes.Buffer
	rawBuf.WriteString("MDMP")
	rawBuf.Write([]byte{0x93, 0xA7, 0x00, 0x00})
	rawBuf.WriteString("prefix-")
	rawBuf.WriteString(canaryUTF8)
	rawBuf.WriteByte(0x00)
	rawBuf.Write(EncodeUTF16LE("ENV=" + canaryWide))
	rawBuf.Write([]byte{0x00, 0x00})
	rawBuf.Write(EncodeUTF16LE(canaryCJK))
	rawBuf.Write([]byte{0x00, 0x00})
	rawBuf.Write(EncodeUTF16LE("Bearer CanaryWideBearerToken123456"))
	rawBuf.Write([]byte{0x00, 0x00})
	rawBuf.Write(EncodeUTF16LE("sk-wideCanaryPattern99887766"))
	rawBuf.Write([]byte{0x00, 0x00})

	sanitizedBytes := san.SanitizeBytes(rawBuf.Bytes())
	canaries := []string{
		canaryUTF8,
		canaryWide,
		canaryCJK,
		"CanaryWideBearerToken123456",
		"sk-wideCanaryPattern99887766",
	}
	if leaks := countCanaryLeaks(sanitizedBytes, canaries); leaks != 0 {
		t.Fatalf("SanitizeBytes leaked %d UTF-8/UTF-16LE canary occurrences", leaks)
	}

	inPlace := append([]byte(nil), rawBuf.Bytes()...)
	origLen := len(inPlace)
	hits := san.ScrubBytesInPlace(inPlace)
	if hits == 0 {
		t.Fatal("ScrubBytesInPlace reported 0 hits on buffer with 5 canaries")
	}
	if len(inPlace) != origLen {
		t.Fatalf("ScrubBytesInPlace changed length: got %d, want %d", len(inPlace), origLen)
	}
	if !bytes.HasPrefix(inPlace, []byte("MDMP")) {
		t.Fatal("ScrubBytesInPlace corrupted MDMP header")
	}
	if leaks := countCanaryLeaks(inPlace, canaries); leaks != 0 {
		t.Fatalf("ScrubBytesInPlace leaked %d UTF-8/UTF-16LE canary occurrences", leaks)
	}
}

func TestFileReporterRecordPanicAndZeroLeak(t *testing.T) {
	dataDir := t.TempDir()
	fixedNow := time.Date(2026, 12, 12, 6, 0, 0, 0, time.UTC)

	envCanary := "NW_ENV_CANARY_RAW_551234"
	bearerCanary := "neowarp_canary_bearer_token_9911"
	fakeEnv := []string{
		"PATH=/usr/bin",
		"NEOWARP_MODE=desktop",
		"ANTHROPIC_API_KEY=" + envCanary,
		"GITHUB_TOKEN=ghp_CanaryRepoToken9988776655",
		"CUSTOM_NOTE=Authorization: Bearer " + bearerCanary,
	}

	reporter, err := NewFileReporter(
		dataDir,
		WithAppVersion("1.0.0-alpha.1"),
		WithEnvProvider(func() []string { return fakeEnv }),
		WithClock(func() time.Time { return fixedNow }),
	)
	if err != nil {
		t.Fatalf("NewFileReporter: %v", err)
	}

	wantCrashDir := filepath.Join(dataDir, CrashesSubdirName)
	if reporter.CrashDir() != wantCrashDir {
		t.Fatalf("CrashDir() = %q, want %q", reporter.CrashDir(), wantCrashDir)
	}

	panicMsg := "unexpected panic with leaked key " + envCanary + " and sk-panicCanaryKey123456789"
	fakeStack := []byte("goroutine 1 [running]:\nmain.crash(" + envCanary + ")\n\tmain.go:42\n")

	report, err := reporter.RecordPanic(context.Background(), panicMsg, fakeStack)
	if err != nil {
		t.Fatalf("RecordPanic: %v", err)
	}
	if report.Kind != CrashKindGoPanic || !report.Sanitized {
		t.Fatalf("unexpected report metadata: %+v", report)
	}
	if report.AppVersion != "1.0.0-alpha.1" || report.OS != runtime.GOOS || report.Arch != runtime.GOARCH {
		t.Fatalf("unexpected platform metadata: %+v", report)
	}
	if report.Environment["ANTHROPIC_API_KEY"] != RedactedPlaceholder {
		t.Fatalf("expected ANTHROPIC_API_KEY redacted, got %q", report.Environment["ANTHROPIC_API_KEY"])
	}
	if report.Environment["NEOWARP_MODE"] != "desktop" {
		t.Fatalf("expected harmless env key preserved, got %q", report.Environment["NEOWARP_MODE"])
	}

	entries, err := os.ReadDir(reporter.CrashDir())
	if err != nil {
		t.Fatalf("ReadDir crash dir: %v", err)
	}
	if len(entries) != 1 || !strings.HasSuffix(entries[0].Name(), ".json") {
		t.Fatalf("expected 1 JSON report file, got %d entries", len(entries))
	}

	diskPath := filepath.Join(reporter.CrashDir(), entries[0].Name())
	rawDisk, err := os.ReadFile(diskPath)
	if err != nil {
		t.Fatalf("read persisted crash report: %v", err)
	}
	canaries := []string{
		envCanary,
		"ghp_CanaryRepoToken9988776655",
		bearerCanary,
		"sk-panicCanaryKey123456789",
	}
	if leaks := countCanaryLeaks(rawDisk, canaries); leaks != 0 {
		t.Fatalf("persisted crash report leaked %d secrets:\n%s", leaks, string(rawDisk))
	}

	var decoded CrashReport
	if err := json.Unmarshal(rawDisk, &decoded); err != nil {
		t.Fatalf("unmarshal persisted report: %v", err)
	}
	if decoded.ID != report.ID || !decoded.Sanitized || decoded.Kind != CrashKindGoPanic {
		t.Fatalf("persisted report mismatch: %+v", decoded)
	}

	if _, err := reporter.WriteReport(context.Background(), CrashReport{Kind: CrashKind("bogus")}); !errors.Is(err, ErrInvalidCrashKind) {
		t.Fatalf("expected ErrInvalidCrashKind, got %v", err)
	}
}

func TestNativeCrashHandlerSmoke(t *testing.T) {
	reporter, err := NewFileReporter(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileReporter: %v", err)
	}

	if runtime.GOOS == "windows" {
		if !NativeHandlerSupported() {
			t.Fatal("expected NativeHandlerSupported() == true on Windows")
		}
	} else {
		if NativeHandlerSupported() {
			t.Fatalf("expected NativeHandlerSupported() == false on %s", runtime.GOOS)
		}
	}

	cleanup1, err := reporter.InstallNativeHandler()
	if err != nil {
		t.Fatalf("InstallNativeHandler #1: %v", err)
	}
	if cleanup1 == nil {
		t.Fatal("expected non-nil cleanup function")
	}

	if runtime.GOOS == "windows" {
		if !hasActiveNativeHandler() {
			t.Fatal("expected active native handler after InstallNativeHandler on Windows")
		}

		growTestGoroutineStack(48)
		recovered := false
		func() {
			defer func() {
				if r := recover(); r != nil {
					recovered = true
				}
			}()
			var p *int
			_ = *p
		}()
		if !recovered {
			t.Fatal("Go nil-pointer panic was not recovered while native VEH handler was active")
		}

		cleanup2, err := reporter.InstallNativeHandler()
		if err != nil {
			t.Fatalf("InstallNativeHandler #2: %v", err)
		}
		cleanup2()
		cleanup2()
		if !hasActiveNativeHandler() {
			t.Fatal("expected outer native handler to remain active after inner cleanup")
		}
	}

	cleanup1()
	cleanup1()

	if runtime.GOOS == "windows" {
		if hasActiveNativeHandler() {
			t.Fatal("expected no active native handler after final cleanup")
		}

		cleanup3, err := reporter.InstallNativeHandler()
		if err != nil {
			t.Fatalf("re-install after uninstall: %v", err)
		}
		cleanup3()

		canary := "NW_DUMP_CANARY_SECRET_44190"
		t.Setenv("NEOWARP_DUMP_CANARY_API_KEY", canary)
		san := NewSecretSanitizer(canary)
		dumpPath := filepath.Join(reporter.CrashDir(), "smoke-self.dmp")
		if err := os.MkdirAll(reporter.CrashDir(), 0o700); err != nil {
			t.Fatalf("mkdir crash dir: %v", err)
		}
		nBytes, err := writeSelfMinidump(dumpPath, san, os.Environ())
		if err != nil {
			t.Fatalf("writeSelfMinidump: %v", err)
		}
		if nBytes <= 0 {
			t.Fatalf("expected non-empty minidump, got %d bytes", nBytes)
		}
		rawDump, err := os.ReadFile(dumpPath)
		if err != nil {
			t.Fatalf("read minidump: %v", err)
		}
		if !bytes.HasPrefix(rawDump, []byte("MDMP")) {
			t.Fatalf("minidump missing MDMP signature, got %x", rawDump[:min(len(rawDump), 8)])
		}
		if leaks := countCanaryLeaks(rawDump, []string{canary}); leaks != 0 {
			t.Fatalf("minidump leaked %d UTF-8/UTF-16LE occurrences of canary secret", leaks)
		}
	}
}

func TestNativeVEHSubprocessCaptureAndZeroLeak(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows-only native VEH capture test")
	}

	const envFlag = "NEOWARP_DIAG_VEH_CHILD"
	const envDir = "NEOWARP_DIAG_VEH_DIR"
	if os.Getenv(envFlag) == "1" {
		suppressWindowsErrorDialogsForTest()
		reporter, err := NewFileReporter(
			os.Getenv(envDir),
			WithAppVersion("1.0.0-test"),
			WithTerminateOnNativeCrash(true),
		)
		if err != nil {
			t.Fatalf("child NewFileReporter: %v", err)
		}
		cleanup, err := reporter.InstallNativeHandler()
		if err != nil {
			t.Fatalf("child InstallNativeHandler: %v", err)
		}
		defer cleanup()
		raiseNativeAVForTest()
		t.Fatal("raiseNativeAVForTest returned unexpectedly")
		return
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	dataDir := t.TempDir()
	canaries := map[string]string{
		"NEOWARP_CANARY_API_KEY": "sk-vehChildCanarySecretKey123456",
		"GITHUB_TOKEN":           "ghp_VehChildCanaryToken99887766",
		"AWS_SECRET_ACCESS_KEY":  "NW_VEH_CHILD_RAW_CANARY_774411",
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestNativeVEHSubprocessCaptureAndZeroLeak$")
	env := append([]string(nil), os.Environ()...)
	env = append(env, envFlag+"=1", envDir+"="+dataDir)
	for k, v := range canaries {
		env = append(env, k+"="+v)
	}
	cmd.Env = env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	if runErr == nil {
		t.Fatal("expected VEH child process to exit with native access violation code")
	}
	if cmd.ProcessState == nil || uint32(cmd.ProcessState.ExitCode()) != 0xC0000005 {
		t.Fatalf("expected child exit 0xC0000005, got %v (stderr=%q)", cmd.ProcessState, stderr.String())
	}

	crashDir := filepath.Join(dataDir, CrashesSubdirName)
	entries, err := os.ReadDir(crashDir)
	if err != nil {
		t.Fatalf("ReadDir crashDir: %v", err)
	}
	var jsonPath, dmpPath string
	for _, e := range entries {
		switch filepath.Ext(e.Name()) {
		case ".json":
			jsonPath = filepath.Join(crashDir, e.Name())
		case ".dmp":
			dmpPath = filepath.Join(crashDir, e.Name())
		}
	}
	if jsonPath == "" || dmpPath == "" {
		t.Fatalf("expected both .json report and .dmp minidump in %s, found %v", crashDir, entries)
	}

	rawJSON, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatalf("read native crash json: %v", err)
	}
	var report CrashReport
	if err := json.Unmarshal(rawJSON, &report); err != nil {
		t.Fatalf("unmarshal native crash json: %v", err)
	}
	if report.Kind != CrashKindNativeAV || report.ExceptionCode != 0xC0000005 || !report.Sanitized {
		t.Fatalf("unexpected native crash report: %+v", report)
	}
	if report.MinidumpPath != dmpPath {
		t.Fatalf("report MinidumpPath = %q, want %q", report.MinidumpPath, dmpPath)
	}

	rawDump, err := os.ReadFile(dmpPath)
	if err != nil {
		t.Fatalf("read native minidump: %v", err)
	}
	if !bytes.HasPrefix(rawDump, []byte("MDMP")) {
		t.Fatalf("native minidump missing MDMP header")
	}

	canaryVals := make([]string, 0, len(canaries))
	for _, v := range canaries {
		canaryVals = append(canaryVals, v)
	}
	if leaks := countCanaryLeaks(rawJSON, canaryVals); leaks != 0 {
		t.Fatalf("native crash report leaked %d secrets:\n%s", leaks, string(rawJSON))
	}
	if leaks := countCanaryLeaks(rawDump, canaryVals); leaks != 0 {
		t.Fatalf("native minidump leaked %d UTF-8/UTF-16LE secrets", leaks)
	}
}

func countCanaryLeaks(data []byte, secrets []string) int {
	leaks := 0
	for _, s := range secrets {
		if bytes.Contains(data, []byte(s)) {
			leaks++
		}
		if bytes.Contains(data, EncodeUTF16LE(s)) {
			leaks++
		}
	}
	return leaks
}

func TestSecretSanitizerCustomPatternsAndToggle(t *testing.T) {
	san := NewSecretSanitizer()
	if err := san.SetCustomPatterns([]string{`CORP_KEY_[0-9]{4}`, `[invalid`}); err == nil {
		t.Fatal("expected error for invalid regex pattern")
	}
	if got := san.SanitizeText("token=CORP_KEY_1234 ok"); got != "token=[REDACTED] ok" {
		t.Fatalf("custom pattern redaction failed: got %q", got)
	}
	san.SetEnabled(false)
	if got := san.SanitizeText("token=CORP_KEY_1234 ok"); got != "token=CORP_KEY_1234 ok" {
		t.Fatalf("disabled sanitizer should pass through text, got %q", got)
	}
}

func TestDiagReusesCanonicalEnvSensitivityAndPatterns(t *testing.T) {
	for _, k := range []string{"SIGNING_KEY", "DB_CONN_STR", "WEBHOOK_URL", "CSRF_SECRET", "SENTRY_DSN"} {
		if !IsSensitiveEnvKey(k) {
			t.Errorf("IsSensitiveEnvKey(%q) = false, want true", k)
		}
	}
	for _, k := range []string{"MONKEY", "KEYBOARD_LAYOUT", "PWD", "PATH"} {
		if IsSensitiveEnvKey(k) {
			t.Errorf("IsSensitiveEnvKey(%q) = true, want false", k)
		}
	}

	san := NewSecretSanitizer()
	truncPEM := "-----BEGIN EC PRIVATE KEY-----\nMHcCAQEEIAbcdefghijklmnopqrstuvwxyz1234567890\nnormal tail"
	out := san.SanitizeText(truncPEM + "\ngl=glpat-DiagGitLabCanary12345 hf=hf_DiagHuggingFace123456789")
	for _, leak := range []string{"MHcCAQEEIAbcdefghijklmnopqrstuvwxyz1234567890", "glpat-DiagGitLabCanary12345", "hf_DiagHuggingFace123456789"} {
		if strings.Contains(out, leak) {
			t.Fatalf("SanitizeText leaked %q in %q", leak, out)
		}
	}
	if !strings.Contains(out, RedactedPlaceholder) || !strings.Contains(out, "normal tail") {
		t.Fatalf("unexpected sanitized output: %q", out)
	}
}

func TestCrashReportContract(t *testing.T) {
	if !CrashKindGoPanic.Valid() || !CrashKindNativeAV.Valid() || CrashKind("other").Valid() {
		t.Fatal("CrashKind.Valid must accept go_panic and native_av only")
	}

	orig := CrashReport{
		ID:            "crash-001",
		Kind:          CrashKindNativeAV,
		Timestamp:     time.Date(2026, 12, 12, 1, 0, 0, 0, time.UTC),
		OS:            "windows",
		Arch:          "amd64",
		Message:       "access violation in ghostty-vt.dll",
		ExceptionCode: 0xC0000005,
		Module:        "ghostty-vt.dll",
		MinidumpPath:  "crashes/crash-001.dmp",
		Environment:   map[string]string{"PATH": "[REDACTED]"},
		Sanitized:     true,
	}

	raw, err := json.Marshal(orig)
	if err != nil {
		t.Fatalf("marshal CrashReport: %v", err)
	}
	var decoded CrashReport
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal CrashReport: %v", err)
	}
	if decoded.ID != orig.ID || decoded.Kind != orig.Kind ||
		decoded.ExceptionCode != orig.ExceptionCode ||
		decoded.MinidumpPath != orig.MinidumpPath || !decoded.Sanitized {
		t.Fatalf("CrashReport JSON round-trip mismatch:\n got: %+v\nwant: %+v", decoded, orig)
	}
}

func growTestGoroutineStack(depth int) {
	if depth <= 0 {
		return
	}
	var pad [1024]byte
	pad[0] = byte(depth)
	growTestGoroutineStack(depth - 1)
	runtime.KeepAlive(&pad)
}
