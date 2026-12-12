//go:build dev_automation

package desktop

import "testing"

func TestAutomationGuardDevBuild(t *testing.T) {
	if !AutomationEnabled {
		t.Fatal("AutomationEnabled = false under -tags dev_automation")
	}
	if got := AutomationMode(); got != "dev_automation" {
		t.Fatalf("AutomationMode() = %q, want dev_automation", got)
	}
}
