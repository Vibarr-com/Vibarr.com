package importer

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/movies"
)

func TestImportOnePersistsMeasuredQualityOnMovieSlot(t *testing.T) {
	dir := t.TempDir()
	stageRoot := filepath.Join(dir, "staging")
	mediaRoot := filepath.Join(dir, "media")
	if err := os.MkdirAll(filepath.Join(stageRoot, "Dune.2021.2160p.UHD.BluRay.Remux.DV.HEVC-GRP"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(mediaRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	// Obfuscated Usenet filename inside release folder: measured_quality must come from release title!
	obfMKV := filepath.Join(stageRoot, "Dune.2021.2160p.UHD.BluRay.Remux.DV.HEVC-GRP", "9f8e7d6c5b4a3210fedcba9876543210.mkv")
	payload := append([]byte{0x1A, 0x45, 0xDF, 0xA3}, make([]byte, 4096)...)
	if err := os.WriteFile(obfMKV, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	movSvc := movies.NewService(dbm)
	dlSvc := downloads.NewService(dbm)
	m, err := movSvc.AddMovie(ctx, movies.AddMovieInput{
		Title: "Dune", Year: 2021,
		Slots: []movies.SlotInput{{Label: "4K DV Remux", Profile: "2160p-dv-remux", Edition: "Standard"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	dlItem, err := dlSvc.CreateDownloadForTarget(ctx,
		downloads.DownloadTarget{TitleID: &m.ID, SlotID: m.Slots[0].ID},
		"Dune.2021.2160p.UHD.BluRay.Remux.DV.HEVC-GRP", "usenet",
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dbm.Main.ExecContext(ctx, "UPDATE downloads SET state = 'completed', staging_path = ? WHERE id = ?", filepath.Dir(obfMKV), dlItem.ID); err != nil {
		t.Fatal(err)
	}

	imp := New(dbm, dlSvc, nil, Config{
		StagingDir: func(context.Context) string { return stageRoot },
		MediaDir:   func(context.Context) string { return mediaRoot },
	}, Options{StableFor: 0})
	res, err := imp.ImportOne(ctx, dlItem.ID, filepath.Dir(obfMKV))
	if err != nil || res.Status != "imported" {
		t.Fatalf("ImportOne failed: res=%+v err=%v", res, err)
	}

	var mqRaw string
	if err := dbm.Main.QueryRowContext(ctx, "SELECT measured_quality FROM slots WHERE id = ?", m.Slots[0].ID).Scan(&mqRaw); err != nil {
		t.Fatalf("read measured_quality: %v", err)
	}
	var mq struct {
		Resolution string   `json:"resolution"`
		Source     string   `json:"source"`
		Codec      string   `json:"codec"`
		HDR        []string `json:"hdr"`
	}
	if err := json.Unmarshal([]byte(mqRaw), &mq); err != nil {
		t.Fatalf("invalid measured_quality JSON %q: %v", mqRaw, err)
	}
	if mq.Resolution != "2160p" || mq.Source != "remux" || mq.Codec != "hevc" || len(mq.HDR) == 0 {
		t.Fatalf("unexpected measured_quality: %+v (raw=%s)", mq, mqRaw)
	}
}
