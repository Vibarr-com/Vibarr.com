package downloads

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestFetchReleasePayloadBlocksPrivateTargetFromPublicOrigin(t *testing.T) {
	hit := false
	localTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit = true
		_, _ = w.Write([]byte(`<nzb><file subject="x"><segments><segment bytes="1" number="1">id</segment></segments></file></nzb>`))
	}))
	defer localTarget.Close()

	// 1. Direct helper with public origin rejects loopback target before dialing.
	_, err := fetchReleasePayloadWithOrigin(context.Background(), "usenet", localTarget.URL+"/dl", "https://203.0.113.25/api")
	if !errors.Is(err, errPolicyRejected) {
		t.Fatalf("expected errPolicyRejected for loopback target from public origin, got %v", err)
	}
	if hit {
		t.Fatalf("local target was dialed despite public origin guard")
	}

	// 2. Service.FetchReleaseBytes enforces public-indexer-only DB constraint.
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	ctx := context.Background()
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO indexers (name, protocol, base_url, api_key, enabled, auto_hunt, created_at, updated_at)
			 VALUES ('PublicNZB', 'newznab', 'https://203.0.113.25', 'secret', 1, 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	svc := NewService(dbm)
	if _, _, err := svc.FetchReleaseBytes(ctx, "usenet", localTarget.URL+"/smuggled.nzb"); !errors.Is(err, errPolicyRejected) {
		t.Fatalf("FetchReleaseBytes with only public indexers = %v, want errPolicyRejected", err)
	}
	if hit {
		t.Fatalf("local target was dialed via FetchReleaseBytes when only public indexers are configured")
	}

	// 3. Adding a local LAN/loopback indexer permits legitimate local indexer grabs again.
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO indexers (name, protocol, base_url, api_key, enabled, auto_hunt, created_at, updated_at)
			 VALUES ('LocalProwlarr', 'newznab', 'http://127.0.0.1:9696', 'secret', 1, 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	raw, _, err := svc.FetchReleaseBytes(ctx, "usenet", localTarget.URL+"/local.nzb")
	if err != nil || len(raw) == 0 {
		t.Fatalf("FetchReleaseBytes with local indexer configured failed: %v", err)
	}

	// 4. Even with a local 127.0.0.1 indexer configured alongside a public indexer, an unconfigured
	// private/LAN target (e.g. link-local metadata or another LAN IP) MUST still be rejected!
	if _, _, err := svc.FetchReleaseBytes(ctx, "usenet", "http://169.254.169.254/latest/meta-data"); !errors.Is(err, errPolicyRejected) {
		t.Fatalf("FetchReleaseBytes to unconfigured private host in mixed setup = %v, want errPolicyRejected", err)
	}
	if _, _, err := svc.FetchReleaseBytes(ctx, "usenet", "http://192.168.1.50/secret.nzb"); !errors.Is(err, errPolicyRejected) {
		t.Fatalf("FetchReleaseBytes to unconfigured LAN host in mixed setup = %v, want errPolicyRejected", err)
	}
}
