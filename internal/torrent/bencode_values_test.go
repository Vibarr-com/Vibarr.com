package torrent

import (
	"errors"
	"strings"
	"testing"
)

func TestDecodeRefusesTooManyValues(t *testing.T) {
	for name, in := range map[string]string{
		"list": "l" + strings.Repeat("le", 2_000_001) + "e",
		"info": "d4:infod1:xl" + strings.Repeat("le", 2_000_001) + "eee",
	} {
		if len(in) > MaxTorrentFileBytes {
			t.Fatalf("%s: test input is over the file size limit", name)
		}
		if _, err := Decode([]byte(in)); !errors.Is(err, ErrBencodeTooManyValues) {
			t.Errorf("%s: err = %v, want ErrBencodeTooManyValues", name, err)
		}
	}
}

func TestDecodeRefusesTooManySmallDictionaries(t *testing.T) {
	in := "l" + strings.Repeat("d0:0:e", 900_000) + "e"
	if len(in) > MaxTorrentFileBytes {
		t.Fatal("test input is over the file size limit")
	}
	if _, err := Decode([]byte(in)); !errors.Is(err, ErrBencodeTooManyValues) {
		t.Errorf("err = %v, want ErrBencodeTooManyValues", err)
	}
}

func TestDecodeAcceptsLargeRealisticList(t *testing.T) {
	entry := "d6:lengthi1e4:pathl1:a1:b1:cee"
	v, err := Decode([]byte("l" + strings.Repeat(entry, maxTorrentFiles) + "e"))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(v.([]any)); n != maxTorrentFiles {
		t.Fatalf("decoded %d entries, want %d", n, maxTorrentFiles)
	}
}

func TestRawDictValueDoesNotBuildValues(t *testing.T) {
	many := "l" + strings.Repeat("le", 20000) + "e"
	info := "d4:name1:a1:x" + many + "e"
	data := []byte("d1:a" + many + "4:info" + info + "e")
	allocs := testing.AllocsPerRun(5, func() {
		got, err := RawDictValue(data, "info")
		if err != nil || string(got) != info {
			t.Fatalf("RawDictValue returned %d bytes, err %v", len(got), err)
		}
	})
	if allocs > 100 {
		t.Fatalf("RawDictValue made %.0f allocations, want only a few", allocs)
	}
}

func TestRawDictValueRejectsMalformedInput(t *testing.T) {
	for _, in := range []string{
		"", "le", "d", "de", "d1:a", "d1:ai1e", "d1:al", "d1:ad", "d1:adi1ei1ee4:infodee", "d1:ad+1:ai1ee4:infodee",
		"d1:ai01e4:infodee", "d1:a9:x4:infodee", "d1:ax4:infodee", "d1:a4:infodee",
		"d1:a" + strings.Repeat("l", 70) + strings.Repeat("e", 70) + "4:infodee",
	} {
		if got, err := RawDictValue([]byte(in), "info"); err == nil {
			t.Errorf("%q: got %q, want an error", in, got)
		}
	}
}

func TestParseMetaInfoDecodesOnce(t *testing.T) {
	info := "d6:lengthi1e4:name1:a12:piece lengthi16384e6:pieces20:" + strings.Repeat("h", 20) +
		"1:xl" + strings.Repeat("le", 20000) + "ee"
	data := []byte("d4:info" + info + "e")
	once := testing.AllocsPerRun(5, func() {
		if _, err := Decode(data); err != nil {
			t.Fatal(err)
		}
	})
	parse := testing.AllocsPerRun(5, func() {
		mi, err := ParseMetaInfo(data)
		if err != nil {
			t.Fatal(err)
		}
		if string(mi.InfoBytes) != info {
			t.Fatal("info bytes changed")
		}
	})
	if parse > once*1.5 {
		t.Fatalf("ParseMetaInfo made %.0f allocations, one decode makes %.0f", parse, once)
	}
}
