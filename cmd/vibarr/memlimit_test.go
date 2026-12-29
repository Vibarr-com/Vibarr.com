package main

import (
	"runtime/debug"
	"testing"
)

func TestApplySoftMemoryLimitDefaultsTo512MiB(t *testing.T) {
	prev := debug.SetMemoryLimit(-1)
	t.Cleanup(func() { debug.SetMemoryLimit(prev) })

	got := applySoftMemoryLimit(func(string) string { return "" })
	if got != 512<<20 {
		t.Fatalf("limit = %d, want %d", got, 512<<20)
	}
	if now := debug.SetMemoryLimit(-1); now != 512<<20 {
		t.Fatalf("runtime limit = %d, want %d", now, 512<<20)
	}
}

func TestApplySoftMemoryLimitRespectsGOMEMLIMIT(t *testing.T) {
	prev := debug.SetMemoryLimit(-1)
	t.Cleanup(func() { debug.SetMemoryLimit(prev) })

	debug.SetMemoryLimit(2 << 30) // as if the runtime parsed GOMEMLIMIT=2GiB
	got := applySoftMemoryLimit(func(k string) string {
		if k == "GOMEMLIMIT" {
			return "2GiB"
		}
		return ""
	})
	if got != 2<<30 {
		t.Fatalf("operator limit overwritten: got %d", got)
	}
}
