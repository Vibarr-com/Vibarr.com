package importer

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/movies"
)

func TestImportedBuiltInUsenetJobLeavesNothingInStaging(t *testing.T) {
	dir := t.TempDir()
	staging := filepath.Join(dir, "staging")
	media := filepath.Join(dir, "media")
	stateDir := filepath.Join(staging, ".vibarr-usenet")
	jobDir := filepath.Join(staging, "Dune.2021.1080p-abc123")
	for _, d := range []string{stateDir, jobDir, media} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, size := range map[string]int{"Dune.2021.1080p.mkv": 8192, "Dune.2021.1080p.nfo": 64, "Dune.2021.1080p.sfv": 64} {
		if err := os.WriteFile(filepath.Join(jobDir, name), make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()

	dl := downloads.NewService(dbm)
	defer dl.Close()
	dl.SetNativeStagingDir(staging)
	client, err := dl.AddClient(ctx, downloads.AddClientInput{
		Name: "Built-In", Kind: downloads.ClientKindVibarrUsenet, BaseURL: "nntps://news.example.invalid:563", Username: "u", Secret: "p",
	})
	if err != nil {
		t.Fatal(err)
	}
	m, err := movies.NewService(dbm).AddMovie(ctx, movies.AddMovieInput{
		Title: "Dune", Year: 2021,
		Slots: []movies.SlotInput{{Label: "1080p", Profile: "1080p-direct"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	const extID = "vibarr_nzb_cleanup00001"
	item, err := dl.CreateDownload(ctx, "Dune.2021.1080p", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx,
			"UPDATE downloads SET title_id = ?, slot_id = ?, client_id = ?, client_name = 'Built-In', external_id = ? WHERE id = ?",
			m.ID, m.Slots[0].ID, client.ID, extID, item.ID)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	outcome := fmt.Sprintf(`{"client_id":%d,"client_name":"Built-In","kind":"vibarr_usenet","external_id":%q,"name":"Dune.2021.1080p","output_path":%q,"size_bytes":8192,"failed":false,"finished_at":1}`,
		client.ID, extID, jobDir)
	if err := os.WriteFile(filepath.Join(stateDir, extID+".done.json"), []byte(outcome), 0o600); err != nil {
		t.Fatal(err)
	}

	imp := New(dbm, dl, nil, Config{
		StagingDir: func(context.Context) string { return staging },
		MediaDir:   func(context.Context) string { return media },
	}, Options{StableFor: 0})
	rep, err := imp.Sweep(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Imported != 1 {
		t.Fatalf("expected one import, got %+v", rep)
	}
	got, err := dl.GetDownload(ctx, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != "imported" || got.FinalPath == "" {
		t.Fatalf("download not imported: %+v", got)
	}
	if info, serr := os.Stat(filepath.Join(media, got.FinalPath)); serr != nil || info.Size() != 8192 {
		t.Fatalf("library file missing or wrong size after staging cleanup: %v", serr)
	}
	if _, serr := os.Stat(jobDir); !os.IsNotExist(serr) {
		t.Fatal("the job folder must be removed from staging once its files are in the library")
	}
	if _, serr := os.Stat(filepath.Join(stateDir, extID+".done.json")); !os.IsNotExist(serr) {
		t.Fatal("the stored outcome must be removed with the job")
	}
	finished, _ := dl.PollCompleted(ctx)
	for _, c := range finished {
		if c.ExternalID == extID {
			t.Fatal("built-in history still lists the job after import")
		}
	}
}
