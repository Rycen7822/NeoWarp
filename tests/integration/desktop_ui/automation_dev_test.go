//go:build dev_automation

package desktop_ui_test

import (
	"testing"

	"github.com/Rycen7822/NeoWarp/desktop"
)

func TestAutomationGuardDevBuild(t *testing.T) {
	if !desktop.AutomationEnabled {
		t.Fatal("AutomationEnabled = false under -tags dev_automation")
	}
	if got := desktop.AutomationMode(); got != "dev_automation" {
		t.Fatalf("AutomationMode() = %q, want dev_automation", got)
	}
}
