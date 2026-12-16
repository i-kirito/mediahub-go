//go:build !linux

package web

import "syscall"

// readProcessRSSBytes returns max RSS via getrusage on macOS/BSD (best-effort estimate).
func readProcessRSSBytes() int64 {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		return 0
	}
	// On macOS, Maxrss is in bytes; on other BSDs it is in KiB.
	// Return raw positive value as best-effort diagnostic.
	if ru.Maxrss > 0 {
		return ru.Maxrss
	}
	return 0
}
