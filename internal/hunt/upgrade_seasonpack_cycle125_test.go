package hunt

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/decision"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/indexers"
)

func TestCycle125SeasonPackSuppressesEpisodeAutoHuntAndUpgrades(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var seriesID int64
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx,
			"INSERT INTO titles (media_type, tmdb_id, title, year, monitored, created_at, updated_at) VALUES ('tv', 95396, 'Severance', 2022, 1, ?, ?) RETURNING id",
			now, now,
		).Scan(&seriesID); err != nil {
			return err
		}
		// 1 missing episode + 1 available 720p upgrade-eligible episode
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO episodes (title_id, season_number, episode_number, name, air_date, status, file_path, file_size_bytes, measured_quality, created_at, updated_at)
			 VALUES (?, 1, 1, 'Ep1', '2022-02-18', 'missing', '', 0, '', ?, ?),
			        (?, 1, 2, 'Ep2', '2022-02-25', 'available', 'TV/Severance/Season 01/S01E02.mkv', 900000000, '{"resolution":"720p","source":"WEB-DL"}', ?, ?)`,
			seriesID, now, now, seriesID, now, now,
		); err != nil {
			return err
		}
		// Active season-pack download (title_id set, slot_id=NULL, episode_id=NULL)
		_, err := tx.ExecContext(ctx,
			"INSERT INTO downloads (title_id, release_title, protocol, state, created_at, updated_at) VALUES (?, 'Severance.S01.1080p.WEB-DL-GRP', 'usenet', 'downloading', ?, ?)",
			seriesID, now, now,
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	svc := NewService(dbm, indexers.NewService(dbm, nil), downloads.NewService(dbm), nil, nil, nil)
	missing, _, err := svc.pickMissingTargets(ctx, 10, true, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(missing) != 0 {
		t.Fatalf("expected active season pack to suppress missing episode targets, got %+v", missing)
	}
	upgrades, _, err := svc.pickUpgradeTargets(ctx, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(upgrades) != 0 {
		t.Fatalf("expected active season pack to suppress upgrade episode targets, got %+v", upgrades)
	}
}

func TestCycle125UpgradeAntiLoopPreservesLastReleaseBonusesAndBlocksResDowngrade(t *testing.T) {
	prof := decision.IntentProfile{
		ID:               "1080p-bluray",
		PreferredRes:     "1080p",
		PreferredSources: []string{"REMUX", "BluRay", "WEB-DL"},
		PreferAtmos:      true,
		PreferHDR:        true,
	}
	// Current file has 1080p BluRay (below top source REMUX), but last imported release had Atmos + DV + PROPER.
	mq := `{"resolution":"1080p","source":"BluRay","codec":"HEVC"}`
	lastRel := "Dune.2021.1080p.BluRay.TrueHD.Atmos.DV.HEVC.PROPER-GRP"
	needsNoRel, minNoRel, _ := evaluateSlotUpgrade(mq, "", "", 10*(1<<30), prof)
	needsWithRel, minWithRel, curRes := evaluateSlotUpgrade(mq, "", lastRel, 10*(1<<30), prof)
	if !needsNoRel || !needsWithRel {
		t.Fatalf("expected upgrade eligible (BluRay < REMUX), got needsNoRel=%v needsWithRel=%v", needsNoRel, needsWithRel)
	}
	if curRes != 3 {
		t.Fatalf("expected curRes=3 (1080p), got %d", curRes)
	}
	if minWithRel <= minNoRel {
		t.Fatalf("expected lastRelease Atmos/DV/PROPER bonuses to raise minUpgradeScore: withRel=%d <= noRel=%d", minWithRel, minNoRel)
	}

	// pickAutoCandidateForTarget must reject a 720p downgrade even if its score exceeds minUpgradeScore.
	svc := &Service{}
	allowed := map[string]bool{"usenet": true, "torrent": true}
	tgt := autoTarget{
		isUpgrade:       true,
		minUpgradeScore: 100,
		currentResRank:  3, // 1080p
	}
	cands := []Candidate{
		{ID: "c1", ReleaseTitle: "Dune.2021.720p.BluRay.TrueHD.Atmos-GRP", Protocol: "usenet", Accepted: true, Score: 150},
		{ID: "c2", ReleaseTitle: "Dune.2021.1080p.REMUX.TrueHD.Atmos-GRP", Protocol: "usenet", Accepted: true, Score: 130},
	}
	picked, _, _ := svc.pickAutoCandidateForTarget(cands, allowed, true, tgt)
	if picked == nil || picked.ID != "c2" {
		t.Fatalf("expected 720p downgrade skipped and 1080p REMUX picked, got %+v", picked)
	}
}

func TestCycle125TodayGrabbedBytesBoundedScan(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	fixedNow := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	todayTS := fixedNow.Add(-2 * time.Hour).Format(time.RFC3339Nano)
	oldTS := fixedNow.Add(-5 * 24 * time.Hour).Format(time.RFC3339Nano)

	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO downloads (release_title, protocol, state, size_bytes, created_at, updated_at) VALUES
			 ('Today.A', 'usenet', 'imported', 5000000000, ?, ?),
			 ('Today.Blocked', 'usenet', 'blocked', 9000000000, ?, ?),
			 ('Old.B', 'usenet', 'imported', 8000000000, ?, ?)`,
			todayTS, todayTS, todayTS, todayTS, oldTS, oldTS,
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	svc := NewService(dbm, indexers.NewService(dbm, nil), downloads.NewService(dbm), nil, nil, nil)
	svc.now = func() time.Time { return fixedNow }

	if got := svc.todayGrabbedBytes(ctx); got != 5000000000 {
		t.Fatalf("todayGrabbedBytes = %d, want 5000000000", got)
	}
}
