package desktop

import (
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// MyGoVersion returns the pinned upstream MyGo version wired into NeoWarp ADE.
func MyGoVersion() string {
	return mygo.Version
}

// NewWindowContent wraps a native MyGo UI view builder for WindowOptions.Content.
func NewWindowContent(build func()) *ui.Content {
	return ui.View(build)
}
