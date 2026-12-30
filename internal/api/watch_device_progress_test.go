package api_test

import (
	"context"
	"database/sql"
	"net/http"
	"testing"
)

func storedDevicePosition(t *testing.T, h *exchangeHarness, key string) (float64, bool) {
	t.Helper()
	var pos float64
	err := h.dbm.Main.QueryRow("SELECT position_s FROM watch_progress WHERE rel_path = ?", key).Scan(&pos)
	if err == sql.ErrNoRows {
		return 0, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return pos, true
}

// A seek reported by a paired device right after a periodic save is stored, as it is for the browser player.
func TestDeviceSeekRightAfterSaveIsStored(t *testing.T) {
	h := newExchangeHarness(t, "owner1", "OwnerPass123!")
	seedWatchMovie(t, h, "Heat", []byte("HEAT"))
	dev := pairDevice(t, h)
	key := catalogItems(t, dev)[0].ProgressKey

	resp, raw := dev.do(t, http.MethodPut, "/api/v1/watch/v1/progress", map[string]any{"progress_key": key, "position_s": 600, "duration_s": 7200}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("periodic save = %d %s", resp.StatusCode, raw)
	}
	resp, _ = dev.do(t, http.MethodPut, "/api/v1/watch/v1/progress", map[string]any{"progress_key": key, "position_s": 4800, "duration_s": 7200}, nil)
	if pos, _ := storedDevicePosition(t, h, key); pos != 4800 {
		t.Fatalf("seek was answered %d but the saved resume point is %v s, want 4800", resp.StatusCode, pos)
	}
	// A small move inside the window is still throttled.
	resp, _ = dev.do(t, http.MethodPut, "/api/v1/watch/v1/progress", map[string]any{"progress_key": key, "position_s": 4805, "duration_s": 7200}, nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("near-identical report right after a save = %d, want 204", resp.StatusCode)
	}
}

// When a save fails in the database, the device's immediate retry must be stored, not throttled away.
func TestDeviceRetryAfterFailedSaveIsStored(t *testing.T) {
	h := newExchangeHarness(t, "owner1", "OwnerPass123!")
	seedWatchMovie(t, h, "Heat", []byte("HEAT"))
	dev := pairDevice(t, h)
	key := catalogItems(t, dev)[0].ProgressKey
	ctx := context.Background()

	if err := h.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "CREATE TRIGGER fail_progress_write BEFORE INSERT ON watch_progress BEGIN SELECT RAISE(ABORT, 'simulated write failure'); END")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	body := map[string]any{"progress_key": key, "position_s": 1500, "duration_s": 7200}
	resp, raw := dev.do(t, http.MethodPut, "/api/v1/watch/v1/progress", body, nil)
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("save with a failing database = %d %s (want 500)", resp.StatusCode, raw)
	}
	if err := h.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DROP TRIGGER fail_progress_write")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp, _ = dev.do(t, http.MethodPut, "/api/v1/watch/v1/progress", body, nil)
	if pos, ok := storedDevicePosition(t, h, key); !ok || pos != 1500 {
		t.Fatalf("retry after the failed save was answered %d and nothing was stored", resp.StatusCode)
	}
}
