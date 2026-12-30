package downloads

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/nntp/nntptest"
)

// An NZB that lists the same file twice downloads it once and completes.
func TestNativeUsenetNZBListingAFileTwiceCompletes(t *testing.T) {
	media := nntptest.File{Name: "movie.mkv", Size: 40 * 4096, SegSize: 4096, Seed: 5, Prefix: mkvMagic}
	srv := nntptest.New()
	srv.AddSet("rel", []nntptest.File{media})
	h := newProviderHarness(t, srv, 4)

	nzb := string(srv.NZB("rel", ""))
	start := strings.Index(nzb, "<file ")
	end := strings.Index(nzb, "</file>") + len("</file>")
	nzb = nzb[:end] + "\n" + nzb[start:end] + nzb[end:]

	id, err := h.svc.native.Submit(t.Context(), h.cred, "Movie.2020.1080p", []byte(nzb))
	if err != nil {
		t.Fatal(err)
	}
	dir := h.outputDir(id)
	done := h.waitCompleted(id, 20*time.Second)
	if done.Failed {
		t.Fatalf("a repeated NZB entry failed the download: %s", done.FailReason)
	}
	assertFilesIdentical(t, dir, []nntptest.File{media})
	if got := payloadFiles(t, dir); len(got) != 1 {
		t.Fatalf("expected only movie.mkv in Staging, got %v", got)
	}
	if got, want := srv.Stats().Bodies, int64(media.Segments()); got != want {
		t.Fatalf("articles fetched = %d, want %d", got, want)
	}
}

// The NZB lists every volume of a RAR set under the name of another volume, around in a circle.
// The articles carry the real names, and every volume ends up under its own name.
func TestNativeUsenetVolumesListedUnderEachOthersNamesUnpack(t *testing.T) {
	names := []string{"set.part1.rar", "set.part2.rar", "set.part3.rar", "set.part4.rar"}
	var files []nntptest.File
	for i, name := range names {
		p, err := filepath.Abs(filepath.Join(unpackFixtures, "parts5", name))
		if err != nil {
			t.Fatal(err)
		}
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, nntptest.File{Name: name, Subject: names[(i+1)%len(names)], Size: st.Size(), SegSize: 600, Path: p})
	}
	srv := nntptest.New()
	srv.AddSet("rel", files)
	h := newProviderHarness(t, srv, 3)
	id := h.submit("rel", "Movie.2020.1080p", "")
	dir := h.outputDir(id)
	done := h.waitCompleted(id, 20*time.Second)
	if done.Failed {
		t.Fatalf("download failed: %s", done.FailReason)
	}
	wantPayload(t, dir)
}

// A release posted with random names for every file, the recovery files included, is still
// repaired from its recovery files, and none of them is left behind.
func TestNativeUsenetRepairsAReleaseWhoseRecoveryFilesHaveRandomNames(t *testing.T) {
	names := []string{"set.part1.rar", "set.part2.rar", "set.part3.rar", "set.part4.rar", "set.par2", "set.vol0+2.par2", "set.vol2+4.par2"}
	var files []nntptest.File
	for i, name := range names {
		p, err := filepath.Abs(filepath.Join(unpackFixtures, "par2", name))
		if err != nil {
			t.Fatal(err)
		}
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, nntptest.File{Name: fmt.Sprintf("9c1f04be7d%02d", i), Size: st.Size(), SegSize: 512, Path: p})
	}
	srv := nntptest.New()
	srv.AddSet("rel", files)
	srv.Fault = func(_ string, file, part, _ int) nntptest.Fault {
		if file == 1 && part == 2 {
			return nntptest.FaultMissing
		}
		return nntptest.FaultNone
	}
	h := newProviderHarness(t, srv, 3)
	id := h.submit("rel", "Movie.2020.1080p", "")
	dir := h.outputDir(id)
	done := h.waitCompleted(id, 20*time.Second)
	if done.Failed {
		t.Fatalf("download failed: %s", done.FailReason)
	}
	wantPayload(t, dir)
	if got := payloadFiles(t, dir); strings.Join(got, ",") != "notes.txt,payload.bin" {
		t.Fatalf("Staging holds %v, want only the unpacked files", got)
	}
}
