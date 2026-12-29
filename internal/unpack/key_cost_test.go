package unpack

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// lockedEntries builds a RAR5 whose files each carry a salt of their own, so every header costs
// the reader a separate key.
func lockedEntries(count int, kdf byte) []byte {
	out := append(append([]byte{}, rar5Signature...), rar5MainHeader...)
	for i := range count {
		rec := []byte{1, 0, 0, kdf}
		rec = binary.LittleEndian.AppendUint64(rec, uint64(i))
		rec = append(rec, make([]byte, 8+16)...)
		extra := append(appendVint(nil, uint64(len(rec))), rec...)
		name := fmt.Sprintf("f%03d.bin", i)
		body := appendVint([]byte{2, 0x03}, uint64(len(extra)))
		body = append(body, 0, 0) // no data, no flags
		body = append(body, 0)    // unpacked size
		body = appendVint(body, 0o100644)
		body = append(body, 0, 1, byte(len(name)))
		body = append(append(body, name...), extra...)
		out = append(out, rarBlock(body)...)
	}
	return append(out, rar5EndHeader...)
}

func TestListingAnArchiveWithCostlyKeysIsStopped(t *testing.T) {
	old := listingBase
	defer func() { listingBase = old }()
	p := filepath.Join(t.TempDir(), "release.rar")
	if err := os.WriteFile(p, lockedEntries(40, 13), 0o644); err != nil {
		t.Fatal(err)
	}
	a, err := locate(p)
	if err != nil {
		t.Fatal(err)
	}
	listingBase = time.Hour
	if plan, _, err := a.plan(context.Background(), Options{}, "secret"); err != nil || len(plan) != 40 {
		t.Fatalf("listing within the limit: %d entries, %v", len(plan), err)
	}
	listingBase = 20 * time.Millisecond
	_, _, err = a.plan(context.Background(), Options{}, "secret")
	wantKind(t, err, KindTooLarge)
}
