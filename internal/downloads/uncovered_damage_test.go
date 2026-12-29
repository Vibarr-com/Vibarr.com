package downloads

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/nntp/nntptest"
)

// A recovery set that is fine says nothing about a damaged video it does not list.
func TestDamagedVideoOutsideTheRecoverySetFailsTheDownload(t *testing.T) {
	const segSize = 1024
	mkv := []byte{0x1a, 0x45, 0xdf, 0xa3}
	cases := []struct {
		name    string
		extra   string // posted next to the archive set
		prefix  []byte
		damaged string
		fails   bool
	}{
		{name: "damaged video", extra: "Show.S01E02.1080p.mkv", prefix: mkv, damaged: "Show.S01E02.1080p.mkv", fails: true},
		{name: "damaged video under a scrambled name", extra: "a7f9c2e8b1d4", prefix: mkv, damaged: "a7f9c2e8b1d4", fails: true},
		{name: "intact video", extra: "Show.S01E02.1080p.mkv", prefix: mkv, damaged: "set.part3.rar"},
		{name: "damaged subtitle", extra: "Show.S01E02.1080p.srt", damaged: "Show.S01E02.1080p.srt"},
		{name: "damaged sample", extra: "show.s01e02.1080p-sample.mkv", prefix: mkv, damaged: "show.s01e02.1080p-sample.mkv"},
		{name: "damaged unknown file", extra: "c3d4e5f60718", damaged: "c3d4e5f60718"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var files []nntptest.File
			entries, err := os.ReadDir(filepath.Join(unpackFixtures, "par2"))
			if err != nil {
				t.Fatal(err)
			}
			for _, ent := range entries {
				data, err := os.ReadFile(filepath.Join(unpackFixtures, "par2", ent.Name()))
				if err != nil {
					t.Fatal(err)
				}
				files = append(files, nntptest.File{Name: ent.Name(), Size: int64(len(data)), SegSize: segSize, Data: data})
			}
			files = append(files, nntptest.File{Name: tc.extra, Size: 10 * segSize, SegSize: segSize, Seed: 9, Prefix: tc.prefix})
			srv := nntptest.New()
			srv.AddSet("rel", files)
			srv.Fault = func(_ string, file, part, _ int) nntptest.Fault {
				if files[file].Name == tc.damaged && part == 2 {
					return nntptest.FaultMissing
				}
				return nntptest.FaultNone
			}
			h := newNativeHarness(t, srv, 4)
			done := h.waitCompleted(h.submit("rel", "Show.S01.1080p", ""), 20*time.Second)
			if done.Failed != tc.fails {
				t.Fatalf("failed = %v, want %v: %s", done.Failed, tc.fails, done.FailReason)
			}
			if tc.fails && !strings.Contains(done.FailReason, "no recovery data covers it") {
				t.Fatalf("the reason must say what is wrong, got %q", done.FailReason)
			}
		})
	}
}
