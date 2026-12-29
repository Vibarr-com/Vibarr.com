package indexers

import "testing"

func TestNormalizeIndexerURLSchemeAndSuffixes(t *testing.T) {
	cases := []struct {
		name    string
		rawURL  string
		rawKey  string
		wantURL string
		wantKey string
		wantErr bool
	}{
		{
			name:    "public domain without scheme defaults to https and strips /api",
			rawURL:  "  api.nzbgeek.info/api/  ",
			rawKey:  "  abc123  ",
			wantURL: "https://api.nzbgeek.info",
			wantKey: "abc123",
		},
		{
			name:    "public domain with embedded apikey query extracts key",
			rawURL:  "api.nzbplanet.net/api?t=caps&apikey=secret99",
			rawKey:  "",
			wantURL: "https://api.nzbplanet.net",
			wantKey: "secret99",
		},
		{
			name:    "docker single-label host defaults to http",
			rawURL:  "prowlarr:9696/1/",
			rawKey:  "k1",
			wantURL: "http://prowlarr:9696/1",
			wantKey: "k1",
		},
		{
			name:    "loopback IP without scheme defaults to http",
			rawURL:  "127.0.0.1:9696/2/api",
			rawKey:  "k2",
			wantURL: "http://127.0.0.1:9696/2",
			wantKey: "k2",
		},
		{
			name:    "explicit ftp scheme rejected",
			rawURL:  "ftp://example.com/api",
			wantErr: true,
		},
		{
			name:    "javascript scheme rejected",
			rawURL:  "javascript:alert(1)",
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotURL, gotKey, err := normalizeIndexerURL(tc.rawURL, tc.rawKey)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for %q, got %q", tc.rawURL, gotURL)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error for %q: %v", tc.rawURL, err)
			}
			if gotURL != tc.wantURL || gotKey != tc.wantKey {
				t.Fatalf("got (%q, %q), want (%q, %q)", gotURL, gotKey, tc.wantURL, tc.wantKey)
			}
		})
	}
}
