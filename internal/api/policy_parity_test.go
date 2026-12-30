package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/api"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
	"github.com/vibarr/vibarr/internal/requests"
)

type parityAccount struct {
	role        string
	autoApprove bool
	quota       int
	allowlisted bool
}

type parityCase struct {
	name          string
	account       parityAccount
	options       map[string]any
	memberReqsOff bool
	mediaType     string
	blacklisted   bool
	priorRequest  bool // the requester already has an open request for another title
	duplicate     bool // someone else already has an open request for this title
	want          parityOutcome
}

type parityOutcome struct {
	Accepted     bool
	Refusal      string
	AutoApproved bool
	Status       string
	Profile      string
}

type parityEnv struct {
	srv     *api.Server
	ts      *httptest.Server
	dbm     *db.Manager
	authSvc *auth.Service
	ownerID int64
	cookie  *http.Cookie
	tmdbID  int64
	title   string
}

const parityTMDB = 900100

func newParityEnv(t *testing.T, c parityCase) *parityEnv {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Config{Host: "127.0.0.1", Port: 9705, ConfigDir: dir}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	authSvc := auth.NewService(dbm, 168)
	srv := api.NewServer(cfg, dbm, authSvc, events.NewBus(dbm), jobs.NewQueue(dbm))
	srv.SetRequestTitleLookup(func(_ context.Context, _ string, tmdbID int64) (string, int, bool, error) {
		if tmdbID == parityTMDB {
			return "Parity Title", 2020, true, nil
		}
		return "", 0, false, nil
	})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	ctx := context.Background()
	owner, err := authSvc.CreateOwner(ctx, "owner", "ownerpass123")
	if err != nil {
		t.Fatal(err)
	}
	env := &parityEnv{srv: srv, ts: ts, dbm: dbm, authSvc: authSvc, ownerID: owner.ID, tmdbID: parityTMDB, title: "Parity Title"}

	if _, err := dbm.Main.Exec(
		"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'requests_for_members', ?, '2026-01-01T00:00:00Z')",
		fmt.Sprint(!c.memberReqsOff),
	); err != nil {
		t.Fatal(err)
	}
	reqSvc := requests.NewService(dbm, nil, nil)
	if len(c.options) > 0 {
		b, _ := json.Marshal(c.options)
		var patch requests.OptionsPatch
		if err := json.Unmarshal(b, &patch); err != nil {
			t.Fatal(err)
		}
		if _, err := reqSvc.SaveOptions(ctx, patch); err != nil {
			t.Fatalf("save options: %v", err)
		}
	}

	userID := owner.ID
	if c.account.role != "owner" {
		u, err := authSvc.CreateHouseholdUser(ctx, auth.CreateUserInput{
			Username: "requester", Password: "requesterpass123", Role: c.account.role,
			WeeklyQuota: c.account.quota, AutoApprove: c.account.autoApprove, MaxRating: "R",
		})
		if err != nil {
			t.Fatal(err)
		}
		userID = u.ID
		if c.account.allowlisted {
			if _, err := authSvc.AddKidsAllowlist(ctx, u.ID, normalizedParityType(c.mediaType), parityTMDB, env.title, 2020, "", owner.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	tok, err := authSvc.CreateSession(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	env.cookie = &http.Cookie{Name: auth.SessionCookieName, Value: tok}

	if c.priorRequest {
		if _, err := reqSvc.Create(ctx, "requester", requests.CreateInput{MediaType: "movie", TMDBID: 900999, Title: "Earlier Request", Year: 2019, UserID: userID}); err != nil {
			t.Fatal(err)
		}
	}
	if c.duplicate {
		if _, err := reqSvc.Create(ctx, "someone", requests.CreateInput{MediaType: normalizedParityType(c.mediaType), TMDBID: parityTMDB, Title: env.title, Year: 2020}); err != nil {
			t.Fatal(err)
		}
	}
	if c.blacklisted {
		if _, err := dbm.Main.Exec(
			"INSERT INTO media_blacklist (scope, username, tmdb_id, media_type, title, year, poster_url, reason, created_at) VALUES ('global', 'owner', ?, ?, ?, 2020, '', '', '2026-01-01T00:00:00Z')",
			parityTMDB, normalizedParityType(c.mediaType), env.title,
		); err != nil {
			t.Fatal(err)
		}
	}
	return env
}

func normalizedParityType(mt string) string {
	if mt == "tv" {
		return "tv"
	}
	return "movie"
}

func classifyRefusal(msg string) string {
	low := strings.ToLower(msg)
	switch {
	case strings.Contains(low, "allowlist"):
		return "not_allowlisted"
	case strings.Contains(low, "blacklist"):
		return "blacklisted"
	case strings.Contains(low, "quota"):
		return "quota"
	case strings.Contains(low, "already exists"):
		return "duplicate"
	case strings.Contains(low, "requests are turned off for household accounts"):
		return "member_requests_off"
	case strings.Contains(low, "entire tv series is disabled"):
		return "tv_scope"
	}
	return "other: " + msg
}

func (e *parityEnv) storedProfile(t *testing.T, mediaType string) string {
	t.Helper()
	if mediaType != "movie" {
		return ""
	}
	var prof string
	err := e.dbm.Main.QueryRow(
		"SELECT sl.profile FROM slots sl INNER JOIN titles t ON t.id = sl.title_id WHERE t.media_type = 'movie' AND t.tmdb_id = ? ORDER BY sl.id LIMIT 1",
		e.tmdbID,
	).Scan(&prof)
	if err != nil {
		return ""
	}
	return prof
}

func (e *parityEnv) submitHTTP(t *testing.T, mediaType string) parityOutcome {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"media_type": mediaType, "tmdb_id": e.tmdbID, "title": e.title, "year": 2020})
	req, _ := http.NewRequest(http.MethodPost, e.ts.URL+"/api/v1/requests", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(e.cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	if resp.StatusCode != http.StatusCreated {
		return parityOutcome{Refusal: classifyRefusal(fmt.Sprint(out["detail"]))}
	}
	status := fmt.Sprint(out["status"])
	return parityOutcome{Accepted: true, AutoApproved: status == "approved", Status: status, Profile: e.storedProfile(t, mediaType)}
}

func (e *parityEnv) submitMCP(t *testing.T, mediaType string) parityOutcome {
	t.Helper()
	sim := &mcpSim{t: t, url: e.ts.URL, cookie: e.cookie}
	out, errText, code := sim.call("requests_create", map[string]any{"media_type": mediaType, "tmdb_id": e.tmdbID, "title": e.title, "year": 2020})
	if code == -32602 && errText == "tool not available for this key" {
		return parityOutcome{Refusal: "no_mcp_write"}
	}
	if code != 0 {
		t.Fatalf("requests_create rpc error %d: %s", code, errText)
	}
	if errText != "" {
		return parityOutcome{Refusal: classifyRefusal(errText)}
	}
	reqObj, _ := out["request"].(map[string]any)
	status := fmt.Sprint(reqObj["status"])
	auto, _ := out["auto_approved"].(bool)
	return parityOutcome{Accepted: true, AutoApproved: auto, Status: status, Profile: e.storedProfile(t, mediaType)}
}

func TestPolicyParityHTTPAndMCPReachIdenticalDecisions(t *testing.T) {
	member := parityAccount{role: "member"}
	memberAuto := parityAccount{role: "member", autoApprove: true}
	kidAllowed := parityAccount{role: "kid", allowlisted: true}
	f := false
	tru := true
	cases := []parityCase{
		{name: "owner movie", account: parityAccount{role: "owner"}, mediaType: "movie",
			want: parityOutcome{Accepted: true, AutoApproved: true, Status: "approved", Profile: "any"}},
		{name: "owner tv", account: parityAccount{role: "owner"}, mediaType: "tv",
			want: parityOutcome{Accepted: true, AutoApproved: true, Status: "approved"}},
		{name: "member waits for review", account: member, mediaType: "movie",
			want: parityOutcome{Accepted: true, Status: "pending"}},
		{name: "member with own auto-approve", account: memberAuto, mediaType: "movie",
			want: parityOutcome{Accepted: true, AutoApproved: true, Status: "approved", Profile: "any"}},
		{name: "household auto-approves members", account: member, mediaType: "tv",
			options: map[string]any{"auto_approve_members": true},
			want:    parityOutcome{Accepted: true, AutoApproved: true, Status: "approved"}},
		{name: "child-safe never auto-approved", account: kidAllowed, mediaType: "movie",
			options: map[string]any{"auto_approve_members": true, "override_rules": []map[string]any{
				{"id": "all", "name": "Everything", "enabled": true, "media_type": "any", "role": "any", "auto_approve": tru},
			}},
			want: parityOutcome{Accepted: true, Status: "pending"}},
		{name: "child-safe off the allowlist", account: parityAccount{role: "kid"}, mediaType: "movie",
			want: parityOutcome{Refusal: "not_allowlisted"}},
		{name: "movie rule requires manual approval", account: memberAuto, mediaType: "movie",
			options: map[string]any{"override_rules": []map[string]any{
				{"id": "manual_movies", "name": "Review movies", "enabled": true, "media_type": "movie", "role": "member", "auto_approve": f},
			}},
			want: parityOutcome{Accepted: true, Status: "pending"}},
		{name: "movie rule leaves tv alone", account: memberAuto, mediaType: "tv",
			options: map[string]any{"override_rules": []map[string]any{
				{"id": "manual_movies", "name": "Review movies", "enabled": true, "media_type": "movie", "role": "member", "auto_approve": f},
			}},
			want: parityOutcome{Accepted: true, AutoApproved: true, Status: "approved"}},
		{name: "tv rule requires manual approval", account: member, mediaType: "tv",
			options: map[string]any{"auto_approve_members": true, "override_rules": []map[string]any{
				{"id": "manual_tv", "name": "Review shows", "enabled": true, "media_type": "tv", "role": "member", "auto_approve": f},
			}},
			want: parityOutcome{Accepted: true, Status: "pending"}},
		{name: "rule picks the target profile", account: member, mediaType: "movie",
			options: map[string]any{"override_rules": []map[string]any{
				{"id": "auto_movies", "name": "Auto movies", "enabled": true, "media_type": "movie", "role": "member", "auto_approve": tru, "profile_id": "1080p-direct"},
			}},
			want: parityOutcome{Accepted: true, AutoApproved: true, Status: "approved", Profile: "1080p-direct"}},
		{name: "quota exceeded", account: parityAccount{role: "member", quota: 1}, mediaType: "movie", priorRequest: true,
			want: parityOutcome{Refusal: "quota"}},
		{name: "duplicate open request", account: member, mediaType: "movie", duplicate: true,
			want: parityOutcome{Refusal: "duplicate"}},
		{name: "globally blacklisted", account: memberAuto, mediaType: "movie", blacklisted: true,
			want: parityOutcome{Refusal: "blacklisted"}},
		{name: "member requests switched off", account: memberAuto, mediaType: "movie", memberReqsOff: true,
			want: parityOutcome{Refusal: "member_requests_off"}},
		{name: "whole-show requests switched off", account: member, mediaType: "tv",
			options: map[string]any{"allow_tv_all_seasons": false},
			want:    parityOutcome{Refusal: "tv_scope"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			viaHTTP := newParityEnv(t, c).submitHTTP(t, c.mediaType)
			viaMCP := newParityEnv(t, c).submitMCP(t, c.mediaType)
			if c.account.role == "kid" {
				// Child-safe sessions cannot reach MCP write tools at all; the shared workflow
				// still decides for them over HTTP.
				if viaMCP.Refusal != "no_mcp_write" {
					t.Fatalf("child-safe MCP submission = %+v, want the write tool refused", viaMCP)
				}
				viaMCP = viaHTTP
			}
			if viaHTTP != viaMCP {
				t.Fatalf("HTTP and MCP disagree:\n http=%+v\n  mcp=%+v", viaHTTP, viaMCP)
			}
			if viaHTTP != c.want {
				t.Fatalf("decision = %+v, want %+v", viaHTTP, c.want)
			}
		})
	}
}

func TestPolicyParityEvaluateRequestSubmission(t *testing.T) {
	no := false
	opts := requests.DefaultOptions()
	opts.AutoApproveMembers = true
	opts.OverrideRules = []requests.OverrideRule{{ID: "m", Name: "Manual movies", Enabled: true, MediaType: "movie", Role: "member", AutoApprove: &no}}
	member := requests.Requester{Role: "member", WeeklyQuota: 3, QuotaPeriod: "Daily"}
	if d := requests.EvaluateRequestSubmission(opts, member, "movie"); d.AutoApprove || d.WeeklyQuota != 3 || d.QuotaPeriod != "daily" {
		t.Fatalf("member movie = %+v, want manual approval with a daily quota of 3", d)
	}
	if d := requests.EvaluateRequestSubmission(opts, member, "tv"); !d.AutoApprove {
		t.Fatalf("member tv = %+v, want auto-approval", d)
	}
	owner := requests.Requester{Role: "owner", IsOwner: true, WeeklyQuota: 3}
	if d := requests.EvaluateRequestSubmission(opts, owner, "movie"); !d.AutoApprove || d.WeeklyQuota != 0 {
		t.Fatalf("owner = %+v, want auto-approval and no quota", d)
	}
	kid := requests.Requester{Role: "kid", AutoApprove: true}
	if d := requests.EvaluateRequestSubmission(opts, kid, "tv"); d.AutoApprove {
		t.Fatalf("kid = %+v, child-safe profiles are never auto-approved", d)
	}
}
