package db

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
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
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/crypto/argon2"
)

const (
	vaultPrefix           = "v1:"
	vaultKeyFilename      = ".vibarr.key"
	vaultSaltFilename     = ".vibarr.salt"
	vaultKeyEnvVar        = "VIBARR_MASTER_KEY"
	vaultPassphraseEnvVar = "VIBARR_MASTER_PASSPHRASE"
	vaultLegacyKeyLabel   = "vibarr-credential-vault-v1:"

	vaultArgonTime    = 3
	vaultArgonMemory  = 64 * 1024
	vaultArgonThreads = 4
	vaultSaltBytes    = 16

	// vaultAcceptKeyLossEnvVar lets an operator whose vault key is gone for good start anyway.
	vaultAcceptKeyLossEnvVar = "VIBARR_VAULT_ACCEPT_KEY_LOSS"

	// A known value sealed with the vault key and kept in schema_meta. It records which key this
	// database was last started with, so a later start can tell the right key from a wrong one
	// even while some saved credentials are unreadable.
	vaultKeyCheckMetaKey = "vault_key_check"
	vaultKeyCheckAAD     = "vault.key_check"
	vaultKeyCheckPlain   = "vibarr-vault-key-check"

	// Set once the database file has been rewritten after plaintext secrets were encrypted in place.
	vaultScrubMetaKey = "vault_plaintext_scrubbed"

	// A sealed value is the prefix plus base64url of nonce (12) + GCM tag (16) + at least one byte.
	vaultMinPayloadLen = 39
	vaultMinSealedLen  = len(vaultPrefix) + vaultMinPayloadLen
)

// ErrVaultKeyMismatch means the vault key in use cannot read the credentials stored in the database.
var ErrVaultKeyMismatch = errors.New("credential vault key does not match this database")

// ErrUnsupportedVaultVersion means a stored credential uses a newer vault envelope format (e.g. v2:)
// that this build cannot decrypt.
var ErrUnsupportedVaultVersion = errors.New("credential vault uses a newer encryption format")

type vaultColumn struct {
	table string
	col   string
	aad   string
}

type vaultSetting struct {
	ns  string
	key string
	aad string
	// field names the member holding the secret when value_json is an object instead of a string.
	field string
}

// secret returns the stored secret inside raw, the setting's value_json.
func (ss vaultSetting) secret(raw string) (string, error) {
	var val string
	if ss.field == "" {
		err := json.Unmarshal([]byte(raw), &val)
		return val, err
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &obj); err != nil || obj[ss.field] == nil {
		return "", err
	}
	err := json.Unmarshal(obj[ss.field], &val)
	return val, err
}

// withSecret returns raw with its secret replaced by val; every other member stays as it was.
func (ss vaultSetting) withSecret(raw, val string) (string, error) {
	enc, err := json.Marshal(val)
	if err != nil || ss.field == "" {
		return string(enc), err
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		return "", err
	}
	obj[ss.field] = enc
	out, err := json.Marshal(obj)
	return string(out), err
}

var vaultColumns = []vaultColumn{
	{"indexers", "api_key", "indexers.api_key"},
	{"download_clients", "secret", "download_clients.secret"},
	{"external_apps", "api_key", "external_apps.api_key"},
	{"users", "totp_secret", "users.totp_secret"},
	{"webhooks", "url", "webhooks.url"},
	{"iptv_playlists", "url", "iptv.source_url"},
	{"iptv_epg_sources", "url", "iptv.source_url"},
	{"iptv_channels", "stream_url", "iptv.stream_url"},
	{"sports_event_candidates", "link", "sports_event_candidates.link"},
	{"exchange_peers", "outbound_token", "exchange_peers.outbound_token"},
	{"exchange_peers", "pending_mutual_token", "exchange_peers.pending_mutual_token"},
	{"watch_pair_codes", "issued_token", "watch_pair_codes.issued_token"},
	{"stream_sources", "source_uri", "stream_sources.source_uri"},
}

var vaultSettings = []vaultSetting{
	{"metadata", "tmdb_api_key", "metadata.tmdb_api_key", ""},
	{"email", "password", "email.password", ""},
	{"vpn", "gluetun_api_key", "vpn.gluetun_api_key", ""},
	{"logging", "sink_target", "logging.sink_target", ""},
	{"logging", "sink_token", "logging.sink_token", ""},
	{"exchange", "item_hmac_key", "exchange.item_hmac_key", ""},
	{"backup", "mirror_passphrase", "backup.mirror_passphrase", ""},
	{"supporter", "config", "supporter.webhook_secret", "webhook_secret_sealed"},
}

// SecretVault provides transparent AES-256-GCM authenticated encryption at rest for
// service credentials (indexer API keys, download client passwords, 2FA TOTP seeds,
// webhook tokens, IPTV URLs, SMTP/VPN/TMDB secrets).
//
// Credentials are sealed with a data key (dek). The master key (kek) from the key file or the
// environment only wraps the data key, so changing the master key rewrites a single record.
type SecretVault struct {
	aead cipher.AEAD
	dek  [32]byte
	kek  [32]byte
	// legacyKEK is how builds before raw-key support read the same VIBARR_MASTER_KEY value.
	legacyKEK *[32]byte
	// wrapped is the stored wrapped-data-key record once bindVaultKey has confirmed it.
	wrapped string
	keyPath string
	fromEnv bool
	// saltPath is set when the key is derived from a passphrase; saltCreated means the salt file
	// did not exist at this start.
	saltPath    string
	saltCreated bool
	// unsaved is true while a freshly generated key exists only in memory. It is written to
	// keyPath by bindVaultKey once the database is known to hold nothing sealed with another key.
	unsaved bool
}

func loadOrCreateVaultSalt(mainDBPath string) (salt []byte, created bool, err error) {
	saltPath := filepath.Join(filepath.Dir(mainDBPath), vaultSaltFilename)
	if raw, err := os.ReadFile(saltPath); err == nil {
		dec, derr := hex.DecodeString(strings.TrimSpace(string(raw)))
		if derr == nil && len(dec) == vaultSaltBytes {
			restrictKeyFile(saltPath)
			return dec, false, nil
		}
		return nil, false, fmt.Errorf("vault salt file %s is damaged; restore it from backup", saltPath)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, false, fmt.Errorf("read vault salt: %w", err)
	}
	salt = make([]byte, vaultSaltBytes)
	if _, err := rand.Read(salt); err != nil {
		return nil, false, fmt.Errorf("generate vault salt: %w", err)
	}
	created, err = createKeyFileExclusive(saltPath, []byte(hex.EncodeToString(salt)+"\n"))
	if err != nil {
		return nil, false, fmt.Errorf("write vault salt: %w", err)
	}
	if !created {
		raw, rerr := os.ReadFile(saltPath)
		if rerr != nil {
			return nil, false, fmt.Errorf("read existing vault salt: %w", rerr)
		}
		dec, derr := hex.DecodeString(strings.TrimSpace(string(raw)))
		if derr != nil || len(dec) != vaultSaltBytes {
			return nil, false, fmt.Errorf("vault salt file %s is damaged", saltPath)
		}
		return dec, false, nil
	}
	return salt, true, nil
}

// warnedLooseDirs keeps each loose-permission warning to once per path for the life of the process.
var warnedLooseDirs sync.Map

func warnLooseSecretsDir(dir string) {
	msg := looseSecretsDirWarning(dir)
	if msg == "" {
		return
	}
	if _, seen := warnedLooseDirs.LoadOrStore(dir, struct{}{}); !seen {
		slog.Warn(msg)
	}
}

// chmodKeyFile is a seam so tests can stand in for a key file owned by another account.
var chmodKeyFile = os.Chmod

// restrictKeyFile makes an existing key or salt file owner-only and says so when it cannot.
func restrictKeyFile(path string) {
	_ = chmodKeyFile(path, 0o600)
	msg := looseKeyFileWarning(path)
	if msg == "" {
		return
	}
	if _, seen := warnedLooseDirs.LoadOrStore(path, struct{}{}); !seen {
		slog.Warn(msg)
	}
}

func openSecretVault(mainDBPath string) (*SecretVault, error) {
	warnLooseSecretsDir(filepath.Dir(mainDBPath))
	var key [32]byte
	var legacyKey *[32]byte
	var keyPath string
	var saltPath string
	saltCreated := false
	fromEnv := false
	unsaved := false

	if envPass := strings.TrimSpace(os.Getenv(vaultPassphraseEnvVar)); envPass != "" {
		if len([]rune(envPass)) < 12 {
			return nil, fmt.Errorf("%s must be at least 12 characters", vaultPassphraseEnvVar)
		}
		salt, created, err := loadOrCreateVaultSalt(mainDBPath)
		if err != nil {
			return nil, err
		}
		saltPath, saltCreated = filepath.Join(filepath.Dir(mainDBPath), vaultSaltFilename), created
		derived := argon2.IDKey([]byte(envPass), salt, vaultArgonTime, vaultArgonMemory, vaultArgonThreads, 32)
		copy(key[:], derived)
		fromEnv = true
	} else if envRaw := strings.TrimSpace(os.Getenv(vaultKeyEnvVar)); envRaw != "" {
		legacy := sha256.Sum256([]byte(vaultLegacyKeyLabel + envRaw))
		if dec, ok := decodeRawVaultKey(envRaw); ok {
			key = dec
			legacyKey = &legacy
		} else {
			slog.Warn("VIBARR_MASTER_KEY is not a 32-byte hex/base64 key; prefer VIBARR_MASTER_PASSPHRASE (Argon2id) for passphrases or a 64-char random hex key")
			key = legacy
		}
		fromEnv = true
	} else {
		keyPath = filepath.Join(filepath.Dir(mainDBPath), vaultKeyFilename)
		raw, err := os.ReadFile(keyPath)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("read vault key: %w", err)
			}
			if _, rerr := rand.Read(key[:]); rerr != nil {
				return nil, fmt.Errorf("generate vault key: %w", rerr)
			}
			unsaved = true
		} else {
			trimmed := strings.TrimSpace(string(raw))
			decoded, derr := hex.DecodeString(trimmed)
			if derr == nil && len(decoded) == 32 {
				copy(key[:], decoded)
			} else if len(trimmed) >= 16 {
				key = sha256.Sum256([]byte(vaultLegacyKeyLabel + trimmed))
			} else {
				return nil, fmt.Errorf("vault key file %s is empty or damaged; restore it from a copy of the config folder (nothing was changed)", keyPath)
			}
			restrictKeyFile(keyPath)
		}
	}

	v, err := newSecretVaultFromKey(key)
	if err != nil {
		return nil, err
	}
	v.keyPath, v.fromEnv, v.unsaved, v.legacyKEK = keyPath, fromEnv, unsaved, legacyKey
	v.saltPath, v.saltCreated = saltPath, saltCreated
	return v, nil
}

// decodeRawVaultKey accepts a 32-byte key written as hex, padded base64 or unpadded base64url.
func decodeRawVaultKey(s string) ([32]byte, bool) {
	var key [32]byte
	for _, decode := range []func(string) ([]byte, error){
		hex.DecodeString, base64.StdEncoding.DecodeString, base64.RawURLEncoding.DecodeString,
	} {
		if dec, err := decode(s); err == nil && len(dec) == 32 {
			copy(key[:], dec)
			return key, true
		}
	}
	return key, false
}

// newSecretVaultFromKey returns a vault whose master key also seals the data directly, which is
// how every database was laid out before the data key was wrapped.
func newSecretVaultFromKey(key [32]byte) (*SecretVault, error) {
	return newSecretVaultFromKeys(key, key)
}

func newSecretVaultFromKeys(kek, dek [32]byte) (*SecretVault, error) {
	aead, err := newVaultAEAD(dek)
	if err != nil {
		return nil, err
	}
	return &SecretVault{aead: aead, dek: dek, kek: kek}, nil
}

func newVaultAEAD(key [32]byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// createKeyFileExclusive writes a new key file and never replaces an existing one: the content is
// fsynced to a temp file first and then hard-linked into place, which fails if path already exists.
// It reports created=false when another process got there first.
func createKeyFileExclusive(path string, data []byte) (created bool, err error) {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, vaultKeyFilename+".*.tmp")
	if err != nil {
		return false, err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	_ = f.Chmod(0o600)
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return false, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return false, err
	}
	if err := f.Close(); err != nil {
		return false, err
	}
	if err := os.Link(tmp, path); err != nil {
		if _, statErr := os.Lstat(path); statErr == nil {
			return false, nil
		}
		// Filesystems without hard links: fall back to a rename, the path was just seen to be free.
		if rerr := os.Rename(tmp, path); rerr != nil {
			return false, rerr
		}
	}
	_ = os.Chmod(path, 0o600)
	if err := syncDirHook(dir); err != nil {
		return false, err
	}
	return true, nil
}

// syncDirHook is a package-level seam for syncDir so tests can inject directory-sync failures.
var syncDirHook = syncDir

// syncDir flushes a directory entry to disk so renamed files survive power loss.
// Returns meaningful I/O errors while tolerating platforms/filesystems where directory fsync is unsupported.
// On Windows, directory handles cannot be fsynced via os.File.Sync; file-level Sync + atomic Replace/Rename is used.
func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	serr := d.Sync()
	cerr := d.Close()
	if serr != nil && !errors.Is(serr, syscall.EINVAL) && !errors.Is(serr, syscall.EBADF) && !errors.Is(serr, errors.ErrUnsupported) {
		return serr
	}
	return cerr
}

// parseVaultEnvelope recognizes any versioned vault ciphertext ("v1:...", "v2:...", up to "v99:...")
// carrying at least vaultMinPayloadLen base64url characters, so future cipher formats are never
// mistaken for plaintext or double-encrypted by an older build.
func parseVaultEnvelope(stored string) (ver int, payload string, ok bool) {
	if len(stored) < vaultMinSealedLen || stored[0] != 'v' {
		return 0, "", false
	}
	colon := -1
	if stored[2] == ':' {
		colon = 2
	} else if len(stored) >= vaultMinSealedLen+1 && stored[3] == ':' {
		colon = 3
	} else {
		return 0, "", false
	}
	if stored[1] < '1' || stored[1] > '9' {
		return 0, "", false
	}
	ver = int(stored[1] - '0')
	if colon == 3 {
		if stored[2] < '0' || stored[2] > '9' {
			return 0, "", false
		}
		ver = ver*10 + int(stored[2]-'0')
	}
	payload = stored[colon+1:]
	if len(payload) < vaultMinPayloadLen {
		return 0, "", false
	}
	for i := 0; i < len(payload); i++ {
		c := payload[i]
		if (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_' {
			return 0, "", false
		}
	}
	return ver, payload, true
}

// looksSealed reports whether stored has the shape of a versioned vault ciphertext ("v1:", "v2:", ...).
// A user secret that merely starts with "v1:" or "v2:" is not mistaken for ciphertext.
func looksSealed(stored string) bool {
	_, _, ok := parseVaultEnvelope(stored)
	return ok
}

// sqlNotSealed is a cheap SQL pre-filter for values in col that still need sealing; rows it returns
// are checked again with looksSealed. It leaves both v1: and future v2..v99: envelopes untouched.
func sqlNotSealed(col string) string {
	return fmt.Sprintf("NOT ((%[1]s GLOB 'v[1-9]:*' AND length(%[1]s) >= %[2]d) OR (%[1]s GLOB 'v[1-9][0-9]:*' AND length(%[1]s) >= %[3]d))",
		col, vaultMinSealedLen, vaultMinSealedLen+1)
}

func unsupportedVaultVersionErr(stored string) error {
	if ver, _, ok := parseVaultEnvelope(stored); ok && ver != 1 {
		return fmt.Errorf("%w (v%d, this build supports v1): install the newer Vibarr again; nothing was changed", ErrUnsupportedVaultVersion, ver)
	}
	return nil
}

// CheckSnapshotCompatibility verifies read-only that a staged SQLite snapshot uses a schema version
// and credential vault envelope version supported by this build.
func CheckSnapshotCompatibility(ctx context.Context, conn *sql.DB) error {
	if err := checkMainSchemaCompatible(ctx, conn); err != nil {
		return err
	}
	if check, err := readSchemaMeta(ctx, conn, vaultKeyCheckMetaKey); err == nil {
		if uerr := unsupportedVaultVersionErr(check); uerr != nil {
			return uerr
		}
	} else if !isMissingSchemaErr(err) {
		return fmt.Errorf("read snapshot vault key check: %w", err)
	}
	if wrapped, err := readSchemaMeta(ctx, conn, vaultWrappedDEKMetaKey); err == nil {
		if uerr := unsupportedWrapVersionErr(wrapped); uerr != nil {
			return uerr
		}
	} else if !isMissingSchemaErr(err) {
		return fmt.Errorf("read snapshot vault data key: %w", err)
	}
	for _, c := range vaultColumns {
		rows, err := conn.QueryContext(ctx, "SELECT "+c.col+" FROM "+c.table+" WHERE "+c.col+" GLOB 'v[2-9]:*' OR "+c.col+" GLOB 'v[1-9][0-9]:*'")
		if err != nil {
			if isMissingSchemaErr(err) {
				continue
			}
			return err
		}
		for rows.Next() {
			var val string
			if err := rows.Scan(&val); err != nil {
				_ = rows.Close()
				return err
			}
			if uerr := unsupportedVaultVersionErr(val); uerr != nil {
				_ = rows.Close()
				return uerr
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()
	}
	for _, ss := range vaultSettings {
		var raw string
		err := conn.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = ? AND key = ?", ss.ns, ss.key).Scan(&raw)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) || isMissingSchemaErr(err) {
				continue
			}
			return err
		}
		if val, err := ss.secret(raw); err == nil {
			if uerr := unsupportedVaultVersionErr(val); uerr != nil {
				return uerr
			}
		}
	}
	return nil
}

// IsEncryptedSecret reports whether stored carries a versioned vault envelope (v1:, v2:, ...).
func IsEncryptedSecret(stored string) bool {
	return looksSealed(stored)
}

// Encrypt seals plaintext with AES-256-GCM using a fresh 96-bit CSPRNG nonce and column-scoped AAD.
// Empty strings stay empty, and already-sealed values (including future versions) are returned unchanged.
func (v *SecretVault) Encrypt(aad, plaintext string) string {
	if v == nil || plaintext == "" || looksSealed(plaintext) {
		return plaintext
	}
	nonce := make([]byte, v.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		panic(fmt.Sprintf("vibarr vault: crypto/rand failed: %v", err))
	}
	sealed := v.aead.Seal(nonce, nonce, []byte(plaintext), []byte(aad))
	return vaultPrefix + base64.RawURLEncoding.EncodeToString(sealed)
}

// Decrypt opens an AES-256-GCM sealed value bound to aad.
// Plaintext values are returned as-is for transparent upgrades; newer vault versions return ErrUnsupportedVaultVersion.
func (v *SecretVault) Decrypt(aad, stored string) (string, error) {
	ver, payload, ok := parseVaultEnvelope(stored)
	if !ok {
		return stored, nil
	}
	if ver != 1 {
		return "", fmt.Errorf("%w (v%d, this build supports v1): install the newer Vibarr again; nothing was changed", ErrUnsupportedVaultVersion, ver)
	}
	if v == nil {
		return "", errors.New("credential vault unavailable")
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return "", fmt.Errorf("invalid vault ciphertext encoding: %w", err)
	}
	ns := v.aead.NonceSize()
	if len(raw) < ns+v.aead.Overhead() {
		return "", errors.New("truncated vault ciphertext")
	}
	plain, err := v.aead.Open(nil, raw[:ns], raw[ns:], []byte(aad))
	if err != nil {
		return "", fmt.Errorf("vault authentication failed for %s: %w", aad, err)
	}
	return string(plain), nil
}

// EncryptSecret encrypts a secret for storage under the given column/table AAD.
func (m *Manager) EncryptSecret(aad, plaintext string) string {
	if m == nil || m.vault == nil {
		return plaintext
	}
	return m.vault.Encrypt(aad, plaintext)
}

// DecryptSecret decrypts a stored secret bound to the given column/table AAD.
func (m *Manager) DecryptSecret(aad, stored string) (string, error) {
	if m == nil || m.vault == nil {
		return stored, nil
	}
	return m.vault.Decrypt(aad, stored)
}

// unreadableLogged remembers which secret kinds already produced a warning, so a hot path
// that keeps hitting the same unreadable value does not flood the log.
var unreadableLogged sync.Map

// MustDecryptSecret decrypts a stored secret and returns "" if decryption fails
// (never returning raw "v1:..." ciphertext to callers as a password/key). The first
// failure per secret kind is logged so the owner can see why a credential stopped working.
func (m *Manager) MustDecryptSecret(aad, stored string) string {
	plain, err := m.DecryptSecret(aad, stored)
	if err != nil {
		if _, seen := unreadableLogged.LoadOrStore(aad, struct{}{}); !seen {
			slog.Warn("a saved credential cannot be decrypted with the current vault key and is treated as not set; enter it again in Settings",
				"secret", aad)
		}
		return ""
	}
	return plain
}

// VaultKeyPath returns the on-disk key path (empty if VIBARR_MASTER_KEY env var is used).
func (m *Manager) VaultKeyPath() string {
	if m == nil || m.vault == nil {
		return ""
	}
	return m.vault.keyPath
}

// ExportVaultKeyForBackup returns the base64url-encoded 32-byte data key that seals the saved
// credentials, for embedding inside an Argon2id + AES-256-GCM passphrase-encrypted .vbrbak archive
// so cross-machine restores can re-seal secrets under the destination server's key. The master
// key never leaves the server. Never expose over HTTP.
func (m *Manager) ExportVaultKeyForBackup() string {
	if m == nil || m.vault == nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(m.vault.dek[:])
}

func vaultKeyLossAccepted() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(vaultAcceptKeyLossEnvVar))) {
	case "1", "true", "yes":
		return true
	}
	return false
}

// mismatchError explains, in terms the owner can act on, why startup stopped.
func (v *SecretVault) mismatchError() error {
	var what string
	fix := "Put the original key back and start again"
	switch {
	case v.saltPath != "" && v.saltCreated:
		what = "the vault salt file " + v.saltPath + " is missing, and " + vaultPassphraseEnvVar +
			" cannot give the key this database's saved credentials were encrypted with without it (a new salt was NOT kept)"
		fix = "Put the original " + vaultSaltFilename + " file back next to the database and start again"
		keyFile := filepath.Join(filepath.Dir(v.saltPath), vaultKeyFilename)
		if _, err := os.Stat(keyFile); err == nil {
			fix += "; if this installation was started without a passphrase before, remove " + vaultPassphraseEnvVar +
				" so the key file " + keyFile + " is used again"
		}
	case v.saltPath != "":
		what = vaultPassphraseEnvVar + " together with the salt file " + v.saltPath +
			" does not give the key this database's saved credentials were encrypted with"
		fix = "Use the original passphrase and the original " + vaultSaltFilename + " file and start again"
	case v.fromEnv:
		what = "the " + vaultKeyEnvVar + " environment variable is not the key this database's saved credentials were encrypted with"
	case v.unsaved:
		what = "the vault key file " + v.keyPath + " is missing, and this database holds credentials encrypted with it (a new key was NOT created)"
	default:
		what = "the vault key file " + v.keyPath + " is not the key this database's saved credentials were encrypted with"
	}
	return fmt.Errorf("%w: %s. Nothing was changed. %s. "+
		"If the key is gone for good, start once with %s=1: saved passwords, API keys and IPTV links must then be entered again "+
		"(or restored from a .vbrbak export, which carries its own key), and two-factor sign-in is switched off for accounts whose 2FA secret can no longer be read",
		ErrVaultKeyMismatch, what, fix, vaultAcceptKeyLossEnvVar)
}

// dropNewSalt removes a salt file created at this start, so a refused start leaves the folder as
// it was and the original salt file can be put back in its place.
func (v *SecretVault) dropNewSalt() {
	if v.saltCreated && v.saltPath != "" {
		_ = os.Remove(v.saltPath)
	}
}

func readSchemaMeta(ctx context.Context, conn *sql.DB, key string) (string, error) {
	var val string
	err := conn.QueryRowContext(ctx, "SELECT value FROM schema_meta WHERE key = ?", key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return val, err
}

const upsertSchemaMeta = "INSERT INTO schema_meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value"

// sampleSealedSecrets tries v on a few sealed values from every secret column.
func (m *Manager) sampleSealedSecrets(ctx context.Context, v *SecretVault) (readable, unreadable int) {
	try := func(aad, stored string) {
		if !looksSealed(stored) {
			return
		}
		if _, err := v.Decrypt(aad, stored); err != nil {
			unreadable++
		} else {
			readable++
		}
	}
	for _, c := range vaultColumns {
		rows, err := m.Main.QueryContext(ctx, "SELECT "+c.col+" FROM "+c.table+" WHERE "+c.col+" GLOB 'v[1-9]:*' OR "+c.col+" GLOB 'v[1-9][0-9]:*' LIMIT 8")
		if err != nil {
			continue
		}
		for rows.Next() {
			var val string
			if rows.Scan(&val) == nil {
				try(c.aad, val)
			}
		}
		_ = rows.Close()
	}
	for _, ss := range vaultSettings {
		var raw string
		if m.Main.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = ? AND key = ?", ss.ns, ss.key).Scan(&raw) != nil {
			continue
		}
		if val, err := ss.secret(raw); err == nil {
			try(ss.aad, val)
		}
	}
	return readable, unreadable
}

// saveNewVaultKey writes the in-memory key to the key file. If another process created the file
// in the meantime, that key is adopted instead so both end up sealing with the same key.
func (m *Manager) saveNewVaultKey() error {
	v := m.vault
	created, err := createKeyFileExclusive(v.keyPath, []byte(hex.EncodeToString(v.kek[:])+"\n"))
	if err != nil {
		return fmt.Errorf("write vault key: %w", err)
	}
	if created {
		v.unsaved = false
		return nil
	}
	existing, err := openSecretVault(m.mainPath)
	if err != nil {
		return err
	}
	if existing.unsaved || existing.fromEnv {
		return errors.New("vault key file changed while starting; start again")
	}
	m.vault = existing
	return nil
}

// acceptVaultKeyLoss carries out the operator's explicit decision to continue without the old
// key. Unreadable credentials stay in the database untouched (they read as "not set" until they
// are entered again), and 2FA is switched off for accounts whose TOTP secret cannot be read so
// the owner is not locked out of their own instance.
func (m *Manager) acceptVaultKeyLoss(ctx context.Context) error {
	slog.Warn("starting with a vault key that cannot read the saved credentials because "+vaultAcceptKeyLossEnvVar+
		" is set: saved passwords, API keys and IPTV links must be entered again; remove the variable after this start",
		"key_file", m.vault.keyPath)
	return m.WriteMain(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, "SELECT id, username, totp_secret FROM users WHERE totp_enabled != 0 AND totp_secret IS NOT NULL")
		if err != nil {
			return err
		}
		type lockedUser struct {
			id   int64
			name string
		}
		var locked []lockedUser
		for rows.Next() {
			var u lockedUser
			var secret string
			if err := rows.Scan(&u.id, &u.name, &secret); err != nil {
				_ = rows.Close()
				return err
			}
			if _, derr := m.vault.Decrypt("users.totp_secret", secret); derr != nil {
				locked = append(locked, u)
			}
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, u := range locked {
			if _, err := tx.ExecContext(ctx, "UPDATE users SET totp_enabled = 0 WHERE id = ?", u.id); err != nil {
				return err
			}
			slog.Warn("two-factor sign-in switched off because its secret cannot be read; set it up again after signing in", "username", u.name)
		}
		return nil
	})
}

// encryptPlaintextSecrets seals every secret in tx that is not sealed yet and returns how many
// values it changed.
func encryptPlaintextSecrets(ctx context.Context, tx *sql.Tx, v *SecretVault) (int, error) {
	changed := 0
	for _, c := range vaultColumns {
		rows, err := tx.QueryContext(ctx, "SELECT id, "+c.col+" FROM "+c.table+" WHERE "+c.col+" IS NOT NULL AND "+c.col+" != '' AND "+sqlNotSealed(c.col))
		if err != nil {
			if isMissingSchemaErr(err) {
				continue
			}
			return changed, err
		}
		type rowVal struct {
			id  int64
			val string
		}
		var todo []rowVal
		for rows.Next() {
			var rv rowVal
			if err := rows.Scan(&rv.id, &rv.val); err != nil {
				_ = rows.Close()
				return changed, err
			}
			if rv.val != "" && !looksSealed(rv.val) {
				todo = append(todo, rv)
			}
		}
		if err := rows.Close(); err != nil {
			return changed, err
		}
		if len(todo) == 0 {
			continue
		}
		stmt, err := tx.PrepareContext(ctx, "UPDATE "+c.table+" SET "+c.col+" = ? WHERE id = ?")
		if err != nil {
			return changed, err
		}
		for _, rv := range todo {
			if _, err := stmt.ExecContext(ctx, v.Encrypt(c.aad, rv.val), rv.id); err != nil {
				_ = stmt.Close()
				return changed, err
			}
			changed++
		}
		_ = stmt.Close()
	}

	for _, ss := range vaultSettings {
		var raw string
		err := tx.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = ? AND key = ?", ss.ns, ss.key).Scan(&raw)
		if err != nil || raw == "" {
			continue
		}
		val, err := ss.secret(raw)
		if err != nil || val == "" || looksSealed(val) {
			continue
		}
		encJSON, err := ss.withSecret(raw, v.Encrypt(ss.aad, val))
		if err != nil {
			return changed, err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE settings SET value_json = ? WHERE namespace = ? AND key = ?", encJSON, ss.ns, ss.key); err != nil {
			return changed, err
		}
		changed++
	}
	return changed, nil
}

// isMissingSchemaErr reports whether a query failed only because an older database or backup
// does not have that table or column yet.
func isMissingSchemaErr(err error) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "no such table") || strings.Contains(low, "no such column")
}

// migrateSecretsAtRest idempotently encrypts any pre-existing plaintext secrets across all tables
// on startup, in one transaction, then removes the plaintext copies SQLite leaves behind.
func (m *Manager) migrateSecretsAtRest(ctx context.Context) error {
	if m == nil || m.vault == nil || m.Main == nil {
		return nil
	}
	changed := 0
	if err := m.WriteMain(ctx, func(tx *sql.Tx) error {
		n, err := encryptPlaintextSecrets(ctx, tx, m.vault)
		changed = n
		return err
	}); err != nil {
		return err
	}
	m.scrubPlaintextRemnants(ctx, changed > 0)
	return nil
}

// scrubPlaintextRemnants rewrites the main database file once after secrets were encrypted in
// place. An UPDATE leaves the old plaintext in the page's free space and in the write-ahead log;
// VACUUM plus a truncating checkpoint drops both. Failure is not fatal (for example a full disk):
// the marker stays unset and the scrub is tried again on the next start.
func (m *Manager) scrubPlaintextRemnants(ctx context.Context, force bool) {
	if !force {
		if done, err := readSchemaMeta(ctx, m.Main, vaultScrubMetaKey); err != nil || done != "" {
			return
		}
	}
	m.mainMu.Lock()
	defer m.mainMu.Unlock()
	// A database that never held a sealed value was never migrated, so there is nothing to scrub.
	if readable, unreadable := m.sampleSealedSecrets(ctx, m.vault); force || readable+unreadable > 0 {
		slog.Info("rewriting the database file once to drop old plaintext copies of saved credentials; this can take a while on a large database")
		for _, q := range []string{"PRAGMA wal_checkpoint(TRUNCATE)", "VACUUM", "PRAGMA wal_checkpoint(TRUNCATE)"} {
			if _, err := m.Main.ExecContext(ctx, q); err != nil {
				slog.Warn("could not remove leftover plaintext copies of saved credentials from the database file; will retry on next start",
					"step", q, "error", err)
				return
			}
		}
		m.rewrittenThisOpen = true
	}
	if _, err := m.Main.ExecContext(ctx, upsertSchemaMeta, vaultScrubMetaKey, "1"); err != nil {
		slog.Warn("could not record credential scrub", "error", err)
	}
}

// RekeySnapshotSecrets prepares a staged SQLite snapshot (a decrypted .vbrbak payload) for restore
// on this host before the live database is touched: secrets sealed with the backup's source key
// are re-sealed with this host's vault key, plaintext secrets from pre-vault backups are sealed,
// and the key check is rewritten. It runs in one transaction on the snapshot file. A snapshot whose
// sealed values can be read with neither key is rejected with ErrVaultKeyMismatch, so a restore
// either yields readable credentials or changes nothing. If only some values are unreadable (the
// source already carried orphaned credentials) their count is returned and they are left as they are.
func (m *Manager) RekeySnapshotSecrets(ctx context.Context, snapshotPath, sourceKeyB64 string) (unreadable int, err error) {
	if m == nil || m.vault == nil {
		return 0, nil
	}
	local := m.vault
	var source *SecretVault
	if trimmed := strings.TrimSpace(sourceKeyB64); trimmed != "" {
		raw, err := base64.RawURLEncoding.DecodeString(trimmed)
		if err != nil || len(raw) != 32 {
			return 0, errors.New("invalid backup vault key")
		}
		var srcKey [32]byte
		copy(srcKey[:], raw)
		if srcKey != local.dek {
			sv, err := newSecretVaultFromKey(srcKey)
			if err != nil {
				return 0, err
			}
			source = sv
		}
	}

	conn, err := sql.Open("sqlite", SQLiteFileURI(snapshotPath, false)+"?_pragma=busy_timeout(5000)&_pragma=trusted_schema(0)&_txlock=immediate")
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	if _, err := conn.ExecContext(ctx, "PRAGMA journal_mode = DELETE"); err != nil {
		return 0, err
	}

	// reseal returns the value to store, ok=false when it is sealed with a key we do not have, or a
	// fatal error when it uses a newer vault envelope format that this build cannot decrypt.
	reseal := func(aad, stored string) (out string, changed, ok bool, fatal error) {
		if uerr := unsupportedVaultVersionErr(stored); uerr != nil {
			return "", false, false, uerr
		}
		if !looksSealed(stored) {
			return stored, false, true, nil
		}
		if _, err := local.Decrypt(aad, stored); err == nil {
			return stored, false, true, nil
		}
		if source == nil {
			return "", false, false, nil
		}
		plain, err := source.Decrypt(aad, stored)
		if err != nil {
			return "", false, false, nil
		}
		return local.Encrypt(aad, plain), true, true, nil
	}

	sealedPlaintext, readable := 0, 0
	err = runTx(ctx, conn, func(tx *sql.Tx) error {
		unreadable, readable = 0, 0
		var check, wrapped string
		if qerr := tx.QueryRowContext(ctx, "SELECT value FROM schema_meta WHERE key = ?", vaultKeyCheckMetaKey).Scan(&check); qerr == nil {
			if uerr := unsupportedVaultVersionErr(check); uerr != nil {
				return uerr
			}
		} else if !errors.Is(qerr, sql.ErrNoRows) && !isMissingSchemaErr(qerr) {
			return qerr
		}
		if qerr := tx.QueryRowContext(ctx, "SELECT value FROM schema_meta WHERE key = ?", vaultWrappedDEKMetaKey).Scan(&wrapped); qerr == nil {
			if uerr := unsupportedWrapVersionErr(wrapped); uerr != nil {
				return uerr
			}
		} else if !errors.Is(qerr, sql.ErrNoRows) && !isMissingSchemaErr(qerr) {
			return qerr
		}
		for _, c := range vaultColumns {
			rows, err := tx.QueryContext(ctx, "SELECT id, "+c.col+" FROM "+c.table+" WHERE "+c.col+" GLOB 'v[1-9]:*' OR "+c.col+" GLOB 'v[1-9][0-9]:*'")
			if err != nil {
				if isMissingSchemaErr(err) {
					continue
				}
				return err
			}
			type rowVal struct {
				id  int64
				val string
			}
			var todo []rowVal
			for rows.Next() {
				var id int64
				var val string
				if err := rows.Scan(&id, &val); err != nil {
					_ = rows.Close()
					return err
				}
				out, changed, ok, fatal := reseal(c.aad, val)
				if fatal != nil {
					_ = rows.Close()
					return fatal
				}
				switch {
				case !ok:
					unreadable++
				case changed:
					readable++
					todo = append(todo, rowVal{id, out})
				case looksSealed(val):
					readable++
				}
			}
			if err := rows.Close(); err != nil {
				return err
			}
			if len(todo) == 0 {
				continue
			}
			stmt, err := tx.PrepareContext(ctx, "UPDATE "+c.table+" SET "+c.col+" = ? WHERE id = ?")
			if err != nil {
				return err
			}
			for _, rv := range todo {
				if _, err := stmt.ExecContext(ctx, rv.val, rv.id); err != nil {
					_ = stmt.Close()
					return err
				}
			}
			_ = stmt.Close()
		}
		for _, ss := range vaultSettings {
			var raw string
			if tx.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = ? AND key = ?", ss.ns, ss.key).Scan(&raw) != nil {
				continue
			}
			val, err := ss.secret(raw)
			if err != nil {
				continue
			}
			out, changed, ok, fatal := reseal(ss.aad, val)
			if fatal != nil {
				return fatal
			}
			if !ok {
				unreadable++
				continue
			}
			if looksSealed(val) {
				readable++
			}
			if changed {
				encJSON, err := ss.withSecret(raw, out)
				if err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, "UPDATE settings SET value_json = ? WHERE namespace = ? AND key = ?", encJSON, ss.ns, ss.key); err != nil {
					return err
				}
			}
		}
		if unreadable > 0 && readable == 0 {
			return fmt.Errorf("%w: the %d saved credentials in this backup are encrypted with a key that is neither in the backup nor on this server; the restore was not started",
				ErrVaultKeyMismatch, unreadable)
		}
		n, err := encryptPlaintextSecrets(ctx, tx, local)
		if err != nil {
			return err
		}
		sealedPlaintext = n
		if _, err := tx.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS schema_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)"); err != nil {
			return err
		}
		// The snapshot's own wrapped data key belongs to the source server's master key.
		if local.wrapped != "" {
			if err := storeWrappedDEK(ctx, tx, local.wrapped, vaultKeyID(local.dek)); err != nil {
				return err
			}
		} else if _, err := tx.ExecContext(ctx, "DELETE FROM schema_meta WHERE key IN (?, ?)", vaultWrappedDEKMetaKey, vaultActiveKeyIDMetaKey); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, upsertSchemaMeta, vaultKeyCheckMetaKey, local.Encrypt(vaultKeyCheckAAD, vaultKeyCheckPlain))
		return err
	})
	if err != nil {
		return unreadable, err
	}
	if sealedPlaintext > 0 {
		// Drop the plaintext the UPDATEs left in page free space so it is not copied into the live database.
		if _, err := conn.ExecContext(ctx, "VACUUM"); err != nil {
			return unreadable, fmt.Errorf("compact re-keyed snapshot: %w", err)
		}
	}
	return unreadable, nil
}

// VerifySnapshotVaultReadable performs a read-only dry-run check of whether every sealed credential
// in snapshotPath can be decrypted with sourceKeyB64 (used during VerifyArchive).
func VerifySnapshotVaultReadable(ctx context.Context, snapshotPath, sourceKeyB64 string) (unreadable int, err error) {
	trimmed := strings.TrimSpace(sourceKeyB64)
	if trimmed == "" {
		return 0, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(trimmed)
	if err != nil || len(raw) != 32 {
		return 0, fmt.Errorf("%w: backup manifest vault key is malformed", ErrVaultKeyMismatch)
	}
	var srcKey [32]byte
	copy(srcKey[:], raw)
	source, err := newSecretVaultFromKey(srcKey)
	if err != nil {
		return 0, err
	}
	conn, err := sql.Open("sqlite", SQLiteFileURI(snapshotPath, true)+"&_pragma=trusted_schema(0)")
	if err != nil {
		return 0, fmt.Errorf("open snapshot for vault check: %w", err)
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)

	var check string
	if qerr := conn.QueryRowContext(ctx, "SELECT value FROM schema_meta WHERE key = ?", vaultKeyCheckMetaKey).Scan(&check); qerr == nil {
		if uerr := unsupportedVaultVersionErr(check); uerr != nil {
			return 0, uerr
		}
		if looksSealed(check) {
			if _, derr := source.Decrypt(vaultKeyCheckAAD, check); derr != nil {
				return 0, fmt.Errorf("%w: backup vault key does not match snapshot key check", ErrVaultKeyMismatch)
			}
		}
	}
	readable := 0
	for _, c := range vaultColumns {
		rows, err := conn.QueryContext(ctx, "SELECT "+c.col+" FROM "+c.table+" WHERE "+c.col+" GLOB 'v[1-9]:*' OR "+c.col+" GLOB 'v[1-9][0-9]:*'")
		if err != nil {
			if isMissingSchemaErr(err) {
				continue
			}
			return unreadable, err
		}
		for rows.Next() {
			var val string
			if err := rows.Scan(&val); err != nil {
				_ = rows.Close()
				return unreadable, err
			}
			if uerr := unsupportedVaultVersionErr(val); uerr != nil {
				_ = rows.Close()
				return unreadable, uerr
			}
			if looksSealed(val) {
				if _, derr := source.Decrypt(c.aad, val); derr != nil {
					unreadable++
				} else {
					readable++
				}
			}
		}
		_ = rows.Close()
	}
	for _, ss := range vaultSettings {
		var rawJSON string
		if conn.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = ? AND key = ?", ss.ns, ss.key).Scan(&rawJSON) != nil {
			continue
		}
		val, err := ss.secret(rawJSON)
		if err != nil {
			continue
		}
		if uerr := unsupportedVaultVersionErr(val); uerr != nil {
			return unreadable, uerr
		}
		if looksSealed(val) {
			if _, derr := source.Decrypt(ss.aad, val); derr != nil {
				unreadable++
			} else {
				readable++
			}
		}
	}
	if unreadable > 0 && readable == 0 {
		return unreadable, fmt.Errorf("%w: %d saved credentials in archive cannot be decrypted with manifest vault key", ErrVaultKeyMismatch, unreadable)
	}
	return unreadable, nil
}

// PrepareStagedRestoreSnapshot runs schema migrations, user_version stamping, and session/invite
// revocation on a staged SQLite snapshot BEFORE it replaces the live Main database.
func PrepareStagedRestoreSnapshot(ctx context.Context, snapshotPath string) error {
	conn, err := sql.Open("sqlite", SQLiteFileURI(snapshotPath, false)+"?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=trusted_schema(0)&_txlock=immediate")
	if err != nil {
		return fmt.Errorf("open staged snapshot: %w", err)
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)

	// Refuse snapshots written by a newer Vibarr build BEFORE running any migration, stamping, or revocation.
	if err := checkMainSchemaCompatible(ctx, conn); err != nil {
		return err
	}

	if err := runWithFKPaused(ctx, conn, func(tx *sql.Tx) error {
		if err := applyMainSchema(ctx, tx, mainSchema); err != nil {
			return fmt.Errorf("migrate staged snapshot: %w", err)
		}
		return stampMainSchemaVersion(ctx, tx)
	}); err != nil {
		return err
	}
	revTx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin staged credential revocation: %w", err)
	}
	if err := revokeRestoredCredentials(ctx, revTx); err != nil {
		_ = revTx.Rollback()
		return err
	}
	if err := revTx.Commit(); err != nil {
		return fmt.Errorf("commit staged credential revocation: %w", err)
	}
	// Fold every WAL frame back into the standalone staged file and verify DELETE journal mode
	// before publication so the renamed file is completely self-contained without sidecars.
	var busy, logFrames, checkpointed int
	if err := conn.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logFrames, &checkpointed); err != nil {
		return fmt.Errorf("checkpoint staged snapshot: %w", err)
	}
	if busy != 0 {
		return fmt.Errorf("checkpoint staged snapshot busy (busy=%d log=%d checkpointed=%d)", busy, logFrames, checkpointed)
	}
	var jmode string
	if err := conn.QueryRowContext(ctx, "PRAGMA journal_mode=DELETE").Scan(&jmode); err != nil {
		return fmt.Errorf("set staged snapshot journal_mode=DELETE: %w", err)
	}
	if !strings.EqualFold(strings.TrimSpace(jmode), "delete") {
		return fmt.Errorf("staged snapshot journal_mode = %q, want delete", jmode)
	}
	if err := conn.Close(); err != nil {
		return fmt.Errorf("close staged snapshot: %w", err)
	}
	for _, sfx := range []string{"-wal", "-shm", "-journal"} {
		if err := os.Remove(snapshotPath + sfx); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove staged sidecar %s: %w", sfx, err)
		}
	}
	return nil
}

// checkMainSchemaCompatible is the single fail-closed compatibility barrier shared by startup,
// automatic boot recovery, and staged restore. It rejects databases stamped with a higher
// user_version or recording higher-numbered schema_migrations ledger entries than this build
// supports unless schema_compat.min_reader declares compatibility.
func checkMainSchemaCompatible(ctx context.Context, conn *sql.DB) error {
	stored, err := readUserVersion(ctx, conn)
	if err != nil {
		return err
	}
	if stored > MainSchemaVersion {
		return newerDatabaseError(stored)
	}
	return checkDBLedgerCompatible(ctx, conn, "main")
}

func checkDBLedgerCompatible(ctx context.Context, conn *sql.DB, dbKind string) error {
	var ledgerTbl string
	err := conn.QueryRowContext(ctx, "SELECT name FROM sqlite_master WHERE type='table' AND name='schema_migrations'").Scan(&ledgerTbl)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return fmt.Errorf("check schema_migrations table: %w", err)
	}
	migs, err := loadEmbeddedMigrations(dbKind)
	if err != nil {
		return fmt.Errorf("load embedded %s migrations: %w", dbKind, err)
	}
	if len(migs) == 0 {
		return nil
	}
	maxKnown := migs[len(migs)-1].Version
	var maxApplied int
	if err := conn.QueryRowContext(ctx, "SELECT COALESCE(MAX(version), 0) FROM schema_migrations").Scan(&maxApplied); err != nil {
		return fmt.Errorf("read max applied schema migration: %w", err)
	}
	if maxApplied > maxKnown {
		readable, rerr := newerLedgerReadable(ctx, conn, maxApplied, maxKnown)
		if rerr != nil {
			return fmt.Errorf("read %s schema_compat min_reader: %w", dbKind, rerr)
		}
		if !readable {
			if dbKind == "main" {
				return newerMainMigrationError(maxApplied, maxKnown)
			}
			return fmt.Errorf("%s database has newer migration %04d (this build supports up to %04d): %w",
				dbKind, maxApplied, maxKnown, ErrDatabaseNewer)
		}
	}
	return nil
}

// revokeRestoredCredentials clears sessions, API keys, invites, watch device tokens, pairing codes,
// unused exchange passes, inbound peer credentials, and the household enrolment key after a restore or boot recovery
// so credentials revoked after the snapshot was taken cannot be resurrected.
func revokeRestoredCredentials(ctx context.Context, tx *sql.Tx) error {
	now := time.Now().UTC().Format(time.RFC3339)
	stmts := []struct {
		name string
		sql  string
		args []any
	}{
		{"sessions", "DELETE FROM sessions", nil},
		{"api_keys", "DELETE FROM api_keys", nil},
		{"invites", "UPDATE user_invites SET revoked = 1 WHERE revoked = 0", nil},
		{"watch_devices", "UPDATE watch_devices SET revoked_at = ? WHERE revoked_at = ''", []any{now}},
		{"watch_pair_codes", "DELETE FROM watch_pair_codes", nil},
		{"exchange_passes", "UPDATE exchange_passes SET revoked_at = ? WHERE used_at = '' AND revoked_at = ''", []any{now}},
		{"exchange_peers", "UPDATE exchange_peers SET inbound_token_hash = '', pending_mutual_token = '', mutual_status = CASE WHEN mutual_status = 'offered' THEN 'none' ELSE mutual_status END", nil},
		{"cast_tokens", "DELETE FROM settings WHERE namespace = 'security' AND key = 'cast_token_hmac_key'", nil},
		{"household_enrolment", "DELETE FROM settings WHERE namespace = 'auth' AND key = 'household_secret'", nil},
		{"iptv_export_tokens", "UPDATE iptv_export_tokens SET revoked_at = ? WHERE revoked_at = ''", []any{now}},
	}
	for _, st := range stmts {
		if _, err := tx.ExecContext(ctx, st.sql, st.args...); err != nil {
			return fmt.Errorf("revoke restored %s: %w", st.name, err)
		}
	}
	return nil
}
