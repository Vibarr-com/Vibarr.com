package iptv

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func newMultiviewTestService(t *testing.T) (*Service, *db.Manager) {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	svc := NewService(dbm, dir)
	svc.Now = func() time.Time { return testNow }
	return svc, dbm
}

func seedMultiviewChannels(t *testing.T, svc *Service, count int) []Channel {
	t.Helper()
	var m3u string
	m3u = "#EXTM3U\n"
	for i := 1; i <= count; i++ {
		m3u += fmt.Sprintf("#EXTINF:-1 tvg-id=\"ch.%d\" tvg-logo=\"http://provider.example/secret/logo%d.png\" tvg-chno=\"%d\" group-title=\"Sports\",Sports %d\n", i, i, 100+i, i)
		m3u += fmt.Sprintf("http://provider.example/live/user/pass/%d.ts\n", i)
	}
	pl, err := svc.CreatePlaylist(context.Background(), SourceInput{
		Name:     "Sports Lineup",
		Content:  m3u,
		Filename: "sports.m3u",
	})
	if err != nil {
		t.Fatalf("CreatePlaylist: %v", err)
	}
	if _, err := svc.SyncPlaylist(context.Background(), pl.ID); err != nil {
		t.Fatalf("SyncPlaylist: %v", err)
	}
	chans, err := svc.ListChannels(context.Background(), ChannelFilter{IncludeDisabled: true})
	if err != nil || len(chans) != count {
		t.Fatalf("ListChannels: got %d, want %d (err=%v)", len(chans), count, err)
	}
	return chans
}

func TestValidateMultiviewLayoutCapsAndKidAllowlist(t *testing.T) {
	ctx := context.Background()
	svc, dbm := newMultiviewTestService(t)
	chans := seedMultiviewChannels(t, svc, 5)

	kidSafe := true
	if _, err := svc.UpdateChannel(ctx, chans[0].ID, ChannelUpdate{KidSafe: &kidSafe}); err != nil {
		t.Fatalf("UpdateChannel kid_safe: %v", err)
	}
	if _, err := svc.UpdateChannel(ctx, chans[1].ID, ChannelUpdate{KidSafe: &kidSafe}); err != nil {
		t.Fatalf("UpdateChannel kid_safe: %v", err)
	}
	disabled := false
	if _, err := svc.UpdateChannel(ctx, chans[4].ID, ChannelUpdate{Enabled: &disabled}); err != nil {
		t.Fatalf("UpdateChannel disabled: %v", err)
	}

	// Empty layout rejected.
	if _, err := svc.ValidateMultiviewLayout(ctx, 1, true, nil, 4); err == nil {
		t.Fatal("expected empty channel list to fail")
	}
	// Owner is still capped at MaxMultiviewTiles (4) so a single grid cannot exhaust provider/remux capacity.
	fiveIDs := []int64{chans[0].ID, chans[1].ID, chans[2].ID, chans[3].ID, chans[4].ID}
	if _, err := svc.ValidateMultiviewLayout(ctx, 1, true, fiveIDs, 10); err == nil {
		t.Fatal("expected 5-channel multiview layout to fail even for owner")
	}
	// Duplicate channel IDs rejected.
	if _, err := svc.ValidateMultiviewLayout(ctx, 1, true, []int64{chans[0].ID, chans[0].ID}, 4); err == nil {
		t.Fatal("expected duplicate channel IDs to fail")
	}
	// Disabled channel rejected with ErrNotFound.
	if _, err := svc.ValidateMultiviewLayout(ctx, 1, true, []int64{chans[0].ID, chans[4].ID}, 4); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for disabled channel, got %v", err)
	}

	// Insert a kid user row and verify non-kid-safe channels are refused.
	var kidID int64
	err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		res, ierr := tx.ExecContext(ctx,
			`INSERT INTO users (username, password_hash, role, created_at) VALUES ('kiddo', 'x', 'kid', '2026-01-01T00:00:00Z')`)
		if ierr != nil {
			return ierr
		}
		kidID, _ = res.LastInsertId()
		return nil
	})
	if err != nil {
		t.Fatalf("insert kid user: %v", err)
	}

	if _, err := svc.ValidateMultiviewLayout(ctx, kidID, false, []int64{chans[0].ID, chans[2].ID}, 4); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound when kid selects non-kid-safe channel, got %v", err)
	}

	layout, err := svc.ValidateMultiviewLayout(ctx, kidID, false, []int64{chans[0].ID, chans[1].ID}, 2)
	if err != nil {
		t.Fatalf("ValidateMultiviewLayout valid kid 2-up: %v", err)
	}
	if layout.Layout != "1x2" || len(layout.Tiles) != 2 || layout.GroupID == "" {
		t.Fatalf("unexpected layout: %+v", layout)
	}
	for _, tile := range layout.Tiles {
		if tile.LogoURL != LogoPath(tile.ChannelID) {
			t.Fatalf("tile logo URL leaked upstream address: %q", tile.LogoURL)
		}
	}
}

func TestMultiviewAtomicDryRunDoesNotEvictExistingStream(t *testing.T) {
	ctx := context.Background()
	svc, _ := newMultiviewTestService(t)
	chans := seedMultiviewChannels(t, svc, 4)
	slots := svc.ViewerSlots()

	// Viewer 1 and Viewer 2 each hold 1 active stream under maxHouseholdScreens=2.
	v1Ctx, rel1, ok := slots.ClaimChannel(ctx, "user:10", fmt.Sprintf("ch:%d", chans[0].ID), 2)
	if !ok {
		t.Fatal("viewer 1 initial claim failed")
	}
	defer rel1(false)

	_, rel2, ok := slots.ClaimChannel(ctx, "user:20", fmt.Sprintf("ch:%d", chans[1].ID), 2)
	if !ok {
		t.Fatal("viewer 2 initial claim failed")
	}
	defer rel2(false)

	// Viewer 1 now tries to open a 2-up Multiview ([ch0, ch2]), which needs 2 screens while only 1 is available to Viewer 1.
	_, err := svc.PrepareMultiview(ctx, MultiviewPrepareInput{
		UserID:              10,
		Viewer:              "user:10",
		IsOwner:             false,
		ChannelIDs:          []int64{chans[0].ID, chans[2].ID},
		MaxHouseholdScreens: 2,
		Slots:               slots,
	})
	if !errors.Is(err, ErrScreensInUse) {
		t.Fatalf("expected ErrScreensInUse, got %v", err)
	}
	// Critically, the dry-run failure must NOT have cancelled Viewer 1's already-running stream.
	if v1Ctx.Err() != nil {
		t.Fatal("failed multiview admission must not cancel the viewer's existing stream")
	}
}

func TestMultiviewSiblingTilesDoNotSelfEvictDuringHLSPlay(t *testing.T) {
	ctx := context.Background()
	svc, _ := newMultiviewTestService(t)
	chans := seedMultiviewChannels(t, svc, 4)
	slots := svc.ViewerSlots()

	// With max_streams=1, a non-owner 2-up Multiview is refused up front instead of opening and self-evicting.
	if _, err := svc.ValidateMultiviewLayout(ctx, 11, false, []int64{chans[0].ID, chans[1].ID}, 1); !errors.Is(err, ErrScreensInUse) {
		t.Fatalf("expected ErrScreensInUse when max_streams=1 for 2-up, got %v", err)
	}

	// With max_streams=2, Viewer 11 prepares a 2-up Multiview and streams segmented HLS on both tiles.
	layout, err := svc.PrepareMultiview(ctx, MultiviewPrepareInput{
		UserID:              11,
		Viewer:              "user:11",
		IsOwner:             false,
		ChannelIDs:          []int64{chans[0].ID, chans[1].ID},
		MaxHouseholdScreens: 2,
		Slots:               slots,
	})
	if err != nil {
		t.Fatalf("PrepareMultiview: %v", err)
	}

	chKey0 := fmt.Sprintf("ch:%d", chans[0].ID)
	chKey1 := fmt.Sprintf("ch:%d", chans[1].ID)

	// Tile 0 fetches playlist and enters linger (active=0).
	_, rel0Playlist, ok := slots.ClaimMultiviewChannel(ctx, "user:11", layout.GroupID, chKey0, 2)
	if !ok {
		t.Fatal("tile 0 playlist claim failed")
	}
	rel0Playlist(true)

	// Tile 1 fetches playlist and enters linger (must NOT steal tile 0's lingering slot).
	_, rel1Playlist, ok := slots.ClaimMultiviewChannel(ctx, "user:11", layout.GroupID, chKey1, 2)
	if !ok {
		t.Fatal("tile 1 playlist claim failed")
	}
	rel1Playlist(true)

	if got := slots.InUse(); got != 2 {
		t.Fatalf("expected 2 distinct tile slots in use during HLS linger, got %d", got)
	}

	// Both tiles now open overlapping segment streams simultaneously.
	segCtx0, rel0Seg, ok0 := slots.ClaimMultiviewChannel(ctx, "user:11", layout.GroupID, chKey0, 2)
	segCtx1, rel1Seg, ok1 := slots.ClaimMultiviewChannel(ctx, "user:11", layout.GroupID, chKey1, 2)
	if !ok0 || !ok1 {
		t.Fatalf("overlapping segment claims failed: ok0=%v ok1=%v", ok0, ok1)
	}
	if segCtx0.Err() != nil || segCtx1.Err() != nil {
		t.Fatal("sibling tile context was unexpectedly cancelled")
	}

	// Another household viewer cannot exceed max_streams=2 while both tiles are active.
	if slots.WouldAdmit("user:22", fmt.Sprintf("ch:%d", chans[2].ID), 2) {
		t.Fatal("second household viewer should not be admitted when 2/2 multiview screens are active")
	}

	// Viewer 11 switches Tile 1 from chans[1] to chans[2]; Tile 0 must keep playing uninterrupted!
	layout2, err := svc.PrepareMultiview(ctx, MultiviewPrepareInput{
		UserID:              11,
		Viewer:              "user:11",
		IsOwner:             false,
		ChannelIDs:          []int64{chans[0].ID, chans[2].ID},
		MaxHouseholdScreens: 2,
		Slots:               slots,
	})
	if err != nil {
		t.Fatalf("PrepareMultiview tile switch: %v", err)
	}
	if segCtx0.Err() != nil {
		t.Fatal("surviving sibling tile 0 was cancelled when tile 1 switched channels")
	}
	if segCtx1.Err() == nil {
		t.Fatal("replaced tile 1 context should have been cancelled when removed from layout")
	}

	chKey2 := fmt.Sprintf("ch:%d", chans[2].ID)
	segCtx2, rel2Seg, ok2 := slots.ClaimMultiviewChannel(ctx, "user:11", layout2.GroupID, chKey2, 2)
	if !ok2 || segCtx2.Err() != nil {
		t.Fatal("new tile 2 failed to claim after channel switch")
	}

	rel2Seg(false)
	rel1Seg(false)
	rel0Seg(false)
	slots.ReleaseMultiviewGroup(layout2.GroupID)

	if got := slots.InUse(); got != 0 {
		t.Fatalf("expected 0 slots in use after release, got %d", got)
	}
}

func TestMultiviewConcurrentAdmissionRace(t *testing.T) {
	ctx := context.Background()
	svc, _ := newMultiviewTestService(t)
	chans := seedMultiviewChannels(t, svc, 4)
	slots := svc.ViewerSlots()

	const callers = 8
	var admitted atomic.Int32
	var denied atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})

	for i := 0; i < callers; i++ {
		wg.Add(1)
		uid := int64(100 + i)
		go func() {
			defer wg.Done()
			<-start
			_, err := svc.PrepareMultiview(ctx, MultiviewPrepareInput{
				UserID:              uid,
				Viewer:              fmt.Sprintf("user:%d", uid),
				IsOwner:             false,
				ChannelIDs:          []int64{chans[0].ID, chans[1].ID},
				MaxHouseholdScreens: 4,
				Slots:               slots,
			})
			if err == nil {
				admitted.Add(1)
			} else if errors.Is(err, ErrScreensInUse) {
				denied.Add(1)
			} else {
				t.Errorf("unexpected error: %v", err)
			}
		}()
	}
	close(start)
	wg.Wait()

	if admitted.Load() != 2 || denied.Load() != 6 {
		t.Fatalf("expected 2 admitted 2-up groups (4 screens total) and 6 denied, got admitted=%d denied=%d", admitted.Load(), denied.Load())
	}
}
