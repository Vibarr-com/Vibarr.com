package sports

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/decision"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/indexers"
)

var ValidSports = map[string]bool{
	"football":   true,
	"soccer":     true,
	"f1":         true,
	"mma":        true,
	"basketball": true,
	"baseball":   true,
	"hockey":     true,
	"boxing":     true,
	"motorsport": true,
	"ppv":        true,
	"other":      true,
}

var leagueAliases = map[string]string{
	"f1":               "Formula1",
	"formula 1":        "Formula1",
	"formula one":      "Formula1",
	"formula1":         "Formula1",
	"premier league":   "EPL",
	"epl":              "EPL",
	"champions league": "UEFA Champions League",
	"ucl":              "UEFA Champions League",
	"nfl":              "NFL",
	"ufc":              "UFC",
	"nba":              "NBA",
	"nhl":              "NHL",
	"mlb":              "MLB",
	"motogp":           "MotoGP",
	"nascar":           "NASCAR",
	"boxing":           "Boxing",
}

var (
	leagueRe = regexp.MustCompile(`^[A-Za-z0-9 .-]{1,40}$`)
	punctRe  = regexp.MustCompile(`[^A-Za-z0-9]+`)
	dateRe   = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
)

type Event struct {
	ID               int64       `json:"id"`
	Title            string      `json:"title"`
	Year             int         `json:"year"`
	Monitored        bool        `json:"monitored"`
	Sport            string      `json:"sport"`
	League           string      `json:"league"`
	EventDate        string      `json:"event_date"`
	Participants     string      `json:"participants"`
	RoundLabel       string      `json:"round_label"`
	SearchQuery      string      `json:"search_query"`
	GeneratedQueries []string    `json:"generated_queries"`
	ProfileID        string      `json:"profile_id"`
	Status           string      `json:"status"`
	LastSearchedAt   string      `json:"last_searched_at"`
	CreatedAt        string      `json:"created_at"`
	Candidates       []Candidate `json:"candidates,omitempty"`
}

type Candidate struct {
	ID             int64   `json:"id"`
	TitleID        int64   `json:"title_id"`
	IndexerID      int64   `json:"indexer_id"`
	IndexerName    string  `json:"indexer_name"`
	ReleaseTitle   string  `json:"release_title"`
	Protocol       string  `json:"protocol"`
	SizeGB         float64 `json:"size_gb"`
	Score          int     `json:"score"`
	RejectedReason string  `json:"rejected_reason"`
	CreatedAt      string  `json:"created_at"`
}

type CreateInput struct {
	Sport        string `json:"sport"`
	League       string `json:"league"`
	EventDate    string `json:"event_date"`
	Participants string `json:"participants"`
	RoundLabel   string `json:"round_label"`
	SearchQuery  string `json:"search_query"`
	ProfileID    string `json:"profile_id"`
}

type UpdateInput struct {
	Sport        *string `json:"sport"`
	League       *string `json:"league"`
	EventDate    *string `json:"event_date"`
	Participants *string `json:"participants"`
	RoundLabel   *string `json:"round_label"`
	SearchQuery  *string `json:"search_query"`
	ProfileID    *string `json:"profile_id"`
	Monitored    *bool   `json:"monitored"`
}

type SearchOutcome struct {
	QueriesTried []string    `json:"queries_tried"`
	Candidates   []Candidate `json:"candidates"`
	Status       string      `json:"status"`
}

type Service struct {
	db        *db.Manager
	indexers  *indexers.Service
	downloads *downloads.Service
}

func NewService(dbm *db.Manager, idx *indexers.Service, dl *downloads.Service) *Service {
	return &Service{db: dbm, indexers: idx, downloads: dl}
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return strings.TrimSpace(string(r[:max]))
}

func sanitizeQuery(s string) string {
	s = strings.TrimSpace(punctRe.ReplaceAllString(s, " "))
	if len(s) > 120 {
		s = strings.TrimSpace(s[:120])
	}
	return s
}

func LeagueAlias(league string) string {
	key := strings.ToLower(strings.TrimSpace(league))
	if alias, ok := leagueAliases[key]; ok {
		return alias
	}
	return sanitizeQuery(league)
}

// BuildQueries returns up to 4 prioritized scene-friendly release search queries (<=120 chars each).
func BuildQueries(ev Event) []string {
	seen := map[string]bool{}
	out := make([]string, 0, 4)
	add := func(raw string) {
		q := sanitizeQuery(raw)
		if q == "" {
			return
		}
		k := strings.ToLower(q)
		if seen[k] || len(out) >= 4 {
			return
		}
		seen[k] = true
		out = append(out, q)
	}

	if strings.TrimSpace(ev.SearchQuery) != "" {
		add(ev.SearchQuery)
	}

	alias := LeagueAlias(ev.League)
	dateParts := strings.Split(ev.EventDate, "-")
	yyyy, mm, dd := "", "", ""
	if len(dateParts) == 3 {
		yyyy, mm, dd = dateParts[0], dateParts[1], dateParts[2]
	}

	partClean := strings.ReplaceAll(strings.ReplaceAll(ev.Participants, " vs. ", " "), " vs ", " ")
	partClean = strings.ReplaceAll(partClean, " VS ", " ")
	partClean = sanitizeQuery(partClean)
	roundClean := sanitizeQuery(ev.RoundLabel)

	if partClean != "" && yyyy != "" {
		add(fmt.Sprintf("%s %s %s %s %s", alias, yyyy, mm, dd, partClean))
	}
	if roundClean != "" {
		if strings.HasPrefix(strings.ToLower(roundClean), strings.ToLower(alias)) {
			add(roundClean)
		} else if yyyy != "" {
			add(fmt.Sprintf("%s %s %s", alias, yyyy, roundClean))
		} else {
			add(fmt.Sprintf("%s %s", alias, roundClean))
		}
	}
	if yyyy != "" {
		add(fmt.Sprintf("%s %s %s %s", alias, yyyy, mm, dd))
	}
	return out
}

func formatDisplayTitle(league, participants, roundLabel, eventDate string) string {
	detail := strings.TrimSpace(participants)
	if detail == "" {
		detail = strings.TrimSpace(roundLabel)
	}
	if detail == "" {
		detail = "Live Event"
	}
	return fmt.Sprintf("%s – %s (%s)", strings.TrimSpace(league), detail, eventDate)
}

// StatusSQL is the current status of the sports_events row under alias. A grabbed event follows its
// downloads: available once one is imported, and searching again when none is left running.
func StatusSQL(alias string) string {
	return "CASE WHEN " + alias + ".status IN ('available', 'downloaded') THEN " + alias + ".status " +
		"WHEN " + importedSQL(alias) + " THEN 'available' " +
		"WHEN EXISTS (SELECT 1 FROM downloads d WHERE d.title_id = " + alias + ".title_id AND d.state NOT IN ('pending_dispatch', 'imported', 'failed', 'blocked', 'cancelled')) THEN 'grabbed' " +
		"WHEN " + alias + ".status = 'grabbed' THEN 'searching' ELSE " + alias + ".status END"
}

func importedSQL(alias string) string {
	return "EXISTS (SELECT 1 FROM downloads d WHERE d.title_id = " + alias + ".title_id AND d.state = 'imported')"
}

// keepImported stores 'available' for imported events, so it outlives the download history. It is
// skipped while another write runs; the next read stores it.
func (s *Service) keepImported(ctx context.Context) {
	const due = "status NOT IN ('available', 'downloaded') AND "
	var pending bool
	if err := s.db.ReadMain().QueryRowContext(ctx,
		"SELECT EXISTS (SELECT 1 FROM sports_events WHERE "+due+importedSQL("sports_events")+")",
	).Scan(&pending); err != nil || !pending {
		return
	}
	if _, err := s.db.TryWriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE sports_events SET status = 'available' WHERE "+due+importedSQL("sports_events"))
		return err
	}); err != nil {
		slog.Warn("could not store the status of imported sports events", "error", err)
	}
}

func (s *Service) List(ctx context.Context, allowedTitleIDs map[int64]bool) ([]Event, error) {
	s.keepImported(ctx)
	rows, err := s.db.ReadMain().QueryContext(ctx,
		"SELECT t.id, t.title, t.year, t.monitored, t.created_at, "+
			"e.sport, e.league, e.event_date, e.participants, e.round_label, e.search_query, e.profile_id, "+StatusSQL("e")+", e.last_searched_at "+
			"FROM titles t INNER JOIN sports_events e ON e.title_id = t.id "+
			"WHERE t.media_type = 'event' ORDER BY e.event_date DESC, t.id DESC",
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []Event{}
	for rows.Next() {
		var ev Event
		var mon int
		if err := rows.Scan(
			&ev.ID, &ev.Title, &ev.Year, &mon, &ev.CreatedAt,
			&ev.Sport, &ev.League, &ev.EventDate, &ev.Participants, &ev.RoundLabel,
			&ev.SearchQuery, &ev.ProfileID, &ev.Status, &ev.LastSearchedAt,
		); err != nil {
			return nil, err
		}
		if allowedTitleIDs != nil && !allowedTitleIDs[ev.ID] {
			continue
		}
		ev.Monitored = mon != 0
		ev.GeneratedQueries = BuildQueries(ev)
		out = append(out, ev)
	}
	return out, rows.Err()
}

func (s *Service) Get(ctx context.Context, id int64) (Event, error) {
	s.keepImported(ctx)
	var ev Event
	var mon int
	err := s.db.Main.QueryRowContext(ctx,
		"SELECT t.id, t.title, t.year, t.monitored, t.created_at, "+
			"e.sport, e.league, e.event_date, e.participants, e.round_label, e.search_query, e.profile_id, "+StatusSQL("e")+", e.last_searched_at "+
			"FROM titles t INNER JOIN sports_events e ON e.title_id = t.id "+
			"WHERE t.id = ? AND t.media_type = 'event'",
		id,
	).Scan(
		&ev.ID, &ev.Title, &ev.Year, &mon, &ev.CreatedAt,
		&ev.Sport, &ev.League, &ev.EventDate, &ev.Participants, &ev.RoundLabel,
		&ev.SearchQuery, &ev.ProfileID, &ev.Status, &ev.LastSearchedAt,
	)
	if err != nil {
		return Event{}, err
	}
	ev.Monitored = mon != 0
	ev.GeneratedQueries = BuildQueries(ev)
	cands, _ := s.listFreshCandidates(ctx, id)
	ev.Candidates = cands
	return ev, nil
}

func (s *Service) Create(ctx context.Context, in CreateInput) (Event, error) {
	sport := strings.ToLower(strings.TrimSpace(in.Sport))
	if sport == "" {
		sport = "other"
	}
	if !ValidSports[sport] {
		return Event{}, fmt.Errorf("invalid sport %q", sport)
	}
	league := strings.TrimSpace(in.League)
	if !leagueRe.MatchString(league) {
		return Event{}, errors.New("league must be 1-40 chars using letters, numbers, spaces, dots, or hyphens")
	}
	eventDate := strings.TrimSpace(in.EventDate)
	if !dateRe.MatchString(eventDate) {
		return Event{}, errors.New("event_date must be YYYY-MM-DD")
	}
	parsedDate, err := time.Parse("2006-01-02", eventDate)
	if err != nil {
		return Event{}, errors.New("event_date is not a valid calendar date")
	}
	participants := truncateRunes(strings.TrimSpace(in.Participants), 200)
	roundLabel := truncateRunes(strings.TrimSpace(in.RoundLabel), 80)
	searchQuery := truncateRunes(strings.TrimSpace(in.SearchQuery), 120)
	profileID := strings.TrimSpace(in.ProfileID)
	if profileID == "" {
		profileID = decision.DefaultProfileID
	} else if _, ok := decision.Resolve(ctx, s.db, profileID); !ok {
		return Event{}, fmt.Errorf("unknown profile %q", profileID)
	}
	displayTitle := formatDisplayTitle(league, participants, roundLabel, eventDate)
	now := time.Now().UTC().Format(time.RFC3339Nano)

	var id int64
	err = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx,
			"INSERT INTO titles (media_type, title, year, overview, poster_url, monitored, created_at, updated_at) "+
				"VALUES ('event', ?, ?, '', '', 1, ?, ?) RETURNING id",
			displayTitle, parsedDate.Year(), now, now,
		).Scan(&id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			"INSERT INTO sports_events (title_id, sport, league, event_date, participants, round_label, search_query, profile_id, status, last_searched_at) "+
				"VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'upcoming', '')",
			id, sport, league, eventDate, participants, roundLabel, searchQuery, profileID,
		)
		return err
	})
	if err != nil {
		return Event{}, err
	}
	return s.Get(ctx, id)
}

func (s *Service) Update(ctx context.Context, id int64, in UpdateInput) (Event, error) {
	// Validate caller-supplied fields (including profile lookup) before acquiring the write transaction.
	var nextSport, nextLeague, nextDate, nextParticipants, nextRound, nextQuery, nextProfile *string
	var nextYear int
	if in.Sport != nil {
		sp := strings.ToLower(strings.TrimSpace(*in.Sport))
		if !ValidSports[sp] {
			return Event{}, fmt.Errorf("invalid sport %q", sp)
		}
		nextSport = &sp
	}
	if in.League != nil {
		lg := strings.TrimSpace(*in.League)
		if !leagueRe.MatchString(lg) {
			return Event{}, errors.New("invalid league")
		}
		nextLeague = &lg
	}
	if in.EventDate != nil {
		dt := strings.TrimSpace(*in.EventDate)
		parsed, err := time.Parse("2006-01-02", dt)
		if err != nil || !dateRe.MatchString(dt) {
			return Event{}, errors.New("event_date must be YYYY-MM-DD")
		}
		nextDate = &dt
		nextYear = parsed.Year()
	}
	if in.Participants != nil {
		v := truncateRunes(strings.TrimSpace(*in.Participants), 200)
		nextParticipants = &v
	}
	if in.RoundLabel != nil {
		v := truncateRunes(strings.TrimSpace(*in.RoundLabel), 80)
		nextRound = &v
	}
	if in.SearchQuery != nil {
		sq := truncateRunes(strings.TrimSpace(*in.SearchQuery), 120)
		nextQuery = &sq
	}
	if in.ProfileID != nil && strings.TrimSpace(*in.ProfileID) != "" {
		pid := strings.TrimSpace(*in.ProfileID)
		if _, ok := decision.Resolve(ctx, s.db, pid); !ok {
			return Event{}, fmt.Errorf("unknown profile %q", pid)
		}
		nextProfile = &pid
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var ev Event
		var mon int
		if err := tx.QueryRowContext(ctx,
			"SELECT t.id, t.title, t.year, t.monitored, "+
				"e.sport, e.league, e.event_date, e.participants, e.round_label, e.search_query, e.profile_id "+
				"FROM titles t INNER JOIN sports_events e ON e.title_id = t.id "+
				"WHERE t.id = ? AND t.media_type = 'event'",
			id,
		).Scan(
			&ev.ID, &ev.Title, &ev.Year, &mon,
			&ev.Sport, &ev.League, &ev.EventDate, &ev.Participants, &ev.RoundLabel,
			&ev.SearchQuery, &ev.ProfileID,
		); err != nil {
			return err
		}
		ev.Monitored = mon != 0
		prevLeague, prevDate, prevParticipants := ev.League, ev.EventDate, ev.Participants
		prevRound, prevQuery, prevProfile := ev.RoundLabel, ev.SearchQuery, ev.ProfileID
		if nextSport != nil {
			ev.Sport = *nextSport
		}
		if nextLeague != nil {
			ev.League = *nextLeague
		}
		if nextDate != nil {
			ev.EventDate = *nextDate
			ev.Year = nextYear
		}
		if nextParticipants != nil {
			ev.Participants = *nextParticipants
		}
		if nextRound != nil {
			ev.RoundLabel = *nextRound
		}
		if nextQuery != nil {
			ev.SearchQuery = *nextQuery
		}
		if nextProfile != nil {
			ev.ProfileID = *nextProfile
		}
		if in.Monitored != nil {
			ev.Monitored = *in.Monitored
		}

		ev.Title = formatDisplayTitle(ev.League, ev.Participants, ev.RoundLabel, ev.EventDate)
		monVal := 0
		if ev.Monitored {
			monVal = 1
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE titles SET title = ?, year = ?, monitored = ?, updated_at = ? WHERE id = ? AND media_type = 'event'",
			ev.Title, ev.Year, monVal, now, id,
		); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE sports_events SET sport = ?, league = ?, event_date = ?, participants = ?, round_label = ?, search_query = ?, profile_id = ? WHERE title_id = ?",
			ev.Sport, ev.League, ev.EventDate, ev.Participants, ev.RoundLabel, ev.SearchQuery, ev.ProfileID, id,
		); err != nil {
			return err
		}
		if ev.League != prevLeague || ev.EventDate != prevDate || ev.Participants != prevParticipants ||
			ev.RoundLabel != prevRound || ev.SearchQuery != prevQuery || ev.ProfileID != prevProfile {
			if _, err := tx.ExecContext(ctx, "DELETE FROM sports_event_candidates WHERE title_id = ?", id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return Event{}, err
	}
	return s.Get(ctx, id)
}

func (s *Service) Delete(ctx context.Context, id int64) error {
	return s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := db.CleanupWatchViewerForDeletedTitleTx(ctx, tx, id); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, "DELETE FROM titles WHERE id = ? AND media_type = 'event'", id)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return sql.ErrNoRows
		}
		return nil
	})
}

func (s *Service) listBlocklistedTitles(ctx context.Context) map[string]bool {
	blocked := map[string]bool{}
	rows, err := s.db.Main.QueryContext(ctx, "SELECT release_title FROM release_blocklist")
	if err != nil {
		return blocked
	}
	defer rows.Close()
	for rows.Next() {
		var rt string
		if rows.Scan(&rt) == nil {
			blocked[strings.ToLower(strings.TrimSpace(rt))] = true
		}
	}
	_ = rows.Err()
	return blocked
}

// checkRelevance verifies that a release matches the league token AND either the event date or round number.
func containsWord(paddedHaystack, needle string) bool {
	n := strings.TrimSpace(needle)
	if n == "" {
		return false
	}
	return strings.Contains(paddedHaystack, " "+n+" ")
}

func searchProtocol(raw string) string {
	if p, err := downloads.NormalizeProtocol(raw); err == nil {
		return p
	}
	return strings.ToLower(strings.TrimSpace(raw))
}

func checkRelevance(ev Event, releaseTitle string) string {
	norm := " " + strings.ToLower(sanitizeQuery(releaseTitle)) + " "
	aliasTokens := strings.Fields(strings.ToLower(LeagueAlias(ev.League)))
	leagueTokens := strings.Fields(strings.ToLower(sanitizeQuery(ev.League)))

	matchesAll := func(toks []string) bool {
		if len(toks) == 0 {
			return false
		}
		for _, tok := range toks {
			if !containsWord(norm, tok) {
				return false
			}
		}
		return true
	}
	if !matchesAll(aliasTokens) && !matchesAll(leagueTokens) {
		return fmt.Sprintf("missing league token (%s)", ev.League)
	}

	// Check date forms: YYYY MM DD or DD MM YYYY (since sanitizeQuery converts dots/hyphens to spaces)
	dp := strings.Split(ev.EventDate, "-")
	dateMatch := false
	if len(dp) == 3 {
		ymd := dp[0] + " " + dp[1] + " " + dp[2]
		dmy := dp[2] + " " + dp[1] + " " + dp[0]
		compact := dp[0] + dp[1] + dp[2]
		if containsWord(norm, ymd) || containsWord(norm, dmy) || containsWord(norm, compact) {
			dateMatch = true
		}
	}
	roundMatch := false
	if rc := strings.ToLower(sanitizeQuery(ev.RoundLabel)); rc != "" {
		if containsWord(norm, rc) {
			if !needsRoundYear(rc) || len(dp) != 3 || dp[0] == "" || containsWord(norm, dp[0]) {
				roundMatch = true
			}
		}
	}
	if !dateMatch && !roundMatch {
		return fmt.Sprintf("date/round mismatch (expected %s)", ev.EventDate)
	}
	if pt := participantTokens(ev.Participants); len(pt) > 0 {
		matched := false
		for _, tok := range pt {
			if containsWord(norm, tok) {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Sprintf("participant mismatch (%s)", ev.Participants)
		}
	}
	return ""
}

// needsRoundYear returns true for round labels that recur across seasons
// (e.g. "Round 5", "Week 12", "Final", "Monaco Grand Prix", "Indianapolis 500")
// so past-season releases are rejected, while waiving the year only when a
// 3-digit event number directly follows a numbered-event promotion name
// (e.g. "UFC 310", "Bellator 301").
func needsRoundYear(normRound string) bool {
	fields := strings.Fields(normRound)
	for i := 0; i+1 < len(fields); i++ {
		switch fields[i] {
		case "ufc", "bellator", "pfl", "one", "bkfc", "wwe", "aew", "rizin", "ksw", "invicta", "lfa", "pride":
			tok := fields[i+1]
			if len(tok) == 3 && tok[0] >= '1' && tok[0] <= '9' &&
				tok[1] >= '0' && tok[1] <= '9' &&
				tok[2] >= '0' && tok[2] <= '9' {
				return false
			}
		}
	}
	return true
}

func participantTokens(raw string) []string {
	stop := map[string]bool{
		"vs": true, "v": true, "at": true, "the": true, "and": true,
		"of": true, "fc": true, "sc": true, "gp": true, "grand": true, "prix": true,
	}
	var out []string
	for _, tok := range strings.Fields(strings.ToLower(sanitizeQuery(raw))) {
		if len(tok) < 2 || stop[tok] {
			continue
		}
		out = append(out, tok)
	}
	return out
}

// Search queries configured Torznab/Newznab indexers with Sports categories (5000,5060),
// applies relevance + blocklist + Decision Engine ranking, and caches server-side candidates.
func (s *Service) Search(ctx context.Context, id int64) (SearchOutcome, error) {
	ev, err := s.Get(ctx, id)
	if err != nil {
		return SearchOutcome{}, err
	}
	if s.indexers == nil {
		return SearchOutcome{}, errors.New("indexer service not configured")
	}

	sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	queries := BuildQueries(ev)
	var tried []string
	var rawResults []indexers.SearchResult
	var lastSearchErr error
	anySucceeded := false

	for _, q := range queries {
		tried = append(tried, q)
		res, _, err := s.indexers.SearchAllCats(sctx, q, []int{5000, 5060}, ev.ProfileID)
		if err != nil {
			lastSearchErr = err
			continue
		}
		anySucceeded = true
		if len(res) > 0 {
			hasRelevant := false
			for _, r := range res {
				if checkRelevance(ev, r.Title) == "" {
					hasRelevant = true
					break
				}
			}
			if hasRelevant {
				rawResults = res
				break
			}
			if len(rawResults) == 0 {
				rawResults = res
			}
		}
	}
	if !anySucceeded && lastSearchErr != nil {
		return SearchOutcome{}, lastSearchErr
	}

	blocked := s.listBlocklistedTitles(ctx)
	prof, err := decision.ResolveOrStrict(ctx, s.db, ev.ProfileID, decision.DefaultProfileID)
	if err != nil {
		return SearchOutcome{}, err
	}

	now := time.Now().UTC().Format(sportsTimeFormat)
	type pendingCand struct {
		indexerID      int64
		indexerName    string
		releaseTitle   string
		link           string
		protocol       string
		sizeGB         float64
		score          int
		rejectedReason string
	}
	var built []pendingCand
	acceptedCount := 0

	for _, r := range rawResults {
		var reason string
		var score int
		if s.downloads != nil {
			if perr := s.downloads.ProtocolAllowed(ctx, r.Protocol); perr != nil {
				reason = perr.Error()
			}
		}
		if reason != "" {
			// Protocol blocked by Workspace Mode (e.g. torrent release in Usenet Only mode)
		} else if blocked[strings.ToLower(strings.TrimSpace(r.Title))] {
			reason = "release is on blocklist"
		} else if downloads.IsMalwareFilename(r.Title) {
			reason = fmt.Sprintf("fake release: the name ends in a program file (%s), not a video", strings.ToLower(filepath.Ext(strings.TrimSpace(r.Title))))
		} else if relReason := checkRelevance(ev, r.Title); relReason != "" {
			reason = relReason
		} else if downloads.ValidateReleaseLink(searchProtocol(r.Protocol), strings.TrimSpace(r.Link)) != nil {
			reason = "the indexer gave no usable download link"
		} else if searchProtocol(r.Protocol) == "torrent" && r.SeedersKnown && r.Seeders <= 0 {
			reason = "dead torrent (0 seeders reported by tracker)"
		} else {
			verdicts := decision.Rank([]decision.CandidateInput{{Title: r.Title, SizeGB: r.SizeGB, Protocol: r.Protocol}}, prof)
			if len(verdicts) > 0 {
				score = verdicts[0].Score
				if !verdicts[0].Accepted {
					reason = verdicts[0].Summary
					if reason == "" {
						reason = "rejected by intent profile"
					}
				} else {
					acceptedCount++
				}
			}
		}
		built = append(built, pendingCand{
			indexerID:      r.IndexerID,
			indexerName:    r.IndexerName,
			releaseTitle:   r.Title,
			link:           r.Link,
			protocol:       r.Protocol,
			sizeGB:         r.SizeGB,
			score:          score,
			rejectedReason: reason,
		})
	}
	sort.SliceStable(built, func(i, j int) bool {
		iAcc := built[i].rejectedReason == ""
		jAcc := built[j].rejectedReason == ""
		if iAcc != jAcc {
			return iAcc
		}
		return built[i].score > built[j].score
	})

	newStatus := ev.Status
	if newStatus != "grabbed" && newStatus != "downloaded" && newStatus != "available" {
		if acceptedCount > 0 {
			newStatus = "found"
		} else {
			newStatus = "searching"
		}
	}

	saved := make([]Candidate, 0, len(built))
	staleCutoff := time.Now().UTC().Add(-candidateTTL).Format(sportsTimeFormat)
	err = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var curSport, curLeague, curDate, curPart, curRound, curQuery, curProfile string
		if err := tx.QueryRowContext(ctx,
			"SELECT sport, league, event_date, participants, round_label, search_query, profile_id FROM sports_events WHERE title_id = ?",
			id,
		).Scan(&curSport, &curLeague, &curDate, &curPart, &curRound, &curQuery, &curProfile); err != nil {
			return err
		}
		if curSport != ev.Sport || curLeague != ev.League || curDate != ev.EventDate ||
			curPart != ev.Participants || curRound != ev.RoundLabel || curQuery != ev.SearchQuery || curProfile != ev.ProfileID {
			return errors.New("sports event was modified while search was in progress; search again")
		}
		_, _ = tx.ExecContext(ctx, "DELETE FROM sports_event_candidates WHERE created_at < ?", staleCutoff)
		if _, err := tx.ExecContext(ctx, "DELETE FROM sports_event_candidates WHERE title_id = ?", id); err != nil {
			return err
		}
		for _, c := range built {
			var cid int64
			sealedLink := s.db.EncryptSecret("sports_event_candidates.link", c.link)
			if err := tx.QueryRowContext(ctx,
				"INSERT INTO sports_event_candidates (title_id, indexer_id, indexer_name, release_title, link, protocol, size_gb, score, rejected_reason, created_at) "+
					"VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id",
				id, c.indexerID, c.indexerName, c.releaseTitle, sealedLink, c.protocol, c.sizeGB, c.score, c.rejectedReason, now,
			).Scan(&cid); err != nil {
				return err
			}
			saved = append(saved, Candidate{
				ID:             cid,
				TitleID:        id,
				IndexerID:      c.indexerID,
				IndexerName:    c.indexerName,
				ReleaseTitle:   c.releaseTitle,
				Protocol:       c.protocol,
				SizeGB:         c.sizeGB,
				Score:          c.score,
				RejectedReason: c.rejectedReason,
				CreatedAt:      now,
			})
		}
		_, err := tx.ExecContext(ctx,
			"UPDATE sports_events SET status = CASE WHEN "+StatusSQL("sports_events")+" IN ('grabbed', 'downloaded', 'available') THEN status ELSE ? END, last_searched_at = ? WHERE title_id = ?",
			newStatus, now, id,
		)
		return err
	})
	if err != nil {
		return SearchOutcome{}, err
	}
	return SearchOutcome{
		QueriesTried: tried,
		Candidates:   saved,
		Status:       newStatus,
	}, nil
}

func (s *Service) listFreshCandidates(ctx context.Context, titleID int64) ([]Candidate, error) {
	cutoff := time.Now().UTC().Add(-candidateTTL).Format(sportsTimeFormat)
	rows, err := s.db.Main.QueryContext(ctx,
		"SELECT id, title_id, indexer_id, indexer_name, release_title, protocol, size_gb, score, rejected_reason, created_at "+
			"FROM sports_event_candidates WHERE title_id = ? AND created_at >= ? "+
			"ORDER BY CASE WHEN rejected_reason = '' THEN 0 ELSE 1 END ASC, score DESC, id ASC",
		titleID, cutoff,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Candidate{}
	for rows.Next() {
		var c Candidate
		if err := rows.Scan(&c.ID, &c.TitleID, &c.IndexerID, &c.IndexerName, &c.ReleaseTitle, &c.Protocol, &c.SizeGB, &c.Score, &c.RejectedReason, &c.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

const (
	candidateTTL     = 30 * time.Minute
	sportsTimeFormat = "2006-01-02T15:04:05.000000000Z"
)

var (
	ErrCandidateStale       = errors.New("candidate expired; search again")
	ErrCandidateBlocklisted = errors.New("release is on blocklist and cannot be grabbed")
)

// GrabCandidate looks up a cached candidate strictly on the server (never trusts client URLs),
// enforces 30m freshness, blocklist re-check, protocol normalization, VPN Kill-Switch, and live client push,
// and marks the event grabbed (unless hygiene-blocked).
func (s *Service) GrabCandidate(ctx context.Context, titleID, candidateID int64) (downloads.DownloadItem, downloads.Dispatch, error) {
	if s.downloads == nil {
		return downloads.DownloadItem{}, downloads.Dispatch{}, errors.New("downloads service not configured")
	}
	var indexerID int64
	var releaseTitle, link, protocol, rejected, createdAt string
	var sizeGB float64
	err := s.db.Main.QueryRowContext(ctx,
		"SELECT indexer_id, release_title, link, protocol, size_gb, rejected_reason, created_at FROM sports_event_candidates WHERE id = ? AND title_id = ?",
		candidateID, titleID,
	).Scan(&indexerID, &releaseTitle, &link, &protocol, &sizeGB, &rejected, &createdAt)
	if err != nil {
		return downloads.DownloadItem{}, downloads.Dispatch{}, err
	}
	if link != "" {
		link = s.db.MustDecryptSecret("sports_event_candidates.link", link)
		if link == "" {
			return downloads.DownloadItem{}, downloads.Dispatch{}, ErrCandidateStale
		}
	}
	if parsedAt, perr := time.Parse(time.RFC3339Nano, createdAt); perr != nil || time.Since(parsedAt) > candidateTTL {
		return downloads.DownloadItem{}, downloads.Dispatch{}, ErrCandidateStale
	}
	if rejected != "" {
		return downloads.DownloadItem{}, downloads.Dispatch{}, fmt.Errorf("candidate was rejected: %s", rejected)
	}
	if bl, berr := s.downloads.IsReleaseBlocklisted(ctx, releaseTitle); berr != nil {
		return downloads.DownloadItem{}, downloads.Dispatch{}, berr
	} else if bl {
		return downloads.DownloadItem{}, downloads.Dispatch{}, ErrCandidateBlocklisted
	}

	proto, perr := downloads.NormalizeProtocol(protocol)
	if perr != nil {
		return downloads.DownloadItem{}, downloads.Dispatch{}, perr
	}
	var sizeBytes int64
	if sizeGB > 0 {
		sizeBytes = int64(sizeGB * (1 << 30))
	}
	tid := titleID
	dl, disp, err := s.downloads.Grab(downloads.WithGrabSource(ctx, "sports"), downloads.GrabInput{
		Target:       downloads.DownloadTarget{TitleID: &tid},
		IndexerID:    indexerID,
		ReleaseTitle: releaseTitle,
		Link:         link,
		Protocol:     proto,
		SizeBytes:    sizeBytes,
	})
	if err != nil {
		return downloads.DownloadItem{}, downloads.Dispatch{}, err
	}
	if dl.State != "blocked" {
		_ = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, "UPDATE sports_events SET status = 'grabbed' WHERE title_id = ? AND status NOT IN ('available', 'downloaded')", titleID)
			return err
		})
	}
	return dl, disp, nil
}
