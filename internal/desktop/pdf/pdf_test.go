package pdf

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/protocol/researchv1"
)

func buildSyntheticPDF(title, author string, pageTexts []string, flate bool) []byte {
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.7\n")
	buf.WriteString("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")

	kids := make([]string, len(pageTexts))
	for i := range pageTexts {
		kids[i] = fmt.Sprintf("%d 0 R", 3+i*2)
	}
	buf.WriteString(fmt.Sprintf(
		"2 0 obj\n<< /Type /Pages /Kids [%s] /Count %d >>\nendobj\n",
		strings.Join(kids, " "), len(pageTexts),
	))

	objNum := 3
	for _, txt := range pageTexts {
		contentObj := objNum + 1
		buf.WriteString(fmt.Sprintf(
			"%d 0 obj\n<< /Type /Page /Parent 2 0 R /Contents %d 0 R >>\nendobj\n",
			objNum, contentObj,
		))
		rawStream := []byte(fmt.Sprintf("BT /F1 12 Tf (%s) Tj ET", txt))
		if flate {
			var zbuf bytes.Buffer
			zw := zlib.NewWriter(&zbuf)
			_, _ = zw.Write(rawStream)
			_ = zw.Close()
			comp := zbuf.Bytes()
			buf.WriteString(fmt.Sprintf(
				"%d 0 obj\n<< /Length %d /Filter /FlateDecode >>\nstream\n",
				contentObj, len(comp),
			))
			buf.Write(comp)
			buf.WriteString("\nendstream\nendobj\n")
		} else {
			buf.WriteString(fmt.Sprintf(
				"%d 0 obj\n<< /Length %d >>\nstream\n",
				contentObj, len(rawStream),
			))
			buf.Write(rawStream)
			buf.WriteString("\nendstream\nendobj\n")
		}
		objNum += 2
	}

	buf.WriteString(fmt.Sprintf(
		"%d 0 obj\n<< /Title (%s) /Author (%s) /Creator (NeoWarpTest) >>\nendobj\n",
		objNum, title, author,
	))
	buf.WriteString("%%EOF\n")
	return buf.Bytes()
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestInspectAndExtractExcerptOnDemandWithNativeHook(t *testing.T) {
	dir := t.TempDir()
	pdfBytes := buildSyntheticPDF(
		"Attention Is All You Need",
		"Vaswani et al.",
		[]string{"Page One Abstract", "Page Two Transformer", "Page Three Results"},
		true,
	)
	digest := sha256Hex(pdfBytes)
	pdfPath := filepath.Join(dir, "papers", "attention.pdf")
	if err := os.MkdirAll(filepath.Dir(pdfPath), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(pdfPath, pdfBytes, 0o600); err != nil {
		t.Fatalf("write pdf: %v", err)
	}

	var hookCalled bool
	var hookTitle string
	svc := NewService(ServiceConfig{
		WorkspaceRoot: dir,
		NativeViewer: func(
			_ context.Context,
			insp *Inspection,
			excerpt researchv1.PDFExcerptResult,
		) error {
			hookCalled = true
			hookTitle = insp.Metadata.Title
			if excerpt.TotalPages != 3 {
				t.Errorf("hook TotalPages = %d, want 3", excerpt.TotalPages)
			}
			return nil
		},
	})
	defer func() { _ = svc.Close() }()

	req := researchv1.PDFReadRequest{
		Version:       researchv1.Version1,
		SchemaVersion: researchv1.SchemaVersion,
		Mode:          researchv1.PDFModeOnDemandNative,
		Path:          "papers/attention.pdf",
		SHA256:        digest,
		PageStart:     2,
		PageEnd:       3,
	}
	res, err := svc.ExtractExcerpt(context.Background(), req)
	if err != nil {
		t.Fatalf("ExtractExcerpt failed: %v", err)
	}
	if !hookCalled {
		t.Fatal("expected NativeViewer hook to be invoked")
	}
	if hookTitle != "Attention Is All You Need" {
		t.Fatalf("Title = %q, want Attention Is All You Need", hookTitle)
	}
	if res.TotalPages != 3 || res.PageStart != 2 || res.PageEnd != 3 {
		t.Fatalf("unexpected page window: %+v", res)
	}
	if !strings.Contains(res.Text, "Page Two Transformer") ||
		!strings.Contains(res.Text, "Page Three Results") ||
		strings.Contains(res.Text, "Page One Abstract") {
		t.Fatalf("unexpected excerpt text: %q", res.Text)
	}
	if svc.ActiveDocuments() != 1 || svc.ActiveBytes() <= 0 {
		t.Fatalf("expected active document retained, got count=%d bytes=%d",
			svc.ActiveDocuments(), svc.ActiveBytes())
	}

	// Clean Close releases all buffers and rejects subsequent calls.
	if err := svc.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if svc.ActiveDocuments() != 0 || svc.ActiveBytes() != 0 || !svc.Closed() {
		t.Fatalf("expected clean release on Close, got count=%d bytes=%d closed=%v",
			svc.ActiveDocuments(), svc.ActiveBytes(), svc.Closed())
	}
	if _, err := svc.ExtractExcerpt(context.Background(), req); !errors.Is(err, ErrServiceClosed) {
		t.Fatalf("expected ErrServiceClosed after Close, got %v", err)
	}
}

func TestSecurityValidationRejectsTraversalNonPDFInjectionAndOversized(t *testing.T) {
	dir := t.TempDir()
	svc := NewService(ServiceConfig{
		WorkspaceRoot: dir,
		Limits: Limits{
			MaxFileBytes: 1024,
		},
	})
	defer func() { _ = svc.Close() }()

	unsafePaths := []string{
		"",
		"../secret.pdf",
		`papers\..\..\secret.pdf`,
		"papers/a.pdf; calc.exe",
		"papers/a.pdf | sh",
		"papers/$(whoami).pdf",
		"-flag.pdf",
		"file:///etc/passwd.pdf",
		"javascript:alert(1).pdf",
		`\\evilserver\share\doc.pdf`,
		"papers/not_a_pdf.html",
		"papers/bad\x00.pdf",
		`C:\ws\paper.pdf:evil.pdf`,
		"paper.pdf:stream.pdf",
		"/tmp/paper.pdf\n",
		"/tmp/paper.pdf\r",
		"\t/tmp/paper.pdf",
	}
	for _, p := range unsafePaths {
		if err := ValidatePDFPath(p); err == nil {
			t.Errorf("ValidatePDFPath(%q) succeeded, expected error", p)
		}
	}
	if _, err := BuildSystemOpenSpec("windows", `C:\ws\paper.pdf:evil.pdf`); err == nil {
		t.Error("BuildSystemOpenSpec accepted Windows ADS path")
	}
	if _, err := BuildSystemOpenSpec("linux", "/tmp/paper.pdf\n"); err == nil {
		t.Error("BuildSystemOpenSpec accepted trailing newline control byte")
	}

	// Fake PDF (HTML renamed to .pdf) must be rejected by %PDF- header check.
	fakePDF := filepath.Join(dir, "fake.pdf")
	if err := os.WriteFile(fakePDF, []byte("<html><script>alert(1)</script></html>"), 0o600); err != nil {
		t.Fatalf("write fake pdf: %v", err)
	}
	if _, err := svc.Inspect(context.Background(), "fake.pdf", ""); !errors.Is(err, ErrNotPDF) {
		t.Fatalf("expected ErrNotPDF for HTML disguised as .pdf, got %v", err)
	}

	// Oversized PDF must be rejected by MaxFileBytes cap.
	bigPDF := filepath.Join(dir, "big.pdf")
	bigData := append([]byte("%PDF-1.7\n"), bytes.Repeat([]byte("A"), 2048)...)
	if err := os.WriteFile(bigPDF, bigData, 0o600); err != nil {
		t.Fatalf("write big pdf: %v", err)
	}
	if _, err := svc.Inspect(context.Background(), "big.pdf", ""); !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("expected ErrFileTooLarge, got %v", err)
	}

	// Checksum mismatch rejected.
	validPDF := buildSyntheticPDF("Valid", "Auth", []string{"ok"}, false)
	validPath := filepath.Join(dir, "valid.pdf")
	if err := os.WriteFile(validPath, validPDF, 0o600); err != nil {
		t.Fatalf("write valid pdf: %v", err)
	}
	wrongHash := strings.Repeat("f", 64)
	if _, err := svc.Inspect(context.Background(), "valid.pdf", wrongHash); !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("expected ErrChecksumMismatch, got %v", err)
	}

	// Path outside WorkspaceRoot rejected.
	outsideDir := t.TempDir()
	outsidePath := filepath.Join(outsideDir, "outside.pdf")
	if err := os.WriteFile(outsidePath, validPDF, 0o600); err != nil {
		t.Fatalf("write outside pdf: %v", err)
	}
	if _, err := svc.Inspect(context.Background(), outsidePath, ""); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("expected ErrInvalidPath for path outside workspace root, got %v", err)
	}
}

func TestFlateDecodeZipBombBounded(t *testing.T) {
	// Compress 512 KiB of zeroes into a tiny FlateDecode stream, then inspect
	// with a 4 KiB stream decode limit so expansion is safely bounded.
	payload := bytes.Repeat([]byte("A"), 512*1024)
	var zbuf bytes.Buffer
	zw := zlib.NewWriter(&zbuf)
	_, _ = zw.Write(payload)
	_ = zw.Close()

	var pdfBuf bytes.Buffer
	pdfBuf.WriteString("%PDF-1.7\n1 0 obj\n<< /Type /Pages /Count 1 >>\nendobj\n")
	pdfBuf.WriteString(fmt.Sprintf(
		"2 0 obj\n<< /Length %d /Filter /FlateDecode >>\nstream\n",
		zbuf.Len(),
	))
	pdfBuf.Write(zbuf.Bytes())
	pdfBuf.WriteString("\nendstream\nendobj\n%%EOF\n")

	insp, err := InspectBytes(
		context.Background(),
		"bomb.pdf",
		pdfBuf.Bytes(),
		sha256Hex(pdfBuf.Bytes()),
		Limits{
			MaxFileBytes:         1 << 20,
			MaxStreamDecodeBytes: 4096,
			MaxTotalDecodeBytes:  4096,
			MaxExcerptBytes:      4096,
		},
	)
	if err != nil {
		t.Fatalf("InspectBytes failed unexpectedly: %v", err)
	}
	if insp.Metadata.TotalPages != 1 {
		t.Fatalf("TotalPages = %d, want 1", insp.Metadata.TotalPages)
	}
	// Oversized decompressed stream was skipped safely without OOM.
	if len(insp.PageTexts) != 0 {
		t.Fatalf("expected bomb stream skipped, got %d texts", len(insp.PageTexts))
	}
}

func TestSystemReaderHandoffShellFreeAcrossPlatforms(t *testing.T) {
	dir := t.TempDir()
	pdfBytes := buildSyntheticPDF("Paper", "Author", []string{"Hello"}, false)
	pdfPath := filepath.Join(dir, "paper.pdf")
	if err := os.WriteFile(pdfPath, pdfBytes, 0o600); err != nil {
		t.Fatalf("write pdf: %v", err)
	}

	// Verify BuildSystemOpenSpec never invokes a shell on any platform.
	winSpec, err := BuildSystemOpenSpec("windows", `C:\Users\dev\paper.pdf`)
	if err != nil {
		t.Fatalf("windows spec failed: %v", err)
	}
	if winSpec.Method != "ShellExecuteW" || winSpec.Command != "" {
		t.Fatalf("unexpected windows spec: %+v", winSpec)
	}

	macSpec, err := BuildSystemOpenSpec("darwin", "/Users/dev/paper.pdf")
	if err != nil {
		t.Fatalf("darwin spec failed: %v", err)
	}
	if macSpec.Command != "open" || len(macSpec.Args) != 2 || macSpec.Args[0] != "--" {
		t.Fatalf("unexpected darwin spec: %+v", macSpec)
	}

	linuxSpec, err := BuildSystemOpenSpec("linux", "/home/dev/paper.pdf")
	if err != nil {
		t.Fatalf("linux spec failed: %v", err)
	}
	if linuxSpec.Command != "xdg-open" || len(linuxSpec.Args) != 1 {
		t.Fatalf("unexpected linux spec: %+v", linuxSpec)
	}

	// Service.OpenInSystemReader enforces RequireExplicitUserAction=true.
	var launched SystemOpenSpec
	svc := NewService(ServiceConfig{
		WorkspaceRoot: dir,
		GOOS:          "linux",
		SystemLauncher: func(_ context.Context, spec SystemOpenSpec) error {
			launched = spec
			return nil
		},
	})
	defer func() { _ = svc.Close() }()

	silentReq := researchv1.PDFReadRequest{
		Version:                   researchv1.Version1,
		SchemaVersion:             researchv1.SchemaVersion,
		Mode:                      researchv1.PDFModeSystemReaderLaunch,
		Path:                      "paper.pdf",
		RequireExplicitUserAction: false,
	}
	if err := svc.OpenInSystemReader(context.Background(), silentReq); err == nil {
		t.Fatal("expected error when RequireExplicitUserAction is false")
	}

	explicitReq := silentReq
	explicitReq.RequireExplicitUserAction = true
	if err := svc.OpenInSystemReader(context.Background(), explicitReq); err != nil {
		t.Fatalf("OpenInSystemReader failed: %v", err)
	}
	if launched.Command != "xdg-open" || !strings.HasSuffix(launched.Target, "paper.pdf") {
		t.Fatalf("unexpected launched spec: %+v", launched)
	}
}

func TestEncryptedPDFAndConcurrentCloseCleanup(t *testing.T) {
	encPDF := []byte("%PDF-1.7\n1 0 obj\n<< /Type /Pages /Count 2 >>\nendobj\n" +
		"2 0 obj\n<< /Encrypt 3 0 R >>\nendobj\n" +
		"4 0 obj\n<< /Length 20 >>\nstream\nBT (secret) Tj ET\nendstream\nendobj\n%%EOF\n")
	insp, err := InspectBytes(context.Background(), "enc.pdf", encPDF, sha256Hex(encPDF), DefaultLimits())
	if err != nil {
		t.Fatalf("InspectBytes encrypted failed: %v", err)
	}
	if !insp.Metadata.Encrypted || insp.Metadata.TotalPages != 2 || len(insp.PageTexts) != 0 {
		t.Fatalf("unexpected encrypted inspection: %+v", insp)
	}

	dir := t.TempDir()
	pdfBytes := buildSyntheticPDF("Concurrent", "Author", []string{"Page 1"}, false)
	if err := os.WriteFile(filepath.Join(dir, "conc.pdf"), pdfBytes, 0o600); err != nil {
		t.Fatalf("write pdf: %v", err)
	}
	started := make(chan struct{})
	canceled := make(chan struct{})
	svc := NewService(ServiceConfig{
		WorkspaceRoot: dir,
		NativeViewer: func(ctx context.Context, _ *Inspection, _ researchv1.PDFExcerptResult) error {
			close(started)
			<-ctx.Done()
			close(canceled)
			return ctx.Err()
		},
	})
	errCh := make(chan error, 1)
	go func() {
		_, err := svc.ExtractExcerpt(context.Background(), researchv1.PDFReadRequest{
			Version:       researchv1.Version1,
			SchemaVersion: researchv1.SchemaVersion,
			Mode:          researchv1.PDFModeOnDemandNative,
			Path:          "conc.pdf",
		})
		errCh <- err
	}()
	<-started
	if err := svc.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	<-canceled
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from Close during in-flight view, got %v", err)
	}
	if svc.ActiveDocuments() != 0 || svc.ActiveBytes() != 0 {
		t.Fatalf("expected zero active resources after Close, got docs=%d bytes=%d",
			svc.ActiveDocuments(), svc.ActiveBytes())
	}
}

func TestUTF8BoundarySafeExcerptTruncation(t *testing.T) {
	// Each CJK rune is 3 UTF-8 bytes; truncating at byte limits 1, 2, 4, 5, 7
	// must never split a rune or produce invalid UTF-8.
	multi := "你好世界PDF"
	for maxBytes := 1; maxBytes <= len(multi); maxBytes++ {
		got := truncateUTF8Bytes(multi, maxBytes)
		if !utf8.ValidString(got) {
			t.Fatalf("truncateUTF8Bytes(%d) produced invalid UTF-8: %q", maxBytes, got)
		}
		if len(got) > maxBytes {
			t.Fatalf("truncateUTF8Bytes(%d) len=%d > %d", maxBytes, len(got), maxBytes)
		}
	}
	if got := slicePageExcerpt([]string{"你好世界"}, 1, 1, 5); !utf8.ValidString(got) || got != "你" {
		t.Fatalf("slicePageExcerpt UTF-8 boundary = %q, want %q", got, "你")
	}
	if got := extractTextOperators([]byte("BT (你好世界) Tj ET"), 7); !utf8.ValidString(got) || got != "你好" {
		t.Fatalf("extractTextOperators UTF-8 boundary = %q, want %q", got, "你好")
	}
}
