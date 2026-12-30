package downloads_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
)

const urlPassword = "url-embedded-pass-9431"

func urlCredentialsService(t *testing.T) (*downloads.Service, *db.Manager) {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dbm.Close() })
	return downloads.NewService(dbm), dbm
}

// A password typed into a Usenet provider address (nntps://user:pass@host) is never stored with the
// address: the address is saved without it, and the list never shows it.
func TestUsenetProviderURLCredentialsAreNeverStored(t *testing.T) {
	svc, dbm := urlCredentialsService(t)
	ctx := context.Background()
	withCreds := "nntps://someone:" + urlPassword + "@127.0.0.1:1"

	saved, err := svc.AddClient(ctx, downloads.AddClientInput{Name: "Provider", Kind: downloads.ClientKindVibarrUsenet, BaseURL: withCreds})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(saved.BaseURL, urlPassword) || strings.Contains(saved.BaseURL, "someone") {
		t.Fatalf("saved address keeps the credentials: %s", saved.BaseURL)
	}
	var stored string
	if err := dbm.Main.QueryRowContext(ctx, "SELECT base_url FROM download_clients WHERE id = ?", saved.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored, urlPassword) {
		t.Fatalf("stored address keeps the password: %s", stored)
	}
	if _, err := svc.PatchClient(ctx, saved.ID, downloads.PatchClientInput{BaseURL: &withCreds}); err != nil {
		t.Fatal(err)
	}
	if err := dbm.Main.QueryRowContext(ctx, "SELECT base_url FROM download_clients WHERE id = ?", saved.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored, urlPassword) {
		t.Fatalf("edited address keeps the password: %s", stored)
	}
	res, err := svc.TestClientDraft(ctx, downloads.AddClientInput{Kind: downloads.ClientKindVibarrUsenet, BaseURL: withCreds})
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := json.Marshal(res); strings.Contains(string(raw), urlPassword) {
		t.Fatalf("pre-save test repeats the password: %s", raw)
	}
}

// A client row written before only built-in downloaders were supported never shows its URL
// password in the client list.
func TestStoredDownloadClientURLPasswordIsNeverShown(t *testing.T) {
	svc, dbm := urlCredentialsService(t)
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := dbm.Main.ExecContext(ctx,
		"INSERT INTO download_clients (name, kind, base_url, username, secret, category, enabled, created_at, updated_at) VALUES ('old', 'nzbget', ?, '', '', 'vibarr', 1, ?, ?)",
		"http://someone:"+urlPassword+"@127.0.0.1:1", now, now); err != nil {
		t.Fatal(err)
	}
	list, err := svc.ListClients(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("list: %v %v", list, err)
	}
	if raw, _ := json.Marshal(list); strings.Contains(string(raw), urlPassword) {
		t.Errorf("client list shows the URL password: %s", raw)
	}
	if raw, _ := json.Marshal(list); !strings.Contains(string(raw), `"base_url":"http://127.0.0.1:1"`) {
		t.Errorf("client list lost the host: %s", raw)
	}
	res, err := svc.TestClient(ctx, list[0].ID)
	if err != nil || res.OK || res.LatencyMS != 0 || !strings.Contains(res.Detail, "no longer supported") {
		t.Errorf("an unsupported client row must not be contacted, only explained: %+v %v", res, err)
	}
	if raw, _ := json.Marshal(res); strings.Contains(string(raw), urlPassword) || strings.Contains(string(raw), "127.0.0.1") {
		t.Errorf("the explanation repeats the stored address: %s", raw)
	}
}
