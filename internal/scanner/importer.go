package scanner

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/decision"
	"github.com/vibarr/vibarr/internal/library"
	"github.com/vibarr/vibarr/internal/metadata"
	"github.com/vibarr/vibarr/internal/player"
)

type ImportItem struct {
	RelPath         string `json:"rel_path"`
	Kind            Kind   `json:"kind"` // movie | episode
	TMDBID          int64  `json:"tmdb_id"`
	Title           string `json:"title"`
	Year            int    `json:"year"`
	Overview        string `json:"overview"`
	PosterURL       string `json:"poster_url"`
	Season          int    `json:"season"`
	Episode         int    `json:"episode"`
	EpisodeEnd      int    `json:"episode_end"`
	Absolute        int    `json:"absolute"`
	SlotLabel       string `json:"slot_label"`
	Profile         string `json:"profile"`
	IncludeCreators bool   `json:"include_creators"`
}

type SkippedItem struct {
	RelPath string `json:"rel_path"`
	Reason  string `json:"reason"`
}

type ErrorItem struct {
	RelPath string `json:"rel_path"`
	Error   string `json:"error"`
}

type ImportResult struct {
	Imported int           `json:"imported"`
	Updated  int           `json:"updated"`
	Skipped  []SkippedItem `json:"skipped"`
	Errors   []ErrorItem   `json:"errors"`
}

// caseInsensitiveFS reports whether the host's default filesystems ignore filename case (macOS APFS/HFS+
// and Windows NTFS do), so "Movies/Dune.mkv" and "movies/dune.mkv" are the same file. Tests may override it.
var caseInsensitiveFS = runtime.GOOS == "darwin" || runtime.GOOS == "windows"

// PathKey normalizes a media_dir-relative path for "already imported" lookups: forward slashes, no leading
// slash, and case-folded on case-insensitive filesystems so a re-cased path is never imported twice.
func PathKey(relPath string) string {
	k := strings.TrimPrefix(filepath.ToSlash(relPath), "/")
	if caseInsensitiveFS {
		k = strings.ToLower(k)
	}
	return k
}

// RootTarget names the library folder a scan or import works in. The zero value means "the
// library folder, whichever it is" and matches paths without regard to folders.
type RootTarget struct {
	ID     string
	MainID string
}

func (t RootTarget) scoped() bool { return t.ID != "" }

func (t RootTarget) isMain() bool { return t.ID == "" || t.ID == t.MainID }

// rootCond limits a file row aliased x to the target folder.
func (t RootTarget) rootCond() (string, []any) {
	if !t.scoped() {
		return "1 = 1", nil
	}
	if t.isMain() {
		return library.EffectiveRootSQL("x") + " IN ('', ?)", []any{t.MainID}
	}
	return library.EffectiveRootSQL("x") + " = ?", []any{t.ID}
}

// QueryExistingPaths returns all relative paths already tracked in slots, episodes, or channel_items,
// keyed by PathKey (look entries up with PathKey too).
func QueryExistingPaths(ctx context.Context, dbm *db.Manager) map[string]bool {
	return QueryExistingPathsIn(ctx, dbm, RootTarget{})
}

// QueryExistingPathsIn is QueryExistingPaths limited to one library folder.
func QueryExistingPathsIn(ctx context.Context, dbm *db.Manager, target RootTarget) map[string]bool {
	out := map[string]bool{}
	cond, extra := target.rootCond()
	args := append(append(append([]any{}, extra...), extra...), extra...)
	rows, err := dbm.ReadMain().QueryContext(ctx,
		"SELECT x.file_path FROM slots x WHERE x.file_path != '' AND "+cond+
			" UNION SELECT x.file_path FROM episodes x WHERE x.file_path != '' AND "+cond+
			" UNION SELECT x.file_path FROM channel_items x WHERE x.file_path != '' AND "+cond,
		args...,
	)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var fp string
		if rows.Scan(&fp) == nil {
			out[PathKey(fp)] = true
		}
	}
	return out
}

// Import commits selected local media files into titles + slots/episodes idempotently in chunks of 100.
// Every path and file size is re-verified on disk via player.SafeResolve and os.Stat (never trusts client sizes).
func Import(ctx context.Context, dbm *db.Manager, meta *metadata.Client, root string, items []ImportItem) (ImportResult, error) {
	return ImportInto(ctx, dbm, meta, root, RootTarget{}, items)
}

// ImportInto is Import for one library folder: files are recorded in target, and a title that
// already lives in another folder is refused instead of being split across folders.
func ImportInto(ctx context.Context, dbm *db.Manager, meta *metadata.Client, root string, target RootTarget, items []ImportItem) (ImportResult, error) {
	if len(items) > 1000 {
		return ImportResult{}, errors.New("maximum 1000 items per import request")
	}
	res := ImportResult{
		Skipped: []SkippedItem{},
		Errors:  []ErrorItem{},
	}
	if len(items) == 0 {
		return res, nil
	}

	absRoot, err := filepath.Abs(root)
	if err != nil {
		return res, err
	}
	realRoot := absRoot
	if ev, err := filepath.EvalSymlinks(absRoot); err == nil {
		realRoot = ev
	}

	type verifiedItem struct {
		in        ImportItem
		relPath   string
		sizeBytes int64
		parsed    Parsed
		mediaType string
		title     string
		year      int
		overview  string
		posterURL string
	}

	verified := make([]verifiedItem, 0, len(items))
	for _, it := range items {
		full, err := player.SafeResolve(realRoot, it.RelPath)
		if err != nil {
			res.Errors = append(res.Errors, ErrorItem{RelPath: it.RelPath, Error: err.Error()})
			continue
		}
		fi, err := os.Stat(full)
		if err != nil || !fi.Mode().IsRegular() {
			res.Errors = append(res.Errors, ErrorItem{RelPath: it.RelPath, Error: "file does not exist or is not a regular file"})
			continue
		}
		if !player.IsVideoExt(filepath.Ext(full)) {
			res.Errors = append(res.Errors, ErrorItem{RelPath: it.RelPath, Error: "unsupported video extension"})
			continue
		}
		relOS, err := filepath.Rel(realRoot, full)
		if err != nil || relOS == ".." || strings.HasPrefix(relOS, ".."+string(os.PathSeparator)) {
			res.Errors = append(res.Errors, ErrorItem{RelPath: it.RelPath, Error: "path escapes media_dir"})
			continue
		}
		canonRel := filepath.ToSlash(relOS)
		if skip, reason := IsSampleOrExtraPath(canonRel, it.IncludeCreators); skip {
			res.Skipped = append(res.Skipped, SkippedItem{RelPath: canonRel, Reason: "skipped: " + reason})
			continue
		}

		parsed := ParseFilename(canonRel, fi.Size())
		kind := it.Kind
		if kind != KindMovie && kind != KindEpisode {
			kind = parsed.Kind
		}
		if kind != KindEpisode {
			kind = KindMovie
		}
		mediaType := "movie"
		if kind == KindEpisode {
			mediaType = "tv"
		}

		title := db.SanitizeText(it.Title, 200)
		year := it.Year
		overview := db.SanitizeText(it.Overview, 2000)
		poster := metadata.SafePosterURL(it.PosterURL)
		if title == "" {
			title = db.SanitizeText(parsed.Title, 200)
		}
		if year == 0 {
			year = parsed.Year
		}
		// Best-effort TMDB enrichment when tmdb_id is given and metadata fields are missing
		if it.TMDBID > 0 && meta != nil && (poster == "" || overview == "") {
			lctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			if hit, lerr := meta.LookupByID(lctx, mediaType, it.TMDBID); lerr == nil && hit != nil {
				if title == "" {
					title = db.SanitizeText(hit.Title, 200)
				}
				if year == 0 {
					year = hit.Year
				}
				if overview == "" {
					overview = db.SanitizeText(hit.Overview, 2000)
				}
				if poster == "" {
					poster = metadata.SafePosterURL(hit.PosterURL)
				}
			}
			cancel()
		}
		if title == "" {
			title = db.SanitizeText(strings.TrimSuffix(filepath.Base(canonRel), filepath.Ext(canonRel)), 200)
		}
		if mediaType == "tv" && (it.Season > 9999 || it.Episode > 9999 || it.Absolute < 0 || it.Absolute > 99999) {
			res.Errors = append(res.Errors, ErrorItem{RelPath: canonRel, Error: "season or episode number out of range"})
			continue
		}

		verified = append(verified, verifiedItem{
			in:        it,
			relPath:   canonRel,
			sizeBytes: fi.Size(),
			parsed:    parsed,
			mediaType: mediaType,
			title:     title,
			year:      year,
			overview:  overview,
			posterURL: poster,
		})
	}

	const chunkSize = 100
	now := time.Now().UTC().Format(time.RFC3339Nano)

	for start := 0; start < len(verified); start += chunkSize {
		end := start + chunkSize
		if end > len(verified) {
			end = len(verified)
		}
		chunk := verified[start:end]

		var (
			chunkImported int
			chunkUpdated  int
			chunkSkipped  []SkippedItem
			chunkErrors   []ErrorItem
		)
		err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
			for _, vi := range chunk {
				// Reject season-pack archives before creating any monitored title row.
				if vi.mediaType == "tv" && vi.parsed.IsSeasonPack && vi.in.Episode == 0 {
					chunkSkipped = append(chunkSkipped, SkippedItem{RelPath: vi.relPath, Reason: "season-pack archive requires individual episode files"})
					continue
				}
				// Check if path is already owned in slots, episodes, or channel_items without creating a new title.
				if existingTitleID, owned := findOwnerByPath(ctx, tx, vi.relPath, target); owned {
					matchedID, found := findExistingTitleID(ctx, tx, vi.mediaType, vi.in.TMDBID, vi.title, vi.year)
					if found && matchedID == existingTitleID {
						chunkSkipped = append(chunkSkipped, SkippedItem{RelPath: vi.relPath, Reason: "already imported"})
					} else {
						chunkErrors = append(chunkErrors, ErrorItem{RelPath: vi.relPath, Error: "path already owned by another title"})
					}
					continue
				}
				// If the title already exists, verify folder ownership before updating metadata or inserting slots/episodes.
				if existingID, found := findExistingTitleID(ctx, tx, vi.mediaType, vi.in.TMDBID, vi.title, vi.year); found {
					if err := checkTitleRootAllowed(ctx, tx, existingID, target); err != nil {
						chunkErrors = append(chunkErrors, ErrorItem{RelPath: vi.relPath, Error: err.Error()})
						continue
					}
				}
				titleID, err := resolveOrInsertTitle(ctx, tx, vi.mediaType, vi.in.TMDBID, vi.title, vi.year, vi.overview, vi.posterURL, now)
				if err != nil {
					chunkErrors = append(chunkErrors, ErrorItem{RelPath: vi.relPath, Error: err.Error()})
					continue
				}
				if err := claimTitleRoot(ctx, tx, titleID, target, vi.relPath, vi.mediaType == "tv", vi.parsed.Season, now); err != nil {
					chunkErrors = append(chunkErrors, ErrorItem{RelPath: vi.relPath, Error: err.Error()})
					continue
				}

				mqJSON, _ := json.Marshal(struct {
					Resolution string   `json:"resolution"`
					Source     string   `json:"source"`
					Codec      string   `json:"codec"`
					HDR        []string `json:"hdr,omitempty"`
					Audio      []string `json:"audio,omitempty"`
				}{
					Resolution: vi.parsed.Quality.Resolution,
					Source:     vi.parsed.Quality.Source,
					Codec:      vi.parsed.Quality.Codec,
					HDR:        vi.parsed.Quality.HDR,
					Audio:      vi.parsed.Quality.Audio,
				})

				if vi.mediaType == "movie" {
					label := strings.TrimSpace(vi.in.SlotLabel)
					if label == "" {
						label = vi.parsed.SlotLabel
					}
					profile := strings.TrimSpace(vi.in.Profile)
					if profile == "" {
						profile = vi.parsed.Profile
					}
					action, reason, err := upsertMovieSlot(ctx, tx, titleID, label, profile, vi.parsed.Quality.Edition, vi.relPath, vi.sizeBytes, string(mqJSON), now)
					if err == nil && action != "skipped" {
						err = stampRoot(ctx, tx, "slots", titleID, vi.relPath, target)
					}
					if err != nil {
						chunkErrors = append(chunkErrors, ErrorItem{RelPath: vi.relPath, Error: err.Error()})
					} else if action == "skipped" {
						chunkSkipped = append(chunkSkipped, SkippedItem{RelPath: vi.relPath, Reason: reason})
					} else if action == "updated" {
						chunkUpdated++
					} else {
						chunkImported++
					}
				} else {
					season := vi.in.Season
					ep := vi.in.Episode
					epEnd := vi.in.EpisodeEnd
					absNum := vi.in.Absolute
					hasSeason := vi.in.Season > 0 || vi.in.Episode > 0
					if !hasSeason {
						season = vi.parsed.Season
						ep = vi.parsed.Episode
						epEnd = vi.parsed.EpisodeEnd
						absNum = vi.parsed.Absolute
						if absNum > 0 {
							var dbS, dbE int
							if err := tx.QueryRowContext(
								ctx,
								"SELECT season_number, episode_number FROM episodes WHERE title_id = ? AND absolute_number = ? LIMIT 1",
								titleID, absNum,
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
						if ep <= 0 && vi.parsed.AirDate != "" {
							var dbS, dbE int
							if err := tx.QueryRowContext(
								ctx,
								"SELECT season_number, episode_number FROM episodes WHERE title_id = ? AND air_date = ? LIMIT 1",
								titleID, vi.parsed.AirDate,
							).Scan(&dbS, &dbE); err == nil && dbE > 0 {
								season = dbS
								ep = dbE
								epEnd = dbE
							}
						}
					} else if epEnd == 0 && vi.parsed.Season == season && vi.parsed.Episode == ep && vi.parsed.EpisodeEnd > ep {
						// Caller sent the first episode of a multi-episode file (S01E01E02) without episode_end:
						// keep the range the filename declares so every covered episode is marked available.
						epEnd = vi.parsed.EpisodeEnd
					}
					// Preserve Season 0 (Specials S00E01); only default negative seasons to 1.
					if season < 0 {
						season = 1
					}
					if ep <= 0 {
						ep = 1
					}
					if season > 9999 || ep > 9999 || absNum < 0 || absNum > 99999 {
						chunkErrors = append(chunkErrors, ErrorItem{RelPath: vi.relPath, Error: "season or episode number out of range"})
						continue
					}
					if epEnd < ep {
						epEnd = ep
					}
					if epEnd-ep > 6 {
						epEnd = ep + 6
					}
					anyImported := false
					var epErr error
					for eNum := ep; eNum <= epEnd; eNum++ {
						err := upsertEpisode(ctx, tx, titleID, season, eNum, absNum, vi.relPath, vi.sizeBytes, string(mqJSON), now)
						if err == nil {
							anyImported = true
						} else if !errors.Is(err, errEpisodeOccupied) && epErr == nil {
							epErr = err
						}
					}
					if anyImported {
						if err := stampRoot(ctx, tx, "episodes", titleID, vi.relPath, target); err != nil {
							return err
						}
						chunkImported++
					} else if epErr != nil {
						chunkErrors = append(chunkErrors, ErrorItem{RelPath: vi.relPath, Error: epErr.Error()})
					} else {
						chunkSkipped = append(chunkSkipped, SkippedItem{RelPath: vi.relPath, Reason: "episode already has a file"})
					}
				}
			}
			return nil
		})
		if err != nil {
			return res, err
		}
		res.Imported += chunkImported
		res.Updated += chunkUpdated
		res.Skipped = append(res.Skipped, chunkSkipped...)
		res.Errors = append(res.Errors, chunkErrors...)
	}
	return res, nil
}

func findOwnerByPath(ctx context.Context, tx *sql.Tx, relPath string, target RootTarget) (int64, bool) {
	// On case-insensitive filesystems a re-cased path is the same file; match it so it is not imported twice.
	cmp := "x.file_path = ?"
	if caseInsensitiveFS {
		cmp = "x.file_path = ? COLLATE NOCASE"
	}
	cond, extra := target.rootCond()
	args := append([]any{relPath}, extra...)
	var tid int64
	for _, table := range []string{"slots", "episodes", "channel_items"} {
		if err := tx.QueryRowContext(ctx, "SELECT x.title_id FROM "+table+" x WHERE "+cmp+" AND "+cond+" LIMIT 1", args...).Scan(&tid); err == nil {
			return tid, true
		}
	}
	return 0, false
}

// claimTitleRoot records target as the title's library folder, refusing a title whose folder or
// existing files are elsewhere.
func claimTitleRoot(ctx context.Context, tx *sql.Tx, titleID int64, target RootTarget, relPath string, isEpisode bool, season int, now string) error {
	if !target.scoped() {
		return nil
	}
	var cur string
	err := tx.QueryRowContext(ctx, "SELECT root_id FROM title_locations WHERE title_id = ?", titleID).Scan(&cur)
	switch {
	case err == nil:
		if cur != target.ID {
			return errors.New("title already lives in another library folder")
		}
	case errors.Is(err, sql.ErrNoRows):
		var other int
		if err := tx.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM (
			  SELECT COALESCE(root_id, '') AS r FROM slots WHERE title_id = ?1 AND file_path <> ''
			  UNION ALL SELECT COALESCE(root_id, '') FROM episodes WHERE title_id = ?1 AND file_path <> ''
			  UNION ALL SELECT COALESCE(root_id, '') FROM channel_items WHERE title_id = ?1 AND file_path <> ''
			) WHERE COALESCE(NULLIF(r, ''), ?2) <> ?3`, titleID, target.MainID, target.ID).Scan(&other); err != nil {
			return err
		}
		if other > 0 {
			return errors.New("title already has files in another library folder")
		}
		titleDir, _ := library.TitleFolders(relPath, isEpisode)
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO title_locations (title_id, root_id, folder_rel, source, created_at, updated_at) VALUES (?, ?, ?, 'scanner', ?, ?)",
			titleID, target.ID, titleDir, now, now); err != nil {
			return err
		}
	default:
		return err
	}
	if _, seasonDir := library.TitleFolders(relPath, isEpisode); seasonDir != "" && season >= 0 {
		if _, err := tx.ExecContext(ctx,
			"INSERT OR IGNORE INTO season_locations (title_id, season_number, folder_rel) VALUES (?, ?, ?)",
			titleID, season, seasonDir); err != nil {
			return err
		}
	}
	return nil
}

// stampRoot records the library folder on the rows that now hold relPath. Rows in the
// main folder clear any stale root_id to NULL.
func stampRoot(ctx context.Context, tx *sql.Tx, table string, titleID int64, relPath string, target RootTarget) error {
	if target.isMain() {
		_, err := tx.ExecContext(ctx, "UPDATE "+table+" SET root_id = NULL WHERE title_id = ? AND file_path = ? AND root_id IS NOT NULL", titleID, relPath)
		return err
	}
	_, err := tx.ExecContext(ctx, "UPDATE "+table+" SET root_id = ? WHERE title_id = ? AND file_path = ?", target.ID, titleID, relPath)
	return err
}

var errEpisodeOccupied = errors.New("episode already occupied")

func checkTitleRootAllowed(ctx context.Context, tx *sql.Tx, titleID int64, target RootTarget) error {
	if !target.scoped() {
		return nil
	}
	var cur string
	err := tx.QueryRowContext(ctx, "SELECT root_id FROM title_locations WHERE title_id = ?", titleID).Scan(&cur)
	switch {
	case err == nil:
		if cur != target.ID {
			return errors.New("title already lives in another library folder")
		}
		return nil
	case errors.Is(err, sql.ErrNoRows):
		var other int
		if err := tx.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM (
			  SELECT COALESCE(root_id, '') AS r FROM slots WHERE title_id = ?1 AND file_path <> ''
			  UNION ALL SELECT COALESCE(root_id, '') FROM episodes WHERE title_id = ?1 AND file_path <> ''
			  UNION ALL SELECT COALESCE(root_id, '') FROM channel_items WHERE title_id = ?1 AND file_path <> ''
			) WHERE COALESCE(NULLIF(r, ''), ?2) <> ?3`, titleID, target.MainID, target.ID).Scan(&other); err != nil {
			return err
		}
		if other > 0 {
			return errors.New("title already has files in another library folder")
		}
		return nil
	default:
		return err
	}
}

func findExistingTitleID(ctx context.Context, tx *sql.Tx, mediaType string, tmdbID int64, title string, year int) (int64, bool) {
	title = db.NormalizeTitle(title)
	var id int64
	if tmdbID > 0 {
		if err := tx.QueryRowContext(ctx, "SELECT id FROM titles WHERE media_type = ? AND tmdb_id = ?", mediaType, tmdbID).Scan(&id); err == nil {
			return id, true
		}
	}
	if rows, err := tx.QueryContext(ctx,
		"SELECT id, title, COALESCE(tmdb_id, 0) FROM titles WHERE media_type = ? AND year = ? ORDER BY id ASC",
		mediaType, year,
	); err == nil {
		var matchedID int64
		for rows.Next() {
			var candID, existingTMDB int64
			var existing string
			if rows.Scan(&candID, &existing, &existingTMDB) != nil {
				continue
			}
			// Never merge two titles that carry different non-zero TMDB IDs.
			if tmdbID > 0 && existingTMDB > 0 && existingTMDB != tmdbID {
				continue
			}
			if strings.EqualFold(db.NormalizeTitle(existing), title) {
				matchedID = candID
				break
			}
		}
		_ = rows.Close()
		if matchedID > 0 {
			return matchedID, true
		}
	}
	return 0, false
}

func resolveOrInsertTitle(ctx context.Context, tx *sql.Tx, mediaType string, tmdbID int64, title string, year int, overview, poster, now string) (int64, error) {
	title = db.NormalizeTitle(title)
	if id, found := findExistingTitleID(ctx, tx, mediaType, tmdbID, title, year); found {
		if tmdbID > 0 {
			_, _ = tx.ExecContext(ctx,
				"UPDATE titles SET tmdb_id = COALESCE(tmdb_id, ?), poster_url = CASE WHEN poster_url = '' THEN ? ELSE poster_url END, overview = CASE WHEN overview = '' THEN ? ELSE overview END, updated_at = ? WHERE id = ?",
				tmdbID, poster, overview, now, id,
			)
		} else {
			_, _ = tx.ExecContext(ctx,
				"UPDATE titles SET poster_url = CASE WHEN poster_url = '' THEN ? ELSE poster_url END, overview = CASE WHEN overview = '' THEN ? ELSE overview END, updated_at = ? WHERE id = ?",
				poster, overview, now, id,
			)
		}
		return id, nil
	}

	var tmdbVal any
	if tmdbID > 0 {
		tmdbVal = tmdbID
	}
	var id int64
	err := tx.QueryRowContext(ctx,
		"INSERT INTO titles (media_type, tmdb_id, title, year, overview, poster_url, monitored, created_at, updated_at) "+
			"VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?) RETURNING id",
		mediaType, tmdbVal, title, year, overview, poster, now, now,
	).Scan(&id)
	return id, err
}

func upsertMovieSlot(ctx context.Context, tx *sql.Tx, titleID int64, label, profile, edition, relPath string, sizeBytes int64, measuredQuality, now string) (string, string, error) {
	if edition == "" {
		edition = "Standard"
	}
	// 1. Claim an existing missing slot on this title matching the profile
	var claimID int64
	if err := tx.QueryRowContext(ctx,
		"SELECT id FROM slots WHERE title_id = ? AND status != 'available' AND file_path = '' AND profile = ? ORDER BY id ASC LIMIT 1",
		titleID, profile,
	).Scan(&claimID); err == nil {
		_, err := tx.ExecContext(ctx,
			"UPDATE slots SET status = 'available', file_path = ?, file_size_bytes = ?, measured_quality = ?, updated_at = ? WHERE id = ?",
			relPath, sizeBytes, measuredQuality, now, claimID,
		)
		return "updated", "", err
	}

	// 2. Insert or fill matching label (trying "<label> (2)".."(5)" if occupied by a different file)
	baseLabel := label
	if baseLabel == "" {
		baseLabel = "Imported"
	}
	for attempt := 1; attempt <= 5; attempt++ {
		tryLabel := baseLabel
		if attempt > 1 {
			tryLabel = fmt.Sprintf("%s (%d)", baseLabel, attempt)
		}
		var existingFP string
		err := tx.QueryRowContext(ctx, "SELECT file_path FROM slots WHERE title_id = ? AND label = ?", titleID, tryLabel).Scan(&existingFP)
		if err == sql.ErrNoRows {
			_, err = tx.ExecContext(ctx,
				"INSERT INTO slots (title_id, label, profile, edition, status, file_path, file_size_bytes, measured_quality, created_at, updated_at) "+
					"VALUES (?, ?, ?, ?, 'available', ?, ?, ?, ?, ?)",
				titleID, tryLabel, profile, edition, relPath, sizeBytes, measuredQuality, now, now,
			)
			return "imported", "", err
		}
		if err != nil {
			return "", "", err
		}
		if existingFP == "" || existingFP == relPath {
			_, err = tx.ExecContext(ctx,
				"UPDATE slots SET status = 'available', file_path = ?, file_size_bytes = ?, measured_quality = ?, updated_at = ? WHERE title_id = ? AND label = ?",
				relPath, sizeBytes, measuredQuality, now, titleID, tryLabel,
			)
			return "updated", "", err
		}
	}
	return "skipped", "all duplicate quality slots occupied", nil
}

func upsertEpisode(ctx context.Context, tx *sql.Tx, titleID int64, season, ep, absNum int, relPath string, sizeBytes int64, measuredQuality, now string) error {
	var existingFP string
	err := tx.QueryRowContext(ctx,
		"SELECT file_path FROM episodes WHERE title_id = ? AND season_number = ? AND episode_number = ?",
		titleID, season, ep,
	).Scan(&existingFP)
	if err == sql.ErrNoRows {
		_, err = tx.ExecContext(ctx,
			"INSERT INTO episodes (title_id, season_number, episode_number, absolute_number, scene_season, scene_episode, name, status, file_path, file_size_bytes, measured_quality, created_at, updated_at) "+
				"VALUES (?, ?, ?, ?, ?, ?, ?, 'available', ?, ?, ?, ?, ?)",
			titleID, season, ep, absNum, season, ep, FormatSeasonEpisode(season, ep), relPath, sizeBytes, measuredQuality, now, now,
		)
		return err
	}
	if err != nil {
		return err
	}
	if existingFP != "" && existingFP != relPath {
		return errEpisodeOccupied
	}
	_, err = tx.ExecContext(ctx,
		"UPDATE episodes SET status = 'available', file_path = ?, file_size_bytes = ?, measured_quality = ?, updated_at = ? WHERE title_id = ? AND season_number = ? AND episode_number = ?",
		relPath, sizeBytes, measuredQuality, now, titleID, season, ep,
	)
	return err
}

// Re-export decision.ParsedRelease check for tests if needed.
var _ = decision.Parse
