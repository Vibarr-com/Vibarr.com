package downloads_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/downloads"
)

const controlNZB = `<?xml version="1.0" encoding="UTF-8"?>
<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><file poster="p" date="1" subject="control.mkv (1/1)"><groups><group>alt.binaries.test</group></groups><segments><segment bytes="1" number="1">control@example.invalid</segment></segments></file></nzb>`

func TestValidateExternalIDAcceptsOnlyBuiltInIDs(t *testing.T) {
	for _, tc := range []struct {
		kind, id string
		wantErr  bool
	}{
		{downloads.ClientKindVibarrTorrent, "all", true},
		{downloads.ClientKindVibarrTorrent, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa|bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", true},
		{downloads.ClientKindVibarrTorrent, "0123456789abcdef0123456789abcdef01234567", false},
		{downloads.ClientKindVibarrUsenet, "vibarr_nzb_abc123,vibarr_nzb_def456", true},
		{downloads.ClientKindVibarrUsenet, "vibarr_nzb_abc123", false},
		{"sabnzbd", "SABnzbd_nzo_abc123", true},
		{"qbittorrent", "0123456789abcdef0123456789abcdef01234567", true},
	} {
		err := downloads.ValidateExternalID(tc.kind, tc.id)
		if (err != nil) != tc.wantErr {
			t.Fatalf("ValidateExternalID(%q,%q) err=%v wantErr=%v", tc.kind, tc.id, err, tc.wantErr)
		}
	}
}

func TestControlBuiltInUsenetAndTorrentItems(t *testing.T) {
	svc, dbm, _ := builtInTorrentService(t, "both")
	ctx := context.Background()
	cfg := svc.TorrentSettings(ctx)
	cfg.Enabled = true
	cfg.ListenPort = 0
	if _, err := svc.SaveTorrentSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	provider, err := svc.AddClient(ctx, downloads.AddClientInput{Name: "Provider", Kind: downloads.ClientKindVibarrUsenet, BaseURL: "nntps://news.example.invalid:563"})
	if err != nil {
		t.Fatal(err)
	}
	// Hold the Usenet engine so the queued job never contacts the provider.
	if _, err := svc.ControlBulk(ctx, provider.ID, "pause_all"); err != nil {
		t.Fatalf("pause_all: %v", err)
	}

	idx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, controlNZB)
	}))
	defer idx.Close()
	_, disp, err := svc.Grab(ctx, downloads.GrabInput{ReleaseTitle: "Corrupt.Release.2026-BAD", Link: idx.URL + "/get", Protocol: "usenet"})
	if err != nil || !strings.HasPrefix(disp.ExternalID, "vibarr_nzb_") {
		t.Fatalf("usenet grab: %+v err %v", disp, err)
	}
	nzbID := disp.ExternalID
	for _, in := range []downloads.ControlItemInput{
		{ClientID: provider.ID, ExternalID: nzbID, Action: "priority", Priority: "force"},
		{ClientID: provider.ID, ExternalID: nzbID, Action: "top"},
		{ClientID: provider.ID, ExternalID: nzbID, Action: "pause"},
	} {
		if _, err := svc.ControlItem(ctx, in); err != nil {
			t.Fatalf("usenet %s: %v", in.Action, err)
		}
	}
	if _, err := svc.ControlItem(ctx, downloads.ControlItemInput{ClientID: provider.ID, ExternalID: nzbID, Action: "priority", Priority: "urgent"}); err == nil {
		t.Fatal("an unknown priority must be refused")
	}
	if _, err := svc.ControlItem(ctx, downloads.ControlItemInput{ClientID: provider.ID, ExternalID: nzbID, Action: "remove", DeleteFiles: true, Blocklist: true}); err != nil {
		t.Fatalf("usenet remove+blocklist: %v", err)
	}
	var blCount int
	_ = dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM release_blocklist WHERE release_title = 'Corrupt.Release.2026-BAD'").Scan(&blCount)
	if blCount != 1 {
		t.Fatalf("expected 1 blocklist entry after remove+blocklist, got %d", blCount)
	}

	hash := strings.Repeat("cd", 20)
	_, tdisp, err := svc.Grab(ctx, downloads.GrabInput{ReleaseTitle: "Control.Show.S01E01", Link: "magnet:?xt=urn:btih:" + hash, Protocol: "torrent"})
	if err != nil {
		t.Fatalf("torrent grab: %v", err)
	}
	if _, err := svc.ControlItem(ctx, downloads.ControlItemInput{ClientID: tdisp.ClientID, ExternalID: hash, Action: "pause"}); err != nil {
		t.Fatalf("torrent pause: %v", err)
	}
	for _, in := range []downloads.ControlItemInput{
		{ClientID: tdisp.ClientID, ExternalID: hash, Action: "priority", Priority: "high"},
		{ClientID: tdisp.ClientID, ExternalID: hash, Action: "top"},
	} {
		if _, err := svc.ControlItem(ctx, in); !errors.Is(err, downloads.ErrUnsupportedAction) {
			t.Fatalf("torrent %s: expected ErrUnsupportedAction, got %v", in.Action, err)
		}
	}

	if _, err := svc.ControlItem(ctx, downloads.ControlItemInput{ClientID: tdisp.ClientID, ExternalID: hash, Action: "sequential"}); err == nil {
		t.Fatal("an unknown action must be refused")
	}

	items, errs := svc.PollLiveQueues(ctx)
	if len(errs) != 0 {
		t.Fatalf("poll errors: %v", errs)
	}
	for _, it := range items {
		if it.ExternalID == nzbID {
			t.Fatalf("removed Usenet job is still queued: %+v", it)
		}
	}
	if q, ok := findQueueItem(items, hash); !ok || !q.Paused {
		t.Fatalf("torrent must be paused: %+v", q)
	}
}
