package pdf

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/Rycen7822/NeoWarp/protocol/researchv1"
)

// NativeViewerHook is an optional on-demand callback allowing a native desktop
// view (zero WebView) to present a validated PDF inspection and excerpt.
type NativeViewerHook func(
	ctx context.Context,
	inspection *Inspection,
	excerpt researchv1.PDFExcerptResult,
) error

// SystemLauncherHook overrides OS system-reader launch (useful in tests).
type SystemLauncherHook func(ctx context.Context, spec SystemOpenSpec) error

// ServiceConfig configures the zero-WebView PDF inspection & handoff Service.
type ServiceConfig struct {
	WorkspaceRoot  string
	Limits         Limits
	GOOS           string
	NativeViewer   NativeViewerHook
	SystemLauncher SystemLauncherHook
}

// Service implements researchv1.PDFAdapter with bounded on-demand inspection,
// optional native viewer hook, shell-free OS system-reader handoff, and
// deterministic resource cleanup on Close.
type Service struct {
	workspaceRoot  string
	limits         Limits
	goos           string
	nativeViewer   NativeViewerHook
	systemLauncher SystemLauncherHook

	mu        sync.Mutex
	closed    bool
	activeDoc *Inspection
	nextOpID  uint64
	opCancels map[uint64]context.CancelFunc

	activeBytes atomic.Int64
	activeCount atomic.Int64
}

// Compile-time check that *Service implements researchv1.PDFAdapter.
var _ researchv1.PDFAdapter = (*Service)(nil)

// NewService constructs a new zero-WebView PDF Service. No background workers
// or external processes are spawned at construction time.
func NewService(cfg ServiceConfig) *Service {
	goos := cfg.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	launcher := cfg.SystemLauncher
	if launcher == nil {
		launcher = LaunchSystemReader
	}
	return &Service{
		workspaceRoot:  cfg.WorkspaceRoot,
		limits:         resolveLimits(cfg.Limits),
		goos:           goos,
		nativeViewer:   cfg.NativeViewer,
		systemLauncher: launcher,
		opCancels:      make(map[uint64]context.CancelFunc),
	}
}

// Inspect validates and inspects a PDF file on demand without invoking a viewer.
func (s *Service) Inspect(
	ctx context.Context,
	rawPath string,
	expectedSHA256 string,
) (*Inspection, error) {
	runCtx, cancel, err := s.beginOp(ctx)
	if err != nil {
		return nil, err
	}
	defer cancel()

	absPath, err := ResolveSafePDFPath(rawPath, s.workspaceRoot)
	if err != nil {
		return nil, err
	}
	raw, _, digest, err := ReadBoundedPDFFile(absPath, s.limits.MaxFileBytes, expectedSHA256)
	if err != nil {
		return nil, err
	}
	insp, err := InspectBytes(runCtx, absPath, raw, digest, s.limits)
	if err != nil {
		return nil, err
	}
	s.setActiveDoc(insp)
	return cloneInspection(insp), nil
}

// ExtractExcerpt validates req, inspects the PDF on demand under bounded limits,
// slices the requested page range, and invokes NativeViewerHook if configured.
func (s *Service) ExtractExcerpt(
	ctx context.Context,
	req researchv1.PDFReadRequest,
) (researchv1.PDFExcerptResult, error) {
	if err := req.Validate(); err != nil {
		return researchv1.PDFExcerptResult{}, err
	}
	if req.Mode != researchv1.PDFModeOnDemandNative {
		return researchv1.PDFExcerptResult{}, fmt.Errorf(
			"%w: ExtractExcerpt requires mode %q, got %q",
			researchv1.ErrInvalidAdapterSpec, researchv1.PDFModeOnDemandNative, req.Mode,
		)
	}
	runCtx, cancel, err := s.beginOp(ctx)
	if err != nil {
		return researchv1.PDFExcerptResult{}, err
	}
	defer cancel()

	absPath, err := ResolveSafePDFPath(req.Path, s.workspaceRoot)
	if err != nil {
		return researchv1.PDFExcerptResult{}, err
	}
	raw, _, digest, err := ReadBoundedPDFFile(absPath, s.limits.MaxFileBytes, req.SHA256)
	if err != nil {
		return researchv1.PDFExcerptResult{}, err
	}
	insp, err := InspectBytes(runCtx, absPath, raw, digest, s.limits)
	if err != nil {
		return researchv1.PDFExcerptResult{}, err
	}

	totalPages := insp.Metadata.TotalPages
	pageStart, pageEnd, err := resolvePageRange(req.PageStart, req.PageEnd, totalPages)
	if err != nil {
		return researchv1.PDFExcerptResult{}, err
	}
	excerptText := slicePageExcerpt(insp.PageTexts, pageStart, pageEnd, s.limits.MaxExcerptBytes)

	result := researchv1.PDFExcerptResult{
		Path:       req.Path,
		TotalPages: totalPages,
		PageStart:  pageStart,
		PageEnd:    pageEnd,
		Text:       excerptText,
	}

	s.setActiveDoc(insp)

	if s.nativeViewer != nil {
		if err := s.nativeViewer(runCtx, cloneInspection(insp), result); err != nil {
			return researchv1.PDFExcerptResult{}, err
		}
	}
	return result, nil
}

// OpenInSystemReader validates req, verifies explicit user confirmation and PDF
// file integrity, and launches the OS default PDF reader via shell-free args.
func (s *Service) OpenInSystemReader(
	ctx context.Context,
	req researchv1.PDFReadRequest,
) error {
	if err := req.Validate(); err != nil {
		return err
	}
	if req.Mode != researchv1.PDFModeSystemReaderLaunch {
		return fmt.Errorf(
			"%w: OpenInSystemReader requires mode %q, got %q",
			researchv1.ErrInvalidAdapterSpec, researchv1.PDFModeSystemReaderLaunch, req.Mode,
		)
	}
	if !req.RequireExplicitUserAction {
		return ErrExplicitActionRequired
	}
	runCtx, cancel, err := s.beginOp(ctx)
	if err != nil {
		return err
	}
	defer cancel()

	absPath, err := ResolveSafePDFPath(req.Path, s.workspaceRoot)
	if err != nil {
		return err
	}
	// Verify file exists, is within bounds, has a real %PDF- header, and
	// matches SHA-256 (if provided) before handing off to the OS reader.
	if _, _, _, err := ReadBoundedPDFFile(absPath, s.limits.MaxFileBytes, req.SHA256); err != nil {
		return err
	}
	spec, err := BuildSystemOpenSpec(s.goos, absPath)
	if err != nil {
		return err
	}
	return s.systemLauncher(runCtx, spec)
}

// ReleaseDocument immediately frees the currently cached PDF inspection buffers
// without closing the Service.
func (s *Service) ReleaseDocument() {
	s.mu.Lock()
	s.activeDoc = nil
	s.mu.Unlock()
	s.activeBytes.Store(0)
	s.activeCount.Store(0)
}

// Close cancels any in-flight PDF operation, releases all retained buffers, and
// marks the Service closed idempotently.
func (s *Service) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	cancels := make([]context.CancelFunc, 0, len(s.opCancels))
	for _, fn := range s.opCancels {
		cancels = append(cancels, fn)
	}
	clear(s.opCancels)
	s.activeDoc = nil
	s.mu.Unlock()

	for _, cancel := range cancels {
		cancel()
	}
	s.activeBytes.Store(0)
	s.activeCount.Store(0)
	return nil
}

// Closed reports whether Close has been called.
func (s *Service) Closed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// ActiveBytes returns the resident byte footprint of the active PDF inspection.
func (s *Service) ActiveBytes() int64 {
	return s.activeBytes.Load()
}

// ActiveDocuments returns 1 if an inspected PDF document is retained, else 0.
func (s *Service) ActiveDocuments() int64 {
	return s.activeCount.Load()
}

func (s *Service) beginOp(ctx context.Context) (context.Context, context.CancelFunc, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, nil, ErrServiceClosed
	}
	s.nextOpID++
	opID := s.nextOpID
	runCtx, cancel := context.WithCancel(ctx)
	s.opCancels[opID] = cancel
	return runCtx, func() {
		cancel()
		s.mu.Lock()
		delete(s.opCancels, opID)
		s.mu.Unlock()
	}, nil
}

func (s *Service) setActiveDoc(insp *Inspection) {
	var retained int64
	for _, p := range insp.PageTexts {
		retained += int64(len(p))
	}
	retained += int64(len(insp.Path) + len(insp.Metadata.Title) + len(insp.Metadata.Author))

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.activeDoc = insp
	s.mu.Unlock()

	s.activeBytes.Store(retained)
	s.activeCount.Store(1)
}

func resolvePageRange(start, end, total int) (int, int, error) {
	if total == 0 {
		return 0, 0, nil
	}
	if start == 0 {
		start = 1
	}
	if end == 0 {
		end = total
	}
	if start < 1 || end < start || start > total {
		return 0, 0, fmt.Errorf(
			"%w: requested [%d..%d] for %d-page pdf",
			ErrInvalidPageRange, start, end, total,
		)
	}
	if end > total {
		end = total
	}
	return start, end, nil
}

func slicePageExcerpt(pages []string, start, end, maxBytes int) string {
	if len(pages) == 0 || start <= 0 || end < start {
		return ""
	}
	fromIdx := start - 1
	if fromIdx >= len(pages) {
		return ""
	}
	toIdx := min(end, len(pages))
	var sb strings.Builder
	for i := fromIdx; i < toIdx; i++ {
		if sb.Len() > 0 {
			sb.WriteString("\n\n")
		}
		chunk := pages[i]
		if sb.Len()+len(chunk) > maxBytes {
			remain := maxBytes - sb.Len()
			if remain > 0 {
				sb.WriteString(truncateUTF8Bytes(chunk, remain))
			}
			break
		}
		sb.WriteString(chunk)
	}
	return sb.String()
}

func cloneInspection(in *Inspection) *Inspection {
	if in == nil {
		return nil
	}
	cp := *in
	if len(in.PageTexts) > 0 {
		cp.PageTexts = append([]string(nil), in.PageTexts...)
	}
	return &cp
}
