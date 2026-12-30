package main

import (
	"runtime/debug"
	"strings"
)

// defaultSoftMemoryLimit is the Go runtime soft memory limit applied when the operator has not set
// GOMEMLIMIT. It is a soft target: the GC works harder (and returns memory to the OS) as the heap
// approaches it, so RSS stays flat over weeks of uptime, but Vibarr never fails when a burst needs more.
const defaultSoftMemoryLimit int64 = 512 << 20 // 512 MiB

// applySoftMemoryLimit sets the default limit unless GOMEMLIMIT is already configured (the runtime reads
// that variable itself). It returns the limit now in effect.
func applySoftMemoryLimit(getenv func(string) string) int64 {
	if strings.TrimSpace(getenv("GOMEMLIMIT")) != "" {
		return debug.SetMemoryLimit(-1) // read only: keep the operator's value
	}
	debug.SetMemoryLimit(defaultSoftMemoryLimit)
	return defaultSoftMemoryLimit
}
