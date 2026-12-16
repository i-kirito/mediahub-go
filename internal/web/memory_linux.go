//go:build linux

package web

import (
	"os"
	"strconv"
	"strings"
)

// readProcessRSSBytes reads resident set size from /proc/self/statm on Linux.
func readProcessRSSBytes() int64 {
	raw, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(raw))
	if len(fields) < 2 {
		return 0
	}
	pages, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil || pages < 0 {
		return 0
	}
	return pages * int64(os.Getpagesize())
}
