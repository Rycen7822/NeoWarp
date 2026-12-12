package desktop

import (
	"errors"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// ErrWebViewEnabled is returned when NeoWarp is built or launched with WebView
// support active instead of the required -tags mygo_nowebview native boundary.
var ErrWebViewEnabled = errors.New(
	"neowarp: native shell requires -tags mygo_nowebview (mygo.WebViewAvailable() must be false)",
)

// MyGoVersion returns the pinned upstream MyGo version wired into NeoWarp ADE.
func MyGoVersion() string {
	return mygo.Version
}

// NewWindowContent wraps a native MyGo UI view builder for WindowOptions.Content.
func NewWindowContent(build func()) *ui.Content {
	return ui.View(build)
}

// EnsureZeroWebView asserts that the running binary was built with
// -tags mygo_nowebview and has no WebView runtime available.
func EnsureZeroWebView() error {
	return CheckZeroWebView(mygo.WebViewAvailable)
}

// CheckZeroWebView validates the zero-WebView startup invariant against the
// supplied availability probe.
func CheckZeroWebView(available func() bool) error {
	if available != nil && available() {
		return ErrWebViewEnabled
	}
	return nil
}
