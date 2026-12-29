package cleanup_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/cleanup"
)

func TestSharedMultiEpisodeFileProtectionAndDedupedApply(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	ctx := context.Background()
	old := now.AddDate(0, 0, -60).Format(time.RFC3339Nano)
	uA := seedUser(t, dbm, "alice", "owner")

	rel := "TV/Show/Show - S01E01-E02.mkv"
	full := filepath.Join(mediaDir, filepath.FromSlash(rel))
	_ = os.MkdirAll(filepath.Dir(full), 0o755)
	_ = os.WriteFile(full, []byte("0123456789abcdef"), 0o644)

	var tid, ep1, ep2 int64
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRow("INSERT INTO titles (media_type, tmdb_id, title, year, created_at, updated_at) VALUES ('tv', 5001, 'DoubleShow', 2024, ?, ?) RETURNING id", old, old).Scan(&tid); err != nil {
			return err
		}
		if err := tx.QueryRow("INSERT INTO episodes (title_id, season_number, episode_number, status, file_path, file_size_bytes, created_at, updated_at) VALUES (?, 1, 1, 'available', ?, 16, ?, ?) RETURNING id", tid, rel, old, old).Scan(&ep1); err != nil {
			return err
		}
		return tx.QueryRow("INSERT INTO episodes (title_id, season_number, episode_number, status, file_path, file_size_bytes, created_at, updated_at) VALUES (?, 1, 2, 'available', ?, 16, ?, ?) RETURNING id", tid, rel, old, old).Scan(&ep2)
	}); err != nil {
		t.Fatalf("seed shared episodes: %v", err)
	}

	// Only ep1 watched (by episode_id); ep2 is still unwatched!
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO watch_progress (user_id, rel_path, title_id, episode_id, media_type, position_s, duration_s, completed, updated_at) VALUES (?, 'sync:ep1', ?, ?, 'tv', 2400, 2400, 1, ?)",
			uA, tid, ep1, old)
		return err
	}); err != nil {
		t.Fatalf("seed ep1 watch: %v", err)
	}

	rule, err := svc.CreateRule(ctx, cleanup.CreateRuleInput{
		Name:                "TV watched cleanup",
		MediaScope:          "tv",
		MinDaysSinceWatched: 30,
		RequireWatched:      boolPtr(true),
		Keep4K:              boolPtr(true),
	})
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}

	prev, items, err := svc.Preview(ctx, rule.ID, "manual", uA)
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	if prev.Candidates != 0 || prev.Protected != 2 {
		t.Fatalf("expected 0 candidates & 2 protected when sibling episode is unwatched, got cand=%d prot=%d items=%+v", prev.Candidates, prev.Protected, items)
	}
	foundShared := false
	for _, it := range items {
		if it.ItemID == ep1 && it.Action == "protected" && it.Reason == "shared_file" {
			foundShared = true
		}
	}
	if !foundShared {
		t.Fatalf("expected ep1 protected with reason=shared_file, got %+v", items)
	}

	// Now mark ep2 watched 60 days ago too -> both become eligible, file deleted ONCE, bytes not double-counted!
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO watch_progress (user_id, rel_path, title_id, episode_id, media_type, position_s, duration_s, completed, updated_at) VALUES (?, 'sync:ep2', ?, ?, 'tv', 2400, 2400, 1, ?)",
			uA, tid, ep2, old)
		return err
	}); err != nil {
		t.Fatalf("seed ep2 watch: %v", err)
	}
	if _, err := svc.UpdateRule(ctx, rule.ID, cleanup.UpdateRuleInput{DryRun: boolPtr(false), ConfirmLive: true}); err != nil {
		t.Fatalf("UpdateRule live: %v", err)
	}
	prev2, _, err := svc.Preview(ctx, rule.ID, "manual", uA)
	if err != nil {
		t.Fatalf("Preview 2: %v", err)
	}
	if prev2.Candidates != 2 || prev2.BytesCandidate != 16 {
		t.Fatalf("expected 2 candidates and 16 deduped BytesCandidate, got %+v", prev2)
	}
	app, err := svc.Apply(ctx, rule.ID, prev2.ID, "manual", uA)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if app.Deleted != 2 || app.BytesReclaimed != 16 {
		t.Fatalf("expected 2 episodes pruned and 16 deduped BytesReclaimed, got %+v", app)
	}
	if _, err := os.Stat(full); !os.IsNotExist(err) {
		t.Fatalf("expected shared file deleted on disk after both episodes became eligible")
	}
}

func TestTVMeasuredQualityProtects4KEpisodes(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	ctx := context.Background()
	old := now.AddDate(0, 0, -60).Format(time.RFC3339Nano)
	uA := seedUser(t, dbm, "alice", "owner")

	rel := "TV/SciFi/S01E01.mkv" // filename has no 2160p/4K marker, default series profile is 1080p-direct
	tid := seedTVEpisode(t, dbm, mediaDir, "SciFi", rel, 5002, old)
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE episodes SET measured_quality = '2160p.WEB-DL.DV' WHERE title_id = ?", tid)
		return err
	})
	seedWatch(t, dbm, uA, tid, rel, 3000, 3000, true, old)

	rule, err := svc.CreateRule(ctx, cleanup.CreateRuleInput{
		Name:                "Protect 4K TV",
		MediaScope:          "tv",
		MinDaysSinceWatched: 30,
		RequireWatched:      boolPtr(true),
		Keep4K:              boolPtr(true),
	})
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}
	prev, items, err := svc.Preview(ctx, rule.ID, "manual", uA)
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	if prev.Candidates != 0 || len(items) != 1 || items[0].Resolution != "2160p" || items[0].Reason != "4k" {
		t.Fatalf("expected 4K TV episode protected via episodes.measured_quality, got prev=%+v items=%+v", prev, items)
	}
}

func TestDisabledAdultNotCountedInAllAdultsAndSQLiteTimestampsParsed(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	ctx := context.Background()
	old := now.AddDate(0, 0, -60).Format(time.RFC3339Nano)

	uOwner := seedUser(t, dbm, "alice", "owner")
	_ = seedUser(t, dbm, "bob", "member") // active adult who has NOT watched
	uDisabled := seedUser(t, dbm, "charlie", "member")
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE users SET disabled = 1 WHERE id = ?", uDisabled)
		return err
	})

	// Movie 1: alice (active) and charlie (disabled) watched 60d ago; bob (active) did NOT watch.
	tidAll, _ := seedMovieSlot(t, dbm, mediaDir, "AllAdultsMovie", "Movies/AllAdults.1080p.mkv", "1080p", "1080p-direct", 5003, false, old)
	seedWatch(t, dbm, uOwner, tidAll, "Movies/AllAdults.1080p.mkv", 3600, 3600, true, old)
	seedWatch(t, dbm, uDisabled, tidAll, "Movies/AllAdults.1080p.mkv", 3600, 3600, true, old)

	// Movie 2: added on same cutoff day with space-separated SQLite timestamp AFTER cutoff hour.
	// now is 2026-12-11T12:00:00Z, MinDaysSinceAdded=7 -> cutoff is 2026-12-04T12:00:00Z.
	// "2026-12-04 23:00:00" is AFTER cutoff (must be protected as recently_added), even though ASCII ' ' < 'T'.
	tidTS, _ := seedMovieSlot(t, dbm, mediaDir, "SpaceTimestamp", "Movies/SpaceTS.1080p.mkv", "1080p", "1080p-direct", 5004, false, "2026-12-04 23:00:00")
	seedWatch(t, dbm, uOwner, tidTS, "Movies/SpaceTS.1080p.mkv", 3600, 3600, true, old)

	rule, err := svc.CreateRule(ctx, cleanup.CreateRuleInput{
		Name:                "All adults + timestamp",
		MediaScope:          "movie",
		MinDaysSinceWatched: 30,
		MinDaysSinceAdded:   7,
		RequireWatched:      boolPtr(true),
		WatchedScope:        "all_adults",
		KeepLastCopy:        boolPtr(false),
	})
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}
	prev, items, err := svc.Preview(ctx, rule.ID, "manual", uOwner)
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	if prev.Candidates != 0 || prev.Protected != 2 {
		t.Fatalf("expected both movies protected, got cand=%d prot=%d items=%+v", prev.Candidates, prev.Protected, items)
	}
	byTitle := map[string]cleanup.RunItem{}
	for _, it := range items {
		byTitle[it.TitleName] = it
	}
	if byTitle["AllAdultsMovie"].Reason != "waiting_other_adults" {
		t.Errorf("AllAdultsMovie reason=%q, want waiting_other_adults (disabled user must not satisfy active adult count)", byTitle["AllAdultsMovie"].Reason)
	}
	if byTitle["SpaceTimestamp"].Reason != "recently_added" {
		t.Errorf("SpaceTimestamp reason=%q, want recently_added (space-separated SQLite timestamp after cutoff)", byTitle["SpaceTimestamp"].Reason)
	}
}
