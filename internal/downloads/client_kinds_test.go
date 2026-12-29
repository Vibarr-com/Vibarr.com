package downloads_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/downloads"
)

func TestOnlyBuiltInDownloadClientKindsAreAccepted(t *testing.T) {
	svc, dbm := urlCredentialsService(t)
	ctx := context.Background()

	for _, kind := range []string{"sabnzbd", "nzbget", "qbittorrent", "transmission", "deluge", "", "VIBARR"} {
		in := downloads.AddClientInput{Name: "X", Kind: kind, BaseURL: "http://127.0.0.1:8080", APISecret: "k"}
		if _, err := svc.AddClient(ctx, in); !errors.Is(err, downloads.ErrUnsupportedClientKind) {
			t.Errorf("add %q: want ErrUnsupportedClientKind, got %v", kind, err)
		}
		if _, err := svc.TestClientDraft(ctx, in); !errors.Is(err, downloads.ErrUnsupportedClientKind) {
			t.Errorf("test %q: want ErrUnsupportedClientKind, got %v", kind, err)
		}
	}
	if !strings.Contains(downloads.ErrUnsupportedClientKind.Error(), "only Vibarr built-in Usenet and BitTorrent downloaders are supported") {
		t.Fatalf("unexpected error text: %v", downloads.ErrUnsupportedClientKind)
	}

	provider, err := svc.AddClient(ctx, downloads.AddClientInput{Name: "Provider", Kind: downloads.ClientKindVibarrUsenet, BaseURL: "nntps://news.example.com:563", Username: "u", Secret: "p"})
	if err != nil {
		t.Fatal(err)
	}
	other := "sabnzbd"
	if _, err := svc.PatchClient(ctx, provider.ID, downloads.PatchClientInput{Kind: &other}); !errors.Is(err, downloads.ErrUnsupportedClientKind) {
		t.Fatalf("switching a provider to an external kind must be refused, got %v", err)
	}

	// A row of a kind that is no longer supported stays listed so the owner can delete it, but it is
	// never routed, polled, controlled or edited.
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := dbm.Main.ExecContext(ctx,
		"INSERT INTO download_clients (name, kind, base_url, username, secret, category, enabled, priority, created_at, updated_at) VALUES ('Old', 'qbittorrent', 'http://127.0.0.1:1', '', '', 'vibarr', 1, 1, ?, ?)",
		now, now)
	if err != nil {
		t.Fatal(err)
	}
	legacyID, _ := res.LastInsertId()
	if ok, err := svc.HasClientFor(ctx, "torrent"); err != nil || ok {
		t.Fatalf("an external torrent row must not count as a torrent client: ok=%v err=%v", ok, err)
	}
	if items, errs := svc.PollLiveQueues(ctx); len(errs) != 0 || len(items) != 0 {
		t.Fatalf("polling must never contact an external client: items=%v errs=%v", items, errs)
	}
	name := "Renamed"
	if _, err := svc.PatchClient(ctx, legacyID, downloads.PatchClientInput{Name: &name}); err == nil {
		t.Fatal("an external client row must not be editable")
	}
	if _, err := svc.ControlItem(ctx, downloads.ControlItemInput{ClientID: legacyID, ExternalID: strings.Repeat("ab", 20), Action: "pause"}); err == nil {
		t.Fatal("an external client row must not be controllable")
	}
	if err := svc.RemoveFromClient(ctx, legacyID, strings.Repeat("ab", 20), true); err == nil {
		t.Fatal("an external client row must not be asked to remove anything")
	}
	list, err := svc.ListClients(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("both rows must stay listed: %+v %v", list, err)
	}
	if err := svc.DeleteClient(ctx, legacyID); err != nil {
		t.Fatalf("an external client row must be deletable: %v", err)
	}
}
