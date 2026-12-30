package indexers

import "testing"

func TestIndexerProtocolIsNeverGuessed(t *testing.T) {
	for raw, want := range map[string]string{
		"newznab": "newznab", " Newznab ": "newznab", "usenet": "newznab",
		"torznab": "torznab", "TORRENT": "torznab",
	} {
		got, err := normalizeIndexerProtocol(raw)
		if err != nil || got != want {
			t.Errorf("normalizeIndexerProtocol(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{"", "nzb", "rss", "newznab2"} {
		if got, err := normalizeIndexerProtocol(raw); err == nil {
			t.Errorf("normalizeIndexerProtocol(%q) = %q, want an error", raw, got)
		}
	}
}
