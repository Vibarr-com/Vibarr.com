package requests

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/vibarr/vibarr/internal/db"
)

// RequestTarget scopes a TV request to the entire show ("title"), a specific season ("season"),
// or a single episode ("episode"). Empty targets preserve whole-title behavior.
type RequestTarget struct {
	Scope         string `json:"scope"`
	SeasonNumber  int    `json:"season_number,omitempty"`
	EpisodeNumber int    `json:"episode_number,omitempty"`
}

// NormalizeTargets validates, deduplicates, and canonically orders request targets.
func NormalizeTargets(mediaType string, in []RequestTarget) ([]RequestTarget, error) {
	if strings.ToLower(strings.TrimSpace(mediaType)) != "tv" || len(in) == 0 {
		return nil, nil
	}
	if len(in) > 100 {
		return nil, errors.New("at most 100 season/episode targets may be selected in one request")
	}
	seen := map[string]bool{}
	out := make([]RequestTarget, 0, len(in))
	for _, raw := range in {
		sc := strings.ToLower(strings.TrimSpace(raw.Scope))
		switch sc {
		case "", "title", "all":
			return nil, nil // whole-show scope supersedes narrower targets
		case "season":
			if raw.SeasonNumber <= 0 || raw.SeasonNumber > 200 {
				return nil, errors.New("season_number must be between 1 and 200")
			}
			k := fmt.Sprintf("s:%d", raw.SeasonNumber)
			if !seen[k] {
				seen[k] = true
				out = append(out, RequestTarget{Scope: "season", SeasonNumber: raw.SeasonNumber})
			}
		case "episode":
			if raw.SeasonNumber <= 0 || raw.SeasonNumber > 200 || raw.EpisodeNumber <= 0 || raw.EpisodeNumber > 2000 {
				return nil, errors.New("episode target requires valid season_number and episode_number")
			}
			k := fmt.Sprintf("e:%d:%d", raw.SeasonNumber, raw.EpisodeNumber)
			if !seen[k] {
				seen[k] = true
				out = append(out, RequestTarget{Scope: "episode", SeasonNumber: raw.SeasonNumber, EpisodeNumber: raw.EpisodeNumber})
			}
		default:
			return nil, fmt.Errorf("invalid target scope %q (must be title, season, or episode)", raw.Scope)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].SeasonNumber != out[j].SeasonNumber {
			return out[i].SeasonNumber < out[j].SeasonNumber
		}
		if out[i].Scope != out[j].Scope {
			return out[i].Scope < out[j].Scope
		}
		return out[i].EpisodeNumber < out[j].EpisodeNumber
	})
	return out, nil
}

// ValidateTargetsAgainstOptions enforces owner-configured TV request scope rules for non-owner users.
func ValidateTargetsAgainstOptions(opts Options, isOwner bool, mediaType string, targets []RequestTarget) error {
	if isOwner || strings.ToLower(strings.TrimSpace(mediaType)) != "tv" {
		return nil
	}
	if len(targets) == 0 {
		if !opts.AllowTVAllSeasons {
			return errors.New("requesting an entire TV series is disabled by the server owner; pick specific seasons or episodes instead")
		}
		return nil
	}
	for _, tgt := range targets {
		switch tgt.Scope {
		case "title":
			if !opts.AllowTVAllSeasons {
				return errors.New("requesting an entire TV series is disabled by the server owner")
			}
		case "season":
			if !opts.AllowTVSeasons {
				return errors.New("requesting individual seasons is disabled by the server owner")
			}
		case "episode":
			if !opts.AllowTVEpisodes {
				return errors.New("requesting single episodes is disabled by the server owner")
			}
		}
	}
	return nil
}

// TargetsOverlap reports whether two request scopes for the same TV show collide.
func TargetsOverlap(a, b []RequestTarget) bool {
	if len(a) == 0 || len(b) == 0 {
		return true
	}
	for _, x := range a {
		if x.Scope == "" || x.Scope == "title" {
			return true
		}
		for _, y := range b {
			if y.Scope == "" || y.Scope == "title" {
				return true
			}
			if x.SeasonNumber != y.SeasonNumber {
				continue
			}
			if x.Scope == "season" || y.Scope == "season" {
				return true
			}
			if x.EpisodeNumber == y.EpisodeNumber {
				return true
			}
		}
	}
	return false
}

// IsEpisodeOnlyScope reports whether all targets are individual episode selections (no full season or full show).
func IsEpisodeOnlyScope(targets []RequestTarget) bool {
	if len(targets) == 0 {
		return false
	}
	for _, t := range targets {
		if t.Scope != "episode" {
			return false
		}
	}
	return true
}

func loadTargetsForIDs(ctx context.Context, q interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}, ids []int64) (map[int64][]RequestTarget, error) {
	out := map[int64][]RequestTarget{}
	if len(ids) == 0 {
		return out, nil
	}
	placeholders := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		placeholders[i] = "?"
		args[i] = id
	}
	rows, err := q.QueryContext(ctx,
		"SELECT request_id, scope, season_number, episode_number FROM request_targets WHERE request_id IN ("+strings.Join(placeholders, ",")+") ORDER BY season_number ASC, episode_number ASC, id ASC",
		args...,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var rid int64
		var t RequestTarget
		if err := rows.Scan(&rid, &t.Scope, &t.SeasonNumber, &t.EpisodeNumber); err != nil {
			return nil, err
		}
		out[rid] = append(out[rid], t)
	}
	return out, rows.Err()
}

// ApplyTVTargetMonitoring adjusts episode monitored flags for a TV series so granular season/episode
// requests hunt and track ONLY the requested scope without grabbing unrequested seasons.
func ApplyTVTargetMonitoring(ctx context.Context, dbm *db.Manager, seriesID int64, targets []RequestTarget, newlyAdded bool) error {
	if seriesID <= 0 || len(targets) == 0 {
		return nil
	}
	for _, t := range targets {
		if t.Scope == "" || t.Scope == "title" {
			return nil
		}
	}
	return dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if newlyAdded {
			if _, err := tx.ExecContext(ctx, "UPDATE episodes SET monitored = 0 WHERE title_id = ?", seriesID); err != nil {
				return err
			}
		}
		for _, t := range targets {
			switch t.Scope {
			case "season":
				if _, err := tx.ExecContext(ctx, "UPDATE episodes SET monitored = 1 WHERE title_id = ? AND season_number = ?", seriesID, t.SeasonNumber); err != nil {
					return err
				}
			case "episode":
				if _, err := tx.ExecContext(ctx, "UPDATE episodes SET monitored = 1 WHERE title_id = ? AND season_number = ? AND episode_number = ?", seriesID, t.SeasonNumber, t.EpisodeNumber); err != nil {
					return err
				}
			}
		}
		return nil
	})
}
