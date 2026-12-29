package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/api"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/hunt"
	"github.com/vibarr/vibarr/internal/jobs"
)

func startFakeIndexerRSS(t *testing.T, itemsXML string) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		_, _ = fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><rss><channel>%s</channel></rss>`, itemsXML)
	}))
	t.Cleanup(ts.Close)
	return ts
}

func TestLibraryHuntRoutesOwnerOnlyAndNoConflict(t *testing.T) {
	srv, _, _, ownerCookie, memberCookie, kidCookie, _ := setupMCPRBACServer(t)
	h := srv.Handler()

	routes := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPatch, "/api/v1/titles/1/monitored", `{"monitored":false}`},
		{http.MethodDelete, "/api/v1/movies/1/slots/1", ``},
		{http.MethodPost, "/api/v1/movies/1/search", `{}`},
		{http.MethodPost, "/api/v1/movies/1/grab", `{"candidate_id":"abc","slot_id":1}`},
		{http.MethodPost, "/api/v1/tv/1/episodes/1/search", `{}`},
		{http.MethodPost, "/api/v1/tv/1/episodes/1/grab", `{"candidate_id":"abc"}`},
	}

	for _, rt := range routes {
		// Unauthenticated -> 401
		req0 := httptest.NewRequest(rt.method, rt.path, strings.NewReader(rt.body))
		rec0 := httptest.NewRecorder()
		h.ServeHTTP(rec0, req0)
		if rec0.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s unauth: got %d want 401", rt.method, rt.path, rec0.Code)
		}
		// Member & Kid -> 403
		for _, ck := range []*http.Cookie{memberCookie, kidCookie} {
			req := httptest.NewRequest(rt.method, rt.path, strings.NewReader(rt.body))
			req.AddCookie(ck)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("%s %s non-owner: got %d want 403", rt.method, rt.path, rec.Code)
			}
		}
	}

	// Verify GET /api/v1/movies/search (metadata search) does not conflict with POST /api/v1/movies/{id}/search.
	getSearch := httptest.NewRequest(http.MethodGet, "/api/v1/movies/search?q=Dune", nil)
	getSearch.AddCookie(ownerCookie)
	getRec := httptest.NewRecorder()
	h.ServeHTTP(getRec, getSearch)
	if getRec.Code == http.StatusNotFound || getRec.Code == http.StatusMethodNotAllowed {
		t.Fatalf("GET /api/v1/movies/search conflicted with hunt route: status=%d", getRec.Code)
	}

	// Cross-origin grab blocked by CSRF protection -> 403.
	csrfReq := httptest.NewRequest(http.MethodPost, "/api/v1/movies/1/grab", strings.NewReader(`{"candidate_id":"x","slot_id":1}`))
	csrfReq.AddCookie(ownerCookie)
	csrfReq.Header.Set("Sec-Fetch-Site", "cross-site")
	csrfRec := httptest.NewRecorder()
	h.ServeHTTP(csrfRec, csrfReq)
	if csrfRec.Code != http.StatusForbidden {
		t.Fatalf("cross-site grab should be blocked with 403, got %d", csrfRec.Code)
	}
}

func TestLibraryHuntMovieAndEpisodeE2EAndVPNKillSwitch(t *testing.T) {
	srv, _, dbm, ownerCookie, _, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()

	// Seed a fake Newznab + fake Torznab indexer.
	nzbFeed := startFakeIndexerRSS(t, `
		<item>
			<title>Dune.2021.1080p.WEB-DL.H265.HEVC-NZB</title>
			<link>https://nzb.local/get?id=1&amp;apikey=SECRET_NZB_KEY</link>
			<pubDate>Fri, 11 Dec 2026 01:00:00 +0000</pubDate>
			<enclosure length="5368709120" type="application/x-nzb"/>
		</item>
		<item>
			<title>Severance.S01E02.1080p.WEB-DL.H265.HEVC-NZB</title>
			<link>https://nzb.local/get?id=2&amp;apikey=SECRET_NZB_KEY</link>
			<pubDate>Fri, 11 Dec 2026 01:00:00 +0000</pubDate>
			<enclosure length="1610612736" type="application/x-nzb"/>
		</item>
	`)
	torFeed := startFakeIndexerRSS(t, `
		<item>
			<title>Dune.2021.1080p.WEB-DL.H265.HEVC-TOR</title>
			<link>https://tor.local/get?id=9&amp;apikey=SECRET_TOR_KEY</link>
			<pubDate>Fri, 11 Dec 2026 01:00:00 +0000</pubDate>
			<enclosure length="5368709120" type="application/x-bittorrent"/>
		</item>
	`)

	addIdx := func(name, proto, url string) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/indexers",
			strings.NewReader(fmt.Sprintf(`{"name":%q,"protocol":%q,"base_url":%q,"api_key":"k"}`, name, proto, url)))
		req.AddCookie(ownerCookie)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("add indexer %s: %d %s", name, rec.Code, rec.Body.String())
		}
	}
	addIdx("GeekMock", "newznab", nzbFeed.URL)
	addIdx("TorMock", "torznab", torFeed.URL)

	// 1. Add Movie
	addMov := httptest.NewRequest(http.MethodPost, "/api/v1/movies",
		strings.NewReader(`{"title":"Dune","year":2021,"slots":[{"label":"1080p","profile":"1080p-direct"}]}`))
	addMov.AddCookie(ownerCookie)
	movRec := httptest.NewRecorder()
	h.ServeHTTP(movRec, addMov)
	if movRec.Code != http.StatusCreated {
		t.Fatalf("add movie: %d %s", movRec.Code, movRec.Body.String())
	}
	var mov struct {
		ID    int64 `json:"id"`
		Slots []struct {
			ID int64 `json:"id"`
		} `json:"slots"`
	}
	_ = json.Unmarshal(movRec.Body.Bytes(), &mov)
	slotID := mov.Slots[0].ID

	// Delete last slot -> 409 last_slot
	delLast := httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/api/v1/movies/%d/slots/%d", mov.ID, slotID), nil)
	delLast.AddCookie(ownerCookie)
	delLastRec := httptest.NewRecorder()
	h.ServeHTTP(delLastRec, delLast)
	if delLastRec.Code != http.StatusConflict || !strings.Contains(delLastRec.Body.String(), "last_slot") {
		t.Fatalf("delete last slot: got %d %s, want 409 last_slot", delLastRec.Code, delLastRec.Body.String())
	}

	// PATCH monitored: empty body -> 400; valid -> 200; unknown id -> 404
	badMon := httptest.NewRequest(http.MethodPatch, fmt.Sprintf("/api/v1/titles/%d/monitored", mov.ID), strings.NewReader(`{}`))
	badMon.AddCookie(ownerCookie)
	badMonRec := httptest.NewRecorder()
	h.ServeHTTP(badMonRec, badMon)
	if badMonRec.Code != http.StatusBadRequest {
		t.Fatalf("empty monitored body: got %d want 400", badMonRec.Code)
	}
	okMon := httptest.NewRequest(http.MethodPatch, fmt.Sprintf("/api/v1/titles/%d/monitored", mov.ID), strings.NewReader(`{"monitored":false}`))
	okMon.AddCookie(ownerCookie)
	okMonRec := httptest.NewRecorder()
	h.ServeHTTP(okMonRec, okMon)
	if okMonRec.Code != http.StatusOK || !strings.Contains(okMonRec.Body.String(), `"monitored":false`) {
		t.Fatalf("PATCH monitored: %d %s", okMonRec.Code, okMonRec.Body.String())
	}
	notFoundMon := httptest.NewRequest(http.MethodPatch, "/api/v1/titles/99999/monitored", strings.NewReader(`{"monitored":true}`))
	notFoundMon.AddCookie(ownerCookie)
	notFoundMonRec := httptest.NewRecorder()
	h.ServeHTTP(notFoundMonRec, notFoundMon)
	if notFoundMonRec.Code != http.StatusNotFound {
		t.Fatalf("unknown title monitored: got %d want 404", notFoundMonRec.Code)
	}

	// PUT pin returns pinned_at and GET /movies shows pinned=true
	pinReq := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/api/v1/titles/%d/pin", mov.ID), strings.NewReader(`{"pinned":true}`))
	pinReq.AddCookie(ownerCookie)
	pinRec := httptest.NewRecorder()
	h.ServeHTTP(pinRec, pinReq)
	if pinRec.Code != http.StatusOK || !strings.Contains(pinRec.Body.String(), `"pinned_at":"20`) {
		t.Fatalf("PUT pin: %d %s", pinRec.Code, pinRec.Body.String())
	}

	// 2. Movie Interactive Search -> links/API keys must NEVER appear in response JSON!
	srchReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/movies/%d/search", mov.ID),
		strings.NewReader(fmt.Sprintf(`{"slot_id":%d}`, slotID)))
	srchReq.AddCookie(ownerCookie)
	srchRec := httptest.NewRecorder()
	h.ServeHTTP(srchRec, srchReq)
	if srchRec.Code != http.StatusOK {
		t.Fatalf("movie search: %d %s", srchRec.Code, srchRec.Body.String())
	}
	if strings.Contains(srchRec.Body.String(), "SECRET_NZB_KEY") || strings.Contains(srchRec.Body.String(), "SECRET_TOR_KEY") {
		t.Fatalf("indexer API key leaked in search JSON: %s", srchRec.Body.String())
	}

	var srchOut struct {
		Candidates []struct {
			ID           string `json:"candidate_id"`
			ReleaseTitle string `json:"release_title"`
			Protocol     string `json:"protocol"`
		} `json:"candidates"`
	}
	_ = json.Unmarshal(srchRec.Body.Bytes(), &srchOut)
	var nzbCand, torCand string
	for _, c := range srchOut.Candidates {
		if c.Protocol == "usenet" && strings.Contains(c.ReleaseTitle, "Dune") {
			nzbCand = c.ID
		}
		if c.Protocol == "torrent" && strings.Contains(c.ReleaseTitle, "Dune") {
			torCand = c.ID
		}
	}
	if nzbCand == "" || torCand == "" {
		t.Fatalf("expected both usenet & torrent candidates, got %+v", srchOut.Candidates)
	}

	// Missing slot_id on movie grab -> 400
	noSlot := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/movies/%d/grab", mov.ID),
		strings.NewReader(fmt.Sprintf(`{"candidate_id":%q}`, nzbCand)))
	noSlot.AddCookie(ownerCookie)
	noSlotRec := httptest.NewRecorder()
	h.ServeHTTP(noSlotRec, noSlot)
	if noSlotRec.Code != http.StatusBadRequest {
		t.Fatalf("movie grab without slot_id: got %d want 400", noSlotRec.Code)
	}

	// Enable VPN kill-switch with unreachable Gluetun -> torrent grab returns 503 vpn_kill_switch + Retry-After: 30
	vpnPatch := httptest.NewRequest(http.MethodPatch, "/api/v1/vpn/config",
		strings.NewReader(`{"kill_switch_enabled":true,"gluetun_control_url":"http://127.0.0.1:1","fail_closed_on_probe_error":true}`))
	vpnPatch.AddCookie(ownerCookie)
	vpnPatchRec := httptest.NewRecorder()
	h.ServeHTTP(vpnPatchRec, vpnPatch)
	if vpnPatchRec.Code != http.StatusOK {
		t.Fatalf("enable vpn kill switch: %d %s", vpnPatchRec.Code, vpnPatchRec.Body.String())
	}

	torGrab := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/movies/%d/grab", mov.ID),
		strings.NewReader(fmt.Sprintf(`{"candidate_id":%q,"slot_id":%d}`, torCand, slotID)))
	torGrab.AddCookie(ownerCookie)
	torGrabRec := httptest.NewRecorder()
	h.ServeHTTP(torGrabRec, torGrab)
	if torGrabRec.Code != http.StatusServiceUnavailable || !strings.Contains(torGrabRec.Body.String(), `"vpn_kill_switch"`) || torGrabRec.Header().Get("Retry-After") != "30" {
		t.Fatalf("expected 503 vpn_kill_switch with Retry-After=30, got %d hdr=%q body=%s",
			torGrabRec.Code, torGrabRec.Header().Get("Retry-After"), torGrabRec.Body.String())
	}

	// Grab Usenet candidate while passing spoofed link & release_title -> server MUST ignore spoofed fields!
	grabReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/movies/%d/grab", mov.ID),
		strings.NewReader(fmt.Sprintf(`{"candidate_id":%q,"slot_id":%d,"link":"http://evil.invalid","release_title":"EVIL.SPOOF"}`, nzbCand, slotID)))
	grabReq.AddCookie(ownerCookie)
	grabRec := httptest.NewRecorder()
	h.ServeHTTP(grabRec, grabReq)
	if grabRec.Code != http.StatusCreated {
		t.Fatalf("movie grab: %d %s", grabRec.Code, grabRec.Body.String())
	}
	if strings.Contains(grabRec.Body.String(), "EVIL.SPOOF") || !strings.Contains(grabRec.Body.String(), "Dune.2021.1080p.WEB-DL.H265.HEVC-NZB") {
		t.Fatalf("grab did not use server-side cached title: %s", grabRec.Body.String())
	}

	// GET /movies reflects pinned=true, monitored=false, slot status=grabbed
	listMov := httptest.NewRequest(http.MethodGet, "/api/v1/movies", nil)
	listMov.AddCookie(ownerCookie)
	listMovRec := httptest.NewRecorder()
	h.ServeHTTP(listMovRec, listMov)
	if !strings.Contains(listMovRec.Body.String(), `"pinned":true`) || !strings.Contains(listMovRec.Body.String(), `"status":"grabbed"`) {
		t.Fatalf("GET /movies missing updated pin/grabbed state: %s", listMovRec.Body.String())
	}

	// Verify download.grabbed event persisted in activity.db
	var grabbedEvents int
	_ = dbm.Activity.QueryRow("SELECT COUNT(*) FROM events WHERE type = 'download.grabbed'").Scan(&grabbedEvents)
	if grabbedEvents < 1 {
		t.Fatalf("expected download.grabbed event in activity.db, got %d", grabbedEvents)
	}

	// 3. Episode Search + Grab E2E
	addTV := httptest.NewRequest(http.MethodPost, "/api/v1/tv",
		strings.NewReader(`{"title":"Severance","year":2022,"initial_seasons":1,"eps_per_season":2}`))
	addTV.AddCookie(ownerCookie)
	tvRec := httptest.NewRecorder()
	h.ServeHTTP(tvRec, addTV)
	if tvRec.Code != http.StatusCreated {
		t.Fatalf("add tv: %d %s", tvRec.Code, tvRec.Body.String())
	}
	var series struct {
		ID       int64 `json:"id"`
		Episodes []struct {
			ID int64 `json:"id"`
		} `json:"episodes"`
	}
	_ = json.Unmarshal(tvRec.Body.Bytes(), &series)
	epID := series.Episodes[1].ID

	epSrch := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/tv/%d/episodes/%d/search", series.ID, epID), strings.NewReader(`{}`))
	epSrch.AddCookie(ownerCookie)
	epSrchRec := httptest.NewRecorder()
	h.ServeHTTP(epSrchRec, epSrch)
	if epSrchRec.Code != http.StatusOK {
		t.Fatalf("episode search: %d %s", epSrchRec.Code, epSrchRec.Body.String())
	}
	var epOut struct {
		Candidates []struct {
			ID           string `json:"candidate_id"`
			ReleaseTitle string `json:"release_title"`
			Protocol     string `json:"protocol"`
		} `json:"candidates"`
	}
	_ = json.Unmarshal(epSrchRec.Body.Bytes(), &epOut)
	var epCand string
	for _, c := range epOut.Candidates {
		if c.Protocol == "usenet" && strings.Contains(c.ReleaseTitle, "Severance.S01E02") {
			epCand = c.ID
		}
	}
	if epCand == "" {
		t.Fatalf("expected Severance S01E02 candidate, got %+v", epOut.Candidates)
	}

	epGrab := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/tv/%d/episodes/%d/grab", series.ID, epID),
		strings.NewReader(fmt.Sprintf(`{"candidate_id":%q}`, epCand)))
	epGrab.AddCookie(ownerCookie)
	epGrabRec := httptest.NewRecorder()
	h.ServeHTTP(epGrabRec, epGrab)
	if epGrabRec.Code != http.StatusCreated || !strings.Contains(epGrabRec.Body.String(), `"episode_status":"grabbed"`) {
		t.Fatalf("episode grab: %d %s", epGrabRec.Code, epGrabRec.Body.String())
	}

	// Confirm cached torrent candidate remained in store after VPN block
	if srv.Hunt().Store().Len() == 0 {
		t.Fatal("expected cached torrent candidate still in store")
	}
}

func TestResetPurgesCandidateStore(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{Host: "127.0.0.1", Port: 9705, ConfigDir: dir, DevReset: true}
	dbm, err := db.Open(cfg.MainDBPath(), cfg.ActivityDBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	srv := api.NewServer(cfg, dbm, auth.NewService(dbm, 168), events.NewBus(dbm), jobs.NewQueue(dbm))
	_, _ = srv.Hunt().Store().PutSet(hunt.TargetMovieSlot, 1, []hunt.Candidate{{TitleID: 1, SlotID: 1, ReleaseTitle: "Cached.Release"}})
	if srv.Hunt().Store().Len() != 1 {
		t.Fatalf("expected 1 cached candidate, got %d", srv.Hunt().Store().Len())
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/dev-reset", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	req.Host = "127.0.0.1:9705"
	req = req.WithContext(context.Background())
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("dev-reset: %d %s", rec.Code, rec.Body.String())
	}
	if srv.Hunt().Store().Len() != 0 {
		t.Fatalf("expected candidate store purged after dev-reset, got len=%d", srv.Hunt().Store().Len())
	}
}

func TestMovieGrabClientPushFailed502RetryAndMCPGuard(t *testing.T) {
	srv, _, _, ownerCookie, _, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()

	// Seed indexer returning 1 Usenet release with secret apikey in link
	relSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><file poster="p" date="1" subject="sample.mkv (1/1)"><groups><group>alt.binaries.test</group></groups><segments><segment bytes="1" number="1">sample@example.invalid</segment></segments></file></nzb>`)
	}))
	t.Cleanup(relSrv.Close)
	nzbFeed := startFakeIndexerRSS(t, `
		<item>
			<title>Arrival.2016.1080p.WEB-DL.H265.HEVC-GRP</title>
			<link>`+relSrv.URL+`/get?id=77&amp;apikey=TOP_SECRET_IDX</link>
			<enclosure length="4294967296" type="application/x-nzb"/>
		</item>
	`)
	reqIdx := httptest.NewRequest(http.MethodPost, "/api/v1/indexers",
		strings.NewReader(fmt.Sprintf(`{"name":"Geek","protocol":"newznab","base_url":%q,"api_key":"k"}`, nzbFeed.URL)))
	reqIdx.AddCookie(ownerCookie)
	recIdx := httptest.NewRecorder()
	h.ServeHTTP(recIdx, reqIdx)
	if recIdx.Code != http.StatusCreated {
		t.Fatalf("add indexer: %d %s", recIdx.Code, recIdx.Body.String())
	}

	// A built-in Usenet provider whose Staging folder cannot be created turns the first grab down.
	api.HoldBuiltInUsenetForTest(t, srv.Downloads(), "Usenet-Main")
	api.BreakBuiltInUsenetStagingForTest(t, srv.Downloads())

	// Add movie & search
	reqMov := httptest.NewRequest(http.MethodPost, "/api/v1/movies",
		strings.NewReader(`{"title":"Arrival","year":2016,"slots":[{"label":"1080p","profile":"1080p-direct"}]}`))
	reqMov.AddCookie(ownerCookie)
	recMov := httptest.NewRecorder()
	h.ServeHTTP(recMov, reqMov)
	var mov struct {
		ID    int64 `json:"id"`
		Slots []struct {
			ID int64 `json:"id"`
		} `json:"slots"`
	}
	_ = json.Unmarshal(recMov.Body.Bytes(), &mov)

	reqSrch := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/movies/%d/search", mov.ID), strings.NewReader(`{}`))
	reqSrch.AddCookie(ownerCookie)
	recSrch := httptest.NewRecorder()
	h.ServeHTTP(recSrch, reqSrch)
	var srch struct {
		Candidates []struct {
			ID string `json:"candidate_id"`
		} `json:"candidates"`
	}
	_ = json.Unmarshal(recSrch.Body.Bytes(), &srch)
	if len(srch.Candidates) == 0 {
		t.Fatalf("expected candidates, got %s", recSrch.Body.String())
	}
	cid := srch.Candidates[0].ID

	// 1. Grab while the provider refuses -> 502 client_push_failed, zero secret leaks, candidate NOT consumed.
	grabBody := fmt.Sprintf(`{"candidate_id":%q,"slot_id":%d}`, cid, mov.Slots[0].ID)
	g1 := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/movies/%d/grab", mov.ID), strings.NewReader(grabBody))
	g1.AddCookie(ownerCookie)
	g1Rec := httptest.NewRecorder()
	h.ServeHTTP(g1Rec, g1)
	if g1Rec.Code != http.StatusBadGateway || !strings.Contains(g1Rec.Body.String(), `"client_push_failed"`) {
		t.Fatalf("expected 502 client_push_failed, got %d %s", g1Rec.Code, g1Rec.Body.String())
	}
	if strings.Contains(g1Rec.Body.String(), "provider-secret") || strings.Contains(g1Rec.Body.String(), "TOP_SECRET_IDX") {
		t.Fatalf("secret leaked in 502 response: %s", g1Rec.Body.String())
	}

	// 2. Fix Staging and retry with the EXACT SAME candidate_id -> 201 Created + dispatched=true + external_id.
	srv.Downloads().SetNativeStagingDir(t.TempDir())
	g2 := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/movies/%d/grab", mov.ID), strings.NewReader(grabBody))
	g2.AddCookie(ownerCookie)
	g2Rec := httptest.NewRecorder()
	h.ServeHTTP(g2Rec, g2)
	if g2Rec.Code != http.StatusCreated {
		t.Fatalf("retry grab failed: %d %s", g2Rec.Code, g2Rec.Body.String())
	}
	if !strings.Contains(g2Rec.Body.String(), `"dispatched":true`) || !strings.Contains(g2Rec.Body.String(), `"external_id":"vibarr_nzb_`) {
		t.Fatalf("expected dispatched=true + a built-in Usenet external_id, got %s", g2Rec.Body.String())
	}
	if strings.Contains(g2Rec.Body.String(), "provider-secret") || strings.Contains(g2Rec.Body.String(), "TOP_SECRET_IDX") {
		t.Fatalf("secret leaked in grab response: %s", g2Rec.Body.String())
	}

	// 3. Guard F9: MCP schedule_run_now MUST reject missing_hunt!
	scReq := httptest.NewRequest(http.MethodGet, "/api/v1/system/schedules", nil)
	scReq.AddCookie(ownerCookie)
	scRec := httptest.NewRecorder()
	h.ServeHTTP(scRec, scReq)
	var scheds []struct {
		ID   int64  `json:"id"`
		Task string `json:"task"`
	}
	_ = json.Unmarshal(scRec.Body.Bytes(), &scheds)
	var mhID int64
	for _, s := range scheds {
		if s.Task == "missing_hunt" {
			mhID = s.ID
		}
	}
	if mhID == 0 {
		t.Fatalf("expected missing_hunt in /system/schedules, got %+v", scheds)
	}
	mcpReq := httptest.NewRequest(http.MethodPost, "/api/v1/mcp",
		strings.NewReader(fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"schedule_run_now","arguments":{"schedule_id":%d}}}`, mhID)))
	mcpReq.Header.Set("Content-Type", "application/json")
	mcpReq.AddCookie(ownerCookie)
	mcpRec := httptest.NewRecorder()
	h.ServeHTTP(mcpRec, mcpReq)
	if mcpRec.Code != http.StatusOK || !strings.Contains(mcpRec.Body.String(), `"isError":true`) {
		t.Fatalf("expected MCP schedule_run_now to refuse missing_hunt with isError=true, got %d %s", mcpRec.Code, mcpRec.Body.String())
	}
}
