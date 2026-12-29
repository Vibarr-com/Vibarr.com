package cleanup_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/cleanup"
	"github.com/vibarr/vibarr/internal/db"
)

func setupCleanupEnv(t *testing.T) (*db.Manager, *cleanup.Service, string, time.Time) {
	t.Helper()
	dir := t.TempDir()
	mediaDir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	svc := cleanup.NewService(dbm)
	svc.SetClock(func() time.Time { return now })

	raw, _ := json.Marshal(mediaDir)
	_ = dbm.WriteMain(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'media_dir', ?, ?)", string(raw), now.Format(time.RFC3339Nano))
		return err
	})
	return dbm, svc, mediaDir, now
}

func seedMovieSlot(t *testing.T, dbm *db.Manager, mediaDir, title, relPath, label, profile string, tmdbID int64, pinned bool, createdAt string) (int64, int64) {
	t.Helper()
	full := filepath.Join(mediaDir, filepath.FromSlash(relPath))
	_ = os.MkdirAll(filepath.Dir(full), 0o755)
	_ = os.WriteFile(full, []byte("0123456789abcdef"), 0o644)

	var tid, sid int64
	p := 0
	if pinned {
		p = 1
	}
	var tv any
	if tmdbID > 0 {
		tv = tmdbID
	}
	err := dbm.WriteMain(context.Background(), func(tx *sql.Tx) error {
		if err := tx.QueryRow("INSERT INTO titles (media_type, tmdb_id, title, year, pinned, created_at, updated_at) VALUES ('movie', ?, ?, 2024, ?, ?, ?) RETURNING id",
			tv, title, p, createdAt, createdAt).Scan(&tid); err != nil {
			return err
		}
		return tx.QueryRow("INSERT INTO slots (title_id, label, profile, edition, status, file_path, file_size_bytes, created_at, updated_at) VALUES (?, ?, ?, 'Standard', 'available', ?, 16, ?, ?) RETURNING id",
			tid, label, profile, relPath, createdAt, createdAt).Scan(&sid)
	})
	if err != nil {
		t.Fatalf("seedMovieSlot: %v", err)
	}
	return tid, sid
}

func seedUser(t *testing.T, dbm *db.Manager, username, role string) int64 {
	t.Helper()
	var id int64
	_ = dbm.WriteMain(context.Background(), func(tx *sql.Tx) error {
		return tx.QueryRow("INSERT INTO users (username, password_hash, role, created_at) VALUES (?, 'h', ?, '2026-01-01T00:00:00Z') RETURNING id", username, role).Scan(&id)
	})
	return id
}

func seedWatch(t *testing.T, dbm *db.Manager, userID, titleID int64, relPath string, pos, dur float64, completed bool, updatedAt string) {
	t.Helper()
	c := 0
	if completed {
		c = 1
	}
	_ = dbm.WriteMain(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO watch_progress (user_id, rel_path, title_id, media_type, position_s, duration_s, completed, updated_at) VALUES (?, ?, ?, 'movie', ?, ?, ?, ?)",
			userID, relPath, titleID, pos, dur, c, updatedAt)
		return err
	})
}

func boolPtr(b bool) *bool { return &b }

func TestDryRunDefaultPinned4KMidWatchKidsAndApplyRecheck(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	ctx := context.Background()
	old := now.AddDate(0, 0, -60).Format(time.RFC3339Nano)
	recent := now.AddDate(0, 0, -5).Format(time.RFC3339Nano)

	uA := seedUser(t, dbm, "alice", "owner")
	uB := seedUser(t, dbm, "bob", "member")
	uKid := seedUser(t, dbm, "kiddo", "kid")

	// 1. Eligible movie (watched 60d ago)
	tidElig, _ := seedMovieSlot(t, dbm, mediaDir, "Eligible", "Movies/Eligible.1080p.mkv", "1080p Direct", "1080p-direct", 1001, false, old)
	seedWatch(t, dbm, uA, tidElig, "Movies/Eligible.1080p.mkv", 3600, 3600, true, old)

	// 2. Pinned movie (watched 60d ago) -> MUST stay protected
	tidPin, _ := seedMovieSlot(t, dbm, mediaDir, "PinnedFav", "Movies/Pinned.1080p.mkv", "1080p Direct", "1080p-direct", 1002, true, old)
	seedWatch(t, dbm, uA, tidPin, "Movies/Pinned.1080p.mkv", 3600, 3600, true, old)

	// 3. 4K movie -> MUST stay protected when keep_4k=true
	tid4K, _ := seedMovieSlot(t, dbm, mediaDir, "Cinema4K", "Movies/Cinema.2160p.mkv", "4K DV Remux", "2160p-dv-remux", 1003, false, old)
	seedWatch(t, dbm, uA, tid4K, "Movies/Cinema.2160p.mkv", 3600, 3600, true, old)

	// 4. Mid-watch protection: Alice finished 60d ago, Bob is mid-watch 5d ago!
	tidMid, _ := seedMovieSlot(t, dbm, mediaDir, "MidWatch", "Movies/MidWatch.1080p.mkv", "1080p Direct", "1080p-direct", 1004, false, old)
	seedWatch(t, dbm, uA, tidMid, "Movies/MidWatch.1080p.mkv", 3600, 3600, true, old)
	seedWatch(t, dbm, uB, tidMid, "Movies/MidWatch.1080p.mkv", 600, 3600, false, recent)

	// 5. Kids allowlist movie -> MUST stay protected
	tidKid, _ := seedMovieSlot(t, dbm, mediaDir, "KidFav", "Movies/KidFav.1080p.mkv", "1080p Direct", "1080p-direct", 1005, false, old)
	seedWatch(t, dbm, uA, tidKid, "Movies/KidFav.1080p.mkv", 3600, 3600, true, old)
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO kids_allowlist (kid_user_id, media_type, tmdb_id, title, created_at) VALUES (?, 'movie', 1005, 'KidFav', ?)", uKid, old)
		return err
	})

	// Create rule omitting DryRun -> MUST default to DryRun=true!
	rule, err := svc.CreateRule(ctx, cleanup.CreateRuleInput{
		Name:                "Prune watched 1080p",
		MediaScope:          "movie",
		MatchProfilesCSV:    "",
		MatchResolutionsCSV: "",
		MinDaysSinceWatched: 30,
		MinDaysSinceAdded:   7,
		KeepLastCopy:        boolPtr(false),
	})
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}
	if !rule.DryRun {
		t.Fatalf("new rule MUST default to dry_run=true")
	}

	prev, items, err := svc.Preview(ctx, rule.ID, "manual", uA)
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	if prev.Candidates != 1 || prev.Protected != 4 {
		t.Fatalf("expected 1 candidate & 4 protected, got cand=%d prot=%d items=%+v", prev.Candidates, prev.Protected, items)
	}

	// Verify specific protection reasons
	byTitle := map[string]cleanup.RunItem{}
	for _, it := range items {
		byTitle[it.TitleName] = it
	}
	if byTitle["PinnedFav"].Reason != "pinned" {
		t.Errorf("PinnedFav reason=%q, want pinned", byTitle["PinnedFav"].Reason)
	}
	if byTitle["Cinema4K"].Reason != "4k" {
		t.Errorf("Cinema4K reason=%q, want 4k", byTitle["Cinema4K"].Reason)
	}
	if byTitle["MidWatch"].Reason != "mid_watch:bob" {
		t.Errorf("MidWatch reason=%q, want mid_watch:bob", byTitle["MidWatch"].Reason)
	}
	if byTitle["KidFav"].Reason != "kids" {
		t.Errorf("KidFav reason=%q, want kids", byTitle["KidFav"].Reason)
	}

	// Apply on dry-run rule MUST return ErrDryRun and leave file untouched
	if _, err := svc.Apply(ctx, rule.ID, prev.ID, "manual", uA); !errors.Is(err, cleanup.ErrDryRun) {
		t.Fatalf("expected ErrDryRun, got %v", err)
	}

	// Switching to live without confirm_live MUST fail
	if _, err := svc.UpdateRule(ctx, rule.ID, cleanup.UpdateRuleInput{DryRun: boolPtr(false)}); !errors.Is(err, cleanup.ErrConfirmRequired) {
		t.Fatalf("expected ErrConfirmRequired without confirm_live, got %v", err)
	}

	// Switch to live WITH confirm_live=true
	if _, err := svc.UpdateRule(ctx, rule.ID, cleanup.UpdateRuleInput{DryRun: boolPtr(false), ConfirmLive: true}); err != nil {
		t.Fatalf("UpdateRule live: %v", err)
	}

	// Pin Eligible AFTER preview -> Apply MUST re-check and delete 0 files!
	if err := svc.SetPinned(ctx, tidElig, true, uA); err != nil {
		t.Fatalf("SetPinned: %v", err)
	}
	app1, err := svc.Apply(ctx, rule.ID, prev.ID, "manual", uA)
	if err != nil {
		t.Fatalf("Apply recheck: %v", err)
	}
	if app1.Deleted != 0 {
		t.Fatalf("expected 0 deleted after pinning post-preview, got %d", app1.Deleted)
	}

	// Unpin Eligible, run fresh preview + apply -> deletes Eligible cleanly & marks slot 'pruned'
	_ = svc.SetPinned(ctx, tidElig, false, uA)
	prev2, _, _ := svc.Preview(ctx, rule.ID, "manual", uA)
	app2, err := svc.Apply(ctx, rule.ID, prev2.ID, "manual", uA)
	if err != nil {
		t.Fatalf("Apply live: %v", err)
	}
	if app2.Deleted != 1 || app2.BytesReclaimed != 16 {
		t.Fatalf("expected 1 deleted & 16 bytes reclaimed, got %+v", app2)
	}
	if _, err := os.Stat(filepath.Join(mediaDir, "Movies/Eligible.1080p.mkv")); !os.IsNotExist(err) {
		t.Fatalf("expected Eligible file deleted on disk")
	}
	var st, fp string
	_ = dbm.Main.QueryRow("SELECT status, file_path FROM slots WHERE title_id = ?", tidElig).Scan(&st, &fp)
	if st != "pruned" || fp != "" {
		t.Fatalf("expected slot status='pruned' and empty file_path, got st=%q fp=%q", st, fp)
	}
}

func TestResolveForDeleteRefusesSymlinksTraversalAndNonVideo(t *testing.T) {
	mediaDir := t.TempDir()
	outside := t.TempDir()
	_ = os.MkdirAll(filepath.Join(mediaDir, "Movies"), 0o755)
	realVid := filepath.Join(mediaDir, "Movies", "real.mkv")
	nfo := filepath.Join(mediaDir, "Movies", "movie.nfo")
	outVid := filepath.Join(outside, "outside.mkv")
	_ = os.WriteFile(realVid, []byte("v"), 0o644)
	_ = os.WriteFile(nfo, []byte("n"), 0o644)
	_ = os.WriteFile(outVid, []byte("o"), 0o644)

	badPaths := []string{
		"../outside.mkv",
		"/etc/passwd",
		"Movies",           // directory
		"Movies/movie.nfo", // non-video
	}
	if runtime.GOOS != "windows" {
		_ = os.Symlink(realVid, filepath.Join(mediaDir, "Movies", "sym_in.mkv"))
		_ = os.Symlink(outVid, filepath.Join(mediaDir, "Movies", "sym_out.mkv"))
		_ = os.Symlink(outside, filepath.Join(mediaDir, "SymDir"))
		badPaths = append(badPaths, "Movies/sym_in.mkv", "Movies/sym_out.mkv", "SymDir/outside.mkv")
	}
	for _, bp := range badPaths {
		_, _, _, reason := cleanup.ResolveForDelete(mediaDir, bp)
		if reason == "" {
			t.Errorf("ResolveForDelete(%q) succeeded, want refusal", bp)
		}
	}
	// Missing file returns missing=true, refuseReason=""
	_, _, missing, reason := cleanup.ResolveForDelete(mediaDir, "Movies/gone.mkv")
	if !missing || reason != "" {
		t.Fatalf("expected missing=true & empty reason, got missing=%v reason=%q", missing, reason)
	}
}

func TestMediaDirUnsetRefuses(t *testing.T) {
	dir := t.TempDir()
	dbm, _ := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	defer dbm.Close()
	svc := cleanup.NewService(dbm)
	rule, _ := svc.CreateRule(context.Background(), cleanup.CreateRuleInput{Name: "Test"})
	if _, _, err := svc.Preview(context.Background(), rule.ID, "manual", 1); !errors.Is(err, cleanup.ErrMediaDirUnset) {
		t.Fatalf("expected ErrMediaDirUnset when media_dir not configured, got %v", err)
	}
}

func seedTVEpisode(t *testing.T, dbm *db.Manager, mediaDir, title, relPath string, tmdbID int64, createdAt string) int64 {
	t.Helper()
	full := filepath.Join(mediaDir, filepath.FromSlash(relPath))
	_ = os.MkdirAll(filepath.Dir(full), 0o755)
	_ = os.WriteFile(full, []byte("0123456789abcdef"), 0o644)
	var tid int64
	err := dbm.WriteMain(context.Background(), func(tx *sql.Tx) error {
		if err := tx.QueryRow("INSERT INTO titles (media_type, tmdb_id, title, year, created_at, updated_at) VALUES ('tv', ?, ?, 2024, ?, ?) RETURNING id",
			tmdbID, title, createdAt, createdAt).Scan(&tid); err != nil {
			return err
		}
		_, err := tx.Exec("INSERT INTO episodes (title_id, season_number, episode_number, status, file_path, file_size_bytes, created_at, updated_at) VALUES (?, 1, 1, 'available', ?, 16, ?, ?)",
			tid, relPath, createdAt, createdAt)
		return err
	})
	if err != nil {
		t.Fatalf("seedTVEpisode: %v", err)
	}
	return tid
}

func TestProfileFilterAppliesToTVEpisodes(t *testing.T) {
	dbm, svc, mediaDir, now := setupCleanupEnv(t)
	ctx := context.Background()
	old := now.AddDate(0, 0, -60).Format(time.RFC3339Nano)

	// A 4K movie and a 1080p movie, plus a TV show hunted under the default 1080p profile and one
	// whose series carries an explicit 4K slot profile.
	seedMovieSlot(t, dbm, mediaDir, "Cinema4K", "Movies/Cinema.2160p.mkv", "4K Compact", "4k-web-compact", 3001, false, old)
	seedMovieSlot(t, dbm, mediaDir, "Plain", "Movies/Plain.1080p.mkv", "1080p Direct", "1080p-direct", 3002, false, old)
	seedTVEpisode(t, dbm, mediaDir, "DefaultShow", "TV/DefaultShow/S01E01.mkv", 4001, old)
	tid4KShow := seedTVEpisode(t, dbm, mediaDir, "UHDShow", "TV/UHDShow/S01E01.mkv", 4002, old)
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO slots (title_id, label, profile, edition, status, created_at, updated_at) VALUES (?, '4K', '4k-web-compact', 'Standard', 'missing', ?, ?)", tid4KShow, old, old)
		return err
	})

	preview := func(profiles string) map[string]bool {
		t.Helper()
		rule, err := svc.CreateRule(ctx, cleanup.CreateRuleInput{
			Name:             "profile " + profiles,
			MediaScope:       "both",
			MatchProfilesCSV: profiles,
			RequireWatched:   boolPtr(false),
			KeepLastCopy:     boolPtr(false),
			Keep4K:           boolPtr(false),
		})
		if err != nil {
			t.Fatalf("CreateRule: %v", err)
		}
		_, items, err := svc.Preview(ctx, rule.ID, "manual", 1)
		if err != nil {
			t.Fatalf("Preview: %v", err)
		}
		got := map[string]bool{}
		for _, it := range items {
			got[it.TitleName] = true
		}
		return got
	}

	got := preview("4k-web-compact")
	if !got["Cinema4K"] || !got["UHDShow"] || got["Plain"] || got["DefaultShow"] || len(got) != 2 {
		t.Fatalf("4K-profile rule must match only the 4K movie and the 4K-profile show: %v", got)
	}
	got = preview("1080p-direct")
	if !got["Plain"] || got["DefaultShow"] || got["Cinema4K"] || got["UHDShow"] || len(got) != 1 {
		t.Fatalf("1080p rule must match only the 1080p movie: %v", got)
	}
	got = preview("any")
	if !got["DefaultShow"] || got["Plain"] || got["Cinema4K"] || got["UHDShow"] || len(got) != 1 {
		t.Fatalf("any-profile rule must match only the default-profile show: %v", got)
	}
	got = preview("2160p-dv-remux")
	if len(got) != 0 {
		t.Fatalf("an unrelated profile must match nothing (movies or TV): %v", got)
	}
	got = preview("")
	if len(got) != 4 {
		t.Fatalf("no profile filter must match every candidate: %v", got)
	}
}
