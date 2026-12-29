package downloads

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/nntp/nntptest"
)

// A missing sidecar file (.nfo) must not abort or fail a release whose media payload is intact.
func TestNativeUsenetMissingAuxiliaryFileDoesNotAbortNoPar2Release(t *testing.T) {
	media := nntptest.File{Name: "episode.mkv", Size: 20 * 4096, SegSize: 4096, Seed: 11}
	nfo := nntptest.File{Name: "episode.nfo", Size: 512, SegSize: 4096, Seed: 12}
	files := []nntptest.File{media, nfo}
	srv := nntptest.New()
	srv.AddSet("rel", files)
	srv.Fault = func(_ string, file, _, _ int) nntptest.Fault {
		if file == 1 {
			return nntptest.FaultMissing
		}
		return nntptest.FaultNone
	}
	h := newProviderHarness(t, srv, 2)
	id := h.submit("rel", "Show.S01E01.1080p", "")
	done := h.waitCompleted(id, 20*time.Second)
	if done.Failed {
		t.Fatalf("missing .nfo should not fail intact media release, got: %s", done.FailReason)
	}
	assertFilesIdentical(t, h.outputDir(id), []nntptest.File{media})
}

// Obfuscated NZBs hide .par2 extensions behind extensionless subjects; a few missing payload
// segments must not trigger a 1-segment no-PAR2 early abort before the hidden PAR2 files arrive.
func TestNativeUsenetObfuscatedPar2DoesNotAbortOnFirstMissingSegment(t *testing.T) {
	files := []nntptest.File{
		{Name: "part00.rar", Subject: "a1b2c3d4e5f601", Size: 30 * 4096, SegSize: 4096, Seed: 21},
		{Name: "part01.rar", Subject: "a1b2c3d4e5f602", Size: 30 * 4096, SegSize: 4096, Seed: 22},
		{Name: "data.vol00+20.par2", Subject: "a1b2c3d4e5f603", Size: 20 * 4096, SegSize: 4096, Seed: 23},
	}
	srv := nntptest.New()
	srv.AddSet("rel", files)
	srv.Fault = func(_ string, file, part, _ int) nntptest.Fault {
		if file < 2 && part == 5 {
			return nntptest.FaultMissing
		}
		return nntptest.FaultNone
	}
	h := newProviderHarness(t, srv, 4)
	id := h.submit("rel", "Obfuscated.Repairable", "")
	done := h.waitCompleted(id, 20*time.Second)
	if strings.Contains(done.FailReason, "stopped early") {
		t.Fatalf("stopped early despite obfuscated PAR2 volume covering the gaps: %q", done.FailReason)
	}
	if got, want := srv.Stats().Bodies, int64(2*29+20); got != want {
		t.Fatalf("expected all available articles including obfuscated PAR2 to be fetched: got %d, want %d", got, want)
	}
}

// A dead obfuscated release whose articles are mostly gone still aborts early and cleans Staging.
func TestNativeUsenetDeadObfuscatedReleaseStillAbortsEarly(t *testing.T) {
	files := make([]nntptest.File, 0, 6)
	for i := 0; i < 6; i++ {
		files = append(files, nntptest.File{
			Name:    "obf" + string(rune('a'+i)),
			Subject: "dead00000000" + string(rune('a'+i)),
			Size:    40 * 4096,
			SegSize: 4096,
			Seed:    uint64(30 + i),
		})
	}
	srv := nntptest.New()
	srv.AddSet("rel", files)
	srv.Fault = func(_ string, _, _, _ int) nntptest.Fault {
		return nntptest.FaultMissing
	}
	h := newProviderHarness(t, srv, 4)
	id := h.submit("rel", "Obfuscated.Dead", "")
	dir := h.outputDir(id)
	done := h.waitCompleted(id, 20*time.Second)
	if !done.Failed {
		t.Fatal("dead obfuscated release must fail")
	}
	if !strings.Contains(done.FailReason, "missing on your Usenet provider") || !strings.Contains(done.FailReason, "stopped early") {
		t.Fatalf("expected clear early-abort reason, got %q", done.FailReason)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("expected partial files removed after failure, stat: %v", err)
	}
}

// Missing articles confined to PAR2 files must not fail a release whose payload downloaded intact.
func TestNativeUsenetMissingPar2SegmentAloneDoesNotFailIntactRelease(t *testing.T) {
	media := nntptest.File{Name: "movie.mkv", Size: 20 * 4096, SegSize: 4096, Seed: 41}
	par2 := nntptest.File{Name: "movie.vol00+02.par2", Size: 2 * 4096, SegSize: 4096, Seed: 42}
	srv := nntptest.New()
	srv.AddSet("rel", []nntptest.File{media, par2})
	srv.Fault = func(_ string, file, _, _ int) nntptest.Fault {
		if file == 1 {
			return nntptest.FaultMissing
		}
		return nntptest.FaultNone
	}
	h := newProviderHarness(t, srv, 2)
	id := h.submit("rel", "Intact.Payload.MissingPar2", "")
	done := h.waitCompleted(id, 20*time.Second)
	if done.Failed {
		t.Fatalf("missing PAR2-only articles must not fail an intact payload, got: %s", done.FailReason)
	}
	assertFilesIdentical(t, h.outputDir(id), []nntptest.File{media})
}
