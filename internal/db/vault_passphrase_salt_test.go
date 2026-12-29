package db

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// With a passphrase the key is derived from the passphrase and the salt file. Losing the salt file
// must be named as the cause, must not blame the passphrase or another variable, and must not
// leave a new salt behind in the original's place.
func TestMissingSaltFileIsNamedAsTheCauseAndNoNewSaltIsKept(t *testing.T) {
	t.Setenv(vaultKeyEnvVar, "")
	t.Setenv(vaultAcceptKeyLossEnvVar, "")
	t.Setenv(vaultPassphraseEnvVar, "correct horse battery staple")
	dir := t.TempDir()
	seedVaultSecrets(t, dir)
	saltPath := filepath.Join(dir, vaultSaltFilename)
	original, err := os.ReadFile(saltPath)
	if err != nil {
		t.Fatalf("salt file after first start: %v", err)
	}
	storedBefore := storedIndexerKey(t, dir)
	if err := os.Remove(saltPath); err != nil {
		t.Fatal(err)
	}

	for start := 1; start <= 2; start++ {
		mgr, err := openVaultTestDB(t, dir)
		if err == nil {
			_ = mgr.Close()
			t.Fatalf("start %d: Open succeeded without the salt file the saved credentials depend on", start)
		}
		if !errors.Is(err, ErrVaultKeyMismatch) {
			t.Fatalf("start %d: want ErrVaultKeyMismatch, got %v", start, err)
		}
		msg := err.Error()
		for _, want := range []string{saltPath, "is missing", vaultPassphraseEnvVar, "Nothing was changed"} {
			if !strings.Contains(msg, want) {
				t.Errorf("start %d: message is missing %q: %s", start, want, msg)
			}
		}
		if strings.Contains(msg, vaultKeyEnvVar) {
			t.Errorf("start %d: message blames %s, which is not in use: %s", start, vaultKeyEnvVar, msg)
		}
		if _, statErr := os.Stat(saltPath); !os.IsNotExist(statErr) {
			t.Fatalf("start %d: a new salt file was left where the original belongs (stat err=%v)", start, statErr)
		}
		if got := storedIndexerKey(t, dir); got != storedBefore {
			t.Fatalf("start %d: stored credential changed", start)
		}
	}

	if err := os.WriteFile(saltPath, original, 0o600); err != nil {
		t.Fatal(err)
	}
	mgr, err := openVaultTestDB(t, dir)
	if err != nil {
		t.Fatalf("Open with the original salt back: %v", err)
	}
	defer mgr.Close()
	if got := mgr.MustDecryptSecret("indexers.api_key", storedBefore); got != "indexer-key-1234567890" {
		t.Fatalf("secret unreadable after the salt file was put back: %q", got)
	}
}

func TestWrongPassphraseOrSaltNamesThePassphraseAndSaltFile(t *testing.T) {
	t.Setenv(vaultKeyEnvVar, "")
	t.Setenv(vaultAcceptKeyLossEnvVar, "")
	t.Setenv(vaultPassphraseEnvVar, "correct horse battery staple")
	dir := t.TempDir()
	seedVaultSecrets(t, dir)
	saltPath := filepath.Join(dir, vaultSaltFilename)
	original, err := os.ReadFile(saltPath)
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv(vaultPassphraseEnvVar, "a different passphrase entirely")
	mgr, err := openVaultTestDB(t, dir)
	if err == nil {
		_ = mgr.Close()
		t.Fatal("Open succeeded with the wrong passphrase")
	}
	msg := err.Error()
	if !errors.Is(err, ErrVaultKeyMismatch) || !strings.Contains(msg, vaultPassphraseEnvVar) || !strings.Contains(msg, saltPath) {
		t.Fatalf("want a mismatch naming %s and %s, got: %v", vaultPassphraseEnvVar, saltPath, err)
	}
	if strings.Contains(msg, vaultKeyEnvVar) {
		t.Fatalf("message blames %s, which is not in use: %s", vaultKeyEnvVar, msg)
	}
	after, err := os.ReadFile(saltPath)
	if err != nil || string(after) != string(original) {
		t.Fatalf("an existing salt file must be left as it is (err=%v)", err)
	}
}

// Setting a passphrase on an installation that has always used its key file cannot read the saved
// credentials. The message must point back to the key file, and nothing may be left behind.
func TestPassphraseSetOnKeyFileInstallPointsBackToTheKeyFile(t *testing.T) {
	t.Setenv(vaultKeyEnvVar, "")
	t.Setenv(vaultAcceptKeyLossEnvVar, "")
	t.Setenv(vaultPassphraseEnvVar, "")
	dir := t.TempDir()
	seedVaultSecrets(t, dir)
	keyPath := filepath.Join(dir, vaultKeyFilename)
	saltPath := filepath.Join(dir, vaultSaltFilename)
	storedBefore := storedIndexerKey(t, dir)

	t.Setenv(vaultPassphraseEnvVar, "correct horse battery staple")
	mgr, err := openVaultTestDB(t, dir)
	if err == nil {
		_ = mgr.Close()
		t.Fatal("Open succeeded with a passphrase that never sealed this database")
	}
	msg := err.Error()
	if !errors.Is(err, ErrVaultKeyMismatch) || !strings.Contains(msg, keyPath) || !strings.Contains(msg, "remove "+vaultPassphraseEnvVar) {
		t.Fatalf("want a mismatch that points back to the key file %s, got: %v", keyPath, err)
	}
	if _, statErr := os.Stat(saltPath); !os.IsNotExist(statErr) {
		t.Fatalf("a salt file was left behind (stat err=%v)", statErr)
	}

	t.Setenv(vaultPassphraseEnvVar, "")
	mgr, err = openVaultTestDB(t, dir)
	if err != nil {
		t.Fatalf("Open with the key file again: %v", err)
	}
	defer mgr.Close()
	if got := mgr.MustDecryptSecret("indexers.api_key", storedBefore); got != "indexer-key-1234567890" {
		t.Fatalf("secret unreadable with the key file: %q", got)
	}
}
