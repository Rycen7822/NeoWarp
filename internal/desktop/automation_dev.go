//go:build dev_automation

package desktop

import _ "github.com/egoist/mygo/plugins/automation"

// AutomationEnabled reports whether the MyGo test automation socket plugin was
// compiled into this binary. Only explicit -tags dev_automation builds enable it.
const AutomationEnabled = true

func AutomationMode() string {
	return "dev_automation"
}
