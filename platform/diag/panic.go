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

	"github.com/Rycen7822/NeoWarp/platform/pathguard"
)

const (
	EnvDataDir = "NEOWARP_ADE_DATA_DIR"

	// DefaultDataDirName isolates ADE diagnostics from legacy Rust 0.2.x data.
	DefaultDataDirName = "neowarp-ade"

	CrashesSubdirName = "crashes"
)

var ErrInvalidCrashKind = errors.New("diag: invalid crash kind")

type ReporterOption func(*FileReporter)

func WithAppVersion(version string) ReporterOption {
	return func(r *FileReporter) {
		r.appVersion = strings.TrimSpace(version)
	}
}

func WithEnvProvider(fn func() []string) ReporterOption {
	return func(r *FileReporter) {
		if fn != nil {
			r.envProvider = fn
		}
	}
}

func WithClock(fn func() time.Time) ReporterOption {
	return func(r *FileReporter) {
		if fn != nil {
			r.now = fn
		}
	}
}

// WithTerminateOnNativeCrash makes the Windows VEH handler terminate after writing minidump and JSON.
func WithTerminateOnNativeCrash(terminate bool) ReporterOption {
	return func(r *FileReporter) {
		r.terminateOnNativeCrash = terminate
	}
}

// DefaultCrashDir resolves <dataDir>/crashes via NEOWARP_ADE_DATA_DIR or <UserConfigDir>/neowarp-ade/crashes.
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

// FileReporter writes sanitized JSON crash reports and native minidumps under <dataDir>/crashes/.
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

// NewFileReporter stores diagnostics under <dataDir>/crashes/ (or DefaultCrashDir when empty).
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

func (r *FileReporter) CrashDir() string {
	return r.crashDir
}

func (r *FileReporter) Sanitizer() Sanitizer {
	return r.sanitizer
}

// InstallNativeHandler installs the Windows VEH handler, or returns a no-op cleanup on other OSes.
func (r *FileReporter) InstallNativeHandler() (func(), error) {
	return installNativeHandler(r)
}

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
		return ss.sanitizeReportWithExtra(report, extractSensitiveValuesFromEnviron(environ))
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
	if err := pathguard.WriteFileAtomic(targetPath, raw, 0o600); err != nil {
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
	return pathguard.WriteFileAtomic(path, data, 0o600)
}
