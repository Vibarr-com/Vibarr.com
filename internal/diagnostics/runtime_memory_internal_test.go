package diagnostics

import "testing"

func TestCheckRuntimeMemoryThresholds(t *testing.T) {
	cases := []struct {
		name string
		in   RuntimeMemory
		want string
	}{
		{"healthy", RuntimeMemory{AllocMB: 80, SysMB: 160, LimitMB: 512, Goroutines: 60}, "ok"},
		{"no limit", RuntimeMemory{AllocMB: 80, SysMB: 160, Goroutines: 60}, "ok"},
		{"heap over limit", RuntimeMemory{AllocMB: 700, SysMB: 900, LimitMB: 512, Goroutines: 60}, "warn"},
		{"goroutine leak", RuntimeMemory{AllocMB: 80, SysMB: 160, LimitMB: 512, Goroutines: goroutineWarn}, "warn"},
	}
	for _, c := range cases {
		if got := checkRuntimeMemory(c.in); got.Status != c.want || got.Name != "Memory & Runtime" {
			t.Errorf("%s: status=%s name=%s, want %s", c.name, got.Status, got.Name, c.want)
		}
	}
}
