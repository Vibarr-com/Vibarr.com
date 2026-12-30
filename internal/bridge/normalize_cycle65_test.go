package bridge

import "testing"

func TestNormalizeBridgeURLBareHostAndSubpaths(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"127.0.0.1:7878/api/v3/", "http://127.0.0.1:7878"},
		{"radarr:7878/radarr/api/v3/movie", "http://radarr:7878/radarr"},
		{"https://media.example.com/sonarr/api/v3/system/status", "https://media.example.com/sonarr"},
		{"prowlarr:9696/api/v1/indexer", "http://prowlarr:9696"},
		{"ftp://radarr:7878/api/v3", "ftp://radarr:7878"},
		{"javascript:alert(1)", "javascript:alert(1)"},
	}
	for _, tc := range cases {
		if got := NormalizeBridgeURL(tc.raw); got != tc.want {
			t.Errorf("NormalizeBridgeURL(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}
