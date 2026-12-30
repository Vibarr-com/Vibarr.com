package mcp

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/decision"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/requests"
	"github.com/vibarr/vibarr/internal/sports"
	"github.com/vibarr/vibarr/internal/tv"
)

// registerLibraryReadTools registers library, continue-watching, sports and creator listing tools.
func (h *Handler) registerLibraryReadTools() {
	emptySchema := emptyObjectSchema()

	// 2. library_list (alias vibarr_list_movies)
	h.register(toolSpec{
		Name:    "library_list",
		Aliases: []string{"vibarr_list_movies"},
		Desc:    "List movies and/or TV series in Vibarr with their quality slots (respects kid allowlist).",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"media_type": map[string]any{"type": "string", "enum": []string{"all", "movie", "tv"}},
				"limit":      map[string]any{"type": "integer", "minimum": 1, "maximum": 200},
				"offset":     map[string]any{"type": "integer", "minimum": 0},
			},
		},
		Scope:      auth.ScopeRead,
		ReadOnly:   true,
		Idempotent: true,
		Untrusted:  []string{"title", "overview", "name", "label", "edition", "file_path"},
		Run: func(ctx context.Context, u *auth.User, raw json.RawMessage) (any, error) {
			var in struct {
				MediaType string `json:"media_type"`
				Limit     int    `json:"limit"`
				Offset    int    `json:"offset"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, validationErr{"invalid arguments"}
			}
			if in.Limit <= 0 || in.Limit > 200 {
				in.Limit = 50
			}
			if in.Offset < 0 {
				in.Offset = 0
			}
			mt := strings.ToLower(strings.TrimSpace(in.MediaType))
			if mt == "" {
				mt = "all"
			}
			allowed := h.visibleIDs(ctx, u)
			resp := map[string]any{}
			if (mt == "all" || mt == "movie") && h.deps.Movies != nil {
				list, err := h.deps.Movies.ListMovies(ctx)
				if err != nil {
					return nil, err
				}
				if allowed != nil {
					f := []movies.Movie{}
					for _, m := range list {
						if allowed[m.ID] {
							f = append(f, m)
						}
					}
					list = f
				}
				resp["total_movies"] = len(list)
				if in.Offset < len(list) {
					end := in.Offset + in.Limit
					if end > len(list) {
						end = len(list)
					}
					list = list[in.Offset:end]
				} else {
					list = []movies.Movie{}
				}
				if !hasOwnerPrivilege(u) {
					for i := range list {
						if len(list[i].Slots) > 0 {
							slots := append([]movies.Slot(nil), list[i].Slots...)
							for j := range slots {
								slots[j].FilePath = ""
								slots[j].RootID = ""
							}
							list[i].Slots = slots
						}
					}
				}
				resp["movies"] = list
			}
			if (mt == "all" || mt == "tv") && h.deps.TV != nil {
				list, err := h.deps.TV.ListSeriesSummary(ctx)
				if err != nil {
					return nil, err
				}
				if allowed != nil {
					f := []tv.Series{}
					for _, s := range list {
						if allowed[s.ID] {
							f = append(f, s)
						}
					}
					list = f
				}
				resp["total_tv"] = len(list)
				if in.Offset < len(list) {
					end := in.Offset + in.Limit
					if end > len(list) {
						end = len(list)
					}
					list = list[in.Offset:end]
				} else {
					list = []tv.Series{}
				}
				if !hasOwnerPrivilege(u) {
					for i := range list {
						if len(list[i].Episodes) > 0 {
							eps := append([]tv.Episode(nil), list[i].Episodes...)
							for k := range eps {
								eps[k].FilePath = ""
								eps[k].RootID = ""
							}
							list[i].Episodes = eps
						}
					}
				}
				resp["tv"] = list
			}
			return resp, nil
		},
	})

	// 3. library_search
	h.register(toolSpec{
		Name: "library_search",
		Desc: "Search the local Vibarr library by title substring (no external network requests; respects kid allowlist).",
		Schema: map[string]any{
			"type":     "object",
			"required": []string{"query"},
			"properties": map[string]any{
				"query": map[string]any{"type": "string", "minLength": 1, "maxLength": 200},
				"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 100},
			},
		},
		Scope:      auth.ScopeRead,
		ReadOnly:   true,
		Idempotent: true,
		Untrusted:  []string{"title"},
		Run: func(ctx context.Context, u *auth.User, raw json.RawMessage) (any, error) {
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
			if in.Limit <= 0 || in.Limit > 100 {
				in.Limit = 25
			}
			if h.deps.DB == nil {
				return map[string]any{"items": []any{}}, nil
			}
			allowed := h.visibleIDs(ctx, u)
			// Escape LIKE wildcards (\, %, _) so literal '%' or '_' in titles (e.g. "100%", "Mr_Robot") match literally.
			escapedQ := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q)
			var (
				rows *sql.Rows
				err  error
			)
			if allowed != nil {
				if len(allowed) == 0 {
					return map[string]any{"items": []any{}}, nil
				}
				// Apply kid allowlist directly in SQL with an explicit LIMIT so large libraries are never full-scanned.
				placeholders := make([]string, 0, len(allowed))
				args := make([]any, 0, len(allowed)+2)
				args = append(args, "%"+escapedQ+"%")
				for id := range allowed {
					placeholders = append(placeholders, "?")
					args = append(args, id)
				}
				args = append(args, in.Limit)
				rows, err = h.deps.DB.Main.QueryContext(
					ctx,
					`SELECT id, media_type, COALESCE(tmdb_id, 0), title, year, monitored FROM titles WHERE LOWER(title) LIKE LOWER(?) ESCAPE '\' AND id IN (`+strings.Join(placeholders, ",")+`) ORDER BY title ASC LIMIT ?`,
					args...,
				)
			} else {
				rows, err = h.deps.DB.Main.QueryContext(
					ctx,
					`SELECT id, media_type, COALESCE(tmdb_id, 0), title, year, monitored FROM titles WHERE LOWER(title) LIKE LOWER(?) ESCAPE '\' ORDER BY title ASC LIMIT ?`,
					"%"+escapedQ+"%", in.Limit,
				)
			}
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			type hit struct {
				ID        int64  `json:"id"`
				MediaType string `json:"media_type"`
				TMDBID    int64  `json:"tmdb_id"`
				Title     string `json:"title"`
				Year      int    `json:"year"`
				Monitored bool   `json:"monitored"`
			}
			hits := []hit{}
			for rows.Next() {
				var it hit
				var mon int
				if err := rows.Scan(&it.ID, &it.MediaType, &it.TMDBID, &it.Title, &it.Year, &mon); err == nil {
					if allowed != nil && !allowed[it.ID] {
						continue
					}
					it.Monitored = mon != 0
					hits = append(hits, it)
					if len(hits) >= in.Limit {
						break
					}
				}
			}
			if err := rows.Err(); err != nil {
				return nil, err
			}
			return map[string]any{"items": hits}, nil
		},
	})

	// 4. library_continue_watching
	h.register(toolSpec{
		Name:       "library_continue_watching",
		Desc:       "List the signed-in user's in-progress Continue Watching items.",
		Schema:     emptySchema,
		Scope:      auth.ScopeRead,
		ReadOnly:   true,
		Idempotent: true,
		Untrusted:  []string{"title", "name", "file_name", "rel_path"},
		Run: func(ctx context.Context, u *auth.User, _ json.RawMessage) (any, error) {
			if h.deps.ContinueWatching == nil {
				return map[string]any{"items": []any{}}, nil
			}
			items, err := h.deps.ContinueWatching(ctx, u)
			if err != nil {
				return nil, err
			}
			return map[string]any{"items": items}, nil
		},
	})

	// 5. sports_events_list
	h.register(toolSpec{
		Name:       "sports_events_list",
		Desc:       "List tracked Sports & Live Events (respects kid allowlist).",
		Schema:     emptySchema,
		Scope:      auth.ScopeRead,
		ReadOnly:   true,
		Idempotent: true,
		Untrusted:  []string{"title", "sport", "league", "participants", "round_label", "search_query", "generated_queries", "release_title", "indexer_name"},
		Run: func(ctx context.Context, u *auth.User, _ json.RawMessage) (any, error) {
			if h.deps.Sports == nil {
				return map[string]any{"events": []any{}}, nil
			}
			list, err := h.deps.Sports.List(ctx, h.visibleIDs(ctx, u))
			if err != nil {
				return nil, err
			}
			return map[string]any{"events": list}, nil
		},
	})

	// 6. creator_channels_list
	h.register(toolSpec{
		Name:       "creator_channels_list",
		Desc:       "List tracked Creator / YouTube Channels and archive counts (respects kid allowlist).",
		Schema:     emptySchema,
		Scope:      auth.ScopeRead,
		ReadOnly:   true,
		Idempotent: true,
		Untrusted:  []string{"title", "channel_key", "channel_url", "folder_slug", "name", "file_path", "last_error"},
		Run: func(ctx context.Context, u *auth.User, _ json.RawMessage) (any, error) {
			if h.deps.Creators == nil {
				return map[string]any{"channels": []any{}}, nil
			}
			list, err := h.deps.Creators.List(ctx, h.visibleIDs(ctx, u))
			if err != nil {
				return nil, err
			}
			if !hasOwnerPrivilege(u) {
				for i := range list {
					list[i].LastError = ""
				}
			}
			return map[string]any{"channels": list}, nil
		},
	})
}

const (
	maxSportsParticipantsLen = 200
	maxSportsRoundLabelLen   = 80
)

// registerLibraryWriteTools registers the movie add and sports event create tools.
func (h *Handler) registerLibraryWriteTools() {
	// 17. library_add_movie (alias vibarr_add_movie)
	h.register(toolSpec{
		Name:    "library_add_movie",
		Aliases: []string{"vibarr_add_movie"},
		Desc:    "Add a movie directly (owner) or submit a quota-checked household request (member). Kids are never permitted.",
		Schema: map[string]any{
			"type":     "object",
			"required": []string{"title"},
			"properties": map[string]any{
				"title":   map[string]any{"type": "string", "minLength": 1, "maxLength": 300},
				"year":    map[string]any{"type": "integer", "minimum": 1888, "maximum": 2100},
				"tmdb_id": map[string]any{"type": "integer", "minimum": 0},
				"slots": map[string]any{
					"type":     "array",
					"maxItems": 6,
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"label":   map[string]any{"type": "string"},
							"profile": map[string]any{"type": "string"},
							"edition": map[string]any{"type": "string"},
						},
					},
				},
			},
		},
		Scope:     auth.ScopeMCPWrite,
		DenyKid:   true,
		OpenWorld: true,
		Untrusted: []string{"title", "notes", "overview", "detail"},
		Limit:     &toolLimit{Burst: 10, PerMinute: 20},
		Run: func(ctx context.Context, u *auth.User, raw json.RawMessage) (any, error) {
			var in struct {
				Title  string             `json:"title"`
				Year   int                `json:"year"`
				TMDBID int64              `json:"tmdb_id"`
				Slots  []movies.SlotInput `json:"slots"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, validationErr{"invalid arguments (year/tmdb_id must be integers)"}
			}
			in.Title = strings.TrimSpace(in.Title)
			if in.Title == "" || len(in.Title) > 300 {
				return nil, validationErr{"title must be 1..300 characters"}
			}
			if in.Year != 0 && (in.Year < 1888 || in.Year > 2100) {
				return nil, validationErr{"year must be 0 or between 1888 and 2100"}
			}
			if in.TMDBID < 0 {
				return nil, validationErr{"tmdb_id must be >= 0"}
			}
			if len(in.Slots) > 6 {
				return nil, validationErr{"maximum 6 slots per movie"}
			}

			// Non-owner members (and non-admin owner API keys) create a quota + blacklist checked request instead of mutating the library directly.
			if !hasOwnerPrivilege(u) {
				if err := h.memberRequestsErr(ctx, u); err != nil {
					return nil, err
				}
				return h.submitMCPRequest(ctx, u, requests.CreateInput{
					MediaType:   "movie",
					TMDBID:      in.TMDBID,
					Title:       in.Title,
					Year:        in.Year,
					Notes:       "Requested via MCP",
					UserID:      u.ID,
					WeeklyQuota: u.WeeklyQuota,
					QuotaPeriod: u.QuotaPeriod,
				}, map[string]any{"mode": "request"})
			}

			if h.deps.Movies == nil {
				return nil, validationErr{"movie service unavailable"}
			}
			for _, sl := range in.Slots {
				if len(strings.TrimSpace(sl.Label)) > 80 || len(strings.TrimSpace(sl.Edition)) > 80 {
					return nil, validationErr{"slot label and edition must be at most 80 characters"}
				}
				if p := strings.TrimSpace(sl.Profile); p != "" {
					if _, ok := decision.Resolve(ctx, h.deps.DB, p); !ok {
						return nil, validationErr{"unknown profile: " + p}
					}
				}
			}
			created, err := h.deps.Movies.AddMovie(ctx, movies.AddMovieInput{
				TMDBID: in.TMDBID,
				Title:  in.Title,
				Year:   in.Year,
				Slots:  in.Slots,
			})
			if err != nil {
				var dup *movies.ErrDuplicateMovie
				if errors.As(err, &dup) {
					return nil, validationErr{err.Error()}
				}
				return nil, err
			}
			if h.deps.Events != nil {
				_, _ = h.deps.Events.Publish(ctx, "movie.added", map[string]any{"title": created.Title, "via": "mcp"}, "movie", "")
			}
			return map[string]any{"mode": "added", "movie": created}, nil
		},
	})

	// 18. sports_event_create (owner + mcp:write)
	h.register(toolSpec{
		Name: "sports_event_create",
		Desc: "Add a tracked Sports & Live Event (owner + mcp:write).",
		Schema: map[string]any{
			"type":     "object",
			"required": []string{"league", "event_date"},
			"properties": map[string]any{
				"sport":        map[string]any{"type": "string", "maxLength": 40, "description": "Sport key, for example soccer, basketball or f1 (default other)."},
				"league":       map[string]any{"type": "string", "minLength": 1, "maxLength": 40},
				"event_date":   map[string]any{"type": "string", "description": "YYYY-MM-DD", "pattern": "^\\d{4}-\\d{2}-\\d{2}$"},
				"participants": map[string]any{"type": "string", "maxLength": maxSportsParticipantsLen, "description": "For example \"Team A vs Team B\"."},
				"round_label":  map[string]any{"type": "string", "maxLength": maxSportsRoundLabelLen},
				"search_query": map[string]any{"type": "string", "maxLength": 120, "description": "Release search text used to find recordings of the event."},
				"profile_id":   map[string]any{"type": "string", "maxLength": 80},
			},
		},
		Scope:     auth.ScopeMCPWrite,
		OwnerOnly: true,
		Run: func(ctx context.Context, _ *auth.User, raw json.RawMessage) (any, error) {
			var in sports.CreateInput
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, validationErr{"invalid arguments"}
			}
			if h.deps.Sports == nil {
				return nil, validationErr{"sports service unavailable"}
			}
			if strings.TrimSpace(in.League) == "" || strings.TrimSpace(in.EventDate) == "" {
				return nil, validationErr{"league and event_date are required"}
			}
			if len(in.Participants) > maxSportsParticipantsLen || len(in.RoundLabel) > maxSportsRoundLabelLen ||
				len(in.SearchQuery) > 120 || len(in.Sport) > 40 || len(in.ProfileID) > 80 {
				return nil, validationErr{"an argument is longer than allowed"}
			}
			if p := strings.TrimSpace(in.ProfileID); p != "" {
				if _, ok := decision.Resolve(ctx, h.deps.DB, p); !ok {
					return nil, validationErr{"unknown profile: " + p}
				}
			}
			return h.deps.Sports.Create(ctx, in)
		},
	})
}
