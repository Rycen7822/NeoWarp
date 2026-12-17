//go:build darwin

package maintenance

import (
	"bytes"
	"context"
	"os/exec"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/procutil"
)

const pmsetTimeout = 2 * time.Second

// HoldIdleSleep returns a no-op release callback; macOS hosts may install a
// custom assertion hook on BackgroundRunPower.HoldAwake when desired.
func HoldIdleSleep() func() {
	return func() {}
}

// ReadPlatformFullWake inspects `/usr/bin/pmset -g systemstate` with a bounded
// timeout to distinguish full wake (Graphics capability present) from dark wake.
func ReadPlatformFullWake(ctx context.Context) (bool, bool, error) {
	runCtx, cancel := context.WithTimeout(ctx, pmsetTimeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "/usr/bin/pmset", "-g", "systemstate")
	procutil.HideWindow(cmd)
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return false, false, err
	}
	switch ClassifyMacOSWakeOutput(out.String()) {
	case WakeFull:
		return true, true, nil
	case WakeDark:
		return false, true, nil
	default:
		return false, false, nil
	}
}
