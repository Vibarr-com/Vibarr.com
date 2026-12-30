package db

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// openForRotation prepares a file-backed database holding the upgrade test secrets. With
// olderRelease the credentials are sealed directly with the master key, so a key change must
// also re-seal them; otherwise they sit under a separate wrapped data key.
func openForRotation(t *testing.T, dir string, olderRelease bool) *Manager {
	t.Helper()
	t.Setenv(vaultKeyEnvVar, "")
	t.Setenv(vaultPassphraseEnvVar, "")
	mgr, err := openVaultTestDB(t, dir)
	if err != nil {
		t.Fatal(err)
	}
	fileKey, dek := mgr.vault.kek, mgr.vault.dek
	_ = mgr.Close()
	if olderRelease {
		dek = fileKey
	}
	writeOlderReleaseDatabase(t, dir, dek, true)
	if err := os.WriteFile(filepath.Join(dir, vaultKeyFilename), []byte(hex.EncodeToString(fileKey[:])+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !olderRelease {
		record, err := wrapDEK(fileKey, dek)
		if err != nil {
			t.Fatal(err)
		}
		conn, err := sql.Open("sqlite", SQLiteFileURI(filepath.Join(dir, "vibarr.db"), false))
		if err != nil {
			t.Fatal(err)
		}
		_, err1 := conn.Exec(upsertSchemaMeta, vaultWrappedDEKMetaKey, record)
		_, err2 := conn.Exec(upsertSchemaMeta, vaultActiveKeyIDMetaKey, vaultKeyID(dek))
		_ = conn.Close()
		if err1 != nil || err2 != nil {
			t.Fatal(err1, err2)
		}
	}
	mgr, err = openVaultTestDB(t, dir)
	if err != nil {
		t.Fatalf("Open before key change: %v", err)
	}
	assertSecretsReadable(t, mgr)
	if (mgr.vault.dek == mgr.vault.kek) != olderRelease {
		t.Fatalf("unexpected key layout: data key equals master key = %v", mgr.vault.dek == mgr.vault.kek)
	}
	return mgr
}

func readKeyFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read key file: %v", err)
	}
	return strings.TrimSpace(string(raw))
}

func TestVaultKeyChangeSurvivesInterruptionAtEveryStep(t *testing.T) {
	steps := []struct {
		stop      string
		committed bool
	}{
		{rotateStepStaged, false},
		{rotateStepCommit, false},
		{rotateStepCommitted, true},
		{rotateStepPublished, true},
		{"", true},
	}
	for _, layout := range []string{"wrapped data key", "older release"} {
		for _, step := range steps {
			name := layout + "/stop after " + step.stop
			if step.stop == "" {
				name = layout + "/no interruption"
			}
			t.Run(name, func(t *testing.T) {
				dir := t.TempDir()
				keyPath := filepath.Join(dir, vaultKeyFilename)
				mgr := openForRotation(t, dir, layout == "older release")
				oldKey := mgr.vault.kek
				var newKey [32]byte
				if _, err := rand.Read(newKey[:]); err != nil {
					t.Fatal(err)
				}

				t.Cleanup(func() { vaultRotationHook = nil })
				vaultRotationHook = func(s string) bool { return s == step.stop }
				err := mgr.RotateVaultKey(context.Background(), newKey)
				vaultRotationHook = nil
				if step.stop == "" {
					if err != nil {
						t.Fatalf("RotateVaultKey: %v", err)
					}
					assertSecretsReadable(t, mgr)
				} else if !errors.Is(err, errVaultRotationHalted) {
					t.Fatalf("RotateVaultKey = %v, want it stopped at %s", err, step.stop)
				}
				_ = mgr.Close()

				// The next start settles the interrupted change and every credential still opens.
				want := oldKey
				if step.committed {
					want = newKey
				}
				for start := 1; start <= 2; start++ {
					mgr, err := openVaultTestDB(t, dir)
					if err != nil {
						t.Fatalf("start %d after stopping at %q: %v", start, step.stop, err)
					}
					assertSecretsReadable(t, mgr)
					if mgr.vault.kek != want {
						t.Fatalf("start %d uses the wrong master key (committed=%v)", start, step.committed)
					}
					if got := readKeyFile(t, keyPath); got != hex.EncodeToString(want[:]) {
						t.Fatalf("start %d: key file does not hold the key the database needs", start)
					}
					if _, err := os.Lstat(stagedVaultKeyPath(keyPath)); !os.IsNotExist(err) {
						t.Fatalf("start %d: staged key file left behind", start)
					}
					if mgr.vault.dek == mgr.vault.kek && step.committed {
						t.Fatal("after a key change the data key must no longer be the master key")
					}
					leftovers, _ := filepath.Glob(filepath.Join(dir, vaultKeyFilename+".*.tmp"))
					if len(leftovers) != 0 {
						t.Fatalf("temp key files left behind: %v", leftovers)
					}
					_ = mgr.Close()
				}
			})
		}
	}
}

func TestInterruptedKeyChangeWithNeitherKeyRefusesStartUntouched(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, vaultKeyFilename)
	mgr := openForRotation(t, dir, false)
	var newKey, stranger [32]byte
	if _, err := rand.Read(newKey[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := rand.Read(stranger[:]); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { vaultRotationHook = nil })
	vaultRotationHook = func(s string) bool { return s == rotateStepCommitted }
	if err := mgr.RotateVaultKey(context.Background(), newKey); !errors.Is(err, errVaultRotationHalted) {
		t.Fatalf("RotateVaultKey = %v", err)
	}
	vaultRotationHook = nil
	_ = mgr.Close()

	// The staged key is lost too: only the old key file (which no longer opens the database) is left.
	strangerHex := hex.EncodeToString(stranger[:]) + "\n"
	if err := os.WriteFile(stagedVaultKeyPath(keyPath), []byte(strangerHex), 0o600); err != nil {
		t.Fatal(err)
	}
	keyBefore := readKeyFile(t, keyPath)
	storedBefore := storedIndexerKey(t, dir)

	mgr, err := openVaultTestDB(t, dir)
	if err == nil {
		_ = mgr.Close()
		t.Fatal("Open succeeded although neither key opens the database")
	}
	if !errors.Is(err, ErrVaultKeyMismatch) {
		t.Fatalf("expected ErrVaultKeyMismatch, got %v", err)
	}
	if readKeyFile(t, keyPath) != keyBefore {
		t.Fatal("a refused start must not touch the key file")
	}
	if got, _ := os.ReadFile(stagedVaultKeyPath(keyPath)); string(got) != strangerHex {
		t.Fatal("a refused start must not touch the staged key file")
	}
	if storedIndexerKey(t, dir) != storedBefore {
		t.Fatal("a refused start must not change stored ciphertext")
	}

	// Putting the right key back in the staged file finishes the change.
	if err := os.WriteFile(stagedVaultKeyPath(keyPath), []byte(hex.EncodeToString(newKey[:])+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mgr, err = openVaultTestDB(t, dir)
	if err != nil {
		t.Fatalf("Open with the staged key back: %v", err)
	}
	defer mgr.Close()
	assertSecretsReadable(t, mgr)
	if readKeyFile(t, keyPath) != hex.EncodeToString(newKey[:]) {
		t.Fatal("the finished change must leave the new key in the key file")
	}
}

func TestDamagedStagedKeyIsDiscardedWhenCurrentKeyOpensDatabase(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, vaultKeyFilename)
	mgr := openForRotation(t, dir, false)
	_ = mgr.Close()
	if err := os.WriteFile(stagedVaultKeyPath(keyPath), []byte("0123"), 0o600); err != nil {
		t.Fatal(err)
	}
	mgr, err := openVaultTestDB(t, dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer mgr.Close()
	assertSecretsReadable(t, mgr)
	if _, err := os.Lstat(stagedVaultKeyPath(keyPath)); !os.IsNotExist(err) {
		t.Fatal("a staged key that never reached the database must be removed")
	}
}
