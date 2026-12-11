//go:build dev_automation

package desktop

import _ "github.com/egoist/mygo/plugins/automation"

// AutomationEnabled reports whether the MyGo test automation socket plugin was
// compiled into this binary. Only explicit -tags dev_automation builds enable it.
const AutomationEnabled = true

// AutomationMode returns a human-readable summary of the automation guard state.
func AutomationMode() string {
	return "dev_automation"
}
