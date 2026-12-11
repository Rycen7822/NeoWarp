// Package diag defines contracts for structured Go panic logging, native FFI
// crash/minidump reporting (e.g. libghostty-vt / D3D11 access violations), and
// secret sanitization prior to writing crash diagnostics to disk (ADE §11.2).
package diag

import (
	"context"
	"time"
)

// CrashKind classifies the origin of a captured crash report.
type CrashKind string

const (
	CrashKindGoPanic  CrashKind = "go_panic"
	CrashKindNativeAV CrashKind = "native_av"
)

// Valid reports whether k is a recognized CrashKind.
func (k CrashKind) Valid() bool {
	return k == CrashKindGoPanic || k == CrashKindNativeAV
}

// CrashReport is a structured crash or panic diagnostic record persisted to an
// isolated crash directory after secret redaction.
type CrashReport struct {
	ID            string            `json:"id"`
	Kind          CrashKind         `json:"kind"`
	Timestamp     time.Time         `json:"timestamp"`
	AppVersion    string            `json:"app_version,omitempty"`
	OS            string            `json:"os,omitempty"`
	Arch          string            `json:"arch,omitempty"`
	Message       string            `json:"message"`
	StackTrace    string            `json:"stack_trace,omitempty"`
	ExceptionCode uint32            `json:"exception_code,omitempty"`
	Module        string            `json:"module,omitempty"`
	MinidumpPath  string            `json:"minidump_path,omitempty"`
	Environment   map[string]string `json:"environment,omitempty"`
	Sanitized     bool              `json:"sanitized"`
}

// Sanitizer redacts secrets (such as injected credentials, API tokens, and
// sensitive environment values) from text, environment maps, and crash reports
// before persistence (ADE §7.3, §11.2).
type Sanitizer interface {
	SanitizeText(input string) string
	SanitizeEnv(env map[string]string) map[string]string
	SanitizeReport(report CrashReport) CrashReport
}

// Reporter persists sanitized crash diagnostics and manages OS-level native
// unhandled exception callbacks for FFI minidump capture.
type Reporter interface {
	CrashDir() string
	// InstallNativeHandler registers the platform unhandled exception callback
	// for native FFI access violations and returns a cleanup function.
	InstallNativeHandler() (cleanup func(), err error)
	// RecordPanic captures a recovered Go panic value and stack trace into a
	// sanitized CrashReport written under CrashDir.
	RecordPanic(ctx context.Context, recovered any, stack []byte) (CrashReport, error)
	// WriteReport sanitizes and atomically writes report under CrashDir,
	// returning the resulting file path.
	WriteReport(ctx context.Context, report CrashReport) (string, error)
}
