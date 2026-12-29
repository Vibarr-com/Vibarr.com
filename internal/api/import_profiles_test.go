package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/api"
)

func TestImportAndProfileRoutesOwnerOnly(t *testing.T) {
	srv, _, _, ownerCookie, memberCookie, kidCookie, _ := setupMCPRBACServer(t)
	h := srv.Handler()

	routes := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/api/v1/downloads/1/import", `{}`},
		{http.MethodPost, "/api/v1/downloads/import-sweep", ``},
		{http.MethodPost, "/api/v1/decision/profiles", `{"id":"test-p","name":"Test"}`},
		{http.MethodPatch, "/api/v1/decision/profiles/test-p", `{"name":"X"}`},
		{http.MethodDelete, "/api/v1/decision/profiles/test-p", ``},
	}
	for _, rt := range routes {
		req0 := httptest.NewRequest(rt.method, rt.path, strings.NewReader(rt.body))
		rec0 := httptest.NewRecorder()
		h.ServeHTTP(rec0, req0)
		if rec0.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s unauth: got %d want 401", rt.method, rt.path, rec0.Code)
		}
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

	// Member CAN list profiles (GET /api/v1/decision/profiles)
	getP := httptest.NewRequest(http.MethodGet, "/api/v1/decision/profiles", nil)
	getP.AddCookie(memberCookie)
	getPRec := httptest.NewRecorder()
	h.ServeHTTP(getPRec, getP)
	if getPRec.Code != http.StatusOK {
		t.Fatalf("member GET profiles: got %d want 200", getPRec.Code)
	}
	_ = ownerCookie
}

func TestImportDownloadHTTPEndToEndAndPlayerStreamable(t *testing.T) {
	srv, _, _, ownerCookie, _, _, _ := setupMCPRBACServer(t)
	srv.Importer().SetStableFor(0)
	h := srv.Handler()

	root := t.TempDir()
	staging := filepath.Join(root, "staging")
	media := filepath.Join(root, "media")
	_ = os.MkdirAll(staging, 0o755)
	_ = os.MkdirAll(media, 0o755)

	// Configure staging_dir, media_dir and torrents on via PATCH /api/v1/settings
	setBody, _ := json.Marshal(map[string]any{
		"staging_dir":   staging,
		"media_dir":     media,
		"download_mode": "both",
	})
	setReq := httptest.NewRequest(http.MethodPatch, "/api/v1/settings", strings.NewReader(string(setBody)))
	setReq.AddCookie(ownerCookie)
	setRec := httptest.NewRecorder()
	h.ServeHTTP(setRec, setReq)
	if setRec.Code != http.StatusOK {
		t.Fatalf("PATCH settings: %d %s", setRec.Code, setRec.Body.String())
	}

	// A valid MP4 container (>= 1 MiB, ftyp+mdat+moov) is the torrent's one file.
	const mdatBodyLen = 1 << 20
	videoBytes := make([]byte, 16+8+mdatBodyLen+16)
	videoBytes[3] = 16
	copy(videoBytes[4:8], "ftyp")
	copy(videoBytes[8:12], "isom")
	mdatSz := uint32(8 + mdatBodyLen)
	videoBytes[16] = byte(mdatSz >> 24)
	videoBytes[17] = byte(mdatSz >> 16)
	videoBytes[18] = byte(mdatSz >> 8)
	videoBytes[19] = byte(mdatSz)
	copy(videoBytes[20:24], "mdat")
	for i := 24; i < 24+mdatBodyLen; i++ {
		videoBytes[i] = 0x5A
	}
	moovOff := 24 + mdatBodyLen
	videoBytes[moovOff+3] = 16
	copy(videoBytes[moovOff+4:moovOff+8], "moov")
	copy(videoBytes[moovOff+8:moovOff+16], "mvhd0001")

	// The built-in torrent engine already holds the data, so the grabbed torrent finishes offline.
	torrentFile, hash := api.PrepareBuiltInTorrentForTest(t, srv.Downloads(), staging, "Dune.2021.mp4", videoBytes)
	torSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-bittorrent")
		_, _ = w.Write(torrentFile)
	}))
	defer torSrv.Close()

	// Fake Torznab indexer returning a link to that .torrent
	torFeed := startFakeIndexerRSS(t, `
		<item>
			<title>Dune.2021.1080p.WEB-DL.H265.HEVC-GRP</title>
			<link>`+torSrv.URL+`/dl/dune.torrent</link>
			<enclosure length="188743680" type="application/x-bittorrent"/>
		</item>
	`)
	addIdx := httptest.NewRequest(http.MethodPost, "/api/v1/indexers",
		strings.NewReader(fmt.Sprintf(`{"name":"TorIdx","protocol":"torznab","base_url":%q}`, torFeed.URL)))
	addIdx.AddCookie(ownerCookie)
	idxRec := httptest.NewRecorder()
	h.ServeHTTP(idxRec, addIdx)

	// Add movie, search, and grab (pushes to the built-in torrent engine)
	addMov := httptest.NewRequest(http.MethodPost, "/api/v1/movies",
		strings.NewReader(`{"title":"Dune","year":2021,"slots":[{"label":"1080p","profile":"1080p-direct"}]}`))
	addMov.AddCookie(ownerCookie)
	movRec := httptest.NewRecorder()
	h.ServeHTTP(movRec, addMov)
	var mov struct {
		ID    int64 `json:"id"`
		Slots []struct {
			ID int64 `json:"id"`
		} `json:"slots"`
	}
	_ = json.Unmarshal(movRec.Body.Bytes(), &mov)

	srchReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/movies/%d/search", mov.ID), strings.NewReader(`{}`))
	srchReq.AddCookie(ownerCookie)
	srchRec := httptest.NewRecorder()
	h.ServeHTTP(srchRec, srchReq)
	var srch struct {
		Candidates []struct {
			ID string `json:"candidate_id"`
		} `json:"candidates"`
	}
	_ = json.Unmarshal(srchRec.Body.Bytes(), &srch)

	grabReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/movies/%d/grab", mov.ID),
		strings.NewReader(fmt.Sprintf(`{"candidate_id":%q,"slot_id":%d}`, srch.Candidates[0].ID, mov.Slots[0].ID)))
	grabReq.AddCookie(ownerCookie)
	grabRec := httptest.NewRecorder()
	h.ServeHTTP(grabRec, grabReq)
	if grabRec.Code != http.StatusCreated || !strings.Contains(grabRec.Body.String(), hash) {
		t.Fatalf("grab: %d %s", grabRec.Code, grabRec.Body.String())
	}
	api.WaitBuiltInTorrentFinishedForTest(t, srv.Downloads(), hash)

	// Run POST /api/v1/downloads/import-sweep -> imports the finished built-in torrent.
	sweepReq := httptest.NewRequest(http.MethodPost, "/api/v1/downloads/import-sweep", nil)
	sweepReq.AddCookie(ownerCookie)
	sweepRec := httptest.NewRecorder()
	h.ServeHTTP(sweepRec, sweepReq)
	if sweepRec.Code != http.StatusOK {
		t.Fatalf("import-sweep: %d %s", sweepRec.Code, sweepRec.Body.String())
	}
	var rep struct {
		Imported int `json:"imported"`
		Results  []struct {
			FinalPath string `json:"final_path"`
			Status    string `json:"status"`
		} `json:"results"`
	}
	_ = json.Unmarshal(sweepRec.Body.Bytes(), &rep)
	finalPath := ""
	if rep.Imported == 1 && len(rep.Results) == 1 {
		finalPath = rep.Results[0].FinalPath
	} else if rep.Imported == 0 && len(rep.Results) == 0 {
		// The sweep that starts when the download finishes may have imported it first.
		listReq := httptest.NewRequest(http.MethodGet, "/api/v1/downloads", nil)
		listReq.AddCookie(ownerCookie)
		listRec := httptest.NewRecorder()
		h.ServeHTTP(listRec, listReq)
		var list []struct {
			State     string `json:"state"`
			FinalPath string `json:"final_path"`
		}
		_ = json.Unmarshal(listRec.Body.Bytes(), &list)
		for _, it := range list {
			if it.State == "imported" {
				finalPath = it.FinalPath
			}
		}
	}
	if finalPath == "" {
		t.Fatalf("expected the download imported, got %s", sweepRec.Body.String())
	}

	// Prove the imported file is IMMEDIATELY streamable via Web Player!
	streamReq := httptest.NewRequest(http.MethodGet, "/api/v1/player/stream?path="+url.QueryEscape(finalPath), nil)
	streamReq.AddCookie(ownerCookie)
	streamRec := httptest.NewRecorder()
	h.ServeHTTP(streamRec, streamReq)
	if streamRec.Code != http.StatusOK || streamRec.Body.String() != string(videoBytes) {
		t.Fatalf("player stream after import: code=%d body=%q", streamRec.Code, streamRec.Body.String())
	}

	// Reject unknown fields and outside staging path on manual POST /downloads/{id}/import
	badField := httptest.NewRequest(http.MethodPost, "/api/v1/downloads/1/import", strings.NewReader(`{"bogus":1}`))
	badField.AddCookie(ownerCookie)
	badFieldRec := httptest.NewRecorder()
	h.ServeHTTP(badFieldRec, badField)
	if badFieldRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on unknown field, got %d", badFieldRec.Code)
	}
}

func TestProfileCRUDHTTPAndEvaluateWithCustom(t *testing.T) {
	srv, _, _, ownerCookie, _, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()

	// 1. Create custom profile
	createReq := httptest.NewRequest(http.MethodPost, "/api/v1/decision/profiles", strings.NewReader(`{
		"id":"compact-720p",
		"name":"Compact 720p",
		"description":"Small 720p WEB-DL under 2 GB",
		"preferred_resolution":"720p",
		"allowed_resolutions":["720p"],
		"preferred_sources":["web-dl"],
		"prefer_compact_codec":true,
		"max_size_gb":2.0,
		"hard_reject_flags":["cam","ts"]
	}`))
	createReq.AddCookie(ownerCookie)
	createRec := httptest.NewRecorder()
	h.ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("POST profile: %d %s", createRec.Code, createRec.Body.String())
	}

	// 2. Evaluate against custom profile: 3.5 GB rejected (> 2 GB cap)
	evalBody := `{"profile_id":"compact-720p","candidates":[{"title":"Show.S01E01.720p.WEB-DL.HEVC","size_gb":3.5}]}`
	ev1 := httptest.NewRequest(http.MethodPost, "/api/v1/decision/evaluate", strings.NewReader(evalBody))
	ev1.AddCookie(ownerCookie)
	ev1Rec := httptest.NewRecorder()
	h.ServeHTTP(ev1Rec, ev1)
	if ev1Rec.Code != http.StatusOK || !strings.Contains(ev1Rec.Body.String(), `"accepted":false`) {
		t.Fatalf("evaluate before patch: %d %s", ev1Rec.Code, ev1Rec.Body.String())
	}

	// 3. PATCH max_size_gb to 5.0 -> evaluate now flips to accepted=true!
	patchReq := httptest.NewRequest(http.MethodPatch, "/api/v1/decision/profiles/compact-720p", strings.NewReader(`{"max_size_gb":5.0}`))
	patchReq.AddCookie(ownerCookie)
	patchRec := httptest.NewRecorder()
	h.ServeHTTP(patchRec, patchReq)
	if patchRec.Code != http.StatusOK {
		t.Fatalf("PATCH profile: %d %s", patchRec.Code, patchRec.Body.String())
	}
	ev2 := httptest.NewRequest(http.MethodPost, "/api/v1/decision/evaluate", strings.NewReader(evalBody))
	ev2.AddCookie(ownerCookie)
	ev2Rec := httptest.NewRecorder()
	h.ServeHTTP(ev2Rec, ev2)
	if ev2Rec.Code != http.StatusOK || !strings.Contains(ev2Rec.Body.String(), `"accepted":true`) {
		t.Fatalf("evaluate after patch: %d %s", ev2Rec.Code, ev2Rec.Body.String())
	}

	// 4. PATCH builtin -> 403 Forbidden
	patchBI := httptest.NewRequest(http.MethodPatch, "/api/v1/decision/profiles/1080p-direct", strings.NewReader(`{"name":"Hacked"}`))
	patchBI.AddCookie(ownerCookie)
	patchBIRec := httptest.NewRecorder()
	h.ServeHTTP(patchBIRec, patchBI)
	if patchBIRec.Code != http.StatusForbidden {
		t.Fatalf("PATCH builtin: got %d want 403", patchBIRec.Code)
	}

	// 5. DELETE custom profile -> 204, then evaluate -> 400
	delReq := httptest.NewRequest(http.MethodDelete, "/api/v1/decision/profiles/compact-720p", nil)
	delReq.AddCookie(ownerCookie)
	delRec := httptest.NewRecorder()
	h.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusNoContent {
		t.Fatalf("DELETE profile: got %d want 204", delRec.Code)
	}
	ev3 := httptest.NewRequest(http.MethodPost, "/api/v1/decision/evaluate", strings.NewReader(evalBody))
	ev3.AddCookie(ownerCookie)
	ev3Rec := httptest.NewRecorder()
	h.ServeHTTP(ev3Rec, ev3)
	if ev3Rec.Code != http.StatusBadRequest {
		t.Fatalf("evaluate deleted profile: got %d want 400", ev3Rec.Code)
	}
}
