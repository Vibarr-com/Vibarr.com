package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/diagnostics"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
	"github.com/vibarr/vibarr/internal/metadata"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/requests"
	"github.com/vibarr/vibarr/internal/tv"
)

type bulkTestEnv struct {
	srv         *Server
	dbm         *db.Manager
	authSvc     *auth.Service
	bus         *events.Bus
	owner       auth.User
	member      auth.User
	kid         auth.User
	ownerToken  string
	memberToken string
	kidToken    string
}

func newBulkTestEnv(t *testing.T) *bulkTestEnv {
	t.Helper()
	dir := t.TempDir()
	cfg, err := config.Load("127.0.0.1", 9705, dir)
	if err != nil {
		t.Fatal(err)
	}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	authSvc := auth.NewService(dbm, 168)
	bus := events.NewBus(dbm)
	srv := NewServer(cfg, dbm, authSvc, bus, jobs.NewQueue(dbm))
	// Keep request auto-add synchronous/offline in unit tests without hitting upstream TMDB.
	srv.movieSyncSrc = nil
	srv.tvSyncSrc = nil

	ctx := context.Background()
	owner, err := authSvc.CreateOwner(ctx, "owner1", "StrongOwnerPass123!")
	if err != nil {
		t.Fatal(err)
	}
	member, err := authSvc.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username: "member1",
		Password: "StrongMemberPass123!",
		Role:     "member",
	})
	if err != nil {
		t.Fatal(err)
	}
	kid, err := authSvc.CreateHouseholdUser(ctx, auth.CreateUserInput{
		Username:  "kid1",
		Password:  "StrongKidPass123!",
		Role:      "kid",
		MaxRating: "G",
	})
	if err != nil {
		t.Fatal(err)
	}

	ownerTok, err := authSvc.CreateSession(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	memberTok, err := authSvc.CreateSession(ctx, member.ID)
	if err != nil {
		t.Fatal(err)
	}
	kidTok, err := authSvc.CreateSession(ctx, kid.ID)
	if err != nil {
		t.Fatal(err)
	}

	return &bulkTestEnv{
		srv:         srv,
		dbm:         dbm,
		authSvc:     authSvc,
		bus:         bus,
		owner:       *owner,
		member:      auth.User{ID: member.ID, Username: member.Username, Role: member.Role, AuthMethod: "session"},
		kid:         auth.User{ID: kid.ID, Username: kid.Username, Role: kid.Role, AuthMethod: "session"},
		ownerToken:  ownerTok,
		memberToken: memberTok,
		kidToken:    kidTok,
	}
}

func (e *bulkTestEnv) callBulk(t *testing.T, sessionToken, apiKey, body string) *httptest.ResponseRecorder {
	t.Helper()
	handler := e.srv.auth.RequireOwner(withBodyCap("POST /api/v1/requests/bulk", e.srv.handleBulkRequests))
	req := httptest.NewRequest(http.MethodPost, "/api/v1/requests/bulk", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if sessionToken != "" {
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: sessionToken})
	}
	if apiKey != "" {
		req.Header.Set("X-Api-Key", apiKey)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestBulkRequestsRBACAndValidation(t *testing.T) {
	env := newBulkTestEnv(t)
	ctx := context.Background()

	_, memberKey, err := env.authSvc.CreateAPIKey(ctx, env.member.ID, "member-key", []string{auth.ScopeRead, auth.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	_, ownerWriteKey, err := env.authSvc.CreateAPIKey(ctx, env.owner.ID, "owner-write", []string{auth.ScopeRead, auth.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}

	payload := `{"action":"approve","ids":[1]}`

	// Anonymous -> 401
	if rec := env.callBulk(t, "", "", payload); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous status = %d, want 401", rec.Code)
	}
	// Member, kid, member API key, non-admin owner API key -> 403
	for _, tc := range []struct {
		name  string
		token string
		key   string
	}{
		{"member_session", env.memberToken, ""},
		{"kid_session", env.kidToken, ""},
		{"member_api_key", "", memberKey},
		{"owner_write_only_key", "", ownerWriteKey},
	} {
		if rec := env.callBulk(t, tc.token, tc.key, payload); rec.Code != http.StatusForbidden {
			t.Fatalf("%s status = %d, want 403 (%s)", tc.name, rec.Code, rec.Body.String())
		}
	}

	// Also verify direct handler invocation enforces owner privilege fail-closed without middleware.
	directReq := httptest.NewRequest(http.MethodPost, "/api/v1/requests/bulk", strings.NewReader(payload))
	directReq = directReq.WithContext(auth.WithUser(ctx, &auth.User{ID: env.member.ID, Username: env.member.Username, Role: "member", AuthMethod: "session"}))
	directRec := httptest.NewRecorder()
	env.srv.handleBulkRequests(directRec, directReq)
	if directRec.Code != http.StatusForbidden {
		t.Fatalf("direct member call = %d, want 403", directRec.Code)
	}

	// Validation: invalid action, empty ids, >100 ids, negative id, unknown field, control char in note
	tooMany := make([]int64, 101)
	for i := range tooMany {
		tooMany[i] = int64(i + 1)
	}
	tooManyBody, _ := json.Marshal(map[string]any{"action": "approve", "ids": tooMany})

	badBodies := []struct {
		name string
		body string
	}{
		{"bad_action", `{"action":"delete","ids":[1]}`},
		{"empty_ids", `{"action":"approve","ids":[]}`},
		{"over_100_ids", string(tooManyBody)},
		{"zero_id", `{"action":"approve","ids":[0]}`},
		{"negative_id", `{"action":"deny","ids":[-5]}`},
		{"unknown_field", `{"action":"approve","ids":[1],"force":true}`},
		{"control_note", "{\"action\":\"deny\",\"ids\":[1],\"note\":\"bad\\u0007note\"}"},
	}
	for _, tc := range badBodies {
		if rec := env.callBulk(t, env.ownerToken, "", tc.body); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: got %d (%s), want 400", tc.name, rec.Code, rec.Body.String())
		}
	}
}

func TestBulkRequestsApproveAndDenyWorkflow(t *testing.T) {
	env := newBulkTestEnv(t)
	ctx := context.Background()

	r1, err := env.srv.requests.Create(ctx, env.member.Username, requests.CreateInput{
		UserID:    env.member.ID,
		MediaType: "movie",
		TMDBID:    4808,
		Title:     "Charade",
		Year:      1963,
	})
	if err != nil {
		t.Fatal(err)
	}
	r2, err := env.srv.requests.Create(ctx, env.member.Username, requests.CreateInput{
		UserID:    env.member.ID,
		MediaType: "tv",
		TMDBID:    71912,
		Title:     "Public Domain Anthology",
		Year:      1959,
	})
	if err != nil {
		t.Fatal(err)
	}
	r3, err := env.srv.requests.Create(ctx, env.member.Username, requests.CreateInput{
		UserID:    env.member.ID,
		MediaType: "movie",
		TMDBID:    3085,
		Title:     "His Girl Friday",
		Year:      1940,
	})
	if err != nil {
		t.Fatal(err)
	}

	subCh, cancelSub := env.bus.Subscribe()
	defer cancelSub()

	// Bulk approve r1 and r2 with duplicate IDs + 1 missing ID + an approval note.
	approveBody, _ := json.Marshal(map[string]any{
		"action": "approve",
		"ids":    []int64{r1.ID, r1.ID, r2.ID, 999999},
		"note":   "Approved for weekend movie night",
	})
	rec := env.callBulk(t, env.ownerToken, "", string(approveBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("bulk approve status = %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		OK        bool     `json:"ok"`
		Processed int      `json:"processed"`
		Skipped   int      `json:"skipped"`
		Errors    []string `json:"errors"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.OK || resp.Processed != 2 || resp.Skipped != 0 || len(resp.Errors) != 1 {
		t.Fatalf("unexpected bulk approve result: %+v", resp)
	}

	// Re-approving r1 alongside denying r3: verify r1 is skipped when re-approved.
	reApproveBody, _ := json.Marshal(map[string]any{
		"action": "approve",
		"ids":    []int64{r1.ID},
	})
	rec2 := env.callBulk(t, env.ownerToken, "", string(reApproveBody))
	if rec2.Code != http.StatusOK {
		t.Fatalf("re-approve status = %d: %s", rec2.Code, rec2.Body.String())
	}
	var resp2 struct {
		OK        bool     `json:"ok"`
		Processed int      `json:"processed"`
		Skipped   int      `json:"skipped"`
		Errors    []string `json:"errors"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &resp2); err != nil {
		t.Fatal(err)
	}
	if !resp2.OK || resp2.Processed != 0 || resp2.Skipped != 1 || len(resp2.Errors) != 0 {
		t.Fatalf("expected skipped=1 and errors=[], got %+v", resp2)
	}

	// Bulk deny r3 + already-approved r2 (r2 skipped, r3 denied with note).
	denyBody, _ := json.Marshal(map[string]any{
		"action": "deny",
		"ids":    []int64{r2.ID, r3.ID},
		"note":   "Already scheduled separately",
	})
	rec3 := env.callBulk(t, env.ownerToken, "", string(denyBody))
	if rec3.Code != http.StatusOK {
		t.Fatalf("bulk deny status = %d: %s", rec3.Code, rec3.Body.String())
	}
	var resp3 struct {
		OK        bool     `json:"ok"`
		Processed int      `json:"processed"`
		Skipped   int      `json:"skipped"`
		Errors    []string `json:"errors"`
	}
	if err := json.Unmarshal(rec3.Body.Bytes(), &resp3); err != nil {
		t.Fatal(err)
	}
	if !resp3.OK || resp3.Processed != 1 || resp3.Skipped != 1 || len(resp3.Errors) != 0 {
		t.Fatalf("unexpected bulk deny result: %+v", resp3)
	}

	// Verify auto-add created both titles in library and persisted notes on requests.
	list, err := env.srv.requests.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[int64]requests.MediaRequest{}
	for _, item := range list {
		byID[item.ID] = item
	}
	if byID[r1.ID].Status != "approved" || !strings.Contains(byID[r1.ID].Notes, "Approved for weekend movie night") {
		t.Fatalf("r1 state/note mismatch: %+v", byID[r1.ID])
	}
	if byID[r2.ID].Status != "approved" {
		t.Fatalf("r2 state mismatch: %+v", byID[r2.ID])
	}
	if byID[r3.ID].Status != "denied" || !strings.Contains(byID[r3.ID].Notes, "Already scheduled separately") {
		t.Fatalf("r3 state/note mismatch: %+v", byID[r3.ID])
	}

	var movieCount, tvCount int
	_ = env.dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM titles WHERE media_type = 'movie' AND tmdb_id = ?", r1.TMDBID).Scan(&movieCount)
	_ = env.dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM titles WHERE media_type = 'tv' AND tmdb_id = ?", r2.TMDBID).Scan(&tvCount)
	if movieCount != 1 || tvCount != 1 {
		t.Fatalf("expected auto-added movie=1 tv=1, got movie=%d tv=%d", movieCount, tvCount)
	}

	// Verify 2 request.approved + 1 request.denied events were published cleanly.
	approvedEvents, deniedEvents := 0, 0
drainLoop:
	for {
		select {
		case ev := <-subCh:
			if ev.Type == "request.approved" {
				approvedEvents++
			} else if ev.Type == "request.denied" {
				deniedEvents++
			}
		default:
			break drainLoop
		}
	}
	if approvedEvents != 2 || deniedEvents != 1 {
		t.Fatalf("published events: approved=%d denied=%d, want 2 and 1", approvedEvents, deniedEvents)
	}
}

func TestBulkRequestsPlayableDecorationAndKidIsolation(t *testing.T) {
	env := newBulkTestEnv(t)
	ctx := context.Background()

	// Create 2 movies (1 playable, 1 missing) and 2 TV series (1 playable, 1 missing).
	playableMovie, err := env.srv.movies.AddMovie(ctx, movies.AddMovieInput{
		TMDBID: 4808,
		Title:  "Charade",
		Year:   1963,
		Slots:  []movies.SlotInput{{Label: "1080p", Profile: "1080p-direct", Edition: "Standard"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	missingMovie, err := env.srv.movies.AddMovie(ctx, movies.AddMovieInput{
		TMDBID: 3085,
		Title:  "His Girl Friday",
		Year:   1940,
		Slots:  []movies.SlotInput{{Label: "1080p", Profile: "1080p-direct", Edition: "Standard"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	playableTV, err := env.srv.tv.AddSeries(ctx, tv.AddSeriesInput{
		TMDBID:         90001,
		Title:          "Classic Mystery Theatre",
		Year:           1955,
		InitialSeasons: 1,
		EpsPerSeason:   3,
	})
	if err != nil {
		t.Fatal(err)
	}
	missingTV, err := env.srv.tv.AddSeries(ctx, tv.AddSeriesInput{
		TMDBID:         90002,
		Title:          "Unimported Drama",
		Year:           1960,
		InitialSeasons: 1,
		EpsPerSeason:   2,
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := env.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE slots SET status = 'available', file_path = 'Movies/Charade (1963)/Charade.mkv' WHERE id = ?", playableMovie.Slots[0].ID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE episodes SET status = 'available', file_path = 'TV/Classic Mystery Theatre/S01E01.mkv' WHERE title_id = ? AND season_number = 1 AND episode_number = 1", playableTV.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Allowlist ONLY playableMovie (4808) and missingTV (90002) for kid1; leave missingMovie (3085) and playableTV (90001) restricted.
	if _, err := env.authSvc.AddKidsAllowlist(ctx, env.kid.ID, "movie", 4808, "Charade", 1963, "", env.owner.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.authSvc.AddKidsAllowlist(ctx, env.kid.ID, "tv", 90002, "Unimported Drama", 1960, "", env.owner.ID); err != nil {
		t.Fatal(err)
	}

	makeBatch := func() []metadata.MovieSearchHit {
		return []metadata.MovieSearchHit{
			{TMDBID: 4808, MediaType: "movie", Title: "Charade"},
			{TMDBID: 3085, MediaType: "movie", Title: "His Girl Friday"},
			{TMDBID: 90001, MediaType: "tv", Title: "Classic Mystery Theatre"},
			{TMDBID: 90002, MediaType: "tv", Title: "Unimported Drama"},
			{TMDBID: 963, MediaType: "movie", Title: "Sherlock Jr."},
		}
	}

	// 1. Anonymous (nil user) fails closed: zero TitleID or Playable leaked.
	anonHits := makeBatch()
	env.srv.decorateHitsWithLibraryStatus(ctx, nil, anonHits)
	for _, h := range anonHits {
		if h.TitleID != 0 || h.Playable || h.RequestStatus != "" {
			t.Fatalf("anonymous leaked library status: %+v", h)
		}
	}

	// 2. Owner receives TitleID + Playable on all 4 tracked titles without RequestStatus forced to in_library.
	reqOwner := httptest.NewRequest(http.MethodGet, "/api/v1/discover/trending", nil)
	reqOwner = reqOwner.WithContext(auth.WithUser(ctx, &env.owner))
	gotOwner := env.srv.filterBlacklisted(reqOwner, makeBatch())
	ownerMap := map[int64]metadata.MovieSearchHit{}
	for _, h := range gotOwner {
		ownerMap[h.TMDBID] = h
	}
	if ownerMap[4808].TitleID != playableMovie.ID || !ownerMap[4808].Playable || ownerMap[4808].RequestStatus != "" {
		t.Fatalf("owner playableMovie mismatch: %+v", ownerMap[4808])
	}
	if ownerMap[3085].TitleID != missingMovie.ID || ownerMap[3085].Playable || ownerMap[3085].RequestStatus != "" {
		t.Fatalf("owner missingMovie mismatch: %+v", ownerMap[3085])
	}
	if ownerMap[90001].TitleID != playableTV.ID || !ownerMap[90001].Playable {
		t.Fatalf("owner playableTV mismatch: %+v", ownerMap[90001])
	}
	if ownerMap[90002].TitleID != missingTV.ID || ownerMap[90002].Playable {
		t.Fatalf("owner missingTV mismatch: %+v", ownerMap[90002])
	}
	if ownerMap[963].TitleID != 0 || ownerMap[963].Playable {
		t.Fatalf("owner untracked movie mismatch: %+v", ownerMap[963])
	}

	// 3. Member receives TitleID + Playable AND RequestStatus == "in_library" on tracked titles.
	reqMember := httptest.NewRequest(http.MethodGet, "/api/v1/discover/trending", nil)
	reqMember = reqMember.WithContext(auth.WithUser(ctx, &env.member))
	gotMember := env.srv.filterBlacklisted(reqMember, makeBatch())
	memberMap := map[int64]metadata.MovieSearchHit{}
	for _, h := range gotMember {
		memberMap[h.TMDBID] = h
	}
	if memberMap[4808].TitleID != playableMovie.ID || !memberMap[4808].Playable || memberMap[4808].RequestStatus != "in_library" {
		t.Fatalf("member playableMovie mismatch: %+v", memberMap[4808])
	}
	if memberMap[3085].TitleID != missingMovie.ID || memberMap[3085].Playable || memberMap[3085].RequestStatus != "in_library" {
		t.Fatalf("member missingMovie mismatch: %+v", memberMap[3085])
	}
	if memberMap[963].TitleID != 0 || memberMap[963].Playable || memberMap[963].RequestStatus != "" {
		t.Fatalf("member untracked movie mismatch: %+v", memberMap[963])
	}

	// 4. Kid allowlist isolation: even if decorateHitsWithLibraryStatus is called directly with restricted titles,
	// ONLY allowlisted titles (4808, 90002) receive TitleID / Playable / RequestStatus.
	kidDirect := makeBatch()
	env.srv.decorateHitsWithLibraryStatus(ctx, &env.kid, kidDirect)
	kidMap := map[int64]metadata.MovieSearchHit{}
	for _, h := range kidDirect {
		kidMap[h.TMDBID] = h
	}
	if kidMap[4808].TitleID != playableMovie.ID || !kidMap[4808].Playable || kidMap[4808].RequestStatus != "in_library" {
		t.Fatalf("kid allowlisted playableMovie mismatch: %+v", kidMap[4808])
	}
	if kidMap[90002].TitleID != missingTV.ID || kidMap[90002].Playable || kidMap[90002].RequestStatus != "in_library" {
		t.Fatalf("kid allowlisted missingTV mismatch: %+v", kidMap[90002])
	}
	for _, restrictedID := range []int64{3085, 90001} {
		if kidMap[restrictedID].TitleID != 0 || kidMap[restrictedID].Playable || kidMap[restrictedID].RequestStatus != "" {
			t.Fatalf("kid leaked restricted library title %d: %+v", restrictedID, kidMap[restrictedID])
		}
	}

	// Also verify HTTP kid Discover endpoint returns title_id + playable via kidAllowlistPage.
	kidHTTPReq := httptest.NewRequest(http.MethodGet, "/api/v1/discover/trending", nil)
	kidHTTPReq.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: env.kidToken})
	kidHTTPRec := httptest.NewRecorder()
	env.srv.Handler().ServeHTTP(kidHTTPRec, kidHTTPReq)
	if kidHTTPRec.Code != http.StatusOK {
		t.Fatalf("kid GET /api/v1/discover/trending = %d: %s", kidHTTPRec.Code, kidHTTPRec.Body.String())
	}
	var kidPayload struct {
		Items []metadata.MovieSearchHit `json:"items"`
	}
	if err := json.Unmarshal(kidHTTPRec.Body.Bytes(), &kidPayload); err != nil {
		t.Fatal(err)
	}
	if len(kidPayload.Items) != 2 {
		t.Fatalf("expected 2 kid allowlist items, got %+v", kidPayload.Items)
	}
}

func TestBulkRequestsServerDoctorPipelineIntegration(t *testing.T) {
	env := newBulkTestEnv(t)
	ctx := context.Background()

	// Enable torrent + usenet workspace and VPN kill-switch (unhealthy by default) + seed a >24h stuck download.
	settingsBody := bytes.NewBufferString(`{"download_mode":"both","stack_mode":"vibarr"}`)
	setReq := httptest.NewRequest(http.MethodPatch, "/api/v1/settings", settingsBody)
	setReq.Header.Set("Content-Type", "application/json")
	setReq.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: env.ownerToken})
	setRec := httptest.NewRecorder()
	env.srv.Handler().ServeHTTP(setRec, setReq)
	if setRec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/v1/settings = %d: %s", setRec.Code, setRec.Body.String())
	}

	vpnReq := httptest.NewRequest(http.MethodPatch, "/api/v1/vpn/config", strings.NewReader(`{"kill_switch_enabled":true}`))
	vpnReq.Header.Set("Content-Type", "application/json")
	vpnReq.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: env.ownerToken})
	vpnRec := httptest.NewRecorder()
	env.srv.Handler().ServeHTTP(vpnRec, vpnReq)
	if vpnRec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/v1/vpn/config = %d: %s", vpnRec.Code, vpnRec.Body.String())
	}

	old := time.Now().UTC().Add(-48 * time.Hour).Format(time.RFC3339Nano)
	if _, err := env.dbm.Main.ExecContext(ctx,
		`INSERT INTO downloads (release_title, protocol, state, created_at, updated_at) VALUES ('Charade.1963.1080p', 'usenet', 'completed', ?, ?)`,
		old, old,
	); err != nil {
		t.Fatal(err)
	}

	docReq := httptest.NewRequest(http.MethodGet, "/api/v1/system/doctor", nil)
	docReq.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: env.ownerToken})
	docRec := httptest.NewRecorder()
	env.srv.Handler().ServeHTTP(docRec, docReq)
	if docRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/system/doctor = %d: %s", docRec.Code, docRec.Body.String())
	}

	var rep diagnostics.DoctorReport
	if err := json.Unmarshal(docRec.Body.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	byName := map[string]diagnostics.CheckResult{}
	for _, c := range rep.Checks {
		byName[c.Name] = c
	}

	wantChecks := []struct {
		name   string
		status string
		action string
	}{
		{"Indexers Readiness", "warn", "open_indexers"},
		{"Downloader Readiness", "warn", "open_clients"},
		{"Torrent VPN Guard", "error", "open_vpn"},
		{"Backup Freshness", "warn", "open_backups"},
		{"Stuck & Failed Downloads", "warn", "open_queue"},
	}
	for _, w := range wantChecks {
		got, ok := byName[w.name]
		if !ok {
			t.Fatalf("missing check %q in doctor report: %+v", w.name, rep.Checks)
		}
		if got.Status != w.status || got.Action != w.action {
			t.Fatalf("%s: got status=%q action=%q detail=%q, want status=%q action=%q",
				w.name, got.Status, got.Action, got.Detail, w.status, w.action)
		}
	}

	// Create a fresh backup in BackupsDir() -> Backup Freshness flips to ok!
	if err := os.MkdirAll(env.srv.cfg.BackupsDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(env.srv.cfg.BackupsDir(), "vibarr_manual_"+strconv.FormatInt(time.Now().Unix(), 10)+".db"), []byte("backup"), 0o600); err != nil {
		t.Fatal(err)
	}
	rep2 := env.srv.runDoctor(ctx)
	for _, c := range rep2.Checks {
		if c.Name == "Backup Freshness" && c.Status != "ok" {
			t.Fatalf("expected Backup Freshness ok after creating .db backup, got %+v", c)
		}
	}
}
