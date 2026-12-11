package diag

import (
	"encoding/json"
	"testing"
	"time"
)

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
