package api

import "testing"

func TestCreatorVideosAreNeverFilmExtras(t *testing.T) {
	for rel, want := range map[string]bool{
		"Creators/foo/2024-03-05 - Big Interview [dQw4w9WgXcQ].mkv":      false,
		"Creators/foo/2024-03-05 - Official-Trailer [dQw4w9WgXcQ].mkv":   false,
		"Creators/foo/2024-03-05 - Clip [dQw4w9WgXcQ]-sample.mkv":        false,
		"Creators/foo/.tmp/2024-03-05 - Clip [dQw4w9WgXcQ].mkv":          true,
		"Creators/foo/2024-03-05 - Clip [dQw4w9WgXcQ] [Test Sample].mp4": true,
		"Movies/Dune (2021)/Dune-trailer.mkv":                            true,
		"Movies/Dune (2021)/Extras/Making Of.mkv":                        true,
	} {
		if got := isPlayerSamplePath(rel); got != want {
			t.Errorf("%q left out = %v, want %v", rel, got, want)
		}
	}
}
