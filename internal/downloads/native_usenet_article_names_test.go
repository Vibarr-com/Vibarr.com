package downloads

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/nntp/nntptest"
)

// Some posts give every article of a file its own scrambled name. Those articles belong to the
// file all the same and the download must complete with every byte in place.
func TestNativeUsenetAcceptsAPostThatNamesEveryArticleDifferently(t *testing.T) {
	const segSize = 4096
	files := []nntptest.File{
		{Name: "a", Subject: "5f1c2d", Size: 23*segSize + 100, SegSize: segSize, Seed: 41, NamePerArticle: true},
		{Name: "b", Subject: "9a0e77", Size: 17 * segSize, SegSize: segSize, Seed: 42, NamePerArticle: true},
	}
	srv := nntptest.New()
	srv.AddSet("rel", files)
	h := newNativeHarness(t, srv, 4)
	id := h.submit("rel", "Per.Article.Names", "")
	done := h.waitCompleted(id, 20*time.Second)
	if done.Failed {
		t.Fatalf("job failed: %s", done.FailReason)
	}
	dir := h.outputDir(id)
	got := payloadFiles(t, dir)
	if len(got) != len(files) {
		t.Fatalf("expected %d files, got %v", len(files), got)
	}
	seen := map[string]bool{}
	for _, name := range got {
		p := filepath.Join(dir, name)
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		for i := range files {
			if st.Size() == files[i].Size && sha256File(t, p) == sha256Fake(t, &files[i]) {
				seen[files[i].Name] = true
			}
		}
	}
	if len(seen) != len(files) {
		t.Fatalf("not every posted file arrived whole: %v of %v", seen, got)
	}
}
