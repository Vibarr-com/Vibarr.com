package nntp

import (
	"runtime"
	"strings"
	"testing"
)

// The file limit is applied while reading: nothing after the entry that passes it is read.
func TestParseNZBStopsReadingAtFileLimit(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb">`)
	b.WriteString(strings.Repeat("<file/>", maxNZBFiles+1))
	b.WriteString(`<file subject="cut off`)
	_, err := ParseNZB([]byte(b.String()))
	if err == nil || !strings.Contains(err.Error(), "NZB contains too many files") {
		t.Fatalf("want the too many files error, got %v", err)
	}
}

func TestParseNZBFileLimitBoundsMemory(t *testing.T) {
	data := []byte("<nzb>" + strings.Repeat("<file/>", 400000) + "</nzb>")
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	_, err := ParseNZB(data)
	runtime.ReadMemStats(&after)
	if err == nil || !strings.Contains(err.Error(), "NZB contains too many files") {
		t.Fatalf("want the too many files error, got %v", err)
	}
	if used := after.TotalAlloc - before.TotalAlloc; used > 24<<20 {
		t.Fatalf("parsing allocated %d MiB for a %d KiB NZB", used>>20, len(data)>>10)
	}
}

func TestParseNZBSegmentLimit(t *testing.T) {
	data := []byte(`<nzb><file subject="a">` + "<segments>" +
		strings.Repeat("<segment/>", maxNZBSegments+1) + "</segments></file></nzb>")
	_, err := ParseNZB(data)
	if err == nil || !strings.Contains(err.Error(), "NZB contains too many segments") {
		t.Fatalf("want the too many segments error, got %v", err)
	}
}

func TestParseNZBStreamedFieldsAndOrder(t *testing.T) {
	data := []byte(`<?xml version="1.0" encoding="UTF-8"?>
<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb">
 <head><meta type="title">x</meta><meta type="password">secret</meta></head>
 <file poster="p1" date="111" subject="&quot;b.rar&quot; yEnc (1/2)">
  <groups><group>alt.one</group><group>alt.two</group></groups>
  <segments>
   <segment bytes="20" number="2">two@x</segment>
   <segment bytes="10" number="1">one@x</segment>
  </segments>
 </file>
 <other><file subject="nested"><segments><segment bytes="1" number="1">n@x</segment></segments></file></other>
 <file poster="p2" date="222" subject="&quot;a.rar&quot; yEnc (1/1)">
  <groups><group>alt.one</group></groups>
  <segments><segment bytes="5" number="1">three@x</segment></segments>
 </file>
</nzb> trailing`)
	n, err := ParseNZB(data)
	if err != nil {
		t.Fatal(err)
	}
	if n.Password != "secret" || len(n.Files) != 2 || n.TotalBytes != 35 || n.TotalSegments != 3 {
		t.Fatalf("unexpected result: %+v", n)
	}
	f := n.Files[0]
	if f.Filename != "b.rar" || f.Poster != "p1" || f.Date != 111 || len(f.Groups) != 2 || f.Groups[1] != "alt.two" ||
		len(f.Segments) != 2 || f.Segments[0].MessageID != "one@x" || f.Segments[1].Bytes != 20 {
		t.Fatalf("unexpected first file: %+v", f)
	}
	if g := n.Files[1]; g.Filename != "a.rar" || g.Date != 222 || g.Segments[0].MessageID != "three@x" {
		t.Fatalf("unexpected second file: %+v", g)
	}
}
