package downloads_test

import (
	"context"
	"fmt"
	"testing"
)

func TestEpisodesLeftBehindByAnImportedPackAreWantedAgain(t *testing.T) {
	const before, grabbed, imported, later = "2026-01-01T00:00:00Z", "2026-01-01T00:00:05.5Z", "2026-01-01T02:00:00Z", "2026-01-03T00:00:00Z"
	type dl struct {
		release, state string
		episode        int // 0 stores the download under the show
	}
	pack := dl{"Sample.Show.S01.1080p.WEB-DL-A", "imported", 1}
	for _, tc := range []struct {
		name      string
		downloads []dl
		touched   string
		want      string // status of S01E02 afterwards
		wantS02   string
	}{
		{"imported pack", []dl{pack}, grabbed, "missing", "grabbed"},
		{"imported pack stored under the show", []dl{{pack.release, "imported", 0}}, grabbed, "missing", "grabbed"},
		{"whole show", []dl{{"Sample.Show.Complete.Series.1080p-A", "imported", 0}}, grabbed, "missing", "missing"},
		{"grabbed again after the import", []dl{pack}, later, "grabbed", "grabbed"},
		{"another download of the show is running", []dl{pack, {"Sample.Show.S01E03.1080p-B", "downloading", 3}}, grabbed, "grabbed", "grabbed"},
		{"a download waits to be sent", []dl{pack, {"Sample.Show.S01.1080p-B", "pending_dispatch", 0}}, grabbed, "grabbed", "grabbed"},
		{"state this version does not know", []dl{pack, {"Sample.Show.S01.1080p-B", "somewhere", 0}}, grabbed, "grabbed", "grabbed"},
		{"pack still running", []dl{{pack.release, "downloading", 1}}, grabbed, "grabbed", "grabbed"},
		{"pack failed only", []dl{{pack.release, "failed", 1}}, grabbed, "grabbed", "grabbed"},
		{"one imported episode", []dl{{"Sample.Show.S01E01.1080p-A", "imported", 1}}, grabbed, "grabbed", "grabbed"},
		{"no download on record", nil, grabbed, "grabbed", "grabbed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dbm, svc := openDLTestService(t)
			ctx := context.Background()
			exec := func(q string, args ...any) {
				t.Helper()
				if _, err := dbm.Main.ExecContext(ctx, q, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec("INSERT INTO titles (id, media_type, title, year, created_at, updated_at) VALUES (1, 'tv', 'Sample Show', 2020, ?, ?)", before, before)
			addEpisode := func(id, season, number int, status, path, updated string) {
				exec("INSERT INTO episodes (id, title_id, season_number, episode_number, status, file_path, file_size_bytes, measured_quality, created_at, updated_at) VALUES (?, 1, ?, ?, ?, ?, 7, '{}', ?, ?)",
					id, season, number, status, path, before, updated)
			}
			addEpisode(1, 1, 1, "available", "TV/Sample Show/S01E01.mkv", imported)
			addEpisode(2, 1, 2, "grabbed", "", tc.touched)
			addEpisode(3, 1, 3, "missing", "", grabbed)
			addEpisode(4, 1, 4, "grabbed", "TV/Sample Show/S01E04.mkv", grabbed)
			addEpisode(5, 2, 1, "grabbed", "", grabbed)
			for _, d := range tc.downloads {
				exec("INSERT INTO downloads (title_id, episode_id, release_title, protocol, state, created_at, updated_at) VALUES (1, NULLIF(?, 0), ?, 'usenet', ?, ?, ?)",
					d.episode, d.release, d.state, before, imported)
			}

			row := func(id int) (out string) {
				t.Helper()
				if err := dbm.Main.QueryRowContext(ctx, "SELECT status || ' ' || file_path || ' ' || file_size_bytes || ' ' || measured_quality FROM episodes WHERE id = ?", id).Scan(&out); err != nil {
					t.Fatal(err)
				}
				return out
			}
			untouched := []string{row(1), row(3), row(4)}
			n, err := svc.ReleaseEpisodesOfImportedPacks(ctx)
			if err != nil {
				t.Fatal(err)
			}
			state := map[string]string{"missing": "missing  0 ", "grabbed": "grabbed  7 {}"}
			if got := row(2); got != state[tc.want] {
				t.Errorf("S01E02 = %q, want %q", got, state[tc.want])
			}
			if got := row(5); got != state[tc.wantS02] {
				t.Errorf("S02E01 = %q, want %q", got, state[tc.wantS02])
			}
			if got := []string{row(1), row(3), row(4)}; fmt.Sprint(got) != fmt.Sprint(untouched) {
				t.Errorf("other episodes changed: %q, were %q", got, untouched)
			}
			wantN := int64(0)
			for _, s := range []string{tc.want, tc.wantS02} {
				if s == "missing" {
					wantN++
				}
			}
			if n != wantN {
				t.Errorf("reported %d episodes, want %d", n, wantN)
			}
		})
	}
}

func TestEpisodesOfImportedPacksAreReleasedOnlyOnce(t *testing.T) {
	dbm, svc := openDLTestService(t)
	ctx := context.Background()
	const at = "2026-01-01T00:00:00Z"
	if n, err := svc.ReleaseEpisodesOfImportedPacks(ctx); err != nil || n != 0 {
		t.Fatalf("empty library: %d, %v", n, err)
	}
	for _, q := range []string{
		"INSERT INTO titles (id, media_type, title, year, created_at, updated_at) VALUES (1, 'tv', 'Sample Show', 2020, '" + at + "', '" + at + "')",
		"INSERT INTO episodes (title_id, season_number, episode_number, status, created_at, updated_at) VALUES (1, 1, 2, 'grabbed', '" + at + "', '" + at + "')",
		"INSERT INTO downloads (title_id, release_title, protocol, state, created_at, updated_at) VALUES (1, 'Sample.Show.S01.1080p-A', 'usenet', 'imported', '" + at + "', '" + at + "')",
	} {
		if _, err := dbm.Main.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := svc.ReleaseEpisodesOfImportedPacks(ctx); err != nil || n != 0 {
		t.Fatalf("a second run changed %d episodes (%v)", n, err)
	}
}
