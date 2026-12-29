package db

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// seedPlaintextIndexers writes n pre-vault (plaintext) indexer keys straight into a database file,
// the way a build without the vault stored them.
func seedPlaintextIndexers(t *testing.T, dbPath string, n int) []string {
	t.Helper()
	conn, err := sql.Open("sqlite", SQLiteFileURI(dbPath, false))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Exec(mainSchema); err != nil {
		t.Fatalf("schema: %v", err)
	}
	keys := make([]string, n)
	for i := range keys {
		keys[i] = fmt.Sprintf("PLAINTEXT_INDEXER_KEY_%04d_zzzz", i)
		if _, err := conn.Exec(`INSERT INTO indexers (name, protocol, base_url, api_key, created_at, updated_at) VALUES (?, 'newznab', ?, ?, 't', 't')`,
			fmt.Sprintf("idx%d", i), fmt.Sprintf("https://idx%d.example.invalid", i), keys[i]); err != nil {
			t.Fatal(err)
		}
	}
	return keys
}

func assertNoPlaintextOnDisk(t *testing.T, dbPath string, secrets []string) {
	t.Helper()
	for _, suffix := range []string{"", "-wal"} {
		raw, err := os.ReadFile(dbPath + suffix)
		if err != nil {
			continue
		}
		for _, secret := range secrets {
			if bytes.Contains(raw, []byte(secret)) {
				t.Fatalf("%s still contains plaintext %q after migration", filepath.Base(dbPath+suffix), secret)
			}
		}
	}
}

func TestMigrationLeavesNoPlaintextInDatabaseOrWAL(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "vibarr.db")
	keys := seedPlaintextIndexers(t, dbPath, 200)

	mgr, err := Open(dbPath, filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer mgr.Close()

	// Checked while the database is still open: no reliance on a clean shutdown to drop the WAL.
	assertNoPlaintextOnDisk(t, dbPath, keys)

	var stored string
	if err := mgr.Main.QueryRow("SELECT api_key FROM indexers WHERE name = 'idx7'").Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if got := mgr.MustDecryptSecret("indexers.api_key", stored); got != keys[7] {
		t.Fatalf("migrated secret unreadable: %q", got)
	}
}

func TestDatabaseMigratedWithoutScrubIsScrubbedOnNextStart(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "vibarr.db")
	keys := seedPlaintextIndexers(t, dbPath, 200)

	// Encrypt in place without the scrub, as the first vault release did.
	mgr, err := Open(filepath.Join(dir, "other.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	vault, err := newSecretVaultFromKey(mgr.vault.kek)
	if err != nil {
		t.Fatal(err)
	}
	_ = mgr.Close()
	conn, err := sql.Open("sqlite", SQLiteFileURI(dbPath, false))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := runTx(ctx, conn, func(tx *sql.Tx) error {
		_, err := encryptPlaintextSecrets(ctx, tx, vault)
		return err
	}); err != nil {
		t.Fatalf("encrypt in place: %v", err)
	}
	_ = conn.Close()
	raw, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	leftover := false
	for _, k := range keys {
		leftover = leftover || bytes.Contains(raw, []byte(k))
	}
	if !leftover {
		t.Skip("in-place encryption left no plaintext residue in this SQLite build; nothing to scrub")
	}

	mgr, err = Open(dbPath, filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer mgr.Close()
	assertNoPlaintextOnDisk(t, dbPath, keys)
	if done, err := readSchemaMeta(ctx, mgr.Main, vaultScrubMetaKey); err != nil || done == "" {
		t.Fatalf("scrub marker not recorded: %q %v", done, err)
	}
}

func TestSecretThatStartsWithVaultPrefixIsEncryptedAndStaysReadable(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "vibarr.db")
	conn, err := sql.Open("sqlite", SQLiteFileURI(dbPath, false))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(mainSchema); err != nil {
		t.Fatal(err)
	}
	const lookalike = "v1:my-password"
	if _, err := conn.Exec(`INSERT INTO download_clients (name, kind, base_url, secret, created_at, updated_at) VALUES ('c', 'sabnzbd', 'http://127.0.0.1:1', ?, 't', 't')`, lookalike); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()

	mgr, err := Open(dbPath, filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer mgr.Close()
	var stored string
	if err := mgr.Main.QueryRow("SELECT secret FROM download_clients WHERE name = 'c'").Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored == lookalike {
		t.Fatal("a plaintext secret starting with v1: was left unencrypted")
	}
	if got := mgr.MustDecryptSecret("download_clients.secret", stored); got != lookalike {
		t.Fatalf("secret starting with v1: was lost: got %q", got)
	}
	sealed := mgr.EncryptSecret("download_clients.secret", lookalike)
	if sealed == lookalike || mgr.MustDecryptSecret("download_clients.secret", sealed) != lookalike {
		t.Fatalf("a newly saved secret starting with v1: must round-trip, stored %q", sealed)
	}
}

func TestDatabaseSidecarFilesAreOwnerOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX file modes do not apply on Windows")
	}
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "vibarr.db")
	// A database created by an earlier build under a permissive umask.
	seedPlaintextIndexers(t, dbPath, 1)
	if err := os.Chmod(dbPath, 0o644); err != nil {
		t.Fatal(err)
	}
	mgr, err := Open(dbPath, filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer mgr.Close()
	if _, err := mgr.Main.Exec("INSERT INTO schema_meta (key, value) VALUES ('probe', '1')"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"vibarr.db", "vibarr.db-wal", "vibarr.db-shm", "activity.db", "activity.db-wal", "activity.db-shm"} {
		fi, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("stat %s: %v", name, err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s is mode %o, want 600", name, fi.Mode().Perm())
		}
	}
}
