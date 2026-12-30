package api

import "testing"

func TestSecondConvertedCopyIsLabelledLikeTheFirst(t *testing.T) {
	for name, want := range map[string]string{"A [Optimized].mp4": "Optimized", "A [Optimized 2].mp4": "Optimized", "A.mkv": "4K"} {
		if got := inferFileVariant(name, false, "4K"); got != want {
			t.Errorf("%q labelled %q, want %q", name, got, want)
		}
	}
}
