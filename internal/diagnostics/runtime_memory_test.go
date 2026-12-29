package diagnostics_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/diagnostics"
)

func TestDoctorReportsRuntimeMemoryTelemetry(t *testing.T) {
	prev := debug.SetMemoryLimit(-1)
	debug.SetMemoryLimit(512 << 20)
	t.Cleanup(func() { debug.SetMemoryLimit(prev) })

	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	rep := diagnostics.RunDoctor(context.Background(), dbm, dir, 0.001)
	if rep.MemAllocMB <= 0 || rep.MemSysMB <= 0 || rep.MemSysMB < rep.MemAllocMB {
		t.Fatalf("implausible memory telemetry: alloc=%v sys=%v", rep.MemAllocMB, rep.MemSysMB)
	}
	if rep.NumGoroutines < 1 {
		t.Fatalf("goroutine count must be >= 1, got %d", rep.NumGoroutines)
	}
	if rep.MemLimitMB != 512 {
		t.Fatalf("soft limit = %v MB, want 512", rep.MemLimitMB)
	}
	var found *diagnostics.CheckResult
	for i := range rep.Checks {
		if rep.Checks[i].Name == "Memory & Runtime" {
			found = &rep.Checks[i]
		}
	}
	if found == nil {
		t.Fatalf("Doctor must include a Memory & Runtime check: %+v", rep.Checks)
	}
	if found.Status != "ok" || !strings.Contains(found.Detail, "goroutines") || !strings.Contains(found.Detail, "soft limit 512 MB") {
		t.Fatalf("unexpected Memory & Runtime line: %+v", *found)
	}

	raw, _ := json.Marshal(rep)
	for _, k := range []string{`"mem_alloc_mb"`, `"mem_sys_mb"`, `"num_goroutines"`, `"mem_limit_mb"`} {
		if !strings.Contains(string(raw), k) {
			t.Errorf("JSON report missing %s", k)
		}
	}
}
