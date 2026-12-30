package hunt

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/tv"
)

// Items that already meet their cutoff are never searched, so they keep the oldest search stamp.
// They must not fill the candidate window and hide the items that still need an upgrade.
func TestUpgradeHuntFindsTargetsBehindManyFinishedItems(t *testing.T) {
	dbm, movSvc, tvSvc, _, h := newTestEnv(t, &fakeSearcher{})
	ctx := context.Background()
	const finished = 130

	var lastSlot int64
	for i := 0; i <= finished; i++ {
		m, err := movSvc.AddMovie(ctx, movies.AddMovieInput{Title: fmt.Sprintf("Window Movie %03d", i), Year: 2020, Slots: []movies.SlotInput{{Label: "main", Profile: "1080p-direct"}}})
		if err != nil {
			t.Fatalf("AddMovie: %v", err)
		}
		lastSlot = m.Slots[0].ID
	}
	if _, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{Title: "Window Show", Year: 2020, InitialSeasons: 6, EpsPerSeason: 25}); err != nil {
		t.Fatalf("AddSeries: %v", err)
	}
	var episodes int
	var lastEpisode int64
	if err := dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*), MAX(id) FROM episodes").Scan(&episodes, &lastEpisode); err != nil || episodes <= finished {
		t.Fatalf("want more than %d episodes, got %d (%v)", finished, episodes, err)
	}

	atCutoff := `{"resolution":"1080p","source":"web-dl","codec":"h264"}`
	below := `{"resolution":"720p","source":"hdtv","codec":"h264"}`
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE slots SET status = 'available', file_path = 'Movies/m' || id || '.mkv', file_size_bytes = 4000000000, measured_quality = ?", atCutoff); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE episodes SET status = 'available', air_date = '2020-02-02', file_path = 'TV/e' || id || '.mkv', file_size_bytes = 1000000000, measured_quality = ?", atCutoff); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE slots SET measured_quality = ? WHERE id = ?", below, lastSlot); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE episodes SET measured_quality = ? WHERE id = ?", below, lastEpisode)
		return err
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	runCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	rep, err := h.AutoHunt(runCtx, AutoHuntOptions{DryRun: true, MaxItems: 5, IncludeUpgrades: true})
	if err != nil {
		t.Fatalf("AutoHunt: %v", err)
	}
	found := map[TargetKind]int64{}
	for _, item := range rep.Items {
		found[item.Kind] = item.TargetID
	}
	if found[TargetMovieSlot] != lastSlot || found[TargetEpisode] != lastEpisode || len(rep.Items) != 2 {
		t.Fatalf("want exactly the one movie and the one episode below cutoff searched, got %+v", rep.Items)
	}
}

// Files whose quality cannot be read are never upgraded and never stamped.
// They must not fill the candidate window and hide the items that really need an upgrade.
func TestUpgradeHuntFindsTargetsBehindManyUnknownQualityItems(t *testing.T) {
	dbm, movSvc, tvSvc, _, h := newTestEnv(t, &fakeSearcher{})
	ctx := context.Background()
	const unknownCount = 130

	var lastSlot int64
	for i := 0; i <= unknownCount; i++ {
		m, err := movSvc.AddMovie(ctx, movies.AddMovieInput{Title: fmt.Sprintf("Plain Movie %03d", i), Year: 2020, Slots: []movies.SlotInput{{Label: "main", Profile: "1080p-direct"}}})
		if err != nil {
			t.Fatalf("AddMovie: %v", err)
		}
		lastSlot = m.Slots[0].ID
	}
	if _, err := tvSvc.AddSeries(ctx, tv.AddSeriesInput{Title: "Plain Show", Year: 2020, InitialSeasons: 6, EpsPerSeason: 25}); err != nil {
		t.Fatalf("AddSeries: %v", err)
	}
	var episodes int
	var lastEpisode int64
	if err := dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*), MAX(id) FROM episodes").Scan(&episodes, &lastEpisode); err != nil || episodes <= unknownCount {
		t.Fatalf("want more than %d episodes, got %d (%v)", unknownCount, episodes, err)
	}

	unknown := `{"resolution":"","source":"","codec":""}`
	below := `{"resolution":"720p","source":"hdtv","codec":"h264"}`
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE slots SET status = 'available', file_path = 'Movies/m' || id || '.mkv', file_size_bytes = 4000000000, measured_quality = ?", unknown); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE episodes SET status = 'available', air_date = '2020-02-02', file_path = 'TV/e' || id || '.mkv', file_size_bytes = 1000000000, measured_quality = ?", unknown); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE slots SET measured_quality = ? WHERE id = ?", below, lastSlot); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE episodes SET measured_quality = ? WHERE id = ?", below, lastEpisode)
		return err
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	for run := 1; run <= 3; run++ {
		runCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		rep, err := h.AutoHunt(runCtx, AutoHuntOptions{DryRun: true, MaxItems: 5, IncludeUpgrades: true})
		cancel()
		if err != nil {
			t.Fatalf("AutoHunt run %d: %v", run, err)
		}
		found := map[TargetKind]int64{}
		for _, item := range rep.Items {
			found[item.Kind] = item.TargetID
		}
		if found[TargetMovieSlot] != lastSlot || found[TargetEpisode] != lastEpisode {
			t.Fatalf("run %d: the 720p movie (slot %d) and 720p episode (%d) were not searched; got %d items: %+v", run, lastSlot, lastEpisode, len(rep.Items), rep.Items)
		}
	}
}

// One run evaluates a bounded number of unreadable files; later runs carry on from there, so a
// target behind a backlog larger than that bound is still reached.
func TestUpgradeHuntReachesTargetBehindLargeUnknownBacklog(t *testing.T) {
	prev := maxUpgradeScanRows
	maxUpgradeScanRows = 100
	t.Cleanup(func() { maxUpgradeScanRows = prev })

	dbm, movSvc, _, _, h := newTestEnv(t, &fakeSearcher{})
	ctx := context.Background()
	const backlog = 350

	var lastSlot int64
	for i := 0; i <= backlog; i++ {
		m, err := movSvc.AddMovie(ctx, movies.AddMovieInput{Title: fmt.Sprintf("Backlog Movie %03d", i), Year: 2020, Slots: []movies.SlotInput{{Label: "main", Profile: "1080p-direct"}}})
		if err != nil {
			t.Fatalf("AddMovie: %v", err)
		}
		lastSlot = m.Slots[0].ID
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE slots SET status = 'available', file_path = 'Movies/m' || id || '.mkv', file_size_bytes = 4000000000, measured_quality = '{"resolution":"","source":"","codec":""}'`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE slots SET measured_quality = '{"resolution":"720p","source":"hdtv","codec":"h264"}' WHERE id = ?`, lastSlot)
		return err
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	first, found := 0, 0
	for run := 1; run <= 6; run++ {
		targets, _, err := h.pickUpgradeTargets(ctx, 5, 0)
		if err != nil {
			t.Fatalf("run %d: %v", run, err)
		}
		if len(targets) == 1 && targets[0].targetID == lastSlot {
			found++
			if first == 0 {
				first = run
			}
		} else if len(targets) != 0 {
			t.Fatalf("run %d: unexpected targets %+v", run, targets)
		}
	}
	if first == 0 || first > 3 || found < 2 {
		t.Fatalf("the 720p movie behind %d unreadable files: first found in run %d, found %d times in 6 runs; want run 3 or earlier and at least twice", backlog, first, found)
	}
}
