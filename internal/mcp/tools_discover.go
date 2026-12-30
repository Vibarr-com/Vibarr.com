package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/calendar"
	"github.com/vibarr/vibarr/internal/metadata"
)

// registerDiscoveryTools registers the TMDB search and upcoming calendar tools.
func (h *Handler) registerDiscoveryTools() {
	// 22. discover_search (read: look up TMDB movies & TV shows before requesting or adding)
	h.register(toolSpec{
		Name:       "discover_search",
		Desc:       "Search TMDB for movies and TV shows by title to get exact TMDB IDs, release years, ratings, and overviews before requesting or adding. Titles and overviews come from TMDB and are returned as untrusted text.",
		Scope:      auth.ScopeRead,
		ReadOnly:   true,
		Idempotent: true,
		OpenWorld:  true,
		Untrusted:  []string{"title", "because_title", "overview"},
		Limit:      &toolLimit{Burst: 10, PerMinute: 10},
		Schema: map[string]any{
			"type":     "object",
			"required": []string{"query"},
			"properties": map[string]any{
				"query": map[string]any{"type": "string", "minLength": 1, "maxLength": 200},
				"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 20},
			},
		},
		Run: func(ctx context.Context, u *auth.User, raw json.RawMessage) (any, error) {
			if h.deps.Metadata == nil {
				return nil, validationErr{"metadata discovery service unavailable"}
			}
			var in struct {
				Query string `json:"query"`
				Limit int    `json:"limit"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, validationErr{"invalid arguments"}
			}
			q := strings.TrimSpace(in.Query)
			if q == "" || len(q) > 200 {
				return nil, validationErr{"query must be 1..200 characters"}
			}
			// Kid profiles are allowlist-first (fail closed): nothing outside their list is looked up or returned.
			var kidAllowed map[string]bool
			if u != nil && u.Role == "kid" {
				if h.deps.Auth != nil {
					kidAllowed = h.deps.Auth.AllowedKeysForKid(ctx, u.ID)
				}
				if len(kidAllowed) == 0 {
					return map[string]any{"query": q, "count": 0, "items": []metadata.MovieSearchHit{}}, nil
				}
			}
			hits, err := h.deps.Metadata.SearchMulti(ctx, q)
			if err != nil {
				return nil, err
			}
			if kidAllowed != nil {
				kept := make([]metadata.MovieSearchHit, 0, len(hits))
				for _, it := range hits {
					if kidAllowed[fmt.Sprintf("%s:%d", it.MediaType, it.TMDBID)] {
						kept = append(kept, it)
					}
				}
				hits = kept
			}
			lim := in.Limit
			if lim <= 0 || lim > 20 {
				lim = 10
			}
			if len(hits) > lim {
				hits = hits[:lim]
			}
			return map[string]any{"query": q, "count": len(hits), "items": hits}, nil
		},
	})

	// 23. calendar_upcoming (read: upcoming TV episodes and sports events)
	h.register(toolSpec{
		Name:       "calendar_upcoming",
		Desc:       "List upcoming TV episodes and sports events airing over the next N days (default 7, max 60).",
		Scope:      auth.ScopeRead,
		ReadOnly:   true,
		Idempotent: true,
		Untrusted:  []string{"title", "episode_name", "sport", "league", "participants", "round_label"},
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"days": map[string]any{"type": "integer", "minimum": 1, "maximum": 60},
				"kind": map[string]any{"type": "string", "enum": []string{"all", "episode", "event"}},
			},
		},
		Run: func(ctx context.Context, u *auth.User, raw json.RawMessage) (any, error) {
			if h.deps.Calendar == nil {
				return nil, validationErr{"calendar service unavailable"}
			}
			var in struct {
				Days int    `json:"days"`
				Kind string `json:"kind"`
			}
			if len(raw) > 0 && strings.TrimSpace(string(raw)) != "" && strings.TrimSpace(string(raw)) != "null" {
				if err := json.Unmarshal(raw, &in); err != nil {
					return nil, validationErr{"invalid arguments"}
				}
			}
			days := in.Days
			if days <= 0 || days > 60 {
				days = 7
			}
			start := h.now()
			end := start.AddDate(0, 0, days-1)
			// h.visibleIDs fails closed for kids even when no VisibleTitleIDs hook is wired.
			allowed := h.visibleIDs(ctx, u)
			kind := calendar.KindAll
			switch strings.ToLower(strings.TrimSpace(in.Kind)) {
			case "episode":
				kind = calendar.KindEpisode
			case "event":
				kind = calendar.KindEvent
			}
			rng, err := h.deps.Calendar.Range(ctx, start.Format("2006-01-02"), end.Format("2006-01-02"), kind, allowed)
			if err != nil {
				return nil, err
			}
			return rng, nil
		},
	})
}
