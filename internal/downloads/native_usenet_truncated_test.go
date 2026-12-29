package downloads

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/nntp/nntptest"
)

var reSegmentLine = regexp.MustCompile(`(?m)^\s*<segment [^>]*number="(\d+)"[^>]*>[^<]*</segment>\n`)

// keepFirstSegments drops every segment numbered above keep from the NZB.
func keepFirstSegments(nzb []byte, keep int) []byte {
	return reSegmentLine.ReplaceAllFunc(nzb, func(line []byte) []byte {
		m := reSegmentLine.FindSubmatch(line)
		if n, _ := strconv.Atoi(string(m[1])); n > keep {
			return nil
		}
		return line
	})
}

func TestNativeUsenetFileShorterThanItsArticlesSayIsDamaged(t *testing.T) {
	const segSize = 4096
	files := []nntptest.File{{Name: "Movie.2024.mkv", Size: 10 * segSize, SegSize: segSize, Seed: 4, Prefix: mkvMagic}}
	srv := nntptest.New()
	srv.AddSet("rel", files)
	h := newNativeHarness(t, srv, 2)

	nzb := keepFirstSegments(srv.NZB("rel", ""), 6)
	id, err := h.svc.native.Submit(context.Background(), h.cred, "Movie.2024", nzb)
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	done := h.waitCompleted(id, 20*time.Second)
	if !done.Failed {
		t.Fatalf("a video missing the end of its articles with no repair set must not complete as healthy: %+v", done)
	}
	st, err := os.Stat(filepath.Join(h.outputDir(id), "Movie.2024.mkv"))
	if err != nil {
		t.Fatalf("the partial file should stay for repair: %v", err)
	}
	if st.Size() != 10*segSize {
		t.Fatalf("the file should have its declared length so a recovery set sees the missing tail, got %d", st.Size())
	}
}
