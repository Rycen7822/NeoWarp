package diag

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"time"
)

const (
	// EnvDataDir overrides the default NeoWarp ADE local data directory.
	EnvDataDir = "NEOWARP_ADE_DATA_DIR"

	// DefaultDataDirName isolates ADE diagnostics from legacy Rust 0.2.x data.
	DefaultDataDirName = "neowarp-ade"

	// CrashesSubdirName is the isolated directory under dataDir storing reports.
	CrashesSubdirName = "crashes"
)

// ErrInvalidCrashKind is returned when WriteReport receives an unknown CrashKind.
var ErrInvalidCrashKind = errors.New("diag: invalid crash kind")

// ReporterOption customizes FileReporter construction.
type ReporterOption func(*FileReporter)

// WithCrashDir overrides the exact crash output directory instead of <dataDir>/crashes.
func WithCrashDir(dir string) ReporterOption {
	return func(r *FileReporter) {
		if trimmed := strings.TrimSpace(dir); trimmed != "" {
			r.crashDir = filepath.Clean(trimmed)
		}
	}
}

// WithSanitizer injects a custom Sanitizer implementation.
func WithSanitizer(s Sanitizer) ReporterOption {
	return func(r *FileReporter) {
		if s != nil {
			r.sanitizer = s
		}
	}
}

// WithAppVersion sets the application version recorded in crash reports.
func WithAppVersion(version string) ReporterOption {
	return func(r *FileReporter) {
		r.appVersion = strings.TrimSpace(version)
	}
}

// WithEnvProvider overrides os.Environ for collecting environment diagnostics.
func WithEnvProvider(fn func() []string) ReporterOption {
	return func(r *FileReporter) {
		if fn != nil {
			r.envProvider = fn
		}
	}
}

// WithClock overrides time.Now for deterministic timestamps in tests.
func WithClock(fn func() time.Time) ReporterOption {
	return func(r *FileReporter) {
		if fn != nil {
			r.now = fn
		}
	}
}

// WithTerminateOnNativeCrash controls whether the Windows native VEH handler
// terminates the process immediately after writing the minidump and JSON report.
func WithTerminateOnNativeCrash(terminate bool) ReporterOption {
	return func(r *FileReporter) {
		r.terminateOnNativeCrash = terminate
	}
}

// DefaultCrashDir resolves the isolated crash directory (<dataDir>/crashes),
// honoring NEOWARP_ADE_DATA_DIR or defaulting to <UserConfigDir>/neowarp-ade/crashes.
func DefaultCrashDir() (string, error) {
	if override := strings.TrimSpace(os.Getenv(EnvDataDir)); override != "" {
		return filepath.Join(filepath.Clean(override), CrashesSubdirName), nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("diag: resolve user config dir: %w", err)
	}
	return filepath.Join(base, DefaultDataDirName, CrashesSubdirName), nil
}

// FileReporter implements Reporter by writing sanitized JSON crash reports and
// platform native minidumps into an isolated <dataDir>/crashes/ directory.
type FileReporter struct {
	crashDir               string
	sanitizer              Sanitizer
	appVersion             string
	envProvider            func() []string
	now                    func() time.Time
	terminateOnNativeCrash bool
	seq                    atomic.Uint64
}

var _ Reporter = (*FileReporter)(nil)

// NewFileReporter creates a FileReporter storing diagnostics under
// <dataDir>/crashes/ (or DefaultCrashDir if dataDir is empty and WithCrashDir
// is not supplied).
func NewFileReporter(dataDir string, opts ...ReporterOption) (*FileReporter, error) {
	r := &FileReporter{
		sanitizer:   NewSecretSanitizer(),
		envProvider: os.Environ,
		now:         time.Now,
	}
	if trimmed := strings.TrimSpace(dataDir); trimmed != "" {
		r.crashDir = filepath.Join(filepath.Clean(trimmed), CrashesSubdirName)
	}
	for _, opt := range opts {
		if opt != nil {
			opt(r)
		}
	}
	if r.crashDir == "" {
		dir, err := DefaultCrashDir()
		if err != nil {
			return nil, err
		}
		r.crashDir = dir
	}
	if r.sanitizer == nil {
		r.sanitizer = NewSecretSanitizer()
	}
	if ss, ok := r.sanitizer.(*SecretSanitizer); ok && r.envProvider != nil {
		ss.RegisterEnvSecrets(r.envProvider())
	}
	return r, nil
}

// CrashDir returns the isolated directory where crash reports and minidumps are written.
func (r *FileReporter) CrashDir() string {
	return r.crashDir
}

// Sanitizer returns the active Sanitizer used by this reporter.
func (r *FileReporter) Sanitizer() Sanitizer {
	return r.sanitizer
}

// InstallNativeHandler registers the platform native unhandled-exception / VEH
// handler for FFI crash capture (Windows) or returns a no-op cleanup on other OSes.
func (r *FileReporter) InstallNativeHandler() (func(), error) {
	return installNativeHandler(r)
}

// RecordPanic captures a recovered Go panic value, stack trace, metadata, and
// sanitized environment into a structured JSON report under CrashDir.
func (r *FileReporter) RecordPanic(
	ctx context.Context,
	recovered any,
	stack []byte,
) (CrashReport, error) {
	if ctx != nil && ctx.Err() != nil {
		return CrashReport{}, ctx.Err()
	}
	if len(stack) == 0 {
		stack = debug.Stack()
	}

	ts := r.now().UTC()
	envEntries := r.collectEnviron()
	report := CrashReport{
		ID:          r.nextCrashID("panic", ts),
		Kind:        CrashKindGoPanic,
		Timestamp:   ts,
		AppVersion:  r.appVersion,
		OS:          runtime.GOOS,
		Arch:        runtime.GOARCH,
		Message:     formatRecovered(recovered),
		StackTrace:  string(stack),
		Environment: environToMap(envEntries),
	}

	sanitized := r.sanitizeReport(report, envEntries)
	if _, err := r.writeSanitizedReport(ctx, sanitized); err != nil {
		return sanitized, err
	}
	return sanitized, nil
}

// WriteReport sanitizes report and atomically writes it as JSON under CrashDir,
// returning the resulting file path.
func (r *FileReporter) WriteReport(ctx context.Context, report CrashReport) (string, error) {
	if ctx != nil && ctx.Err() != nil {
		return "", ctx.Err()
	}
	if report.Kind == "" {
		report.Kind = CrashKindGoPanic
	}
	if !report.Kind.Valid() {
		return "", fmt.Errorf("%w: %q", ErrInvalidCrashKind, report.Kind)
	}
	if report.Timestamp.IsZero() {
		report.Timestamp = r.now().UTC()
	} else {
		report.Timestamp = report.Timestamp.UTC()
	}
	if strings.TrimSpace(report.ID) == "" {
		prefix := "crash"
		if report.Kind == CrashKindGoPanic {
			prefix = "panic"
		} else if report.Kind == CrashKindNativeAV {
			prefix = "native"
		}
		report.ID = r.nextCrashID(prefix, report.Timestamp)
	}
	if report.AppVersion == "" {
		report.AppVersion = r.appVersion
	}
	if report.OS == "" {
		report.OS = runtime.GOOS
	}
	if report.Arch == "" {
		report.Arch = runtime.GOARCH
	}

	sanitized := r.sanitizeReport(report, r.collectEnviron())
	return r.writeSanitizedReport(ctx, sanitized)
}

func (r *FileReporter) collectEnviron() []string {
	if r.envProvider == nil {
		return nil
	}
	return r.envProvider()
}

func (r *FileReporter) sanitizeReport(report CrashReport, environ []string) CrashReport {
	if ss, ok := r.sanitizer.(*SecretSanitizer); ok {
		extra := extractSensitiveValuesFromEnviron(environ)
		extra = append(extra, extractSensitiveValuesFromMap(report.Environment)...)
		secrets := ss.snapshotSecrets(extra)

		out := report
		out.AppVersion = sanitizeTextWithSecrets(report.AppVersion, secrets)
		out.OS = sanitizeTextWithSecrets(report.OS, secrets)
		out.Arch = sanitizeTextWithSecrets(report.Arch, secrets)
		out.Message = sanitizeTextWithSecrets(report.Message, secrets)
		out.StackTrace = sanitizeTextWithSecrets(report.StackTrace, secrets)
		out.Module = sanitizeTextWithSecrets(report.Module, secrets)
		out.MinidumpPath = sanitizeTextWithSecrets(report.MinidumpPath, secrets)
		out.Environment = sanitizeEnvWithSecrets(report.Environment, secrets)
		out.Sanitized = true
		return out
	}
	out := r.sanitizer.SanitizeReport(report)
	out.Sanitized = true
	return out
}

func (r *FileReporter) writeSanitizedReport(ctx context.Context, report CrashReport) (string, error) {
	if ctx != nil && ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err := os.MkdirAll(r.crashDir, 0o700); err != nil {
		return "", fmt.Errorf("diag: create crash dir %s: %w", r.crashDir, err)
	}
	raw, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return "", fmt.Errorf("diag: marshal crash report: %w", err)
	}
	raw = append(raw, '\n')

	fileName := sanitizeFileToken(report.ID)
	if fileName == "" {
		fileName = r.nextCrashID("crash", r.now().UTC())
	}
	targetPath := filepath.Join(r.crashDir, fileName+".json")
	if err := atomicWriteDiagFile(targetPath, raw, 0o600); err != nil {
		return "", fmt.Errorf("diag: write crash report %s: %w", targetPath, err)
	}
	return targetPath, nil
}

func (r *FileReporter) nextCrashID(prefix string, ts time.Time) string {
	n := r.seq.Add(1)
	return fmt.Sprintf("%s-%s-%06d", prefix, ts.UTC().Format("20060102T150405Z"), n)
}

func formatRecovered(recovered any) string {
	if recovered == nil {
		return "panic(nil)"
	}
	return fmt.Sprint(recovered)
}

func environToMap(environ []string) map[string]string {
	if len(environ) == 0 {
		return nil
	}
	out := make(map[string]string, len(environ))
	for _, kv := range environ {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			continue
		}
		out[k] = v
	}
	return out
}

func sanitizeFileToken(id string) string {
	var b strings.Builder
	b.Grow(len(id))
	for i := 0; i < len(id); i++ {
		c := id[i]
		isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		if isAlpha || isDigit || c == '-' || c == '_' || c == '.' {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
	}
	cleaned := strings.Trim(b.String(), ".")
	if cleaned == "" || cleaned == "." || cleaned == ".." {
		return ""
	}
	return cleaned
}

func atomicWriteDiagFile(targetPath string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(targetPath)
	tmp, err := os.CreateTemp(dir, filepath.Base(targetPath)+".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	_ = tmp.Chmod(perm)

	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		return err
	}
	committed = true
	return nil
}

func scrubBinaryFileInPlace(path string, sanitizer Sanitizer, environ []string) error {
	ss, ok := sanitizer.(*SecretSanitizer)
	if !ok {
		ss = NewSecretSanitizer()
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	extra := extractSensitiveValuesFromEnviron(environ)
	if ss.ScrubBytesInPlace(data, extra...) == 0 {
		return nil
	}
	return atomicWriteDiagFile(path, data, 0o600)
}
