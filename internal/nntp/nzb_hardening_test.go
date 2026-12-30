package nntp

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestParseNZBDuplicateFilenamesLinearAndFileCountCap(t *testing.T) {
	// 1. 4,000 duplicate filenames must parse quickly (O(N), not O(N^2)) with unique disambiguated names.
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><nzb>`)
	for i := 0; i < 4000; i++ {
		fmt.Fprintf(&b, `<file poster="p" date="1" subject="dup &quot;same.bin&quot; (1/1)"><groups><group>alt.bin</group></groups><segments><segment bytes="10" number="1">m%d@ex</segment></segments></file>`, i)
	}
	b.WriteString(`</nzb>`)

	start := time.Now()
	nzb, err := ParseNZB([]byte(b.String()))
	if err != nil {
		t.Fatalf("ParseNZB(4000 dups): %v", err)
	}
	if len(nzb.Files) != 4000 {
		t.Fatalf("len(Files) = %d, want 4000", len(nzb.Files))
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("ParseNZB(4000 dups) took %v, expected linear time", elapsed)
	}

	// 2. Exceeding maxNZBFiles (20,000) must be rejected cleanly.
	var big strings.Builder
	big.WriteString(`<?xml version="1.0" encoding="UTF-8"?><nzb>`)
	for i := 0; i < 20005; i++ {
		fmt.Fprintf(&big, `<file poster="p" date="1" subject="f%d.bin"><segments><segment bytes="1" number="1">x%d@ex</segment></segments></file>`, i, i)
	}
	big.WriteString(`</nzb>`)
	if _, err := ParseNZB([]byte(big.String())); err == nil {
		t.Fatalf("expected >20000 NZB files to be rejected")
	}
}
