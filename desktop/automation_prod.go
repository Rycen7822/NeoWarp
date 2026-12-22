//go:build !dev_automation

package desktop

// AutomationEnabled reports whether the MyGo test automation socket plugin was
// compiled into this binary. Production builds always keep it disabled.
const AutomationEnabled = false

func AutomationMode() string {
	return "production"
}
