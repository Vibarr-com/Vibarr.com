package hunt

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/decision"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/scanner"
	"github.com/vibarr/vibarr/internal/tv"
)

const (
	defaultProfileID     = decision.DefaultProfileID
	maxCandidatesPerRun  = 100
	defaultSearchTimeout = 30 * time.Second
)

var (
	ErrNoIndexers           = errors.New("no enabled indexers configured; add an indexer in Configuration -> Indexers")
	ErrCandidateExpired     = errors.New("candidate expired or unknown; search again")
	ErrCandidateMismatch    = errors.New("candidate does not belong to this target")
	ErrCandidateBlocklisted = errors.New("release is on blocklist and cannot be grabbed")
	ErrCandidateRejected    = errors.New("candidate was rejected by the intent profile")
	ErrIndexersFailed       = errors.New("every indexer search failed")
)

// indexerFailure returns ErrIndexersFailed when every indexer query made with rep's context failed.
func indexerFailure(rep *indexers.SearchReport) error {
	if failed, first := rep.AllFailed(); failed {
		return fmt.Errorf("%w (%s)", ErrIndexersFailed, first)
	}
	return nil
}

var queryPunctRe = regexp.MustCompile(`[^\p{L}\p{N}]+`)

// Searcher abstracts indexers.Service so unit tests can inject fake feeds cleanly.
type Searcher interface {
	SearchAllCats(ctx context.Context, query string, cats []int, profileID string) ([]indexers.SearchResult, []decision.DecisionVerdict, error)
}

type indexerCounter interface {
	EnabledCount(ctx context.Context) (totalEnabled int, healthy int, err error)
}

type tmdbMovieSearcher interface {
	SearchMovieByTMDB(ctx context.Context, tmdbID int64, profileID string) ([]indexers.SearchResult, []decision.DecisionVerdict, error)
}

type tmdbTVSearcher interface {
	SearchTVByTMDB(ctx context.Context, tmdbID int64, season, episode int, profileID string) ([]indexers.SearchResult, []decision.DecisionVerdict, error)
}

type SearchOutcome struct {
	Title           string      `json:"title"`
	SlotID          int64       `json:"slot_id,omitempty"`
	EpisodeID       int64       `json:"episode_id,omitempty"`
	AirDate         string      `json:"air_date,omitempty"`
	Unaired         bool        `json:"unaired,omitempty"`
	AirDateGuard    bool        `json:"air_date_guard,omitempty"`
	AirDateGuarded  bool        `json:"air_date_guarded,omitempty"`
	Query           string      `json:"query"`
	QueriesTried    []string    `json:"queries_tried"`
	ProfileID       string      `json:"profile_id"`
	HealthyIndexers int         `json:"healthy_indexers"`
	Candidates      []Candidate `json:"candidates"`
	Accepted        int         `json:"accepted"`
	Rejected        int         `json:"rejected"`
	Blocklisted     int         `json:"blocklisted"`
	// SingleEpisodes counts the single episodes of the season a season-pack search left out.
	SingleEpisodes int    `json:"single_episodes,omitempty"`
	ExpiresAt      string `json:"expires_at"`
}

type GrabResult struct {
	Download     downloads.DownloadItem `json:"download"`
	Dispatch     downloads.Dispatch     `json:"dispatch"`
	Candidate    Candidate              `json:"-"`
	Title        string                 `json:"-"`
	TargetStatus string                 `json:"-"`
}

type Service struct {
	db     *db.Manager
	idx    Searcher
	dl     *downloads.Service
	movies *movies.Service
	tv     *tv.Service
	store  *Store
	events downloads.EventPublisher
	now    func() time.Time

	rejMu       sync.Mutex
	rejected    map[string]time.Time
	pushStrikes map[string]time.Time

	scanMu       sync.Mutex
	scanFrom     map[string]int
	lowDiskMu    sync.RWMutex
	lowDiskCheck func() bool
}

// SetLowDiskCheck wires an optional callback reporting whether the low-disk safety brake is active.
func (s *Service) SetLowDiskCheck(fn func() bool) {
	s.lowDiskMu.Lock()
	s.lowDiskCheck = fn
	s.lowDiskMu.Unlock()
}

func (s *Service) lowDiskActive() bool {
	s.lowDiskMu.RLock()
	fn := s.lowDiskCheck
	s.lowDiskMu.RUnlock()
	return fn != nil && fn()
}

func NewService(dbm *db.Manager, idx Searcher, dl *downloads.Service, mov *movies.Service, tvSvc *tv.Service, store *Store) *Service {
	if store == nil {
		store = NewStore(15*time.Minute, 500)
	}
	return &Service{
		db:       dbm,
		idx:      idx,
		dl:       dl,
		movies:   mov,
		tv:       tvSvc,
		store:    store,
		now:      time.Now,
		rejected: map[string]time.Time{},
	}
}

const pushRejectionTTL = 6 * time.Hour

func (s *Service) rememberPushRejection(releaseTitle string) {
	k := strings.ToLower(strings.TrimSpace(releaseTitle))
	if k == "" {
		return
	}
	now := s.now()
	s.rejMu.Lock()
	if s.rejected == nil {
		s.rejected = map[string]time.Time{}
	}
	for prev, exp := range s.rejected {
		if now.After(exp) {
			delete(s.rejected, prev)
		}
	}
	s.rejected[k] = now.Add(pushRejectionTTL)
	s.rejMu.Unlock()
}

// notePushFailure records a push failure that does not prove the release is bad (the downloader may
// be unavailable). The release is remembered as rejected only when it fails that way a second time.
func (s *Service) notePushFailure(releaseTitle string) {
	k := strings.ToLower(strings.TrimSpace(releaseTitle))
	if k == "" {
		return
	}
	now := s.now()
	s.rejMu.Lock()
	if s.pushStrikes == nil {
		s.pushStrikes = map[string]time.Time{}
	}
	for prev, exp := range s.pushStrikes {
		if now.After(exp) {
			delete(s.pushStrikes, prev)
		}
	}
	_, again := s.pushStrikes[k]
	if again {
		delete(s.pushStrikes, k)
	} else {
		s.pushStrikes[k] = now.Add(pushRejectionTTL)
	}
	s.rejMu.Unlock()
	if again {
		s.rememberPushRejection(releaseTitle)
	}
}

func (s *Service) isRecentlyRejected(releaseTitle string) bool {
	k := strings.ToLower(strings.TrimSpace(releaseTitle))
	if k == "" {
		return false
	}
	s.rejMu.Lock()
	defer s.rejMu.Unlock()
	exp, ok := s.rejected[k]
	if !ok {
		return false
	}
	if s.now().After(exp) {
		delete(s.rejected, k)
		return false
	}
	return true
}

func (s *Service) SetClock(fn func() time.Time) {
	if fn == nil {
		s.now = time.Now
		return
	}
	s.now = fn
}

func (s *Service) todayUTC() string {
	fn := s.now
	if fn == nil {
		fn = time.Now
	}
	return fn().UTC().Format("2006-01-02")
}

// unannouncedEpisodeSQL is true for an undated episode (table or alias %[1]s) of a synced series that
// has dated episodes: it belongs to a season or part that has no air date yet.
const unannouncedEpisodeSQL = `(%[1]s.air_date = ''
	AND EXISTS (SELECT 1 FROM titles ut WHERE ut.id = %[1]s.title_id AND ut.meta_synced_at != '')
	AND EXISTS (SELECT 1 FROM episodes ud WHERE ud.title_id = %[1]s.title_id AND ud.air_date != ''))`

func (s *Service) AirDateGuardEnabled(ctx context.Context) bool {
	return s.db.GeneralBool(ctx, "air_date_guard", true)
}

func (s *Service) SetEvents(p downloads.EventPublisher) {
	s.events = p
}

func (s *Service) Purge() {
	if s.store != nil {
		s.store.Purge()
	}
}

func (s *Service) Store() *Store {
	return s.store
}

func sanitizeQuery(raw string) string {
	raw = strings.NewReplacer("'", "", "’", "", "ʼ", "", "&", " and ").Replace(foldDiacritics(raw))
	clean := strings.TrimSpace(queryPunctRe.ReplaceAllString(raw, " "))
	if r := []rune(clean); len(r) > 120 {
		clean = strings.TrimSpace(string(r[:120]))
	}
	return clean
}

// BuildMovieQueries produces prioritized release search queries for a movie title.
func BuildMovieQueries(title string, year int) []string {
	base := sanitizeQuery(title)
	if base == "" {
		return nil
	}
	out := make([]string, 0, 2)
	if year > 0 {
		out = append(out, sanitizeQuery(fmt.Sprintf("%s %d", base, year)))
	}
	out = append(out, base)
	return out
}

// BuildEpisodeQueries produces canonical SxxExx, scene-numbered fallback, and anime absolute fallback queries.
func BuildEpisodeQueries(seriesTitle string, ep tv.Episode) []string {
	base := sanitizeQuery(seriesTitle)
	if base == "" {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, 3)
	add := func(q string) {
		q = sanitizeQuery(q)
		if q == "" {
			return
		}
		k := strings.ToLower(q)
		if seen[k] {
			return
		}
		seen[k] = true
		out = append(out, q)
	}
	add(fmt.Sprintf("%s S%02dE%02d", base, ep.SeasonNumber, ep.EpisodeNumber))
	if ep.SceneSeason > 0 && ep.SceneEpisode > 0 && (ep.SceneSeason != ep.SeasonNumber || ep.SceneEpisode != ep.EpisodeNumber) {
		add(fmt.Sprintf("%s S%02dE%02d", base, ep.SceneSeason, ep.SceneEpisode))
	}
	if ep.AbsoluteNumber > 0 {
		add(fmt.Sprintf("%s %02d", base, ep.AbsoluteNumber))
	}
	if len(ep.AirDate) == 10 && ep.AirDate[4] == '-' && ep.AirDate[7] == '-' {
		add(fmt.Sprintf("%s %s", base, strings.ReplaceAll(ep.AirDate, "-", " ")))
	}
	return out
}

func (s *Service) checkIndexers(ctx context.Context) (int, error) {
	if s.idx == nil {
		return 0, ErrNoIndexers
	}
	if cnt, ok := s.idx.(indexerCounter); ok {
		enabled, healthy, err := cnt.EnabledCount(ctx)
		if err != nil {
			return 0, err
		}
		if enabled == 0 {
			return 0, ErrNoIndexers
		}
		return healthy, nil
	}
	return 1, nil
}

// SearchMovie queries indexers for a movie slot, filters blocklist, scores item-by-item, and caches candidates.
func (s *Service) SearchMovie(ctx context.Context, movieID, slotID int64) (SearchOutcome, error) {
	m, err := s.movies.GetMovie(ctx, movieID)
	if err != nil {
		return SearchOutcome{}, err
	}
	if len(m.Slots) == 0 {
		return SearchOutcome{}, sql.ErrNoRows
	}

	var targetSlot movies.Slot
	found := false
	if slotID > 0 {
		for _, sl := range m.Slots {
			if sl.ID == slotID {
				targetSlot = sl
				found = true
				break
			}
		}
		if !found {
			return SearchOutcome{}, sql.ErrNoRows
		}
	} else {
		// Pick first missing slot, else first slot.
		targetSlot = m.Slots[0]
		for _, sl := range m.Slots {
			if sl.Status == "missing" {
				targetSlot = sl
				break
			}
		}
	}

	healthy, err := s.checkIndexers(ctx)
	if err != nil {
		return SearchOutcome{}, err
	}
	report := &indexers.SearchReport{}
	ctx = indexers.WithSearchReport(ctx, report)

	profileID := strings.TrimSpace(targetSlot.Profile)
	if profileID == "" {
		profileID = defaultProfileID
	}

	ident := TargetIdentity{Kind: TargetMovieSlot, Title: m.Title, Year: m.Year, Edition: strings.TrimSpace(targetSlot.Edition)}
	matchFn := func(title string) bool {
		ok, _ := MatchIdentity(title, ident)
		return ok
	}
	hasEditionHit := func(items []indexers.SearchResult) bool {
		if !isCustomEditionRequired(ident.Edition) {
			return len(items) > 0
		}
		for _, it := range items {
			p := decision.Parse(it.Title, it.SizeGB)
			if editionMatches(ident.Edition, p.Edition, it.Title) {
				return true
			}
		}
		return false
	}

	var raw []indexers.SearchResult
	var tried []string
	// Prefer structured Newznab/Torznab t=movie&tmdbid=<id> search when available; fall back to
	// title+year text queries if the indexer doesn't index by TMDB ID or returns no matching releases.
	if m.TMDBID > 0 {
		if ts, ok := s.idx.(tmdbMovieSearcher); ok {
			tctx, cancel := context.WithTimeout(ctx, defaultSearchTimeout)
			items, _, terr := ts.SearchMovieByTMDB(tctx, m.TMDBID, profileID)
			cancel()
			tried = append(tried, fmt.Sprintf("tmdb:%d", m.TMDBID))
			if terr == nil {
				for _, it := range items {
					if matchFn(it.Title) {
						raw = append(raw, it)
					}
				}
			}
		}
	}
	queries := BuildMovieQueries(m.Title, m.Year)
	if isCustomEditionRequired(ident.Edition) {
		edQ := sanitizeQuery(fmt.Sprintf("%s %d %s", sanitizeQuery(m.Title), m.Year, ident.Edition))
		if m.Year <= 0 {
			edQ = sanitizeQuery(fmt.Sprintf("%s %s", sanitizeQuery(m.Title), ident.Edition))
		}
		if edQ != "" {
			queries = append([]string{edQ}, queries...)
		}
	}
	textRan := 0
	if len(raw) == 0 || !hasEditionHit(raw) {
		textRaw, textTried, err := s.runSearchQueries(ctx, queries, []int{2000}, profileID, matchFn)
		if err != nil {
			return SearchOutcome{}, err
		}
		raw = append(raw, textRaw...)
		tried = append(tried, textTried...)
		textRan = len(textTried)
	}

	if len(raw) == 0 {
		if err := indexerFailure(report); err != nil {
			return SearchOutcome{}, err
		}
	}

	outcome, err := s.rankAndCache(ctx, TargetMovieSlot, m.ID, targetSlot.ID, targetSlot.ID, 0, profileID, ident, raw)
	if err != nil {
		return SearchOutcome{}, err
	}
	// Releases posted without the year only show up for the plain title query: run the queries not
	// tried yet when everything found so far is unusable.
	if outcome.Accepted == 0 && textRan < len(queries) {
		moreRaw, moreTried, merr := s.runSearchQueries(ctx, queries[textRan:], []int{2000}, profileID, matchFn)
		tried = append(tried, moreTried...)
		if merr == nil && len(moreRaw) > 0 {
			raw = append(raw, moreRaw...)
			if outcome, err = s.rankAndCache(ctx, TargetMovieSlot, m.ID, targetSlot.ID, targetSlot.ID, 0, profileID, ident, raw); err != nil {
				return SearchOutcome{}, err
			}
		}
	}
	outcome.Title = m.Title
	outcome.SlotID = targetSlot.ID
	outcome.QueriesTried = tried
	if len(tried) > 0 {
		outcome.Query = tried[len(tried)-1]
	}
	outcome.HealthyIndexers = healthy
	return outcome, nil
}

// SearchEpisode queries indexers for a TV episode using canonical + scene + absolute fallbacks.
func (s *Service) SearchEpisode(ctx context.Context, titleID, epID int64, profileID string) (SearchOutcome, error) {
	ep, seriesTitle, err := s.tv.GetEpisode(ctx, titleID, epID)
	if err != nil {
		return SearchOutcome{}, err
	}

	healthy, err := s.checkIndexers(ctx)
	if err != nil {
		return SearchOutcome{}, err
	}
	report := &indexers.SearchReport{}
	ctx = indexers.WithSearchReport(ctx, report)

	var raw []indexers.SearchResult
	var tried []string
	var seriesTMDB int64
	var seriesProfile string
	ts, hasTMDBTV := s.idx.(tmdbTVSearcher)
	ident := TargetIdentity{
		Kind:         TargetEpisode,
		Title:        seriesTitle,
		Season:       ep.SeasonNumber,
		Episode:      ep.EpisodeNumber,
		SceneSeason:  ep.SceneSeason,
		SceneEpisode: ep.SceneEpisode,
		Absolute:     ep.AbsoluteNumber,
		AirDate:      ep.AirDate,
	}
	if s.db != nil {
		// The series year separates reboots that share a title; matchFn and ranking read it from ident.
		_ = s.db.Main.QueryRowContext(ctx, "SELECT COALESCE(tmdb_id, 0), COALESCE(year, 0), COALESCE(NULLIF(profile, ''), '') FROM titles WHERE id = ?", ep.TitleID).Scan(&seriesTMDB, &ident.Year, &seriesProfile)
	}
	profileID = strings.TrimSpace(profileID)
	if profileID == "" {
		profileID = strings.TrimSpace(seriesProfile)
	}
	if profileID == "" {
		profileID = defaultProfileID
	}
	matchFn := func(title string) bool {
		ok, _ := MatchIdentity(title, ident)
		return ok
	}
	// Prefer structured Newznab/Torznab t=tvsearch&tmdbid=<id>&season=<S>&ep=<E> when series has a TMDB ID;
	// seamlessly fall back to canonical/scene/absolute text queries if no matching releases come back.
	if hasTMDBTV && seriesTMDB > 0 {
		tctx, cancel := context.WithTimeout(ctx, defaultSearchTimeout)
		items, _, terr := ts.SearchTVByTMDB(tctx, seriesTMDB, ep.SeasonNumber, ep.EpisodeNumber, profileID)
		cancel()
		tried = append(tried, fmt.Sprintf("tmdb:%d S%02dE%02d", seriesTMDB, ep.SeasonNumber, ep.EpisodeNumber))
		if terr == nil {
			for _, it := range items {
				if matchFn(it.Title) {
					raw = append(raw, it)
				}
			}
		}
	}
	if len(raw) == 0 {
		queries := BuildEpisodeQueries(seriesTitle, ep)
		textRaw, textTried, err := s.runSearchQueries(ctx, queries, []int{5000}, profileID, matchFn)
		if err != nil {
			return SearchOutcome{}, err
		}
		raw = append(raw, textRaw...)
		tried = append(tried, textTried...)
	}
	// Whole-season / season-pack fallback for regular seasons (season > 0) when single-episode
	// queries returned no releases. Strictly filter through matchFn so unrelated episodes from
	// the same season never pollute interactive candidates or auto-hunt.
	if len(raw) == 0 && ep.SeasonNumber > 0 {
		if hasTMDBTV && seriesTMDB > 0 {
			tctx, cancel := context.WithTimeout(ctx, defaultSearchTimeout)
			items, _, terr := ts.SearchTVByTMDB(tctx, seriesTMDB, ep.SeasonNumber, 0, profileID)
			cancel()
			tried = append(tried, fmt.Sprintf("tmdb:%d S%02d", seriesTMDB, ep.SeasonNumber))
			if terr == nil {
				for _, it := range items {
					if matchFn(it.Title) {
						raw = append(raw, it)
					}
				}
			}
		}
		if len(raw) == 0 {
			if base := sanitizeQuery(seriesTitle); base != "" {
				seasonQ := sanitizeQuery(fmt.Sprintf("%s S%02d", base, ep.SeasonNumber))
				sctx, cancel := context.WithTimeout(ctx, defaultSearchTimeout)
				items, _, serr := s.idx.SearchAllCats(sctx, seasonQ, []int{5000}, profileID)
				cancel()
				tried = append(tried, seasonQ)
				if serr == nil {
					for _, it := range items {
						if matchFn(it.Title) {
							raw = append(raw, it)
						}
					}
				}
			}
		}
	}

	if len(raw) == 0 {
		if err := indexerFailure(report); err != nil {
			return SearchOutcome{}, err
		}
	}

	outcome, err := s.rankAndCache(ctx, TargetEpisode, ep.TitleID, ep.ID, 0, ep.ID, profileID, ident, raw)
	if err != nil {
		return SearchOutcome{}, err
	}
	outcome.Title = fmt.Sprintf("%s S%02dE%02d", seriesTitle, ep.SeasonNumber, ep.EpisodeNumber)
	outcome.EpisodeID = ep.ID
	outcome.AirDate = ep.AirDate
	guard := s.AirDateGuardEnabled(ctx)
	unaired := tv.IsUnaired(ep.AirDate, s.todayUTC())
	outcome.Unaired = unaired
	outcome.AirDateGuard = guard
	outcome.AirDateGuarded = unaired && guard
	outcome.QueriesTried = tried
	if len(tried) > 0 {
		outcome.Query = tried[len(tried)-1]
	}
	outcome.HealthyIndexers = healthy
	return outcome, nil
}

// SearchSeason searches indexers specifically for full season packs covering seasonNumber of a TV
// series, caching candidates against the season's first episode so GrabSeason marks all aired
// missing episodes of the season as grabbed and the importer unpacks every episode in the pack.
func (s *Service) SearchSeason(ctx context.Context, titleID int64, seasonNumber int, profileID string) (SearchOutcome, error) {
	if seasonNumber <= 0 {
		return SearchOutcome{}, errors.New("season number must be >= 1")
	}
	sr, err := s.tv.GetSeries(ctx, titleID)
	if err != nil {
		return SearchOutcome{}, err
	}
	var firstEp *tv.Episode
	for i := range sr.Episodes {
		if sr.Episodes[i].SeasonNumber == seasonNumber {
			firstEp = &sr.Episodes[i]
			break
		}
	}
	if firstEp == nil {
		return SearchOutcome{}, sql.ErrNoRows
	}

	healthy, err := s.checkIndexers(ctx)
	if err != nil {
		return SearchOutcome{}, err
	}
	report := &indexers.SearchReport{}
	ctx = indexers.WithSearchReport(ctx, report)

	profileID = strings.TrimSpace(profileID)
	if profileID == "" {
		profileID = strings.TrimSpace(sr.Profile)
	}
	if profileID == "" {
		profileID = defaultProfileID
	}

	ident := TargetIdentity{
		Kind:         TargetEpisode,
		Title:        sr.Title,
		Year:         sr.Year,
		Season:       seasonNumber,
		Episode:      firstEp.EpisodeNumber,
		SceneSeason:  firstEp.SceneSeason,
		SceneEpisode: firstEp.SceneEpisode,
		Absolute:     firstEp.AbsoluteNumber,
	}
	singles := map[string]bool{}
	isMatchingPack := func(title string) bool {
		p := scanner.ParseFilename(strings.TrimSpace(title)+".mkv", 0)
		if p.Kind != scanner.KindEpisode {
			return false
		}
		if !p.IsSeasonPack {
			if p.Season == seasonNumber {
				single := ident
				single.Episode, single.SceneEpisode, single.Absolute = p.Episode, 0, 0
				if ok, _ := MatchIdentity(title, single); ok {
					singles[strings.ToLower(strings.TrimSpace(title))] = true
				}
			}
			return false
		}
		ok, _ := MatchIdentity(title, ident)
		return ok
	}

	var raw []indexers.SearchResult
	var tried []string
	ts, hasTMDBTV := s.idx.(tmdbTVSearcher)
	if hasTMDBTV && sr.TMDBID > 0 {
		tctx, cancel := context.WithTimeout(ctx, defaultSearchTimeout)
		items, _, terr := ts.SearchTVByTMDB(tctx, sr.TMDBID, seasonNumber, 0, profileID)
		cancel()
		tried = append(tried, fmt.Sprintf("tmdb:%d S%02d", sr.TMDBID, seasonNumber))
		if terr == nil {
			for _, it := range items {
				if isMatchingPack(it.Title) {
					raw = append(raw, it)
				}
			}
		}
	}
	if base := sanitizeQuery(sr.Title); base != "" {
		seasonQ := sanitizeQuery(fmt.Sprintf("%s S%02d", base, seasonNumber))
		sctx, cancel := context.WithTimeout(ctx, defaultSearchTimeout)
		items, _, serr := s.idx.SearchAllCats(sctx, seasonQ, []int{5000}, profileID)
		cancel()
		tried = append(tried, seasonQ)
		if serr == nil {
			for _, it := range items {
				if isMatchingPack(it.Title) {
					raw = append(raw, it)
				}
			}
		}
	}

	if len(raw) == 0 {
		if err := indexerFailure(report); err != nil {
			return SearchOutcome{}, err
		}
	}

	outcome, err := s.rankAndCache(ctx, TargetEpisode, sr.ID, firstEp.ID, 0, firstEp.ID, profileID, ident, raw)
	if err != nil {
		return SearchOutcome{}, err
	}
	outcome.Title = fmt.Sprintf("%s · Season %02d", sr.Title, seasonNumber)
	outcome.EpisodeID = firstEp.ID
	outcome.SingleEpisodes = len(singles)
	outcome.QueriesTried = tried
	if len(tried) > 0 {
		outcome.Query = tried[len(tried)-1]
	}
	outcome.HealthyIndexers = healthy
	return outcome, nil
}

// GrabSeason grabs a cached season-pack candidate for seasonNumber, marking all aired missing
// episodes of that season as grabbed.
func (s *Service) GrabSeason(ctx context.Context, titleID int64, seasonNumber int, candidateID string, force bool) (GrabResult, error) {
	if seasonNumber <= 0 {
		return GrabResult{}, errors.New("season number must be >= 1")
	}
	sr, err := s.tv.GetSeries(ctx, titleID)
	if err != nil {
		return GrabResult{}, err
	}
	var firstEpID int64
	for _, ep := range sr.Episodes {
		if ep.SeasonNumber == seasonNumber {
			firstEpID = ep.ID
			break
		}
	}
	if firstEpID == 0 {
		return GrabResult{}, sql.ErrNoRows
	}
	return s.GrabEpisode(ctx, titleID, firstEpID, candidateID, force)
}

func (s *Service) runSearchQueries(ctx context.Context, queries []string, cats []int, profileID string, matchFn func(string) bool) ([]indexers.SearchResult, []string, error) {
	searchCtx, cancel := context.WithTimeout(ctx, defaultSearchTimeout)
	defer cancel()

	tried := make([]string, 0, len(queries))
	all := make([]indexers.SearchResult, 0)
	var firstErr error
	for _, q := range queries {
		tried = append(tried, q)
		res, _, err := s.idx.SearchAllCats(searchCtx, q, cats, profileID)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if len(res) == 0 {
			continue
		}
		all = append(all, res...)
		if matchFn == nil {
			return all, tried, nil
		}
		for _, r := range res {
			if matchFn(r.Title) {
				return all, tried, nil
			}
		}
	}
	if len(all) == 0 && firstErr != nil {
		return nil, tried, firstErr
	}
	return all, tried, nil
}

// maxReleaseTitleLen bounds what is parsed, stored and logged per release; real names are far shorter.
const maxReleaseTitleLen = 1000

func (s *Service) rankAndCache(
	ctx context.Context,
	kind TargetKind,
	titleID, targetID, slotID, epID int64,
	profileID string,
	ident TargetIdentity,
	raw []indexers.SearchResult,
) (SearchOutcome, error) {
	prof, err := decision.ResolveOrStrict(ctx, s.db, profileID, defaultProfileID)
	if err != nil {
		return SearchOutcome{}, err
	}

	blocked, err := s.dl.BlocklistedTitleSet(ctx)
	if err != nil {
		return SearchOutcome{}, err
	}

	type dedupKey struct {
		title     string
		indexerID int64
	}
	seen := map[dedupKey]bool{}
	cands := make([]Candidate, 0, len(raw))

	for _, r := range raw {
		relTitle := strings.TrimSpace(r.Title)
		if relTitle == "" || len(relTitle) > maxReleaseTitleLen {
			continue
		}
		proto, perr := downloads.NormalizeProtocol(r.Protocol)
		if perr != nil {
			continue
		}
		dk := dedupKey{title: strings.ToLower(relTitle), indexerID: r.IndexerID}
		if seen[dk] {
			continue
		}
		seen[dk] = true

		// Evaluate item-by-item with protocol & release identity gate so wrong-title/wrong-episode hits never auto-grab.
		parsedRel := decision.Parse(relTitle, r.SizeGB)
		parsedRel.Protocol = proto
		if kind != TargetEpisode {
			// Pack-scaled size limits only apply to TV episode searches; movie limits are never loosened.
			parsedRel.SeasonPack, parsedRel.SeasonCount, parsedRel.EpisodeCount = false, 0, 0
		}
		verdict := decision.Evaluate(parsedRel, prof)
		isBlocked := blocked[dk.title]

		accepted := verdict.Accepted
		rejectReason := ""
		if !verdict.Accepted {
			rejectReason = firstRejectDetail(verdict)
		}
		if accepted {
			if okID, idReason := MatchIdentity(relTitle, ident); !okID {
				accepted = false
				rejectReason = idReason
			}
		}
		if accepted && kind == TargetMovieSlot && !editionMatches(ident.Edition, parsedRel.Edition, relTitle) {
			accepted = false
			rejectReason = fmt.Sprintf("edition %q does not match slot edition %q", parsedRel.Edition, strings.TrimSpace(ident.Edition))
		}
		if downloads.IsMalwareFilename(relTitle) {
			accepted = false
			rejectReason = fmt.Sprintf("fake release: the name ends in a program file (%s), not a video", strings.ToLower(filepath.Ext(relTitle)))
		}
		if isBlocked {
			accepted = false
			rejectReason = "release is on blocklist"
		}
		if accepted && downloads.ValidateReleaseLink(proto, strings.TrimSpace(r.Link)) != nil {
			accepted = false
			rejectReason = "the indexer gave no usable download link"
		}
		if accepted && proto == "torrent" && r.SeedersKnown && r.Seeders <= 0 {
			accepted = false
			rejectReason = "dead torrent (0 seeders reported by tracker)"
		}
		if accepted && s.dl != nil {
			if perr := s.dl.ProtocolAllowed(ctx, proto); perr != nil {
				accepted = false
				rejectReason = perr.Error()
			}
		}

		isPack := false
		if kind == TargetEpisode {
			isPack = scanner.ParseFilename(relTitle+".mkv", 0).IsSeasonPack
		}

		cands = append(cands, Candidate{
			Kind:         kind,
			TitleID:      titleID,
			SlotID:       slotID,
			EpisodeID:    epID,
			IndexerID:    r.IndexerID,
			IndexerName:  r.IndexerName,
			ReleaseTitle: relTitle,
			Protocol:     proto,
			link:         strings.TrimSpace(r.Link),
			SizeGB:       r.SizeGB,
			Seeders:      r.Seeders,
			SeedersKnown: r.SeedersKnown,
			PublishDate:  r.PublishDate,
			Score:        verdict.Score,
			IsPack:       isPack,
			Accepted:     accepted,
			Blocklisted:  isBlocked,
			RejectReason: rejectReason,
			Verdict:      verdict,
			ProfileID:    prof.ID,
		})
	}

	sort.SliceStable(cands, func(i, j int) bool { return candidateBefore(cands[i], cands[j]) })

	if len(cands) > maxCandidatesPerRun {
		cands = cands[:maxCandidatesPerRun]
	}

	stored, exp := s.store.PutSet(kind, targetID, cands)

	out := SearchOutcome{
		ProfileID:  prof.ID,
		Candidates: stored,
		ExpiresAt:  exp.UTC().Format(time.RFC3339),
	}
	for _, c := range stored {
		if c.Blocklisted {
			out.Blocklisted++
		} else if c.Accepted {
			out.Accepted++
		} else {
			out.Rejected++
		}
	}
	return out, nil
}

// candidateBefore orders search candidates best-first. It is a strict total order over the compared fields.
func candidateBefore(a, b Candidate) bool {
	if a.Accepted != b.Accepted {
		return a.Accepted
	}
	if a.Blocklisted != b.Blocklisted {
		return !a.Blocklisted
	}
	if a.Score != b.Score {
		return a.Score > b.Score
	}
	if a.IsPack != b.IsPack {
		return !a.IsPack
	}
	// Seeders only compare between two torrents, so protocols are grouped first; comparing a torrent
	// with a Usenet release by size instead made the ordering circular.
	if a.Protocol != b.Protocol {
		return a.Protocol == "usenet"
	}
	if a.Protocol == "torrent" && a.Seeders != b.Seeders {
		return a.Seeders > b.Seeders
	}
	if a.SizeGB != b.SizeGB {
		return a.SizeGB < b.SizeGB
	}
	// Final tie-breaks keep the order independent of indexer response order.
	if a.ReleaseTitle != b.ReleaseTitle {
		return a.ReleaseTitle < b.ReleaseTitle
	}
	return a.IndexerID < b.IndexerID
}

func firstRejectDetail(v decision.DecisionVerdict) string {
	for _, r := range v.Reasons {
		if r.Impact < 0 && strings.TrimSpace(r.Detail) != "" {
			return r.Detail
		}
	}
	return v.Summary
}

// GrabMovie validates a cached movie-slot candidate server-side, enforces blocklist & VPN kill-switch,
// records the download, and updates the slot status to grabbed (unless already available or hygiene-blocked).
func (s *Service) GrabMovie(ctx context.Context, movieID, slotID int64, candidateID string, force bool) (GrabResult, error) {
	if slotID <= 0 {
		return GrabResult{}, errors.New("slot_id is required")
	}
	m, err := s.movies.GetMovie(ctx, movieID)
	if err != nil {
		return GrabResult{}, err
	}
	return s.grab(ctx, TargetMovieSlot, movieID, slotID, candidateID, force, m.Title, "movie_hunt")
}

// GrabEpisode validates a cached episode candidate server-side, enforces blocklist & VPN kill-switch,
// records the download, and updates the episode status to grabbed (unless already available or hygiene-blocked).
func (s *Service) GrabEpisode(ctx context.Context, titleID, epID int64, candidateID string, force bool) (GrabResult, error) {
	ep, seriesTitle, err := s.tv.GetEpisode(ctx, titleID, epID)
	if err != nil {
		return GrabResult{}, err
	}
	display := fmt.Sprintf("%s S%02dE%02d", seriesTitle, ep.SeasonNumber, ep.EpisodeNumber)
	return s.grab(ctx, TargetEpisode, titleID, epID, candidateID, force, display, "tv_hunt")
}

func (s *Service) grab(
	ctx context.Context,
	kind TargetKind,
	titleID, targetID int64,
	candidateID string,
	force bool,
	displayTitle, source string,
) (GrabResult, error) {
	candidateID = strings.TrimSpace(candidateID)
	if candidateID == "" {
		return GrabResult{}, errors.New("candidate_id is required")
	}

	cand, ok := s.store.Get(candidateID)
	if !ok {
		return GrabResult{}, ErrCandidateExpired
	}
	if cand.Kind != kind || cand.TitleID != titleID {
		return GrabResult{}, ErrCandidateMismatch
	}
	if kind == TargetMovieSlot && cand.SlotID != targetID {
		return GrabResult{}, ErrCandidateMismatch
	}
	if kind == TargetEpisode && cand.EpisodeID != targetID {
		return GrabResult{}, ErrCandidateMismatch
	}

	// Re-check release_blocklist at grab time; never allow force to override a blocklisted release.
	blocked, err := s.dl.IsReleaseBlocklisted(ctx, cand.ReleaseTitle)
	if err != nil {
		return GrabResult{}, err
	}
	if cand.Blocklisted || blocked {
		return GrabResult{}, ErrCandidateBlocklisted
	}

	if !cand.Accepted && !force {
		return GrabResult{}, ErrCandidateRejected
	}

	tid := titleID
	target := downloads.DownloadTarget{TitleID: &tid}
	if kind == TargetMovieSlot {
		target.SlotID = targetID
	} else {
		target.EpisodeID = targetID
	}

	// VPN Kill-Switch, link validation, malware hygiene guard, and live client push run inside dl.Grab.
	// If blocked (GateError) or all enabled clients reject (PushError), candidate stays in store & slot/episode remain untouched.
	dlItem, disp, err := s.dl.Grab(downloads.WithGrabSource(ctx, source), downloads.GrabInput{
		Target:       target,
		ReleaseTitle: cand.ReleaseTitle,
		Link:         cand.Link(),
		Protocol:     cand.Protocol,
		SizeBytes:    int64(cand.SizeGB * (1 << 30)),
		IndexerID:    cand.IndexerID,
	})
	if err != nil {
		return GrabResult{}, err
	}

	// Single-use consumption only after download record succeeds.
	s.store.Take(candidateID)

	// The release is with the downloader now, so the bookkeeping below finishes even when the
	// caller has given up; otherwise the target stays missing and is grabbed a second time.
	ctx, finish := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer finish()

	now := s.now().UTC().Format(time.RFC3339Nano)
	skipUnannounced := 0
	if kind != TargetMovieSlot && dlItem.State != "blocked" && s.AirDateGuardEnabled(ctx) {
		skipUnannounced = 1
	}
	var statusAfter string
	if dlItem.State == "blocked" {
		// Hygiene-blocked release must NOT mark slot or episode as grabbed.
		statusAfter = s.currentTargetStatus(ctx, kind, titleID, targetID)
	} else {
		if werr := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
			if kind == TargetMovieSlot {
				if _, err := tx.ExecContext(
					ctx,
					"UPDATE slots SET status = 'grabbed', updated_at = ? WHERE id = ? AND title_id = ? AND status != 'available'",
					now, targetID, titleID,
				); err != nil {
					return err
				}
				return tx.QueryRowContext(ctx, "SELECT status FROM slots WHERE id = ? AND title_id = ?", targetID, titleID).Scan(&statusAfter)
			}
			if _, err := tx.ExecContext(
				ctx,
				"UPDATE episodes SET status = 'grabbed', updated_at = ? WHERE id = ? AND title_id = ? AND status != 'available'",
				now, targetID, titleID,
			); err != nil {
				return err
			}
			// If a season pack was grabbed, mark all missing episodes in the covered season range as grabbed
			// so auto-hunt does not re-grab the same season pack for E02..E10. Unaired and unannounced episodes
			// stay missing: the pack cannot hold them, and nothing resets them after the pack imports.
			safeRelTitle := strings.NewReplacer(" / ", " | ", "/", " ", "\\", " ").Replace(cand.ReleaseTitle)
			if p := scanner.ParseFilename(safeRelTitle+".mkv", 0); p.IsSeasonPack && p.Season > 0 {
				endSeason := p.SeasonEnd
				if endSeason < p.Season {
					endSeason = p.Season
				}
				if _, err := tx.ExecContext(
					ctx,
					"UPDATE episodes SET status = 'grabbed', updated_at = ? WHERE title_id = ? AND season_number BETWEEN ? AND ? AND status = 'missing' "+
						"AND air_date <= ? AND NOT (? = 1 AND "+fmt.Sprintf(unannouncedEpisodeSQL, "episodes")+")",
					now, titleID, p.Season, endSeason, s.todayUTC(), skipUnannounced,
				); err != nil {
					return err
				}
			}
			return tx.QueryRowContext(ctx, "SELECT status FROM episodes WHERE id = ? AND title_id = ?", targetID, titleID).Scan(&statusAfter)
		}); werr != nil {
			slog.Warn("hunt grab target status update failed", "kind", kind, "title_id", titleID, "target_id", targetID, "error", werr)
		}
	}

	s.publishGrabbed(ctx, kind, titleID, targetID, displayTitle, source, cand, dlItem, disp)

	return GrabResult{
		Download:     dlItem,
		Dispatch:     disp,
		Candidate:    cand,
		Title:        displayTitle,
		TargetStatus: statusAfter,
	}, nil
}

func (s *Service) publishGrabbed(
	ctx context.Context,
	kind TargetKind,
	titleID, targetID int64,
	displayTitle, source string,
	cand Candidate,
	dl downloads.DownloadItem,
	disp downloads.Dispatch,
) {
	if s.events == nil {
		return
	}
	var slotVal, epVal any
	entityKind := "movie"
	if kind == TargetMovieSlot {
		slotVal = targetID
	} else {
		entityKind = "tv"
		epVal = targetID
	}
	_, _ = s.events.Publish(ctx, "download.grabbed", map[string]any{
		"source":        source,
		"title_id":      titleID,
		"slot_id":       slotVal,
		"episode_id":    epVal,
		"title":         displayTitle,
		"release_title": dl.ReleaseTitle,
		"protocol":      dl.Protocol,
		"indexer":       cand.IndexerName,
		"score":         cand.Score,
		"download_id":   dl.ID,
		"state":         dl.State,
		"client_name":   disp.ClientName,
		"external_id":   disp.ExternalID,
		"dispatched":    disp.Dispatched,
	}, entityKind, strconv.FormatInt(titleID, 10))
}

func (s *Service) currentTargetStatus(ctx context.Context, kind TargetKind, titleID, targetID int64) string {
	var st string
	if kind == TargetMovieSlot {
		_ = s.db.Main.QueryRowContext(ctx, "SELECT status FROM slots WHERE id = ? AND title_id = ?", targetID, titleID).Scan(&st)
	} else {
		_ = s.db.Main.QueryRowContext(ctx, "SELECT status FROM episodes WHERE id = ? AND title_id = ?", targetID, titleID).Scan(&st)
	}
	return st
}
