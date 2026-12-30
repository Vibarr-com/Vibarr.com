package hunt

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/decision"
	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
)

func TestDigitalReleaseDateGatesAutoHuntWithoutBlockingClassicOrManualSearch(t *testing.T) {
	fs := &fakeSearcher{
		results: []indexers.SearchResult{
			{IndexerID: 2, IndexerName: "NzbIdx", Protocol: "newznab", Title: "Future.Blockbuster.2026.1080p.CAM-GRP", SizeGB: 2.4, Link: nzbLink("nzb.local/dl/cam")},
			{IndexerID: 2, IndexerName: "NzbIdx", Protocol: "newznab", Title: "Future.Blockbuster.2026.1080p.WEB-DL.H264-GRP", SizeGB: 4.2, Link: nzbLink("nzb.local/dl/f1")},
			{IndexerID: 2, IndexerName: "NzbIdx", Protocol: "newznab", Title: "Released.Today.2026.1080p.WEB-DL.H264-GRP", SizeGB: 4.5, Link: nzbLink("nzb.local/dl/t1")},
			{IndexerID: 2, IndexerName: "NzbIdx", Protocol: "newznab", Title: "Classic.Film.1985.1080p.BluRay.H264-GRP", SizeGB: 6.1, Link: nzbLink("nzb.local/dl/c1")},
		},
	}
	dbm, mov, _, dl, h := newTestEnv(t, fs)
	ctx := context.Background()
	addHeldProvider(t, dl, "Provider-Main")

	// Create a permissive custom profile with zero reject flags to prove the digital date gate still holds.
	store := decision.NewStore(dbm)
	permissive, err := store.Create(ctx, decision.IntentProfile{
		ID:              "permissive-custom",
		Name:            "Permissive Custom",
		AllowedRes:      []string{"1080p", "720p"},
		HardRejectFlags: []string{},
	})
	if err != nil {
		t.Fatalf("create permissive profile: %v", err)
	}

	fixedNow := time.Date(2026, 6, 10, 14, 0, 0, 0, time.UTC)
	h.SetClock(func() time.Time { return fixedNow })

	mFuture, err := mov.AddMovie(ctx, movies.AddMovieInput{
		Title: "Future Blockbuster",
		Year:  2026,
		Slots: []movies.SlotInput{{Label: "Primary", Profile: permissive.ID}},
	})
	if err != nil {
		t.Fatalf("AddMovie mFuture: %v", err)
	}
	mToday, err := mov.AddMovie(ctx, movies.AddMovieInput{
		Title: "Released Today",
		Year:  2026,
		Slots: []movies.SlotInput{{Label: "Primary", Profile: permissive.ID}},
	})
	if err != nil {
		t.Fatalf("AddMovie mToday: %v", err)
	}
	mClassic, err := mov.AddMovie(ctx, movies.AddMovieInput{
		Title: "Classic Film",
		Year:  1985,
		Slots: []movies.SlotInput{{Label: "Primary", Profile: permissive.ID}},
	})
	if err != nil {
		t.Fatalf("AddMovie mClassic: %v", err)
	}

	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE titles SET digital_release_date = '2026-07-01' WHERE id = ?", mFuture.ID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE titles SET digital_release_date = '2026-06-10' WHERE id = ?", mToday.ID); err != nil {
			return err
		}
		// mClassic keeps digital_release_date = '' (empty date must never block classic films).
		return nil
	}); err != nil {
		t.Fatalf("set digital_release_date: %v", err)
	}

	rep, err := h.AutoHunt(ctx, AutoHuntOptions{DryRun: false, MaxItems: 10})
	if err != nil {
		t.Fatalf("AutoHunt: %v", err)
	}
	if rep.Searched != 2 || rep.Grabbed != 2 {
		t.Fatalf("expected exactly 2 eligible movies (today + classic) searched & grabbed, got %+v", rep)
	}
	grabbedIDs := map[int64]bool{}
	for _, it := range rep.Items {
		if it.TitleID == mFuture.ID {
			t.Fatalf("pre-digital movie (2026-07-01 > 2026-06-10) must not be auto-hunted: %+v", it)
		}
		grabbedIDs[it.TitleID] = true
	}
	if !grabbedIDs[mToday.ID] || !grabbedIDs[mClassic.ID] {
		t.Fatalf("expected mToday and mClassic to be hunted, got %+v", grabbedIDs)
	}

	// Interactive/manual SearchMovie remains unrestricted even before digital_release_date.
	manualOut, err := h.SearchMovie(ctx, mFuture.ID, mFuture.Slots[0].ID)
	if err != nil {
		t.Fatalf("manual SearchMovie on future-dated movie failed: %v", err)
	}
	if len(manualOut.Candidates) == 0 {
		t.Fatalf("expected manual SearchMovie to return candidates unrestricted, got 0")
	}

	// Advance clock past digital_release_date: mFuture now unlocks automatically.
	h.SetClock(func() time.Time { return time.Date(2026, 7, 2, 12, 0, 0, 0, time.UTC) })
	rep2, err := h.AutoHunt(ctx, AutoHuntOptions{DryRun: false, MaxItems: 10})
	if err != nil {
		t.Fatalf("AutoHunt after release date: %v", err)
	}
	if rep2.Searched != 1 || rep2.Grabbed != 1 || rep2.Items[0].TitleID != mFuture.ID {
		t.Fatalf("expected mFuture to unlock once digital_release_date arrives, got %+v", rep2)
	}
}
