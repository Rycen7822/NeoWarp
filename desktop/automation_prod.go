//go:build !dev_automation

package desktop

// AutomationEnabled reports whether the -tags dev_automation test socket plugin is compiled in.
const AutomationEnabled = false

func AutomationMode() string {
	return "production"
}
