package desktop

import (
	"errors"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

var ErrWebViewEnabled = errors.New(
	"neowarp: native shell requires -tags mygo_nowebview (mygo.WebViewAvailable() must be false)",
)

func MyGoVersion() string {
	return mygo.Version
}

func NewWindowContent(build func()) *ui.Content {
	return ui.View(build)
}

func EnsureZeroWebView() error {
	return CheckZeroWebView(mygo.WebViewAvailable)
}

func CheckZeroWebView(available func() bool) error {
	if available != nil && available() {
		return ErrWebViewEnabled
	}
	return nil
}
