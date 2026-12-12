//go:build !dev_automation

package desktop

// AutomationEnabled reports whether the MyGo test automation socket plugin was
// compiled into this binary. Production builds always keep it disabled (§13).
const AutomationEnabled = false

// AutomationMode returns a human-readable summary of the automation guard state.
func AutomationMode() string {
	return "production"
}
