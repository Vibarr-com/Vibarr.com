package iptv

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ── Source CRUD (shared) ─────────────────────────────────────────────────────

func (s *Service) getSource(ctx context.Context, kind sourceKind, id int64) (sourceRow, error) {
	var r sourceRow
	var en int
	err := s.db.Main.QueryRowContext(ctx,
		`SELECT id, name, source_type, url, file_path, enabled, auto_refresh_hours, last_synced_at, last_error, `+kind.countCol+`, created_at, updated_at
		 FROM `+kind.table+` WHERE id = ?`, id).
		Scan(&r.ID, &r.Name, &r.SourceType, &r.URL, &r.FilePath, &en, &r.AutoRefreshHours, &r.LastSyncedAt, &r.LastError, &r.Count, &r.CreatedAt, &r.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrNotFound
	}
	if err == nil {
		r.URL = s.db.MustDecryptSecret("iptv.source_url", r.URL)
	}
	r.Enabled = en != 0
	return r, err
}

func (s *Service) listSources(ctx context.Context, kind sourceKind) ([]sourceRow, error) {
	rows, err := s.db.Main.QueryContext(ctx,
		`SELECT id, name, source_type, url, file_path, enabled, auto_refresh_hours, last_synced_at, last_error, `+kind.countCol+`, created_at, updated_at
		 FROM `+kind.table+` ORDER BY name COLLATE NOCASE, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []sourceRow
	for rows.Next() {
		var r sourceRow
		var en int
		if err := rows.Scan(&r.ID, &r.Name, &r.SourceType, &r.URL, &r.FilePath, &en, &r.AutoRefreshHours, &r.LastSyncedAt, &r.LastError, &r.Count, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		r.URL = s.db.MustDecryptSecret("iptv.source_url", r.URL)
		r.Enabled = en != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

func normalizeRefresh(h *int, def int) (int, error) {
	if h == nil {
		return def, nil
	}
	if *h < 0 || *h > 24*30 {
		return 0, inputErr("auto_refresh_hours must be between 0 and 720")
	}
	return *h, nil
}

func (s *Service) createSource(ctx context.Context, kind sourceKind, in SourceInput) (sourceRow, error) {
	name := strings.TrimSpace(in.Name)
	if len(name) > 200 {
		return sourceRow{}, inputErr("name is too long")
	}
	hasURL := strings.TrimSpace(in.URL) != ""
	hasContent := strings.TrimSpace(in.Content) != ""
	if hasURL == hasContent {
		return sourceRow{}, inputErr("provide exactly one of url or content")
	}
	refresh, err := normalizeRefresh(in.AutoRefreshHours, kind.defaultRefresh)
	if err != nil {
		return sourceRow{}, err
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	var (
		srcURL string
		data   []byte
		stype  = "url"
	)
	if hasURL {
		if srcURL, err = NormalizeSourceURL(in.URL); err != nil {
			return sourceRow{}, inputErr("%s", err.Error())
		}
		if name == "" {
			if u, perr := url.Parse(srcURL); perr == nil {
				name = u.Hostname()
			}
		}
	} else {
		if data, err = decodeContent(in.Content, in.ContentEncoding, kind.maxUploadBytes); err != nil {
			return sourceRow{}, err
		}
		stype = "upload"
		if name == "" {
			name = strings.TrimSuffix(SanitizeFilename(in.Filename), filepath.Ext(SanitizeFilename(in.Filename)))
		}
	}
	if name == "" {
		name = "Untitled"
	}
	now := nowStamp(s.now())
	isPublic := 0
	if kind.table == playlistKind.table && stype == "url" {
		if pu, perr := url.Parse(strings.TrimSpace(srcURL)); perr != nil || pu.Hostname() == "" {
			isPublic = 1
		} else if pub, resolved := hostResolvedPublic(ctx, pu.Hostname()); resolved && pub {
			isPublic = 1
		}
	}
	var id int64
	var stored string
	err = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var (
			res sql.Result
			err error
		)
		if kind.table == playlistKind.table {
			res, err = tx.ExecContext(ctx,
				`INSERT INTO `+kind.table+` (name, source_type, url, file_path, enabled, auto_refresh_hours, is_public, created_at, updated_at)
				 VALUES (?, ?, ?, '', ?, ?, ?, ?, ?)`, name, stype, s.db.EncryptSecret("iptv.source_url", srcURL), boolInt(enabled), refresh, isPublic, now, now)
		} else {
			res, err = tx.ExecContext(ctx,
				`INSERT INTO `+kind.table+` (name, source_type, url, file_path, enabled, auto_refresh_hours, created_at, updated_at)
				 VALUES (?, ?, ?, '', ?, ?, ?, ?)`, name, stype, s.db.EncryptSecret("iptv.source_url", srcURL), boolInt(enabled), refresh, now, now)
		}
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		if data != nil {
			if stored, err = s.writeUpload(kind, id, in.Filename, data); err != nil {
				return fmt.Errorf("store upload: %w", err)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE `+kind.table+` SET file_path = ? WHERE id = ?`, stored, id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		s.removeUpload(stored)
		return sourceRow{}, err
	}
	return s.getSource(ctx, kind, id)
}

func (s *Service) updateSource(ctx context.Context, kind sourceKind, id int64, p SourcePatch) (sourceRow, error) {
	cur, err := s.getSource(ctx, kind, id)
	if err != nil {
		return sourceRow{}, err
	}
	next := cur
	if p.Name != nil {
		n := strings.TrimSpace(*p.Name)
		if n == "" {
			return sourceRow{}, inputErr("name must not be empty")
		}
		if len(n) > 200 {
			return sourceRow{}, inputErr("name is too long")
		}
		next.Name = n
	}
	if p.Enabled != nil {
		next.Enabled = *p.Enabled
	}
	if p.AutoRefreshHours != nil {
		if next.AutoRefreshHours, err = normalizeRefresh(p.AutoRefreshHours, kind.defaultRefresh); err != nil {
			return sourceRow{}, err
		}
	}
	urlChanged := false
	if p.URL != nil {
		cand := strings.TrimSpace(*p.URL)
		// Blank or the masked value echoed back keeps the saved secret URL.
		if cand != "" && cand != cur.URL && cand != RedactURL(cur.URL) {
			if strings.Contains(cand, maskToken) || strings.Contains(strings.ToUpper(cand), "%E2%80%A2") {
				return sourceRow{}, inputErr("url contains masked placeholders; re-enter the full URL or leave it unchanged")
			}
			v, verr := NormalizeSourceURL(cand)
			if verr != nil {
				return sourceRow{}, inputErr("%s", verr.Error())
			}
			next.URL, next.SourceType, urlChanged = v, "url", true
		}
	}
	var data []byte
	if p.Content != nil && strings.TrimSpace(*p.Content) != "" {
		if urlChanged {
			return sourceRow{}, inputErr("provide either url or content, not both")
		}
		if data, err = decodeContent(*p.Content, p.ContentEncoding, kind.maxUploadBytes); err != nil {
			return sourceRow{}, err
		}
		next.SourceType = "upload"
	}
	now := nowStamp(s.now())
	nextPublic := 0
	if kind.table == playlistKind.table && data == nil && urlChanged {
		if pu, perr := url.Parse(strings.TrimSpace(next.URL)); perr != nil || pu.Hostname() == "" {
			nextPublic = 1
		} else if pub, resolved := hostResolvedPublic(ctx, pu.Hostname()); resolved && pub {
			nextPublic = 1
		}
	}
	oldFile := cur.FilePath
	var newFile string
	err = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		filePath := cur.FilePath
		srcURL := next.URL
		if data != nil {
			if newFile, err = s.writeUpload(kind, id, p.Filename, data); err != nil {
				return fmt.Errorf("store upload: %w", err)
			}
			filePath, srcURL = newFile, ""
		} else if urlChanged {
			filePath = ""
		}
		// An unchanged URL keeps its stored value as is, so a URL the vault cannot read is never
		// replaced by an empty one just because another field was edited.
		var encURL any
		if data != nil || urlChanged {
			encURL = s.db.EncryptSecret("iptv.source_url", srcURL)
		}
		if kind.table == epgKind.table && p.TimeOffsetMinutes != nil {
			_, err := tx.ExecContext(ctx,
				`UPDATE `+kind.table+` SET name = ?, source_type = ?, url = COALESCE(?, url), file_path = ?, enabled = ?, auto_refresh_hours = ?, time_offset_minutes = ?, updated_at = ? WHERE id = ?`,
				next.Name, next.SourceType, encURL, filePath, boolInt(next.Enabled), next.AutoRefreshHours, *p.TimeOffsetMinutes, now, id)
			return err
		}
		if kind.table == playlistKind.table && (data != nil || urlChanged) {
			_, err := tx.ExecContext(ctx,
				`UPDATE `+kind.table+` SET name = ?, source_type = ?, url = COALESCE(?, url), file_path = ?, enabled = ?, auto_refresh_hours = ?, is_public = ?, updated_at = ? WHERE id = ?`,
				next.Name, next.SourceType, encURL, filePath, boolInt(next.Enabled), next.AutoRefreshHours, nextPublic, now, id)
			return err
		}
		_, err := tx.ExecContext(ctx,
			`UPDATE `+kind.table+` SET name = ?, source_type = ?, url = COALESCE(?, url), file_path = ?, enabled = ?, auto_refresh_hours = ?, updated_at = ? WHERE id = ?`,
			next.Name, next.SourceType, encURL, filePath, boolInt(next.Enabled), next.AutoRefreshHours, now, id)
		return err
	})
	if err != nil {
		if newFile != "" && newFile != oldFile {
			s.removeUpload(newFile)
		}
		return sourceRow{}, err
	}
	if oldFile != "" && ((data != nil && newFile != oldFile) || urlChanged) {
		s.removeUpload(oldFile)
	}
	return s.getSource(ctx, kind, id)
}

func (s *Service) deleteSource(ctx context.Context, kind sourceKind, id int64) error {
	cur, err := s.getSource(ctx, kind, id)
	if err != nil {
		return err
	}
	if err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM `+kind.table+` WHERE id = ?`, id)
		return err
	}); err != nil {
		return err
	}
	s.removeUpload(cur.FilePath)
	s.forgetSource(kind, id)
	return nil
}

// forgetSource drops the per-source sync lock and auto-refresh bookkeeping so deleted playlists and
// guides never leave entries behind in memory on long-running servers.
func (s *Service) forgetSource(kind sourceKind, id int64) {
	key := kind.filePrefix + ":" + strconv.FormatInt(id, 10)
	s.lockMu.Lock()
	if m := s.syncLocks[key]; m != nil && m.TryLock() {
		// Only drop an idle lock; a sync still running keeps its mutex until it finishes.
		delete(s.syncLocks, key)
		m.Unlock()
	}
	s.lockMu.Unlock()
	s.attemptMu.Lock()
	delete(s.lastAttempt, key)
	delete(s.failures, key)
	delete(s.fingerprints, key)
	s.attemptMu.Unlock()
}

// forgetIfDeleted clears the bookkeeping of a source that no longer exists, so a sync that outlives
// its source (or was asked for an unknown id) leaves nothing behind.
func (s *Service) forgetIfDeleted(ctx context.Context, kind sourceKind, id int64) {
	if _, err := s.getSource(context.WithoutCancel(ctx), kind, id); errors.Is(err, ErrNotFound) {
		s.forgetSource(kind, id)
	}
}

// epgBurstReleaseThreshold is the guide size after which a finished EPG sync hands freed heap back
// to the OS right away instead of waiting for the scavenger (big XMLTV guides parse into large slices).
const epgBurstReleaseThreshold = 20000

func releaseBurstMemory(items int) bool {
	if items < epgBurstReleaseThreshold {
		return false
	}
	debug.FreeOSMemory()
	return true
}

// sourceFingerprint identifies the content a playlist source last synced, so an unchanged refresh can
// skip the download (HTTP validators) or at least the database rewrite (content hash).
// maxSyncPublicHostLookups caps per-sync channel-host DNS lookups on public playlists.
const maxSyncPublicHostLookups = 256

type sourceFingerprint struct {
	origin       string // URL or stored file the fingerprint belongs to
	etag         string
	lastModified string
	hash         [sha256.Size]byte
	expiresAt    time.Time // optional expiry (used when NXDOMAIN hosts were skipped so DNS is re-checked periodically)
}

// errNotModified is returned by openSource when the server answers a conditional request with 304.
var errNotModified = errors.New("source not modified")

// openSource returns a size-capped reader for the source's URL or uploaded file. When prev belongs to
// the same URL its validators are sent, and errNotModified is returned on HTTP 304. The returned
// fingerprint carries the response validators; its hash is filled in by the caller.
func (s *Service) openSource(ctx context.Context, kind sourceKind, row sourceRow, prev *sourceFingerprint) (io.ReadCloser, sourceFingerprint, error) {
	fp := sourceFingerprint{origin: row.SourceType + ":" + row.URL + row.FilePath}
	switch {
	case row.SourceType == "upload" && row.FilePath != "":
		full, err := s.resolveUpload(row.FilePath)
		if err != nil {
			return nil, fp, err
		}
		f, err := os.Open(full)
		if err != nil {
			return nil, fp, errors.New("uploaded file is missing; upload it again")
		}
		return readCloser{Reader: newCapReader(f, kind.maxBytes), Closer: f}, fp, nil
	case row.URL != "":
		if _, err := ValidateURL(row.URL); err != nil {
			return nil, fp, err
		}
		ctx = withStreamGuard(ctx, row.URL)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, row.URL, nil)
		if err != nil {
			return nil, fp, errors.New("invalid source url")
		}
		req.Header.Set("User-Agent", userAgent)
		if prev != nil && prev.origin == fp.origin {
			if prev.etag != "" {
				req.Header.Set("If-None-Match", prev.etag)
			}
			if prev.lastModified != "" {
				req.Header.Set("If-Modified-Since", prev.lastModified)
			}
		}
		resp, err := s.fetchClient.Do(req)
		if err != nil {
			return nil, fp, errors.New(redactErr(row.URL, err))
		}
		if resp.StatusCode == http.StatusNotModified && prev != nil {
			_ = resp.Body.Close()
			return nil, *prev, errNotModified
		}
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			_ = resp.Body.Close()
			return nil, fp, fmt.Errorf("fetch %s: upstream returned HTTP %d", RedactURL(row.URL), resp.StatusCode)
		}
		if resp.ContentLength > kind.maxBytes {
			_ = resp.Body.Close()
			return nil, fp, ErrTooLarge
		}
		fp.etag, fp.lastModified = resp.Header.Get("ETag"), resp.Header.Get("Last-Modified")
		return readCloser{Reader: newCapReader(resp.Body, kind.maxBytes), Closer: resp.Body}, fp, nil
	default:
		return nil, fp, errNoUsableSources
	}
}

// markUnchanged records a refresh that found the source identical to the last sync.
func (s *Service) markUnchanged(ctx context.Context, kind sourceKind, row sourceRow) (SyncResult, error) {
	now := nowStamp(s.now())
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if kind == playlistKind {
			// Parked channels still expire when the playlist itself never changes.
			if _, err := tx.ExecContext(ctx, `DELETE FROM iptv_channels WHERE playlist_id = ? AND missing_since != '' AND missing_since < ?`,
				row.ID, nowStamp(s.now().Add(-missingChannelGrace))); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE `+kind.table+` SET last_synced_at = ?, last_error = '', updated_at = ? WHERE id = ?`, now, now, row.ID)
		return err
	})
	if err != nil {
		return SyncResult{}, err
	}
	return SyncResult{ID: row.ID, Count: row.Count, SyncedAt: now, Unchanged: true}, nil
}

type readCloser struct {
	io.Reader
	io.Closer
}

func (s *Service) lockFor(key string) *sync.Mutex {
	s.lockMu.Lock()
	defer s.lockMu.Unlock()
	m := s.syncLocks[key]
	if m == nil {
		m = &sync.Mutex{}
		s.syncLocks[key] = m
	}
	return m
}

func (s *Service) recordSyncError(ctx context.Context, kind sourceKind, id int64, msg string) {
	if len(msg) > 500 {
		msg = msg[:500]
	}
	ctx = context.WithoutCancel(ctx)
	_ = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE `+kind.table+` SET last_error = ?, updated_at = ? WHERE id = ?`, msg, nowStamp(s.now()), id)
		return err
	})
}

// ── Playlists ────────────────────────────────────────────────────────────────

func playlistFromRow(r sourceRow) Playlist {
	return Playlist{sourceView: r.view(), ChannelCount: r.Count}
}
func epgFromRow(r sourceRow) EPGSource { return EPGSource{sourceView: r.view(), ProgramCount: r.Count} }

func (s *Service) ListPlaylists(ctx context.Context) ([]Playlist, error) {
	rows, err := s.listSources(ctx, playlistKind)
	if err != nil {
		return nil, err
	}
	out := make([]Playlist, 0, len(rows))
	for _, r := range rows {
		out = append(out, playlistFromRow(r))
	}
	return out, nil
}

func (s *Service) GetPlaylist(ctx context.Context, id int64) (Playlist, error) {
	r, err := s.getSource(ctx, playlistKind, id)
	return playlistFromRow(r), err
}

func (s *Service) CreatePlaylist(ctx context.Context, in SourceInput) (Playlist, error) {
	r, err := s.createSource(ctx, playlistKind, in)
	return playlistFromRow(r), err
}

func (s *Service) UpdatePlaylist(ctx context.Context, id int64, p SourcePatch) (Playlist, error) {
	r, err := s.updateSource(ctx, playlistKind, id, p)
	return playlistFromRow(r), err
}

func (s *Service) DeletePlaylist(ctx context.Context, id int64) error {
	return s.deleteSource(ctx, playlistKind, id)
}

type existingChannel struct {
	id           int64
	tvg          string
	key          string
	name         string
	kidSafe      bool   // approved for kids, itself or through a kid-safe failover channel
	flagged      bool   // favourite, hidden, kid-safe or a failover source: worth keeping through the grace period
	missingSince string // set while the channel is parked after vanishing from the playlist
	matched      bool
}

// newChannelRow is a playlist entry that matched no saved channel by tvg-id + name.
type newChannelRow struct {
	tvg, name, number, group, logo string
	streamURL                      string // as stored (encrypted when the vault is on)
	plainURL                       string
	sortOrder                      int
	shiftMinutes                   int
}

// matchRenamedChannels pairs unmatched playlist entries with unmatched saved channels that are evidently
// the same channel under a new name or tvg-id: the only one carrying that tvg-id, or else the only one
// with that stream URL, on both sides. Providers reuse links, so a link alone never hands a kid-safe
// channel to an entry with another name. The result maps an index in fresh to the saved channel it replaces.
func matchRenamedChannels(leftover []*existingChannel, urls map[int64]string, fresh []newChannelRow) map[int]*existingChannel {
	oldByTvg := map[string][]*existingChannel{}
	oldByURL := map[string][]*existingChannel{}
	for _, ec := range leftover {
		if k := strings.ToLower(ec.tvg); k != "" {
			oldByTvg[k] = append(oldByTvg[k], ec)
		}
		if u := urls[ec.id]; u != "" {
			oldByURL[u] = append(oldByURL[u], ec)
		}
	}
	newTvg := map[string]int{}
	newURL := map[string]int{}
	for _, r := range fresh {
		if k := strings.ToLower(r.tvg); k != "" {
			newTvg[k]++
		}
		newURL[r.plainURL]++
	}
	out := map[int]*existingChannel{}
	for i, r := range fresh {
		var hit *existingChannel
		if k := strings.ToLower(r.tvg); k != "" && newTvg[k] == 1 && len(oldByTvg[k]) == 1 && !oldByTvg[k][0].matched {
			hit = oldByTvg[k][0]
		} else if newURL[r.plainURL] == 1 && len(oldByURL[r.plainURL]) == 1 && !oldByURL[r.plainURL][0].matched {
			if old := oldByURL[r.plainURL][0]; !old.kidSafe || sameChannel(old, r) {
				hit = old
			}
		}
		if hit != nil {
			hit.matched = true
			out[i] = hit
		}
	}
	return out
}

// sameChannel reports whether a saved channel and a playlist entry share a guide id or a name.
func sameChannel(old *existingChannel, r newChannelRow) bool {
	if old.tvg != "" && strings.EqualFold(old.tvg, strings.TrimSpace(r.tvg)) {
		return true
	}
	n := NormalizeChannelName(old.name)
	return n != "" && n == NormalizeChannelName(r.name)
}

// resolveRelativeLink completes a link that has no scheme ("live/1.m3u8", "/logos/a.png") against
// the playlist's own address. Anything else is returned unchanged.
func resolveRelativeLink(base *url.URL, raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsAny(raw, " \\") {
		return raw
	}
	ref, err := url.Parse(raw)
	if err != nil || ref.Scheme != "" {
		return raw
	}
	return base.ResolveReference(ref).String()
}

func channelKey(tvgID, name string) string {
	return strings.ToLower(strings.TrimSpace(tvgID)) + "\x00" + strings.ToLower(strings.TrimSpace(name))
}

// SyncPlaylist fetches/reads and parses the playlist (plain or gzip), then upserts its channels.
// Per-channel enabled/kid_safe/is_favorite choices survive re-syncs: channels are matched by
// tvg-id + name, then by a unique tvg-id or stream URL so a provider-side rename keeps them too.
//
// A refresh that would remove most of the lineup fails with *ShrinkError and changes nothing;
// SyncPlaylistConfirmed applies it anyway.
func (s *Service) SyncPlaylist(ctx context.Context, id int64) (SyncResult, error) {
	return s.syncPlaylist(ctx, id, false)
}

// SyncPlaylistConfirmed syncs like SyncPlaylist but accepts a much smaller lineup.
func (s *Service) SyncPlaylistConfirmed(ctx context.Context, id int64) (SyncResult, error) {
	return s.syncPlaylist(ctx, id, true)
}

func (s *Service) syncPlaylist(ctx context.Context, id int64, allowShrink bool) (SyncResult, error) {
	mu := s.lockFor("playlist:" + strconv.FormatInt(id, 10))
	if !mu.TryLock() {
		return SyncResult{}, ErrSyncInProgress
	}
	defer s.forgetIfDeleted(ctx, playlistKind, id)
	defer mu.Unlock()

	row, err := s.getSource(ctx, playlistKind, id)
	if err != nil {
		return SyncResult{}, err
	}
	fpKey := "playlist:" + strconv.FormatInt(id, 10)
	var prev *sourceFingerprint
	if !allowShrink {
		s.attemptMu.Lock()
		if fp, ok := s.fingerprints[fpKey]; ok && (fp.expiresAt.IsZero() || s.now().Before(fp.expiresAt)) {
			prev = &fp
		}
		s.attemptMu.Unlock()
	}
	rc, fp, err := s.openSource(ctx, playlistKind, row, prev)
	if errors.Is(err, errNotModified) {
		return s.markUnchanged(ctx, playlistKind, row)
	}
	if err != nil {
		s.recordSyncError(ctx, playlistKind, id, err.Error())
		return SyncResult{}, &SyncError{Msg: err.Error()}
	}
	var parsed []ParsedChannel
	hasher := sha256.New()
	src, closeGzip, err := maybeGunzip(io.TeeReader(rc, hasher), MaxPlaylistBytes)
	if err == nil {
		parsed, err = ParseM3U(src)
		closeGzip()
	}
	_ = rc.Close()
	if err == nil {
		hasher.Sum(fp.hash[:0])
		if prev != nil && prev.origin == fp.origin && prev.hash == fp.hash {
			return s.markUnchanged(ctx, playlistKind, row)
		}
	}
	if err != nil {
		msg := "parse playlist: " + redactErr(row.URL, err)
		s.recordSyncError(ctx, playlistKind, id, msg)
		return SyncResult{}, &SyncError{Msg: msg}
	}

	// Public remote playlists must not smuggle loopback/LAN channel URLs into the channel table.
	// Use the latched playlistIsPublic check so DNS rebinding cannot downgrade a public source.
	playlistIsPublic := s.playlistIsPublic(ctx, id)

	// Entries without a scheme are links next to the playlist, as players read them.
	if base, perr := url.Parse(strings.TrimSpace(row.URL)); perr == nil && row.URL != "" && base.Host != "" {
		for i := range parsed {
			parsed[i].StreamURL = resolveRelativeLink(base, parsed[i].StreamURL)
			parsed[i].LogoURL = resolveRelativeLink(base, parsed[i].LogoURL)
		}
	}

	filterCtx, filterCancel := context.WithTimeout(ctx, 15*time.Second)
	defer filterCancel()
	type hostCheckOutcome uint8
	const (
		hostAllowed hostCheckOutcome = iota
		hostBlockedPrivate
		hostNotFound
		hostUnresolvedTransient
		hostUnresolvedBudget
	)
	hostCheckCache := map[string]hostCheckOutcome{}
	unresolvedKeys := map[string]bool{}
	anyTransientUnresolved := false
	anyNotFound := false
	anyUnresolved := false
	dnsLookups := 0

	res := SyncResult{ID: id}
	valid := parsed[:0]
	for _, ch := range parsed {
		cleanURL, err := ValidateURL(ch.StreamURL)
		if err != nil {
			res.Skipped++
			continue
		}
		if playlistIsPublic {
			cu, perr := url.Parse(cleanURL)
			if perr != nil || cu.Hostname() == "" {
				res.Skipped++
				continue
			}
			hostKey := strings.ToLower(strings.TrimSuffix(cu.Hostname(), "."))
			outcome, seen := hostCheckCache[hostKey]
			if !seen {
				if net.ParseIP(hostKey) != nil {
					if hostIsPrivate(filterCtx, hostKey) {
						outcome = hostBlockedPrivate
					} else {
						outcome = hostAllowed
					}
				} else if dnsLookups >= maxSyncPublicHostLookups || filterCtx.Err() != nil {
					// Fail closed once the per-sync DNS budget or deadline is reached so a
					// playlist with thousands of slow-answering hosts cannot stall syncs.
					outcome = hostUnresolvedBudget
				} else {
					dnsLookups++
					cls := classifyHost(filterCtx, hostKey)
					switch {
					case cls.notFound:
						// NXDOMAIN: prune dead channels and cache the playlist fingerprint
						// with a 6h TTL so temporary resolver glitches still recover.
						outcome = hostNotFound
					case !cls.resolved:
						outcome = hostUnresolvedTransient
					case cls.anyPrivate:
						outcome = hostBlockedPrivate
					default:
						outcome = hostAllowed
					}
				}
				hostCheckCache[hostKey] = outcome
			}
			if outcome == hostBlockedPrivate {
				res.Skipped++
				continue
			}
			if outcome == hostNotFound {
				anyNotFound = true
				res.Skipped++
				continue
			}
			if outcome == hostUnresolvedTransient || outcome == hostUnresolvedBudget {
				anyUnresolved = true
				if outcome == hostUnresolvedTransient {
					anyTransientUnresolved = true
				}
				unresolvedKeys[channelKey(truncate(ch.TvgID, 300), truncate(ch.Name, 300))] = true
				res.Skipped++
				continue
			}
		}
		valid = append(valid, ch)
	}
	if len(valid) == 0 {
		msg := "playlist has no http(s) stream entries"
		if anyUnresolved {
			msg = "playlist channel hosts could not be resolved — will retry on next sync"
		}
		s.recordSyncError(ctx, playlistKind, id, msg)
		return SyncResult{}, &SyncError{Msg: msg}
	}

	now := nowStamp(s.now())
	err = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		existing := map[string][]*existingChannel{}
		var all []*existingChannel
		rows, err := tx.QueryContext(ctx,
			`SELECT id, tvg_id, name, (is_favorite = 1 OR enabled = 0 OR kid_safe = 1
			          OR EXISTS (SELECT 1 FROM iptv_logical_sources ls WHERE ls.channel_id = iptv_channels.id)),
			        (kid_safe = 1 OR EXISTS (SELECT 1 FROM iptv_logical_sources ls JOIN iptv_logical_channels lc ON lc.id = ls.logical_channel_id
			                                 WHERE ls.channel_id = iptv_channels.id AND lc.kid_safe = 1)),
			        missing_since
			 FROM iptv_channels WHERE playlist_id = ? ORDER BY sort_order, id`, id)
		if err != nil {
			return err
		}
		for rows.Next() {
			var ec existingChannel
			var tvg, name string
			if err := rows.Scan(&ec.id, &tvg, &name, &ec.flagged, &ec.kidSafe, &ec.missingSince); err != nil {
				_ = rows.Close()
				return err
			}
			ec.tvg = strings.TrimSpace(tvg)
			ec.key = channelKey(tvg, name)
			ec.name = name
			p := &ec
			existing[ec.key] = append(existing[ec.key], p)
			all = append(all, p)
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}

		upd, err := tx.PrepareContext(ctx, `UPDATE iptv_channels SET tvg_id = ?, name = ?, number = ?, group_title = ?, logo_url = ?, stream_url = ?, sort_order = ?, guide_shift_minutes = ?, updated_at = ?, missing_since = '' WHERE id = ?`)
		if err != nil {
			return err
		}
		defer upd.Close()

		var toInsert []newChannelRow

		for i, ch := range valid {
			name := truncate(ch.Name, 300)
			tvg := truncate(ch.TvgID, 300)
			logo := safeLogoURL(ch.LogoURL)
			if logoLeaksCredentials(logo, row.URL, ch.StreamURL) {
				logo = ""
			}
			key := channelKey(tvg, name)
			if list := existing[key]; len(list) > 0 {
				ec := list[0]
				existing[key] = list[1:]
				ec.matched = true
				if _, err := upd.ExecContext(ctx, tvg, name, truncate(ch.Number, 32), truncate(ch.GroupTitle, 200), logo, s.db.EncryptSecret("iptv.stream_url", ch.StreamURL), i, ch.ShiftMinutes, now, ec.id); err != nil {
					return err
				}
				res.Updated++
				continue
			}
			toInsert = append(toInsert, newChannelRow{
				tvg: tvg, name: name, number: truncate(ch.Number, 32), group: truncate(ch.GroupTitle, 200),
				logo: logo, streamURL: s.db.EncryptSecret("iptv.stream_url", ch.StreamURL), plainURL: ch.StreamURL, sortOrder: i,
				shiftMinutes: ch.ShiftMinutes,
			})
		}
		if len(toInsert) > 0 && res.Updated < len(all) {
			var leftover []*existingChannel
			urls := map[int64]string{}
			for _, ec := range all {
				if !ec.matched {
					leftover = append(leftover, ec)
					urls[ec.id] = ""
				}
			}
			urlRows, err := tx.QueryContext(ctx, `SELECT id, stream_url FROM iptv_channels WHERE playlist_id = ?`, id)
			if err != nil {
				return err
			}
			for urlRows.Next() {
				var cid int64
				var stored string
				if err := urlRows.Scan(&cid, &stored); err != nil {
					_ = urlRows.Close()
					return err
				}
				if _, want := urls[cid]; want {
					urls[cid] = s.db.MustDecryptSecret("iptv.stream_url", stored)
				}
			}
			_ = urlRows.Close()
			if err := urlRows.Err(); err != nil {
				return err
			}
			renamed := matchRenamedChannels(leftover, urls, toInsert)
			added := toInsert[:0]
			for i, r := range toInsert {
				ec := renamed[i]
				if ec == nil {
					added = append(added, r)
					continue
				}
				if _, err := upd.ExecContext(ctx, r.tvg, r.name, r.number, r.group, r.logo, r.streamURL, r.sortOrder, r.shiftMinutes, now, ec.id); err != nil {
					return err
				}
				res.Updated++
			}
			toInsert = added
		}
		if len(toInsert) > 0 {
			const chanBatchSize = 100
			var fullStmt *sql.Stmt
			if len(toInsert) >= chanBatchSize {
				fullStmt, err = tx.PrepareContext(ctx, buildMultiInsertSQL(
					`INSERT INTO iptv_channels (playlist_id, tvg_id, name, number, group_title, logo_url, stream_url, enabled, kid_safe, sort_order, guide_shift_minutes, updated_at) VALUES `,
					`(?, ?, ?, ?, ?, ?, ?, 1, 0, ?, ?, ?)`,
					chanBatchSize,
				))
				if err != nil {
					return err
				}
				defer fullStmt.Close()
			}
			args := make([]any, 0, chanBatchSize*10)
			for start := 0; start < len(toInsert); start += chanBatchSize {
				end := start + chanBatchSize
				if end > len(toInsert) {
					end = len(toInsert)
				}
				chunk := toInsert[start:end]
				args = args[:0]
				for _, r := range chunk {
					args = append(args, id, r.tvg, r.name, r.number, r.group, r.logo, r.streamURL, r.sortOrder, r.shiftMinutes, now)
				}
				if len(chunk) == chanBatchSize && fullStmt != nil {
					if _, err := fullStmt.ExecContext(ctx, args...); err != nil {
						return err
					}
				} else {
					q := buildMultiInsertSQL(
						`INSERT INTO iptv_channels (playlist_id, tvg_id, name, number, group_title, logo_url, stream_url, enabled, kid_safe, sort_order, guide_shift_minutes, updated_at) VALUES `,
						`(?, ?, ?, ?, ?, ?, ?, 1, 0, ?, ?, ?)`,
						len(chunk),
					)
					if _, err := tx.ExecContext(ctx, q, args...); err != nil {
						return err
					}
				}
				res.Added += len(chunk)
			}
		}
		saved, vanished := 0, 0
		for _, ec := range all {
			if ec.missingSince == "" {
				saved++
				if !ec.matched && !unresolvedKeys[ec.key] {
					vanished++
				}
			}
		}
		if !allowShrink && saved >= shrinkGuardMinChannels && vanished*2 > saved {
			return &ShrinkError{Saved: saved, Received: len(valid), WouldRemove: vanished}
		}
		graceCutoff := nowStamp(s.now().Add(-missingChannelGrace))
		keptUnresolved := 0
		for _, ec := range all {
			if ec.matched {
				continue
			}
			// Keep already-saved channels whose host temporarily failed DNS resolution so a
			// transient DNS hiccup does not delete working channels from the lineup.
			if unresolvedKeys[ec.key] {
				if ec.missingSince == "" {
					keptUnresolved++
				}
				continue
			}
			switch {
			case ec.missingSince == "" && ec.flagged:
				if _, err := tx.ExecContext(ctx, `UPDATE iptv_channels SET missing_since = ? WHERE id = ?`, now, ec.id); err != nil {
					return err
				}
				res.Removed++
			case ec.missingSince == "" || ec.missingSince < graceCutoff:
				if _, err := tx.ExecContext(ctx, `DELETE FROM iptv_channels WHERE id = ?`, ec.id); err != nil {
					return err
				}
				if ec.missingSince == "" {
					res.Removed++
				}
			}
		}
		res.Count = len(valid) + keptUnresolved
		_, err = tx.ExecContext(ctx, `UPDATE iptv_playlists SET last_synced_at = ?, last_error = '', channel_count = ?, updated_at = ? WHERE id = ?`, now, res.Count, now, id)
		return err
	})
	var shrink *ShrinkError
	if errors.As(err, &shrink) {
		s.recordSyncError(ctx, playlistKind, id, shrink.Error())
		return SyncResult{}, shrink
	}
	if err != nil {
		return SyncResult{}, err
	}
	// Cache the playlist fingerprint unless a transient DNS error occurred. When NXDOMAIN
	// or DNS-budget-skipped hosts were omitted, cache with a 6h TTL so large/dead playlists
	// do not trigger hourly full DB rewrites while still recovering automatically.
	s.attemptMu.Lock()
	switch {
	case anyTransientUnresolved:
		delete(s.fingerprints, fpKey)
	case anyNotFound || anyUnresolved:
		fp.expiresAt = s.now().Add(6 * time.Hour)
		s.fingerprints[fpKey] = fp
	default:
		s.fingerprints[fpKey] = fp
	}
	s.attemptMu.Unlock()
	res.SyncedAt = now
	return res, nil
}
