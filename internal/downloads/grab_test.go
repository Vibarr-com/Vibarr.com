package downloads_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/events"
)

type captureEvents struct {
	list []events.Event
}

func (c *captureEvents) Publish(_ context.Context, typ string, data map[string]any, _, _ string) (events.Event, error) {
	ev := events.Event{Type: typ, Data: data}
	c.list = append(c.list, ev)
	return ev, nil
}

type blockGate struct{ err error }

func (g *blockGate) CheckTorrent(_ context.Context, _, _ string) error { return g.err }

func openDLTestService(t *testing.T) (*db.Manager, *downloads.Service) {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	return dbm, downloads.NewService(dbm)
}

func TestGrabNoClientFailoverAndSecretRedaction(t *testing.T) {
	_, fresh := openDLTestService(t)
	ctx := context.Background()

	// No downloader configured: the grab is recorded locally.
	item, disp, err := fresh.Grab(ctx, downloads.GrabInput{ReleaseTitle: "Dune.2021.1080p.WEB-DL", Link: "https://idx.local/get?id=1", Protocol: "usenet"})
	if err != nil || disp.Dispatched || disp.Reason != "no_client" || item.ClientID != nil || item.Dispatched {
		t.Fatalf("no-client grab: item=%+v disp=%+v err=%v", item, disp, err)
	}

	svc, _, _, provider := builtInPair(t)
	svc.SetEvents(&captureEvents{})
	svc.SetNativeAllowLoopbackForTest(true)
	if _, err := svc.ControlBulk(ctx, provider.ID, "pause_all"); err != nil {
		t.Fatal(err)
	}
	backup, err := svc.AddClient(ctx, downloads.AddClientInput{Name: "Provider-Backup", Kind: downloads.ClientKindVibarrUsenet, BaseURL: "nntp://127.0.0.1:1", Username: "u", Secret: "S3CR3T-KEY"})
	if err != nil {
		t.Fatal(err)
	}
	idx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, grabTestNZB)
	}))
	defer idx.Close()

	item2, disp2, err := svc.Grab(ctx, downloads.GrabInput{ReleaseTitle: "Dune.2021.2160p.REMUX", Link: idx.URL + "/get?id=2&apikey=IDXKEY999", Protocol: "newznab"})
	if err != nil || !disp2.Dispatched || disp2.ClientID != provider.ID || !strings.HasPrefix(disp2.ExternalID, "vibarr_nzb_") || len(disp2.Attempts) != 1 {
		t.Fatalf("usenet grab: item=%+v disp=%+v err=%v", item2, disp2, err)
	}
	items, _ := svc.PollLiveQueues(ctx)
	for _, it := range items {
		if it.Protocol == "torrent" {
			t.Fatalf("a Usenet grab reached the torrent engine: %+v", it)
		}
	}

	// A release file that cannot be fetched fails the grab and never shows the indexer key.
	_, _, err = svc.Grab(ctx, downloads.GrabInput{ReleaseTitle: "Dune.2021.720p.WEB-DL", Link: "http://127.0.0.1:9/get?id=9&apikey=IDXKEY999", Protocol: "usenet"})
	if !errors.Is(err, downloads.ErrClientPushFailed) || strings.Contains(err.Error(), "IDXKEY999") {
		t.Fatalf("unfetchable release: err=%v", err)
	}

	// A hygiene-blocked release is never handed to a downloader.
	itemBlk, dispBlk, err := svc.Grab(ctx, downloads.GrabInput{ReleaseTitle: "Malware.Setup.exe", Link: "https://idx.local/get?id=3", Protocol: "usenet"})
	if err != nil || itemBlk.State != "blocked" || dispBlk.Reason != "hygiene_blocked" {
		t.Fatalf("hygiene block: item=%+v disp=%+v err=%v", itemBlk, dispBlk, err)
	}

	// Every provider turning the release down fails the grab without a new row or a leaked secret.
	blocker := filepath.Join(t.TempDir(), "not-a-folder")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	svc.SetNativeStagingDir(filepath.Join(blocker, "staging"))
	beforeList, _ := svc.ListDownloads(ctx, 50)
	_, _, err = svc.Grab(ctx, downloads.GrabInput{ReleaseTitle: "Arrival.2016.1080p", Link: idx.URL + "/get?id=4&apikey=IDXKEY999", Protocol: "usenet"})
	var pe *downloads.PushError
	if !errors.As(err, &pe) || !errors.Is(err, downloads.ErrClientPushFailed) || len(pe.Attempts) != 2 {
		t.Fatalf("expected a PushError naming both providers, got %v", err)
	}
	if afterList, _ := svc.ListDownloads(ctx, 50); len(afterList) != len(beforeList) {
		t.Fatalf("a refused grab added a download row: before=%d after=%d", len(beforeList), len(afterList))
	}
	for _, att := range pe.Attempts {
		if strings.Contains(att.Detail, "S3CR3T-KEY") || strings.Contains(att.Detail, "IDXKEY999") {
			t.Fatalf("secret leaked in PushAttempt.Detail: %q", att.Detail)
		}
	}
	if tr, _ := svc.TestClient(ctx, backup.ID); strings.Contains(tr.Detail, "S3CR3T-KEY") {
		t.Fatalf("TestClient leaked the provider password: %q", tr.Detail)
	}

	// The downloads list keeps the downloader's name after the downloader is deleted.
	if err := svc.DeleteClient(ctx, provider.ID); err != nil {
		t.Fatal(err)
	}
	list, err := svc.ListDownloads(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range list {
		found = found || (d.ID == item2.ID && d.ClientName == "Provider" && d.ExternalID == disp2.ExternalID)
	}
	if !found {
		t.Fatalf("expected the Provider name kept after deletion, got %+v", list)
	}

	// The VPN kill switch blocks a torrent before it reaches the engine and writes no row.
	svc.SetTorrentGate(&blockGate{err: &downloads.GateError{Status: "down"}})
	_, _, err = svc.Grab(ctx, downloads.GrabInput{ReleaseTitle: "Torrent.2026.1080p", Link: "magnet:?xt=urn:btih:" + strings.Repeat("ab", 20), Protocol: "torrent"})
	if !errors.Is(err, downloads.ErrTorrentBlocked) {
		t.Fatalf("expected ErrTorrentBlocked, got %v", err)
	}
	items, _ = svc.PollLiveQueues(ctx)
	if _, ok := findQueueItem(items, strings.Repeat("ab", 20)); ok {
		t.Fatal("a blocked torrent reached the engine")
	}
}

const grabTestNZB = `<?xml version="1.0" encoding="UTF-8"?>
<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><file poster="p" date="1" subject="sample.mkv (1/1)"><groups><group>alt.binaries.test</group></groups><segments><segment bytes="1" number="1">sample@example.invalid</segment></segments></file></nzb>`
