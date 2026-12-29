package importer

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/movies"
)

func TestBuiltInUsenetSweepImportsFreshlyCompletedFileWithoutSettlingWait(t *testing.T) {
	dir := t.TempDir()
	staging := filepath.Join(dir, "staging")
	mediaDir := filepath.Join(dir, "media")
	stateDir := filepath.Join(staging, ".vibarr-usenet")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()

	mvSvc := movies.NewService(dbm)
	m, err := mvSvc.AddMovie(ctx, movies.AddMovieInput{
		Title: "Moon", Year: 2009, TMDBID: 17431,
		Slots: []movies.SlotInput{{Label: "1080p", Profile: "1080p-direct"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	dl := downloads.NewService(dbm)
	defer dl.Close()
	dl.SetNativeStagingDir(staging)
	client, err := dl.AddClient(ctx, downloads.AddClientInput{
		Name: "Built-In", Kind: downloads.ClientKindVibarrUsenet,
		BaseURL: "nntps://news.example.invalid:563", Username: "u", Secret: "p",
	})
	if err != nil {
		t.Fatal(err)
	}

	release := "Moon.2009.1080p.WEB-DL.H264-GRP"
	extID := "vibarr_nzb_fresh000001"
	jobDir := filepath.Join(staging, release+"-fresh1")
	if err := os.MkdirAll(jobDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Write a fresh MKV file (0 seconds old, right inside the 60s StableFor window).
	mkvPath := filepath.Join(jobDir, release+".mkv")
	payload := append([]byte{0x1A, 0x45, 0xDF, 0xA3}, make([]byte, 4096)...)
	if err := os.WriteFile(mkvPath, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	outcome := fmt.Sprintf(`{"client_id":%d,"client_name":"Built-In","kind":"vibarr_usenet","external_id":%q,"name":%q,"output_path":%q,"size_bytes":%d,"failed":false,"finished_at":%d}`,
		client.ID, extID, release, jobDir, len(payload), time.Now().UnixNano())
	if err := os.WriteFile(filepath.Join(stateDir, extID+".done.json"), []byte(outcome), 0o600); err != nil {
		t.Fatal(err)
	}

	item, err := dl.CreateDownload(ctx, release, "usenet")
	if err != nil {
		t.Fatal(err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx,
			"UPDATE downloads SET title_id = ?, slot_id = ?, client_id = ?, client_name = 'Built-In', external_id = ? WHERE id = ?",
			m.ID, m.Slots[0].ID, client.ID, extID, item.ID,
		)
		return e
	}); err != nil {
		t.Fatal(err)
	}

	imp := New(dbm, dl, nil, Config{
		StagingDir: func(context.Context) string { return staging },
		MediaDir:   func(context.Context) string { return mediaDir },
	}, Options{
		StableFor: 60 * time.Second,
	})

	rep, err := imp.Sweep(ctx)
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if rep.Imported != 1 || rep.Skipped != 0 {
		t.Fatalf("expected immediate import of completed built-in Usenet job without 60s settling wait; got imported=%d skipped=%d failed=%d results=%+v",
			rep.Imported, rep.Skipped, rep.Failed, rep.Results)
	}

	// External direct ImportOne on a freshly written file still respects StableFor.
	extDir := filepath.Join(staging, "External.Movie.2020.1080p")
	if err := os.MkdirAll(extDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extDir, "External.Movie.2020.1080p.mkv"), payload, 0o644); err != nil {
		t.Fatal(err)
	}
	m2, err := mvSvc.AddMovie(ctx, movies.AddMovieInput{
		Title: "External Movie", Year: 2020, TMDBID: 999001,
		Slots: []movies.SlotInput{{Label: "1080p", Profile: "1080p-direct"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	item2, err := dl.CreateDownload(ctx, "External.Movie.2020.1080p", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "UPDATE downloads SET title_id = ?, slot_id = ? WHERE id = ?", m2.ID, m2.Slots[0].ID, item2.ID)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	res2, err := imp.ImportOne(ctx, item2.ID, extDir)
	if err != nil {
		t.Fatalf("external ImportOne unexpected err: %v", err)
	}
	if res2.Status != "skipped" || !strings.Contains(res2.Reason, "still settling") {
		t.Fatalf("expected external client fresh file to wait for settling, got %+v", res2)
	}
}
