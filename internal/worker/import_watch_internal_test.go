package worker

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/importer"
)

func TestImportWatchOnlySweepsWhileDownloadsAreInFlight(t *testing.T) {
	dir := t.TempDir()
	staging := filepath.Join(dir, "staging")

	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dl := downloads.NewService(dbm)
	dl.SetNativeStagingDir(staging)
	defer dl.Close()
	client, err := dl.AddClient(ctx, downloads.AddClientInput{
		Name: "Provider", Kind: downloads.ClientKindVibarrUsenet, BaseURL: "nntps://news.example.invalid:563", Username: "u", Secret: "p",
	})
	if err != nil {
		t.Fatal(err)
	}
	const extID = "vibarr_nzb_watch0000001"
	stateDir := filepath.Join(staging, ".vibarr-usenet")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(struct {
		downloads.CompletedDownload
		FinishedAt int64 `json:"finished_at"`
	}{downloads.CompletedDownload{
		ClientID: client.ID, ClientName: "Provider", Kind: downloads.ClientKindVibarrUsenet, ExternalID: extID,
		Name: "Example.2021.1080p", Failed: true, FailReason: "Unpacking failed",
	}, 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, extID+".done.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	e := NewEngine(dbm, nil, nil, nil, nil, dl, dir)
	e.SetImporter(importer.New(dbm, dl, nil, importer.Config{
		StagingDir: func(context.Context) string { return staging },
		MediaDir:   func(context.Context) string { return filepath.Join(dir, "media") },
	}, importer.Options{}))

	if got := e.importWatchTick(ctx); got != "idle" {
		t.Fatalf("tick with nothing in flight = %q, want idle", got)
	}

	item, err := dl.CreateDownload(ctx, "Example.2021.1080p", "usenet")
	if err != nil {
		t.Fatal(err)
	}
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"UPDATE downloads SET client_id = ?, client_name = 'Provider', external_id = ? WHERE id = ?", client.ID, extID, item.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := e.importWatchTick(ctx); got != "started" {
		t.Fatalf("tick with a download in flight = %q, want started", got)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		latest, gerr := dl.GetDownload(ctx, item.ID)
		if gerr != nil {
			t.Fatal(gerr)
		}
		if latest.State == "failed" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("download still %q after the watch tick", latest.State)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
