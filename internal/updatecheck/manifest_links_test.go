package updatecheck

import "testing"

func TestManifestLinksStayOnProjectHosts(t *testing.T) {
	cases := []struct {
		name, link string
		kept       bool
	}{
		{"project site", "https://vibarr.com/download/", true},
		{"project site www", "https://www.vibarr.com/download/", true},
		{"project releases", "https://github.com/Vibarr-com/Vibarr.com/releases/tag/v1.0.0", true},
		{"other site", "https://example.com/download/", false},
		{"lookalike suffix", "https://vibarr.com.example.com/download/", false},
		{"lookalike prefix", "https://evilvibarr.com/download/", false},
		{"other account on the code host", "https://github.com/someone-else/Vibarr.com/releases/latest", false},
		{"account name prefix", "https://github.com/Vibarr-community/tool", false},
		{"dot segments out of the account", "https://github.com/Vibarr-com/../someone-else/tool", false},
		{"encoded dot segments", "https://github.com/Vibarr-com/%2e%2e/someone-else/tool", false},
		{"other port", "https://vibarr.com:8443/download/", false},
		{"trailing dot host", "https://vibarr.com./download/", false},
		{"plain http", "http://vibarr.com/download/", false},
		{"script scheme", "javascript:alert(1)", false},
		{"empty", "", false},
	}
	for _, tc := range cases {
		raw := []byte(`{"latest_version":"1.0.0","release_url":"` + tc.link + `","release_notes_url":"` + tc.link + `"}`)
		m, err := ParseAndValidateManifest(raw)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		wantURL, wantNotes := DefaultReleaseURL, DefaultReleaseNotesURL
		if tc.kept {
			wantURL, wantNotes = tc.link, tc.link
		}
		if m.ReleaseURL != wantURL {
			t.Errorf("%s: release_url = %q, want %q", tc.name, m.ReleaseURL, wantURL)
		}
		if m.ReleaseNotesURL != wantNotes {
			t.Errorf("%s: release_notes_url = %q, want %q", tc.name, m.ReleaseNotesURL, wantNotes)
		}
	}
}
