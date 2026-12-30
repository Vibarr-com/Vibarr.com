package importer

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/downloads"
)

func TestFinishedTorrentOfPackedFilesFailsAtOnce(t *testing.T) {
	e := newImportEnv(t)
	ctx := context.Background()
	rel := "Sintel.2010.1080p.WEB-DL-GRP"
	item := finishedBuiltInTorrent(t, e.dl, e.dbm, e.stage, rel, "sintel.rar", append([]byte("Rar!\x1a\x07\x01\x00"), make([]byte, 9000)...))
	rep, err := e.imp.Sweep(ctx)
	if err != nil || rep.Failed != 1 {
		t.Fatalf("rep=%+v err=%v", rep, err)
	}
	if got, _ := e.dl.GetDownload(ctx, item.ID); got.State != "failed" || !blocklisted(t, e, rel) {
		t.Fatalf("state=%q last_error=%q blocklisted=%v", got.State, got.LastError, blocklisted(t, e, rel))
	}
}

func TestDownloadWithoutAVideoIsBlocklistedWhenRetriesRunOut(t *testing.T) {
	for name, file := range map[string]string{"packed": "sintel.rar", "no video": "readme.nfo"} {
		t.Run(name, func(t *testing.T) {
			e := newImportEnv(t)
			ctx := context.Background()
			e.imp = New(e.dbm, e.dl, nil, e.imp.cfg, Options{MaxSweepRetries: 1})
			rel := "Sintel.2010.1080p.WEB-DL-GRP"
			dir := stageFile(t, e, rel, file, append([]byte("Rar!\x1a\x07\x01\x00"), make([]byte, 9000)...))
			client := builtInUsenet(t, e.dl, e.stage)
			storeOutcome(t, e.stage, downloads.CompletedDownload{ClientID: client.ID, ClientName: "Built-In", ExternalID: "vibarr_nzb_packed", Name: rel, OutputPath: dir})
			d, _ := e.dl.CreateDownload(ctx, rel, "usenet")
			if _, err := e.dbm.Main.ExecContext(ctx, "UPDATE downloads SET client_id = ?, client_name = 'Built-In', external_id = 'vibarr_nzb_packed' WHERE id = ?", client.ID, d.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := e.imp.Sweep(ctx); err != nil {
				t.Fatal(err)
			}
			if got, _ := e.dl.GetDownload(ctx, d.ID); got.State != "failed" || !blocklisted(t, e, rel) {
				t.Fatalf("state=%q last_error=%q blocklisted=%v", got.State, got.LastError, blocklisted(t, e, rel))
			}
			if _, err := os.Stat(filepath.Join(dir, file)); err != nil {
				t.Fatalf("the downloaded file is gone: %v", err)
			}
		})
	}
}
