package iptv

import (
	"errors"
	"io"
	"runtime"
	"strings"
	"testing"
	"time"
)

// One XML element holding hundreds of megabytes (a tiny file once gzip-compressed) must be refused
// before it is buffered: the guide cap alone let a 2 MB download grow the process by ~1 GB.
func TestParseXMLTVBoundsOversizedElements(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	cases := map[string]func(w io.Writer){
		"huge title text": func(w io.Writer) {
			_, _ = io.WriteString(w, `<tv><programme start="20261215120000 +0000" stop="20261215130000 +0000" channel="x"><title>`)
			writeRepeated(w, "A", 96<<20)
			_, _ = io.WriteString(w, `</title></programme></tv>`)
		},
		"huge attribute": func(w io.Writer) {
			_, _ = io.WriteString(w, `<tv><programme start="20261215120000 +0000" channel="`)
			writeRepeated(w, "B", 96<<20)
			_, _ = io.WriteString(w, `"><title>t</title></programme></tv>`)
		},
		"millions of child elements": func(w io.Writer) {
			_, _ = io.WriteString(w, `<tv><programme start="20261215120000 +0000" stop="20261215130000 +0000" channel="x">`)
			writeRepeated(w, "<desc>a</desc>", 96<<20)
			_, _ = io.WriteString(w, `</programme></tv>`)
		},
		"huge text between elements": func(w io.Writer) {
			_, _ = io.WriteString(w, `<tv>`)
			writeRepeated(w, "C", 96<<20)
			_, _ = io.WriteString(w, `</tv>`)
		},
		"huge unknown element": func(w io.Writer) {
			_, _ = io.WriteString(w, `<tv><junk>`)
			writeRepeated(w, "D", 96<<20)
			_, _ = io.WriteString(w, `</junk></tv>`)
		},
	}
	for name, write := range cases {
		t.Run(name, func(t *testing.T) {
			pr, pw := io.Pipe()
			go func() {
				write(pw)
				_ = pw.Close()
			}()
			var before, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			_, err := parseXMLTVCapped(pr, now, MaxEPGBytes)
			runtime.ReadMemStats(&after)
			_, _ = io.Copy(io.Discard, pr) // let the writer goroutine finish
			if !errors.Is(err, ErrTooLarge) {
				t.Fatalf("expected ErrTooLarge, got %v", err)
			}
			if grew := (after.TotalAlloc - before.TotalAlloc) >> 20; grew > 48 {
				t.Fatalf("parser allocated %d MiB before refusing an oversized element", grew)
			}
		})
	}

	// Ordinary long descriptions (a few KiB) still parse.
	long := strings.Repeat("Long synopsis. ", 600)
	doc := `<tv><channel id="x"><display-name>X</display-name></channel><programme start="20261215120000 +0000" stop="20261215130000 +0000" channel="x"><title>T</title><desc>` + long + `</desc></programme></tv>`
	progs, err := parseXMLTVCapped(strings.NewReader(doc), now, MaxEPGBytes)
	if err != nil || len(progs) != 1 || len(progs[0].Description) < 8000 {
		t.Fatalf("normal guide must still parse: err=%v progs=%d", err, len(progs))
	}
}

func writeRepeated(w io.Writer, s string, total int) {
	chunk := []byte(strings.Repeat(s, (64<<10)/len(s)))
	for written := 0; written < total; written += len(chunk) {
		if _, err := w.Write(chunk); err != nil {
			return
		}
	}
}

// Grabbers that merge several feeds repeat the same programme; the guide must show it once.
func TestParseXMLTVDropsExactDuplicateProgrammes(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	doc := `<tv>
<programme start="20261215120000 +0000" stop="20261215130000 +0000" channel="x"><title>Same</title></programme>
<programme start="20261215120000 +0000" stop="20261215130000 +0000" channel="x"><title>Same</title></programme>
<programme start="20261215130000 +0100" stop="20261215140000 +0100" channel="x"><title>Same</title></programme>
<programme start="20261215120000 +0000" stop="20261215130000 +0000" channel="y"><title>Same</title></programme>
<programme start="20261215123000 +0000" stop="20261215133000 +0000" channel="x"><title>Overlap</title></programme>
</tv>`
	progs, err := parseXMLTVCapped(strings.NewReader(doc), now, MaxEPGBytes)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(progs) != 3 {
		t.Fatalf("expected 3 programmes (x/Same, x/Overlap, y/Same), got %d: %+v", len(progs), progs)
	}
}

// Plain XMLTV streams must enforce maxDecompressed just like gzipped streams, and the streaming
// guide cap stays larger than the in-memory upload cap so large multi-day provider guides succeed.
func TestParseXMLTVPlainCapAndUploadBounds(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	doc := `<tv><programme start="20261215120000 +0000" stop="20261215130000 +0000" channel="x"><title>` + strings.Repeat("Z", 200) + `</title></programme></tv>`
	if _, err := parseXMLTVCapped(strings.NewReader(doc), now, 100); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("expected ErrTooLarge for capped plain xmltv, got %v", err)
	}
	if MaxEPGBytes < 1<<30 {
		t.Fatalf("expected MaxEPGBytes >= 1 GiB for large streaming guides, got %d", MaxEPGBytes)
	}
	if MaxEPGUploadBytes <= 0 || MaxEPGUploadBytes >= MaxEPGBytes {
		t.Fatalf("expected MaxEPGUploadBytes (%d) to stay strictly below MaxEPGBytes (%d)", MaxEPGUploadBytes, MaxEPGBytes)
	}
}
