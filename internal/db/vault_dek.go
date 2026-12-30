package db

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

const (
	vaultWrappedDEKMetaKey  = "vault_wrapped_dek"
	vaultActiveKeyIDMetaKey = "vault_active_key_id"

	// A wrapped data key is stored as kw1:<master key id>:<data key id>:<base64url(nonce + sealed key)>.
	vaultWrapPrefix = "kw1:"
	vaultWrapAAD    = "vault.wrapped_dek:"
	vaultKeyIDLabel = "vibarr-vault-key-id:"

	// A new master key is written here and synced before the database commits a key change.
	vaultStagedKeySuffix = ".next"
)

// errVaultStateChanged means another process changed the vault records while this one was
// deciding which key to use; binding starts over with what is stored now.
var errVaultStateChanged = errors.New("credential vault changed while starting; start again")

// vaultKeyID names a key without revealing it.
func vaultKeyID(key [32]byte) string {
	sum := sha256.Sum256(append([]byte(vaultKeyIDLabel), key[:]...))
	return hex.EncodeToString(sum[:8])
}

func unsupportedWrapVersionErr(record string) error {
	if record == "" || strings.HasPrefix(record, vaultWrapPrefix) {
		return nil
	}
	version, _, _ := strings.Cut(record, ":")
	if len(version) > 8 {
		version = version[:8]
	}
	return fmt.Errorf("%w (data key format %q, this build supports kw1): install the newer Vibarr again; nothing was changed",
		ErrUnsupportedVaultVersion, version)
}

func wrapDEK(kek, dek [32]byte) (string, error) {
	aead, err := newVaultAEAD(kek)
	if err != nil {
		return "", err
	}
	kekID, dekID := vaultKeyID(kek), vaultKeyID(dek)
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("generate vault nonce: %w", err)
	}
	sealed := aead.Seal(nonce, nonce, dek[:], []byte(vaultWrapAAD+kekID+":"+dekID))
	return vaultWrapPrefix + kekID + ":" + dekID + ":" + base64.RawURLEncoding.EncodeToString(sealed), nil
}

func unwrapDEK(record string, kek [32]byte) (dek [32]byte, ok bool) {
	rest, found := strings.CutPrefix(record, vaultWrapPrefix)
	if !found {
		return dek, false
	}
	parts := strings.SplitN(rest, ":", 3)
	if len(parts) != 3 || parts[0] != vaultKeyID(kek) {
		return dek, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return dek, false
	}
	aead, err := newVaultAEAD(kek)
	if err != nil {
		return dek, false
	}
	ns := aead.NonceSize()
	if len(raw) < ns+aead.Overhead() {
		return dek, false
	}
	plain, err := aead.Open(nil, raw[:ns], raw[ns:], []byte(vaultWrapAAD+parts[0]+":"+parts[1]))
	if err != nil || len(plain) != len(dek) {
		return dek, false
	}
	copy(dek[:], plain)
	if vaultKeyID(dek) != parts[1] {
		return [32]byte{}, false
	}
	return dek, true
}

func storeWrappedDEK(ctx context.Context, tx *sql.Tx, record, dekID string) error {
	if _, err := tx.ExecContext(ctx, upsertSchemaMeta, vaultWrappedDEKMetaKey, record); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, upsertSchemaMeta, vaultActiveKeyIDMetaKey, dekID)
	return err
}

func readWrappedDEKTx(ctx context.Context, tx *sql.Tx) (string, error) {
	var record string
	err := tx.QueryRowContext(ctx, "SELECT value FROM schema_meta WHERE key = ?", vaultWrappedDEKMetaKey).Scan(&record)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return record, err
}

// checkSealedWith reports whether check is the vault key check sealed with key.
func checkSealedWith(key [32]byte, check string) bool {
	if !looksSealed(check) {
		return false
	}
	v, err := newSecretVaultFromKey(key)
	if err != nil {
		return false
	}
	got, err := v.Decrypt(vaultKeyCheckAAD, check)
	return err == nil && got == vaultKeyCheckPlain
}

type vaultKeyCandidate struct {
	kek    [32]byte
	legacy bool // the older reading of VIBARR_MASTER_KEY
	staged bool // the new key of an interrupted key change
}

func (v *SecretVault) keyCandidates() []vaultKeyCandidate {
	cands := []vaultKeyCandidate{{kek: v.kek}}
	if v.legacyKEK != nil {
		cands = append(cands, vaultKeyCandidate{kek: *v.legacyKEK, legacy: true})
	}
	if key, ok := readStagedVaultKey(v.keyPath); ok {
		cands = append(cands, vaultKeyCandidate{kek: key, staged: true})
	}
	return cands
}

func stagedVaultKeyPath(keyPath string) string {
	return keyPath + vaultStagedKeySuffix
}

func readStagedVaultKey(keyPath string) ([32]byte, bool) {
	var key [32]byte
	if keyPath == "" {
		return key, false
	}
	raw, err := os.ReadFile(stagedVaultKeyPath(keyPath))
	if err != nil {
		return key, false
	}
	dec, err := hex.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(dec) != len(key) {
		return key, false
	}
	copy(key[:], dec)
	return key, true
}

// writeKeyFileDurably replaces path with data through a synced temp file, so path holds either
// its old content or all of data.
func writeKeyFileDurably(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, vaultKeyFilename+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	_ = f.Chmod(0o600)
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	_ = os.Chmod(path, 0o600)
	if err := syncDirHook(dir); err != nil {
		return fmt.Errorf("sync vault key directory: %w", err)
	}
	return nil
}

func publishStagedVaultKey(keyPath string) error {
	if err := os.Rename(stagedVaultKeyPath(keyPath), keyPath); err != nil {
		return err
	}
	_ = os.Chmod(keyPath, 0o600)
	if err := syncDirHook(filepath.Dir(keyPath)); err != nil {
		return fmt.Errorf("sync published vault key directory: %w", err)
	}
	return nil
}

// bindVaultKey makes sure the vault key belongs to this database before anything is encrypted or
// decrypted with it, and only then writes a freshly generated key to disk. A database whose saved
// credentials were all sealed with a different (lost, replaced or mistyped) key stops startup with
// ErrVaultKeyMismatch and is left untouched, unless the operator explicitly accepts the loss.
//
// The master key is tried as given, then as older builds read VIBARR_MASTER_KEY, then as the new
// key of an interrupted key change; an interrupted change is finished or discarded accordingly.
func (m *Manager) bindVaultKey(ctx context.Context) error {
	if m == nil || m.vault == nil || m.Main == nil {
		return nil
	}
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if err = m.bindVaultKeyOnce(ctx); !errors.Is(err, errVaultStateChanged) {
			return err
		}
	}
	return err
}

func (m *Manager) bindVaultKeyOnce(ctx context.Context) error {
	check, err := readSchemaMeta(ctx, m.Main, vaultKeyCheckMetaKey)
	if err != nil {
		return fmt.Errorf("read vault key check: %w", err)
	}
	if uerr := unsupportedVaultVersionErr(check); uerr != nil {
		return uerr
	}
	wrapped, err := readSchemaMeta(ctx, m.Main, vaultWrappedDEKMetaKey)
	if err != nil {
		return fmt.Errorf("read vault data key: %w", err)
	}
	if uerr := unsupportedWrapVersionErr(wrapped); uerr != nil {
		return uerr
	}

	cands := m.vault.keyCandidates()
	if wrapped != "" {
		for _, c := range cands {
			if dek, ok := unwrapDEK(wrapped, c.kek); ok {
				return m.useVaultKey(ctx, c, dek, wrapped, check, true)
			}
		}
	}
	// Databases from before the data key was wrapped have their credentials sealed with the master key.
	if check != "" {
		for _, c := range cands {
			if checkSealedWith(c.kek, check) {
				return m.useVaultKey(ctx, c, c.kek, wrapped, check, true)
			}
		}
	}
	unreadable := 0
	for _, c := range cands {
		cv, err := newSecretVaultFromKey(c.kek)
		if err != nil {
			return err
		}
		r, u := m.sampleSealedSecrets(ctx, cv)
		if r > 0 {
			return m.useVaultKey(ctx, c, c.kek, wrapped, check, true)
		}
		unreadable = u
	}
	if unreadable > 0 {
		if !vaultKeyLossAccepted() {
			m.vault.dropNewSalt()
			return m.vault.mismatchError()
		}
		if err := m.acceptVaultKeyLoss(ctx); err != nil {
			return err
		}
	}
	// Nothing sealed yet (a new installation), or a key loss the operator accepted: start a new data key.
	var dek [32]byte
	if _, err := rand.Read(dek[:]); err != nil {
		return fmt.Errorf("generate vault data key: %w", err)
	}
	return m.useVaultKey(ctx, cands[0], dek, wrapped, check, false)
}

// useVaultKey makes c's master key and dek the active vault keys, storing the wrapped data key and
// key check when they are missing or stale. verified is false when nothing in the database proved
// the key, in which case a staged key file is left alone.
func (m *Manager) useVaultKey(ctx context.Context, c vaultKeyCandidate, dek [32]byte, storedWrapped, check string, verified bool) error {
	v := m.vault
	if v.unsaved && !c.staged {
		if err := m.saveNewVaultKey(); err != nil {
			return err
		}
		if m.vault != v {
			return errVaultStateChanged
		}
	}
	kek := c.kek
	if c.legacy {
		slog.Warn("VIBARR_MASTER_KEY matched the way older versions read it; saved credentials stay readable and the key is now used exactly as given")
		kek = v.kek
	}

	record := storedWrapped
	if got, ok := unwrapDEK(storedWrapped, kek); !ok || got != dek {
		var err error
		if record, err = wrapDEK(kek, dek); err != nil {
			return err
		}
	}
	activeID, err := readSchemaMeta(ctx, m.Main, vaultActiveKeyIDMetaKey)
	if err != nil {
		return fmt.Errorf("read vault data key id: %w", err)
	}
	nv, err := newSecretVaultFromKeys(kek, dek)
	if err != nil {
		return err
	}
	nv.wrapped, nv.keyPath, nv.fromEnv = record, v.keyPath, v.fromEnv

	if record != storedWrapped || activeID != vaultKeyID(dek) || !checkSealedWith(dek, check) {
		sealedCheck := nv.Encrypt(vaultKeyCheckAAD, vaultKeyCheckPlain)
		err := m.WriteMain(ctx, func(tx *sql.Tx) error {
			current, err := readWrappedDEKTx(ctx, tx)
			if err != nil {
				return err
			}
			if current != storedWrapped {
				return errVaultStateChanged
			}
			if err := storeWrappedDEK(ctx, tx, record, vaultKeyID(dek)); err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, upsertSchemaMeta, vaultKeyCheckMetaKey, sealedCheck)
			return err
		})
		if errors.Is(err, errVaultStateChanged) {
			return err
		}
		if err != nil {
			return fmt.Errorf("store vault data key: %w", err)
		}
	}

	if c.staged {
		if err := publishStagedVaultKey(v.keyPath); err != nil {
			return fmt.Errorf("finish the interrupted vault key change: %w", err)
		}
		slog.Info("finished a vault key change that was interrupted", "key_file", v.keyPath)
	} else if verified && v.keyPath != "" {
		staged := stagedVaultKeyPath(v.keyPath)
		if _, err := os.Lstat(staged); err == nil {
			if err := os.Remove(staged); err != nil {
				slog.Warn("could not remove the key file of an unfinished vault key change", "path", staged, "error", err)
			} else {
				if serr := syncDirHook(filepath.Dir(staged)); serr != nil {
					slog.Warn("could not sync directory after discarding unfinished vault key change", "path", staged, "error", serr)
				}
				slog.Info("discarded a vault key change that never reached the database", "key_file", v.keyPath)
			}
		}
	}
	m.vault = nv
	return nil
}

// vaultRotationHook, when set by a test, is asked at each step of RotateVaultKey whether to stop
// there as if the process had died.
var vaultRotationHook func(step string) bool

const (
	rotateStepStaged    = "staged"    // new key file synced, database untouched
	rotateStepCommit    = "commit"    // database changes made, transaction not committed
	rotateStepCommitted = "committed" // database committed, new key file not in place
	rotateStepPublished = "published" // new key file in place
)

var errVaultRotationHalted = errors.New("vault key change stopped")

func vaultRotationHalts(step string) bool {
	return vaultRotationHook != nil && vaultRotationHook(step)
}

// RotateVaultKey replaces the master key with newKEK by re-wrapping the data key in one row.
// Credentials are re-sealed (in the same transaction) only while the data key is still the old
// master key, as on installations created before the data key was wrapped.
//
// With a key file the change is crash-safe: the new key is synced to <key file>.next before the
// database commits and renamed into place afterwards. At startup, whichever key opens the stored
// data key wins, so an interrupted change is finished or discarded without losing a credential.
// With VIBARR_MASTER_KEY or VIBARR_MASTER_PASSPHRASE the operator must set the new key before the
// next start.
func (m *Manager) RotateVaultKey(ctx context.Context, newKEK [32]byte) error {
	if m == nil || m.Main == nil || m.vault == nil {
		return errors.New("vault is not initialized")
	}
	old := m.vault
	if newKEK == old.kek {
		return nil
	}
	dek := old.dek
	reseal := dek == old.kek
	if reseal {
		if _, err := rand.Read(dek[:]); err != nil {
			return fmt.Errorf("generate vault data key: %w", err)
		}
	}
	record, err := wrapDEK(newKEK, dek)
	if err != nil {
		return err
	}
	next, err := newSecretVaultFromKeys(newKEK, dek)
	if err != nil {
		return err
	}
	next.wrapped, next.keyPath, next.fromEnv = record, old.keyPath, old.fromEnv

	staged := ""
	if !old.fromEnv && old.keyPath != "" {
		staged = stagedVaultKeyPath(old.keyPath)
		if err := writeKeyFileDurably(staged, []byte(hex.EncodeToString(newKEK[:])+"\n")); err != nil {
			return fmt.Errorf("write new vault key: %w", err)
		}
	}
	if vaultRotationHalts(rotateStepStaged) {
		return errVaultRotationHalted
	}

	halted := false
	err = m.WriteMain(ctx, func(tx *sql.Tx) error {
		current, err := readWrappedDEKTx(ctx, tx)
		if err != nil {
			return err
		}
		if current != old.wrapped {
			return errors.New("the credential vault changed during the key change; nothing was changed")
		}
		if reseal {
			if err := resealAllSecrets(ctx, tx, old, next); err != nil {
				return err
			}
		}
		if err := storeWrappedDEK(ctx, tx, record, vaultKeyID(dek)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, upsertSchemaMeta, vaultKeyCheckMetaKey, next.Encrypt(vaultKeyCheckAAD, vaultKeyCheckPlain)); err != nil {
			return err
		}
		if vaultRotationHalts(rotateStepCommit) {
			halted = true
			return errVaultRotationHalted
		}
		return nil
	})
	if err != nil {
		if staged != "" && !halted {
			if rerr := os.Remove(staged); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
				slog.Warn("could not remove staged vault key after failed rotation", "path", staged, "error", rerr)
			} else if serr := syncDirHook(filepath.Dir(staged)); serr != nil {
				slog.Warn("could not sync directory after removing staged vault key", "path", staged, "error", serr)
			}
		}
		return err
	}
	m.vault = next
	if vaultRotationHalts(rotateStepCommitted) {
		return errVaultRotationHalted
	}
	if staged != "" {
		if err := publishStagedVaultKey(old.keyPath); err != nil {
			return fmt.Errorf("put the new vault key in place (finished automatically on the next start): %w", err)
		}
	}
	if vaultRotationHalts(rotateStepPublished) {
		return errVaultRotationHalted
	}
	return nil
}

// resealAllSecrets re-seals every credential column and secret setting in tx from one vault to another.
func resealAllSecrets(ctx context.Context, tx *sql.Tx, from, to *SecretVault) error {
	for _, c := range vaultColumns {
		rows, err := tx.QueryContext(ctx, "SELECT id, "+c.col+" FROM "+c.table+" WHERE "+c.col+" != ''")
		if err != nil {
			if isMissingSchemaErr(err) {
				continue
			}
			return err
		}
		type item struct {
			id  int64
			val string
		}
		var updates []item
		for rows.Next() {
			var id int64
			var val string
			if err := rows.Scan(&id, &val); err != nil {
				_ = rows.Close()
				return err
			}
			if uerr := unsupportedVaultVersionErr(val); uerr != nil {
				_ = rows.Close()
				return uerr
			}
			plain := val
			if looksSealed(val) {
				p, derr := from.Decrypt(c.aad, val)
				if derr != nil {
					_ = rows.Close()
					return fmt.Errorf("decrypt %s.%s row %d: %w", c.table, c.col, id, derr)
				}
				plain = p
			}
			updates = append(updates, item{id: id, val: to.Encrypt(c.aad, plain)})
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, u := range updates {
			if _, err := tx.ExecContext(ctx, "UPDATE "+c.table+" SET "+c.col+" = ? WHERE id = ?", u.val, u.id); err != nil {
				return err
			}
		}
	}
	for _, ss := range vaultSettings {
		var rawJSON, val string
		if tx.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = ? AND key = ?", ss.ns, ss.key).Scan(&rawJSON) != nil ||
			json.Unmarshal([]byte(rawJSON), &val) != nil || val == "" {
			continue
		}
		if uerr := unsupportedVaultVersionErr(val); uerr != nil {
			return uerr
		}
		plain := val
		if looksSealed(val) {
			p, derr := from.Decrypt(ss.aad, val)
			if derr != nil {
				return fmt.Errorf("decrypt setting %s.%s: %w", ss.ns, ss.key, derr)
			}
			plain = p
		}
		encJSON, _ := json.Marshal(to.Encrypt(ss.aad, plain))
		if _, err := tx.ExecContext(ctx, "UPDATE settings SET value_json = ? WHERE namespace = ? AND key = ?", string(encJSON), ss.ns, ss.key); err != nil {
			return err
		}
	}
	return nil
}
