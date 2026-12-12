package main

import (
	"strconv"
	"strings"
)

// parseProcStatStartTime extracts field 22 (starttime in clock ticks since boot)
// from Linux /proc/<pid>/stat, tolerating spaces and parentheses in (comm).
func parseProcStatStartTime(stat string) (uint64, bool) {
	rparen := strings.LastIndexByte(stat, ')')
	if rparen < 0 || rparen+2 >= len(stat) {
		return 0, false
	}
	fields := strings.Fields(stat[rparen+2:])
	// Field 3 (state) is fields[0], so field 22 (starttime) is fields[19].
	if len(fields) <= 19 {
		return 0, false
	}
	v, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}
