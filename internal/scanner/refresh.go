package scanner

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/decision"
	"github.com/vibarr/vibarr/internal/player"
)

func normRefreshTitle(s string) string {
	folded := strings.ToLower(FoldLatinDiacritics(strings.TrimSpace(s)))
	var b strings.Builder
	b.Grow(len(folded))
	for _, r := range folded {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// refreshWalkMaxFiles is how many video files one walk of a folder returns before it is split.
var refreshWalkMaxFiles = 20000

// RefreshRoot describes one library root folder to scan when refreshing tracked titles.
type RefreshRoot struct {
	ID     string
	MainID string
	Path   string
}

// RefreshResult summarizes what changed during a library disk refresh.
type RefreshResult struct {
	ScannedRoots      int      `json:"scanned_roots"`
	Matched           int      `json:"matched"`
	Updated           int      `json:"updated"`
	ClearedMissing    int      `json:"cleared_missing"`
	RequestsFulfilled int      `json:"requests_fulfilled"`
	Warnings          []string `json:"warnings,omitempty"`
}

type trackedTitle struct {
	ID        int64
	MediaType string // movie | tv
	Title     string
	NormTitle string
	Year      int
	TMDBID    int64
}

// RefreshTrackedLibrary scans configured library root folders on disk to keep tracked movies,
// TV episodes, and open approved requests in sync with actual files (for example after Sonarr,
// Radarr, or manual drops add or move videos). It never wipes availability for an unmounted
// or inaccessible root folder.
func RefreshTrackedLibrary(ctx context.Context, dbm *db.Manager, roots []RefreshRoot) (RefreshResult, error) {
	res := RefreshResult{}
	if dbm == nil {
		return res, nil
	}

	moviesByNorm, tvByNorm, err := loadTrackedTitles(ctx, dbm)
	if err != nil {
		return res, err
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	seenPaths := map[string]bool{}

	for _, root := range roots {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		cleanRoot := filepath.Clean(strings.TrimSpace(root.Path))
		if cleanRoot == "" || cleanRoot == "." {
			continue
		}
		if seenPaths[cleanRoot] {
			continue
		}
		seenPaths[cleanRoot] = true

		fi, statErr := os.Stat(cleanRoot)
		if statErr != nil || !fi.IsDir() {
			res.Warnings = append(res.Warnings, fmt.Sprintf("Skipped unavailable root %q", cleanRoot))
			continue
		}
		entries, readErr := os.ReadDir(cleanRoot)
		if readErr != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("Skipped unreadable root %q", cleanRoot))
			continue
		}

		target := RootTarget{ID: root.ID, MainID: root.MainID}
		existingPaths := QueryExistingPathsIn(ctx, dbm, target)

		// Mount guard: if this root previously held tracked files in the database but now reads
		// as completely empty, assume the NAS/share is unmounted and refuse to clear anything.
		if len(entries) == 0 && len(existingPaths) > 0 {
			res.Warnings = append(res.Warnings, fmt.Sprintf("Skipped missing-file check for %q (folder looks empty/unmounted)", cleanRoot))
			continue
		}

		res.ScannedRoots++

		// 1. Re-verify currently available slots and episodes on this root.
		cleared, kept, cerr := clearVanishedFilesInRoot(ctx, dbm, cleanRoot, target, now)
		if cerr != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("Missing-file check for %q failed: %v", cleanRoot, cerr))
		} else {
			res.ClearedMissing += cleared
		}
		if kept > 0 {
			res.Warnings = append(res.Warnings, fmt.Sprintf("Kept %d file(s) in %q listed as available although they were not found: their storage looks offline", kept, cleanRoot))
		}

		// Rebuild existing path set after any cleared missing rows so moved/replaced files can re-link.
		if cleared > 0 {
			existingPaths = QueryExistingPathsIn(ctx, dbm, target)
		}

		// 2. Walk disk for unlinked video files and match them to tracked movies & TV shows.
		if len(moviesByNorm) == 0 && len(tvByNorm) == 0 {
			continue
		}
		var matched, updated, elsewhere int
		var merr error
		overfull, werr := walkInParts(ctx, cleanRoot, "", func(cands []Candidate) error {
			m, u, e, lerr := linkCandidatesToTracked(ctx, dbm, target, cands, existingPaths, moviesByNorm, tvByNorm, now)
			matched, updated, elsewhere = matched+m, updated+u, elsewhere+e
			// A folder that is walked again in parts returns these files a second time.
			for _, c := range cands {
				existingPaths[PathKey(c.RelPath)] = true
			}
			merr = lerr
			return lerr
		})
		if merr != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("Link %q failed: %v", cleanRoot, merr))
		} else if werr != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("Walk %q failed: %v", cleanRoot, werr))
		}
		for _, dir := range overfull {
			res.Warnings = append(res.Warnings, fmt.Sprintf("Some files in %q were not checked: too many files in one folder", filepath.Join(cleanRoot, filepath.FromSlash(dir))))
		}
		if elsewhere > 0 {
			res.Warnings = append(res.Warnings, fmt.Sprintf("Skipped %d file(s) in %q whose title already lives in another library folder", elsewhere, cleanRoot))
		}
		res.Matched += matched
		res.Updated += updated
	}

	// 3. Auto-fulfill any approved requests whose requested titles, seasons or episodes are now collected.
	fulfilled, ferr := fulfillCollectedRequests(ctx, dbm, now)
	if ferr == nil {
		res.RequestsFulfilled = fulfilled
	}

	return res, nil
}

// walkInParts hands every video file under sub to visit. A folder with more files than one walk
// returns is finished subfolder by subfolder. overfull lists folders whose own files did not all fit.
func walkInParts(ctx context.Context, root, sub string, visit func([]Candidate) error) (overfull []string, err error) {
	cands, stats, err := Walk(ctx, root, WalkOptions{MaxFiles: refreshWalkMaxFiles, SubPath: sub})
	if err != nil {
		return nil, err
	}
	if err := visit(cands); err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if !stats.Truncated {
		return nil, nil
	}

	// Walk goes in name order, so everything before the entry it stopped in is already done.
	stoppedIn := ""
	if len(cands) > 0 {
		rel := strings.TrimPrefix(strings.TrimPrefix(cands[len(cands)-1].RelPath, sub), "/")
		stoppedIn, _, _ = strings.Cut(rel, "/")
	}
	entries, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(sub)))
	if err != nil {
		return nil, err
	}
	filesLeft := false
	for _, e := range entries {
		if e.Name() < stoppedIn || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if !e.IsDir() {
			filesLeft = filesLeft || (e.Name() > stoppedIn && player.IsVideoExt(filepath.Ext(e.Name())))
			continue
		}
		more, werr := walkInParts(ctx, root, path.Join(sub, e.Name()), visit)
		overfull = append(overfull, more...)
		if werr != nil {
			if ctx.Err() != nil {
				return overfull, ctx.Err()
			}
			err = werr
		}
	}
	if filesLeft {
		overfull = append(overfull, sub)
	}
	return overfull, err
}

func loadTrackedTitles(ctx context.Context, dbm *db.Manager) (map[string][]trackedTitle, map[string][]trackedTitle, error) {
	movies := map[string][]trackedTitle{}
	tv := map[string][]trackedTitle{}
	rows, err := dbm.ReadMain().QueryContext(ctx,
		"SELECT id, media_type, title, year, COALESCE(tmdb_id, 0) FROM titles WHERE media_type IN ('movie', 'tv')")
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var tt trackedTitle
		if err := rows.Scan(&tt.ID, &tt.MediaType, &tt.Title, &tt.Year, &tt.TMDBID); err != nil {
			continue
		}
		tt.NormTitle = normRefreshTitle(tt.Title)
		if tt.NormTitle == "" {
			continue
		}
		if tt.MediaType == "tv" {
			tv[tt.NormTitle] = append(tv[tt.NormTitle], tt)
		} else {
			movies[tt.NormTitle] = append(movies[tt.NormTitle], tt)
		}
	}
	return movies, tv, rows.Err()
}

// clearVanishedFilesInRoot marks tracked files that are gone from disk as missing. kept counts the
// files it left alone because their storage looks offline.
func clearVanishedFilesInRoot(ctx context.Context, dbm *db.Manager, rootPath string, target RootTarget, now string) (cleared, kept int, err error) {
	cond, extra := target.rootCond()

	type rowRef struct {
		id      int64
		relPath string
		topDir  string
		title   string
		year    int
	}
	topSegment := func(rel string) string {
		s := strings.TrimPrefix(filepath.ToSlash(rel), "/")
		if idx := strings.IndexByte(s, '/'); idx > 0 {
			return s[:idx]
		}
		return ""
	}
	var missingSlots []rowRef
	var missingEps []rowRef
	trackedByTop := map[string]int{}
	missingByTop := map[string]int{}
	liveDirs := map[string]bool{} // folders that still hold a readable tracked file at any depth

	// Check available movie slots.
	slotRows, err := dbm.ReadMain().QueryContext(ctx,
		"SELECT x.id, x.file_path, COALESCE(ti.title, ''), COALESCE(ti.year, 0) FROM slots x LEFT JOIN titles ti ON ti.id = x.title_id WHERE x.status = 'available' AND x.file_path != '' AND "+cond, extra...)
	if err != nil {
		return 0, 0, err
	}
	var slots []rowRef
	for slotRows.Next() {
		var r rowRef
		if serr := slotRows.Scan(&r.id, &r.relPath, &r.title, &r.year); serr != nil {
			_ = slotRows.Close()
			return 0, 0, serr
		}
		r.topDir = topSegment(r.relPath)
		slots = append(slots, r)
	}
	slotErr := slotRows.Err()
	_ = slotRows.Close()
	if slotErr != nil {
		return 0, 0, slotErr
	}
	for _, r := range slots {
		if r.topDir != "" {
			trackedByTop[r.topDir]++
		}
		full, rerr := player.SafeResolve(rootPath, r.relPath)
		if rerr != nil {
			continue
		}
		if _, err := os.Stat(full); err != nil && os.IsNotExist(err) {
			missingSlots = append(missingSlots, r)
			if r.topDir != "" {
				missingByTop[r.topDir]++
			}
		} else if err == nil {
			markLiveDirs(liveDirs, r.relPath)
		}
	}

	// Check available TV episodes.
	epRows, err := dbm.ReadMain().QueryContext(ctx,
		"SELECT x.id, x.file_path, COALESCE(ti.title, ''), COALESCE(ti.year, 0) FROM episodes x LEFT JOIN titles ti ON ti.id = x.title_id WHERE x.status = 'available' AND x.file_path != '' AND "+cond, extra...)
	if err != nil {
		return 0, 0, err
	}
	var eps []rowRef
	for epRows.Next() {
		var r rowRef
		if serr := epRows.Scan(&r.id, &r.relPath, &r.title, &r.year); serr != nil {
			_ = epRows.Close()
			return 0, 0, serr
		}
		r.topDir = topSegment(r.relPath)
		eps = append(eps, r)
	}
	epErr := epRows.Err()
	_ = epRows.Close()
	if epErr != nil {
		return 0, 0, epErr
	}
	for _, r := range eps {
		if r.topDir != "" {
			trackedByTop[r.topDir]++
		}
		full, rerr := player.SafeResolve(rootPath, r.relPath)
		if rerr != nil {
			continue
		}
		if _, err := os.Stat(full); err != nil && os.IsNotExist(err) {
			missingEps = append(missingEps, r)
			if r.topDir != "" {
				missingByTop[r.topDir]++
			}
		} else if err == nil {
			markLiveDirs(liveDirs, r.relPath)
		}
	}

	totalMissing := len(missingSlots) + len(missingEps)
	if totalMissing == 0 {
		return 0, 0, nil
	}

	// Mass-vanish safety guard: an unmounted share that still contains a stub directory
	// (such as lost+found, @eaDir, or an empty movies/ folder) must never wipe the library. When
	// many files vanish at once, only those next to a tracked file that is still readable are cleared.
	totalTracked := len(slots) + len(eps)
	massVanish := (totalTracked >= 5 && totalMissing*4 > totalTracked) || (totalTracked >= 3 && totalMissing == totalTracked)

	// Sub-mount safety guard: if a top-level folder inside a shared root (e.g. Movies/ or TV/)
	// is a separate NAS mount that went offline, its tracked files can all vanish while the rest
	// of the root stays below the global threshold. Protect any top-level folder that holds at
	// least 3 tracked files when all of them vanished and the folder is missing or empty.
	guardedTopDirs := map[string]bool{}
	for topDir, tracked := range trackedByTop {
		missing := missingByTop[topDir]
		if tracked < 3 || missing != tracked {
			continue
		}
		subPath, serr := player.SafeResolve(rootPath, topDir)
		if serr != nil {
			guardedTopDirs[topDir] = true
			continue
		}
		entries, rerr := os.ReadDir(subPath)
		if rerr != nil || len(entries) == 0 {
			guardedTopDirs[topDir] = true
		}
	}
	keepOffline := func(rows []rowRef) []rowRef {
		gone := rows[:0]
		for _, r := range rows {
			if (massVanish || guardedTopDirs[r.topDir]) && !liveDirs[libraryDirOf(r.relPath, r.title, r.year)] {
				kept++
				continue
			}
			gone = append(gone, r)
		}
		return gone
	}
	missingSlots = keepOffline(missingSlots)
	missingEps = keepOffline(missingEps)
	if kept > 0 {
		slog.Warn("library refresh kept vanished files: their storage appears unmounted or offline",
			"root", rootPath, "tracked", totalTracked, "missing", totalMissing, "kept", kept)
	}
	if len(missingSlots)+len(missingEps) == 0 {
		return 0, kept, nil
	}

	err = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		for _, r := range missingSlots {
			res, uerr := tx.ExecContext(ctx,
				"UPDATE slots SET status = 'missing', file_path = '', root_id = NULL, updated_at = ? WHERE id = ? AND status = 'available' AND file_path = ?",
				now, r.id, r.relPath)
			if uerr == nil {
				if n, _ := res.RowsAffected(); n > 0 {
					cleared++
				}
			}
		}
		for _, r := range missingEps {
			res, uerr := tx.ExecContext(ctx,
				"UPDATE episodes SET status = 'missing', file_path = '', root_id = NULL, updated_at = ? WHERE id = ? AND status = 'available' AND file_path = ?",
				now, r.id, r.relPath)
			if uerr == nil {
				if n, _ := res.RowsAffected(); n > 0 {
					cleared++
				}
			}
		}
		return nil
	})
	return cleared, kept, err
}

// markLiveDirs records every folder above relPath, up to the library root ("").
func markLiveDirs(live map[string]bool, relPath string) {
	dir := strings.TrimPrefix(filepath.ToSlash(relPath), "/")
	for dir != "" {
		dir = dir[:max(strings.LastIndexByte(dir, '/'), 0)]
		live[dir] = true
	}
}

// libraryDirOf returns the folder that holds the title's own folder, such as "Movies" for
// "Movies/Film (2020)/film.mkv", or the file's folder when no folder is named after the title.
func libraryDirOf(relPath, title string, year int) string {
	parts := strings.Split(strings.TrimPrefix(filepath.ToSlash(relPath), "/"), "/")
	dirs := parts[:len(parts)-1]
	if norm := normRefreshTitle(title); norm != "" {
		for i, name := range dirs {
			bare := name
			if cut := strings.IndexAny(name, "([{"); cut > 0 {
				bare = name[:cut]
			}
			if normRefreshTitle(bare) == norm ||
				(year > 0 && strings.HasPrefix(normRefreshTitle(name), fmt.Sprintf("%s%d", norm, year))) {
				return strings.Join(dirs[:i], "/")
			}
		}
	}
	return strings.Join(dirs, "/")
}

func matchTrackedTitle(byNorm map[string][]trackedTitle, parsedTitle string, parsedYear int) (trackedTitle, bool) {
	norm := normRefreshTitle(parsedTitle)
	if norm == "" {
		return trackedTitle{}, false
	}
	cands := byNorm[norm]
	if len(cands) == 0 {
		return trackedTitle{}, false
	}
	if len(cands) == 1 {
		c := cands[0]
		// Reject obvious remake year mismatch (> 2 years apart when both carry a year).
		if parsedYear > 0 && c.Year > 0 && absInt(parsedYear-c.Year) > 2 {
			return trackedTitle{}, false
		}
		return c, true
	}
	if parsedYear > 0 {
		for _, c := range cands {
			if c.Year == parsedYear {
				return c, true
			}
		}
		for _, c := range cands {
			if c.Year > 0 && absInt(parsedYear-c.Year) <= 1 {
				return c, true
			}
		}
	}
	return trackedTitle{}, false
}

func absInt(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

func linkCandidatesToTracked(
	ctx context.Context,
	dbm *db.Manager,
	target RootTarget,
	cands []Candidate,
	existingPaths map[string]bool,
	moviesByNorm map[string][]trackedTitle,
	tvByNorm map[string][]trackedTitle,
	now string,
) (matched, updated, elsewhere int, err error) {
	type pendingLink struct {
		cand  Candidate
		title trackedTitle
	}
	var pending []pendingLink
	for _, c := range cands {
		if c.AlreadyImported || existingPaths[PathKey(c.RelPath)] {
			continue
		}
		if c.Parsed.Kind == KindEpisode {
			if c.Parsed.IsSeasonPack && c.Parsed.Episode == 0 {
				continue
			}
			if tt, ok := matchTrackedTitle(tvByNorm, c.Parsed.Title, c.Parsed.Year); ok {
				pending = append(pending, pendingLink{cand: c, title: tt})
			}
		} else {
			if tt, ok := matchTrackedTitle(moviesByNorm, c.Parsed.Title, c.Parsed.Year); ok {
				pending = append(pending, pendingLink{cand: c, title: tt})
			}
		}
	}
	if len(pending) == 0 {
		return 0, 0, 0, nil
	}

	// Read before the write transaction: the main database has a single connection.
	profiles, err := decision.NewStore(dbm).ListAll(ctx)
	if err != nil {
		return 0, 0, 0, err
	}
	const chunkSize = 100
	for start := 0; start < len(pending); start += chunkSize {
		end := start + chunkSize
		if end > len(pending) {
			end = len(pending)
		}
		chunk := pending[start:end]
		chunkElsewhere := 0
		err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
			chunkElsewhere = 0
			for _, pl := range chunk {
				rel := strings.TrimPrefix(filepath.ToSlash(pl.cand.RelPath), "/")
				if _, owned := findOwnerByPath(ctx, tx, rel, target); owned {
					continue
				}
				if err := checkTitleRootAllowed(ctx, tx, pl.title.ID, target); err != nil {
					chunkElsewhere++
					continue
				}
				mqJSON, _ := json.Marshal(struct {
					Resolution string   `json:"resolution"`
					Source     string   `json:"source"`
					Codec      string   `json:"codec"`
					HDR        []string `json:"hdr,omitempty"`
					Audio      []string `json:"audio,omitempty"`
				}{
					Resolution: pl.cand.Parsed.Quality.Resolution,
					Source:     pl.cand.Parsed.Quality.Source,
					Codec:      pl.cand.Parsed.Quality.Codec,
					HDR:        pl.cand.Parsed.Quality.HDR,
					Audio:      pl.cand.Parsed.Quality.Audio,
				})

				if pl.title.MediaType == "movie" {
					// Prefer filling the open slot this file fits so requested movies flip to available cleanly.
					quality := pl.cand.Parsed.Quality
					slotID, err := openVersionNamed(ctx, tx, pl.title.ID, rel)
					if err == nil && slotID == 0 {
						slotID, _, err = OpenVersionFor(ctx, tx, pl.title.ID, quality.Resolution, quality.Edition, profiles)
					}
					if err != nil {
						return err
					}
					if slotID > 0 {
						if err := claimTitleRoot(ctx, tx, pl.title.ID, target, rel, false, 0, now); err != nil {
							chunkElsewhere++
							continue
						}
						if _, uerr := tx.ExecContext(ctx,
							"UPDATE slots SET status = 'available', file_path = ?, file_size_bytes = ?, measured_quality = ?, updated_at = ? WHERE id = ?",
							rel, pl.cand.SizeBytes, string(mqJSON), now, slotID,
						); uerr == nil {
							if err := stampRoot(ctx, tx, "slots", pl.title.ID, rel, target); err != nil {
								return err
							}
							matched++
						}
						continue
					}
					if err := claimTitleRoot(ctx, tx, pl.title.ID, target, rel, false, 0, now); err != nil {
						chunkElsewhere++
						continue
					}
					action, _, uerr := upsertMovieSlot(
						ctx, tx, pl.title.ID,
						pl.cand.Parsed.SlotLabel, pl.cand.Parsed.Profile, pl.cand.Parsed.Quality.Edition,
						rel, pl.cand.SizeBytes, string(mqJSON), now,
					)
					if uerr == nil && action != "skipped" {
						if err := stampRoot(ctx, tx, "slots", pl.title.ID, rel, target); err != nil {
							return err
						}
						if action == "updated" {
							updated++
						} else {
							matched++
						}
					}
					continue
				}

				// TV episode matching
				season := pl.cand.Parsed.Season
				ep := pl.cand.Parsed.Episode
				epEnd := pl.cand.Parsed.EpisodeEnd
				absNum := pl.cand.Parsed.Absolute
				if absNum > 0 {
					var dbS, dbE int
					if err := tx.QueryRowContext(ctx,
						"SELECT season_number, episode_number FROM episodes WHERE title_id = ? AND absolute_number = ? LIMIT 1",
						pl.title.ID, absNum,
					).Scan(&dbS, &dbE); err == nil && dbE > 0 {
						season = dbS
						ep = dbE
						if epEnd > absNum && epEnd-absNum <= 6 {
							epEnd = dbE + (epEnd - absNum)
						} else {
							epEnd = dbE
						}
					}
				}
				if ep <= 0 && pl.cand.Parsed.AirDate != "" {
					var dbS, dbE int
					if err := tx.QueryRowContext(ctx,
						"SELECT season_number, episode_number FROM episodes WHERE title_id = ? AND air_date = ? LIMIT 1",
						pl.title.ID, pl.cand.Parsed.AirDate,
					).Scan(&dbS, &dbE); err == nil && dbE > 0 {
						season, ep, epEnd = dbS, dbE, dbE
					}
				}
				if season < 0 || ep <= 0 {
					continue
				}
				if epEnd < ep {
					epEnd = ep
				}
				if epEnd-ep > 6 {
					epEnd = ep + 6
				}
				if err := claimTitleRoot(ctx, tx, pl.title.ID, target, rel, true, season, now); err != nil {
					chunkElsewhere++
					continue
				}
				anyLinked := false
				for eNum := ep; eNum <= epEnd; eNum++ {
					if err := upsertEpisode(ctx, tx, pl.title.ID, season, eNum, absNum, rel, pl.cand.SizeBytes, string(mqJSON), now); err == nil {
						anyLinked = true
					}
				}
				if anyLinked {
					if err := stampRoot(ctx, tx, "episodes", pl.title.ID, rel, target); err != nil {
						return err
					}
					matched++
				}
			}
			return nil
		})
		elsewhere += chunkElsewhere
		if err != nil {
			return matched, updated, elsewhere, err
		}
	}
	return matched, updated, elsewhere, nil
}

func fulfillCollectedRequests(ctx context.Context, dbm *db.Manager, now string) (int, error) {
	type openReq struct {
		id        int64
		mediaType string
		tmdbID    int64
		title     string
		year      int
	}
	rows, err := dbm.ReadMain().QueryContext(ctx,
		"SELECT id, media_type, COALESCE(tmdb_id, 0), title, COALESCE(year, 0) FROM requests WHERE status = 'approved'")
	if err != nil {
		return 0, err
	}
	var reqs []openReq
	for rows.Next() {
		var r openReq
		if rows.Scan(&r.id, &r.mediaType, &r.tmdbID, &r.title, &r.year) == nil {
			reqs = append(reqs, r)
		}
	}
	_ = rows.Close()
	if len(reqs) == 0 {
		return 0, nil
	}

	var toFulfill []int64
	for _, r := range reqs {
		var tid int64
		if r.tmdbID > 0 {
			_ = dbm.ReadMain().QueryRowContext(ctx,
				"SELECT id FROM titles WHERE media_type = ? AND tmdb_id = ? LIMIT 1",
				r.mediaType, r.tmdbID,
			).Scan(&tid)
		}
		if tid == 0 && strings.TrimSpace(r.title) != "" {
			if r.year > 0 {
				if r.tmdbID > 0 {
					_ = dbm.ReadMain().QueryRowContext(ctx,
						"SELECT id FROM titles WHERE media_type = ? AND lower(title) = lower(?) AND year = ? AND (tmdb_id IS NULL OR tmdb_id = 0) LIMIT 1",
						r.mediaType, strings.TrimSpace(r.title), r.year,
					).Scan(&tid)
				} else {
					_ = dbm.ReadMain().QueryRowContext(ctx,
						"SELECT id FROM titles WHERE media_type = ? AND lower(title) = lower(?) AND year = ? LIMIT 1",
						r.mediaType, strings.TrimSpace(r.title), r.year,
					).Scan(&tid)
				}
			} else if r.tmdbID <= 0 {
				_ = dbm.ReadMain().QueryRowContext(ctx,
					"SELECT id FROM titles WHERE media_type = ? AND lower(title) = lower(?) ORDER BY id DESC LIMIT 1",
					r.mediaType, strings.TrimSpace(r.title),
				).Scan(&tid)
			}
		}
		if tid == 0 {
			continue
		}
		done, derr := requestCollected(ctx, dbm, r.id, tid, r.mediaType, now)
		if derr != nil {
			return 0, derr
		}
		if done {
			toFulfill = append(toFulfill, r.id)
		}
	}
	if len(toFulfill) == 0 {
		return 0, nil
	}

	fulfilled := 0
	err = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		for _, id := range toFulfill {
			res, uerr := tx.ExecContext(ctx,
				"UPDATE requests SET status = 'fulfilled', updated_at = ? WHERE id = ? AND status = 'approved'",
				now, id)
			if uerr == nil {
				if n, _ := res.RowsAffected(); n > 0 {
					fulfilled++
				}
			}
		}
		return nil
	})
	return fulfilled, err
}

// requestCollected reports whether everything an approved request asked for is in the library: any
// version of a movie, every aired episode of each requested season, each requested episode, or, for
// a whole show, every aired episode that is monitored, specials aside.
func requestCollected(ctx context.Context, dbm *db.Manager, requestID, titleID int64, mediaType, now string) (bool, error) {
	if mediaType != "tv" {
		var have bool
		err := dbm.ReadMain().QueryRowContext(ctx,
			"SELECT EXISTS(SELECT 1 FROM slots WHERE title_id = ? AND status = 'available')", titleID).Scan(&have)
		return have, err
	}

	type target struct {
		scope           string
		season, episode int
	}
	rows, err := dbm.ReadMain().QueryContext(ctx,
		"SELECT scope, season_number, episode_number FROM request_targets WHERE request_id = ?", requestID)
	if err != nil {
		return false, err
	}
	var targets []target
	for rows.Next() {
		var t target
		if err := rows.Scan(&t.scope, &t.season, &t.episode); err != nil {
			_ = rows.Close()
			return false, err
		}
		targets = append(targets, t)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return false, err
	}
	if len(targets) == 0 {
		targets = []target{{scope: "title"}}
	}

	today := now[:len("2006-01-02")]
	for _, t := range targets {
		where, args := "e.season_number > 0 AND (e.monitored = 1 OR e.status = 'available')", []any{titleID}
		switch t.scope {
		case "season":
			where, args = "e.season_number = ?", append(args, t.season)
		case "episode":
			where, args = "e.season_number = ? AND e.episode_number = ?", append(args, t.season, t.episode)
		}
		// An undated episode of a synced show that has dated ones has not been announced yet.
		var total, ready int
		if err := dbm.ReadMain().QueryRowContext(ctx,
			"SELECT COUNT(*), COALESCE(SUM(e.status = 'available'), 0) FROM episodes e JOIN titles t ON t.id = e.title_id "+
				"WHERE e.title_id = ? AND "+where+" AND (e.status = 'available' OR (e.air_date <= ? AND NOT (e.air_date = '' AND t.meta_synced_at != '' "+
				"AND EXISTS (SELECT 1 FROM episodes d WHERE d.title_id = e.title_id AND d.air_date != ''))))",
			append(args, today)...,
		).Scan(&total, &ready); err != nil {
			return false, err
		}
		if total == 0 || ready < total {
			return false, nil
		}
	}
	return true, nil
}
