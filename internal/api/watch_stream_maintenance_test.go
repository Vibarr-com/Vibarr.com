package api_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A paired device has a movie open and is not reading (paused or buffered). Exclusive
// maintenance must still be able to start: the open stream is ended instead of holding it back.
func TestOpenDeviceStreamDoesNotBlockMaintenance(t *testing.T) {
	h := newExchangeHarness(t, "owner1", "OwnerPass123!")
	seedWatchMovie(t, h, "Heat", []byte("HEAT"))
	if err := os.Truncate(filepath.Join(h.mediaDir, "Movies", "Heat", "Heat.mp4"), 256<<20); err != nil {
		t.Fatal(err)
	}
	dev := pairDevice(t, h)
	items := catalogItems(t, dev)
	if len(items) != 1 {
		t.Fatalf("catalog = %+v", items)
	}
	req, _ := http.NewRequest(http.MethodGet, h.ts.URL+"/api/v1/watch/v1/stream?item="+items[0].ItemID, nil)
	req.Header.Set("Authorization", "Bearer "+dev.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stream = %d", resp.StatusCode)
	}
	time.Sleep(200 * time.Millisecond)

	g := h.srv.Maintenance()
	g.DrainTimeout = 3 * time.Second
	release, err := g.Begin(context.Background())
	if err != nil {
		t.Fatalf("maintenance could not start while a device had a video open: %v", err)
	}
	release()
}
