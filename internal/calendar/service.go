package calendar

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/sports"
	"github.com/vibarr/vibarr/internal/tv"
)

const (
	MaxSpanDays = 93   // inclusive day span cap
	MaxItems    = 2000 // hard cap per response; Range.Truncated=true when exceeded
)

var (
	ErrBadRange = errors.New("invalid calendar date range")
	ErrBadKind  = errors.New("kind must be all, episode, or event")
)

type Kind string

const (
	KindAll     Kind = ""
	KindEpisode Kind = "episode"
	KindEvent   Kind = "event"
)

func ParseKind(raw string) (Kind, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "all":
		return KindAll, nil
	case "episode":
		return KindEpisode, nil
	case "event":
		return KindEvent, nil
	default:
		return "", ErrBadKind
	}
}

type Item struct {
	Kind      string `json:"kind"` // "episode" | "event"
	Date      string `json:"date"` // YYYY-MM-DD (air_date or event_date)
	TitleID   int64  `json:"title_id"`
	Title     string `json:"title"`
	Status    string `json:"status"`
	Monitored bool   `json:"monitored"`
	// episode fields
	SeriesID       int64  `json:"series_id,omitempty"`
	EpisodeID      int64  `json:"episode_id,omitempty"`
	SeasonNumber   int    `json:"season_number,omitempty"`
	EpisodeNumber  int    `json:"episode_number,omitempty"`
	EpisodeName    string `json:"episode_name,omitempty"`
	AirDate        string `json:"air_date,omitempty"`
	AirDateGuarded bool   `json:"air_date_guarded"`
	// event fields
	Sport        string `json:"sport,omitempty"`
	League       string `json:"league,omitempty"`
	EventDate    string `json:"event_date,omitempty"`
	Participants string `json:"participants,omitempty"`
	RoundLabel   string `json:"round_label,omitempty"`
}

type Range struct {
	Start        string `json:"start"`
	End          string `json:"end"`
	Today        string `json:"today"`
	AirDateGuard bool   `json:"air_date_guard"`
	UndatedCount int    `json:"undated_count"`
	Truncated    bool   `json:"truncated"`
	Items        []Item `json:"items"`
}

type Service struct {
	db  *db.Manager
	now func() time.Time
}

func NewService(dbm *db.Manager) *Service {
	return &Service{db: dbm, now: time.Now}
}

func (s *Service) SetClock(fn func() time.Time) {
	if fn == nil {
		s.now = time.Now
		return
	}
	s.now = fn
}

func (s *Service) Now() time.Time {
	fn := s.now
	if fn == nil {
		fn = time.Now
	}
	return fn()
}

// ParseRange validates start and end query params.
// If both are empty, defaults to first-of-month(now)-7d .. first-of-month(now)+37d (45 days, covers any 6-week grid).
// Rejects single-bound queries, invalid calendar dates, years outside 1900..2199, start > end, or spans > 93 days inclusive.
func ParseRange(startQ, endQ string, now time.Time) (string, string, error) {
	sq := strings.TrimSpace(startQ)
	eq := strings.TrimSpace(endQ)
	if sq == "" && eq == "" {
		nowUTC := now.UTC()
		first := time.Date(nowUTC.Year(), nowUTC.Month(), 1, 0, 0, 0, 0, time.UTC)
		return first.AddDate(0, 0, -7).Format("2006-01-02"), first.AddDate(0, 0, 37).Format("2006-01-02"), nil
	}
	if sq == "" || eq == "" {
		return "", "", fmt.Errorf("%w: both start and end are required when specifying a range", ErrBadRange)
	}
	if !tv.ValidAirDate(sq) || !tv.ValidAirDate(eq) {
		return "", "", fmt.Errorf("%w: start and end must be valid YYYY-MM-DD dates", ErrBadRange)
	}
	st, err := time.Parse("2006-01-02", sq)
	if err != nil {
		return "", "", fmt.Errorf("%w: invalid start date", ErrBadRange)
	}
	en, err := time.Parse("2006-01-02", eq)
	if err != nil {
		return "", "", fmt.Errorf("%w: invalid end date", ErrBadRange)
	}
	if st.Year() < 1900 || st.Year() > 2199 || en.Year() < 1900 || en.Year() > 2199 {
		return "", "", fmt.Errorf("%w: year must be between 1900 and 2199", ErrBadRange)
	}
	if st.After(en) {
		return "", "", fmt.Errorf("%w: start must be on or before end", ErrBadRange)
	}
	days := int(en.Sub(st)/(24*time.Hour)) + 1
	if days > MaxSpanDays {
		return "", "", fmt.Errorf("%w: span of %d days exceeds maximum %d days", ErrBadRange, days, MaxSpanDays)
	}
	return sq, eq, nil
}

// Range queries scheduled TV episodes and sports events in [start, end] inclusive.
// allowed == nil means all titles are visible (owner/member); allowed != nil restricts to allowed[title_id] (Kids fail-closed).
func (s *Service) Range(ctx context.Context, start, end string, kind Kind, allowed map[int64]bool) (Range, error) {
	today := s.Now().UTC().Format("2006-01-02")
	guard := s.db.GeneralBool(ctx, "air_date_guard", true)
	out := Range{
		Start:        start,
		End:          end,
		Today:        today,
		AirDateGuard: guard,
		Items:        []Item{},
	}

	// Fail-closed shortcut when a non-nil allowlist is empty (e.g. Kids profile with 0 allowlisted titles).
	if allowed != nil && len(allowed) == 0 {
		return out, nil
	}

	items := make([]Item, 0, 32)
	truncated := false

	// 1. TV Episodes
	if kind == KindAll || kind == KindEpisode {
		rows, err := s.db.ReadMain().QueryContext(ctx, `
			SELECT e.id, e.title_id, t.title, (t.monitored = 1 AND e.monitored = 1), e.season_number, e.episode_number, e.name, e.air_date, e.status
			FROM episodes e
			INNER JOIN titles t ON t.id = e.title_id
			WHERE t.media_type = 'tv' AND e.air_date >= ? AND e.air_date <= ? AND length(e.air_date) = 10
			ORDER BY e.air_date ASC, t.title COLLATE NOCASE ASC, e.season_number ASC, e.episode_number ASC`, start, end)
		if err != nil {
			return Range{}, err
		}
		epAccepted := 0
		for rows.Next() {
			var it Item
			var mon int
			if err := rows.Scan(&it.EpisodeID, &it.TitleID, &it.Title, &mon, &it.SeasonNumber, &it.EpisodeNumber, &it.EpisodeName, &it.AirDate, &it.Status); err != nil {
				_ = rows.Close()
				return Range{}, err
			}
			if !tv.ValidAirDate(it.AirDate) || it.AirDate == "" {
				continue
			}
			if allowed != nil && !allowed[it.TitleID] {
				continue
			}
			it.Kind = "episode"
			it.Date = it.AirDate
			it.SeriesID = it.TitleID
			it.Monitored = mon != 0
			it.AirDateGuarded = guard && tv.IsUnaired(it.AirDate, today)
			items = append(items, it)
			epAccepted++
			if epAccepted > MaxItems {
				break
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return Range{}, err
		}
		_ = rows.Close()
	}

	// 2. Sports Events
	if kind == KindAll || kind == KindEvent {
		rows, err := s.db.ReadMain().QueryContext(ctx, `
			SELECT se.title_id, t.title, t.monitored, se.sport, se.league, se.event_date, se.participants, se.round_label, `+sports.StatusSQL("se")+`
			FROM sports_events se
			INNER JOIN titles t ON t.id = se.title_id
			WHERE t.media_type = 'event' AND se.event_date >= ? AND se.event_date <= ? AND length(se.event_date) = 10
			ORDER BY se.event_date ASC, t.title COLLATE NOCASE ASC`, start, end)
		if err != nil {
			return Range{}, err
		}
		evAccepted := 0
		for rows.Next() {
			var it Item
			var mon int
			if err := rows.Scan(&it.TitleID, &it.Title, &mon, &it.Sport, &it.League, &it.EventDate, &it.Participants, &it.RoundLabel, &it.Status); err != nil {
				_ = rows.Close()
				return Range{}, err
			}
			if !tv.ValidAirDate(it.EventDate) || it.EventDate == "" {
				continue
			}
			if allowed != nil && !allowed[it.TitleID] {
				continue
			}
			it.Kind = "event"
			it.Date = it.EventDate
			it.Monitored = mon != 0
			items = append(items, it)
			evAccepted++
			if evAccepted > MaxItems {
				break
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return Range{}, err
		}
		_ = rows.Close()
	}

	// 3. Undated TV episodes count (only when episodes are in scope; RBAC-filtered per visible title_id)
	if kind == KindAll || kind == KindEpisode {
		uRows, err := s.db.ReadMain().QueryContext(ctx, `
			SELECT e.title_id, COUNT(*)
			FROM episodes e
			INNER JOIN titles t ON t.id = e.title_id
			WHERE t.media_type = 'tv' AND e.air_date = ''
			GROUP BY e.title_id`)
		if err != nil {
			return Range{}, err
		}
		for uRows.Next() {
			var tid int64
			var cnt int
			if err := uRows.Scan(&tid, &cnt); err != nil {
				_ = uRows.Close()
				return Range{}, err
			}
			if allowed != nil && !allowed[tid] {
				continue
			}
			out.UndatedCount += cnt
		}
		if err := uRows.Err(); err != nil {
			_ = uRows.Close()
			return Range{}, err
		}
		_ = uRows.Close()
	}

	// Sort deterministically: (Date, Kind, Title case-insensitive, Season, Episode, TitleID)
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Date != items[j].Date {
			return items[i].Date < items[j].Date
		}
		if items[i].Kind != items[j].Kind {
			return items[i].Kind < items[j].Kind
		}
		ti := strings.ToLower(items[i].Title)
		tj := strings.ToLower(items[j].Title)
		if ti != tj {
			return ti < tj
		}
		if items[i].SeasonNumber != items[j].SeasonNumber {
			return items[i].SeasonNumber < items[j].SeasonNumber
		}
		if items[i].EpisodeNumber != items[j].EpisodeNumber {
			return items[i].EpisodeNumber < items[j].EpisodeNumber
		}
		return items[i].TitleID < items[j].TitleID
	})

	if len(items) > MaxItems {
		items = items[:MaxItems]
		truncated = true
	}
	out.Items = items
	out.Truncated = truncated
	return out, nil
}
