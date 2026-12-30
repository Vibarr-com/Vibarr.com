package nntp

import (
	"hash/crc32"
	"strconv"
	"testing"
)

func yencSeed(name string, data []byte) []byte {
	out := []byte("=ybegin line=128 size=" + strconv.Itoa(len(data)) + " name=" + name + "\r\n")
	for _, b := range data {
		c := b + 42
		switch c {
		case 0, '\n', '\r', '=':
			out = append(out, '=', c+64)
		default:
			out = append(out, c)
		}
	}
	out = append(out, "\r\n=yend size="+strconv.Itoa(len(data))+" crc32="+strconv.FormatUint(uint64(crc32.ChecksumIEEE(data)), 16)+"\r\n"...)
	return out
}

func FuzzDecodeYEnc(f *testing.F) {
	f.Add(yencSeed("a.bin", []byte("hello world")))
	f.Add(yencSeed("b.bin", []byte{0, 1, 2, 0xd6, 0xe0, 0xe3, 0x13, 255}))
	f.Add([]byte("=ybegin part=1 total=2 line=128 size=20 name=x.bin\r\n=ypart begin=1 end=10\r\nabcdefghij\r\n=yend size=10 part=1 pcrc32=00000000\r\n"))
	f.Add([]byte("=ybegin part=2 total=2 line=128 size=20 name=x.bin\r\n=ypart begin=11 end=20\r\n..klmno\r\n=yend size=10 part=2\r\n"))
	f.Add([]byte("=ybegin size=-1 name=\r\n=yend\r\n"))
	f.Add([]byte("=ybegin part=1 size=9223372036854775807 name=z\r\n=ypart begin=9223372036854775807 end=1\r\n=yend size=0\r\n"))
	f.Add([]byte("=ybegin"))
	f.Add([]byte(""))
	f.Fuzz(func(t *testing.T, raw []byte) {
		part, err := DecodeYEnc(raw)
		if err != nil {
			return
		}
		if part == nil {
			t.Fatal("nil part without error")
		}
		if len(part.Data) > len(raw) {
			t.Fatalf("decoded %d bytes from %d input bytes", len(part.Data), len(raw))
		}
		_ = ValidateYEncSegment(part, part.Part, part.Name, part.FileSize)
	})
}

func FuzzParseNZB(f *testing.F) {
	f.Add([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb">
<head><meta type="password">secret</meta></head>
<file poster="p" date="1700000000" subject="Show.S01E01 [1/2] - &quot;show.s01e01.mkv&quot; yEnc (1/2)">
<groups><group>alt.binaries.test</group></groups>
<segments><segment bytes="100" number="1">abc@example</segment><segment bytes="100" number="2">&lt;def@example&gt;</segment></segments>
</file></nzb>`))
	f.Add([]byte(`<?xml version="1.0" encoding="ISO-8859-1"?><nzb><file subject="caf` + "\xe9" + `.mkv"><segments><segment bytes="-5" number="0">x@y</segment></segments></file></nzb>`))
	f.Add([]byte(`<nzb><file subject=""><segments></segments></file></nzb>`))
	f.Add([]byte(`<nzb><file subject="a &quot;../../etc/passwd&quot; yEnc"><segments><segment bytes="9223372036854775807" number="1">a@b</segment><segment bytes="9223372036854775807" number="2">c@d</segment></segments></file></nzb>`))
	f.Add([]byte(`<nzb>`))
	f.Fuzz(func(t *testing.T, data []byte) {
		nzb, err := ParseNZB(data)
		if err != nil {
			return
		}
		if nzb == nil {
			t.Fatal("nil NZB without error")
		}
		for _, file := range nzb.Files {
			for _, seg := range file.Segments {
				if seg.Bytes < 0 || seg.MessageID == "" {
					t.Fatalf("bad segment %+v", seg)
				}
			}
		}
	})
}
