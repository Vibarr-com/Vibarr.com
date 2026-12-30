package api

import (
	"context"
	"database/sql"
	"testing"

	"github.com/vibarr/vibarr/internal/player"
)

func TestPlayerFilesInSharedFolderDoNotBorrowAnotherTitle(t *testing.T) {
	ctx := context.Background()
	srv, dbm, _, _ := newWatchIndexTestServer(t)
	now := "2026-12-16T00:00:00Z"
	var heatID, soloID int64
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		addMovie := func(tmdb int64, title string, year int, filePath string) (int64, error) {
			var id int64
			if err := tx.QueryRowContext(ctx,
				"INSERT INTO titles (media_type, tmdb_id, title, year, poster_url, overview, monitored, created_at, updated_at) VALUES ('movie', ?, ?, ?, '', '', 1, ?, ?) RETURNING id",
				tmdb, title, year, now, now).Scan(&id); err != nil {
				return 0, err
			}
			_, err := tx.ExecContext(ctx,
				"INSERT INTO slots (title_id, label, profile, edition, status, file_path, created_at, updated_at) VALUES (?, '1080p', '1080p-direct', 'Standard', 'available', ?, ?, ?)",
				id, filePath, now, now)
			return id, err
		}
		var err error
		if heatID, err = addMovie(949, "Heat", 1995, "Movies/Heat (1995).mkv"); err != nil {
			return err
		}
		if _, err = addMovie(348, "Alien", 1979, "Movies/Alien (1979).mkv"); err != nil {
			return err
		}
		if soloID, err = addMovie(264660, "Ex Machina", 2014, "Films/Ex Machina (2014)/Ex Machina (2014) - [1080p].mkv"); err != nil {
			return err
		}
		for i, show := range []string{"Severance", "Dark"} {
			var id int64
			if err := tx.QueryRowContext(ctx,
				"INSERT INTO titles (media_type, tmdb_id, title, year, poster_url, overview, monitored, created_at, updated_at) VALUES ('tv', ?, ?, 2020, '', '', 1, ?, ?) RETURNING id",
				9000+i, show, now, now).Scan(&id); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO episodes (title_id, season_number, episode_number, name, status, file_path, created_at, updated_at) VALUES (?, 1, 1, 'Pilot', 'available', ?, ?, ?)",
				id, "Shows/"+show+" - S01E01.mkv", now, now); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	out := srv.enrichPlayerFiles(ctx, nil, []player.MediaFile{
		{Name: "Heat (1995).mkv", RelPath: "Movies/Heat (1995).mkv", Ext: ".mkv", SizeBytes: 5},
		{Name: "Grandma Birthday 2024.mkv", RelPath: "Movies/Grandma Birthday 2024.mkv", Ext: ".mkv", SizeBytes: 5},
		{Name: "Ex Machina (2014) - [1080p] [Optimized].mp4", RelPath: "Films/Ex Machina (2014)/Ex Machina (2014) - [1080p] [Optimized].mp4", Ext: ".mp4", SizeBytes: 5},
		{Name: "Holiday Tapes - S01E01.mkv", RelPath: "Shows/Holiday Tapes - S01E01.mkv", Ext: ".mkv", SizeBytes: 5},
	})
	if out[3].TitleID != 0 || out[3].Title == "Severance" || out[3].Title == "Dark" {
		t.Errorf("untracked episode in a folder shared by two shows was labelled %q, title_id=%d", out[3].Title, out[3].TitleID)
	}
	if out[0].TitleID != heatID || out[0].Title != "Heat" {
		t.Errorf("tracked file: title=%q title_id=%d, want Heat/%d", out[0].Title, out[0].TitleID, heatID)
	}
	if out[1].TitleID != 0 || out[1].Title == "Heat" || out[1].Title == "Alien" {
		t.Errorf("untracked file in a folder shared by two films was labelled %q (%d), title_id=%d", out[1].Title, out[1].Year, out[1].TitleID)
	}
	if out[2].TitleID != soloID || out[2].Title != "Ex Machina" {
		t.Errorf("second file in a one-film folder: title=%q title_id=%d, want Ex Machina/%d", out[2].Title, out[2].TitleID, soloID)
	}
}
