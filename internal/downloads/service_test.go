package downloads_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
)

func TestDurableImportStateMachineAndMalwareBlock(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	svc := downloads.NewService(dbm)
	ctx := context.Background()

	// 1. Malware extension is automatically blocked at creation
	bad, err := svc.CreateDownload(ctx, "Movie.2026.2160p.exe", "torrent")
	if err != nil {
		t.Fatalf("CreateDownload bad: %v", err)
	}
	if bad.State != "blocked" {
		t.Fatalf("expected blocked state for .exe, got %s", bad.State)
	}

	// 2. Valid release advances cleanly through the durable import state machine
	good, err := svc.CreateDownload(ctx, "Dune.Part.Two.2024.2160p.REMUX.mkv", "usenet")
	if err != nil || good.State != "grabbed" {
		t.Fatalf("expected grabbed, got %+v err=%v", good, err)
	}
	for _, next := range []string{"downloading", "completed", "stable", "unpacked", "imported"} {
		good, err = svc.Transition(ctx, good.ID, next)
		if err != nil || good.State != next {
			t.Fatalf("transition to %s failed: err=%v state=%s", next, err, good.State)
		}
	}

	// 3. Invalid transition from imported must be rejected
	if _, err := svc.Transition(ctx, good.ID, "downloading"); err == nil {
		t.Fatalf("expected error on invalid transition imported -> downloading")
	}
}

type blockingGate struct {
	calls int
}

func (g *blockingGate) CheckTorrent(ctx context.Context, source, release string) error {
	g.calls++
	return &downloads.GateError{Status: "disconnected", Reason: "VPN down"}
}

func TestProtocolNormalizationAndTorrentGate(t *testing.T) {
	// Protocol normalization table
	normCases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"", "usenet", false},
		{"usenet", "usenet", false},
		{"Newznab", "usenet", false},
		{"nzb", "usenet", false},
		{"Torrent", "torrent", false},
		{"TORZNAB", "torrent", false},
		{"magnet", "torrent", false},
		{"ftp", "", true},
	}
	for _, tc := range normCases {
		got, err := downloads.NormalizeProtocol(tc.in)
		if tc.wantErr && err == nil {
			t.Fatalf("NormalizeProtocol(%q): expected error, got %q", tc.in, got)
		}
		if !tc.wantErr && (err != nil || got != tc.want) {
			t.Fatalf("NormalizeProtocol(%q) = (%q, %v), want %q", tc.in, got, err, tc.want)
		}
	}

	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	svc := downloads.NewService(dbm)
	gate := &blockingGate{}
	svc.SetTorrentGate(gate)
	ctx := context.Background()

	// Torrent aliases (Torrent, magnet, torznab) are blocked and insert ZERO rows
	for _, p := range []string{"torrent", "Torrent", "magnet", "torznab"} {
		if _, err := svc.CreateDownload(ctx, "Blocked.Release.1080p", p); !errors.Is(err, downloads.ErrTorrentBlocked) {
			t.Fatalf("protocol %q: expected ErrTorrentBlocked, got %v", p, err)
		}
	}
	list, _ := svc.ListDownloads(ctx, 50)
	if len(list) != 0 {
		t.Fatalf("expected 0 inserted rows after blocked torrent grabs, got %d", len(list))
	}

	// Usenet NEVER invokes the torrent gate and succeeds!
	callsBefore := gate.calls
	if _, err := svc.CreateDownload(ctx, "Allowed.Usenet.Release.1080p", "usenet"); err != nil {
		t.Fatalf("usenet grab should succeed with blocking torrent gate: %v", err)
	}
	if gate.calls != callsBefore {
		t.Fatalf("usenet grab must never invoke torrent gate! calls %d -> %d", callsBefore, gate.calls)
	}
}

func TestBlocklistAndDuplicateDownloadGuards(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	ctx := context.Background()
	svc := downloads.NewService(dbm)

	// 1. Create active download -> duplicate with different case returns ErrDuplicateDownload
	first, err := svc.CreateDownload(ctx, "Dune.Part.Two.2024.2160p.WEB-DL-GRP", "usenet")
	if err != nil {
		t.Fatalf("first CreateDownload failed: %v", err)
	}
	if _, err := svc.CreateDownload(ctx, "dune.part.two.2024.2160p.web-dl-grp", "usenet"); !errors.Is(err, downloads.ErrDuplicateDownload) {
		t.Fatalf("expected ErrDuplicateDownload for case-insensitive duplicate, got %v", err)
	}

	// 2. Once marked failed, the same release can be retried cleanly
	if _, err := svc.Transition(ctx, first.ID, "failed"); err != nil {
		t.Fatalf("Transition to failed: %v", err)
	}
	if _, err := svc.CreateDownload(ctx, "Dune.Part.Two.2024.2160p.WEB-DL-GRP", "usenet"); err != nil {
		t.Fatalf("expected retry after failed state to succeed, got %v", err)
	}

	// 3. Blocklisted release is rejected immediately with ErrReleaseBlocklisted
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "INSERT INTO release_blocklist (release_title, indexer_name, media_type, reason, created_at) VALUES (?, 'NZBgeek', 'movie', 'fake', '2026-12-11T00:00:00Z')", "Bad.Fake.Release.2026-SCAM")
		return e
	}); err != nil {
		t.Fatalf("insert blocklist: %v", err)
	}
	if _, err := svc.CreateDownload(ctx, "bad.fake.release.2026-scam", "usenet"); !errors.Is(err, downloads.ErrReleaseBlocklisted) {
		t.Fatalf("expected ErrReleaseBlocklisted, got %v", err)
	}
}
