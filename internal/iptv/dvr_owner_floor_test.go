package iptv

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestDVRKeepsTheLibraryAboveTheOwnersDiskFloor(t *testing.T) {
	svc, dbm := newMultiviewTestService(t)
	if _, err := dbm.Main.Exec(`INSERT INTO settings (namespace, key, value_json, updated_at)
		VALUES ('general', 'disk_floor_gb', '50', '2026-01-01T00:00:00Z')
		ON CONFLICT (namespace, key) DO UPDATE SET value_json = excluded.value_json`); err != nil {
		t.Fatalf("set disk floor: %v", err)
	}
	ffBin, _ := makeMockFFmpeg(t)
	svc.FFmpegPath = func() string { return ffBin }
	up := startInfiniteTSServer(t, "TS")
	t.Cleanup(svc.ShutdownDVR)
	chans := seedSingleChannel(t, svc, up.URL+"/1.ts", false)

	mgr := svc.DVR()
	mgr.DiskCheckInterval = 30 * time.Millisecond
	var free atomic.Uint64
	mgr.FreeBytes = func(string) (uint64, error) { return free.Load(), nil }
	in := DVRStartInput{UserID: 2, ChannelID: chans[0].ID, MediaRoot: t.TempDir(), DurationMin: 60}

	// Just above the floor a recording would be stopped again at the first check, so it must not start.
	for _, space := range []uint64{40 << 30, 50<<30 + 512<<20} {
		free.Store(space)
		if _, err := mgr.Start(context.Background(), in); !errors.Is(err, ErrDVRInsufficientSpace) {
			t.Fatalf("start with %d MiB free: err=%v, want ErrDVRInsufficientSpace", space>>20, err)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(in.MediaRoot, DVRFolderName, "*")); len(left) != 0 {
		t.Fatalf("a refused recording left files behind: %v", left)
	}

	free.Store(100 << 30)
	rec, err := mgr.Start(context.Background(), in)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	// Still just above the floor: the recording must end before it is the one that crosses it.
	free.Store(50<<30 + 512<<20)
	cur := waitDVRFinished(t, mgr, rec.ID)
	if cur.Status != DVRStatusStopped || cur.StopReason != "low_disk_space" {
		t.Fatalf("status=%q reason=%q, want stopped/low_disk_space", cur.Status, cur.StopReason)
	}
}

func TestDVRReadsTheDiskFloorWhileTheDatabaseIsBusy(t *testing.T) {
	svc, dbm := newMultiviewTestService(t)
	if _, err := dbm.Main.Exec(`INSERT INTO settings (namespace, key, value_json, updated_at)
		VALUES ('general', 'disk_floor_gb', '3', '2026-01-01T00:00:00Z')
		ON CONFLICT (namespace, key) DO UPDATE SET value_json = excluded.value_json`); err != nil {
		t.Fatalf("set disk floor: %v", err)
	}
	tx, err := dbm.Main.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if got := svc.DVR().ownerDiskFloor(); got != 3<<30 {
		t.Fatalf("disk floor = %d GiB during a long write, want the owner's 3 GiB", got>>30)
	}
}
