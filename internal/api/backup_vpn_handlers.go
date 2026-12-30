package api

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
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/backup"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/vpn"
)

func writeTorrentKillSwitchError(w http.ResponseWriter, err error) bool {
	var protoErr *downloads.ProtocolDisabledError
	if errors.As(err, &protoErr) {
		writeJSON(w, http.StatusConflict, map[string]any{
			"detail":   protoErr.Error(),
			"code":     "protocol_disabled",
			"protocol": protoErr.Protocol,
		})
		return true
	}
	var gateErr *downloads.GateError
	if !errors.As(err, &gateErr) {
		return false
	}
	w.Header().Set("Retry-After", "30")
	writeJSON(w, http.StatusServiceUnavailable, map[string]any{
		"detail":     fmt.Sprintf("VPN kill switch: torrent grabs are blocked because the VPN tunnel is %s. Check Gluetun in Settings → VPN.", gateErr.Status),
		"code":       "vpn_kill_switch",
		"vpn_status": gateErr.Status,
	})
	return true
}

// ── Encrypted Offsite Backup Handlers (.vbrbak) ───────────────────────────────

// decodeExportRequest reads and checks the export passphrase body, writing the error answer itself.
func decodeExportRequest(w http.ResponseWriter, r *http.Request) (string, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	var body struct {
		Passphrase        string `json:"passphrase"`
		PassphraseConfirm string `json:"passphrase_confirm"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return "", false
	}
	if body.PassphraseConfirm != "" && body.Passphrase != body.PassphraseConfirm {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"detail": "passphrases do not match",
			"code":   "passphrase_mismatch",
		})
		return "", false
	}
	if err := backup.ValidatePassphrase(body.Passphrase); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"detail": err.Error(),
			"code":   backup.ErrorCode(err),
		})
		return "", false
	}
	return body.Passphrase, true
}

func (s *Server) exportArchive(w http.ResponseWriter, r *http.Request, pass string) (string, int64, bool) {
	tmpDir := filepath.Join(s.cfg.BackupsDir(), ".tmp")
	outPath, _, sizeBytes, err := backup.ExportArchive(r.Context(), s.db, s.cfg.ConfigDir, tmpDir, config.Version, pass, s.backupKDF)
	if err != nil {
		if errors.Is(err, backup.ErrWeakPassphrase) {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"detail": err.Error(),
				"code":   backup.ErrorCode(err),
			})
			return "", 0, false
		}
		if errors.Is(err, backup.ErrArchiveTooLarge) {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{
				"detail": err.Error(),
				"code":   backup.ErrorCode(err),
			})
			return "", 0, false
		}
		log.Printf("[api] encrypted backup export failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{
			"detail": "failed to create encrypted backup archive",
			"code":   "export_error",
		})
		return "", 0, false
	}
	return outPath, sizeBytes, true
}

func backupArchiveFilename() string {
	return fmt.Sprintf("vibarr_%s.vbrbak", time.Now().UTC().Format("20060102_150405"))
}

func setArchiveDownloadHeaders(w http.ResponseWriter, filename string, size int64) {
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
}

func (s *Server) handleExportEncryptedBackup(w http.ResponseWriter, r *http.Request) {
	if u, ok := auth.UserFromContext(r.Context()); !ok || u == nil || u.AuthMethod != "session" {
		writeError(w, http.StatusForbidden, "Sign in with your owner password session to export encrypted backups.")
		return
	}
	pass, ok := decodeExportRequest(w, r)
	if !ok {
		return
	}
	outPath, sizeBytes, ok := s.exportArchive(w, r, pass)
	if !ok {
		return
	}
	defer os.Remove(outPath)

	f, err := os.Open(outPath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to open encrypted export")
		return
	}
	defer f.Close()

	filename := backupArchiveFilename()
	_, _ = s.events.Publish(r.Context(), "system.backup_exported", map[string]any{
		"filename":   filename,
		"size_bytes": sizeBytes,
	}, "backup", filename)

	setArchiveDownloadHeaders(w, filename, sizeBytes)
	http.ServeContent(w, r, filename, time.Now().UTC(), f)
}

// ── Single-use download links for browser exports ────────────────────────────
// The browser asks for a link (POST, passphrase in the body), then lets its own download manager
// fetch the file, so a multi-gigabyte archive is never held in page memory.

const (
	exportLinkTTL  = 10 * time.Minute
	maxExportLinks = 2
)

type exportLink struct {
	path     string
	filename string
	size     int64
	userID   int64
	expires  time.Time
	left     time.Duration // time to live when a download took the link
	timer    *time.Timer
}

// exportLinkStore holds prepared archives until their single completed download or expiry,
// whichever is first; at most maxExportLinks are kept and each archive file is deleted when its link ends.
type exportLinkStore struct {
	mu    sync.Mutex
	links map[string]*exportLink
}

func exportLinkKey(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func (st *exportLinkStore) add(l *exportLink) (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(raw[:])
	st.mu.Lock()
	defer st.mu.Unlock()
	st.putLocked(exportLinkKey(token), l, exportLinkTTL)
	return token, nil
}

func (st *exportLinkStore) putLocked(key string, l *exportLink, ttl time.Duration) {
	l.expires = time.Now().Add(ttl)
	if st.links == nil {
		st.links = map[string]*exportLink{}
	}
	for len(st.links) >= maxExportLinks {
		oldestKey := ""
		for k, v := range st.links {
			if oldestKey == "" || v.expires.Before(st.links[oldestKey].expires) {
				oldestKey = k
			}
		}
		st.dropLocked(oldestKey)
	}
	l.timer = time.AfterFunc(ttl, func() {
		st.mu.Lock()
		defer st.mu.Unlock()
		if cur, ok := st.links[key]; ok && cur == l {
			st.dropLocked(key)
		}
	})
	st.links[key] = l
}

// putBack restores a taken link after an interrupted download, with the time it had left when
// taken. Newer links win when the store is full.
func (st *exportLinkStore) putBack(token string, l *exportLink) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.links) >= maxExportLinks {
		_ = os.Remove(l.path)
		return
	}
	st.putLocked(exportLinkKey(token), l, l.left)
}

func (st *exportLinkStore) dropLocked(key string) {
	l, ok := st.links[key]
	if !ok {
		return
	}
	delete(st.links, key)
	if l.timer != nil {
		l.timer.Stop()
	}
	_ = os.Remove(l.path)
}

// peek returns a copy of the live link for token without using it up.
func (st *exportLinkStore) peek(token string) *exportLink {
	if token == "" {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	l, ok := st.links[exportLinkKey(token)]
	if !ok || time.Now().After(l.expires) {
		return nil
	}
	cp := *l
	cp.timer = nil
	return &cp
}

// takeForUser removes and returns the link for token only if it belongs to userID.
// When the token exists and is live for a different user, forbidden is true and the link is left intact.
func (st *exportLinkStore) takeForUser(token string, userID int64) (link *exportLink, forbidden bool) {
	if token == "" {
		return nil, false
	}
	key := exportLinkKey(token)
	st.mu.Lock()
	defer st.mu.Unlock()
	l, ok := st.links[key]
	if !ok {
		return nil, false
	}
	if time.Now().After(l.expires) {
		st.dropLocked(key)
		return nil, false
	}
	if l.userID != userID {
		return nil, true
	}
	delete(st.links, key)
	if l.timer != nil {
		l.timer.Stop()
	}
	l.left = time.Until(l.expires)
	return l, false
}

func (s *Server) registerBackupDownloadRoutes() {
	s.handleOwner("POST /api/v1/system/backups/export-link", s.handleCreateBackupDownloadLink)
	s.handleOwner("GET /api/v1/system/backups/download", s.handleDownloadBackupLink)
}

func (s *Server) handleCreateBackupDownloadLink(w http.ResponseWriter, r *http.Request) {
	u, ok := auth.UserFromContext(r.Context())
	if !ok || u == nil {
		writeError(w, http.StatusUnauthorized, "sign in required")
		return
	}
	if u.AuthMethod != "session" {
		writeError(w, http.StatusForbidden, "Sign in with your owner password session to export encrypted backups.")
		return
	}
	pass, ok := decodeExportRequest(w, r)
	if !ok {
		return
	}
	outPath, sizeBytes, ok := s.exportArchive(w, r, pass)
	if !ok {
		return
	}
	filename := backupArchiveFilename()
	token, err := s.exportLinks.add(&exportLink{path: outPath, filename: filename, size: sizeBytes, userID: u.ID})
	if err != nil {
		_ = os.Remove(outPath)
		writeError(w, http.StatusInternalServerError, "failed to prepare the download")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"download_url": "/api/v1/system/backups/download?token=" + token,
		"filename":     filename,
		"size_bytes":   sizeBytes,
		"expires_in":   int(exportLinkTTL / time.Second),
	})
}

func (s *Server) handleDownloadBackupLink(w http.ResponseWriter, r *http.Request) {
	u, ok := auth.UserFromContext(r.Context())
	if !ok || u == nil {
		writeError(w, http.StatusUnauthorized, "sign in required")
		return
	}
	token := r.URL.Query().Get("token")
	if r.Method == http.MethodHead {
		// Download managers probe with HEAD first; that must not use up the link.
		if l := s.exportLinks.peek(token); l != nil && l.userID == u.ID {
			setArchiveDownloadHeaders(w, l.filename, l.size)
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		return
	}
	l, forbidden := s.exportLinks.takeForUser(token, u.ID)
	if forbidden {
		writeJSON(w, http.StatusForbidden, map[string]string{
			"detail": "This download link belongs to another account.",
			"code":   "link_forbidden",
		})
		return
	}
	if l == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{
			"detail": "This download link has expired or was already used. Create the backup again.",
			"code":   "link_expired",
		})
		return
	}
	f, err := os.Open(l.path)
	if err != nil {
		_ = os.Remove(l.path)
		writeError(w, http.StatusInternalServerError, "failed to open encrypted export")
		return
	}
	setArchiveDownloadHeaders(w, l.filename, l.size)
	w.WriteHeader(http.StatusOK)
	n, err := io.Copy(w, f)
	_ = f.Close()
	if err != nil || n != l.size {
		s.exportLinks.putBack(token, l)
		return
	}
	_ = os.Remove(l.path)
	// The browser may hang up as soon as it has the last byte; the export is still logged.
	_, _ = s.events.Publish(context.WithoutCancel(r.Context()), "system.backup_exported", map[string]any{
		"filename":   l.filename,
		"size_bytes": l.size,
	}, "backup", l.filename)
}

var maxArchiveUploadBytesFn = backup.MaxArchiveUploadBytes

// streamBackupMultipart streams a multipart upload directly to a 0600 temp file so large
// .vbrbak archives never sit in RAM, and extracts passphrase/confirm fields.
func streamBackupMultipart(w http.ResponseWriter, r *http.Request, tmpDir string) (tmpArchivePath, passphrase, confirm string, err error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxArchiveUploadBytesFn())
	mr, err := r.MultipartReader()
	if err != nil {
		return "", "", "", errors.New("expected multipart/form-data upload with file and passphrase")
	}
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		return "", "", "", err
	}

	cleanup := func() {
		if tmpArchivePath != "" {
			_ = os.Remove(tmpArchivePath)
			tmpArchivePath = ""
		}
	}

	for {
		part, perr := mr.NextPart()
		if errors.Is(perr, io.EOF) {
			break
		}
		if perr != nil {
			cleanup()
			return "", "", "", fmt.Errorf("read upload: %w", perr)
		}
		name := part.FormName()
		switch name {
		case "passphrase":
			b, rerr := io.ReadAll(io.LimitReader(part, backup.MaxPassphraseBytes+1))
			_ = part.Close()
			if rerr != nil {
				cleanup()
				return "", "", "", errors.New("failed to read passphrase")
			}
			passphrase = string(b)
		case "confirm":
			b, rerr := io.ReadAll(io.LimitReader(part, 64))
			_ = part.Close()
			if rerr != nil {
				cleanup()
				return "", "", "", errors.New("failed to read confirm")
			}
			confirm = strings.TrimSpace(string(b))
		case "file":
			if tmpArchivePath != "" {
				_ = part.Close()
				cleanup()
				return "", "", "", errors.New("multiple file parts not allowed")
			}
			tf, cerr := os.CreateTemp(tmpDir, "upload_*.vbrbak")
			if cerr != nil {
				_ = part.Close()
				cleanup()
				return "", "", "", cerr
			}
			_ = tf.Chmod(0o600)
			tmpArchivePath = tf.Name()
			_, copyErr := io.Copy(tf, part)
			closeErr := tf.Close()
			_ = part.Close()
			if copyErr != nil || closeErr != nil {
				cleanup()
				return "", "", "", errors.New("failed to stage uploaded archive")
			}
		default:
			_, _ = io.Copy(io.Discard, io.LimitReader(part, 4096))
			_ = part.Close()
		}
	}

	if tmpArchivePath == "" {
		return "", "", "", errors.New("file part is required")
	}
	return tmpArchivePath, passphrase, confirm, nil
}

func (s *Server) handleVerifyEncryptedBackup(w http.ResponseWriter, r *http.Request) {
	if u, ok := auth.UserFromContext(r.Context()); !ok || u == nil || u.AuthMethod != "session" {
		writeError(w, http.StatusForbidden, "Sign in with your owner password session to verify or restore encrypted backups.")
		return
	}
	tmpDir := filepath.Join(s.cfg.BackupsDir(), ".tmp")
	archivePath, pass, _, err := streamBackupMultipart(w, r, tmpDir)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"detail": err.Error(), "code": "bad_upload"})
		return
	}
	defer os.Remove(archivePath)

	f, err := os.Open(archivePath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read staged archive")
		return
	}
	defer f.Close()

	rep, err := backup.VerifyArchive(r.Context(), f, tmpDir, pass)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"detail": err.Error(),
			"code":   backup.ErrorCode(err),
		})
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleRestoreEncryptedBackup(w http.ResponseWriter, r *http.Request) {
	if u, ok := auth.UserFromContext(r.Context()); !ok || u == nil || u.AuthMethod != "session" {
		writeError(w, http.StatusForbidden, "Sign in with your owner password session to restore encrypted backups.")
		return
	}
	if !s.restoreMu.TryLock() {
		writeJSON(w, http.StatusConflict, map[string]string{
			"detail": "a database restore is already in progress",
			"code":   "restore_in_progress",
		})
		return
	}
	defer s.restoreMu.Unlock()

	tmpDir := filepath.Join(s.cfg.BackupsDir(), ".tmp")
	archivePath, pass, confirm, err := streamBackupMultipart(w, r, tmpDir)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"detail": err.Error(), "code": "bad_upload"})
		return
	}
	defer os.Remove(archivePath)

	if confirm != "RESTORE" {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"detail": `confirm must equal "RESTORE" to overwrite the live database`,
			"code":   "confirm_required",
		})
		return
	}

	f, err := os.Open(archivePath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read staged archive")
		return
	}
	defer f.Close()

	// Release this request's initial gate count before entering exclusive maintenance so Begin()
	// drains only other in-flight requests and does not wait on itself.
	releaseGateOp(r.Context())

	res, err := backup.Restore(r.Context(), s.db, f, backup.RestoreOptions{
		BackupsDir:   s.cfg.BackupsDir(),
		ConfigDir:    s.cfg.ConfigDir,
		MainDBPath:   s.cfg.MainDBPath(),
		Passphrase:   pass,
		Exclusive:    s.enterRestoreMaintenance,
		AfterRestore: s.reloadAfterRestore,
		OnPostSwapFailure: func(ferr error) {
			s.maint.LockForRecovery(ferr.Error())
		},
	})
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, backup.ErrMaintenanceBusy) || errors.Is(err, ErrMaintenanceActive) {
			status = http.StatusServiceUnavailable
			w.Header().Set("Retry-After", maintenanceRetryAfter)
		}
		writeJSON(w, status, map[string]string{
			"detail": err.Error(),
			"code":   backup.ErrorCode(err),
		})
		return
	}

	_, _ = s.events.Publish(context.WithoutCancel(r.Context()), "system.backup_restored", map[string]any{
		"pre_restore_snapshot": res.PreRestoreSnapshot,
		"restored_version":     res.Report.Manifest.AppVersion,
	}, "backup", res.PreRestoreSnapshot)

	writeJSON(w, http.StatusOK, res)
}

// reloadAfterRestore reloads in-memory security, routing, and runtime caches so restored settings
// take effect immediately. It runs before other writers are let back in.
func (s *Server) reloadAfterRestore(restoreCtx context.Context) {
	prevAuthMode := s.getAuthMode()
	s.loadAuthModeFromDB(restoreCtx)
	if s.hosting != nil {
		def := DefaultHostingConfig()
		if s.hosting.envBaseURL != "" {
			def.BaseURL = s.hosting.envBaseURL
		}
		_ = s.hosting.apply(def)
		s.hosting.loadFromDB(restoreCtx, s.db.Main)
	}
	// Never let a backup restore silently weaken authentication to no_auth/local_bypass without
	// explicit owner confirmation, or activate proxy_auth with missing/wide trusted proxies.
	restoredMode := s.getAuthMode()
	weakenAuth := (restoredMode == "no_auth" || restoredMode == "local_bypass") && prevAuthMode != restoredMode
	unsafeProxyAuth := restoredMode == "proxy_auth" && (s.hosting == nil || s.hosting.hasEmptyOrWideProxies())
	if weakenAuth || unsafeProxyAuth {
		log.Printf("[api] backup restore reset auth_mode from %q to \"login\" for safety (previous mode=%q)", restoredMode, prevAuthMode)
		s.setAuthMode("login")
		now := time.Now().UTC().Format(time.RFC3339Nano)
		if err := s.db.WriteMain(restoreCtx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(restoreCtx,
				`INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'auth_mode', '"login"', ?)
				 ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
				now,
			)
			return err
		}); err != nil {
			log.Printf("[api] backup restore failed to persist auth_mode reset to \"login\": %v", err)
			s.maint.LockForRecovery("failed to persist login auth_mode safety reset after restore: " + err.Error())
		}
	}
	if s.cloudflare != nil {
		s.cloudflare.reset()
		s.cloudflare.loadFromDB(restoreCtx, s.db.Main)
	}
	s.progressMu.Lock()
	clear(s.progressThrottle)
	s.progressMu.Unlock()
	s.invalidateWatchIndex()
	s.syncUnpackToolDirs(restoreCtx)
	if s.vpnGuard != nil {
		s.vpnGuard.Invalidate()
	}
	if s.downloads != nil {
		s.downloads.TorrentProtocolChanged(restoreCtx)
	}
	if s.hunt != nil {
		s.hunt.Purge()
	}
	if s.scheduler != nil {
		s.applyConfiguredTimezone(restoreCtx)
		if err := s.scheduler.SeedDefaults(restoreCtx); err != nil {
			log.Printf("[api] scheduler seed after restore: %v", err)
		}
		if err := s.scheduler.RecomputeCalendarSchedules(restoreCtx); err != nil {
			log.Printf("[api] scheduler recompute after restore: %v", err)
		}
	}
}

// ── VPN Kill-Switch & WireGuard Validator Handlers ────────────────────────────

func (s *Server) handleVPNPublicStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.vpnGuard.PublicHealthSummary(r.Context()))
}

func (s *Server) handleGetVPNConfig(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.vpnGuard.GetConfig(r.Context()))
}

func (s *Server) handlePatchVPNConfig(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var patch vpn.ConfigPatch
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields() // rejects owner-immutable keys such as last_status/last_public_ip
	if err := dec.Decode(&patch); err != nil {
		writeError(w, http.StatusBadRequest, "invalid VPN config JSON: "+err.Error())
		return
	}
	cfg, err := s.vpnGuard.UpdateConfig(r.Context(), patch)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	// The change is saved, so it must reach running torrents even when the browser has left.
	s.downloads.ReapplyBuiltInTorrentVPN(context.WithoutCancel(r.Context()))
	writeJSON(w, http.StatusOK, cfg)
}

func (s *Server) handleValidateWireGuard(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	var body struct {
		Config string `json:"config"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON or config exceeds 64 KiB limit")
		return
	}
	// Pure in-memory validation: never persisted, never logged, never emitted as events.
	rep := vpn.ParseAndValidateWireGuard(body.Config)
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleVPNCompose(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	var req vpn.ComposeRequest
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
	}
	res, err := vpn.GenerateCompose(req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSampleWireGuard(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var body struct {
		Provider string `json:"provider"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	conf, err := vpn.GenerateSampleWireGuard(body.Provider)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to generate sample WireGuard config")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"config": conf})
}
