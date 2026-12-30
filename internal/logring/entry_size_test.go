package logring

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// One log call that carries a large decoded reply must not put megabytes in the ring or the file.
func TestOneEntryCannotHoldMegabytes(t *testing.T) {
	big := strings.Repeat("x", 4000)
	inner := map[string]any{}
	for i := 0; i < 64; i++ {
		inner[fmt.Sprintf("k%02d", i)] = big
	}
	outer := map[string]any{}
	for i := 0; i < 64; i++ {
		outer[fmt.Sprintf("m%02d", i)] = inner
	}
	attrs := map[string]any{"err": "disk full", "status": 507, "body": outer}
	for i := 0; i < 40; i++ {
		attrs[fmt.Sprintf("a%02d", i)] = big
	}

	dir := t.TempDir()
	ring := New(4)
	mgr := NewManager(nil, ring, dir)
	defer mgr.Close()
	e := ring.Append("error", "test", "request failed", attrs)

	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > 64<<10 {
		t.Fatalf("one ring entry is %d bytes", len(raw))
	}
	if e.Attrs["err"] != "disk full" || e.Attrs["status"] != 507 {
		t.Fatalf("the short attributes were dropped: %v %v", e.Attrs["err"], e.Attrs["status"])
	}
	if e.Attrs["_attrs_truncated"] != true {
		t.Fatal("the entry does not say it was cut")
	}
	fi, err := os.Stat(filepath.Join(dir, "logs", "vibarr.log"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() > 64<<10 {
		t.Fatalf("one line in the log file is %d bytes", fi.Size())
	}
}
