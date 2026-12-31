package backup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/diagnostics"
)

const (
	mirrorNamespace        = "backup"
	mirrorConfigKey        = "mirror_config"
	mirrorPassphraseKey    = "mirror_passphrase"
	mirrorPassphraseAAD    = "backup.mirror_passphrase"
	mirrorStatusKey        = "mirror_status"
	DefaultMirrorKeepLast  = 7
	MaxMirrorKeepLast      = 100
	defaultMirrorProbeWait = 5 * time.Second
	minMirrorFreeBytes     = 32 << 20 // 32 MiB floor before writing a new mirror archive
)

var (
	ErrMirrorDisabled      = errors.New("encrypted backup mirror is disabled")
	ErrMirrorInProgress    = errors.New("an encrypted backup mirror sync is already running")
	ErrMirrorTargetInvalid = errors.New("invalid backup mirror target folder")
	ErrMirrorTargetOverlap = errors.New("backup mirror target cannot overlap the config or local backups folder")
	ErrMirrorMountTimeout  = errors.New("backup mirror target timed out while checking mount writability")
)

var (
	mirrorArchiveRe = regexp.MustCompile(`^vibarr_mirror_[0-9]{8}_[0-9]{6}_[0-9a-f]{8}\.vbrbak$`)
	mirrorPartialRe = regexp.MustCompile(`^vibarr_mirror_[0-9]{8}_[0-9]{6}_[0-9a-f]{8}\.vbrbak\.partial$`)
	mirrorRunMu     sync.Mutex
)

// MirrorConfig describes the off-disk encrypted backup mirror configuration.
// Passphrase is accepted on write/sync inputs and is never returned when loading settings.
type MirrorConfig struct {
	Enabled         bool          `json:"enabled"`
	TargetDir       string        `json:"target_dir"`
	KeepLast        int           `json:"keep_last"`
	Passphrase      string        `json:"passphrase,omitempty"`
	ClearPassphrase bool          `json:"clear_passphrase,omitempty"`
	HasPassphrase   bool          `json:"has_passphrase"`
	KDF             *KDFParams    `json:"-"`
	ProbeTimeout    time.Duration `json:"-"`
}

type storedMirrorConfig struct {
	Enabled   bool   `json:"enabled"`
	TargetDir string `json:"target_dir"`
	KeepLast  int    `json:"keep_last"`
}

// MirrorStatus tracks the outcome of the most recent mirror sync for UI and Doctor reporting.
type MirrorStatus struct {
	LastSyncAt    string `json:"last_sync_at,omitempty"`
	LastFilename  string `json:"last_filename,omitempty"`
	LastSizeBytes int64  `json:"last_size_bytes,omitempty"`
	LastError     string `json:"last_error,omitempty"`
	MirroredFiles int    `json:"mirrored_files,omitempty"`
}

// MirrorSyncResult is returned after a completed encrypted mirror sync.
type MirrorSyncResult struct {
	Filename      string   `json:"filename"`
	Path          string   `json:"path"`
	SizeBytes     int64    `json:"size_bytes"`
	CreatedAt     string   `json:"created_at"`
	Pruned        int      `json:"pruned"`
	MirroredFiles int      `json:"mirrored_files"`
	Manifest      Manifest `json:"manifest"`
}

func clampMirrorKeepLast(n int) int {
	if n <= 0 {
		return DefaultMirrorKeepLast
	}
	if n > MaxMirrorKeepLast {
		return MaxMirrorKeepLast
	}
	return n
}

// LoadMirrorConfig reads the saved mirror settings without exposing the vault-encrypted passphrase.
func LoadMirrorConfig(ctx context.Context, dbm *db.Manager) MirrorConfig {
	out := MirrorConfig{KeepLast: DefaultMirrorKeepLast}
	if dbm == nil || dbm.Main == nil {
		return out
	}
	var raw string
	if dbm.ReadMain().QueryRowContext(ctx,
		"SELECT value_json FROM settings WHERE namespace = ? AND key = ?",
		mirrorNamespace, mirrorConfigKey,
	).Scan(&raw) == nil && raw != "" {
		var st storedMirrorConfig
		if json.Unmarshal([]byte(raw), &st) == nil {
			out.Enabled = st.Enabled
			out.TargetDir = strings.TrimSpace(st.TargetDir)
			out.KeepLast = clampMirrorKeepLast(st.KeepLast)
		}
	}
	out.HasPassphrase = loadSavedMirrorPassphrase(ctx, dbm) != ""
	return out
}

func loadSavedMirrorPassphrase(ctx context.Context, dbm *db.Manager) string {
	if dbm == nil || dbm.Main == nil {
		return ""
	}
	var raw string
	if err := dbm.ReadMain().QueryRowContext(ctx,
		"SELECT value_json FROM settings WHERE namespace = ? AND key = ?",
		mirrorNamespace, mirrorPassphraseKey,
	).Scan(&raw); err != nil || raw == "" {
		return ""
	}
	var stored string
	if json.Unmarshal([]byte(raw), &stored) != nil || stored == "" {
		return ""
	}
	return dbm.MustDecryptSecret(mirrorPassphraseAAD, stored)
}

// LoadMirrorStatus reads the persisted status of the most recent encrypted mirror sync.
func LoadMirrorStatus(ctx context.Context, dbm *db.Manager) MirrorStatus {
	var st MirrorStatus
	if dbm == nil || dbm.Main == nil {
		return st
	}
	var raw string
	if dbm.ReadMain().QueryRowContext(ctx,
		"SELECT value_json FROM settings WHERE namespace = ? AND key = ?",
		mirrorNamespace, mirrorStatusKey,
	).Scan(&raw) == nil && raw != "" {
		_ = json.Unmarshal([]byte(raw), &st)
	}
	return st
}

func saveMirrorStatus(ctx context.Context, dbm *db.Manager, st MirrorStatus) {
	if dbm == nil || dbm.Main == nil {
		return
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = dbm.WriteMain(wctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(wctx,
			"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES (?, ?, ?, ?) "+
				"ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at",
			mirrorNamespace, mirrorStatusKey, string(raw), now,
		)
		return err
	})
}

// SaveMirrorConfig validates target separation, mount writability (when enabled), and passphrase
// strength, sealing the passphrase under the credential vault in SQLite.
func SaveMirrorConfig(ctx context.Context, dbm *db.Manager, configDir, backupsDir string, in MirrorConfig) (MirrorConfig, error) {
	if dbm == nil || dbm.Main == nil {
		return MirrorConfig{}, errors.New("database unavailable")
	}
	targetDir := strings.TrimSpace(in.TargetDir)
	keepLast := clampMirrorKeepLast(in.KeepLast)

	existingPass := loadSavedMirrorPassphrase(ctx, dbm)
	effectivePass := existingPass
	updatePass := false
	var sealedPassJSON string

	if in.ClearPassphrase {
		effectivePass = ""
		updatePass = true
		enc, _ := json.Marshal("")
		sealedPassJSON = string(enc)
	} else if in.Passphrase != "" {
		if err := ValidatePassphrase(in.Passphrase); err != nil {
			return MirrorConfig{}, err
		}
		effectivePass = in.Passphrase
		updatePass = true
		sealed := dbm.EncryptSecret(mirrorPassphraseAAD, in.Passphrase)
		enc, _ := json.Marshal(sealed)
		sealedPassJSON = string(enc)
	}

	if targetDir != "" {
		if err := checkMirrorPathSeparation(targetDir, configDir, backupsDir); err != nil {
			return MirrorConfig{}, err
		}
	}
	if in.Enabled {
		if targetDir == "" {
			return MirrorConfig{}, fmt.Errorf("%w: target_dir is required when mirror is enabled", ErrMirrorTargetInvalid)
		}
		if err := ValidatePassphrase(effectivePass); err != nil {
			return MirrorConfig{}, errors.New("a mirror passphrase of at least 12 characters is required when enabling the backup mirror")
		}
		if err := ValidateMirrorTarget(ctx, targetDir, configDir, backupsDir, in.ProbeTimeout); err != nil {
			return MirrorConfig{}, err
		}
	}

	cfgBytes, err := json.Marshal(storedMirrorConfig{
		Enabled:   in.Enabled,
		TargetDir: targetDir,
		KeepLast:  keepLast,
	})
	if err != nil {
		return MirrorConfig{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES (?, ?, ?, ?) "+
				"ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at",
			mirrorNamespace, mirrorConfigKey, string(cfgBytes), now,
		); err != nil {
			return err
		}
		if updatePass {
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES (?, ?, ?, ?) "+
					"ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at",
				mirrorNamespace, mirrorPassphraseKey, sealedPassJSON, now,
			); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return MirrorConfig{}, err
	}

	return MirrorConfig{
		Enabled:       in.Enabled,
		TargetDir:     targetDir,
		KeepLast:      keepLast,
		HasPassphrase: effectivePass != "",
	}, nil
}

func resolveCanonicalPath(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", nil
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	if eval, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(eval), nil
	}
	// Resolve symlinks on the nearest existing ancestor when the leaf does not exist yet.
	cur := filepath.Clean(abs)
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(abs), nil
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		if eval, err := filepath.EvalSymlinks(parent); err == nil {
			elems := append([]string{eval}, tail...)
			return filepath.Clean(filepath.Join(elems...)), nil
		}
		cur = parent
	}
}

func isSameOrNested(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	for _, pair := range [][2]string{{a, b}, {b, a}} {
		rel, err := filepath.Rel(pair[0], pair[1])
		if err == nil && rel != "." && rel != "" && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) && !filepath.IsAbs(rel) {
			return true
		}
	}
	return false
}

// insideSameFolder reports whether inner, or the nearest folder above it that exists, is outer itself
// or lies below it. It compares file identity, so another spelling of the same folder still counts.
func insideSameFolder(inner, outer string) bool {
	outerInfo, err := os.Stat(outer)
	if err != nil {
		return false
	}
	cur := filepath.Clean(inner)
	for {
		if info, err := os.Stat(cur); err == nil && os.SameFile(info, outerInfo) {
			return true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return false
		}
		cur = parent
	}
}

func checkMirrorPathSeparation(targetDir, configDir, backupsDir string) error {
	targetDir = strings.TrimSpace(targetDir)
	if targetDir == "" || !filepath.IsAbs(targetDir) {
		return fmt.Errorf("%w: target_dir must be an absolute directory path", ErrMirrorTargetInvalid)
	}
	canonTarget, err := resolveCanonicalPath(targetDir)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrMirrorTargetInvalid, err)
	}
	if canonCfg, err := resolveCanonicalPath(configDir); err == nil && canonCfg != "" {
		if isSameOrNested(canonTarget, canonCfg) || insideSameFolder(canonTarget, canonCfg) || insideSameFolder(canonCfg, canonTarget) {
			return fmt.Errorf("%w: target %q overlaps config directory %q", ErrMirrorTargetOverlap, targetDir, configDir)
		}
	}
	if canonBak, err := resolveCanonicalPath(backupsDir); err == nil && canonBak != "" {
		if isSameOrNested(canonTarget, canonBak) || insideSameFolder(canonTarget, canonBak) || insideSameFolder(canonBak, canonTarget) {
			return fmt.Errorf("%w: target %q overlaps backups directory %q", ErrMirrorTargetOverlap, targetDir, backupsDir)
		}
	}
	return nil
}

var (
	mirrorProbeHookMu     sync.RWMutex
	mirrorTargetProbeHook func(targetDir string) error
)

func setMirrorTargetProbeHookForTest(fn func(targetDir string) error) func() {
	mirrorProbeHookMu.Lock()
	prev := mirrorTargetProbeHook
	mirrorTargetProbeHook = fn
	mirrorProbeHookMu.Unlock()
	return func() {
		mirrorProbeHookMu.Lock()
		mirrorTargetProbeHook = prev
		mirrorProbeHookMu.Unlock()
	}
}

// ValidateMirrorTarget verifies that targetDir is separated from configDir/backupsDir, already exists
// as a mounted directory (never MkdirAll'd), accepts durable writes, and responds within timeout.
func ValidateMirrorTarget(ctx context.Context, targetDir, configDir, backupsDir string, timeout time.Duration) error {
	if err := checkMirrorPathSeparation(targetDir, configDir, backupsDir); err != nil {
		return err
	}
	if timeout <= 0 {
		timeout = defaultMirrorProbeWait
	}
	cleanTarget := filepath.Clean(strings.TrimSpace(targetDir))
	mirrorProbeHookMu.RLock()
	hookFn := mirrorTargetProbeHook
	mirrorProbeHookMu.RUnlock()
	errCh := make(chan error, 1)
	go func() {
		if hookFn != nil {
			if err := hookFn(cleanTarget); err != nil {
				errCh <- err
				return
			}
		}
		info, err := os.Stat(cleanTarget)
		if err != nil {
			errCh <- fmt.Errorf("%w: %q is missing or unmounted (%v)", ErrMirrorTargetInvalid, cleanTarget, err)
			return
		}
		if !info.IsDir() {
			errCh <- fmt.Errorf("%w: %q is not a directory", ErrMirrorTargetInvalid, cleanTarget)
			return
		}
		freeBytes, ferr := mirrorFreeBytes(cleanTarget)
		if ferr == nil && freeBytes > 0 && freeBytes < minMirrorFreeBytes {
			errCh <- fmt.Errorf("%w: target volume has less than %d MiB free", ErrMirrorTargetInvalid, minMirrorFreeBytes>>20)
			return
		}
		probe, err := os.CreateTemp(cleanTarget, mirrorProbePrefix+"*")
		if err != nil {
			errCh <- fmt.Errorf("%w: %q is not writable (%v)", ErrMirrorTargetInvalid, cleanTarget, err)
			return
		}
		probeName := probe.Name()
		_, werr := probe.Write([]byte("ok"))
		serr := probe.Sync()
		cerr := probe.Close()
		_ = os.Remove(probeName)
		if werr != nil || serr != nil || cerr != nil {
			errCh <- fmt.Errorf("%w: %q failed durability probe", ErrMirrorTargetInvalid, cleanTarget)
			return
		}
		errCh <- nil
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case err := <-errCh:
		return err
	case <-timer.C:
		return fmt.Errorf("%w (%s)", ErrMirrorMountTimeout, cleanTarget)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func sanitizeMirrorErr(err error, pass string) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	if pass != "" && len(pass) >= 4 {
		msg = strings.ReplaceAll(msg, pass, "[redacted]")
	}
	return msg
}

var mirrorAfterExportHook func()

var mirrorFreeBytes = diagnostics.FreeBytes

// SyncEncryptedMirror creates a fresh Argon2id + AES-256-GCM .vbrbak archive via ExportArchive,
// validates the secondary mount, writes .partial + fsync + atomic rename, verifies the VBRBAK01
// header and exact byte size on the destination, and prunes older mirror copies to KeepLast.
func SyncEncryptedMirror(ctx context.Context, dbm *db.Manager, configDir, backupsDir, appVersion string, cfg MirrorConfig) (MirrorSyncResult, error) {
	if dbm == nil || dbm.Main == nil {
		return MirrorSyncResult{}, errors.New("database unavailable")
	}
	if !mirrorRunMu.TryLock() {
		return MirrorSyncResult{}, ErrMirrorInProgress
	}
	defer mirrorRunMu.Unlock()

	pass := cfg.Passphrase
	if pass == "" {
		pass = loadSavedMirrorPassphrase(ctx, dbm)
	}
	recordFail := func(err error) (MirrorSyncResult, error) {
		prev := LoadMirrorStatus(ctx, dbm)
		prev.LastError = sanitizeMirrorErr(err, pass)
		saveMirrorStatus(ctx, dbm, prev)
		return MirrorSyncResult{}, err
	}

	if err := ValidatePassphrase(pass); err != nil {
		return recordFail(err)
	}
	targetDir := strings.TrimSpace(cfg.TargetDir)
	cleanTarget := filepath.Clean(targetDir)
	verr := ValidateMirrorTarget(ctx, targetDir, configDir, backupsDir, cfg.ProbeTimeout)
	if errors.Is(verr, ErrMirrorTargetInvalid) && checkMirrorPathSeparation(targetDir, configDir, backupsDir) == nil {
		// Leftovers of an interrupted sync may be what fills the target; clear them and check once more.
		if sweepStaleMirrorLeftovers(cleanTarget, time.Now()) > 0 {
			verr = ValidateMirrorTarget(ctx, targetDir, configDir, backupsDir, cfg.ProbeTimeout)
		}
	}
	if verr != nil {
		return recordFail(verr)
	}
	sweepStaleMirrorLeftovers(cleanTarget, time.Now())
	keepLast := clampMirrorKeepLast(cfg.KeepLast)
	targetBefore, err := os.Stat(cleanTarget)
	if err != nil {
		return recordFail(fmt.Errorf("%w: %q is missing or unmounted (%v)", ErrMirrorTargetInvalid, cleanTarget, err))
	}
	// Windows reads a folder's identity only on first comparison; read it now, before the export.
	_ = os.SameFile(targetBefore, targetBefore)

	tmpBase := strings.TrimSpace(backupsDir)
	if tmpBase == "" && strings.TrimSpace(configDir) != "" {
		tmpBase = filepath.Join(configDir, "backups")
	}
	var tmpDir string
	var cleanupTmpDir bool
	if tmpBase != "" {
		tmpDir = filepath.Join(tmpBase, ".tmp")
	} else {
		var terr error
		tmpDir, terr = os.MkdirTemp("", "vibarr-mirror-*")
		if terr != nil {
			return recordFail(terr)
		}
		cleanupTmpDir = true
	}
	if cleanupTmpDir {
		defer os.RemoveAll(tmpDir)
	}

	kdf := DefaultKDF
	if cfg.KDF != nil {
		kdf = *cfg.KDF
	}

	srcPath, manifest, srcSize, err := ExportArchive(ctx, dbm, configDir, tmpDir, appVersion, pass, kdf)
	if err != nil {
		return recordFail(err)
	}
	defer os.Remove(srcPath)

	// Building the archive can take minutes; make sure the folder checked above is still the same one.
	if mirrorAfterExportHook != nil {
		mirrorAfterExportHook()
	}
	if err := ValidateMirrorTarget(ctx, targetDir, configDir, backupsDir, cfg.ProbeTimeout); err != nil {
		return recordFail(err)
	}
	if targetNow, err := os.Stat(cleanTarget); err != nil || !os.SameFile(targetBefore, targetNow) {
		return recordFail(fmt.Errorf("%w: %q changed while the backup was being prepared (unmounted or replaced)", ErrMirrorTargetInvalid, cleanTarget))
	}
	if free, ferr := mirrorFreeBytes(cleanTarget); ferr == nil && free > 0 && srcSize > 0 && free < uint64(srcSize)+minMirrorFreeBytes {
		return recordFail(fmt.Errorf("%w: target volume has %d MiB free, the backup needs %d MiB", ErrMirrorTargetInvalid, free>>20, (uint64(srcSize)+minMirrorFreeBytes)>>20))
	}

	nowUTC := time.Now().UTC()
	filename := fmt.Sprintf("vibarr_mirror_%s_%s.vbrbak", nowUTC.Format("20060102_150405"), randomHex(4))
	finalPath := filepath.Join(cleanTarget, filename)
	partialPath := finalPath + ".partial"
	defer func() {
		if _, stErr := os.Stat(partialPath); stErr == nil {
			_ = os.Remove(partialPath)
		}
	}()

	if err := copyToPartialAndSync(ctx, srcPath, partialPath, srcSize); err != nil {
		return recordFail(fmt.Errorf("write mirror archive: %w", err))
	}
	if err := os.Rename(partialPath, finalPath); err != nil {
		_ = os.Remove(partialPath)
		return recordFail(fmt.Errorf("publish mirror archive: %w", err))
	}
	if err := syncDirHook(cleanTarget); err != nil {
		_ = os.Remove(finalPath)
		return recordFail(fmt.Errorf("sync mirror folder: %w", err))
	}

	if err := verifyMirroredFile(finalPath, srcSize); err != nil {
		_ = os.Remove(finalPath)
		return recordFail(err)
	}
	// Older copies are pruned next, so the new one has to be a faithful copy first.
	if err := verifyMirrorCopyMatches(ctx, srcPath, finalPath); err != nil {
		_ = os.Remove(finalPath)
		return recordFail(err)
	}

	pruned, totalKept := pruneMirroredArchives(cleanTarget, keepLast, filename, nowUTC)
	createdAt := nowUTC.Format(time.RFC3339)
	saveMirrorStatus(ctx, dbm, MirrorStatus{
		LastSyncAt:    createdAt,
		LastFilename:  filename,
		LastSizeBytes: srcSize,
		LastError:     "",
		MirroredFiles: totalKept,
	})

	return MirrorSyncResult{
		Filename:      filename,
		Path:          finalPath,
		SizeBytes:     srcSize,
		CreatedAt:     createdAt,
		Pruned:        pruned,
		MirroredFiles: totalKept,
		Manifest:      manifest,
	}, nil
}

func copyToPartialAndSync(ctx context.Context, srcPath, partialPath string, wantSize int64) error {
	in, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer in.Close()

	_ = os.Remove(partialPath)
	out, err := os.OpenFile(partialPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	buf := make([]byte, 256*1024)
	var written int64
	for {
		if err := ctx.Err(); err != nil {
			_ = out.Close()
			_ = os.Remove(partialPath)
			return err
		}
		nr, rerr := in.Read(buf)
		if nr > 0 {
			nw, werr := out.Write(buf[:nr])
			written += int64(nw)
			if werr != nil {
				_ = out.Close()
				_ = os.Remove(partialPath)
				return werr
			}
			if nw != nr {
				_ = out.Close()
				_ = os.Remove(partialPath)
				return io.ErrShortWrite
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			_ = out.Close()
			_ = os.Remove(partialPath)
			return rerr
		}
	}
	if written != wantSize {
		_ = out.Close()
		_ = os.Remove(partialPath)
		return fmt.Errorf("short mirror copy (%d of %d bytes)", written, wantSize)
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		_ = os.Remove(partialPath)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(partialPath)
		return err
	}
	return nil
}

func verifyMirroredFile(path string, wantSize int64) error {
	fi, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("stat verified mirror archive: %w", err)
	}
	if !fi.Mode().IsRegular() || fi.Size() != wantSize || fi.Size() <= HeaderSize {
		return fmt.Errorf("mirror size mismatch (got %d bytes, expected %d)", fi.Size(), wantSize)
	}
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open mirror archive for header verification: %w", err)
	}
	defer f.Close()

	var hdr [HeaderSize]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return fmt.Errorf("read mirror archive header: %w", err)
	}
	if _, _, _, err := parseHeader(hdr); err != nil {
		return fmt.Errorf("verify mirror archive header: %w", err)
	}
	return nil
}

const mirrorProbePrefix = ".vibarr_mirror_probe_"

// sweepStaleMirrorLeftovers removes this app's own unfinished mirror files and write probes that are
// more than an hour old, and returns how many it removed.
func sweepStaleMirrorLeftovers(targetDir string, now time.Time) int {
	entries, err := os.ReadDir(targetDir)
	if err != nil {
		return 0
	}
	removed := 0
	for _, de := range entries {
		name := de.Name()
		if !mirrorPartialRe.MatchString(name) && !strings.HasPrefix(name, mirrorProbePrefix) {
			continue
		}
		info, ierr := de.Info()
		if ierr != nil || !info.Mode().IsRegular() || now.Sub(info.ModTime()) <= time.Hour {
			continue
		}
		if os.Remove(filepath.Join(targetDir, name)) == nil {
			removed++
		}
	}
	return removed
}

func verifyMirrorCopyMatches(ctx context.Context, srcPath, dstPath string) error {
	want, err := mirrorFileSHA256(ctx, srcPath)
	if err != nil {
		return fmt.Errorf("read local archive for mirror verification: %w", err)
	}
	got, err := mirrorFileSHA256(ctx, dstPath)
	if err != nil {
		return fmt.Errorf("read back mirror archive: %w", err)
	}
	if got != want {
		return errors.New("mirror archive does not match the local archive after copying")
	}
	return nil
}

func mirrorFileSHA256(ctx context.Context, path string) ([sha256.Size]byte, error) {
	var sum [sha256.Size]byte
	f, err := os.Open(path)
	if err != nil {
		return sum, err
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, 256*1024)
	for {
		if err := ctx.Err(); err != nil {
			return sum, err
		}
		n, rerr := f.Read(buf)
		h.Write(buf[:n])
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			return sum, rerr
		}
	}
	copy(sum[:], h.Sum(nil))
	return sum, nil
}

func pruneMirroredArchives(targetDir string, keepLast int, newest string, now time.Time) (pruned, remaining int) {
	entries, err := os.ReadDir(targetDir)
	if err != nil {
		return 0, 1
	}
	var archives []string
	for _, de := range entries {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		if mirrorPartialRe.MatchString(name) {
			if info, ierr := de.Info(); ierr == nil && now.Sub(info.ModTime()) > time.Hour {
				_ = os.Remove(filepath.Join(targetDir, name))
			}
			continue
		}
		if mirrorArchiveRe.MatchString(name) {
			archives = append(archives, name)
		}
	}
	// The copy just written is the most recent one whatever the names say: a copy dated later than it
	// was named by a clock that ran ahead, and goes first when pruning.
	stampLen := len("vibarr_mirror_20060102_150405")
	ahead := func(name string) bool {
		return len(newest) >= stampLen && name[:stampLen] > newest[:stampLen]
	}
	sort.Slice(archives, func(i, j int) bool {
		if archives[i] == newest {
			return true
		}
		if archives[j] == newest {
			return false
		}
		if first, second := ahead(archives[i]), ahead(archives[j]); first != second {
			return second
		}
		return archives[i] > archives[j]
	})
	kept := 0
	for _, name := range archives {
		if name == newest || kept < keepLast {
			kept++
			continue
		}
		if os.Remove(filepath.Join(targetDir, name)) == nil {
			pruned++
		} else {
			kept++
		}
	}
	return pruned, kept
}
