// Package diag defines contracts for sanitized Go panic logging and native FFI
// crash/minidump reporting prior to disk persistence.
package diag

import (
	"context"
	"time"
)

type CrashKind string

const (
	CrashKindGoPanic  CrashKind = "go_panic"
	CrashKindNativeAV CrashKind = "native_av"
)

func (k CrashKind) Valid() bool {
	return k == CrashKindGoPanic || k == CrashKindNativeAV
}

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

// Sanitizer redacts secrets from text and crash reports prior to persistence.
type Sanitizer interface {
	SanitizeText(input string) string
	SanitizeReport(report CrashReport) CrashReport
}

// Reporter persists sanitized crash diagnostics and manages native FFI exception callbacks.
type Reporter interface {
	CrashDir() string
	// InstallNativeHandler registers the native FFI exception callback and returns a cleanup func.
	InstallNativeHandler() (cleanup func(), err error)
	RecordPanic(ctx context.Context, recovered any, stack []byte) (CrashReport, error)
	// WriteReport sanitizes and atomically writes report under CrashDir, returning the path.
	WriteReport(ctx context.Context, report CrashReport) (string, error)
}
