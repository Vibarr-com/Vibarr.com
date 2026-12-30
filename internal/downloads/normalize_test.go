package downloads

import "testing"

func TestNormalizeClientURL(t *testing.T) {
	cases := []struct {
		kind, in, want string
	}{
		{ClientKindVibarrTorrent, "", builtInTorrentURL},
		{ClientKindVibarrTorrent, "http://127.0.0.1:9091/", builtInTorrentURL},
		{ClientKindVibarrUsenet, "  nntps://news.example.com:563  ", "nntps://news.example.com:563?conns=12"},
		{ClientKindVibarrUsenet, "nntps://user:pw@news.example.com:563?conns=4", "nntps://news.example.com:563?conns=4"},
	}
	for _, tc := range cases {
		if got := NormalizeClientURL(tc.kind, tc.in); got != tc.want {
			t.Fatalf("NormalizeClientURL(%q, %q) = %q, want %q", tc.kind, tc.in, got, tc.want)
		}
	}
}
