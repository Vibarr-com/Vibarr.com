package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/api"
	"github.com/vibarr/vibarr/internal/hunt"
	"github.com/vibarr/vibarr/internal/ondemand"
	"github.com/vibarr/vibarr/internal/player"
)

func decodeMap(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal %q: %v", string(raw), err)
	}
	return m
}

func TestOnDemandPermissionsLibraryFirstVPNWarningAndCoolOff(t *testing.T) {
	h := newExchangeHarness(t, "owneradmin", "OwnerPass123!")
	ctx := context.Background()

	// Create a member account via REST API — default can_stream_ondemand MUST be false.
	resp, raw := h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/users", map[string]any{
		"username": "guestmember",
		"password": "MemberPass123!",
		"role":     "member",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/v1/users = %d %s", resp.StatusCode, string(raw))
	}
	memberBody := decodeMap(t, raw)
	if memberBody["can_stream_ondemand"] == true {
		t.Fatalf("expected new member can_stream_ondemand=false by default, got %v", memberBody)
	}
	memberID := int64(memberBody["id"].(float64))

	// Log in as the member to get a real session cookie.
	loginResp, loginRaw := h.doJSON(t, nil, http.MethodPost, "/api/v1/auth/login", map[string]any{
		"username": "guestmember",
		"password": "MemberPass123!",
	})
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("member login = %d %s", loginResp.StatusCode, string(loginRaw))
	}
	var memberCookie *http.Cookie
	for _, c := range loginResp.Cookies() {
		if c.Name == "vibarr_session" {
			memberCookie = c
			break
		}
	}
	if memberCookie == nil {
		t.Fatal("missing vibarr_session cookie on member login")
	}

	// 1. Library-first invariant: cannot attach a stream source to a movie not in the Library.
	resp, _ = h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/ondemand/sources", map[string]any{
		"media_type":    "movie",
		"title_id":      99999,
		"protocol":      "torrent",
		"release_title": "Missing.Library.Movie",
		"source_uri":    "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 when attaching source to non-library title, got %d", resp.StatusCode)
	}

	// Add a real movie to the Library.
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var titleID int64
	if err := h.dbm.Main.QueryRowContext(ctx, `
		INSERT INTO titles (media_type, tmdb_id, title, year, monitored, created_at, updated_at)
		VALUES ('movie', 10378, 'Big Buck Bunny', 2008, 1, ?, ?) RETURNING id
	`, now, now).Scan(&titleID); err != nil {
		t.Fatalf("insert movie: %v", err)
	}

	// Attach a torrent stream source to the Library movie and probe it.
	resp, raw = h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/ondemand/sources", map[string]any{
		"media_type":    "movie",
		"title_id":      titleID,
		"protocol":      "torrent",
		"release_title": "Big.Buck.Bunny.2008.1080p",
		"source_uri":    "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567&dn=Big_Buck_Bunny.mp4",
		"probe_now":     true,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/v1/ondemand/sources = %d %s", resp.StatusCode, string(raw))
	}
	createdBody := decodeMap(t, raw)
	srcObj := createdBody["source"].(map[string]any)
	sourceID := int64(srcObj["id"].(float64))

	// 2. Member without can_stream_ondemand MUST be forbidden from playing on demand.
	resp, _ = h.doJSON(t, memberCookie, http.MethodPost, "/api/v1/ondemand/play", map[string]any{
		"source_id": sourceID,
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for member with can_stream_ondemand=false, got %d", resp.StatusCode)
	}

	// Admin turns ON can_stream_ondemand for this member via REST API.
	resp, raw = h.doJSON(t, h.ownerCookie, http.MethodPatch, fmt.Sprintf("/api/v1/users/%d", memberID), map[string]any{
		"can_stream_ondemand": true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH /api/v1/users/%d = %d %s", memberID, resp.StatusCode, string(raw))
	}

	// 3. With no VPN active (and Kill-Switch off), non-owner members/guests are fail-closed blocked (409)
	// from un-VPN'd torrents so they never expose the server's home IP, while the owner gets vpn_warning_required=true.
	resp, raw = h.doJSON(t, memberCookie, http.MethodPost, "/api/v1/ondemand/play", map[string]any{
		"source_id": sourceID,
	})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 fail-closed block for member on un-VPN torrent, got %d %s", resp.StatusCode, string(raw))
	}

	resp, raw = h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/ondemand/play", map[string]any{
		"source_id": sourceID,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 vpn_warning_required for owner, got %d %s", resp.StatusCode, string(raw))
	}
	playBody := decodeMap(t, raw)
	if warn, _ := playBody["vpn_warning_required"].(bool); !warn {
		t.Fatalf("expected vpn_warning_required=true when streaming torrent without VPN, got %v", playBody)
	}

	// Member persists "Don't show this warning again".
	resp, raw = h.doJSON(t, memberCookie, http.MethodPost, "/api/v1/ondemand/vpn-warning-pref", map[string]any{
		"dismissed": true,
	})
	if resp.StatusCode != http.StatusOK || decodeMap(t, raw)["vpn_warn_dismissed"] != true {
		t.Fatalf("POST vpn-warning-pref = %d %s", resp.StatusCode, string(raw))
	}

	// Verify /api/v1/ondemand/status reflects permission & dismissed preference.
	resp, raw = h.doJSON(t, memberCookie, http.MethodGet, "/api/v1/ondemand/status", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/ondemand/status = %d %s", resp.StatusCode, string(raw))
	}
	stBody := decodeMap(t, raw)
	if stBody["can_stream_ondemand"] != true || stBody["vpn_warn_dismissed"] != true {
		t.Fatalf("unexpected member ondemand status: %v", stBody)
	}

	// 4. Setting delivery_mode='download' cleanly disables on-demand playback.
	resp, raw = h.doJSON(t, h.ownerCookie, http.MethodPatch, "/api/v1/settings", map[string]any{
		"delivery_mode": "download",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH delivery_mode=download = %d %s", resp.StatusCode, string(raw))
	}
	resp, _ = h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/ondemand/play", map[string]any{
		"source_id": sourceID,
	})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 when delivery_mode=download, got %d", resp.StatusCode)
	}

	// 5. External IP cool-off policy GET/PUT persistence.
	resp, raw = h.doJSON(t, h.ownerCookie, http.MethodPut, "/api/v1/security/external-cooloff", map[string]any{
		"enabled":              true,
		"max_requests_per_min": 15,
		"cooloff_seconds":      120,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT external-cooloff = %d %s", resp.StatusCode, string(raw))
	}
	coolBody := decodeMap(t, raw)
	pol := coolBody["policy"].(map[string]any)
	if pol["max_requests_per_min"] != float64(15) || pol["cooloff_seconds"] != float64(120) {
		t.Fatalf("unexpected saved cooloff policy: %v", pol)
	}
}

func TestPlayerLibraryOnDemandCatalogAndDiscover(t *testing.T) {
	h := newExchangeHarness(t, "owneradmin", "OwnerPass123!")

	resp, raw := h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/users", map[string]any{
		"username": "streamviewer",
		"password": "ViewerPass123!",
		"role":     "member",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/v1/users = %d %s", resp.StatusCode, string(raw))
	}
	memberID := int64(decodeMap(t, raw)["id"].(float64))

	loginResp, loginRaw := h.doJSON(t, nil, http.MethodPost, "/api/v1/auth/login", map[string]any{
		"username": "streamviewer",
		"password": "ViewerPass123!",
	})
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("member login = %d %s", loginResp.StatusCode, string(loginRaw))
	}
	var memberCookie *http.Cookie
	for _, c := range loginResp.Cookies() {
		if c.Name == "vibarr_session" {
			memberCookie = c
		}
	}
	if memberCookie == nil {
		t.Fatalf("missing member session cookie")
	}

	// Switch to Zero Storage (ondemand) mode.
	resp, raw = h.doJSON(t, h.ownerCookie, http.MethodPatch, "/api/v1/settings", map[string]any{
		"delivery_mode": "ondemand",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH delivery_mode=ondemand = %d %s", resp.StatusCode, string(raw))
	}

	// Add a TV series with 1 season of 3 episodes (no files on disk).
	resp, raw = h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/tv", map[string]any{
		"title":           "Example Show",
		"year":            2026,
		"initial_seasons": 1,
		"eps_per_season":  3,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/v1/tv = %d %s", resp.StatusCode, string(raw))
	}
	tvBody := decodeMap(t, raw)
	seriesID := int64(tvBody["id"].(float64))

	// Without a limit only the files are listed; the on-demand catalog comes in pages.
	_, raw = h.doJSON(t, h.ownerCookie, http.MethodGet, "/api/v1/player/library", nil)
	unpaged := decodeMap(t, raw)
	if cat, ok := unpaged["ondemand_catalog"].([]any); !ok || len(cat) != 0 || unpaged["can_stream_ondemand"] != true {
		t.Errorf("unpaged library = %s, want an empty on-demand list", raw)
	}

	// Owner sees the zero-storage TV show & episodes directly in Watch Library.
	resp, raw = h.doJSON(t, h.ownerCookie, http.MethodGet, "/api/v1/player/library?limit=50", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/player/library = %d %s", resp.StatusCode, string(raw))
	}
	pl := decodeMap(t, raw)
	if pl["delivery_mode"] != "ondemand" || pl["can_stream_ondemand"] != true {
		t.Fatalf("unexpected delivery metadata: %v %v", pl["delivery_mode"], pl["can_stream_ondemand"])
	}
	odCat, _ := pl["ondemand_catalog"].([]any)
	if len(odCat) != 1 {
		t.Fatalf("expected 1 title in ondemand_catalog, got %d (%s)", len(odCat), string(raw))
	}
	firstShow := odCat[0].(map[string]any)
	if int64(firstShow["title_id"].(float64)) != seriesID || firstShow["title"] != "Example Show" {
		t.Fatalf("unexpected show in ondemand_catalog: %v", firstShow)
	}
	eps, _ := firstShow["episodes"].([]any)
	if len(eps) != 3 {
		t.Fatalf("expected 3 episodes in ondemand_catalog show, got %d", len(eps))
	}
	ep1ID := int64(eps[0].(map[string]any)["episode_id"].(float64))

	// Member without can_stream_ondemand does NOT receive ondemand_catalog (fail-closed).
	resp, raw = h.doJSON(t, memberCookie, http.MethodGet, "/api/v1/player/library?limit=50", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("member GET /api/v1/player/library = %d %s", resp.StatusCode, string(raw))
	}
	memPL := decodeMap(t, raw)
	if memPL["can_stream_ondemand"] != false {
		t.Fatalf("expected member can_stream_ondemand=false, got %v", memPL["can_stream_ondemand"])
	}
	if memCat, _ := memPL["ondemand_catalog"].([]any); len(memCat) != 0 {
		t.Fatalf("expected empty ondemand_catalog for member without permission, got %d", len(memCat))
	}

	// Granting can_stream_ondemand unlocks ondemand_catalog for the member.
	resp, raw = h.doJSON(t, h.ownerCookie, http.MethodPatch, fmt.Sprintf("/api/v1/users/%d", memberID), map[string]any{
		"can_stream_ondemand": true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH user can_stream_ondemand=true = %d %s", resp.StatusCode, string(raw))
	}
	resp, raw = h.doJSON(t, memberCookie, http.MethodGet, "/api/v1/player/library?limit=50", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("member GET /api/v1/player/library after grant = %d %s", resp.StatusCode, string(raw))
	}
	memPL = decodeMap(t, raw)
	if memCat, _ := memPL["ondemand_catalog"].([]any); len(memCat) != 1 {
		t.Fatalf("expected 1 show in member ondemand_catalog after grant, got %d", len(memCat))
	}

	// Discover endpoint builds canonical S01E01 query and rejects titles not in library.
	resp, raw = h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/ondemand/discover", map[string]any{
		"media_type": "tv",
		"title_id":   seriesID,
		"episode_id": ep1ID,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/ondemand/discover = %d %s", resp.StatusCode, string(raw))
	}
	disc := decodeMap(t, raw)
	if disc["query"] != "Example Show S01E01" {
		t.Fatalf("expected discover query 'Example Show S01E01', got %v", disc["query"])
	}

	resp, _ = h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/ondemand/discover", map[string]any{
		"media_type": "tv",
		"title_id":   999999,
	})
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown library title in discover, got %d", resp.StatusCode)
	}

	// Switching to download-only hides ondemand_catalog even for owner.
	resp, raw = h.doJSON(t, h.ownerCookie, http.MethodPatch, "/api/v1/settings", map[string]any{
		"delivery_mode": "download",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH delivery_mode=download = %d %s", resp.StatusCode, string(raw))
	}
	resp, raw = h.doJSON(t, h.ownerCookie, http.MethodGet, "/api/v1/player/library?limit=50", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/player/library in download mode = %d %s", resp.StatusCode, string(raw))
	}
	dlPL := decodeMap(t, raw)
	if dlCat, _ := dlPL["ondemand_catalog"].([]any); len(dlCat) != 0 {
		t.Fatalf("expected empty ondemand_catalog in download mode, got %d", len(dlCat))
	}
}

func TestPlayerTitleShowcaseAndThemeAudio(t *testing.T) {
	h := newExchangeHarness(t, "owneradmin", "OwnerPass123!")

	resp, raw := h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/tv", map[string]any{
		"title":           "Showcase Demo Series",
		"year":            2026,
		"initial_seasons": 1,
		"eps_per_season":  2,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/v1/tv = %d %s", resp.StatusCode, string(raw))
	}
	seriesID := int64(decodeMap(t, raw)["id"].(float64))

	resp, raw = h.doJSON(t, h.ownerCookie, http.MethodGet, fmt.Sprintf("/api/v1/player/title-showcase?title_id=%d", seriesID), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/player/title-showcase = %d %s", resp.StatusCode, string(raw))
	}
	sc := decodeMap(t, raw)
	if sc["title"] != "Showcase Demo Series" || sc["media_type"] != "tv" {
		t.Fatalf("unexpected showcase response: %v", sc)
	}

	// Unknown title returns 404.
	resp, _ = h.doJSON(t, h.ownerCookie, http.MethodGet, "/api/v1/player/title-showcase?title_id=999999", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown showcase title, got %d", resp.StatusCode)
	}
	resp, _ = h.doJSON(t, h.ownerCookie, http.MethodGet, "/api/v1/player/theme-audio?title_id=999999", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown theme audio title, got %d", resp.StatusCode)
	}
}

func TestOnDemandIdentityFilterRejectsWrongAnimatedSeries(t *testing.T) {
	target := hunt.TargetIdentity{
		Kind:    hunt.TargetEpisode,
		Title:   "ted: the animated series",
		Year:    2026,
		Season:  1,
		Episode: 2,
	}
	if ok, reason := hunt.MatchIdentity("ted.the.animated.series.S01E02.1080p.AMZN.WEB-DL.DDP2.0", target); !ok {
		t.Fatalf("expected exact ted S01E02 release to match, got rejected: %s", reason)
	}
	wrong := []string{
		"Batman.The.Animated.Series.S01E02.Christmas.with.the.Joker.1080p.BluRay",
		"Superman.The.Animated.Series.S01E02.The.Last.Son.of.Krypton.1080p.WEB-DL",
		"Green.Lantern.The.Animated.Series.S01E02.Beware.My.Power.1080p.WEB-DL",
		"Mr.Bean.The.Animated.Series.S01E02.1080p.HMAX.WEB-DL",
		"ted.the.animated.series.S01E03.1080p.AMZN.WEB-DL",
	}
	for _, rel := range wrong {
		if ok, _ := hunt.MatchIdentity(rel, target); ok {
			t.Fatalf("expected wrong release %q to be rejected for ted S01E02", rel)
		}
	}
}

func TestScoreOnDemandReleasePlaybackFirstAndAutoPlayGuestBoundaries(t *testing.T) {
	cfg := ondemand.DefaultConfig()
	chromeCaps := player.ClientCaps{ContainerMP4: true, SupportsHEVC: false, IsAppleSafari: false}

	// 1. 1080p WEB-DL H.264 AAC/DDP should strongly outrank a giant 28 GB 4K TrueHD Remux in 1080p_fast mode.
	scFast, lblFast, rejFast := api.ScoreOnDemandRelease(
		"Show.Name.S01E01.1080p.AMZN.WEB-DL.DDP5.1.H.264-GRP",
		"usenet", "tv", 1400<<20, 0, false, cfg, false, chromeCaps,
	)
	scRemux, _, rejRemux := api.ScoreOnDemandRelease(
		"Show.Name.S01E01.2160p.UHD.BluRay.REMUX.TrueHD.Atmos.HEVC-GRP",
		"usenet", "tv", 18000<<20, 0, false, cfg, false, chromeCaps,
	)
	if rejFast || rejRemux {
		t.Fatalf("unexpected reject: fast=%v remux=%v", rejFast, rejRemux)
	}
	if scFast <= scRemux {
		t.Fatalf("expected 1080p WEB-DL H.264 (%d) to outrank giant 4K Remux (%d) in 1080p_fast", scFast, scRemux)
	}
	if lblFast != "1080P · 5.1" {
		t.Fatalf("unexpected viewer quality label: %q", lblFast)
	}

	// 1b. Pure English release must outrank DUAL and heavily outrank foreign-dubbed releases for English viewers.
	scEng, _, _ := api.ScoreOnDemandRelease("Ted.S01E02.1080p.AMZN.WEB-DL.DDP2.0.H.264-NTb", "usenet", "tv", 1400<<20, 0, false, cfg, false, chromeCaps)
	scDual, _, _ := api.ScoreOnDemandRelease("Ted.S01E02.1080p.AMZN.WEB-DL.DDP2.0.H.264.DUAL-BiOMA", "usenet", "tv", 1400<<20, 0, false, cfg, false, chromeCaps)
	scFrench, _, _ := api.ScoreOnDemandRelease("Ted.S01E02.FRENCH.1080p.AMZN.WEB-DL.DDP2.0.H.264-GRP", "usenet", "tv", 1400<<20, 0, false, cfg, false, chromeCaps)
	if !(scEng > scDual && scDual > scFrench) {
		t.Fatalf("expected English (%d) > DUAL (%d) > FRENCH dub (%d)", scEng, scDual, scFrench)
	}

	// 2. CAM and tiny fake files must be rejected outright.
	if _, _, rej := api.ScoreOnDemandRelease("Movie.2026.HDCAM.x264-BAD", "usenet", "movie", 1200<<20, 0, false, cfg, false, chromeCaps); !rej {
		t.Fatalf("expected CAM release rejected")
	}
	if _, _, rej := api.ScoreOnDemandRelease("Show.S01E01.1080p.WEB-DL.H264", "usenet", "tv", 15<<20, 0, false, cfg, false, chromeCaps); !rej {
		t.Fatalf("expected tiny 15MB fake episode rejected")
	}

	// 3. Auto-play endpoint fails closed for guests when only an un-VPN'd torrent exists (never leaks source/VPN details).
	h := newExchangeHarness(t, "owneradmin", "OwnerPass123!")
	resp, raw := h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/users", map[string]any{
		"username": "guestviewer",
		"password": "GuestPass123!",
		"role":     "member",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create guestviewer = %d %s", resp.StatusCode, string(raw))
	}
	guestID := int64(decodeMap(t, raw)["id"].(float64))
	resp, raw = h.doJSON(t, h.ownerCookie, http.MethodPatch, fmt.Sprintf("/api/v1/users/%d", guestID), map[string]any{
		"can_stream_ondemand": true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("grant guestviewer can_stream_ondemand = %d %s", resp.StatusCode, string(raw))
	}
	loginResp, loginRaw := h.doJSON(t, nil, http.MethodPost, "/api/v1/auth/login", map[string]any{
		"username": "guestviewer",
		"password": "GuestPass123!",
	})
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("guest login = %d %s", loginResp.StatusCode, string(loginRaw))
	}
	var guestCookie *http.Cookie
	for _, c := range loginResp.Cookies() {
		if c.Name == "vibarr_session" {
			guestCookie = c
		}
	}

	resp, raw = h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/movies", map[string]any{
		"title": "Ocean Demo",
		"year":  2026,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("add movie = %d %s", resp.StatusCode, string(raw))
	}
	movieID := int64(decodeMap(t, raw)["id"].(float64))

	resp, raw = h.doJSON(t, h.ownerCookie, http.MethodPost, "/api/v1/ondemand/sources", map[string]any{
		"media_type":    "movie",
		"title_id":      movieID,
		"protocol":      "torrent",
		"release_title": "Ocean.Demo.2026.1080p.WEB-DL.H264-GRP",
		"source_uri":    "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
		"probe_now":     false,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("attach torrent = %d %s", resp.StatusCode, string(raw))
	}

	// Guest auto-play without VPN skips torrent cleanly and returns viewer-safe 404 (no VPN IP/source leak).
	resp, raw = h.doJSON(t, guestCookie, http.MethodPost, "/api/v1/ondemand/auto-play", map[string]any{
		"media_type": "movie",
		"title_id":   movieID,
	})
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected guest auto-play without VPN to return 404, got %d %s", resp.StatusCode, string(raw))
	}
	if body := string(raw); len(body) == 0 || containsAny(body, "magnet:", "NZBGeek", "0123456789abcdef", "vpn") {
		t.Fatalf("guest auto-play response leaked internal fields: %s", body)
	}
}

func TestScoreOnDemandReleasePrefersCleanWEBDLOverAraSubAndRegionalRips(t *testing.T) {
	cfg := ondemand.DefaultConfig()
	caps := player.ClientCaps{ContainerMP4: true, SupportsHLS: true, IsAppleSafari: true, PreferredAudioLang: "en"}

	cleanScore, _, cleanReject := api.ScoreOnDemandRelease(
		"Show.Name.S01E07.1080p.AMZN.WEB-DL.DDP5.1.H.264-NTb",
		"usenet", "tv", 2400<<20, 0, false, cfg, false, caps,
	)
	araScore, _, araReject := api.ScoreOnDemandRelease(
		"Show.Name.S01E07.1080p.TOD.WEB-DL.AAC2.0.H.264.AraSub-GRP",
		"usenet", "tv", 1900<<20, 0, false, cfg, false, caps,
	)
	if cleanReject || araReject {
		t.Fatalf("unexpected reject clean=%v ara=%v", cleanReject, araReject)
	}
	if cleanScore <= araScore {
		t.Fatalf("expected clean AMZN DDP5.1 (%d) to strictly outrank TOD AraSub (%d)", cleanScore, araScore)
	}
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
	}
	return false
}
