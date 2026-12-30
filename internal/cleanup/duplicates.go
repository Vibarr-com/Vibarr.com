package cleanup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/library"
	"github.com/vibarr/vibarr/internal/player"
	"github.com/vibarr/vibarr/internal/scanner"
)

const (
	reasonDuplicate      = "duplicate"
	maxDuplicateIgnores  = 2000
	duplicateImportGuard = 24 * time.Hour
)

// duplicateWalkMaxFiles caps the video files read per library folder in one scan.
var duplicateWalkMaxFiles = 20000

var (
	ErrDuplicateStillReferenced = errors.New("file is still referenced by an active library item")
	ErrDuplicateFileNotFound    = errors.New("duplicate file not found on disk")
	ErrRecentImportGuard        = errors.New("file was modified within the last 24 hours (import guard)")
	ErrLastAvailableCopy        = errors.New("cannot detach the last available copy of a title or episode")
	ErrInvalidIgnoreKey         = errors.New("invalid duplicate ignore key")
	ErrIgnoreNotFound           = errors.New("duplicate ignore rule not found")
)

// DuplicateFileEntry describes one physical video file inside a duplicate or orphan group.
type DuplicateFileEntry struct {
	RootID           string `json:"root_id"`
	RootLabel        string `json:"root_label"`
	RelPath          string `json:"rel_path"`
	SizeBytes        int64  `json:"size_bytes"`
	ReclaimableBytes int64  `json:"reclaimable_bytes"`
	IsHardlink       bool   `json:"is_hardlink"`
	Referenced       bool   `json:"referenced"`
	Kind             string `json:"kind,omitempty"` // slot | episode | unreferenced
	ItemID           int64  `json:"item_id,omitempty"`
	TitleID          int64  `json:"title_id,omitempty"`
	TitleName        string `json:"title_name,omitempty"`
	SlotLabel        string `json:"slot_label,omitempty"`
	Quality          string `json:"quality,omitempty"`
	SuggestedKeep    bool   `json:"suggested_keep"`
	ModifiedAt       string `json:"modified_at,omitempty"`
}

// DuplicateGroup represents either a set of duplicate files for one title/episode, a hardlinked group,
// an intentional multi-slot movie version set, or a single unreferenced orphan video file.
type DuplicateGroup struct {
	PairKey              string               `json:"pair_key"`
	Category             string               `json:"category"` // duplicate | orphan | hardlink | intentional_multi_slot
	MediaType            string               `json:"media_type,omitempty"`
	TitleID              int64                `json:"title_id,omitempty"`
	TitleName            string               `json:"title_name"`
	EpisodeLabel         string               `json:"episode_label,omitempty"`
	IntentionalMultiSlot bool                 `json:"intentional_multi_slot"`
	IsHardlink           bool                 `json:"is_hardlink"`
	TotalBytes           int64                `json:"total_bytes"`
	WastedBytes          int64                `json:"wasted_bytes"`
	Files                []DuplicateFileEntry `json:"files"`
}

// DuplicateIgnoreEntry represents a dismissed duplicate or orphan group stored in duplicate_ignores.
type DuplicateIgnoreEntry struct {
	ID        string `json:"id"`
	PairKey   string `json:"pair_key"`
	Note      string `json:"note"`
	CreatedAt string `json:"created_at"`
}

// DuplicateAuditReport summarizes a full multi-root duplicate and orphan scan.
type DuplicateAuditReport struct {
	ScannedAt           string                 `json:"scanned_at"`
	RootsScanned        int                    `json:"roots_scanned"`
	FilesScanned        int                    `json:"files_scanned"`
	Truncated           bool                   `json:"truncated"`
	SkippedRecent       int                    `json:"skipped_recent"`
	SkippedIgnored      int                    `json:"skipped_ignored"`
	DuplicateGroupCount int                    `json:"duplicate_group_count"`
	OrphanCount         int                    `json:"orphan_count"`
	HardlinkGroupCount  int                    `json:"hardlink_group_count"`
	MultiSlotCount      int                    `json:"multi_slot_count"`
	WastedBytes         int64                  `json:"wasted_bytes"`
	Groups              []DuplicateGroup       `json:"groups"`
	Ignores             []DuplicateIgnoreEntry `json:"ignores"`
}

// TrashDuplicateOptions configures moving a duplicate or orphan video file into <root>/.vibarr-trash.
type TrashDuplicateOptions struct {
	RootID          string `json:"root_id"`
	RelPath         string `json:"rel_path"`
	DetachRedundant bool   `json:"detach_redundant"`
}

type auditRoot struct {
	rootKey string // "" for main folder, library_roots.id for extra folders
	dbID    string // raw library_roots.id when seeded
	label   string
	dir     string
}

type dbFileRef struct {
	kind            string // slot | episode | channel
	itemID          int64
	titleID         int64
	tmdbID          int64
	mediaType       string
	titleName       string
	year            int
	slotLabel       string
	seasonNum       int
	episodeNum      int
	measuredQuality string
	status          string
	updatedAt       string
	rootKey         string
	relPath         string
}

type scannedVideoFile struct {
	key       string
	rootKey   string
	rootLabel string
	relPath   string
	fi        os.FileInfo
	sizeBytes int64
	parsed    scanner.Parsed
	refs      []dbFileRef
}

var seasonFolderRe = regexp.MustCompile(`(?i)^(?:(?:s|season|series|staffel|saison|temporada|stagione)[ ._-]*\d{1,4}|specials?)$`)

func computePairKey(prefix string, fileKeys []string) string {
	sorted := append([]string(nil), fileKeys...)
	sort.Strings(sorted)
	h := sha256.New()
	for _, k := range sorted {
		_, _ = h.Write([]byte(k))
		_, _ = h.Write([]byte{'\n'})
	}
	sum := hex.EncodeToString(h.Sum(nil))
	return prefix + "_" + sum[:24]
}

func qualityRankScore(quality string, parsed scanner.Parsed) int {
	q := strings.ToLower(strings.TrimSpace(quality))
	score := 0
	switch {
	case strings.Contains(q, "2160p") || strings.Contains(q, "4k") || parsed.Quality.Resolution == "2160p":
		score += 400
	case strings.Contains(q, "1080p") || parsed.Quality.Resolution == "1080p":
		score += 300
	case strings.Contains(q, "720p") || parsed.Quality.Resolution == "720p":
		score += 200
	case strings.Contains(q, "480p") || parsed.Quality.Resolution == "480p":
		score += 100
	}
	switch {
	case strings.Contains(q, "remux") || parsed.Quality.Source == "remux":
		score += 50
	case strings.Contains(q, "bluray") || parsed.Quality.Source == "bluray":
		score += 40
	case strings.Contains(q, "web-dl") || parsed.Quality.Source == "web-dl":
		score += 30
	case strings.Contains(q, "webrip") || parsed.Quality.Source == "webrip":
		score += 20
	case strings.Contains(q, "hdtv") || parsed.Quality.Source == "hdtv":
		score += 10
	}
	return score
}

func displayQuality(measured string, parsed scanner.Parsed) string {
	if m := strings.TrimSpace(measured); m != "" {
		return m
	}
	parts := make([]string, 0, 3)
	if parsed.Quality.Resolution != "" && parsed.Quality.Resolution != "unknown" {
		parts = append(parts, parsed.Quality.Resolution)
	}
	if parsed.Quality.Source != "" && parsed.Quality.Source != "unknown" {
		parts = append(parts, strings.ToUpper(parsed.Quality.Source))
	}
	if parsed.Quality.Codec != "" && parsed.Quality.Codec != "unknown" {
		parts = append(parts, strings.ToUpper(parsed.Quality.Codec))
	}
	return strings.Join(parts, " ")
}

func hasNonMarkerEntries(dents []os.DirEntry) bool {
	for _, d := range dents {
		name := d.Name()
		if name == ".vibarr-root-id" || name == TrashDirName {
			continue
		}
		return true
	}
	return false
}

func (s *Service) resolveAuditRoots(ctx context.Context) ([]auditRoot, map[string]auditRoot, error) {
	mainDir, err := s.mainFolder(ctx)
	if err != nil {
		return nil, nil, err
	}
	mainEntry := auditRoot{
		rootKey: "",
		label:   "Main library",
		dir:     mainDir,
	}

	var extras []auditRoot
	rows, err := s.dbm.ReadMain().QueryContext(ctx,
		"SELECT id, label, path, is_main FROM library_roots ORDER BY is_main DESC, id ASC",
	)
	if err != nil {
		return nil, nil, err
	}
	type rawRoot struct {
		id, label, path string
		isMain          int
	}
	var rawRoots []rawRoot
	for rows.Next() {
		var rr rawRoot
		if err := rows.Scan(&rr.id, &rr.label, &rr.path, &rr.isMain); err != nil {
			_ = rows.Close()
			return nil, nil, err
		}
		rawRoots = append(rawRoots, rr)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, nil, err
	}
	_ = rows.Close()

	for _, rr := range rawRoots {
		if rr.isMain != 0 {
			mainEntry.dbID = rr.id
			if strings.TrimSpace(rr.label) != "" {
				mainEntry.label = strings.TrimSpace(rr.label)
			}
			continue
		}
		dir := strings.TrimSpace(rr.path)
		if s.roots != nil {
			if resolvedDir, rerr := s.trashFolder(ctx, rr.id, mainDir); rerr == nil {
				dir = resolvedDir
			} else {
				return nil, nil, rerr
			}
		}
		if dir == "" || isFilesystemRoot(dir) {
			return nil, nil, ErrMediaDirUnmounted
		}
		lbl := strings.TrimSpace(rr.label)
		if lbl == "" {
			lbl = rr.id
		}
		extras = append(extras, auditRoot{
			rootKey: rr.id,
			dbID:    rr.id,
			label:   lbl,
			dir:     dir,
		})
	}

	roots := append([]auditRoot{mainEntry}, extras...)
	byID := make(map[string]auditRoot, len(roots)*2)
	for _, r := range roots {
		dents, rerr := os.ReadDir(r.dir)
		if rerr != nil || len(dents) == 0 || !hasNonMarkerEntries(dents) {
			return nil, nil, ErrMediaDirUnmounted
		}
		byID[r.rootKey] = r
		if r.dbID != "" {
			byID[r.dbID] = r
		}
	}
	return roots, byID, nil
}

// onlineFolders returns the library folders that can be read now, keyed like resolveAuditRoots does.
// Folders that are offline are left out, so nothing in them counts as being on disk.
func (s *Service) onlineFolders(ctx context.Context, mainDir string, ready func(string) bool) (map[string]auditRoot, error) {
	out := map[string]auditRoot{}
	if ready(mainDir) {
		out[""] = auditRoot{dir: mainDir}
	}
	rows, err := s.dbm.ReadMain().QueryContext(ctx, "SELECT id FROM library_roots WHERE is_main = 0")
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		if dir, err := s.trashFolder(ctx, id, mainDir); err == nil && ready(dir) {
			out[id] = auditRoot{rootKey: id, dbID: id, dir: dir}
		}
	}
	return out, nil
}

func (s *Service) loadAllDBFileRefs(ctx context.Context) (map[string][]dbFileRef, map[string]bool, error) {
	refsByKey := map[string][]dbFileRef{}
	activeFinalPaths := map[string]bool{}

	// 1. Movie slots (all rows with file_path != '' so non-available tracked paths are never treated as orphans).
	sRows, err := s.dbm.ReadMain().QueryContext(ctx,
		"SELECT sl.id, t.id, COALESCE(t.tmdb_id, 0), t.title, t.year, sl.label, sl.measured_quality, sl.status, sl.file_path, COALESCE(sl.updated_at, ''), "+
			"CASE WHEN "+library.OnMainRootSQL("sl")+" THEN '' ELSE "+library.EffectiveRootSQL("sl")+" END "+
			"FROM slots sl INNER JOIN titles t ON t.id = sl.title_id "+
			"WHERE sl.file_path != '' ORDER BY sl.id ASC",
	)
	if err != nil {
		return nil, nil, err
	}
	for sRows.Next() {
		var r dbFileRef
		r.kind = "slot"
		r.mediaType = "movie"
		if err := sRows.Scan(&r.itemID, &r.titleID, &r.tmdbID, &r.titleName, &r.year, &r.slotLabel, &r.measuredQuality, &r.status, &r.relPath, &r.updatedAt, &r.rootKey); err != nil {
			_ = sRows.Close()
			return nil, nil, err
		}
		r.relPath = filepath.ToSlash(strings.TrimSpace(r.relPath))
		if r.relPath != "" {
			k := fileKey(r.rootKey, r.relPath)
			refsByKey[k] = append(refsByKey[k], r)
		}
	}
	if err := sRows.Err(); err != nil {
		_ = sRows.Close()
		return nil, nil, err
	}
	_ = sRows.Close()

	// 2. TV episodes.
	eRows, err := s.dbm.ReadMain().QueryContext(ctx,
		"SELECT ep.id, t.id, COALESCE(t.tmdb_id, 0), t.title, t.year, ep.season_number, ep.episode_number, COALESCE(ep.measured_quality, ''), ep.status, ep.file_path, COALESCE(ep.updated_at, ''), "+
			"CASE WHEN "+library.OnMainRootSQL("ep")+" THEN '' ELSE "+library.EffectiveRootSQL("ep")+" END "+
			"FROM episodes ep INNER JOIN titles t ON t.id = ep.title_id "+
			"WHERE ep.file_path != '' ORDER BY ep.id ASC",
	)
	if err != nil {
		return nil, nil, err
	}
	for eRows.Next() {
		var r dbFileRef
		r.kind = "episode"
		r.mediaType = "tv"
		if err := eRows.Scan(&r.itemID, &r.titleID, &r.tmdbID, &r.titleName, &r.year, &r.seasonNum, &r.episodeNum, &r.measuredQuality, &r.status, &r.relPath, &r.updatedAt, &r.rootKey); err != nil {
			_ = eRows.Close()
			return nil, nil, err
		}
		r.relPath = filepath.ToSlash(strings.TrimSpace(r.relPath))
		if r.relPath != "" {
			k := fileKey(r.rootKey, r.relPath)
			refsByKey[k] = append(refsByKey[k], r)
		}
	}
	if err := eRows.Err(); err != nil {
		_ = eRows.Close()
		return nil, nil, err
	}
	_ = eRows.Close()

	// 3. Creator channel items (never treat archived creator videos as orphan files).
	cRows, err := s.dbm.ReadMain().QueryContext(ctx,
		"SELECT ci.id, ci.title_id, ci.file_path, "+
			"CASE WHEN "+library.OnMainRootSQL("ci")+" THEN '' ELSE "+library.EffectiveRootSQL("ci")+" END "+
			"FROM channel_items ci WHERE ci.file_path != ''",
	)
	if err != nil {
		return nil, nil, err
	}
	for cRows.Next() {
		var r dbFileRef
		r.kind = "channel"
		r.mediaType = "channel"
		r.status = "available"
		if err := cRows.Scan(&r.itemID, &r.titleID, &r.relPath, &r.rootKey); err != nil {
			_ = cRows.Close()
			return nil, nil, err
		}
		r.relPath = filepath.ToSlash(strings.TrimSpace(r.relPath))
		if r.relPath != "" {
			k := fileKey(r.rootKey, r.relPath)
			refsByKey[k] = append(refsByKey[k], r)
		}
	}
	if err := cRows.Err(); err != nil {
		_ = cRows.Close()
		return nil, nil, err
	}
	_ = cRows.Close()

	// 4. Downloads with final_path in active/importing states.
	dRows, err := s.dbm.ReadMain().QueryContext(ctx,
		"SELECT COALESCE(final_root_id, ''), final_path FROM downloads WHERE final_path != '' AND state NOT IN ('failed', 'blocked')",
	)
	if err == nil {
		for dRows.Next() {
			var rid, fp string
			if dRows.Scan(&rid, &fp) == nil {
				clean := filepath.ToSlash(strings.TrimSpace(fp))
				if clean != "" {
					activeFinalPaths[clean] = true
					activeFinalPaths[fileKey(rid, clean)] = true
				}
			}
		}
		_ = dRows.Close()
	}

	return refsByKey, activeFinalPaths, nil
}

// AuditDuplicates scans all configured library folders via scanner.Walk and identifies duplicate
// video copies, hardlinked twins (0 wasted bytes), intentional multi-slot movie editions, and
// unreferenced orphan video files while enforcing the 24-hour import guard and offline-root safety.
func (s *Service) AuditDuplicates(ctx context.Context) (DuplicateAuditReport, error) {
	now := s.now().UTC()
	cutoff24h := now.Add(-duplicateImportGuard)
	rep := DuplicateAuditReport{
		ScannedAt: now.Format(time.RFC3339),
		Groups:    []DuplicateGroup{},
		Ignores:   []DuplicateIgnoreEntry{},
	}

	roots, rootsByID, err := s.resolveAuditRoots(ctx)
	if err != nil {
		return rep, err
	}
	rep.RootsScanned = len(roots)

	ignores, err := s.ListDuplicateIgnores(ctx)
	if err != nil {
		return rep, err
	}
	rep.Ignores = ignores
	ignoredSet := make(map[string]bool, len(ignores))
	for _, ig := range ignores {
		ignoredSet[ig.PairKey] = true
	}

	refsByKey, activeFinalPaths, err := s.loadAllDBFileRefs(ctx)
	if err != nil {
		return rep, err
	}

	// Build lower-cased index of all DB-referenced keys so case-variant filenames on case-insensitive
	// volumes are recognized as referenced rather than misclassified as unreferenced orphans.
	lowerRefKeys := make(map[string][]string, len(refsByKey))
	for k := range refsByKey {
		lk := strings.ToLower(k)
		lowerRefKeys[lk] = append(lowerRefKeys[lk], k)
	}

	// Index known library movies and TV series so unreferenced leftover files on disk pair cleanly
	// with their active library title/episode.
	type movieMeta struct {
		titleID   int64
		titleName string
		year      int
	}
	movieByNormYear := map[string]movieMeta{}
	movieByFolder := map[string]movieMeta{}
	folderMovieCounts := map[string]map[int64]bool{}

	type seriesMeta struct {
		titleID   int64
		titleName string
	}
	seriesByNorm := map[string]seriesMeta{}
	seriesByFolder := map[string]seriesMeta{}
	folderSeriesCounts := map[string]map[int64]bool{}
	noteSeriesFolder := func(fk string, sm seriesMeta) {
		if folderSeriesCounts[fk] == nil {
			folderSeriesCounts[fk] = map[int64]bool{}
		}
		folderSeriesCounts[fk][sm.titleID] = true
		seriesByFolder[fk] = sm
	}

	for _, refs := range refsByKey {
		for _, r := range refs {
			if r.status != "available" {
				continue
			}
			norm := db.NormalizeTitle(r.titleName)
			switch r.kind {
			case "slot":
				if norm != "" {
					mk := fmt.Sprintf("%s:%d", norm, r.year)
					if _, exists := movieByNormYear[mk]; !exists {
						movieByNormYear[mk] = movieMeta{titleID: r.titleID, titleName: r.titleName, year: r.year}
					}
					if _, exists := movieByNormYear[norm+":0"]; !exists {
						movieByNormYear[norm+":0"] = movieMeta{titleID: r.titleID, titleName: r.titleName, year: r.year}
					}
				}
				dirRel := filepath.ToSlash(filepath.Dir(filepath.FromSlash(r.relPath)))
				if dirRel != "." && dirRel != "" && strings.Contains(dirRel, "/") {
					fk := fileKey(r.rootKey, dirRel)
					if folderMovieCounts[fk] == nil {
						folderMovieCounts[fk] = map[int64]bool{}
					}
					folderMovieCounts[fk][r.titleID] = true
					movieByFolder[fk] = movieMeta{titleID: r.titleID, titleName: r.titleName, year: r.year}
				}
			case "episode":
				if norm != "" {
					seriesByNorm[norm] = seriesMeta{titleID: r.titleID, titleName: r.titleName}
				}
				dirRel := filepath.ToSlash(filepath.Dir(filepath.FromSlash(r.relPath)))
				if dirRel != "." && dirRel != "" {
					noteSeriesFolder(fileKey(r.rootKey, dirRel), seriesMeta{titleID: r.titleID, titleName: r.titleName})
					// The folder above belongs to the series only when this one is a season folder.
					parentRel := filepath.ToSlash(filepath.Dir(filepath.FromSlash(dirRel)))
					if parentRel != "." && parentRel != "" && strings.Contains(parentRel, "/") && seasonFolderRe.MatchString(filepath.Base(filepath.FromSlash(dirRel))) {
						noteSeriesFolder(fileKey(r.rootKey, parentRel), seriesMeta{titleID: r.titleID, titleName: r.titleName})
					}
				}
			}
		}
	}
	for fk, ids := range folderMovieCounts {
		if len(ids) > 1 {
			delete(movieByFolder, fk)
		}
	}
	// A folder shared by several series says nothing about which series a stray file belongs to.
	for fk, ids := range folderSeriesCounts {
		if len(ids) > 1 {
			delete(seriesByFolder, fk)
		}
	}

	var files []*scannedVideoFile
	seenKey := map[string]bool{}
	// One physical file can be reached under two spellings on a case-insensitive volume
	// (the name on disk and the name stored in the database); list it only once.
	seenLower := map[string][]os.FileInfo{}

	addFile := func(rt auditRoot, relSlash string, candParsed *scanner.Parsed) {
		relSlash = filepath.ToSlash(strings.TrimSpace(relSlash))
		if relSlash == "" || player.IsTrashPath(relSlash) {
			return
		}
		// Creator videos are neither films nor episodes, also when their channel was removed.
		if first, _, inFolder := strings.Cut(relSlash, "/"); inFolder && strings.EqualFold(first, "Creators") {
			return
		}
		key := fileKey(rt.rootKey, relSlash)
		if seenKey[key] {
			return
		}
		_, fi, missing, why := ResolveForDelete(rt.dir, relSlash)
		if why != "" || missing || fi == nil {
			return
		}
		seenKey[key] = true
		lowerKey := strings.ToLower(key)
		for _, prev := range seenLower[lowerKey] {
			if os.SameFile(prev, fi) {
				return
			}
		}
		seenLower[lowerKey] = append(seenLower[lowerKey], fi)
		rep.FilesScanned++

		refs := refsByKey[key]
		if len(refs) == 0 {
			// Check case-insensitive twin references on the same root.
			if twins := lowerRefKeys[strings.ToLower(key)]; len(twins) > 0 {
				if realRoot, rerr := resolveRealMediaRoot(rt.dir); rerr == nil {
					for _, tw := range twins {
						_, otherRel, ok := strings.Cut(tw, "\x00")
						if !ok {
							continue
						}
						if st, serr := os.Stat(filepath.Join(realRoot, filepath.FromSlash(otherRel))); serr == nil && os.SameFile(fi, st) {
							refs = refsByKey[tw]
							break
						}
					}
				}
			}
		}

		// Skip creator channel videos completely.
		for _, r := range refs {
			if r.kind == "channel" {
				return
			}
		}

		// 24-hour import guard: skip recently modified files on disk and recently updated DB rows.
		if fi.ModTime().UTC().After(cutoff24h) {
			rep.SkippedRecent++
			return
		}
		for _, r := range refs {
			if isAfterTime(r.updatedAt, cutoff24h) {
				rep.SkippedRecent++
				return
			}
		}
		if len(refs) == 0 && (activeFinalPaths[fileKey(rt.rootKey, relSlash)] || (rt.dbID != "" && activeFinalPaths[fileKey(rt.dbID, relSlash)])) {
			rep.SkippedRecent++
			return
		}

		var parsed scanner.Parsed
		if candParsed != nil {
			parsed = *candParsed
		} else {
			parsed = scanner.ParseFilename(relSlash, fi.Size())
		}

		files = append(files, &scannedVideoFile{
			key:       key,
			rootKey:   rt.rootKey,
			rootLabel: rt.label,
			relPath:   relSlash,
			fi:        fi,
			sizeBytes: fi.Size(),
			parsed:    parsed,
			refs:      refs,
		})
	}

	for _, rt := range roots {
		cands, stats, werr := scanner.Walk(ctx, rt.dir, scanner.WalkOptions{
			MaxDepth:        8,
			MaxFiles:        duplicateWalkMaxFiles,
			MaxEntries:      200000,
			IncludeCreators: true,
		})
		if werr != nil {
			return rep, werr
		}
		if stats.Truncated {
			rep.Truncated = true
		}
		for i := range cands {
			addFile(rt, cands[i].RelPath, &cands[i].Parsed)
		}
	}
	// Ensure all DB-referenced paths (e.g. deeper folders) are also visited if present on disk.
	for _, refs := range refsByKey {
		if len(refs) == 0 {
			continue
		}
		rt, ok := rootsByID[refs[0].rootKey]
		if !ok {
			continue
		}
		addFile(rt, refs[0].relPath, nil)
	}

	// Group files via union-find across:
	// (a) identical physical inode (os.SameFile), and
	// (b) identical logical movie or TV episode identity.
	n := len(files)
	parent := make([]int, n)
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(x int) int {
		for parent[x] != x {
			parent[x] = parent[parent[x]]
			x = parent[x]
		}
		return x
	}
	union := func(a, b int) {
		ra, rb := find(a), find(b)
		if ra != rb {
			parent[rb] = ra
		}
	}

	// 1. Group hardlinked files sharing the exact same device + inode (os.SameFile) across any path.
	bySize := make(map[int64][]int, n)
	for i, f := range files {
		bySize[f.sizeBytes] = append(bySize[f.sizeBytes], i)
	}
	for _, idxs := range bySize {
		if len(idxs) < 2 {
			continue
		}
		for i := 0; i < len(idxs); i++ {
			for j := i + 1; j < len(idxs); j++ {
				if os.SameFile(files[idxs[i]].fi, files[idxs[j]].fi) {
					union(idxs[i], idxs[j])
				}
			}
		}
	}

	// 2. Compute logical identity key for each file and union files with matching logical identity.
	logicalOwner := map[string]int{}
	fileMeta := make([]struct {
		mediaType    string
		titleID      int64
		titleName    string
		episodeLabel string
	}, n)

	for i, f := range files {
		var lkey string
		if len(f.refs) > 0 {
			// Pick the primary available ref (or first ref).
			primary := f.refs[0]
			for _, r := range f.refs {
				if r.status == "available" {
					primary = r
					break
				}
			}
			if primary.kind == "slot" {
				lkey = fmt.Sprintf("movie:id:%d", primary.titleID)
				fileMeta[i].mediaType = "movie"
				fileMeta[i].titleID = primary.titleID
				fileMeta[i].titleName = primary.titleName
			} else if primary.kind == "episode" {
				// Double-episode single files share one scannedVideoFile; key by title + first episode.
				lkey = fmt.Sprintf("tv:id:%d:s%d:e%d", primary.titleID, primary.seasonNum, primary.episodeNum)
				fileMeta[i].mediaType = "tv"
				fileMeta[i].titleID = primary.titleID
				fileMeta[i].titleName = primary.titleName
				fileMeta[i].episodeLabel = fmt.Sprintf("S%02dE%02d", primary.seasonNum, primary.episodeNum)
			}
		} else {
			normParsed := db.NormalizeTitle(f.parsed.Title)
			dirRel := filepath.ToSlash(filepath.Dir(filepath.FromSlash(f.relPath)))
			dirKey := fileKey(f.rootKey, dirRel)
			parentDirKey := fileKey(f.rootKey, filepath.ToSlash(filepath.Dir(filepath.FromSlash(dirRel))))

			if f.parsed.Kind == scanner.KindEpisode && f.parsed.Season >= 0 && f.parsed.Episode > 0 {
				if sm, ok := seriesByFolder[dirKey]; ok {
					lkey = fmt.Sprintf("tv:id:%d:s%d:e%d", sm.titleID, f.parsed.Season, f.parsed.Episode)
					fileMeta[i].mediaType = "tv"
					fileMeta[i].titleID = sm.titleID
					fileMeta[i].titleName = sm.titleName
				} else if sm, ok := seriesByFolder[parentDirKey]; ok {
					lkey = fmt.Sprintf("tv:id:%d:s%d:e%d", sm.titleID, f.parsed.Season, f.parsed.Episode)
					fileMeta[i].mediaType = "tv"
					fileMeta[i].titleID = sm.titleID
					fileMeta[i].titleName = sm.titleName
				} else if normParsed != "" {
					if sm, ok := seriesByNorm[normParsed]; ok {
						lkey = fmt.Sprintf("tv:id:%d:s%d:e%d", sm.titleID, f.parsed.Season, f.parsed.Episode)
						fileMeta[i].mediaType = "tv"
						fileMeta[i].titleID = sm.titleID
						fileMeta[i].titleName = sm.titleName
					} else {
						lkey = fmt.Sprintf("tv:norm:%s:s%d:e%d", normParsed, f.parsed.Season, f.parsed.Episode)
						fileMeta[i].mediaType = "tv"
						fileMeta[i].titleName = f.parsed.Title
					}
				}
				fileMeta[i].episodeLabel = fmt.Sprintf("S%02dE%02d", f.parsed.Season, f.parsed.Episode)
			} else if f.parsed.Kind == scanner.KindEpisode && f.parsed.AirDate != "" {
				// Known by air date only: two dates are two episodes.
				if normParsed != "" {
					lkey = fmt.Sprintf("tv:norm:%s:d%s", normParsed, f.parsed.AirDate)
					fileMeta[i].mediaType = "tv"
					fileMeta[i].titleName = f.parsed.Title
					fileMeta[i].episodeLabel = f.parsed.AirDate
				}
			} else {
				var matchedMovie *movieMeta
				if normParsed != "" {
					if mm, ok := movieByNormYear[fmt.Sprintf("%s:%d", normParsed, f.parsed.Year)]; ok {
						matchedMovie = &mm
					} else if f.parsed.Year == 0 {
						if mm, ok := movieByNormYear[normParsed+":0"]; ok {
							matchedMovie = &mm
						}
					}
				}
				if matchedMovie == nil {
					if mm, ok := movieByFolder[dirKey]; ok {
						matchedMovie = &mm
					}
				}
				if matchedMovie != nil {
					lkey = fmt.Sprintf("movie:id:%d", matchedMovie.titleID)
					fileMeta[i].mediaType = "movie"
					fileMeta[i].titleID = matchedMovie.titleID
					fileMeta[i].titleName = matchedMovie.titleName
				} else if normParsed != "" {
					lkey = fmt.Sprintf("movie:norm:%s:%d", normParsed, f.parsed.Year)
					fileMeta[i].mediaType = "movie"
					fileMeta[i].titleName = f.parsed.Title
				}
			}
		}

		if lkey != "" {
			if prev, exists := logicalOwner[lkey]; exists {
				union(prev, i)
			} else {
				logicalOwner[lkey] = i
			}
		}
	}

	clusters := map[int][]int{}
	for i := range files {
		r := find(i)
		clusters[r] = append(clusters[r], i)
	}

	var groups []DuplicateGroup
	for _, idxs := range clusters {
		if len(idxs) == 1 {
			f := files[idxs[0]]
			if len(f.refs) > 0 {
				// Normal single referenced library file — neither duplicate nor orphan.
				continue
			}
			// Single unreferenced video file on disk -> Orphan!
			pairKey := computePairKey("orf", []string{f.key})
			if ignoredSet[pairKey] || ignoredSet[f.key] {
				rep.SkippedIgnored++
				continue
			}
			reclaim := reclaimedBytesForStat(f.fi)
			isHL := reclaim == 0 && f.sizeBytes > 0
			titleName := strings.TrimSpace(fileMeta[idxs[0]].titleName)
			if titleName == "" {
				titleName = filepath.Base(filepath.FromSlash(f.relPath))
			}
			entry := DuplicateFileEntry{
				RootID:           f.rootKey,
				RootLabel:        f.rootLabel,
				RelPath:          f.relPath,
				SizeBytes:        f.sizeBytes,
				ReclaimableBytes: reclaim,
				IsHardlink:       isHL,
				Referenced:       false,
				Kind:             "unreferenced",
				TitleID:          fileMeta[idxs[0]].titleID,
				TitleName:        titleName,
				Quality:          displayQuality("", f.parsed),
				SuggestedKeep:    false,
				ModifiedAt:       f.fi.ModTime().UTC().Format(time.RFC3339),
			}
			grp := DuplicateGroup{
				PairKey:      pairKey,
				Category:     "orphan",
				MediaType:    fileMeta[idxs[0]].mediaType,
				TitleID:      fileMeta[idxs[0]].titleID,
				TitleName:    titleName,
				EpisodeLabel: fileMeta[idxs[0]].episodeLabel,
				IsHardlink:   isHL,
				TotalBytes:   f.sizeBytes,
				WastedBytes:  reclaim,
				Files:        []DuplicateFileEntry{entry},
			}
			rep.OrphanCount++
			if isHL {
				rep.HardlinkGroupCount++
			}
			rep.WastedBytes += reclaim
			groups = append(groups, grp)
			continue
		}

		// Cluster of 2+ files: rank entries so the active/highest-quality file is SuggestedKeep.
		sort.Slice(idxs, func(a, b int) bool {
			fa, fb := files[idxs[a]], files[idxs[b]]
			aAvail, bAvail := hasAvailableRef(fa.refs), hasAvailableRef(fb.refs)
			if aAvail != bAvail {
				return aAvail
			}
			aRef, bRef := len(fa.refs) > 0, len(fb.refs) > 0
			if aRef != bRef {
				return aRef
			}
			qa := qualityRankScore(firstMeasuredQuality(fa.refs), fa.parsed)
			qb := qualityRankScore(firstMeasuredQuality(fb.refs), fb.parsed)
			if qa != qb {
				return qa > qb
			}
			if fa.sizeBytes != fb.sizeBytes {
				return fa.sizeBytes > fb.sizeBytes
			}
			return fa.key < fb.key
		})

		fkeys := make([]string, len(idxs))
		for k, idx := range idxs {
			fkeys[k] = files[idx].key
		}
		pairKey := computePairKey("dup", fkeys)
		if ignoredSet[pairKey] {
			rep.SkippedIgnored++
			continue
		}

		// Detect intentional multi-slot movie versions: every file in the group is an active available
		// slot on the same movie title with a distinct slot label (e.g. "4K" + "1080p") and distinct inodes.
		intentionalMultiSlot := isIntentionalMultiSlotCluster(files, idxs)

		var (
			grpTitleID   int64
			grpTitleName string
			grpMediaType string
			grpEpLabel   string
		)
		for _, idx := range idxs {
			m := fileMeta[idx]
			if grpTitleID == 0 && m.titleID > 0 {
				grpTitleID = m.titleID
			}
			if grpTitleName == "" && strings.TrimSpace(m.titleName) != "" {
				grpTitleName = m.titleName
			}
			if grpMediaType == "" && m.mediaType != "" {
				grpMediaType = m.mediaType
			}
			if grpEpLabel == "" && m.episodeLabel != "" {
				grpEpLabel = m.episodeLabel
			}
		}
		if grpTitleName == "" {
			grpTitleName = filepath.Base(filepath.FromSlash(files[idxs[0]].relPath))
		}

		entries := make([]DuplicateFileEntry, len(idxs))
		var keptFIs []os.FileInfo
		var totalBytes, wastedBytes int64
		anyHardlink := false

		for pos, idx := range idxs {
			f := files[idx]
			keep := pos == 0 || intentionalMultiSlot

			sameAsKept := false
			for _, kfi := range keptFIs {
				if os.SameFile(kfi, f.fi) {
					sameAsKept = true
					break
				}
			}
			statReclaim := reclaimedBytesForStat(f.fi)
			isHL := sameAsKept || (statReclaim == 0 && f.sizeBytes > 0)
			// Check if any sibling in the cluster shares this inode so the kept half of a hardlink pair is also badged.
			if !isHL {
				for otherPos, otherIdx := range idxs {
					if otherPos != pos && os.SameFile(f.fi, files[otherIdx].fi) {
						isHL = true
						break
					}
				}
			}
			if isHL {
				anyHardlink = true
			}

			reclaim := int64(0)
			if !keep && !sameAsKept {
				reclaim = statReclaim
			}
			if !sameAsKept {
				totalBytes += f.sizeBytes
			}
			if !intentionalMultiSlot {
				wastedBytes += reclaim
			}
			if keep || sameAsKept {
				keptFIs = append(keptFIs, f.fi)
			}

			entry := DuplicateFileEntry{
				RootID:           f.rootKey,
				RootLabel:        f.rootLabel,
				RelPath:          f.relPath,
				SizeBytes:        f.sizeBytes,
				ReclaimableBytes: reclaim,
				IsHardlink:       isHL,
				Referenced:       len(f.refs) > 0,
				Kind:             "unreferenced",
				TitleID:          grpTitleID,
				TitleName:        grpTitleName,
				Quality:          displayQuality(firstMeasuredQuality(f.refs), f.parsed),
				SuggestedKeep:    keep,
				ModifiedAt:       f.fi.ModTime().UTC().Format(time.RFC3339),
			}
			if len(f.refs) > 0 {
				primary := f.refs[0]
				for _, r := range f.refs {
					if r.status == "available" {
						primary = r
						break
					}
				}
				entry.Kind = primary.kind
				entry.ItemID = primary.itemID
				entry.TitleID = primary.titleID
				if primary.titleName != "" {
					entry.TitleName = primary.titleName
				}
				entry.SlotLabel = primary.slotLabel
			}
			entries[pos] = entry
		}

		category := "duplicate"
		if intentionalMultiSlot {
			category = "intentional_multi_slot"
			wastedBytes = 0
			rep.MultiSlotCount++
		} else if anyHardlink && wastedBytes == 0 {
			category = "hardlink"
			rep.HardlinkGroupCount++
		} else {
			rep.DuplicateGroupCount++
			if anyHardlink {
				rep.HardlinkGroupCount++
			}
		}
		rep.WastedBytes += wastedBytes

		groups = append(groups, DuplicateGroup{
			PairKey:              pairKey,
			Category:             category,
			MediaType:            grpMediaType,
			TitleID:              grpTitleID,
			TitleName:            grpTitleName,
			EpisodeLabel:         grpEpLabel,
			IntentionalMultiSlot: intentionalMultiSlot,
			IsHardlink:           anyHardlink,
			TotalBytes:           totalBytes,
			WastedBytes:          wastedBytes,
			Files:                entries,
		})
	}

	sort.Slice(groups, func(i, j int) bool {
		if groups[i].IntentionalMultiSlot != groups[j].IntentionalMultiSlot {
			return !groups[i].IntentionalMultiSlot
		}
		if groups[i].WastedBytes != groups[j].WastedBytes {
			return groups[i].WastedBytes > groups[j].WastedBytes
		}
		return strings.ToLower(groups[i].TitleName) < strings.ToLower(groups[j].TitleName)
	})
	rep.Groups = groups
	return rep, nil
}

func hasAvailableRef(refs []dbFileRef) bool {
	for _, r := range refs {
		if r.status == "available" {
			return true
		}
	}
	return false
}

func firstMeasuredQuality(refs []dbFileRef) string {
	for _, r := range refs {
		if strings.TrimSpace(r.measuredQuality) != "" {
			return r.measuredQuality
		}
	}
	return ""
}

func isIntentionalMultiSlotCluster(files []*scannedVideoFile, idxs []int) bool {
	if len(idxs) < 2 {
		return false
	}
	var commonTitleID int64
	labels := make(map[string]bool, len(idxs))
	for a := 0; a < len(idxs); a++ {
		f := files[idxs[a]]
		if len(f.refs) != 1 {
			return false
		}
		r := f.refs[0]
		if r.kind != "slot" || r.status != "available" || r.titleID <= 0 {
			return false
		}
		if commonTitleID == 0 {
			commonTitleID = r.titleID
		} else if r.titleID != commonTitleID {
			return false
		}
		lbl := strings.ToLower(strings.TrimSpace(r.slotLabel))
		if lbl == "" || labels[lbl] {
			return false
		}
		labels[lbl] = true
		for b := a + 1; b < len(idxs); b++ {
			if os.SameFile(f.fi, files[idxs[b]].fi) {
				return false
			}
		}
	}
	return true
}

// TrashDuplicateFile moves an unreferenced duplicate or orphan video file into <root>/.vibarr-trash
// on the same volume, refusing files still referenced by active library rows.
func (s *Service) TrashDuplicateFile(ctx context.Context, rootID, relPath string) error {
	_, err := s.TrashDuplicateFileWithOptions(ctx, TrashDuplicateOptions{
		RootID:          rootID,
		RelPath:         relPath,
		DetachRedundant: false,
	})
	return err
}

// TrashDuplicateFileWithOptions moves a duplicate or orphan video file into <root>/.vibarr-trash
// via moveToTrashFor. Files referenced by active library rows are refused unless DetachRedundant is
// true AND another available physical file exists on disk for the same title/episode.
func (s *Service) TrashDuplicateFileWithOptions(ctx context.Context, opts TrashDuplicateOptions) (int64, error) {
	if !s.mu.TryLock() {
		return 0, ErrAlreadyRunning
	}
	defer s.mu.Unlock()

	cleanRel := strings.TrimSpace(opts.RelPath)
	if cleanRel == "" || player.IsTrashPath(cleanRel) {
		return 0, errors.New("invalid or already-trashed relative path")
	}

	_, rootsByID, err := s.resolveAuditRoots(ctx)
	if err != nil {
		return 0, err
	}
	rt, ok := rootsByID[strings.TrimSpace(opts.RootID)]
	if !ok {
		return 0, errors.New("unknown library folder")
	}

	target, fi, missing, why := ResolveForDelete(rt.dir, cleanRel)
	if why != "" {
		return 0, fmt.Errorf("unsafe path refused: %s", why)
	}
	if missing || fi == nil {
		return 0, ErrDuplicateFileNotFound
	}

	cutoff24h := s.now().UTC().Add(-duplicateImportGuard)
	if fi.ModTime().UTC().After(cutoff24h) {
		return 0, ErrRecentImportGuard
	}

	normRel := filepath.ToSlash(filepath.Clean(filepath.FromSlash(cleanRel)))
	key := fileKey(rt.rootKey, normRel)

	refsByKey, activeFinalPaths, err := s.loadAllDBFileRefs(ctx)
	if err != nil {
		return 0, err
	}
	if activeFinalPaths[key] || (rt.dbID != "" && activeFinalPaths[fileKey(rt.dbID, normRel)]) {
		return 0, ErrRecentImportGuard
	}

	refs := refsByKey[key]
	if len(refs) == 0 {
		// Also refuse if another case-variant path in the same root resolves to this exact physical file.
		realRoot, rerr := resolveRealMediaRoot(rt.dir)
		if rerr != nil {
			return 0, rerr
		}
		wantLower := strings.ToLower(key)
		for otherKey, otherRefs := range refsByKey {
			if strings.ToLower(otherKey) != wantLower {
				continue
			}
			_, otherRel, ok := strings.Cut(otherKey, "\x00")
			if !ok {
				continue
			}
			if st, serr := os.Stat(filepath.Join(realRoot, filepath.FromSlash(otherRel))); serr == nil && os.SameFile(fi, st) {
				refs = otherRefs
				break
			}
		}
	}

	var activeRefs []dbFileRef
	for _, r := range refs {
		if r.kind == "channel" {
			return 0, ErrDuplicateStillReferenced
		}
		if r.status == "available" {
			activeRefs = append(activeRefs, r)
		}
	}

	runIt := RunItem{
		RelPath:   normRel,
		TitleName: filepath.Base(filepath.FromSlash(normRel)),
		SizeBytes: fi.Size(),
		rootKey:   rt.rootKey,
	}

	if len(activeRefs) > 0 {
		if !opts.DetachRedundant {
			return 0, ErrDuplicateStillReferenced
		}
		for _, ar := range activeRefs {
			if isAfterTime(ar.updatedAt, cutoff24h) {
				return 0, ErrRecentImportGuard
			}
			hasSibling, serr := s.hasOtherPhysicalCopy(ctx, ar, fi, rootsByID)
			if serr != nil {
				return 0, serr
			}
			if !hasSibling {
				return 0, ErrLastAvailableCopy
			}
		}
		primary := activeRefs[0]
		runIt.Kind = primary.kind
		runIt.ItemID = primary.itemID
		runIt.TitleID = primary.titleID
		runIt.TitleName = primary.titleName
	}

	var trashID int64
	var moveErr error
	for attempt := 0; attempt < 2; attempt++ {
		trashID, moveErr = s.moveToTrashFor(ctx, rt.dir, library.RootID(rt.rootKey), target, fi, runIt, 0, fi.Size(), reasonDuplicate)
		if moveErr == nil || !strings.Contains(moveErr.Error(), "UNIQUE") {
			break
		}
	}
	if moveErr != nil {
		return 0, moveErr
	}

	if len(activeRefs) > 0 {
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		for _, ar := range activeRefs {
			_ = s.markPruned(wctx, ar.kind, ar.itemID, ar.relPath)
		}
		cancel()
	}
	return trashID, nil
}

// hasOtherPhysicalCopy verifies that another available slot/episode row for the same movie or TV
// episode points to a distinct, physically present video file on disk before allowing detach.
func (s *Service) hasOtherPhysicalCopy(ctx context.Context, ar dbFileRef, targetFI os.FileInfo, rootsByID map[string]auditRoot) (bool, error) {
	var (
		rows *sql.Rows
		err  error
	)
	switch ar.kind {
	case "slot":
		rows, err = s.dbm.ReadMain().QueryContext(ctx,
			"SELECT CASE WHEN "+library.OnMainRootSQL("sl")+" THEN '' ELSE "+library.EffectiveRootSQL("sl")+" END, sl.file_path "+
				"FROM slots sl INNER JOIN titles t ON t.id = sl.title_id "+
				"WHERE sl.status = 'available' AND sl.file_path != '' AND sl.id <> ? "+
				"AND (sl.title_id = ? OR (? > 0 AND t.media_type = 'movie' AND t.tmdb_id = ?))",
			ar.itemID, ar.titleID, ar.tmdbID, ar.tmdbID,
		)
	case "episode":
		rows, err = s.dbm.ReadMain().QueryContext(ctx,
			"SELECT CASE WHEN "+library.OnMainRootSQL("ep")+" THEN '' ELSE "+library.EffectiveRootSQL("ep")+" END, ep.file_path "+
				"FROM episodes ep INNER JOIN titles t ON t.id = ep.title_id "+
				"WHERE ep.status = 'available' AND ep.file_path != '' AND ep.id <> ? "+
				"AND ep.season_number = ? AND ep.episode_number = ? "+
				"AND (ep.title_id = ? OR (? > 0 AND t.media_type = 'tv' AND t.tmdb_id = ?))",
			ar.itemID, ar.seasonNum, ar.episodeNum, ar.titleID, ar.tmdbID, ar.tmdbID,
		)
	default:
		return false, nil
	}
	if err != nil {
		return false, err
	}
	type candPath struct{ rootKey, rel string }
	var cands []candPath
	for rows.Next() {
		var rk, fp string
		if err := rows.Scan(&rk, &fp); err != nil {
			_ = rows.Close()
			return false, err
		}
		cands = append(cands, candPath{rootKey: rk, rel: fp})
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return false, err
	}
	_ = rows.Close()

	for _, c := range cands {
		rt, ok := rootsByID[c.rootKey]
		if !ok {
			continue
		}
		_, otherFI, missing, why := ResolveForDelete(rt.dir, c.rel)
		if why == "" && !missing && otherFI != nil && !os.SameFile(targetFI, otherFI) {
			return true, nil
		}
	}
	return false, nil
}

// ListDuplicateIgnores returns all saved duplicate ignore rules ordered newest first.
func (s *Service) ListDuplicateIgnores(ctx context.Context) ([]DuplicateIgnoreEntry, error) {
	rows, err := s.dbm.ReadMain().QueryContext(ctx,
		"SELECT pair_key, note, created_at FROM duplicate_ignores ORDER BY created_at DESC, pair_key ASC LIMIT ?",
		maxDuplicateIgnores,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DuplicateIgnoreEntry{}
	for rows.Next() {
		var e DuplicateIgnoreEntry
		if err := rows.Scan(&e.PairKey, &e.Note, &e.CreatedAt); err != nil {
			return nil, err
		}
		e.ID = e.PairKey
		out = append(out, e)
	}
	return out, rows.Err()
}

func validPairKey(k string) bool {
	if len(k) < 3 || len(k) > 160 {
		return false
	}
	for _, r := range k {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == ':' {
			continue
		}
		return false
	}
	return true
}

// AddDuplicateIgnore saves or updates an ignored duplicate pair_key (capped at maxDuplicateIgnores rows).
func (s *Service) AddDuplicateIgnore(ctx context.Context, pairKey, note string) (DuplicateIgnoreEntry, error) {
	key := strings.TrimSpace(pairKey)
	if !validPairKey(key) {
		return DuplicateIgnoreEntry{}, ErrInvalidIgnoreKey
	}
	cleanNote := db.SanitizeText(note, 240)
	now := s.now().UTC().Format(time.RFC3339)

	err := s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO duplicate_ignores (pair_key, note, created_at) VALUES (?, ?, ?) "+
				"ON CONFLICT(pair_key) DO UPDATE SET note = excluded.note, created_at = excluded.created_at",
			key, cleanNote, now,
		); err != nil {
			return err
		}
		var total int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM duplicate_ignores").Scan(&total); err == nil && total > maxDuplicateIgnores {
			excess := total - maxDuplicateIgnores
			_, _ = tx.ExecContext(ctx,
				"DELETE FROM duplicate_ignores WHERE pair_key IN (SELECT pair_key FROM duplicate_ignores ORDER BY created_at ASC LIMIT ?)",
				excess,
			)
		}
		return nil
	})
	if err != nil {
		return DuplicateIgnoreEntry{}, err
	}
	return DuplicateIgnoreEntry{
		ID:        key,
		PairKey:   key,
		Note:      cleanNote,
		CreatedAt: now,
	}, nil
}

// RemoveDuplicateIgnore deletes an ignored duplicate entry by pair_key (or numeric rowid fallback).
func (s *Service) RemoveDuplicateIgnore(ctx context.Context, idOrKey string) error {
	key := strings.TrimSpace(idOrKey)
	if key == "" || len(key) > 200 {
		return ErrInvalidIgnoreKey
	}
	return s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "DELETE FROM duplicate_ignores WHERE pair_key = ?", key)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			return nil
		}
		if rowID, perr := strconv.ParseInt(key, 10, 64); perr == nil && rowID > 0 {
			res2, err2 := tx.ExecContext(ctx, "DELETE FROM duplicate_ignores WHERE rowid = ?", rowID)
			if err2 != nil {
				return err2
			}
			if n2, _ := res2.RowsAffected(); n2 > 0 {
				return nil
			}
		}
		return ErrIgnoreNotFound
	})
}
