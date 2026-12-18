package researchv1

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Optional sci-adapter contract errors.
var (
	ErrInvalidAdapterSpec = errors.New("researchv1: invalid sci-adapter spec")
)

// PDFMode chooses between on-demand native text/image extraction and handing off
// to the operating system's default PDF reader (zero embedded WebView).
type PDFMode string

const (
	PDFModeOnDemandNative     PDFMode = "on_demand_native"
	PDFModeSystemReaderLaunch PDFMode = "system_reader_handoff"
)

// Valid reports whether m is a supported PDF handling mode.
func (m PDFMode) Valid() bool {
	return m == PDFModeOnDemandNative || m == PDFModeSystemReaderLaunch
}

// PDFReadRequest requests either bounded on-demand page extraction or external
// system PDF reader handoff.
type PDFReadRequest struct {
	Version                   uint8   `json:"version"`
	SchemaVersion             string  `json:"schema_version"`
	Mode                      PDFMode `json:"mode"`
	Path                      string  `json:"path"`
	SHA256                    string  `json:"sha256,omitempty"`
	PageStart                 int     `json:"page_start,omitempty"`
	PageEnd                   int     `json:"page_end,omitempty"`
	RequireExplicitUserAction bool    `json:"require_explicit_user_action,omitempty"`
}

// Validate checks PDF path safety, page range bounds, and handoff rules.
func (r PDFReadRequest) Validate() error {
	if err := validateVersionHeader(r.Version, r.SchemaVersion, ErrInvalidAdapterSpec); err != nil {
		return err
	}
	if !r.Mode.Valid() {
		return fmt.Errorf("%w: unsupported pdf mode %q", ErrInvalidAdapterSpec, r.Mode)
	}
	if err := validateSafeArtifactPath(r.Path); err != nil {
		return fmt.Errorf("%w: pdf path: %v", ErrInvalidAdapterSpec, err)
	}
	if !strings.HasSuffix(strings.ToLower(r.Path), ".pdf") {
		return fmt.Errorf("%w: pdf path %q must end with .pdf", ErrInvalidAdapterSpec, r.Path)
	}
	if r.SHA256 != "" && !isValidSHA256Hex(r.SHA256) {
		return fmt.Errorf("%w: pdf sha256 must be 64 lowercase hex chars", ErrInvalidAdapterSpec)
	}
	if r.PageStart < 0 || r.PageEnd < 0 || (r.PageEnd > 0 && r.PageStart > r.PageEnd) {
		return fmt.Errorf("%w: invalid pdf page range [%d..%d]", ErrInvalidAdapterSpec, r.PageStart, r.PageEnd)
	}
	if r.Mode == PDFModeSystemReaderLaunch && !r.RequireExplicitUserAction {
		return fmt.Errorf("%w: system reader handoff requires explicit user action", ErrInvalidAdapterSpec)
	}
	return nil
}

// PDFExcerptResult returns extracted text and optional static page images from
// an on-demand native PDF read (zero background daemon, zero WebView).
type PDFExcerptResult struct {
	Path        string             `json:"path"`
	TotalPages  int                `json:"total_pages"`
	PageStart   int                `json:"page_start"`
	PageEnd     int                `json:"page_end"`
	Text        string             `json:"text"`
	PageRenders []ArtifactFallback `json:"page_renders,omitempty"`
}

// PDFAdapter defines the optional on-demand PDF and system reader handoff contract.
type PDFAdapter interface {
	ExtractExcerpt(ctx context.Context, req PDFReadRequest) (PDFExcerptResult, error)
	OpenInSystemReader(ctx context.Context, req PDFReadRequest) error
}
