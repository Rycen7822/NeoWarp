//go:build !dev_automation

package desktop_ui_test

import (
	"testing"

	"github.com/Rycen7822/NeoWarp/desktop"
)

func TestAutomationGuardProduction(t *testing.T) {
	if desktop.AutomationEnabled {
		t.Fatal("AutomationEnabled = true in production build; must require -tags dev_automation")
	}
	if got := desktop.AutomationMode(); got != "production" {
		t.Fatalf("AutomationMode() = %q, want production", got)
	}
}
