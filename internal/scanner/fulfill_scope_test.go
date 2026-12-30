package scanner

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestRequestIsFulfilledByWhatItAskedFor(t *testing.T) {
	const past, future = "2001-01-01", "2999-01-01"
	type ep struct {
		season, episode int
		air, status     string
		monitored       int
	}
	type target struct {
		scope           string
		season, episode int
	}
	firstSeason := []ep{{1, 1, past, "available", 1}, {1, 2, past, "available", 1}}
	cases := []struct {
		name    string
		eps     []ep
		targets []target
		slots   []string
		want    string
	}{
		{name: "season asked for is complete", eps: append([]ep{{2, 1, past, "missing", 1}}, firstSeason...), targets: []target{{"season", 1, 0}}, want: "fulfilled"},
		{name: "season asked for lacks an aired episode", eps: append([]ep{{1, 3, past, "missing", 1}}, firstSeason...), targets: []target{{"season", 1, 0}}, want: "approved"},
		{name: "season asked for is missing and unmonitored", eps: append([]ep{{2, 1, past, "missing", 0}}, firstSeason...), targets: []target{{"season", 2, 0}}, want: "approved"},
		{name: "one of two seasons is not out yet", eps: append([]ep{{2, 1, future, "missing", 1}}, firstSeason...), targets: []target{{"season", 1, 0}, {"season", 2, 0}}, want: "approved"},
		{name: "episode asked for is there", eps: append([]ep{{1, 3, past, "missing", 1}}, firstSeason...), targets: []target{{"episode", 1, 2}}, want: "fulfilled"},
		{name: "episode asked for is missing", eps: append([]ep{{1, 3, past, "missing", 1}}, firstSeason...), targets: []target{{"episode", 1, 3}}, want: "approved"},
		{name: "whole show that is still airing", eps: append([]ep{{0, 1, past, "missing", 1}, {1, 3, future, "missing", 1}, {2, 1, "", "missing", 1}, {3, 1, past, "missing", 0}}, firstSeason...), want: "fulfilled"},
		{name: "whole show lacks an aired episode", eps: append([]ep{{1, 3, past, "missing", 1}}, firstSeason...), want: "approved"},
		{name: "show with nothing out yet", eps: []ep{{1, 1, future, "missing", 1}}, want: "approved"},
		{name: "movie with one of two versions", slots: []string{"available", "missing"}, want: "fulfilled"},
		{name: "movie with no version", slots: []string{"missing", "missing"}, want: "approved"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "logs.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer dbm.Close()
			ctx := context.Background()
			exec := func(q string, args ...any) {
				t.Helper()
				if _, err := dbm.Main.ExecContext(ctx, q, args...); err != nil {
					t.Fatal(err)
				}
			}
			mt := "tv"
			if tc.slots != nil {
				mt = "movie"
			}
			exec("INSERT INTO titles (id, media_type, tmdb_id, title, year, monitored, meta_synced_at, created_at, updated_at) VALUES (1, ?, 42, 'Sintel', 2010, 1, 'x', 'x', 'x')", mt)
			exec("INSERT INTO requests (id, user_id, requested_by, media_type, tmdb_id, title, year, status, notes, created_at, updated_at) VALUES (1, 1, 'owner', ?, 42, 'Sintel', 2010, 'approved', '', 'x', 'x')", mt)
			for _, e := range tc.eps {
				exec("INSERT INTO episodes (title_id, season_number, episode_number, air_date, status, monitored, created_at, updated_at) VALUES (1, ?, ?, ?, ?, ?, 'x', 'x')", e.season, e.episode, e.air, e.status, e.monitored)
			}
			for i, st := range tc.slots {
				exec("INSERT INTO slots (title_id, label, profile, edition, status, created_at, updated_at) VALUES (1, ?, 'p', 'Standard', ?, 'x', 'x')", []string{"1080p", "4K"}[i], st)
			}
			for _, tg := range tc.targets {
				exec("INSERT INTO request_targets (request_id, scope, season_number, episode_number) VALUES (1, ?, ?, ?)", tg.scope, tg.season, tg.episode)
			}
			// No library folder is configured.
			if _, err := RefreshTrackedLibrary(ctx, dbm, nil); err != nil {
				t.Fatal(err)
			}
			var got string
			if err := dbm.Main.QueryRowContext(ctx, "SELECT status FROM requests WHERE id = 1").Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("request is %q, want %q", got, tc.want)
			}
		})
	}
}
