package torrent

import (
	"strconv"
	"testing"
)

// A peer listing thousands of extensions must not make us remember them all.
func TestExtHandshakeKeepsOnlyUsedExtensions(t *testing.T) {
	m := map[string]any{"ut_metadata": int64(3), "ut_pex": int64(4)}
	for i := 0; i < 5000; i++ {
		m["x"+strconv.Itoa(i)] = int64(1 + i%200)
	}
	body, err := Encode(map[string]any{"m": m})
	if err != nil {
		t.Fatal(err)
	}
	h, err := parseExtHandshake(body)
	if err != nil {
		t.Fatal(err)
	}
	if h.IDs["ut_metadata"] != 3 || h.IDs["ut_pex"] != 4 {
		t.Fatalf("used extensions were lost: %v", h.IDs)
	}
	if len(h.IDs) != 2 {
		t.Fatalf("%d extension names kept, want 2", len(h.IDs))
	}
}
