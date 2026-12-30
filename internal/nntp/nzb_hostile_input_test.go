package nntp

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

const oneSegment = `<segments><segment bytes="100" number="1">a@b</segment></segments>`

func TestParseNZBRejectsBrokenDocuments(t *testing.T) {
	for name, doc := range map[string]string{
		"truncated":         `<?xml version="1.0"?><nzb><file subject="&quot;a.mkv&quot;">` + oneSegment,
		"not xml":           "this is an HTML error page from an indexer",
		"no files":          `<?xml version="1.0"?><nzb></nzb>`,
		"file without segs": `<?xml version="1.0"?><nzb><file subject="&quot;a.mkv&quot;"><segments></segments></file></nzb>`,
		"empty message ids": `<?xml version="1.0"?><nzb><file subject="&quot;a.mkv&quot;"><segments><segment number="1"> </segment></segments></file></nzb>`,
		"unknown encoding":  `<?xml version="1.0" encoding="x-made-up"?><nzb><file subject="&quot;a.mkv&quot;">` + oneSegment + `</file></nzb>`,
		"over size limit":   strings.Repeat(" ", MaxNZBBytes+1),
	} {
		if n, err := ParseNZB([]byte(doc)); err == nil {
			t.Errorf("%s: accepted as %+v", name, n)
		}
	}
}

func TestParseNZBDoesNotExpandEntities(t *testing.T) {
	bomb := `<?xml version="1.0"?><!DOCTYPE nzb [<!ENTITY a "aaaaaaaaaaaaaaaaaaaa">` +
		`<!ENTITY b "&a;&a;&a;&a;&a;&a;&a;&a;&a;&a;"><!ENTITY c "&b;&b;&b;&b;&b;&b;&b;&b;&b;&b;">` +
		`<!ENTITY d "&c;&c;&c;&c;&c;&c;&c;&c;&c;&c;"><!ENTITY x SYSTEM "file:///etc/passwd">]>` +
		`<nzb><head><meta type="password">&d;&x;</meta></head><file subject="&d;&d;&x; &quot;&x;.mkv&quot;">` + oneSegment + `</file></nzb>`
	start := time.Now()
	n, err := ParseNZB([]byte(bomb))
	if took := time.Since(start); took > time.Second {
		t.Fatalf("parsing took %s", took)
	}
	if err != nil {
		return // refusing the document is fine too
	}
	for _, f := range n.Files {
		if len(f.Filename) > 300 || len(f.Subject) > 300 || strings.Contains(f.Filename+f.Subject, "root:") {
			t.Fatalf("entity was expanded: %q / %q", f.Filename, f.Subject)
		}
	}
	if len(n.Password) > 300 || strings.Contains(n.Password, "root:") {
		t.Fatalf("entity expanded into the password: %q", n.Password)
	}
}

func TestParseNZBReadsLatin1Subjects(t *testing.T) {
	body := "<nzb><file subject=\"Caf\xe9 &quot;Caf\xe9.S01E01.mkv&quot; yEnc (1/1)\">" + oneSegment + "</file></nzb>"
	for name, doc := range map[string]string{
		"declared":   "<?xml version=\"1.0\" encoding=\"iso-8859-1\" ?>" + body,
		"undeclared": "<?xml version=\"1.0\"?>" + body,
		"cp1252":     "<?xml version=\"1.0\" encoding=\"Windows-1252\"?>" + body,
	} {
		n, err := ParseNZB([]byte(doc))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got := n.Files[0].Filename; got != "Café.S01E01.mkv" {
			t.Errorf("%s: filename %q", name, got)
		}
	}
}

func TestParseNZBDownloadsEachPartOnce(t *testing.T) {
	doc := `<?xml version="1.0"?><nzb><file subject="&quot;a.mkv&quot;"><segments>
<segment bytes="100" number="1">one@x</segment>
<segment bytes="100" number="1">one@x</segment>
<segment bytes="100" number="2">two@x</segment>
<segment bytes="100" number="2">two-reposted@x</segment>
<segment bytes="100" number="3">three@x</segment>
</segments></file></nzb>`
	n, err := ParseNZB([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	if n.TotalSegments != 3 || n.TotalBytes != 300 || len(n.Files[0].Segments) != 3 {
		t.Fatalf("want 3 segments / 300 bytes, got %d / %d", n.TotalSegments, n.TotalBytes)
	}
	for i, want := range []string{"one@x", "two@x", "three@x"} {
		if got := n.Files[0].Segments[i].MessageID; got != want {
			t.Errorf("segment %d: %q, want %q", i+1, got, want)
		}
	}
}

func TestParseNZBAcceptsMissingSizesAndNumbers(t *testing.T) {
	doc := `<?xml version="1.0"?><nzb><file subject="&quot;a.mkv&quot;"><segments>
<segment>one@x</segment><segment>two@x</segment></segments></file></nzb>`
	n, err := ParseNZB([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	segs := n.Files[0].Segments
	if len(segs) != 2 || segs[0].Number != 1 || segs[1].Number != 2 || n.TotalBytes != 0 {
		t.Fatalf("unexpected result: %+v", segs)
	}
}

// A very large NZB (a release of roughly 150 GB) parses in bounded time.
func TestParseNZBHandlesVeryLargeDocuments(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><nzb xmlns="http://www.newzbin.com/DTD/2003/nzb">`)
	const files, perFile = 200, 1000
	for f := 0; f < files; f++ {
		fmt.Fprintf(&b, `<file poster="p@x" date="1700000000" subject="[%d/%d] &quot;big.part%03d.rar&quot; yEnc (1/%d)"><groups><group>alt.binaries.x</group></groups><segments>`, f+1, files, f+1, perFile)
		for s := 1; s <= perFile; s++ {
			fmt.Fprintf(&b, `<segment bytes="739811" number="%d">%08x-%04x-part%d.of.%d@example.invalid</segment>`, s, f*7919, s, s, perFile)
		}
		b.WriteString(`</segments></file>`)
	}
	b.WriteString(`</nzb>`)
	if b.Len() > MaxNZBBytes {
		t.Fatalf("test document is %d bytes, above the limit", b.Len())
	}
	start := time.Now()
	n, err := ParseNZB([]byte(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	if n.TotalSegments != files*perFile {
		t.Fatalf("segments = %d", n.TotalSegments)
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Fatalf("parsing %d MB took %s", b.Len()>>20, took)
	}
}
