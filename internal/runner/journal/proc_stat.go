package journal

import (
	"bytes"
	"math"
	"strconv"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/runner"
)

// darwinProcStatZombie matches SZOMB in macOS <sys/proc.h>.
const darwinProcStatZombie int8 = 5

// parseProcStat parses a Linux /proc/<pid>/stat line and returns the process
// state byte (field 3) and starttime in clock ticks since boot (field 22).
// Field 2 (comm) is wrapped in parentheses and may contain spaces or ')'.
func parseProcStat(data []byte) (state byte, startTime uint64, ok bool) {
	trimmed := bytes.TrimSpace(data)
	closeParen := bytes.LastIndexByte(trimmed, ')')
	if closeParen < 0 || closeParen+2 >= len(trimmed) {
		return 0, 0, false
	}
	rest := strings.Fields(string(trimmed[closeParen+1:]))
	// rest[0] is field 3 (state); field 22 (starttime) is index 22 - 3 = 19.
	if len(rest) <= 19 || len(rest[0]) == 0 {
		return 0, 0, false
	}
	st, err := strconv.ParseUint(rest[19], 10, 64)
	if err != nil || st == 0 {
		return 0, 0, false
	}
	return rest[0][0], st, true
}

// parseDarwinKinfoProc extracts a live ProcessIdentity from the Darwin
// kinfo_proc fields returned by kern.proc.pid. Zombie processes (SZOMB) are
// reported as not alive; live processes with a valid P_starttime return
// microsecond-resolution nanoseconds since the Unix epoch.
func parseDarwinKinfoProc(
	wantPID int,
	procPID int32,
	procStat int8,
	startSec int64,
	startUsec int32,
) (runner.ProcessIdentity, bool) {
	if wantPID <= 0 || int(procPID) != wantPID {
		return runner.ProcessIdentity{}, false
	}
	if procStat == darwinProcStatZombie {
		return runner.ProcessIdentity{}, false
	}
	if startSec < 0 || startUsec < 0 || startUsec >= 1_000_000 || (startSec == 0 && startUsec == 0) {
		return runner.ProcessIdentity{PID: wantPID, StartTime: 0}, true
	}
	usecNs := uint64(startUsec) * 1_000
	if uint64(startSec) > (math.MaxUint64-usecNs)/1_000_000_000 {
		return runner.ProcessIdentity{PID: wantPID, StartTime: 0}, true
	}
	startTime := uint64(startSec)*1_000_000_000 + usecNs
	return runner.ProcessIdentity{PID: wantPID, StartTime: startTime}, true
}
