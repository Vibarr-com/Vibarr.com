package downloads_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
)

// After an update, a SABnzbd entry saved by an older version is still listed. Testing it must say
// what happened and what to do instead of reporting that the client does not exist.
func TestTestingAClientFromAnOlderVersionExplainsWhatToDo(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var sabID int64
	if err := dbm.Main.QueryRow("INSERT INTO download_clients (name, kind, base_url, username, secret, category, enabled, created_at, updated_at) VALUES ('Home SAB', 'sabnzbd', 'http://sab.example.invalid:8080', '', '', 'vibarr', 0, ?, ?) RETURNING id", now, now).Scan(&sabID); err != nil {
		t.Fatal(err)
	}
	svc := downloads.NewService(dbm)

	res, err := svc.TestClient(context.Background(), sabID)
	if err != nil {
		t.Fatalf("testing a client saved by an older version failed with %v, want a result that explains it", err)
	}
	if res.OK {
		t.Fatalf("a client Vibarr no longer uses tested OK")
	}
	for _, want := range []string{"SABnzbd", "no longer", "Usenet provider"} {
		if !strings.Contains(res.Detail, want) {
			t.Fatalf("test detail %q does not mention %q", res.Detail, want)
		}
	}

	if _, err := svc.TestClient(context.Background(), sabID+100); err == nil {
		t.Fatalf("testing a client that does not exist must still fail")
	}
	if n := downloads.CountUsableClients(mustList(t, svc)); n != 0 {
		t.Fatalf("usable downloaders = %d, want 0 when only an old SABnzbd entry is saved", n)
	}
}

func mustList(t *testing.T, svc *downloads.Service) []downloads.ClientConfig {
	t.Helper()
	cl, err := svc.ListClients(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return cl
}
