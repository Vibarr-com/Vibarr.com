package api

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/exchange"
	"github.com/vibarr/vibarr/internal/library"
	"github.com/vibarr/vibarr/internal/player"
)

const (
	watchIndexMetaFingerprintKey   = "watch_index_fingerprint"
	watchIndexMetaGenKey           = "watch_index_gen"
	maxWatchMissEntries            = 4096
	watchMissTTL                   = 30 * time.Second
	watchAsyncDiskRefreshPeriod    = 60 * time.Second
	watchPeerIndexRefreshPeriod    = 60 * time.Second
	watchInitialSyncGraceWindow    = 1500 * time.Millisecond
	watchStaleSyncGraceWindow      = 500 * time.Millisecond
	watchPreIndexLookupGraceWindow = 250 * time.Millisecond
)

// Package-level seams so tests can inject transient SafeResolve/os.Stat errors without modifying disk.
var (
	watchResolveHook = player.SafeResolve
	watchStatHook    = os.Stat
)

// WatchPersistedHits returns how many cold playback lookups resolved directly via watch_media_index.
func (s *Server) WatchPersistedHits() int64 {
	return s.watchPersistedHits.Load()
}

// WatchRebuildCount returns how many full watch_media_index rebuilds have started on this Server.
func (s *Server) WatchRebuildCount() int64 {
	return s.watchRebuildCount.Load()
}

// loadWatchIndexGen hydrates the monotonic mutation generation from schema_meta once per process
// so restarts retain invalidation history without forcing unnecessary rebuilds.
func (s *Server) loadWatchIndexGen(ctx context.Context) int64 {
	if s.watchIndexGenLoaded.Load() || s.db == nil {
		return s.watchIndexGen.Load()
	}
	var raw string
	if err := s.db.ReadMain().QueryRowContext(ctx,
		"SELECT COALESCE((SELECT value FROM schema_meta WHERE key = ?), '')",
		watchIndexMetaGenKey,
	).Scan(&raw); err == nil {
		if parsed, perr := strconv.ParseInt(strings.TrimSpace(raw), 10, 64); perr == nil && parsed > 0 {
			for {
				cur := s.watchIndexGen.Load()
				if cur >= parsed || s.watchIndexGen.CompareAndSwap(cur, parsed) {
					break
				}
			}
		}
		s.watchIndexGenLoaded.Store(true)
	}
	return s.watchIndexGen.Load()
}

// invalidateWatchIndex clears in-memory caches and bumps the persisted O(1) mutation generation
// counter. It intentionally preserves watch_index_fingerprint so isWatchIndexPopulated remains
// true for unknown-ID boundedness while ensureWatchMediaIndex detects the generation mismatch.
func (s *Server) invalidateWatchIndex() {
	if s.db != nil && !s.watchIndexGenLoaded.Load() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_ = s.loadWatchIndexGen(ctx)
		cancel()
	}
	// Dropped first, so a list built for the new generation never starts from an old walk.
	forgetShuffleScans()
	newGen := s.watchIndexGen.Add(1)

	s.watchIDMu.Lock()
	clear(s.watchIDIndex)
	s.watchIDMu.Unlock()

	s.watchMissMu.Lock()
	clear(s.watchMissCache)
	s.watchMissMu.Unlock()

	s.watchIndexMu.Lock()
	s.watchIndexFingerprint = ""
	s.watchIndexContentHash = ""
	s.watchIndexMainDir = ""
	s.watchIndexMainRootID = ""
	s.watchIndexRootDirs = nil
	s.watchIndexSyncedAt = time.Time{}
	s.watchIndexLastDiskSync = time.Time{}
	s.watchIndexMu.Unlock()

	if s.db != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx,
				"INSERT INTO schema_meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value",
				watchIndexMetaGenKey, strconv.FormatInt(newGen, 10),
			)
			return err
		})
	}
}

func (s *Server) isWatchMissCached(itemID string) bool {
	if itemID == "" {
		return false
	}
	s.watchMissMu.Lock()
	defer s.watchMissMu.Unlock()
	exp, ok := s.watchMissCache[itemID]
	if !ok {
		return false
	}
	if time.Now().After(exp) {
		delete(s.watchMissCache, itemID)
		return false
	}
	return true
}

func (s *Server) recordWatchMiss(itemID string) {
	if itemID == "" {
		return
	}
	s.watchMissMu.Lock()
	if s.watchMissCache == nil {
		s.watchMissCache = make(map[string]time.Time, 64)
	}
	if len(s.watchMissCache) >= maxWatchMissEntries {
		clear(s.watchMissCache)
	}
	s.watchMissCache[itemID] = time.Now().Add(watchMissTTL)
	s.watchMissMu.Unlock()
}

func (s *Server) clearWatchMiss(itemID string) {
	if itemID == "" {
		return
	}
	s.watchMissMu.Lock()
	delete(s.watchMissCache, itemID)
	s.watchMissMu.Unlock()
}

// isWatchIndexPopulated reports in O(1) whether watch_media_index has been synchronized at least once.
func (s *Server) isWatchIndexPopulated(ctx context.Context) bool {
	s.watchIndexMu.Lock()
	warm := !s.watchIndexSyncedAt.IsZero()
	s.watchIndexMu.Unlock()
	if warm {
		return true
	}
	if s.db == nil {
		return false
	}
	var savedFP string
	err := s.db.ReadMain().QueryRowContext(ctx,
		"SELECT COALESCE((SELECT value FROM schema_meta WHERE key = ?), '')",
		watchIndexMetaFingerprintKey,
	).Scan(&savedFP)
	return err == nil && savedFP != ""
}

// lookupPersistedWatchTarget performs an O(1) PRIMARY KEY lookup in watch_media_index so cold
// playback requests after restart or cache eviction never scan media tables or walk the filesystem.
func (s *Server) lookupPersistedWatchTarget(ctx context.Context, itemID string) (rootID, relPath string, ok bool) {
	if itemID == "" || s.db == nil {
		return "", "", false
	}
	err := s.db.ReadMain().QueryRowContext(ctx,
		"SELECT root_id, rel_path FROM watch_media_index WHERE opaque_id = ? LIMIT 1",
		itemID,
	).Scan(&rootID, &relPath)
	if err != nil {
		return "", "", false
	}
	norm := normalizeRelPath(relPath)
	if norm == "" {
		return "", "", false
	}
	s.watchPersistedHits.Add(1)
	return strings.TrimSpace(rootID), norm, true
}

// lookupExactCatalogTitleID returns the exact cataloged title_id for (rootID, relPath) from
// slots, episodes, or channel_items (never folder fallback) so restricted viewers only see
// explicitly allowlisted catalog entries.
func (s *Server) lookupExactCatalogTitleID(ctx context.Context, rootID, mainRootID, relPath string) int64 {
	if s.db == nil || relPath == "" {
		return 0
	}
	norm := normalizeRelPath(relPath)
	isMain := strings.TrimSpace(rootID) == "" || strings.TrimSpace(rootID) == mainRootID
	var tid int64
	if isMain {
		if err := s.db.ReadMain().QueryRowContext(ctx,
			"SELECT title_id FROM channel_items WHERE file_path = ? AND title_id > 0 LIMIT 1", norm,
		).Scan(&tid); err == nil && tid > 0 {
			return tid
		}
		for _, tbl := range []string{"slots", "episodes"} {
			q := "SELECT x.title_id FROM " + tbl + " x WHERE x.file_path = ? AND " + library.OnMainRootSQL("x") + " LIMIT 1"
			if err := s.db.ReadMain().QueryRowContext(ctx, q, norm).Scan(&tid); err == nil && tid > 0 {
				return tid
			}
		}
		return 0
	}
	for _, tbl := range []string{"slots", "episodes"} {
		q := "SELECT x.title_id FROM " + tbl + " x WHERE x.file_path = ? AND " + library.EffectiveRootSQL("x") + " = ? LIMIT 1"
		if err := s.db.ReadMain().QueryRowContext(ctx, q, norm, strings.TrimSpace(rootID)).Scan(&tid); err == nil && tid > 0 {
			return tid
		}
	}
	return 0
}

// upsertPersistedWatchTarget records a single resolved playback item in watch_media_index so future
// cold lookups after restart hit the PRIMARY KEY index directly.
func (s *Server) upsertPersistedWatchTarget(ctx context.Context, itemID, rootID string, mf player.MediaFile) {
	if itemID == "" || mf.RelPath == "" || s.db == nil {
		return
	}
	s.clearWatchMiss(itemID)
	subsJSON, _ := json.Marshal(mf.Subtitles)
	if len(subsJSON) == 0 {
		subsJSON = []byte("[]")
	}
	name := mf.Name
	if name == "" {
		name = filepath.Base(mf.RelPath)
	}
	title := mf.Title
	if title == "" {
		title = strings.TrimSuffix(name, filepath.Ext(name))
	}
	mt := "movie"
	if mf.MediaType == "tv" {
		mt = "tv"
	}
	cleanRoot := strings.TrimSpace(rootID)
	normRel := normalizeRelPath(mf.RelPath)
	mainRootID := ""
	if s.library != nil {
		if mr, err := s.library.MainRoot(ctx); err == nil {
			mainRootID = string(mr.ID)
		}
	}
	catalogTID := s.lookupExactCatalogTitleID(ctx, cleanRoot, mainRootID, normRel)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_ = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		// Remove any stale opaque_id for the same (root_id, rel_path) and adjust counts atomically.
		var staleIDs []string
		if srows, serr := tx.QueryContext(ctx,
			"SELECT opaque_id FROM watch_media_index WHERE root_id = ? AND rel_path = ? AND opaque_id <> ?",
			cleanRoot, normRel, itemID,
		); serr == nil {
			for srows.Next() {
				var sid string
				if srows.Scan(&sid) == nil && sid != "" {
					staleIDs = append(staleIDs, sid)
				}
			}
			_ = srows.Close()
		}
		for _, sid := range staleIDs {
			if _, err := deleteWatchIndexRowTx(ctx, tx, sid); err != nil {
				return err
			}
		}
		var existed int
		_ = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM watch_media_index WHERE opaque_id = ?)", itemID).Scan(&existed)
		sortName := strings.ToLower(name)
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO watch_media_index
				(opaque_id, root_id, rel_path, name, sort_name, media_type, title, year, poster_url, overview,
				 season, episode, episode_name, size_bytes, ext, subtitles_json, title_id, episode_id, catalog_title_id, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(opaque_id) DO UPDATE SET
				root_id = excluded.root_id,
				rel_path = excluded.rel_path,
				name = excluded.name,
				sort_name = excluded.sort_name,
				size_bytes = excluded.size_bytes,
				ext = excluded.ext,
				subtitles_json = excluded.subtitles_json,
				catalog_title_id = excluded.catalog_title_id,
				updated_at = excluded.updated_at`,
			itemID, cleanRoot, normRel, name, sortName,
			mt, title, mf.Year, mf.PosterURL, mf.Overview, mf.Season, mf.Episode, mf.EpisodeName,
			mf.SizeBytes, mf.Ext, string(subsJSON), mf.TitleID, 0, catalogTID, now,
		); err != nil {
			return err
		}
		if existed == 0 {
			if err := adjustWatchIndexCountTx(ctx, tx, "all", 1); err != nil {
				return err
			}
		}
		return syncWatchViewerForItemTx(ctx, tx, itemID, sortName, catalogTID)
	})
}

// computeWatchIndexFingerprint computes an O(1) structural fingerprint using only configured root
// metadata, the monotonic mutation generation, and the item HMAC key probe (ZERO multi-table scans).
func (s *Server) computeWatchIndexFingerprint(ctx context.Context, mainDir string, roots []library.RootFolder, hashItemID func(string) string) string {
	gen := s.loadWatchIndexGen(ctx)
	h := sha256.New()
	fmt.Fprintf(h, "main=%s;gen=%d;", filepath.Clean(strings.TrimSpace(mainDir)), gen)
	for _, lr := range roots {
		fmt.Fprintf(h, "r=%s|%s|%v|%d;", lr.ID, filepath.Clean(strings.TrimSpace(lr.Path)), lr.IsMain, lr.Revision)
	}
	if hashItemID != nil {
		fmt.Fprintf(h, "hk=%s;", hashItemID("watch-index-key-probe"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// triggerWatchIndexRefresh launches at most one coalesced background rebuild. Concurrent callers
// share the returned done channel; when bypassCooldown is false, refreshes are strictly rate-limited
// to at most once per watchAsyncDiskRefreshPeriod (60s) across all callers (browse, deletions, misses).
func (s *Server) triggerWatchIndexRefresh(mainDir string, bypassCooldown bool) (<-chan struct{}, bool) {
	cleanMain := filepath.Clean(strings.TrimSpace(mainDir))
	if cleanMain == "" || cleanMain == "." {
		return nil, false
	}
	now := time.Now()
	s.watchIndexMu.Lock()
	if s.watchIndexRefreshDone != nil {
		ch := s.watchIndexRefreshDone
		s.watchIndexMu.Unlock()
		return ch, false
	}
	if !bypassCooldown && !s.watchIndexLastAsyncAt.IsZero() && now.Sub(s.watchIndexLastAsyncAt) < watchAsyncDiskRefreshPeriod {
		s.watchIndexMu.Unlock()
		return nil, false
	}
	ch := make(chan struct{})
	s.watchIndexRefreshDone = ch
	if !bypassCooldown {
		s.watchIndexLastAsyncAt = now
	}
	s.watchIndexMu.Unlock()

	baseCtx, ok := s.registerAsyncWork()
	if !ok {
		s.watchIndexMu.Lock()
		if s.watchIndexRefreshDone == ch {
			s.watchIndexRefreshDone = nil
		}
		s.watchIndexMu.Unlock()
		close(ch)
		return nil, false
	}
	go func() {
		defer s.tvSyncWG.Done()
		defer func() {
			s.watchIndexMu.Lock()
			if s.watchIndexRefreshDone == ch {
				s.watchIndexRefreshDone = nil
			}
			s.watchIndexMu.Unlock()
			close(ch)
		}()
		ctx, cancel := context.WithTimeout(baseCtx, 10*time.Minute)
		defer cancel()
		_, _, _ = s.rebuildWatchMediaIndex(ctx, cleanMain, true)
	}()
	return ch, true
}

// waitWatchRefreshGrace waits up to grace (or ctx cancellation) for a coalesced background refresh
// to finish. Returns true if the refresh completed within the bounded grace window.
func waitWatchRefreshGrace(ctx context.Context, doneCh <-chan struct{}, grace time.Duration) bool {
	if doneCh == nil {
		return false
	}
	timer := time.NewTimer(grace)
	defer timer.Stop()
	select {
	case <-doneCh:
		return true
	case <-ctx.Done():
		return false
	case <-timer.C:
		return false
	}
}

// ensureWatchMediaIndex keeps watch_media_index synchronized with O(1) warm checks and bounded
// coalesced background refreshes so ordinary browsing never stalls on a full-library walk.
// Only explicit owner ?refresh=1 runs a full synchronous rebuild.
func (s *Server) ensureWatchMediaIndex(ctx context.Context, mainDir string, forceRefresh bool) (string, map[string]string, error) {
	cleanMain := filepath.Clean(strings.TrimSpace(mainDir))
	if cleanMain == "" || cleanMain == "." {
		return "", map[string]string{}, nil
	}

	if forceRefresh {
		return s.rebuildWatchMediaIndex(ctx, cleanMain, true)
	}

	s.watchIndexMu.Lock()
	if s.watchIndexMainDir == cleanMain && !s.watchIndexSyncedAt.IsZero() && s.watchIndexRootDirs != nil {
		needAsyncDisk := time.Since(s.watchIndexLastDiskSync) >= watchAsyncDiskRefreshPeriod
		mainRootID := s.watchIndexMainRootID
		cp := make(map[string]string, len(s.watchIndexRootDirs))
		for k, v := range s.watchIndexRootDirs {
			cp[k] = v
		}
		s.watchIndexMu.Unlock()
		if needAsyncDisk {
			_, _ = s.triggerWatchIndexRefresh(cleanMain, false)
		}
		return mainRootID, cp, nil
	}
	s.watchIndexMu.Unlock()

	mainRootID, rootDirs, allRoots := s.loadWatchRoots(ctx, cleanMain)
	hashItemID, err := s.exchange.NewItemIDHasher(ctx)
	if err != nil {
		return mainRootID, rootDirs, err
	}
	fp := s.computeWatchIndexFingerprint(ctx, cleanMain, allRoots, hashItemID)
	var savedFP string
	if err := s.db.ReadMain().QueryRowContext(ctx,
		"SELECT COALESCE((SELECT value FROM schema_meta WHERE key = ?), '')",
		watchIndexMetaFingerprintKey,
	).Scan(&savedFP); err == nil && savedFP != "" && savedFP == fp {
		s.watchIndexMu.Lock()
		s.watchIndexFingerprint = fp
		s.watchIndexMainDir = cleanMain
		s.watchIndexMainRootID = mainRootID
		s.watchIndexRootDirs = rootDirs
		s.watchIndexSyncedAt = time.Now()
		if s.watchIndexLastDiskSync.IsZero() {
			s.watchIndexLastDiskSync = time.Now()
		}
		s.watchIndexMu.Unlock()
		cp := make(map[string]string, len(rootDirs))
		for k, v := range rootDirs {
			cp[k] = v
		}
		return mainRootID, cp, nil
	}

	// Coalesce initial build or post-invalidation rebuild into bounded background work with a short
	// grace window so small/medium libraries return fresh data immediately while huge libraries
	// never stall ordinary browsing requests.
	grace := watchStaleSyncGraceWindow
	if savedFP == "" {
		grace = watchInitialSyncGraceWindow
	}
	doneCh, _ := s.triggerWatchIndexRefresh(cleanMain, true)
	waitWatchRefreshGrace(ctx, doneCh, grace)

	cp := make(map[string]string, len(rootDirs))
	for k, v := range rootDirs {
		cp[k] = v
	}
	return mainRootID, cp, nil
}

func (s *Server) loadWatchRoots(ctx context.Context, cleanMain string) (string, map[string]string, []library.RootFolder) {
	mainRootID := ""
	rootDirs := map[string]string{"": cleanMain}
	var allRoots []library.RootFolder
	if s.library != nil {
		if roots, err := s.library.ListRoots(ctx); err == nil {
			allRoots = roots
			for _, lr := range roots {
				if lr.IsMain {
					mainRootID = string(lr.ID)
					rootDirs[mainRootID] = cleanMain
					continue
				}
				rootDirs[string(lr.ID)] = lr.Path
			}
		}
	}
	return mainRootID, rootDirs, allRoots
}

// loadExactCatalogTitleMap returns a map from "<normRoot>\x00<normRelPath>" to exact cataloged
// title_id (matching slots, episodes, and main-root channel_items without folder heuristics).
func (s *Server) loadExactCatalogTitleMap(ctx context.Context, mainRootID string) map[string]int64 {
	out := map[string]int64{}
	if s.db == nil {
		return out
	}
	normRoot := func(rid string) string {
		rid = strings.TrimSpace(rid)
		if rid == "" || rid == mainRootID {
			return ""
		}
		return rid
	}
	for _, tbl := range []string{"slots", "episodes"} {
		q := "SELECT x.title_id, x.file_path, COALESCE(NULLIF(x.root_id, ''), (SELECT tl.root_id FROM title_locations tl WHERE tl.title_id = x.title_id), '') FROM " + tbl + " x WHERE x.file_path != ''"
		if rows, err := s.db.ReadMain().QueryContext(ctx, q); err == nil {
			for rows.Next() {
				var tid int64
				var fp, rid string
				if rows.Scan(&tid, &fp, &rid) == nil && tid > 0 {
					norm := normalizeRelPath(fp)
					if norm != "" {
						out[normRoot(rid)+"\x00"+norm] = tid
					}
				}
			}
			_ = rows.Close()
		}
	}
	if rows, err := s.db.ReadMain().QueryContext(ctx,
		"SELECT title_id, file_path FROM channel_items WHERE file_path != '' AND title_id > 0",
	); err == nil {
		for rows.Next() {
			var tid int64
			var fp string
			if rows.Scan(&tid, &fp) == nil && tid > 0 {
				norm := normalizeRelPath(fp)
				if norm != "" {
					out["\x00"+norm] = tid
				}
			}
		}
		_ = rows.Close()
	}
	return out
}

func (s *Server) rebuildWatchMediaIndex(ctx context.Context, cleanMain string, force bool) (string, map[string]string, error) {
	s.watchRebuildMu.Lock()
	defer s.watchRebuildMu.Unlock()

	genStart := s.loadWatchIndexGen(ctx)
	mainRootID, rootDirs, allRoots := s.loadWatchRoots(ctx, cleanMain)
	hashItemID, err := s.exchange.NewItemIDHasher(ctx)
	if err != nil {
		return mainRootID, rootDirs, err
	}
	fp := s.computeWatchIndexFingerprint(ctx, cleanMain, allRoots, hashItemID)

	// Coalesce concurrent callers waiting on watchRebuildMu if a prior rebuild already matched fp.
	if !force {
		s.watchIndexMu.Lock()
		if s.watchIndexMainDir == cleanMain && s.watchIndexFingerprint == fp && !s.watchIndexSyncedAt.IsZero() && s.watchIndexRootDirs != nil {
			mr := s.watchIndexMainRootID
			cp := make(map[string]string, len(s.watchIndexRootDirs))
			for k, v := range s.watchIndexRootDirs {
				cp[k] = v
			}
			s.watchIndexMu.Unlock()
			return mr, cp, nil
		}
		s.watchIndexMu.Unlock()
	}

	s.watchRebuildCount.Add(1)

	// Walk filesystem and enrich metadata OUTSIDE watchIndexMu and OUTSIDE WriteMain so
	// concurrent catalog readers and database writers are never blocked during traversal.
	eligiblePred := func(rel string) bool { return !isPlayerSamplePath(rel) }
	files, mainComplete, err := player.ScanLibraryChecked(cleanMain, -1, eligiblePred)
	if err != nil {
		return mainRootID, rootDirs, err
	}
	if !mainComplete {
		// Preserve persisted index when the main library root is unavailable or returns walk I/O errors.
		cp := make(map[string]string, len(rootDirs))
		for k, v := range rootDirs {
			cp[k] = v
		}
		return mainRootID, cp, nil
	}
	for i := range files {
		files[i].RootID = mainRootID
	}
	preservedRootIDs := map[string]bool{}
	for _, lr := range allRoots {
		if lr.IsMain {
			continue
		}
		if ctx.Err() != nil {
			return mainRootID, rootDirs, ctx.Err()
		}
		rid := string(lr.ID)
		if s.library != nil && !s.library.VerifyRootMounted(ctx, rid, lr.Path) {
			preservedRootIDs[rid] = true
			continue
		}
		more, secComplete, serr := player.ScanLibraryChecked(lr.Path, -1, eligiblePred)
		if serr != nil || !secComplete {
			preservedRootIDs[rid] = true
			continue
		}
		for i := range more {
			more[i].RootID = rid
		}
		files = append(files, more...)
	}
	if ctx.Err() != nil {
		return mainRootID, rootDirs, ctx.Err()
	}

	files = s.enrichPlayerFiles(ctx, nil, files)
	exactCatalogTitles := s.loadExactCatalogTitleMap(ctx, mainRootID)

	type idxRow struct {
		opaqueID, rootID, relPath, name, sortName, mediaType, title, posterURL, overview, episodeName, ext, subsJSON string
		year, season, episode                                                                                        int
		sizeBytes, titleID, catalogTitleID                                                                           int64
	}
	rows := make([]idxRow, 0, len(files))
	seen := make(map[string]struct{}, len(files))
	for _, f := range files {
		if f.IsSample || isPlayerSamplePath(f.RelPath) {
			continue
		}
		isSecondary := f.RootID != "" && f.RootID != mainRootID
		hashInput := f.RelPath
		normRootScope := ""
		if isSecondary {
			hashInput = f.RootID + "\x00" + f.RelPath
			normRootScope = f.RootID
		}
		itemID := hashItemID(hashInput)
		if _, dup := seen[itemID]; dup {
			continue
		}
		seen[itemID] = struct{}{}
		subsJSON, _ := json.Marshal(f.Subtitles)
		if len(subsJSON) == 0 {
			subsJSON = []byte("[]")
		}
		title := f.Title
		if title == "" {
			title = strings.TrimSuffix(f.Name, filepath.Ext(f.Name))
		}
		mt := "movie"
		if f.MediaType == "tv" {
			mt = "tv"
		}
		normRel := normalizeRelPath(f.RelPath)
		catTID := exactCatalogTitles[normRootScope+"\x00"+normRel]
		rows = append(rows, idxRow{
			opaqueID:       itemID,
			rootID:         f.RootID,
			relPath:        normRel,
			name:           f.Name,
			sortName:       strings.ToLower(f.Name),
			mediaType:      mt,
			title:          title,
			year:           f.Year,
			posterURL:      f.PosterURL,
			overview:       f.Overview,
			season:         f.Season,
			episode:        f.Episode,
			episodeName:    f.EpisodeName,
			sizeBytes:      f.SizeBytes,
			ext:            f.Ext,
			subsJSON:       string(subsJSON),
			titleID:        f.TitleID,
			catalogTitleID: catTID,
		})
	}

	contentHasher := sha256.New()
	for _, rw := range rows {
		fmt.Fprintf(contentHasher, "%s|%s|%s|%s|%s|%d|%d|%d|%d|%d|%s\n",
			rw.opaqueID, rw.rootID, rw.relPath, rw.title, rw.posterURL,
			rw.year, rw.season, rw.episode, rw.sizeBytes, rw.catalogTitleID, rw.subsJSON)
	}
	contentHash := hex.EncodeToString(contentHasher.Sum(nil))

	// Never commit a stale walk over a newer invalidation; let the next request rebuild cleanly.
	if s.watchIndexGen.Load() != genStart {
		cp := make(map[string]string, len(rootDirs))
		for k, v := range rootDirs {
			cp[k] = v
		}
		return mainRootID, cp, nil
	}

	// Skip the full table rewrite when a periodic refresh finds zero changes on disk or metadata
	// and all roots were scanned completely.
	s.watchIndexMu.Lock()
	unchanged := len(preservedRootIDs) == 0 && s.watchIndexFingerprint == fp && s.watchIndexContentHash != "" && s.watchIndexContentHash == contentHash
	if unchanged {
		s.watchIndexLastDiskSync = time.Now()
		s.watchIndexMu.Unlock()
		cp := make(map[string]string, len(rootDirs))
		for k, v := range rootDirs {
			cp[k] = v
		}
		return mainRootID, cp, nil
	}
	s.watchIndexMu.Unlock()

	now := time.Now().UTC().Format(time.RFC3339Nano)
	if err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if s.watchIndexGen.Load() != genStart {
			return nil
		}
		if len(preservedRootIDs) == 0 {
			if _, err := tx.ExecContext(ctx, "DELETE FROM watch_viewer_index"); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "DELETE FROM watch_media_index"); err != nil {
				return err
			}
		} else {
			// Preserve existing indexed rows for unavailable/unmounted secondary roots.
			phs := make([]string, 0, len(preservedRootIDs))
			args := make([]any, 0, len(preservedRootIDs))
			for rid := range preservedRootIDs {
				phs = append(phs, "?")
				args = append(args, rid)
			}
			inClause := strings.Join(phs, ",")
			if _, err := tx.ExecContext(ctx,
				"DELETE FROM watch_viewer_index WHERE opaque_id IN (SELECT opaque_id FROM watch_media_index WHERE root_id NOT IN ("+inClause+"))",
				args...,
			); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx,
				"DELETE FROM watch_media_index WHERE root_id NOT IN ("+inClause+")",
				args...,
			); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM watch_index_counts WHERE scope_key = 'all' OR scope_key LIKE 'user:%'"); err != nil {
			return err
		}
		stmt, err := tx.PrepareContext(ctx, `
			INSERT OR REPLACE INTO watch_media_index
				(opaque_id, root_id, rel_path, name, sort_name, media_type, title, year, poster_url, overview,
				 season, episode, episode_name, size_bytes, ext, subtitles_json, title_id, episode_id, catalog_title_id, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?)`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, rw := range rows {
			if _, err := stmt.ExecContext(ctx,
				rw.opaqueID, rw.rootID, rw.relPath, rw.name, rw.sortName, rw.mediaType,
				rw.title, rw.year, rw.posterURL, rw.overview, rw.season, rw.episode,
				rw.episodeName, rw.sizeBytes, rw.ext, rw.subsJSON, rw.titleID, rw.catalogTitleID, now,
			); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO watch_viewer_index(user_id, opaque_id, sort_name)
			SELECT ka.kid_user_id, w.opaque_id, w.sort_name
			FROM kids_title_allowlist ka
			INNER JOIN watch_media_index w ON w.catalog_title_id = ka.title_id`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT OR REPLACE INTO watch_index_counts(scope_key, item_count) SELECT 'all', COUNT(*) FROM watch_media_index",
		); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT OR REPLACE INTO watch_index_counts(scope_key, item_count)
			SELECT 'user:' || user_id, COUNT(*) FROM watch_viewer_index GROUP BY user_id`); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx,
			"INSERT INTO schema_meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value",
			watchIndexMetaFingerprintKey, fp,
		)
		return err
	}); err != nil {
		return mainRootID, rootDirs, err
	}

	s.watchIndexMu.Lock()
	if s.watchIndexGen.Load() == genStart {
		s.watchIndexFingerprint = fp
		s.watchIndexContentHash = contentHash
		s.watchIndexMainDir = cleanMain
		s.watchIndexMainRootID = mainRootID
		s.watchIndexRootDirs = rootDirs
		s.watchIndexSyncedAt = time.Now()
		s.watchIndexLastDiskSync = time.Now()
		s.watchIndexMu.Unlock()

		s.watchMissMu.Lock()
		clear(s.watchMissCache)
		s.watchMissMu.Unlock()
	} else {
		s.watchIndexMu.Unlock()
	}

	cp := make(map[string]string, len(rootDirs))
	for k, v := range rootDirs {
		cp[k] = v
	}
	return mainRootID, cp, nil
}

func encodeWatchCursor(sortName, opaqueID string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(sortName + "\x00" + opaqueID))
}

func decodeWatchCursor(raw string) (sortName, opaqueID string, ok bool) {
	if strings.TrimSpace(raw) == "" {
		return "", "", false
	}
	dec, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(raw))
	if err != nil {
		return "", "", false
	}
	parts := strings.SplitN(string(dec), "\x00", 2)
	if len(parts) != 2 || parts[1] == "" {
		return "", "", false
	}
	return parts[0], parts[1], true
}

func adjustWatchIndexCountTx(ctx context.Context, tx *sql.Tx, scopeKey string, delta int64) error {
	if delta == 0 {
		return nil
	}
	if delta > 0 {
		_, err := tx.ExecContext(ctx,
			"INSERT INTO watch_index_counts(scope_key, item_count) VALUES (?, ?) ON CONFLICT(scope_key) DO UPDATE SET item_count = item_count + ?",
			scopeKey, delta, delta,
		)
		return err
	}
	_, err := tx.ExecContext(ctx,
		"UPDATE watch_index_counts SET item_count = MAX(0, item_count + ?) WHERE scope_key = ?",
		delta, scopeKey,
	)
	return err
}

func deleteWatchIndexRowTx(ctx context.Context, tx *sql.Tx, opaqueID string) (int64, error) {
	var uids []int64
	if rows, err := tx.QueryContext(ctx, "SELECT user_id FROM watch_viewer_index WHERE opaque_id = ?", opaqueID); err == nil {
		for rows.Next() {
			var uid int64
			if rows.Scan(&uid) == nil {
				uids = append(uids, uid)
			}
		}
		_ = rows.Close()
	} else {
		return 0, err
	}
	if len(uids) > 0 {
		if _, err := tx.ExecContext(ctx, "DELETE FROM watch_viewer_index WHERE opaque_id = ?", opaqueID); err != nil {
			return 0, err
		}
		for _, uid := range uids {
			if err := adjustWatchIndexCountTx(ctx, tx, fmt.Sprintf("user:%d", uid), -1); err != nil {
				return 0, err
			}
		}
	}
	res, err := tx.ExecContext(ctx, "DELETE FROM watch_media_index WHERE opaque_id = ?", opaqueID)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		if err := adjustWatchIndexCountTx(ctx, tx, "all", -n); err != nil {
			return n, err
		}
	}
	return n, nil
}

func syncWatchViewerForItemTx(ctx context.Context, tx *sql.Tx, opaqueID, sortName string, catalogTitleID int64) error {
	var oldUIDs []int64
	if rows, err := tx.QueryContext(ctx, "SELECT user_id FROM watch_viewer_index WHERE opaque_id = ?", opaqueID); err == nil {
		for rows.Next() {
			var uid int64
			if rows.Scan(&uid) == nil {
				oldUIDs = append(oldUIDs, uid)
			}
		}
		_ = rows.Close()
	} else {
		return err
	}
	if len(oldUIDs) > 0 {
		if _, err := tx.ExecContext(ctx, "DELETE FROM watch_viewer_index WHERE opaque_id = ?", opaqueID); err != nil {
			return err
		}
		for _, uid := range oldUIDs {
			if err := adjustWatchIndexCountTx(ctx, tx, fmt.Sprintf("user:%d", uid), -1); err != nil {
				return err
			}
		}
	}
	if catalogTitleID <= 0 {
		return nil
	}
	var newUIDs []int64
	if rows, err := tx.QueryContext(ctx, "SELECT kid_user_id FROM kids_title_allowlist WHERE title_id = ?", catalogTitleID); err == nil {
		for rows.Next() {
			var uid int64
			if rows.Scan(&uid) == nil {
				newUIDs = append(newUIDs, uid)
			}
		}
		_ = rows.Close()
	} else {
		return err
	}
	for _, uid := range newUIDs {
		res, err := tx.ExecContext(ctx,
			"INSERT OR IGNORE INTO watch_viewer_index(user_id, opaque_id, sort_name) VALUES (?, ?, ?)",
			uid, opaqueID, sortName,
		)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			if err := adjustWatchIndexCountTx(ctx, tx, fmt.Sprintf("user:%d", uid), n); err != nil {
				return err
			}
		}
	}
	return nil
}

// syncWatchViewerForKidTitleTx keeps watch_viewer_index and watch_index_counts synchronized
// atomically whenever a title is added to or removed from a restricted viewer's allowlist.
func syncWatchViewerForKidTitleTx(ctx context.Context, tx *sql.Tx, kidID, titleID int64, added bool) error {
	if added {
		res, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO watch_viewer_index(user_id, opaque_id, sort_name)
			SELECT ?, w.opaque_id, w.sort_name
			FROM watch_media_index w
			WHERE w.catalog_title_id = ?`, kidID, titleID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			return adjustWatchIndexCountTx(ctx, tx, fmt.Sprintf("user:%d", kidID), n)
		}
		return nil
	}
	res, err := tx.ExecContext(ctx, `
		DELETE FROM watch_viewer_index
		WHERE user_id = ?
		  AND opaque_id IN (SELECT opaque_id FROM watch_media_index WHERE catalog_title_id = ?)`, kidID, titleID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return adjustWatchIndexCountTx(ctx, tx, fmt.Sprintf("user:%d", kidID), -n)
	}
	return nil
}

// pruneMissingWatchIndexRows removes confirmed-missing opaque IDs from watch_media_index via
// O(1) PRIMARY KEY deletes, clears watchIndexContentHash when rows are deleted, and returns the
// exact number of committed deletions along with any database write error.
func (s *Server) pruneMissingWatchIndexRows(ctx context.Context, ids []string) (int, error) {
	if len(ids) == 0 || s.db == nil {
		return 0, nil
	}
	deleted := 0
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		for _, id := range ids {
			n, derr := deleteWatchIndexRowTx(ctx, tx, id)
			if derr != nil {
				return derr
			}
			deleted += int(n)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	if deleted > 0 {
		s.watchIDMu.Lock()
		for _, id := range ids {
			delete(s.watchIDIndex, id)
		}
		s.watchIDMu.Unlock()
		s.watchIndexMu.Lock()
		s.watchIndexContentHash = ""
		s.watchIndexMu.Unlock()
	}
	return deleted, nil
}

// readWatchIndexCount returns the O(1) incrementally maintained catalog count for scopeKey
// ('all', 'peers', or 'user:<id>') directly from watch_index_counts.
func (s *Server) readWatchIndexCount(ctx context.Context, scopeKey string) (int, error) {
	if s.db == nil {
		return 0, nil
	}
	var cnt int
	err := s.db.ReadMain().QueryRowContext(ctx,
		"SELECT COALESCE((SELECT item_count FROM watch_index_counts WHERE scope_key = ?), 0)",
		scopeKey,
	).Scan(&cnt)
	return cnt, err
}

func encodePeerWatchCursor(sortName string, peerID int64, itemID string) string {
	raw := fmt.Sprintf("%s\x00%d\x00%s", sortName, peerID, itemID)
	return "peer:" + base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodePeerWatchCursor(raw string) (sortName string, peerID int64, itemID string, hasKey bool) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "peer:") {
		return "", 0, "", false
	}
	payload := strings.TrimPrefix(trimmed, "peer:")
	if payload == "" {
		return "", 0, "", false
	}
	dec, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return "", 0, "", false
	}
	parts := strings.SplitN(string(dec), "\x00", 3)
	if len(parts) != 3 || parts[2] == "" {
		return "", 0, "", false
	}
	pid, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return "", 0, "", false
	}
	return parts[0], pid, parts[2], true
}

// invalidatePeerWatchIndex resets the peer-index sync state and refreshes the cached peer
// item count so peer additions, updates, or ON DELETE CASCADE removals are reflected immediately.
func (s *Server) invalidatePeerWatchIndex() {
	s.peerIndexMu.Lock()
	s.peerIndexSyncedAt = time.Time{}
	s.peerIndexWarm = false
	s.peerIndexMu.Unlock()
	if s.db != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO watch_index_counts(scope_key, item_count) SELECT 'peers', COUNT(*) FROM watch_peer_index")
			return err
		})
	}
}

// ensurePeerWatchIndexFresh serves warm persisted watch_peer_index rows immediately on ordinary
// browsing requests and moves periodic peer synchronization off the request path into a tracked
// background task. Cold starts and explicit force=true refreshes still run synchronously.
func (s *Server) ensurePeerWatchIndexFresh(ctx context.Context, force bool) {
	if s.exchange == nil || s.db == nil {
		return
	}
	if force {
		s.syncPeerWatchIndex(ctx, true)
		return
	}
	s.peerIndexMu.Lock()
	warm := s.peerIndexWarm
	fresh := !s.peerIndexSyncedAt.IsZero() && time.Since(s.peerIndexSyncedAt) < watchPeerIndexRefreshPeriod
	refreshing := s.peerIndexRefreshing
	if !warm {
		s.peerIndexMu.Unlock()
		s.syncPeerWatchIndex(ctx, false)
		return
	}
	if fresh || refreshing {
		s.peerIndexMu.Unlock()
		return
	}
	s.peerIndexRefreshing = true
	s.peerIndexMu.Unlock()

	baseCtx, ok := s.registerAsyncWork()
	if !ok {
		s.peerIndexMu.Lock()
		s.peerIndexRefreshing = false
		s.peerIndexMu.Unlock()
		return
	}
	go func() {
		defer s.tvSyncWG.Done()
		defer func() {
			s.peerIndexMu.Lock()
			s.peerIndexRefreshing = false
			s.peerIndexMu.Unlock()
		}()
		bgCtx, cancel := context.WithTimeout(baseCtx, 2*time.Minute)
		defer cancel()
		s.syncPeerWatchIndex(bgCtx, false)
	}()
}

// syncPeerWatchIndex refreshes watch_peer_index from eligible watchable peers at most once per
// watchPeerIndexRefreshPeriod (or immediately on force) so repeated cursor hops page directly
// out of SQLite without refetching or unmarshaling complete peer catalogs.
func (s *Server) syncPeerWatchIndex(ctx context.Context, force bool) {
	if s.exchange == nil || s.db == nil {
		return
	}
	s.peerIndexMu.Lock()
	if !force && !s.peerIndexSyncedAt.IsZero() && time.Since(s.peerIndexSyncedAt) < watchPeerIndexRefreshPeriod {
		s.peerIndexMu.Unlock()
		return
	}
	s.peerIndexMu.Unlock()

	s.peerIndexSyncMu.Lock()
	defer s.peerIndexSyncMu.Unlock()

	// Re-check after acquiring peerIndexSyncMu so concurrent owner requests coalesce onto one sync.
	s.peerIndexMu.Lock()
	if !force && !s.peerIndexSyncedAt.IsZero() && time.Since(s.peerIndexSyncedAt) < watchPeerIndexRefreshPeriod {
		s.peerIndexMu.Unlock()
		return
	}
	s.peerIndexMu.Unlock()

	peers, err := s.exchange.ListPeers(ctx)
	if err != nil {
		return
	}
	eligibleIDs := map[int64]bool{}
	for _, p := range peers {
		if p.CanWatchRemote {
			eligibleIDs[p.ID] = true
		}
	}
	// Prune any previously indexed peer that is no longer eligible for remote watching.
	var stalePeerIDs []int64
	if rows, qerr := s.db.ReadMain().QueryContext(ctx, "SELECT DISTINCT peer_id FROM watch_peer_index"); qerr == nil {
		for rows.Next() {
			var pid int64
			if rows.Scan(&pid) == nil && !eligibleIDs[pid] {
				stalePeerIDs = append(stalePeerIDs, pid)
			}
		}
		_ = rows.Close()
	}
	if len(stalePeerIDs) > 0 || len(eligibleIDs) == 0 {
		if werr := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
			for _, pid := range stalePeerIDs {
				if _, derr := tx.ExecContext(ctx, "DELETE FROM watch_peer_index WHERE peer_id = ?", pid); derr != nil {
					return derr
				}
			}
			_, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO watch_index_counts(scope_key, item_count) SELECT 'peers', COUNT(*) FROM watch_peer_index")
			return err
		}); werr != nil {
			slog.Warn("peer catalog index: could not remove rows of peers that no longer share", "err", werr)
		}
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, p := range peers {
		if !p.CanWatchRemote {
			continue
		}
		cat, cerr := s.exchange.FetchPeerCatalog(ctx, p.ID, force)
		if cerr != nil {
			// Explicit remote revocation or sharing pause MUST immediately purge that peer's
			// previously indexed catalog items; other failures keep the rows and are tried again
			// at the next refresh.
			if errors.Is(cerr, exchange.ErrPeerUnauthorized) || errors.Is(cerr, exchange.ErrPeerPaused) {
				if werr := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
					if _, derr := tx.ExecContext(ctx, "DELETE FROM watch_peer_index WHERE peer_id = ?", p.ID); derr != nil {
						return derr
					}
					_, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO watch_index_counts(scope_key, item_count) SELECT 'peers', COUNT(*) FROM watch_peer_index")
					return err
				}); werr != nil {
					slog.Warn("peer catalog index: could not remove a peer's rows", "peer_id", p.ID, "err", werr)
				}
			}
			continue
		}
		type peerRow struct {
			itemID, serverName, name, sortName, mediaType, title, posterURL, overview, episodeName, ext, subsJSON string
			year, season, episode                                                                                 int
			sizeBytes                                                                                             int64
		}
		prows := make([]peerRow, 0, len(cat.Items))
		seen := make(map[string]struct{}, len(cat.Items))
		for _, it := range cat.Items {
			if it.IsSample || it.ItemID == "" {
				continue
			}
			if _, dup := seen[it.ItemID]; dup {
				continue
			}
			seen[it.ItemID] = struct{}{}
			subs := make([]watchV1Subtitle, 0, len(it.Subtitles))
			for _, st := range it.Subtitles {
				subs = append(subs, watchV1Subtitle{
					Index: st.Index,
					Label: st.Label,
					Ext:   st.Ext,
					URL:   fmt.Sprintf("/api/v1/watch/v1/subtitle?peer_id=%d&item=%s&sub=%d", p.ID, it.ItemID, st.Index),
				})
			}
			subsJSON, _ := json.Marshal(subs)
			if len(subsJSON) == 0 {
				subsJSON = []byte("[]")
			}
			name := it.Name
			if name == "" {
				name = it.Title
			}
			prows = append(prows, peerRow{
				itemID:      it.ItemID,
				serverName:  cat.ServerName,
				name:        name,
				sortName:    strings.ToLower(name),
				mediaType:   it.MediaType,
				title:       it.Title,
				year:        it.Year,
				posterURL:   it.PosterURL,
				overview:    it.Overview,
				season:      it.Season,
				episode:     it.Episode,
				episodeName: it.EpisodeName,
				sizeBytes:   it.SizeBytes,
				ext:         it.Ext,
				subsJSON:    string(subsJSON),
			})
		}
		if werr := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
			if _, derr := tx.ExecContext(ctx, "DELETE FROM watch_peer_index WHERE peer_id = ?", p.ID); derr != nil {
				return derr
			}
			stmt, perr := tx.PrepareContext(ctx, `
				INSERT INTO watch_peer_index
					(peer_id, item_id, server_name, name, sort_name, media_type, title, year, poster_url, overview,
					 season, episode, episode_name, size_bytes, ext, subtitles_json, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
			if perr != nil {
				return perr
			}
			defer stmt.Close()
			for _, rw := range prows {
				if _, ierr := stmt.ExecContext(ctx,
					p.ID, rw.itemID, rw.serverName, rw.name, rw.sortName, rw.mediaType,
					rw.title, rw.year, rw.posterURL, rw.overview, rw.season, rw.episode,
					rw.episodeName, rw.sizeBytes, rw.ext, rw.subsJSON, now,
				); ierr != nil {
					return ierr
				}
			}
			_, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO watch_index_counts(scope_key, item_count) SELECT 'peers', COUNT(*) FROM watch_peer_index")
			return err
		}); werr != nil {
			slog.Warn("peer catalog index: could not store a peer's rows", "peer_id", p.ID, "err", werr)
		}
	}

	// A failed attempt counts too, so a peer that keeps failing does not start a sync on every
	// page. A sync cut short by its caller does not count.
	s.peerIndexMu.Lock()
	s.peerIndexWarm = true
	if ctx.Err() == nil {
		s.peerIndexSyncedAt = time.Now()
	}
	s.peerIndexMu.Unlock()
}

// queryPeerWatchV1Page serves one bounded O(log N + page) slice of remote peer catalog items
// directly from watch_peer_index using idx_watch_peer_index_sort.
func (s *Server) queryPeerWatchV1Page(ctx context.Context, offset, limit int, cursorRaw string) ([]watchV1Item, int, string, bool, error) {
	if s.db == nil || limit <= 0 || s.cfg.Features.DisableExchange {
		return []watchV1Item{}, 0, "", false, nil
	}
	peerTotal, err := s.readWatchIndexCount(ctx, "peers")
	if err != nil {
		return nil, 0, "", false, err
	}
	if peerTotal == 0 {
		return []watchV1Item{}, 0, "", false, nil
	}
	cSort, cPeerID, cItemID, hasKey := decodePeerWatchCursor(cursorRaw)
	var rows *sql.Rows
	if hasKey {
		rows, err = s.db.ReadMain().QueryContext(ctx, `
			SELECT w.peer_id, w.item_id, w.server_name, w.name, w.sort_name, w.media_type, w.title, w.year,
			       w.poster_url, w.overview, w.season, w.episode, w.episode_name, w.size_bytes, w.ext, w.subtitles_json
			FROM watch_peer_index w
			INNER JOIN exchange_peers ep ON ep.id = w.peer_id
			WHERE ep.base_url != '' AND ep.outbound_token != '' AND ep.last_status NOT IN ('revoked', 'paused')
			  AND (w.sort_name, w.peer_id, w.item_id) > (?, ?, ?)
			ORDER BY w.sort_name ASC, w.peer_id ASC, w.item_id ASC
			LIMIT ?`, cSort, cPeerID, cItemID, limit+1)
	} else {
		rows, err = s.db.ReadMain().QueryContext(ctx, `
			SELECT w.peer_id, w.item_id, w.server_name, w.name, w.sort_name, w.media_type, w.title, w.year,
			       w.poster_url, w.overview, w.season, w.episode, w.episode_name, w.size_bytes, w.ext, w.subtitles_json
			FROM watch_peer_index w
			INNER JOIN exchange_peers ep ON ep.id = w.peer_id
			WHERE ep.base_url != '' AND ep.outbound_token != '' AND ep.last_status NOT IN ('revoked', 'paused')
			ORDER BY w.sort_name ASC, w.peer_id ASC, w.item_id ASC
			LIMIT ? OFFSET ?`, limit+1, offset)
	}
	if err != nil {
		return nil, 0, "", false, err
	}
	defer rows.Close()

	type fetchedPeer struct {
		item     watchV1Item
		sortName string
	}
	fetched := make([]fetchedPeer, 0, limit+1)
	for rows.Next() {
		var (
			pid                                                                                int64
			itemID, srvName, name, sortName, mt, title, poster, overview, epName, ext, subsRaw string
			year, season, episode                                                              int
			sizeBytes                                                                          int64
		)
		if rows.Scan(&pid, &itemID, &srvName, &name, &sortName, &mt, &title, &year,
			&poster, &overview, &season, &episode, &epName, &sizeBytes, &ext, &subsRaw) != nil {
			continue
		}
		var subs []watchV1Subtitle
		_ = json.Unmarshal([]byte(subsRaw), &subs)
		if subs == nil {
			subs = []watchV1Subtitle{}
		}
		fetched = append(fetched, fetchedPeer{
			sortName: sortName,
			item: watchV1Item{
				ItemID:          itemID,
				ProgressKey:     fmt.Sprintf("peer:%d/%s", pid, itemID),
				SourceID:        fmt.Sprintf("peer:%d", pid),
				SourceName:      srvName,
				PeerID:          pid,
				Name:            name,
				MediaType:       mt,
				Title:           title,
				Year:            year,
				PosterURL:       poster,
				Overview:        overview,
				Season:          season,
				Episode:         episode,
				EpisodeName:     epName,
				SizeBytes:       sizeBytes,
				Ext:             ext,
				AppleDirectPlay: isAppleDirectPlayExt(ext),
				StreamURL:       fmt.Sprintf("/api/v1/watch/v1/stream?peer_id=%d&item=%s", pid, itemID),
				Subtitles:       subs,
			},
		})
	}
	if err := rows.Err(); err != nil {
		return nil, 0, "", false, err
	}
	hasMore := false
	if len(fetched) > limit {
		hasMore = true
		fetched = fetched[:limit]
	}
	items := make([]watchV1Item, len(fetched))
	for i := range fetched {
		items[i] = fetched[i].item
	}
	nextCursor := ""
	if hasMore && len(fetched) > 0 {
		last := fetched[len(fetched)-1]
		nextCursor = encodePeerWatchCursor(last.sortName, last.item.PeerID, last.item.ItemID)
	}
	return items, peerTotal, nextCursor, hasMore, nil
}

// queryLocalWatchV1Page serves one deterministically ordered page of local catalog items directly
// from watch_media_index using genuine indexed tuple range seeks ((sort_name, opaque_id) > (?, ?)).
// Restricted viewers filter directly against kids_title_allowlist via SQL indexes (zero json_each
// allowlist rebuilds, zero temp B-tree sorting). Deleted files are immediately pruned and pages
// are topped up within a bounded number of rounds so totals and page sizes stay accurate.
func (s *Server) queryLocalWatchV1Page(ctx context.Context, r *http.Request, user *auth.User, serverName string, offset, limit int, cursorRaw string, forceRefresh bool) ([]watchV1Item, int, string, bool, error) {
	mainDir := s.configuredMediaDir(r)
	if strings.TrimSpace(mainDir) == "" {
		return []watchV1Item{}, 0, "", false, nil
	}
	mainRootID, rootDirs, err := s.ensureWatchMediaIndex(ctx, mainDir, forceRefresh)
	if err != nil {
		return nil, 0, "", false, err
	}

	type indexedRow struct {
		opaqueID, rootID, relPath, name, sortName, mediaType, title, posterURL, overview, episodeName, ext string
		year, season, episode                                                                              int
		sizeBytes                                                                                          int64
	}
	isRestrictedChild := user == nil || (user.Role != "owner" && user.Role != "member")
	if isRestrictedChild && (user == nil || user.Role != "kid") {
		return []watchV1Item{}, 0, "", false, nil
	}
	cSort, cID, hasCursor := decodeWatchCursor(cursorRaw)

	var total int
	if !isRestrictedChild {
		total, err = s.readWatchIndexCount(ctx, "all")
		if err != nil {
			return nil, 0, "", false, err
		}
	} else {
		total, err = s.readWatchIndexCount(ctx, fmt.Sprintf("user:%d", user.ID))
		if err != nil {
			return nil, 0, "", false, err
		}
	}

	fetchBatch := func(useCursor bool, sortAfter, idAfter string, off, batchLimit int) ([]indexedRow, error) {
		if batchLimit <= 0 {
			return nil, nil
		}
		var rows *sql.Rows
		var qerr error
		if !isRestrictedChild {
			if useCursor {
				rows, qerr = s.db.ReadMain().QueryContext(ctx, `
					SELECT opaque_id, root_id, rel_path, name, sort_name, media_type, title, year, poster_url, overview,
					       season, episode, episode_name, size_bytes, ext
					FROM watch_media_index
					WHERE (sort_name, opaque_id) > (?, ?)
					ORDER BY sort_name ASC, opaque_id ASC
					LIMIT ?`, sortAfter, idAfter, batchLimit)
			} else {
				rows, qerr = s.db.ReadMain().QueryContext(ctx, `
					SELECT opaque_id, root_id, rel_path, name, sort_name, media_type, title, year, poster_url, overview,
					       season, episode, episode_name, size_bytes, ext
					FROM watch_media_index
					ORDER BY sort_name ASC, opaque_id ASC
					LIMIT ? OFFSET ?`, batchLimit, off)
			}
		} else {
			// Read directly from the persisted per-viewer clustered index watch_viewer_index
			// ordered by (user_id, sort_name, opaque_id): O(log N + page) across BOTH sparse and
			// dense allowlists with zero full-collection scans and zero temp B-tree sorting.
			if useCursor {
				rows, qerr = s.db.ReadMain().QueryContext(ctx, `
					SELECT w.opaque_id, w.root_id, w.rel_path, w.name, w.sort_name, w.media_type, w.title, w.year,
					       w.poster_url, w.overview, w.season, w.episode, w.episode_name, w.size_bytes, w.ext
					FROM watch_viewer_index vi
					INNER JOIN watch_media_index w ON w.opaque_id = vi.opaque_id
					WHERE vi.user_id = ?
					  AND (vi.sort_name, vi.opaque_id) > (?, ?)
					ORDER BY vi.sort_name ASC, vi.opaque_id ASC
					LIMIT ?`, user.ID, sortAfter, idAfter, batchLimit)
			} else {
				rows, qerr = s.db.ReadMain().QueryContext(ctx, `
					SELECT w.opaque_id, w.root_id, w.rel_path, w.name, w.sort_name, w.media_type, w.title, w.year,
					       w.poster_url, w.overview, w.season, w.episode, w.episode_name, w.size_bytes, w.ext
					FROM watch_viewer_index vi
					INNER JOIN watch_media_index w ON w.opaque_id = vi.opaque_id
					WHERE vi.user_id = ?
					ORDER BY vi.sort_name ASC, vi.opaque_id ASC
					LIMIT ? OFFSET ?`, user.ID, batchLimit, off)
			}
		}
		if qerr != nil {
			return nil, qerr
		}
		defer rows.Close()
		out := make([]indexedRow, 0, batchLimit)
		for rows.Next() {
			var rw indexedRow
			if rows.Scan(&rw.opaqueID, &rw.rootID, &rw.relPath, &rw.name, &rw.sortName, &rw.mediaType, &rw.title, &rw.year,
				&rw.posterURL, &rw.overview, &rw.season, &rw.episode, &rw.episodeName, &rw.sizeBytes, &rw.ext) == nil {
				out = append(out, rw)
			}
		}
		return out, rows.Err()
	}

	// Collect up to limit live rows (plus 1 lookahead to compute hasMoreLocal accurately),
	// pruning ONLY confirmed os.ErrNotExist rows (never transient NAS I/O errors) and topping up
	// within a bounded 5-round cap without prematurely terminating pagination.
	var surviving []indexedRow
	var prunedIDs []string
	secondaryMountCache := map[string]bool{}
	hasMoreLocal := false
	exhausted := true
	useCur := hasCursor
	curSort, curID := cSort, cID
	if limit > 0 && (hasCursor || offset < total) {
		exhausted = false
		for round := 0; round < 5; round++ {
			need := (limit + 1) - len(surviving)
			if need <= 0 {
				break
			}
			batch, berr := fetchBatch(useCur, curSort, curID, offset, need)
			if berr != nil {
				return nil, 0, "", false, berr
			}
			if len(batch) == 0 {
				exhausted = true
				break
			}
			for _, rw := range batch {
				rootDir := mainDir
				if rw.rootID != "" && rw.rootID != mainRootID {
					if rd, ok := rootDirs[rw.rootID]; ok && rd != "" {
						rootDir = rd
					}
				}
				full, serr := watchResolveHook(rootDir, rw.relPath)
				if serr != nil {
					// Prune ONLY on confirmed structural path rejection or os.ErrNotExist; preserve
					// rows on transient NAS/permission errors from EvalSymlinks.
					if errors.Is(serr, player.ErrUnsafePath) || errors.Is(serr, os.ErrNotExist) {
						prunedIDs = append(prunedIDs, rw.opaqueID)
					}
					continue
				}
				fi, serr := watchStatHook(full)
				if serr != nil {
					if errors.Is(serr, os.ErrNotExist) {
						// Never prune secondary-root entries if the secondary root's mount identity cannot
						// be positively verified (prevents residual .DS_Store / placeholder dirs on an
						// unmounted mountpoint from wiping indexed media).
						rootAccessible := true
						if rw.rootID != "" && rw.rootID != mainRootID {
							cached, ok := secondaryMountCache[rw.rootID]
							if !ok {
								if s.library != nil {
									cached = s.library.VerifyRootMounted(ctx, rw.rootID, rootDir)
								} else if rfi, rerr := watchStatHook(rootDir); rerr == nil && rfi.IsDir() {
									cached = true
								}
								secondaryMountCache[rw.rootID] = cached
							}
							rootAccessible = cached
						}
						if rootAccessible {
							prunedIDs = append(prunedIDs, rw.opaqueID)
						}
					}
					continue
				}
				if !fi.Mode().IsRegular() {
					prunedIDs = append(prunedIDs, rw.opaqueID)
					continue
				}
				surviving = append(surviving, rw)
				if len(surviving) > limit {
					break
				}
			}
			last := batch[len(batch)-1]
			useCur = true
			curSort, curID = last.sortName, last.opaqueID
			if len(surviving) > limit {
				break
			}
			if len(batch) < need {
				exhausted = true
				break
			}
		}
	}

	if len(prunedIDs) > 0 {
		prunedCount, perr := s.pruneMissingWatchIndexRows(ctx, prunedIDs)
		if perr != nil {
			// Do not fail catalog browsing with 500 on a transient prune write error; leave total
			// unchanged so totals stay consistent with committed database state.
			slog.Warn("failed to prune missing watch index rows", "count", len(prunedIDs), "err", perr)
		} else if prunedCount > 0 {
			total -= prunedCount
			if total < 0 {
				total = 0
			}
			_, _ = s.triggerWatchIndexRefresh(mainDir, false)
		}
	}

	nextCursor := ""
	if len(surviving) > limit {
		hasMoreLocal = true
		surviving = surviving[:limit]
		last := surviving[len(surviving)-1]
		nextCursor = encodeWatchCursor(last.sortName, last.opaqueID)
	} else if !exhausted && curID != "" {
		// Top-up hit the 5-round cap while more rows still exist in watch_media_index; emit the
		// last scanned key so clients continue paging cleanly instead of stopping early.
		hasMoreLocal = true
		nextCursor = encodeWatchCursor(curSort, curID)
	}

	// Load per-user progress ONLY for the returned page rows (bounded O(page)).
	type progInfo struct {
		pos, dur  float64
		completed bool
	}
	progByKey := map[string]progInfo{}
	if len(surviving) > 0 && user != nil && user.ID > 0 {
		placeholders := make([]string, len(surviving))
		args := make([]any, 0, len(surviving)+1)
		args = append(args, user.ID)
		for i, rw := range surviving {
			placeholders[i] = "?"
			args = append(args, sqliteLower(rw.relPath))
		}
		q := "SELECT root_id, rel_path, position_s, duration_s, completed FROM watch_progress WHERE user_id = ? AND LOWER(rel_path) IN (" + strings.Join(placeholders, ",") + ")"
		if prows, perr := s.db.ReadMain().QueryContext(ctx, q, args...); perr == nil {
			for prows.Next() {
				var rid, rp string
				var pi progInfo
				var comp int
				if prows.Scan(&rid, &rp, &pi.pos, &pi.dur, &comp) == nil {
					pi.completed = comp != 0
					progByKey[rid+"\x00"+strings.ToLower(normalizeRelPath(rp))] = pi
				}
			}
			_ = prows.Close()
		}
	}

	// Negative-cache folders that contain zero sidecar subtitle files/subfolders (matching
	// player.SidecarSubtitles' exact .srt/.vtt and subs/subtitles/sub rules) so 50 videos in one
	// subtitle-free directory enumerate that folder at most ONCE instead of 50 times.
	type dirSubKey struct{ rootDir, relDir string }
	dirHasNoSubs := map[dirSubKey]bool{}
	subtitlesFor := func(rootDir, relPath string) []string {
		relDir := filepath.ToSlash(filepath.Dir(relPath))
		k := dirSubKey{rootDir: rootDir, relDir: relDir}
		if dirHasNoSubs[k] {
			return nil
		}
		all := player.SidecarSubtitles(rootDir, relPath)
		if len(all) == 0 {
			if dirEntries, derr := os.ReadDir(filepath.Join(rootDir, filepath.FromSlash(relDir))); derr == nil {
				hasSub := false
				for _, de := range dirEntries {
					if de.IsDir() {
						low := strings.ToLower(strings.TrimSpace(de.Name()))
						if low == "subs" || low == "subtitles" || low == "sub" {
							hasSub = true
							break
						}
						continue
					}
					switch strings.ToLower(filepath.Ext(de.Name())) {
					case ".srt", ".vtt":
						hasSub = true
					}
				}
				if !hasSub {
					dirHasNoSubs[k] = true
				}
			}
		}
		return all
	}

	canRemux := hasFFmpegBinary()
	items := make([]watchV1Item, 0, len(surviving))
	for _, rw := range surviving {
		isSecondary := rw.rootID != "" && rw.rootID != mainRootID
		var scope library.RootID
		rootDir := mainDir
		progRoot := ""
		if isSecondary {
			scope = library.RootID(rw.rootID)
			progRoot = rw.rootID
			if rd, ok := rootDirs[rw.rootID]; ok && rd != "" {
				rootDir = rd
			}
		}
		// Sidecar subtitles matched to this already-authorized video belong to this item;
		// no per-subtitle allowlist reconstruction is needed.
		rawSubs := subtitlesFor(rootDir, rw.relPath)
		subs := make([]watchV1Subtitle, 0, len(rawSubs))
		for _, sp := range rawSubs {
			idx := len(subs)
			subs = append(subs, watchV1Subtitle{
				Index: idx,
				Label: filepath.Base(sp),
				Ext:   strings.TrimPrefix(strings.ToLower(filepath.Ext(sp)), "."),
				URL:   fmt.Sprintf("/api/v1/watch/v1/subtitle?item=%s&sub=%d", rw.opaqueID, idx),
			})
		}
		s.indexWatchTarget(rw.opaqueID, localWatchTarget{
			RootDir: rootDir,
			RootID:  rw.rootID,
			Scope:   scope,
			RelPath: rw.relPath,
		})
		direct := isAppleDirectPlayExt(rw.ext)
		remuxURL := ""
		if !direct && canRemux {
			remuxURL = fmt.Sprintf("/api/v1/watch/v1/remux?item=%s", rw.opaqueID)
		}
		pi := progByKey[progRoot+"\x00"+strings.ToLower(rw.relPath)]
		items = append(items, watchV1Item{
			ItemID:          rw.opaqueID,
			RootID:          rw.rootID,
			ProgressKey:     rw.relPath,
			SourceID:        "local",
			SourceName:      serverName,
			Name:            rw.name,
			MediaType:       rw.mediaType,
			Title:           rw.title,
			Year:            rw.year,
			PosterURL:       rw.posterURL,
			Overview:        rw.overview,
			Season:          rw.season,
			Episode:         rw.episode,
			EpisodeName:     rw.episodeName,
			SizeBytes:       rw.sizeBytes,
			Ext:             rw.ext,
			AppleDirectPlay: direct,
			StreamURL:       fmt.Sprintf("/api/v1/watch/v1/stream?item=%s", rw.opaqueID),
			RemuxURL:        remuxURL,
			Subtitles:       subs,
			PositionS:       pi.pos,
			DurationS:       pi.dur,
			Completed:       pi.completed,
		})
	}
	return items, total, nextCursor, hasMoreLocal, nil
}

// sqliteLower lowercases ASCII letters only, the same way the database LOWER() does.
func sqliteLower(v string) string {
	b := []byte(v)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}
