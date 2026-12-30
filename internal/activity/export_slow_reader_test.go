package activity_test

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/activity"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
)

// stalledWriter accepts the first write and then blocks, like a client that stops reading a download.
type stalledWriter struct {
	once    sync.Once
	stalled chan struct{}
	release chan struct{}
	out     strings.Builder
}

func (w *stalledWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.stalled) })
	<-w.release
	return w.out.Write(p)
}

// An export to a client that has stopped reading must not hold the activity database: every event the
// server publishes while the export is stuck still has to be recorded.
func TestExportToAStalledClientDoesNotBlockNewEvents(t *testing.T) {
	for _, format := range []string{"csv", "json"} {
		t.Run(format, func(t *testing.T) {
			dir := t.TempDir()
			dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer dbm.Close()
			ctx := context.Background()
			bus := events.NewBus(dbm)
			const seeded = 2500
			for i := 0; i < seeded; i++ {
				if _, err := bus.Publish(ctx, "test.event", map[string]any{"n": i}, "test", "x"); err != nil {
					t.Fatal(err)
				}
			}

			w := &stalledWriter{stalled: make(chan struct{}), release: make(chan struct{})}
			type result struct {
				n   int
				err error
			}
			done := make(chan result, 1)
			go func() {
				n, err := activity.NewService(dbm).Export(ctx, activity.Query{}, w, format, activity.MaxExportRows)
				done <- result{n, err}
			}()
			select {
			case <-w.stalled:
			case <-time.After(10 * time.Second):
				t.Fatal("export never started writing")
			}

			pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			_, perr := bus.Publish(pctx, "test.during_export", map[string]any{}, "test", "y")
			cancel()
			close(w.release)
			res := <-done
			if perr != nil {
				t.Fatalf("publishing an event while the export client was stalled failed: %v", perr)
			}
			if res.err != nil {
				t.Fatalf("export failed: %v", res.err)
			}
			if res.n != seeded && res.n != seeded+1 {
				t.Fatalf("exported %d rows, want every one of the %d seeded events exactly once", res.n, seeded)
			}
			for _, id := range []string{"1", "1000", "2500"} {
				needle := "\n" + id + ","
				if format == "json" {
					needle = `"id":` + id + `,`
				}
				if strings.Count(w.out.String(), needle) != 1 {
					t.Errorf("event %s appears %d times in the export", id, strings.Count(w.out.String(), needle))
				}
			}
		})
	}
}
