package api

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math/rand"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/library"
	"github.com/vibarr/vibarr/internal/metadata"
	"github.com/vibarr/vibarr/internal/player"
)

const (
	shuffleTVUpNextLimit     = 12
	shuffleTVMaxShowChannels = 4
	pickTonightMaxPicks      = 3
)

// ShuffleTVProgram represents a single scheduled movie or episode on a virtual Shuffle TV channel.
type ShuffleTVProgram struct {
	LiveOffsetSec int64  `json:"live_offset_sec,omitempty"`
	StartsInSec   int64  `json:"starts_in_sec,omitempty"`
	DurationSec   int64  `json:"duration_sec"`
	RelPath       string `json:"rel_path"`
	RootID        string `json:"root_id"`
	TitleID       int64  `json:"title_id,omitempty"`
	EpisodeID     int64  `json:"episode_id,omitempty"`
	MediaType     string `json:"media_type"`
	Title         string `json:"title"`
	EpisodeTitle  string `json:"episode_title,omitempty"`
	SeasonNumber  int    `json:"season_number,omitempty"`
	EpisodeNumber int    `json:"episode_number,omitempty"`
	Year          int    `json:"year,omitempty"`
	PosterURL     string `json:"poster_url,omitempty"`
}

// ShuffleTVChannel represents a virtual 24/7 linear channel synthesized from the viewer's playable library.
type ShuffleTVChannel struct {
	ID          string             `json:"id"`
	Name        string             `json:"name"`
	Description string             `json:"description"`
	ItemCount   int                `json:"item_count"`
	NowPlaying  ShuffleTVProgram   `json:"now_playing"`
	UpNext      []ShuffleTVProgram `json:"up_next"`
}

// PickTonightItem represents a playable candidate returned by the 15-second tonight decider.
type PickTonightItem struct {
	DurationSec   int64    `json:"duration_sec"`
	RelPath       string   `json:"rel_path"`
	RootID        string   `json:"root_id"`
	TitleID       int64    `json:"title_id,omitempty"`
	EpisodeID     int64    `json:"episode_id,omitempty"`
	MediaType     string   `json:"media_type"`
	Title         string   `json:"title"`
	EpisodeTitle  string   `json:"episode_title,omitempty"`
	SeasonNumber  int      `json:"season_number,omitempty"`
	EpisodeNumber int      `json:"episode_number,omitempty"`
	Year          int      `json:"year,omitempty"`
	PosterURL     string   `json:"poster_url,omitempty"`
	Overview      string   `json:"overview,omitempty"`
	Moods         []string `json:"moods,omitempty"`
	Completed     bool     `json:"completed"`
}

type playableShuffleItem struct {
	relPath       string
	rootID        string
	titleID       int64
	tmdbID        int64
	episodeID     int64
	mediaType     string
	title         string
	episodeTitle  string
	seasonNumber  int
	episodeNumber int
	year          int
	posterURL     string
	overview      string
	durationSec   int64
	completed     bool
	inProgress    bool
	moods         map[string]bool
}

func (p playableShuffleItem) toProgram() ShuffleTVProgram {
	return ShuffleTVProgram{
		DurationSec:   p.durationSec,
		RelPath:       p.relPath,
		RootID:        p.rootID,
		TitleID:       p.titleID,
		EpisodeID:     p.episodeID,
		MediaType:     p.mediaType,
		Title:         p.title,
		EpisodeTitle:  p.episodeTitle,
		SeasonNumber:  p.seasonNumber,
		EpisodeNumber: p.episodeNumber,
		Year:          p.year,
		PosterURL:     p.posterURL,
	}
}

func (p playableShuffleItem) toPickItem() PickTonightItem {
	moodList := make([]string, 0, len(p.moods))
	for _, m := range []string{"comedy", "action", "scifi", "drama", "family"} {
		if p.moods[m] {
			moodList = append(moodList, m)
		}
	}
	return PickTonightItem{
		DurationSec:   p.durationSec,
		RelPath:       p.relPath,
		RootID:        p.rootID,
		TitleID:       p.titleID,
		EpisodeID:     p.episodeID,
		MediaType:     p.mediaType,
		Title:         p.title,
		EpisodeTitle:  p.episodeTitle,
		SeasonNumber:  p.seasonNumber,
		EpisodeNumber: p.episodeNumber,
		Year:          p.year,
		PosterURL:     p.posterURL,
		Overview:      p.overview,
		Moods:         moodList,
		Completed:     p.completed,
	}
}

// Variables so tests can stand in.
var (
	scanShuffleRoot = player.ScanLibraryAllowed
	shuffleScanTTL  = time.Minute
)

type shuffleScan struct {
	done  chan struct{}
	files []player.MediaFile
}

var (
	shuffleScansMu sync.Mutex
	shuffleScans   = map[string]*shuffleScan{}
)

// shuffleRootFiles lists the videos in a library folder that allow accepts (nil accepts all).
// The folder is walked at most once a minute, however many viewers ask; the listing is shared,
// so what a viewer may see is checked on every call.
func shuffleRootFiles(ctx context.Context, root string, allow func(string) bool) []player.MediaFile {
	shuffleScansMu.Lock()
	scan := shuffleScans[root]
	if scan == nil {
		scan = &shuffleScan{done: make(chan struct{})}
		shuffleScans[root] = scan
		shuffleScansMu.Unlock()
		scan.run(root)
	} else {
		shuffleScansMu.Unlock()
		select {
		case <-scan.done:
		case <-ctx.Done():
			return nil
		}
	}
	out := make([]player.MediaFile, 0, len(scan.files))
	for _, f := range scan.files {
		if allow == nil || allow(f.RelPath) {
			out = append(out, f)
		}
	}
	return out
}

// forgetShuffleScans makes the next request walk the library folders again.
func forgetShuffleScans() {
	shuffleScansMu.Lock()
	clear(shuffleScans)
	shuffleScansMu.Unlock()
}

func (scan *shuffleScan) run(root string) {
	defer func() {
		forget := func() {
			shuffleScansMu.Lock()
			if shuffleScans[root] == scan {
				delete(shuffleScans, root)
			}
			shuffleScansMu.Unlock()
		}
		if len(scan.files) == 0 {
			forget()
		} else {
			time.AfterFunc(shuffleScanTTL, forget)
		}
		close(scan.done)
	}()
	if files, err := scanShuffleRoot(root, -1, nil); err == nil {
		scan.files = files
	}
}

// shuffleCatalogItem is one library video before anything about a viewer is applied.
type shuffleCatalogItem struct {
	playableShuffleItem
	// scope is the library folder, empty for the main one.
	scope library.RootID
}

type shuffleCatalogKey struct {
	server     *Server
	generation int64
	mainDir    string
}

type shuffleCatalog struct {
	done  chan struct{}
	items []shuffleCatalogItem
}

var (
	shuffleCatalogsMu sync.Mutex
	shuffleCatalogs   = map[shuffleCatalogKey]*shuffleCatalog{}
)

// shuffleCatalogItems returns every playable library video with its details. The list is shared
// by all viewers for up to a minute or until the library changes, so callers must not modify it
// and must check what a viewer may see on every call.
func (s *Server) shuffleCatalogItems(ctx context.Context, mainDir string) []shuffleCatalogItem {
	key := shuffleCatalogKey{server: s, generation: s.loadWatchIndexGen(ctx), mainDir: mainDir}
	shuffleCatalogsMu.Lock()
	cat := shuffleCatalogs[key]
	if cat != nil {
		shuffleCatalogsMu.Unlock()
		select {
		case <-cat.done:
			return cat.items
		case <-ctx.Done():
			return nil
		}
	}
	cat = &shuffleCatalog{done: make(chan struct{})}
	shuffleCatalogs[key] = cat
	shuffleCatalogsMu.Unlock()

	defer func() {
		forget := func() {
			shuffleCatalogsMu.Lock()
			delete(shuffleCatalogs, key)
			shuffleCatalogsMu.Unlock()
		}
		if len(cat.items) == 0 {
			forget()
		} else {
			time.AfterFunc(shuffleScanTTL, forget)
		}
		close(cat.done)
	}()
	// Other viewers may be waiting for this list, so it is finished even if this one leaves.
	cat.items = s.buildShuffleCatalog(context.WithoutCancel(ctx), mainDir)
	return cat.items
}

func (s *Server) buildShuffleCatalog(ctx context.Context, mainDir string) []shuffleCatalogItem {
	var files []player.MediaFile
	if mainDir != "" {
		files = shuffleRootFiles(ctx, mainDir, nil)
	}
	mainCount := len(files)
	if s.library != nil {
		if roots, lerr := s.library.ListRoots(ctx); lerr == nil {
			for _, lr := range roots {
				if lr.IsMain {
					for i := range files[:mainCount] {
						files[i].RootID = string(lr.ID)
					}
					continue
				}
				more := shuffleRootFiles(ctx, lr.Path, nil)
				for i := range more {
					more[i].RootID = string(lr.ID)
				}
				files = append(files, more...)
			}
		}
	}
	if len(files) == 0 {
		return nil
	}

	files = s.enrichPlayerFiles(ctx, nil, files)

	seen := map[int64]bool{}
	titleIDs := []int64{}
	for i := range files {
		if id := files[i].TitleID; id > 0 && !seen[id] {
			seen[id] = true
			titleIDs = append(titleIDs, id)
		}
	}
	idList, err := json.Marshal(titleIDs)
	if err != nil {
		return nil
	}

	// Load title TMDB IDs, overviews, and episode IDs for cataloged items.
	type titleExtra struct {
		tmdbID    int64
		mediaType string
		overview  string
		posterURL string
	}
	titleMeta := map[int64]titleExtra{}
	if rows, err := s.db.ReadMain().QueryContext(ctx,
		"SELECT id, COALESCE(tmdb_id, 0), lower(trim(media_type)), overview, poster_url FROM titles WHERE id IN (SELECT value FROM json_each(?))",
		string(idList),
	); err == nil {
		for rows.Next() {
			var tid int64
			var te titleExtra
			if rows.Scan(&tid, &te.tmdbID, &te.mediaType, &te.overview, &te.posterURL) == nil {
				titleMeta[tid] = te
			}
		}
		_ = rows.Close()
	}

	type epKey struct {
		titleID int64
		season  int
		episode int
	}
	epIDs := map[epKey]int64{}
	epOverviews := map[epKey]string{}
	if rows, err := s.db.ReadMain().QueryContext(ctx,
		"SELECT id, title_id, season_number, episode_number, overview FROM episodes WHERE status = 'available' AND title_id IN (SELECT value FROM json_each(?))",
		string(idList),
	); err == nil {
		for rows.Next() {
			var id, tid int64
			var se, ep int
			var ov string
			if rows.Scan(&id, &tid, &se, &ep, &ov) == nil {
				k := epKey{titleID: tid, season: se, episode: ep}
				epIDs[k] = id
				epOverviews[k] = ov
			}
		}
		_ = rows.Close()
	}

	cachedMoods, cachedRuntimes := s.loadCachedTMDBGenresAndRuntimes(ctx)

	out := make([]shuffleCatalogItem, 0, len(files))
	for i, f := range files {
		if f.IsSample || isPlayerSamplePath(f.RelPath) {
			continue
		}
		mt := strings.ToLower(strings.TrimSpace(f.MediaType))
		if mt != "movie" && mt != "tv" {
			if f.Season > 0 || f.Episode > 0 {
				mt = "tv"
			} else {
				mt = "movie"
			}
		}

		te := titleMeta[f.TitleID]
		overview := strings.TrimSpace(te.overview)
		if overview == "" {
			overview = strings.TrimSpace(f.Overview)
		}
		poster := metadata.SafePosterURL(f.PosterURL)
		if poster == "" {
			poster = metadata.SafePosterURL(te.posterURL)
		}

		var epID int64
		var epOv string
		if mt == "tv" && f.TitleID > 0 {
			ek := epKey{titleID: f.TitleID, season: f.Season, episode: f.Episode}
			epID = epIDs[ek]
			epOv = epOverviews[ek]
		}

		tmdbKey := fmt.Sprintf("%s:%d", mt, te.tmdbID)
		moods := classifyShuffleMoods(f.Title, overview, epOv, cachedMoods[tmdbKey])

		durSec := cachedRuntimes[tmdbKey]
		if durSec < 60 {
			durSec = estimateDefaultDurationSec(mt, f.SizeBytes, moods)
		}
		var scope library.RootID
		if i >= mainCount {
			scope = library.RootID(f.RootID)
		}

		out = append(out, shuffleCatalogItem{scope: scope, playableShuffleItem: playableShuffleItem{
			relPath:       normalizeRelPath(f.RelPath),
			rootID:        f.RootID,
			titleID:       f.TitleID,
			tmdbID:        te.tmdbID,
			episodeID:     epID,
			mediaType:     mt,
			title:         f.Title,
			episodeTitle:  f.EpisodeName,
			seasonNumber:  f.Season,
			episodeNumber: f.Episode,
			year:          f.Year,
			posterURL:     poster,
			overview:      overview,
			durationSec:   durSec,
			moods:         moods,
		}})
	}

	// Sort canonically so deterministic seeds produce the exact same lineup regardless of filesystem order.
	sort.Slice(out, func(i, j int) bool {
		if out[i].rootID != out[j].rootID {
			return out[i].rootID < out[j].rootID
		}
		return out[i].relPath < out[j].relPath
	})
	return out
}

func (s *Server) loadPlayableShuffleItems(r *http.Request, user *auth.User) []playableShuffleItem {
	ctx := r.Context()
	allowedTitles := s.visibleTitleIDs(ctx, user)
	if allowedTitles != nil && len(allowedTitles) == 0 {
		return nil
	}
	catalog := s.shuffleCatalogItems(ctx, s.configuredMediaDir(r))
	if len(catalog) == 0 {
		return nil
	}

	restricted := user == nil || (user.Role != "owner" && user.Role != "member")
	allowedPaths := map[library.RootID]map[string]bool{}

	// Progress is kept per library folder; the main folder is stored as ''.
	type progress struct {
		pos, dur  float64
		completed bool
	}
	type progressKey struct {
		scope library.RootID
		path  string
	}
	progressByFile := map[progressKey]progress{}
	// Watch history fills in lengths and finished marks that progress does not have yet.
	histDur := map[string]float64{}
	histCompleted := map[string]bool{}
	hidden := map[string]bool{}
	if user != nil && user.ID > 0 {
		if rows, err := s.db.ReadMain().QueryContext(ctx,
			"SELECT root_id, rel_path, position_s, duration_s, completed FROM watch_progress WHERE user_id = ?",
			user.ID,
		); err == nil {
			for rows.Next() {
				var root, rp string
				var p progress
				var comp int
				if rows.Scan(&root, &rp, &p.pos, &p.dur, &comp) == nil {
					p.completed = comp != 0
					progressByFile[progressKey{library.RootID(root), strings.ToLower(normalizeRelPath(rp))}] = p
				}
			}
			_ = rows.Close()
		}
		if rows, err := s.db.ReadMain().QueryContext(ctx,
			"SELECT rel_path, MAX(duration_s), MAX(completed) FROM watch_history WHERE user_id = ? AND rel_path != '' GROUP BY rel_path",
			user.ID,
		); err == nil {
			for rows.Next() {
				var rp string
				var dur float64
				var comp int
				if rows.Scan(&rp, &dur, &comp) == nil {
					key := strings.ToLower(normalizeRelPath(rp))
					if dur > 0 {
						histDur[key] = dur
					}
					if comp != 0 {
						histCompleted[key] = true
					}
				}
			}
			_ = rows.Close()
		}
		if s.blacklist != nil {
			hidden = s.blacklist.HiddenKeys(ctx, user.Username)
		}
	}

	out := make([]playableShuffleItem, 0, len(catalog))
	for _, c := range catalog {
		it := c.playableShuffleItem
		if restricted {
			paths, loaded := allowedPaths[c.scope]
			if !loaded {
				paths = s.kidAllowedPathsIn(ctx, user, c.scope)
				allowedPaths[c.scope] = paths
			}
			if !paths[it.relPath] {
				continue
			}
		}
		// Strict kid profile isolation: kids may ONLY ever see cataloged titles on their allowlist.
		if allowedTitles != nil && (it.titleID <= 0 || !allowedTitles[it.titleID]) {
			continue
		}
		if it.tmdbID > 0 && hidden[fmt.Sprintf("%s:%d", it.mediaType, it.tmdbID)] {
			continue
		}
		lowRel := strings.ToLower(it.relPath)
		p := progressByFile[progressKey{c.scope, lowRel}]
		if p.dur >= 60 {
			it.durationSec = int64(p.dur)
		} else if hd := histDur[lowRel]; hd >= 60 {
			it.durationSec = int64(hd)
		}
		it.completed = p.completed || histCompleted[lowRel]
		it.inProgress = !it.completed && p.pos >= 30
		out = append(out, it)
	}
	return out
}

func estimateDefaultDurationSec(mediaType string, sizeBytes int64, moods map[string]bool) int64 {
	if mediaType == "tv" {
		if moods["comedy"] || moods["family"] || (sizeBytes > 0 && sizeBytes < 550<<20) {
			return 24 * 60 // 24m sitcom / animated episode
		}
		if moods["drama"] || (sizeBytes >= 1800<<20) {
			return 48 * 60 // 48m drama episode
		}
		return 30 * 60
	}
	if sizeBytes > 0 && sizeBytes < 700<<20 {
		return 88 * 60
	}
	return 108 * 60
}

func (s *Server) loadCachedTMDBGenresAndRuntimes(ctx context.Context) (map[string]map[string]bool, map[string]int64) {
	moodsByKey := map[string]map[string]bool{}
	runtimeByKey := map[string]int64{}
	if s.db == nil || s.db.Cache == nil {
		return moodsByKey, runtimeByKey
	}
	rows, err := s.db.Cache.QueryContext(ctx,
		"SELECT cache_key, payload_json FROM tmdb_cache WHERE kind IN ('search', 'tv_detail') ORDER BY updated_at DESC LIMIT 300",
	)
	if err != nil {
		return moodsByKey, runtimeByKey
	}
	defer rows.Close()

	addGenreID := func(m map[string]bool, gid int) {
		switch gid {
		case 35:
			m["comedy"] = true
		case 28, 53, 12, 10759:
			m["action"] = true
		case 878, 14, 10765:
			m["scifi"] = true
		case 18, 80, 9648:
			m["drama"] = true
		case 10751, 16, 10762:
			m["family"] = true
		}
	}

	for rows.Next() {
		var key, raw string
		if rows.Scan(&key, &raw) != nil {
			continue
		}
		var obj struct {
			TMDBID         int64 `json:"tmdb_id"`
			ID             int64 `json:"id"`
			Runtime        int   `json:"runtime"`
			EpisodeRunTime []int `json:"episode_run_time"`
			GenreIDs       []int `json:"genre_ids"`
			Genres         []struct {
				ID int `json:"id"`
			} `json:"genres"`
		}
		if json.Unmarshal([]byte(raw), &obj) != nil {
			continue
		}
		tid := obj.TMDBID
		if tid <= 0 {
			tid = obj.ID
		}
		if tid <= 0 {
			continue
		}
		mt := "movie"
		if strings.Contains(key, "tv") {
			mt = "tv"
		}
		k := fmt.Sprintf("%s:%d", mt, tid)
		m := moodsByKey[k]
		if m == nil {
			m = map[string]bool{}
		}
		for _, gid := range obj.GenreIDs {
			addGenreID(m, gid)
		}
		for _, g := range obj.Genres {
			addGenreID(m, g.ID)
		}
		if len(m) > 0 {
			moodsByKey[k] = m
		}
		if obj.Runtime > 0 {
			runtimeByKey[k] = int64(obj.Runtime) * 60
		} else if len(obj.EpisodeRunTime) > 0 && obj.EpisodeRunTime[0] > 0 {
			runtimeByKey[k] = int64(obj.EpisodeRunTime[0]) * 60
		}
	}
	return moodsByKey, runtimeByKey
}

var moodKeywords = map[string][]string{
	"comedy": {"comedy", "comedic", "sitcom", "hilarious", "funny", "laugh", "humor", "humour", "stand-up", "parody", "satire", "prank", "goofy"},
	"action": {"action", "thriller", "spy", "heist", "assassin", "mission", "combat", "battle", "explosive", "mercenary", "chase", "martial", "revenge", "special forces"},
	"scifi":  {"sci-fi", "scifi", "science fiction", "space", "alien", "galaxy", "starship", "planet", "future", "futuristic", "cyberpunk", "dystopia", "robot", "android", "magic", "wizard", "dragon", "fantasy", "supernatural", "time travel"},
	"drama":  {"drama", "dramatic", "crime", "detective", "murder", "investigation", "courtroom", "tragedy", "empire", "cartel", "mafia", "trial", "prison", "biographical"},
	"family": {"family", "animated", "animation", "cartoon", "kids", "children", "fairy tale", "friendship", "magical", "young hero", "talking animal", "toy"},
}

func classifyShuffleMoods(title, overview, epOverview string, cached map[string]bool) map[string]bool {
	out := map[string]bool{}
	for k, v := range cached {
		if v {
			out[k] = true
		}
	}
	blob := strings.ToLower(title + " " + overview + " " + epOverview)
	for mood, words := range moodKeywords {
		for _, w := range words {
			if containsKeyword(blob, w) {
				out[mood] = true
				break
			}
		}
	}
	return out
}

func containsKeyword(haystack, kw string) bool {
	idx := strings.Index(haystack, kw)
	for idx >= 0 {
		beforeOK := idx == 0 || !isASCIIAlphaNum(haystack[idx-1])
		end := idx + len(kw)
		afterOK := end >= len(haystack) || !isASCIIAlphaNum(haystack[end])
		if beforeOK && afterOK {
			return true
		}
		next := strings.Index(haystack[idx+1:], kw)
		if next < 0 {
			break
		}
		idx += 1 + next
	}
	return false
}

func isASCIIAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
}

func parseShuffleSeed(raw string, now time.Time) (baseSeed int64, mode string) {
	clean := strings.ToLower(strings.TrimSpace(raw))
	if clean == "random" {
		return now.UnixNano(), "random"
	}
	if clean != "" {
		if v, err := strconv.ParseInt(clean, 10, 64); err == nil {
			return v, "custom"
		}
	}
	u := now.UTC()
	// Deterministic daily schedule seed so every viewer tuning in today sees the same live lineup.
	daySeed := int64(u.Year()*10000 + int(u.Month())*100 + u.Day())
	return daySeed, "daily"
}

func channelShuffleSeed(baseSeed int64, channelID string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(channelID))
	return baseSeed ^ int64(h.Sum64())
}

func buildScheduledChannel(id, name, desc string, pool []playableShuffleItem, baseSeed int64, now time.Time) (ShuffleTVChannel, bool) {
	if len(pool) == 0 {
		return ShuffleTVChannel{}, false
	}
	lineup := make([]playableShuffleItem, len(pool))
	copy(lineup, pool)

	rng := rand.New(rand.NewSource(channelShuffleSeed(baseSeed, id)))
	rng.Shuffle(len(lineup), func(i, j int) {
		lineup[i], lineup[j] = lineup[j], lineup[i]
	})

	var totalLoopSec int64
	for i := range lineup {
		if lineup[i].durationSec < 60 {
			lineup[i].durationSec = 1800
		}
		totalLoopSec += lineup[i].durationSec
	}
	if totalLoopSec <= 0 {
		return ShuffleTVChannel{}, false
	}

	wallPos := now.UTC().Unix() % totalLoopSec
	if wallPos < 0 {
		wallPos += totalLoopSec
	}

	curIdx := 0
	var acc int64
	for i, it := range lineup {
		if wallPos < acc+it.durationSec {
			curIdx = i
			break
		}
		acc += it.durationSec
	}
	liveOffset := wallPos - acc
	if liveOffset < 0 {
		liveOffset = 0
	}

	nowProg := lineup[curIdx].toProgram()
	nowProg.LiveOffsetSec = liveOffset

	startsIn := nowProg.DurationSec - liveOffset
	if startsIn < 1 {
		startsIn = 1
	}

	upNextCount := shuffleTVUpNextLimit
	if len(lineup) == 1 {
		upNextCount = 1
	} else if len(lineup) < upNextCount {
		upNextCount = min(shuffleTVUpNextLimit, len(lineup)*2)
	}
	upNext := make([]ShuffleTVProgram, 0, upNextCount)
	for step := 1; step <= upNextCount; step++ {
		idx := (curIdx + step) % len(lineup)
		prog := lineup[idx].toProgram()
		prog.StartsInSec = startsIn
		startsIn += prog.DurationSec
		upNext = append(upNext, prog)
	}

	return ShuffleTVChannel{
		ID:          id,
		Name:        name,
		Description: desc,
		ItemCount:   len(pool),
		NowPlaying:  nowProg,
		UpNext:      upNext,
	}, true
}

func (s *Server) handleGetShuffleTV(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	now := time.Now().UTC()
	baseSeed, seedMode := parseShuffleSeed(r.URL.Query().Get("seed"), now)

	allItems := s.loadPlayableShuffleItems(r, user)
	if len(allItems) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"channels":     []ShuffleTVChannel{},
			"seed_mode":    seedMode,
			"generated_at": now.Format(time.RFC3339),
		})
		return
	}

	var tvItems, movieItems, unwatchedItems, shortItems []playableShuffleItem
	moodBuckets := map[string][]playableShuffleItem{
		"comedy": {},
		"action": {},
		"scifi":  {},
		"drama":  {},
		"family": {},
	}
	type showGroup struct {
		titleID int64
		title   string
		items   []playableShuffleItem
	}
	showsByID := map[int64]*showGroup{}

	for _, it := range allItems {
		if it.mediaType == "tv" {
			tvItems = append(tvItems, it)
			if it.titleID > 0 && it.title != "" {
				sg := showsByID[it.titleID]
				if sg == nil {
					sg = &showGroup{titleID: it.titleID, title: it.title}
					showsByID[it.titleID] = sg
				}
				sg.items = append(sg.items, it)
			}
		} else if it.mediaType == "movie" {
			movieItems = append(movieItems, it)
		}
		if !it.completed {
			unwatchedItems = append(unwatchedItems, it)
		}
		if it.durationSec > 0 && it.durationSec < 35*60 {
			shortItems = append(shortItems, it)
		}
		for mood := range moodBuckets {
			if it.moods[mood] {
				moodBuckets[mood] = append(moodBuckets[mood], it)
			}
		}
	}

	type channelSpec struct {
		id    string
		name  string
		desc  string
		items []playableShuffleItem
	}
	specs := []channelSpec{
		{id: "mix-all", name: "All Server Mix", desc: "Movies and series shuffled 24/7 across your library", items: allItems},
		{id: "tv-mix", name: "24/7 Series Surf", desc: "Continuous episodes from every playable series", items: tvItems},
		{id: "comedy", name: "Comedy & Sitcoms", desc: "Sitcoms, stand-up, and feel-good laughs", items: moodBuckets["comedy"]},
		{id: "action", name: "Action & Thrillers", desc: "High-stakes action, heists, and edge-of-seat thrillers", items: moodBuckets["action"]},
		{id: "scifi", name: "Sci-Fi & Fantasy", desc: "Space operas, futuristic worlds, and epic fantasy", items: moodBuckets["scifi"]},
		{id: "drama", name: "Drama & Crime", desc: "Gripping dramas, mysteries, and crime stories", items: moodBuckets["drama"]},
		{id: "family", name: "Family & Animation", desc: "Animated favorites and all-ages adventures", items: moodBuckets["family"]},
		{id: "movies", name: "Movie Marathon", desc: "Back-to-back feature films around the clock", items: movieItems},
		{id: "unwatched", name: "Unwatched Gems", desc: "Playable movies and episodes you have not finished yet", items: unwatchedItems},
		{id: "short", name: "Quick Watch <35m", desc: "Bite-sized episodes and short watches under 35 minutes", items: shortItems},
	}

	var showGroups []*showGroup
	for _, sg := range showsByID {
		if len(sg.items) >= 2 {
			showGroups = append(showGroups, sg)
		}
	}
	sort.Slice(showGroups, func(i, j int) bool {
		if len(showGroups[i].items) != len(showGroups[j].items) {
			return len(showGroups[i].items) > len(showGroups[j].items)
		}
		if showGroups[i].title != showGroups[j].title {
			return showGroups[i].title < showGroups[j].title
		}
		return showGroups[i].titleID < showGroups[j].titleID
	})
	for i := 0; i < len(showGroups) && i < shuffleTVMaxShowChannels; i++ {
		sg := showGroups[i]
		specs = append(specs, channelSpec{
			id:    fmt.Sprintf("show-%d", sg.titleID),
			name:  sg.title + " 24/7",
			desc:  fmt.Sprintf("Non-stop marathon of %s (%d episodes)", sg.title, len(sg.items)),
			items: sg.items,
		})
	}

	channels := make([]ShuffleTVChannel, 0, len(specs))
	for _, sp := range specs {
		if ch, ok := buildScheduledChannel(sp.id, sp.name, sp.desc, sp.items, baseSeed, now); ok {
			channels = append(channels, ch)
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"channels":     channels,
		"seed_mode":    seedMode,
		"generated_at": now.Format(time.RFC3339),
	})
}

func (s *Server) handlePickTonight(w http.ResponseWriter, r *http.Request) {
	user, ok := mustUser(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()

	mood := strings.ToLower(strings.TrimSpace(q.Get("mood")))
	if mood == "" {
		mood = "any"
	}
	switch mood {
	case "any", "comedy", "action", "scifi", "drama", "family":
	default:
		writeError(w, http.StatusBadRequest, "mood must be any, comedy, action, scifi, drama, or family")
		return
	}

	mediaType := strings.ToLower(strings.TrimSpace(q.Get("media_type")))
	if mediaType == "" {
		mediaType = "any"
	}
	switch mediaType {
	case "any", "movie", "tv":
	default:
		writeError(w, http.StatusBadRequest, "media_type must be any, movie, or tv")
		return
	}

	maxMinutes := 0
	if rawMax := strings.TrimSpace(q.Get("max_minutes")); rawMax != "" {
		v, err := strconv.Atoi(rawMax)
		if err != nil || v < 0 {
			writeError(w, http.StatusBadRequest, "max_minutes must be a non-negative integer")
			return
		}
		maxMinutes = v
	}

	onlyUnwatched := q.Get("unwatched") == "1" || strings.EqualFold(q.Get("unwatched"), "true")

	seedVal := time.Now().UnixNano()
	if rawSeed := strings.TrimSpace(q.Get("seed")); rawSeed != "" && !strings.EqualFold(rawSeed, "random") {
		if parsed, err := strconv.ParseInt(rawSeed, 10, 64); err == nil {
			seedVal = parsed
		}
	}

	allItems := s.loadPlayableShuffleItems(r, user)
	filtered := make([]playableShuffleItem, 0, len(allItems))
	for _, it := range allItems {
		if mediaType != "any" && it.mediaType != mediaType {
			continue
		}
		if onlyUnwatched && it.completed {
			continue
		}
		if maxMinutes > 0 && maxMinutes < 999 && it.durationSec > int64(maxMinutes)*60 {
			continue
		}
		if mood != "any" && !it.moods[mood] {
			continue
		}
		filtered = append(filtered, it)
	}

	// Collapse multi-episode TV series to their best next playable episode (earliest unwatched in
	// season/episode order, or S01E01 if all watched) so the 3 picks cover distinct titles first.
	candidates := collapseSeriesForTonight(filtered)
	totalMatching := len(candidates)
	if totalMatching == 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"picks":          []PickTonightItem{},
			"total_matching": 0,
		})
		return
	}

	rng := rand.New(rand.NewSource(seedVal))
	type scoredCandidate struct {
		item  playableShuffleItem
		score float64
	}
	scored := make([]scoredCandidate, len(candidates))
	for i, c := range candidates {
		base := 1.0
		if !c.completed {
			base += 0.6
		}
		if c.inProgress {
			base += 0.35
		}
		if c.posterURL != "" {
			base += 0.25
		}
		if c.overview != "" {
			base += 0.15
		}
		// Add bounded random jitter so top-scoring candidates sample freshly on every spin.
		scored[i] = scoredCandidate{
			item:  c,
			score: base + rng.Float64()*1.25,
		}
	}
	sort.Slice(scored, func(i, j int) bool {
		return scored[i].score > scored[j].score
	})

	limit := min(pickTonightMaxPicks, len(scored))
	picks := make([]PickTonightItem, limit)
	for i := 0; i < limit; i++ {
		picks[i] = scored[i].item.toPickItem()
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"picks":          picks,
		"total_matching": totalMatching,
	})
}

func collapseSeriesForTonight(items []playableShuffleItem) []playableShuffleItem {
	if len(items) <= 1 {
		return items
	}
	out := make([]playableShuffleItem, 0, len(items))
	tvByTitle := map[int64]int{} // title_id -> index in out

	betterEpisode := func(cand, cur playableShuffleItem) bool {
		// Prefer unwatched over completed, then in-progress, then earliest (season, episode).
		if !cand.completed && cur.completed {
			return true
		}
		if cand.completed && !cur.completed {
			return false
		}
		if cand.inProgress && !cur.inProgress {
			return true
		}
		if !cand.inProgress && cur.inProgress {
			return false
		}
		if cand.seasonNumber != cur.seasonNumber {
			if cand.seasonNumber <= 0 {
				return false
			}
			if cur.seasonNumber <= 0 {
				return true
			}
			return cand.seasonNumber < cur.seasonNumber
		}
		if cand.episodeNumber != cur.episodeNumber {
			return cand.episodeNumber < cur.episodeNumber
		}
		return cand.relPath < cur.relPath
	}

	for _, it := range items {
		if it.mediaType != "tv" || it.titleID <= 0 {
			out = append(out, it)
			continue
		}
		if idx, exists := tvByTitle[it.titleID]; exists {
			if betterEpisode(it, out[idx]) {
				out[idx] = it
			}
			continue
		}
		tvByTitle[it.titleID] = len(out)
		out = append(out, it)
	}
	return out
}
