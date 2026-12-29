package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/requests"
)

func TestGranularTVRequestsOverridesAndMediaIssuesInbox(t *testing.T) {
	h := newExchangeHarness(t, "w3owner", "OwnerPass123!")
	h.srv.SetRequestTitleLookup(func(_ context.Context, _ string, tmdbID int64) (string, int, bool, error) {
		switch tmdbID {
		case 88001:
			return "Severance", 2022, true, nil
		case 88002:
			return "Override Movie", 2024, true, nil
		default:
			return "", 0, false, nil
		}
	})

	// Enable household requests.
	resp, _ := h.doJSON(t, h.ownerCookie, http.MethodPatch, "/api/v1/settings", map[string]any{
		"hosting_mode": "household",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("enable household = %d", resp.StatusCode)
	}

	// Create member and child users.
	resp, _ = h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/users", map[string]any{
		"username": "w3member", "password": "MemberPass123!", "role": "member",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create member = %d", resp.StatusCode)
	}
	mLogin, _ := h.doJSON(t, nil, http.MethodPost, "/api/v1/auth/login", map[string]any{
		"username": "w3member", "password": "MemberPass123!",
	})
	var memCookie *http.Cookie
	for _, c := range mLogin.Cookies() {
		if c.Name == auth.SessionCookieName {
			memCookie = c
		}
	}

	// 1. Admin restricts TV requests to Seasons & Episodes only (disabling whole-show requests for non-owners).
	resp, raw := h.doJSON(t, h.ownerCookie, http.MethodPatch, "/api/v1/requests/options", map[string]any{
		"allow_tv_all_seasons": false,
		"allow_tv_seasons":     true,
		"allow_tv_episodes":    true,
		"override_rules": []map[string]any{
			{
				"id":           "auto_movies",
				"name":         "Auto-approve member movies",
				"enabled":      true,
				"media_type":   "movie",
				"role":         "member",
				"auto_approve": true,
				"profile_id":   "1080p-direct",
			},
		},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("patch request options = %d %s", resp.StatusCode, string(raw))
	}

	// Reject turning ALL three TV scopes off.
	resp, _ = h.doJSON(t, h.ownerCookie, http.MethodPatch, "/api/v1/requests/options", map[string]any{
		"allow_tv_all_seasons": false,
		"allow_tv_seasons":     false,
		"allow_tv_episodes":    false,
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("disabling all TV scopes must fail 400, got %d", resp.StatusCode)
	}

	// 2. Member trying to request an entire TV show gets 403.
	resp, _ = h.doJSON(t, memCookie, http.MethodPost, "/api/v1/requests", map[string]any{
		"media_type": "tv", "tmdb_id": 88001, "title": "Severance", "year": 2022,
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("whole-show member request when disabled expected 403, got %d", resp.StatusCode)
	}

	// 3. Member requests Season 1 -> succeeds!
	resp, raw = h.doJSON(t, memCookie, http.MethodPost, "/api/v1/requests", map[string]any{
		"media_type": "tv", "tmdb_id": 88001, "title": "Severance", "year": 2022,
		"targets": []map[string]any{{"scope": "season", "season_number": 1}},
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("season 1 request failed: %d %s", resp.StatusCode, string(raw))
	}
	var s1Req requests.MediaRequest
	_ = json.Unmarshal(raw, &s1Req)
	if len(s1Req.Targets) != 1 || s1Req.Targets[0].Scope != "season" || s1Req.Targets[0].SeasonNumber != 1 {
		t.Fatalf("unexpected season 1 targets: %+v", s1Req.Targets)
	}

	// Duplicate Season 1 (or S01E03 inside Season 1) is blocked 409.
	resp, _ = h.doJSON(t, memCookie, http.MethodPost, "/api/v1/requests", map[string]any{
		"media_type": "tv", "tmdb_id": 88001, "title": "Severance", "year": 2022,
		"targets": []map[string]any{{"scope": "episode", "season_number": 1, "episode_number": 3}},
	})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("overlapping S01E03 request expected 409, got %d", resp.StatusCode)
	}

	// Requesting S02E01 (non-overlapping!) succeeds!
	resp, raw = h.doJSON(t, memCookie, http.MethodPost, "/api/v1/requests", map[string]any{
		"media_type": "tv", "tmdb_id": 88001, "title": "Severance", "year": 2022,
		"targets": []map[string]any{{"scope": "episode", "season_number": 2, "episode_number": 1}},
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("non-overlapping S02E01 request failed: %d %s", resp.StatusCode, string(raw))
	}

	// 4. Request Override Rule auto-approves member's movie request!
	resp, raw = h.doJSON(t, memCookie, http.MethodPost, "/api/v1/requests", map[string]any{
		"media_type": "movie", "tmdb_id": 88002, "title": "Override Movie", "year": 2024,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("override movie request failed: %d %s", resp.StatusCode, string(raw))
	}
	var mvReq requests.MediaRequest
	_ = json.Unmarshal(raw, &mvReq)
	if mvReq.Status != "approved" {
		t.Fatalf("expected override rule to auto-approve member movie, got status=%q", mvReq.Status)
	}

	// 5. Media Issues Inbox: member reports issue, owner lists & resolves it; member cannot resolve.
	resp, raw = h.doJSON(t, memCookie, http.MethodPost, "/api/v1/issues", map[string]any{
		"media_type":  "movie",
		"title_name":  "Override Movie",
		"rel_path":    "Movies/Override Movie.mkv",
		"category":    "bad_subtitles",
		"description": "English subtitles are 2 seconds out of sync.",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create issue = %d %s", resp.StatusCode, string(raw))
	}
	var iss requests.MediaIssue
	_ = json.Unmarshal(raw, &iss)
	if iss.Status != "open" || iss.Category != "bad_subtitles" {
		t.Fatalf("unexpected issue: %+v", iss)
	}

	// Member cannot PATCH issue status (owner-only).
	resp, _ = h.doJSON(t, memCookie, http.MethodPatch, "/api/v1/issues/"+strconv.FormatInt(iss.ID, 10), map[string]any{
		"status": "resolved",
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("member PATCH issue expected 403, got %d", resp.StatusCode)
	}

	// Owner resolves issue cleanly.
	resp, raw = h.doJSON(t, h.ownerCookie, http.MethodPatch, "/api/v1/issues/"+strconv.FormatInt(iss.ID, 10), map[string]any{
		"status":          "resolved",
		"resolution_note": "Replaced with synced WebVTT track.",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("owner resolve issue = %d %s", resp.StatusCode, string(raw))
	}
	var resolved requests.MediaIssue
	_ = json.Unmarshal(raw, &resolved)
	if resolved.Status != "resolved" || resolved.ResolvedBy != "w3owner" {
		t.Fatalf("unexpected resolved issue: %+v", resolved)
	}
}
