package api

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"unsafe"

	"github.com/vibarr/vibarr/internal/player"
)

func TestSeriesOverviewIsReadOnceForAllEpisodes(t *testing.T) {
	ctx := context.Background()
	srv, dbm, _, _ := newWatchIndexTestServer(t)
	now := "2026-01-01T00:00:00Z"
	showText := strings.Repeat("A long plot summary. ", 20)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		add := func(mediaType, title, overview string) (id int64, err error) {
			err = tx.QueryRowContext(ctx,
				"INSERT INTO titles (media_type, title, year, poster_url, overview, monitored, created_at, updated_at) VALUES (?, ?, 2010, '/img/p.jpg', ?, 1, ?, ?) RETURNING id",
				mediaType, title, overview, now, now).Scan(&id)
			return id, err
		}
		show, err := add("tv", "Long Show", showText)
		if err != nil {
			return err
		}
		for e := 1; e <= 3; e++ {
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO episodes (title_id, season_number, episode_number, name, status, file_path, created_at, updated_at) VALUES (?, 1, ?, 'Part', 'available', ?, ?, ?)",
				show, e, fmt.Sprintf("TV/Long Show/Long Show - S01E%02d.mkv", e), now, now); err != nil {
				return err
			}
		}
		movie, err := add("movie", "Short Film", "A short film.")
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx,
			"INSERT INTO slots (title_id, label, profile, edition, status, file_path, created_at, updated_at) VALUES (?, '1080p', '1080p-direct', 'Standard', 'available', 'Movies/Short Film (2010).mkv', ?, ?)",
			movie, now, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	files := []player.MediaFile{{Name: "Short Film (2010).mkv", RelPath: "Movies/Short Film (2010).mkv", Ext: ".mkv"}}
	for e := 1; e <= 3; e++ {
		name := fmt.Sprintf("Long Show - S01E%02d.mkv", e)
		files = append(files, player.MediaFile{Name: name, RelPath: "TV/Long Show/" + name, Ext: ".mkv"})
	}
	out := srv.enrichPlayerFiles(ctx, nil, files)
	if out[0].Overview != "A short film." {
		t.Fatalf("movie overview = %q", out[0].Overview)
	}
	for i, f := range out[1:] {
		if f.Overview != showText || f.PosterURL != "/img/p.jpg" || f.Episode != i+1 {
			t.Fatalf("episode %d lost its details: %+v", i+1, f)
		}
		if unsafe.StringData(f.Overview) != unsafe.StringData(out[1].Overview) {
			t.Errorf("episode %d holds its own copy of the series overview", i+1)
		}
	}
}
