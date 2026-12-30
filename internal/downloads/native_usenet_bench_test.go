package downloads

import (
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/nntp/nntptest"
)

func envInt(name string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil && v > 0 {
		return v
	}
	return def
}

// benchDownload runs whole jobs through the engine against the in-process fake provider.
// VIBARR_USENET_BENCH_MB sets the release size (default 128 MB).
func benchDownload(b *testing.B, conns int, files []nntptest.File, bodyDelay time.Duration) {
	srv := nntptest.New()
	srv.AddSet("rel", files)
	srv.BodyDelay = bodyDelay
	var total int64
	for i := range files {
		total += files[i].Size
	}
	h := newNativeHarness(b, srv, conns)
	b.SetBytes(total)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		id, err := h.svc.native.Submit(b.Context(), h.cred, fmt.Sprintf("Bench.Run.%d", i), srv.NZB("rel", ""))
		if err != nil {
			b.Fatal(err)
		}
		for {
			if c := h.completed(id); c != nil {
				if c.Failed {
					b.Fatalf("job failed: %s", c.FailReason)
				}
				break
			}
			time.Sleep(2 * time.Millisecond)
		}
		b.StopTimer()
		if err := h.svc.native.Remove(id, true); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
	}
}

// One large file, as fast as the machine allows.
func BenchmarkNativeUsenetDownloadSingleFile(b *testing.B) {
	size := int64(envInt("VIBARR_USENET_BENCH_MB", 128)) << 20
	for _, conns := range []int{10, 20, 30} {
		b.Run(fmt.Sprintf("conns=%d", conns), func(b *testing.B) {
			benchDownload(b, conns, []nntptest.File{{Name: "movie.mkv", Size: size, SegSize: 700 << 10, Seed: 1}}, 0)
		})
	}
}

// A split archive of many small volumes from a provider that takes 20 ms per article: this is
// where time lost between files shows.
func BenchmarkNativeUsenetDownloadManyVolumesSlowProvider(b *testing.B) {
	var files []nntptest.File
	for i := 1; i <= 24; i++ {
		files = append(files, nntptest.File{Name: fmt.Sprintf("movie.part%02d.rar.bin", i), Size: 64 * 245760, SegSize: 245760, Seed: uint64(i)})
	}
	for _, conns := range []int{10, 20, 30} {
		b.Run(fmt.Sprintf("conns=%d", conns), func(b *testing.B) {
			benchDownload(b, conns, files, 20*time.Millisecond)
		})
	}
}
