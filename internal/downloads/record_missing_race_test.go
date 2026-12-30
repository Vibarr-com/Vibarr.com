package downloads

import (
	"fmt"
	"sync"
	"testing"

	"github.com/vibarr/vibarr/internal/nntp"
)

func TestRecordMissingDoesNotDoubleCountWithLoadRepairBudget(t *testing.T) {
	const numSegs = 200
	const segBytes = 1000
	segs := make([]nntp.NZBSegment, numSegs)
	for i := range segs {
		segs[i] = nntp.NZBSegment{
			Number:    i + 1,
			Bytes:     segBytes,
			MessageID: fmt.Sprintf("seg-%d@example.invalid", i),
		}
	}
	job := &nativeUsenetJob{
		NZB: &nntp.NZB{
			Files: []nntp.NZBFile{
				{
					Filename:   "Movie.2026.1080p.mkv",
					TotalBytes: numSegs * segBytes,
					Segments:   segs,
				},
				{
					Filename:   "Movie.2026.1080p.vol00+99.par2",
					TotalBytes: 10 * numSegs * segBytes, // ample PAR2 budget so recordMissing never halts
					Segments:   []nntp.NZBSegment{{Number: 1, Bytes: 10 * numSegs * segBytes, MessageID: "par2@example.invalid"}},
				},
			},
		},
		TotalSegments:   numSegs + 1,
		MissingSegments: map[string]bool{},
		FileNames:       map[string]string{},
	}
	run := &nativeRun{job: job}
	run.loadRepairBudget()

	stopReload := make(chan struct{})
	var reloadWG sync.WaitGroup
	reloadWG.Add(1)
	go func() {
		defer reloadWG.Done()
		for {
			select {
			case <-stopReload:
				return
			default:
				run.loadRepairBudget()
			}
		}
	}()

	var workerWG sync.WaitGroup
	for _, s := range segs {
		seg := s
		workerWG.Add(1)
		go func() {
			defer workerWG.Done()
			run.recordMissing(seg, false, false)
			// Recording the same segment twice must also be idempotent.
			run.recordMissing(seg, false, false)
		}()
	}
	workerWG.Wait()
	close(stopReload)
	reloadWG.Wait()

	run.mu.Lock()
	gotMissingBytes := run.dataMissingBytes
	run.mu.Unlock()
	wantMissingBytes := int64(numSegs * segBytes)
	if gotMissingBytes != wantMissingBytes {
		t.Fatalf("dataMissingBytes = %d, want %d (double-counted or lost)", gotMissingBytes, wantMissingBytes)
	}
}
