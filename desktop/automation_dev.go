//go:build dev_automation

package desktop

import _ "github.com/egoist/mygo/plugins/automation"

// AutomationEnabled reports whether the -tags dev_automation test socket plugin is compiled in.
const AutomationEnabled = true

func AutomationMode() string {
	return "dev_automation"
}
