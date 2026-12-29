package subtext

import (
	"testing"
	"unicode/utf16"
	"unicode/utf8"
)

func utf16Bytes(s string, bigEndian, bom bool) []byte {
	var out []byte
	units := utf16.Encode([]rune(s))
	if bom {
		units = append([]uint16{0xFEFF}, units...)
	}
	for _, u := range units {
		if bigEndian {
			out = append(out, byte(u>>8), byte(u))
		} else {
			out = append(out, byte(u), byte(u>>8))
		}
	}
	return out
}

func TestDecodeSubtitleTextEncodings(t *testing.T) {
	const plain = "1\n00:00:01,000 --> 00:00:02,000\nCafé — “déjà vu” €5\n"
	cjk := "1\n00:00:01,000 --> 00:00:02,000\n一个人开会\n\n2\n00:00:03,000 --> 00:00:04,000\n一切都好\n"
	cases := []struct {
		name string
		raw  []byte
		want string
	}{
		{"utf8", []byte(plain), plain},
		{"utf8 bom", append([]byte{0xEF, 0xBB, 0xBF}, plain...), plain},
		{"utf16le bom", utf16Bytes(plain, false, true), plain},
		{"utf16be bom", utf16Bytes(plain, true, true), plain},
		{"utf16le bom odd trailing byte", append(utf16Bytes(plain, false, true), 0x0A), plain},
		{"utf16le no bom", utf16Bytes(plain, false, false), plain},
		{"utf16be no bom", utf16Bytes(plain, true, false), plain},
		{"utf16le no bom with CJK", utf16Bytes(cjk, false, false), cjk},
		{"utf16be no bom with CJK", utf16Bytes(cjk, true, false), cjk},
		{"utf16le no bom odd trailing byte", append(utf16Bytes(plain, false, false), 0x0A), plain},
		{"windows-1252", []byte("Caf\xe9 \x97 \x93d\xe9j\xe0 vu\x94 \x805\n"), "Café — “déjà vu” €5\n"},
		{"windows-1252 undefined byte", []byte("a\x81b\xe9\n"), "a\ufffdbé\n"},
		{"empty", nil, ""},
		{"bom only", []byte{0xFF, 0xFE}, ""},
		{"lone surrogate", []byte{0xFF, 0xFE, 0x00, 0xD8, 'a', 0}, "\ufffda"},
	}
	for _, tc := range cases {
		got := DecodeSubtitleText(tc.raw)
		if got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
		if !utf8.ValidString(got) {
			t.Errorf("%s: output is not valid UTF-8", tc.name)
		}
	}
}
