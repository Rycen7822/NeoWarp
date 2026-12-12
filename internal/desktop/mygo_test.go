package desktop

import (
	"errors"
	"testing"

	"github.com/egoist/mygo"
)

func TestMyGoVendoredBaseline(t *testing.T) {
	const wantVersion = "1.0.0-beta.11"
	if got := MyGoVersion(); got != wantVersion {
		t.Fatalf("MyGoVersion() = %q, want %q", got, wantVersion)
	}
	if content := NewWindowContent(func() {}); content == nil {
		t.Fatal("NewWindowContent returned nil")
	}
}

func TestZeroWebViewStartupInvariant(t *testing.T) {
	if mygo.WebViewAvailable() {
		t.Fatal("mygo.WebViewAvailable() = true, want false under -tags mygo_nowebview")
	}
	if err := EnsureZeroWebView(); err != nil {
		t.Fatalf("EnsureZeroWebView() returned unexpected error: %v", err)
	}
	err := CheckZeroWebView(func() bool { return true })
	if !errors.Is(err, ErrWebViewEnabled) {
		t.Fatalf("CheckZeroWebView(true) = %v, want ErrWebViewEnabled", err)
	}
	if err := CheckZeroWebView(func() bool { return false }); err != nil {
		t.Fatalf("CheckZeroWebView(false) = %v, want nil", err)
	}
}
