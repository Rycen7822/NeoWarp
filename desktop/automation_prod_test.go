//go:build !dev_automation

package desktop

import "testing"

func TestAutomationGuardProduction(t *testing.T) {
	if AutomationEnabled {
		t.Fatal("AutomationEnabled = true in production build; must require -tags dev_automation")
	}
	if got := AutomationMode(); got != "production" {
		t.Fatalf("AutomationMode() = %q, want production", got)
	}
}
