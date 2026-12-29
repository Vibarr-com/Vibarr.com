package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/vibarr/vibarr/internal/apps"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/decision"
	"github.com/vibarr/vibarr/internal/requests"
	"github.com/vibarr/vibarr/internal/tv"
)

// registerRequestTools registers request listing, creation and review tools plus the series add tool.
func (h *Handler) registerRequestTools() {
	// 24. requests_list (read: owner sees all requests; members/kids see only their own)
	h.register(toolSpec{
		Name:       "requests_list",
		Desc:       "List media requests. Owners see all requests (filterable by status); members and kids see only their own requests. Request notes are written by users and returned as untrusted text.",
		Scope:      auth.ScopeRead,
		ReadOnly:   true,
		Idempotent: true,
		Untrusted:  []string{"title", "notes"},
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"status": map[string]any{"type": "string", "enum": []string{"all", "pending", "approved", "denied", "fulfilled"}},
			},
		},
		Run: func(ctx context.Context, u *auth.User, raw json.RawMessage) (any, error) {
			if h.deps.Requests == nil {
				return nil, validationErr{"requests service unavailable"}
			}
			var in struct {
				Status string `json:"status"`
			}
			if len(raw) > 0 {
				_ = json.Unmarshal(raw, &in)
			}
			var list []requests.MediaRequest
			var err error
			if hasOwnerPrivilege(u) {
				list, err = h.deps.Requests.List(ctx)
			} else {
				list, err = h.deps.Requests.ListForUser(ctx, u.ID, u.Username)
			}
			if err != nil {
				return nil, err
			}
			st := strings.ToLower(strings.TrimSpace(in.Status))
			if st != "" && st != "all" {
				filtered := make([]requests.MediaRequest, 0, len(list))
				for _, r := range list {
					if r.Status == st {
						filtered = append(filtered, r)
					}
				}
				list = filtered
			}
			return map[string]any{"count": len(list), "requests": list}, nil
		},
	})

	// 25. requests_create (mcp:write: submit a movie or TV request with blacklist/quota/owner auto-approve)
	h.register(toolSpec{
		Name:      "requests_create",
		Desc:      "Submit a movie or TV show request. Enforces global blacklist, duplicate checks, and rolling weekly quotas; owner requests auto-approve immediately.",
		Scope:     auth.ScopeMCPWrite,
		OpenWorld: true,
		Untrusted: []string{"title", "notes", "detail"},
		Limit:     &toolLimit{Burst: 10, PerMinute: 20},
		Schema: map[string]any{
			"type":     "object",
			"required": []string{"title"},
			"properties": map[string]any{
				"title":      map[string]any{"type": "string", "minLength": 1, "maxLength": 300},
				"media_type": map[string]any{"type": "string", "enum": []string{"movie", "tv"}},
				"tmdb_id":    map[string]any{"type": "integer", "minimum": 0},
				"year":       map[string]any{"type": "integer", "minimum": 0, "maximum": 2100},
				"notes":      map[string]any{"type": "string", "maxLength": 500},
			},
		},
		Run: func(ctx context.Context, u *auth.User, raw json.RawMessage) (any, error) {
			if h.deps.Requests == nil {
				return nil, validationErr{"requests service unavailable"}
			}
			var in struct {
				Title     string `json:"title"`
				MediaType string `json:"media_type"`
				TMDBID    int64  `json:"tmdb_id"`
				Year      int    `json:"year"`
				Notes     string `json:"notes"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, validationErr{"invalid arguments"}
			}
			title := strings.TrimSpace(in.Title)
			if title == "" {
				return nil, validationErr{"title must be 1..300 characters"}
			}
			notes := strings.TrimSpace(in.Notes)
			if notes == "" {
				notes = "Requested via MCP"
			}
			return h.submitMCPRequest(ctx, u, requests.CreateInput{
				MediaType: in.MediaType,
				TMDBID:    in.TMDBID,
				Title:     title,
				Year:      in.Year,
				Notes:     notes,
			}, nil)
		},
	})

	// 26. requests_approve (owner + mcp:write)
	h.register(toolSpec{
		Name:        "requests_approve",
		Desc:        "Approve a pending media request by ID, add it to Movie Hunt or TV Hunt, and forward to connected Sonarr/Radarr instances (owner + mcp:write). Confirm with the user first.",
		Scope:       auth.ScopeMCPWrite,
		OwnerOnly:   true,
		Destructive: true,
		OpenWorld:   true,
		Untrusted:   []string{"title", "notes", "detail"},
		Limit:       &toolLimit{Burst: 20, PerMinute: 30},
		Schema: map[string]any{
			"type":     "object",
			"required": []string{"request_id"},
			"properties": map[string]any{
				"request_id": map[string]any{"type": "integer", "minimum": 1},
			},
		},
		Run: func(ctx context.Context, _ *auth.User, raw json.RawMessage) (any, error) {
			if h.deps.Requests == nil {
				return nil, validationErr{"requests service unavailable"}
			}
			var in struct {
				RequestID int64 `json:"request_id"`
			}
			if err := json.Unmarshal(raw, &in); err != nil || in.RequestID <= 0 {
				return nil, validationErr{"request_id must be a positive integer"}
			}
			updated, err := h.deps.Requests.Approve(ctx, in.RequestID)
			if err != nil {
				return nil, validationErr{err.Error()}
			}
			forwarded := h.forwardApprovedMCPRequest(ctx, &updated)
			if h.deps.Events != nil {
				_, _ = h.deps.Events.Publish(ctx, "request.approved", map[string]any{"title": updated.Title, "by": updated.RequestedBy, "via": "mcp"}, "request", fmt.Sprint(updated.ID))
			}
			out := map[string]any{"approved": true, "request": updated}
			if len(forwarded) > 0 {
				out["forwarded"] = forwarded
			}
			return out, nil
		},
	})

	// 27. requests_deny (owner + mcp:write)
	h.register(toolSpec{
		Name:        "requests_deny",
		Desc:        "Deny a pending media request by ID (owner + mcp:write). Confirm with the user first.",
		Scope:       auth.ScopeMCPWrite,
		OwnerOnly:   true,
		Destructive: true,
		Untrusted:   []string{"title", "notes"},
		Schema: map[string]any{
			"type":     "object",
			"required": []string{"request_id"},
			"properties": map[string]any{
				"request_id": map[string]any{"type": "integer", "minimum": 1},
			},
		},
		Run: func(ctx context.Context, _ *auth.User, raw json.RawMessage) (any, error) {
			if h.deps.Requests == nil {
				return nil, validationErr{"requests service unavailable"}
			}
			var in struct {
				RequestID int64 `json:"request_id"`
			}
			if err := json.Unmarshal(raw, &in); err != nil || in.RequestID <= 0 {
				return nil, validationErr{"request_id must be a positive integer"}
			}
			updated, err := h.deps.Requests.Deny(ctx, in.RequestID)
			if err != nil {
				return nil, validationErr{err.Error()}
			}
			if h.deps.Events != nil {
				_, _ = h.deps.Events.Publish(ctx, "request.denied", map[string]any{"title": updated.Title, "by": updated.RequestedBy, "via": "mcp"}, "request", fmt.Sprint(updated.ID))
			}
			return map[string]any{"denied": true, "request": updated}, nil
		},
	})

	// 28. library_add_series (mcp:write: owner adds TV/anime series directly; member submits quota-checked request)
	h.register(toolSpec{
		Name:      "library_add_series",
		Desc:      "Add a TV or anime series directly to TV Hunt (owner) or submit a quota-checked request (member). Kids are never permitted.",
		Scope:     auth.ScopeMCPWrite,
		DenyKid:   true,
		OpenWorld: true,
		Untrusted: []string{"title", "notes", "overview", "name", "detail"},
		Limit:     &toolLimit{Burst: 10, PerMinute: 20},
		Schema: map[string]any{
			"type":     "object",
			"required": []string{"title"},
			"properties": map[string]any{
				"title":           map[string]any{"type": "string", "minLength": 1, "maxLength": 300},
				"year":            map[string]any{"type": "integer", "minimum": 0, "maximum": 2100},
				"tmdb_id":         map[string]any{"type": "integer", "minimum": 0},
				"initial_seasons": map[string]any{"type": "integer", "minimum": 1, "maximum": 30},
				"eps_per_season":  map[string]any{"type": "integer", "minimum": 1, "maximum": 50},
				"profile":         map[string]any{"type": "string"},
			},
		},
		Run: func(ctx context.Context, u *auth.User, raw json.RawMessage) (any, error) {
			var in struct {
				Title          string `json:"title"`
				Year           int    `json:"year"`
				TMDBID         int64  `json:"tmdb_id"`
				InitialSeasons int    `json:"initial_seasons"`
				EpsPerSeason   int    `json:"eps_per_season"`
				Profile        string `json:"profile"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, validationErr{"invalid arguments"}
			}
			in.Title = strings.TrimSpace(in.Title)
			if in.Title == "" || len(in.Title) > 300 {
				return nil, validationErr{"title must be 1..300 characters"}
			}
			if !hasOwnerPrivilege(u) {
				return h.submitMCPRequest(ctx, u, requests.CreateInput{
					MediaType: "tv",
					TMDBID:    in.TMDBID,
					Title:     in.Title,
					Year:      in.Year,
					Notes:     "Requested via MCP",
				}, map[string]any{"mode": "request"})
			}
			seasons := in.InitialSeasons
			if seasons <= 0 {
				seasons = 1
			}
			eps := in.EpsPerSeason
			if eps <= 0 {
				eps = 10
			}
			if h.deps.TV == nil {
				return nil, validationErr{"tv service unavailable"}
			}
			prof := strings.TrimSpace(in.Profile)
			if prof != "" {
				if _, ok := decision.Resolve(ctx, h.deps.DB, prof); !ok {
					return nil, validationErr{"unknown profile: " + prof}
				}
			}
			created, err := h.deps.TV.AddSeries(ctx, tv.AddSeriesInput{
				TMDBID:         in.TMDBID,
				Title:          in.Title,
				Year:           in.Year,
				Profile:        prof,
				InitialSeasons: seasons,
				EpsPerSeason:   eps,
			})
			if err != nil {
				var dup *tv.ErrDuplicateSeries
				if errors.As(err, &dup) {
					return nil, validationErr{err.Error()}
				}
				return nil, err
			}
			if h.deps.Events != nil {
				_, _ = h.deps.Events.Publish(ctx, "tv.added", map[string]any{"title": created.Title, "via": "mcp"}, "tv", fmt.Sprint(created.ID))
			}
			return map[string]any{"mode": "added", "series": created}, nil
		},
	})
}

// memberRequestsErr refuses request creation by non-owners while the owner has member requests switched off.
func (h *Handler) memberRequestsErr(ctx context.Context, u *auth.User) error {
	if hasOwnerPrivilege(u) || h.deps.MemberRequestsEnabled == nil || h.deps.MemberRequestsEnabled(ctx) {
		return nil
	}
	return validationErr{requests.ErrMemberRequestsOff.Error()}
}

func (h *Handler) forwardApprovedMCPRequest(ctx context.Context, req *requests.MediaRequest) []apps.ForwardResult {
	if req == nil {
		return nil
	}
	if h.deps.ForwardApproved != nil {
		return h.deps.ForwardApproved(ctx, req)
	}
	if h.deps.Apps != nil {
		return h.deps.Apps.ForwardRequest(ctx, apps.ForwardRequestInput{
			MediaType: req.MediaType,
			Title:     req.Title,
			Year:      req.Year,
			TMDBID:    req.TMDBID,
			Targets:   req.Targets,
		})
	}
	return nil
}

// requesterFor describes u to the shared request workflow.
func requesterFor(u *auth.User) requests.Requester {
	return requests.Requester{
		UserID:      u.ID,
		Username:    u.Username,
		Role:        u.Role,
		IsOwner:     hasOwnerPrivilege(u),
		AutoApprove: u.AutoApprove,
		WeeklyQuota: u.WeeklyQuota,
		QuotaPeriod: u.QuotaPeriod,
	}
}

func (h *Handler) requestGates() requests.Gates {
	g := requests.Gates{MemberRequestsEnabled: h.deps.MemberRequestsEnabled}
	if h.deps.Auth != nil {
		g.KidAllowlist = h.deps.Auth.AllowedKeysForKid
	}
	if h.deps.Blacklist != nil {
		g.GlobalBlock = h.deps.Blacklist.CheckGlobalBlock
	}
	return g
}

// submitMCPRequest creates a request through the same workflow as the HTTP API, then forwards
// and announces it. extra fields are merged into the tool result.
func (h *Handler) submitMCPRequest(ctx context.Context, u *auth.User, in requests.CreateInput, extra map[string]any) (any, error) {
	if h.deps.Requests == nil {
		return nil, validationErr{"requests service unavailable"}
	}
	res, err := h.deps.Requests.SubmitWorkflow(ctx, requesterFor(u), in, h.requestGates())
	if err != nil {
		if errors.Is(err, requests.ErrBlockCheckFailed) || errors.Is(err, requests.ErrOptionsUnreadable) {
			return nil, fmt.Errorf("request refused: %w", err)
		}
		return nil, validationErr{err.Error()}
	}
	out := h.announceMCPRequest(ctx, res)
	for k, v := range extra {
		out[k] = v
	}
	return out, nil
}

// announceMCPRequest forwards an auto-approved request to connected apps and publishes its events.
func (h *Handler) announceMCPRequest(ctx context.Context, res requests.SubmitResult) map[string]any {
	created := res.Request
	var forwarded []apps.ForwardResult
	if res.AutoApproved {
		forwarded = h.forwardApprovedMCPRequest(ctx, &created)
	}
	if h.deps.Events != nil {
		_, _ = h.deps.Events.Publish(ctx, "request.created", map[string]any{"title": created.Title, "by": created.RequestedBy, "via": "mcp"}, "request", fmt.Sprint(created.ID))
		if res.AutoApproved {
			_, _ = h.deps.Events.Publish(ctx, "request.approved", map[string]any{"title": created.Title, "by": created.RequestedBy, "auto": true, "via": "mcp"}, "request", fmt.Sprint(created.ID))
		}
	}
	out := map[string]any{"request": created, "auto_approved": res.AutoApproved}
	if len(forwarded) > 0 {
		out["forwarded"] = forwarded
	}
	return out
}
