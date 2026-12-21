// Package process reads the OS identity used to correlate process observations.
package process

import (
	"strconv"
	"strings"
)

func startTicks(stat []byte, pid int) uint64 {
	line := strings.TrimSpace(string(stat))
	open, close := strings.IndexByte(line, '('), strings.LastIndexByte(line, ')')
	if pid <= 0 || open < 1 || close <= open || strings.TrimSpace(line[:open]) != strconv.Itoa(pid) {
		return 0
	}
	// comm can contain spaces and parentheses. The suffix begins at field 3.
	fields := strings.Fields(line[close+1:])
	if len(fields) <= 19 {
		return 0
	}
	ticks, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return 0
	}
	return ticks
}
