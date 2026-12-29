package importer

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/events"
)

type packHarness struct {
	imp      *Service
	dbm      *db.Manager
	itemID   int64
	titleID  int64
	packDir  string
	mediaDir string
	dl       *downloads.Service
	lowDisk  *atomic.Bool
}

// newPackHarness stages a three-episode pack finished by the built-in Usenet downloader.
// knownEpisodes says how many of the three the library tracks.
func newPackHarness(t *testing.T, knownEpisodes int) *packHarness {
	t.Helper()
	dir := t.TempDir()
	stageDir := filepath.Join(dir, "staging")
	mediaDir := filepath.Join(dir, "media")
	packDir := filepath.Join(stageDir, "Show.S01.1080p.WEB-DL")
	_ = os.MkdirAll(packDir, 0o755)
	_ = os.MkdirAll(mediaDir, 0o755)
	old := time.Now().Add(-time.Hour)
	for i, ep := range []string{"Show.S01E01.1080p.WEB-DL.mkv", "Show.S01E02.1080p.WEB-DL.mkv", "Show.S01E03.1080p.WEB-DL.mkv"} {
		p := filepath.Join(packDir, ep)
		body := make([]byte, 4096)
		body[0] = byte(i + 1)
		_ = os.WriteFile(p, body, 0o644)
		_ = os.Chtimes(p, old, old)
	}
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dbm.Close() })
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var titleID int64
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, "INSERT INTO titles (media_type, title, year, created_at, updated_at) VALUES ('tv', 'Show', 2022, ?, ?) RETURNING id", now, now).Scan(&titleID); err != nil {
			return err
		}
		for ep := 1; ep <= knownEpisodes; ep++ {
			if _, err := tx.ExecContext(ctx, "INSERT INTO episodes (title_id, season_number, episode_number, name, status, created_at, updated_at) VALUES (?, 1, ?, '', 'missing', ?, ?)", titleID, ep, now, now); err != nil {
				return err
			}
		}
		return nil
	})
	dl := downloads.NewService(dbm)
	client := builtInUsenet(t, dl, stageDir)
	storeOutcome(t, stageDir, downloads.CompletedDownload{ClientID: client.ID, ClientName: "Built-In", ExternalID: "vibarr_nzb_pack", Name: "Show.S01.1080p.WEB-DL", OutputPath: packDir, SizeBytes: 12288})
	item, _ := dl.CreateDownload(ctx, "Show.S01.1080p.WEB-DL", "usenet")
	_ = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "UPDATE downloads SET title_id = ?, client_id = ?, client_name = 'Built-In', external_id = 'vibarr_nzb_pack' WHERE id = ?", titleID, client.ID, item.ID)
		return e
	})
	lowDisk := &atomic.Bool{}
	imp := New(dbm, dl, events.NewBus(dbm), Config{
		StagingDir: func(context.Context) string { return stageDir },
		MediaDir:   func(context.Context) string { return mediaDir },
		LowDisk:    lowDisk.Load,
	}, Options{StableFor: 0})
	return &packHarness{imp: imp, dbm: dbm, itemID: item.ID, titleID: titleID, packDir: packDir, mediaDir: mediaDir, dl: dl, lowDisk: lowDisk}
}

func (h *packHarness) state(t *testing.T) string {
	t.Helper()
	var st string
	if err := h.dbm.Main.QueryRow("SELECT state FROM downloads WHERE id = ?", h.itemID).Scan(&st); err != nil {
		t.Fatal(err)
	}
	return st
}

func (h *packHarness) available(t *testing.T) []int {
	t.Helper()
	rows, err := h.dbm.Main.Query("SELECT episode_number FROM episodes WHERE title_id = ? AND status = 'available' ORDER BY episode_number", h.titleID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []int
	for rows.Next() {
		var n int
		_ = rows.Scan(&n)
		out = append(out, n)
	}
	return out
}

func TestImportingAPartlyImportedPackAgainKeepsTheVideosLeftBehind(t *testing.T) {
	h := newPackHarness(t, 2)
	ctx := context.Background()
	res, err := h.imp.ImportByHand(ctx, h.itemID, h.packDir)
	if err != nil || res.Status != "imported" || res.LeftBehind != 1 {
		t.Fatalf("first import: %+v err=%v", res, err)
	}
	res, err = h.imp.ImportByHand(ctx, h.itemID, h.packDir)
	if err != nil || res.Status != "already" {
		t.Fatalf("second import: %+v err=%v", res, err)
	}
	assertJobKept(t, h.dl, "vibarr_nzb_pack")
	if _, err := os.Stat(filepath.Join(h.packDir, "Show.S01E03.1080p.WEB-DL.mkv")); err != nil {
		t.Fatalf("the video left behind must survive a second import: %v", err)
	}
}

func TestPackEpisodeHitByATemporaryErrorIsRetried(t *testing.T) {
	h := newPackHarness(t, 3)
	ctx := context.Background()
	prevLink := linkFn
	t.Cleanup(func() { linkFn = prevLink })
	linkFn = func(src, dst string) error {
		if strings.Contains(src, "S01E02") {
			return &os.LinkError{Op: "link", Old: src, New: dst, Err: syscall.EXDEV}
		}
		return prevLink(src, dst)
	}
	h.lowDisk.Store(true)

	rep, err := h.imp.Sweep(ctx)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(rep.Results) != 1 || rep.Results[0].Status != "failed" || rep.Results[0].LeftBehind != 1 {
		t.Fatalf("a pack with an episode waiting on a temporary error must not count as imported: %+v", rep.Results)
	}
	if st := h.state(t); st == "imported" || st == "failed" {
		t.Fatalf("the download must stay active for a retry, got %q", st)
	}
	if got := h.available(t); len(got) != 2 || got[0] != 1 || got[1] != 3 {
		t.Fatalf("episodes placed before the error should be recorded, got %v", got)
	}
	assertJobKept(t, h.dl, "vibarr_nzb_pack")

	linkFn = prevLink
	h.lowDisk.Store(false)
	h.imp.clearRetry(h.itemID)
	res, err := h.imp.ImportOne(ctx, h.itemID, h.packDir)
	if err != nil || res.Status != "imported" || res.LeftBehind != 0 {
		t.Fatalf("retry: %+v err=%v", res, err)
	}
	if got := h.available(t); len(got) != 3 {
		t.Fatalf("every episode should be in the library after the retry, got %v", got)
	}
	if st := h.state(t); st != "imported" {
		t.Fatalf("download state after retry = %q", st)
	}
	for _, ep := range []string{"01", "02", "03"} {
		matches, _ := filepath.Glob(filepath.Join(h.mediaDir, "*", "*", "*", "*E"+ep+"*"))
		if len(matches) != 1 {
			t.Fatalf("episode %s should be in the library once, got %v", ep, matches)
		}
	}
}
