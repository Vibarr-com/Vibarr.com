package subtext

import "testing"

func TestDecodeSubtitleTextMostlyUTF8WithStrayBytes(t *testing.T) {
	cases := []struct {
		name string
		raw  []byte
		want string
	}{
		{"stray curly apostrophe", []byte("Café déjà vu — it\x92s fine\n"), "Café déjà vu — it’s fine\n"},
		{"truncated final character", []byte("Żółć jest gorzka \xe2\x82"), "Żółć jest gorzka â‚"},
		{"legacy file stays legacy", []byte("d\xe9j\xe0 vu \xc3\xa9t\xe9\n"), "déjà vu Ã©té\n"},
		{"single legacy byte", []byte("caf\xe9\n"), "café\n"},
	}
	for _, tc := range cases {
		if got := DecodeSubtitleText(tc.raw); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}
