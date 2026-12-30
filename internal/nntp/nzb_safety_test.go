package nntp

import (
	"math"
	"strings"
	"testing"
)

func TestParseNZBDuplicateAndCollidingFilenamesAreUnique(t *testing.T) {
	nzb := `<?xml version="1.0" encoding="UTF-8"?>
<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb">
  <file poster="a" date="1700000000" subject='[1/4] "movie_2.mkv" yEnc (1/1)'>
    <groups><group>alt.binaries.test</group></groups>
    <segments><segment bytes="100" number="1">m1@example</segment></segments>
  </file>
  <file poster="a" date="1700000000" subject='[2/4] "movie.mkv" yEnc (1/1)'>
    <groups><group>alt.binaries.test</group></groups>
    <segments><segment bytes="100" number="1">m2@example</segment></segments>
  </file>
  <file poster="a" date="1700000000" subject='[3/4] "MOVIE.MKV" yEnc (1/1)'>
    <groups><group>alt.binaries.test</group></groups>
    <segments><segment bytes="100" number="1">m3@example</segment></segments>
  </file>
  <file poster="a" date="1700000000" subject='[4/4] "movie_3.mkv" yEnc (1/1)'>
    <groups><group>alt.binaries.test</group></groups>
    <segments><segment bytes="100" number="1">m4@example</segment></segments>
  </file>
</nzb>`

	doc, err := ParseNZB([]byte(nzb))
	if err != nil {
		t.Fatalf("ParseNZB: %v", err)
	}
	if len(doc.Files) != 4 {
		t.Fatalf("expected 4 files, got %d", len(doc.Files))
	}
	seen := map[string]bool{}
	for _, f := range doc.Files {
		low := strings.ToLower(f.Filename)
		if seen[low] {
			t.Fatalf("duplicate case-folded filename %q in parsed NZB: %+v", f.Filename, doc.Files)
		}
		seen[low] = true
	}
}

func TestParseNZBClampsHugeSegmentBytesWithoutOverflow(t *testing.T) {
	nzb := `<?xml version="1.0" encoding="UTF-8"?>
<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb">
  <file poster="a" date="1700000000" subject='"huge1.mkv" yEnc (1/2)'>
    <groups><group>alt.binaries.test</group></groups>
    <segments>
      <segment bytes="9223372036854775807" number="1">s1@example</segment>
      <segment bytes="9223372036854775807" number="2">s2@example</segment>
    </segments>
  </file>
  <file poster="a" date="1700000000" subject='"huge2.mkv" yEnc (1/2)'>
    <groups><group>alt.binaries.test</group></groups>
    <segments>
      <segment bytes="9223372036854775807" number="1">s3@example</segment>
      <segment bytes="9223372036854775807" number="2">s4@example</segment>
    </segments>
  </file>
</nzb>`

	doc, err := ParseNZB([]byte(nzb))
	if err != nil {
		t.Fatalf("ParseNZB: %v", err)
	}
	if doc.TotalBytes <= 0 {
		t.Fatalf("TotalBytes overflowed: %d", doc.TotalBytes)
	}
	for _, f := range doc.Files {
		if f.TotalBytes <= 0 {
			t.Fatalf("file %q TotalBytes overflowed: %d", f.Filename, f.TotalBytes)
		}
		for _, seg := range f.Segments {
			if seg.Bytes > maxSegmentBytes {
				t.Fatalf("segment bytes %d exceeded ceiling %d", seg.Bytes, maxSegmentBytes)
			}
		}
	}
	if sum := saturatingAddInt64(math.MaxInt64-5, 100); sum != math.MaxInt64 {
		t.Fatalf("saturatingAddInt64 did not saturate: %d", sum)
	}
}

func TestParseNZBListsARepeatedFileEntryOnce(t *testing.T) {
	entry := `
  <file poster="a" date="1700000000" subject='[1/1] "movie.mkv" yEnc (1/2)'>
    <groups><group>alt.binaries.test</group></groups>
    <segments>
      <segment bytes="100" number="1">m1@example</segment>
      <segment bytes="100" number="2">m2@example</segment>
    </segments>
  </file>`
	nzb := `<?xml version="1.0" encoding="UTF-8"?><nzb xmlns="http://www.newzbin.com/DTD/2003/nzb">` +
		entry + entry + `
  <file poster="a" date="1700000000" subject='[2/2] "movie.nfo" yEnc (1/1)'>
    <groups><group>alt.binaries.test</group></groups>
    <segments><segment bytes="50" number="1">n1@example</segment></segments>
  </file>
</nzb>`
	doc, err := ParseNZB([]byte(nzb))
	if err != nil {
		t.Fatalf("ParseNZB: %v", err)
	}
	if len(doc.Files) != 2 {
		t.Fatalf("expected the repeated entry to be listed once (2 files), got %d: %+v", len(doc.Files), doc.Files)
	}
	if doc.TotalSegments != 3 || doc.TotalBytes != 250 {
		t.Fatalf("totals counted the repeated entry: segments=%d bytes=%d", doc.TotalSegments, doc.TotalBytes)
	}
	if doc.Files[0].Filename != "movie.mkv" || doc.Files[1].Filename != "movie.nfo" {
		t.Fatalf("unexpected names: %s, %s", doc.Files[0].Filename, doc.Files[1].Filename)
	}
}
