package journal

import (
	"bytes"
	"strconv"
	"strings"
)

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
