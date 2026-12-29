package scanner

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/vibarr/vibarr/internal/metadata"
)

type Matcher interface {
	Match(ctx context.Context, p Parsed) ([]Match, error)
}

type NopMatcher struct{}

func (NopMatcher) Match(_ context.Context, _ Parsed) ([]Match, error) { return nil, nil }

type TMDBMatcher struct {
	Client *metadata.Client
}

func (m TMDBMatcher) Match(ctx context.Context, p Parsed) ([]Match, error) {
	if m.Client == nil {
		return nil, nil
	}
	mtype := "movie"
	if p.Kind == KindEpisode {
		mtype = "tv"
	}

	var hits []metadata.MovieSearchHit
	var err error
	if p.TMDBID > 0 {
		h, lerr := m.Client.LookupByID(ctx, mtype, p.TMDBID)
		if lerr != nil {
			return nil, lerr
		}
		if h != nil {
			hits = []metadata.MovieSearchHit{*h}
		}
	} else if p.Title != "" {
		searchTitles := append([]string{p.Title}, p.AltTitles...)
		for _, qTitle := range searchTitles {
			if strings.TrimSpace(qTitle) == "" {
				continue
			}
			if mtype == "tv" {
				hits, err = m.Client.SearchTV(ctx, qTitle, p.Year)
				if err == nil && len(hits) == 0 && p.Year > 0 {
					// Year-like number may be part of the title (e.g. "Space 1999").
					hits, err = m.Client.SearchTV(ctx, qTitle+" "+strconv.Itoa(p.Year), 0)
					if errors.Is(err, metadata.ErrSearchTooLong) {
						err = nil
					}
				}
				if err == nil && len(hits) == 0 && p.Year > 0 {
					hits, err = m.Client.SearchTV(ctx, qTitle, 0)
				}
			} else {
				hits, err = m.Client.SearchMovieYear(ctx, qTitle, p.Year)
				if err == nil && len(hits) == 0 && p.Year > 0 {
					// Year-like number may be part of the movie title (e.g. "Wonder Woman 1984").
					hits, err = m.Client.SearchMovieYear(ctx, qTitle+" "+strconv.Itoa(p.Year), 0)
					if errors.Is(err, metadata.ErrSearchTooLong) {
						err = nil
					}
				}
				if err == nil && len(hits) == 0 && p.Year > 0 {
					hits, err = m.Client.SearchMovieYear(ctx, qTitle, 0)
				}
			}
			if errors.Is(err, metadata.ErrSearchTooLong) {
				err = nil
				continue
			}
			if err != nil {
				return nil, err
			}
			if len(hits) > 0 {
				break
			}
		}
	}

	out := make([]Match, 0, len(hits))
	for _, h := range hits {
		score := scoreMatch(p, h)
		out = append(out, Match{
			TMDBID:    h.TMDBID,
			MediaType: h.MediaType,
			Title:     h.Title,
			Year:      h.Year,
			Rating:    h.Rating,
			Overview:  h.Overview,
			PosterURL: h.PosterURL,
			Score:     score,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Score > out[j].Score })
	if len(out) > 5 {
		out = out[:5]
	}
	return out, nil
}

// MatchCandidates enriches scanned candidates with deduplicated, budgeted TMDB matches.
// Returns tmdbStatus ("ok" | "partial" | "offline").
func MatchCandidates(ctx context.Context, cands []Candidate, matcher Matcher, offline bool) string {
	if offline || matcher == nil {
		return "offline"
	}
	mctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	type queryKey struct {
		kind   Kind
		title  string
		year   int
		tmdbID int64
	}
	cache := map[queryKey][]Match{}
	queriesUsed := 0
	const maxQueries = 150
	status := "ok"

	for i := range cands {
		if cands[i].AlreadyImported {
			continue // needs no lookup and must not use up the ones new files need
		}
		p := cands[i].Parsed
		if p.Kind == KindUnknown || (p.Title == "" && p.TMDBID == 0) {
			continue
		}
		qk := queryKey{kind: p.Kind, title: strings.ToLower(p.Title), year: p.Year, tmdbID: p.TMDBID}
		matches, ok := cache[qk]
		if !ok {
			if mctx.Err() != nil || queriesUsed >= maxQueries {
				status = "partial"
				cands[i].Reason = "match budget reached"
				continue
			}
			queriesUsed++
			res, err := matcher.Match(mctx, p)
			if err != nil {
				if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || mctx.Err() != nil {
					status = "partial"
					cands[i].Reason = "match budget reached"
					continue
				}
				if errors.Is(err, metadata.ErrTMDBNotFound) || errors.Is(err, metadata.ErrSearchTooLong) {
					cache[qk] = nil
					continue
				}
				// Degrade gracefully to offline filename-only mode on first TMDB network/auth failure
				status = "offline"
				cands[i].Reason = "tmdb unreachable"
				return status
			}
			matches = res
			cache[qk] = matches
		}
		if len(matches) > 0 {
			top := matches[0]
			cands[i].Confidence = top.Score
			cands[i].Alternatives = matches
			if top.Score >= 60 {
				cands[i].Match = &top
			}
		}
	}
	return status
}

func scoreMatch(p Parsed, h metadata.MovieSearchHit) int {
	if p.TMDBID > 0 && p.TMDBID == h.TMDBID {
		return 100
	}
	sim := diceSimilarity(p.Title, h.Title)
	matchedYearInTitle := false
	if p.Year > 0 {
		combined := p.Title + " " + strconv.Itoa(p.Year)
		if combSim := diceSimilarity(combined, h.Title); combSim > sim && combSim >= 0.90 {
			sim = combSim
			matchedYearInTitle = true
		}
	}
	for _, alt := range p.AltTitles {
		if altSim := diceSimilarity(alt, h.Title); altSim > sim {
			sim = altSim
			matchedYearInTitle = false
		}
	}
	score := int(math.Round(sim * 70.0))
	if matchedYearInTitle {
		if sim >= 0.98 {
			score += 18
		}
	} else if p.Year > 0 && h.Year > 0 {
		diff := p.Year - h.Year
		if diff < 0 {
			diff = -diff
		}
		if diff == 0 {
			score += 25
		} else if diff == 1 {
			score += 15
		}
	} else if p.Year == 0 {
		// No year in filename: give modest partial credit if title is an exact normalized match
		if sim >= 0.98 {
			score += 18
		}
	}
	if h.Rating >= 6.5 {
		score += 5
	} else if h.Rating >= 5.0 {
		score += 3
	}
	if score > 100 {
		score = 100
	}
	return score
}

func diceSimilarity(a, b string) float64 {
	ra := normForDice(a)
	rb := normForDice(b)
	if len(ra) == 0 || len(rb) == 0 {
		return 0
	}
	if string(ra) == string(rb) {
		return 1.0
	}
	if len(ra) < 2 || len(rb) < 2 {
		return 0
	}
	type bigram [2]rune
	ba := make(map[bigram]int, len(ra)-1)
	for i := 0; i < len(ra)-1; i++ {
		ba[bigram{ra[i], ra[i+1]}]++
	}
	inter := 0
	for i := 0; i < len(rb)-1; i++ {
		bg := bigram{rb[i], rb[i+1]}
		if ba[bg] > 0 {
			inter++
			ba[bg]--
		}
	}
	return float64(2*inter) / float64((len(ra)-1)+(len(rb)-1))
}

func normForDice(s string) []rune {
	out := make([]rune, 0, len(s))
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			out = append(out, r)
		}
	}
	return out
}

func FormatSeasonEpisode(season, ep int) string {
	return fmt.Sprintf("S%02dE%02d", season, ep)
}
