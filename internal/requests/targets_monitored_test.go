package requests

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/tv"
)

func TestApplyTVTargetMonitoringScopesMonitoredEpisodes(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	now := "2026-12-21T00:00:00Z"
	var seriesID int64
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`INSERT INTO titles (media_type, tmdb_id, title, year, monitored, created_at, updated_at) VALUES ('tv', 9999, 'Scoped Show', 2025, 1, ?, ?)`,
			now, now)
		if err != nil {
			return err
		}
		seriesID, _ = res.LastInsertId()
		for se := 1; se <= 3; se++ {
			for ep := 1; ep <= 2; ep++ {
				if _, err := tx.ExecContext(ctx,
					`INSERT INTO episodes (title_id, season_number, episode_number, status, created_at, updated_at) VALUES (?, ?, ?, 'missing', ?, ?)`,
					seriesID, se, ep, now, now); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	if err := ApplyTVTargetMonitoring(ctx, dbm, seriesID, []RequestTarget{{Scope: "season", SeasonNumber: 2}}, true); err != nil {
		t.Fatalf("ApplyTVTargetMonitoring failed: %v", err)
	}

	var s2Mon, otherMon int
	_ = dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM episodes WHERE title_id = ? AND season_number = 2 AND monitored = 1", seriesID).Scan(&s2Mon)
	_ = dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM episodes WHERE title_id = ? AND season_number != 2 AND monitored = 1", seriesID).Scan(&otherMon)
	if s2Mon != 2 || otherMon != 0 {
		t.Fatalf("expected only season 2 monitored (2/0), got s2=%d other=%d", s2Mon, otherMon)
	}
}

// A request for the whole series must bring back the seasons an earlier season-only request left out.
func TestWholeSeriesRequestMonitorsEpisodesLeftOutByASeasonRequest(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	now := "2026-12-21T00:00:00Z"
	var seriesID int64
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`INSERT INTO titles (media_type, tmdb_id, title, year, monitored, created_at, updated_at) VALUES ('tv', 9999, 'Scoped Show', 2025, 1, ?, ?)`,
			now, now)
		if err != nil {
			return err
		}
		seriesID, _ = res.LastInsertId()
		for se := 1; se <= 3; se++ {
			for ep := 1; ep <= 2; ep++ {
				if _, err := tx.ExecContext(ctx,
					`INSERT INTO episodes (title_id, season_number, episode_number, status, created_at, updated_at) VALUES (?, ?, ?, 'missing', ?, ?)`,
					seriesID, se, ep, now, now); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := ApplyTVTargetMonitoring(ctx, dbm, seriesID, []RequestTarget{{Scope: "season", SeasonNumber: 2}}, true); err != nil {
		t.Fatalf("season request: %v", err)
	}

	svc := NewService(dbm, nil, tv.NewService(dbm))
	var huntedID int64
	svc.OnApprovedAddWithScope = func(_ string, titleID int64, _ bool, _ []RequestTarget) { huntedID = titleID }
	for _, targets := range [][]RequestTarget{nil, {{Scope: "title"}}} {
		if _, err := dbm.Main.ExecContext(ctx, "UPDATE episodes SET monitored = 0 WHERE title_id = ? AND season_number != 2", seriesID); err != nil {
			t.Fatal(err)
		}
		huntedID = 0
		if err := svc.autoAdd(ctx, MediaRequest{MediaType: "tv", TMDBID: 9999, Title: "Scoped Show", Year: 2025, Targets: targets}, Options{}); err != nil {
			t.Fatalf("whole-series request with targets %v: %v", targets, err)
		}
		if huntedID != seriesID {
			t.Fatalf("targets %v: hunt started for title %d, want the existing series %d", targets, huntedID, seriesID)
		}
		var unmonitored int
		if err := dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM episodes WHERE title_id = ? AND monitored = 0", seriesID).Scan(&unmonitored); err != nil {
			t.Fatal(err)
		}
		if unmonitored != 0 {
			t.Fatalf("targets %v: %d episodes stayed unmonitored after a whole-series request", targets, unmonitored)
		}
	}

	// A further season-only request must not switch anything off on a series already in the library.
	if err := svc.autoAdd(ctx, MediaRequest{MediaType: "tv", TMDBID: 9999, Title: "Scoped Show", Year: 2025, Targets: []RequestTarget{{Scope: "season", SeasonNumber: 3}}}, Options{}); err != nil {
		t.Fatal(err)
	}
	var monitored int
	_ = dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM episodes WHERE title_id = ? AND monitored = 1", seriesID).Scan(&monitored)
	if monitored != 6 {
		t.Fatalf("season request on an existing series left %d of 6 episodes monitored", monitored)
	}
}

func TestApprovingPartOfASwitchedOffSeriesTurnsOnOnlyThatPart(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()
	svc := NewService(dbm, nil, tv.NewService(dbm))

	off := false
	for i, c := range []struct {
		name    string
		targets []RequestTarget
		want    int
	}{
		{"one season", []RequestTarget{{Scope: "season", SeasonNumber: 2}}, 2},
		{"one episode", []RequestTarget{{Scope: "episode", SeasonNumber: 2, EpisodeNumber: 1}}, 1},
		{"whole series", nil, 6},
	} {
		id := int64(8800 + i)
		series, err := svc.tv.AddSeries(ctx, tv.AddSeriesInput{TMDBID: id, Title: c.name, Year: 2020, InitialSeasons: 3, EpsPerSeason: 2, Monitored: &off})
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.autoAdd(ctx, MediaRequest{MediaType: "tv", TMDBID: id, Title: c.name, Year: 2020, Targets: c.targets}, Options{}); err != nil {
			t.Fatal(err)
		}
		var on bool
		if err := dbm.Main.QueryRowContext(ctx, "SELECT monitored FROM titles WHERE id = ?", series.ID).Scan(&on); err != nil {
			t.Fatal(err)
		}
		if !on {
			t.Errorf("%s: the series is still switched off, so nothing is searched", c.name)
		}
		var total, inSeason2 int
		if err := dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*), COALESCE(SUM(season_number = 2), 0) FROM episodes WHERE title_id = ? AND monitored = 1", series.ID).Scan(&total, &inSeason2); err != nil {
			t.Fatal(err)
		}
		if total != c.want || inSeason2 != min(c.want, 2) {
			t.Errorf("%s: %d episodes are searched for, %d of them in season 2; want %d in all", c.name, total, inSeason2, c.want)
		}
	}
}
