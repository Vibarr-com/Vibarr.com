package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/api"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/connect"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/importer"
	"github.com/vibarr/vibarr/internal/jobs"
	"github.com/vibarr/vibarr/internal/library"
	"github.com/vibarr/vibarr/internal/media"
)

func TestWatchProgressIsKeptPerLibraryFolder(t *testing.T) {
	e := newRootsEnv(t)
	mainID := e.list(t).Roots[0].ID
	nas := e.addRoot(t, "nas", "any")
	nasDir := filepath.Join(e.base, "nas")
	const rel = "Movies/Echo (2021)/Echo (2021).mkv"
	const nasOnly = "Movies/Far Away (2022)/Far Away (2022).mkv"
	writeFile(t, e.mainDir, rel, "MAIN")
	writeFile(t, nasDir, rel, "NAS")
	writeFile(t, nasDir, nasOnly, "NAS ONLY")
	for _, it := range []struct {
		root  string
		tmdb  int
		title string
	}{{"", 8101, "Echo Main"}, {nas, 8102, "Echo NAS"}} {
		body := map[string]any{"items": []map[string]any{{"rel_path": rel, "kind": "movie", "title": it.title, "year": 2021, "tmdb_id": it.tmdb}}}
		if it.root != "" {
			body["root_id"] = it.root
		}
		if code, raw := e.do(t, e.owner, "", http.MethodPost, "/api/v1/scanner/import", body); code != http.StatusOK {
			t.Fatalf("import %s: %d %s", it.title, code, raw)
		}
	}

	put := func(path, root string, pos float64) {
		t.Helper()
		code, raw := e.do(t, e.member, "", http.MethodPut, "/api/v1/player/progress", map[string]any{"path": path, "root_id": root, "position_s": pos, "duration_s": 7200})
		if code != http.StatusOK {
			t.Fatalf("save progress %s in %q: %d %s", path, root, code, raw)
		}
	}
	get := func(path, root string) (int, map[string]any) {
		t.Helper()
		q := url.Values{"path": {path}}
		if root != "" {
			q.Set("root_id", root)
		}
		code, raw := e.do(t, e.member, "", http.MethodGet, "/api/v1/player/progress?"+q.Encode(), nil)
		var out map[string]any
		_ = json.Unmarshal(raw, &out)
		return code, out
	}

	put(rel, mainID, 600)
	put(rel, nas, 1800)
	if code, p := get(rel, mainID); code != http.StatusOK || p["position_s"] != float64(600) || p["root_id"] != "" {
		t.Fatalf("main copy progress: %d %+v", code, p)
	}
	if code, p := get(rel, nas); code != http.StatusOK || p["position_s"] != float64(1800) || p["root_id"] != nas {
		t.Fatalf("NAS copy progress: %d %+v", code, p)
	}
	if code, _ := get(rel, ""); code != http.StatusBadRequest {
		t.Fatalf("a path stored in two folders must name its folder: %d", code)
	}

	// A file that exists only in the second folder saves and loads like any other.
	put(nasOnly, nas, 900)
	if code, p := get(nasOnly, nas); code != http.StatusOK || p["position_s"] != float64(900) {
		t.Fatalf("second-folder-only progress: %d %+v", code, p)
	}
	if code, raw := e.do(t, e.member, "", http.MethodPut, "/api/v1/player/progress", map[string]any{"path": nasOnly, "position_s": 950, "duration_s": 7200}); code != http.StatusNotFound {
		t.Fatalf("saving without the folder resolves in the main folder, where the file does not exist: %d %s", code, raw)
	}

	var uids []string
	rows, err := e.dbm.Main.Query("SELECT media_uid FROM watch_progress WHERE rel_path = ? ORDER BY root_id", rel)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var uid string
		_ = rows.Scan(&uid)
		uids = append(uids, uid)
	}
	_ = rows.Close()
	if len(uids) != 2 || uids[0] == uids[1] || !strings.HasPrefix(uids[0], "slot:") || !strings.HasPrefix(uids[1], "slot:") {
		t.Fatalf("each copy should record its own library item: %v", uids)
	}

	code, raw := e.do(t, e.member, "", http.MethodGet, "/api/v1/player/library", nil)
	if code != http.StatusOK {
		t.Fatalf("player library: %d %s", code, raw)
	}
	var lib struct {
		Files []struct {
			RootID    string  `json:"root_id"`
			RelPath   string  `json:"rel_path"`
			PositionS float64 `json:"position_s"`
		} `json:"files"`
	}
	if err := json.Unmarshal(raw, &lib); err != nil {
		t.Fatal(err)
	}
	seen := map[string]float64{}
	for _, f := range lib.Files {
		seen[f.RootID+"|"+f.RelPath] = f.PositionS
	}
	if seen[mainID+"|"+rel] != 600 || seen[nas+"|"+rel] != 1800 || seen[nas+"|"+nasOnly] != 900 {
		t.Fatalf("library list mixed up progress between folders: %v", seen)
	}

	q := url.Values{"path": {rel}, "root_id": {nas}}
	if code, raw := e.do(t, e.member, "", http.MethodDelete, "/api/v1/player/progress?"+q.Encode(), nil); code != http.StatusOK {
		t.Fatalf("delete NAS progress: %d %s", code, raw)
	}
	if _, p := get(rel, nas); p["position_s"] != float64(0) {
		t.Fatalf("NAS progress after delete: %+v", p)
	}
	if _, p := get(rel, mainID); p["position_s"] != float64(600) {
		t.Fatalf("deleting the NAS copy's progress touched the main copy: %+v", p)
	}
}

func TestMultiRootPlaybackMetadataContinueWatchingAndConnectedDevice(t *testing.T) {
	e := newRootsEnv(t)
	mainID := e.list(t).Roots[0].ID
	nas := e.addRoot(t, "nas", "any")
	nasDir := filepath.Join(e.base, "nas")
	const rel = "Movies/Echo (2021)/Echo (2021).mkv"
	const relConverted = "Movies/Echo (2021)/Echo (2021).mp4"
	writeFile(t, e.mainDir, rel, "MAIN-PAYLOAD")
	writeFile(t, nasDir, rel, "NAS-PAYLOAD")

	for _, it := range []struct {
		root  string
		tmdb  int
		title string
	}{{"", 8201, "Echo Main Edition"}, {nas, 8202, "Echo NAS Edition"}} {
		body := map[string]any{"items": []map[string]any{{"rel_path": rel, "kind": "movie", "title": it.title, "year": 2021, "tmdb_id": it.tmdb}}}
		if it.root != "" {
			body["root_id"] = it.root
		}
		if code, raw := e.do(t, e.owner, "", http.MethodPost, "/api/v1/scanner/import", body); code != http.StatusOK {
			t.Fatalf("import %s: %d %s", it.title, code, raw)
		}
	}

	// 1. Player library must attach distinct title metadata per root even for identical relative paths.
	code, raw := e.do(t, e.member, "", http.MethodGet, "/api/v1/player/library", nil)
	if code != http.StatusOK {
		t.Fatalf("player library: %d %s", code, raw)
	}
	var lib struct {
		Files []struct {
			RootID  string `json:"root_id"`
			RelPath string `json:"rel_path"`
			Title   string `json:"title"`
		} `json:"files"`
	}
	if err := json.Unmarshal(raw, &lib); err != nil {
		t.Fatal(err)
	}
	titlesByRoot := map[string]string{}
	for _, f := range lib.Files {
		if f.RelPath == rel {
			titlesByRoot[f.RootID] = f.Title
		}
	}
	if titlesByRoot[mainID] != "Echo Main Edition" || titlesByRoot[nas] != "Echo NAS Edition" {
		t.Fatalf("player library mixed up metadata across roots: %v", titlesByRoot)
	}

	// 2. Save progress on both copies and verify Continue Watching returns concrete root_id for both.
	for _, tc := range []struct {
		root string
		pos  float64
	}{{mainID, 420}, {nas, 1260}} {
		c, b := e.do(t, e.member, "", http.MethodPut, "/api/v1/player/progress", map[string]any{
			"path": rel, "root_id": tc.root, "position_s": tc.pos, "duration_s": 7200,
		})
		if c != http.StatusOK {
			t.Fatalf("save progress %s: %d %s", tc.root, c, b)
		}
	}
	code, raw = e.do(t, e.member, "", http.MethodGet, "/api/v1/player/continue-watching", nil)
	if code != http.StatusOK {
		t.Fatalf("continue-watching: %d %s", code, raw)
	}
	var cw struct {
		Items []struct {
			RootID    string  `json:"root_id"`
			RelPath   string  `json:"rel_path"`
			PositionS float64 `json:"position_s"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &cw); err != nil {
		t.Fatal(err)
	}
	cwPos := map[string]float64{}
	for _, it := range cw.Items {
		cwPos[it.RootID+"|"+it.RelPath] = it.PositionS
	}
	if cwPos[mainID+"|"+rel] != 420 || cwPos[nas+"|"+rel] != 1260 {
		t.Fatalf("continue watching missing concrete root_id for main or NAS: %v", cwPos)
	}

	// 3. Connected-device catalog & streaming must expose and stream BOTH roots distinctly.
	code, raw = e.do(t, nil, "", http.MethodPost, "/api/v1/connect/v1/quick-code", map[string]any{
		"device_name": "Living Room TV", "platform": "tvos",
	})
	if code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("quick-code: %d %s", code, raw)
	}
	var qc struct {
		DisplayCode string `json:"display_code"`
		PollSecret  string `json:"poll_secret"`
	}
	_ = json.Unmarshal(raw, &qc)
	if code, raw = e.do(t, e.member, "", http.MethodPost, "/api/v1/connect/quick-code/approve", map[string]any{
		"code": qc.DisplayCode,
	}); code != http.StatusOK {
		t.Fatalf("approve quick-code: %d %s", code, raw)
	}
	code, raw = e.do(t, nil, "", http.MethodPost, "/api/v1/connect/v1/quick-code/poll", map[string]any{
		"poll_secret": qc.PollSecret,
	})
	if code != http.StatusOK {
		t.Fatalf("poll quick-code: %d %s", code, raw)
	}
	var paired struct {
		DeviceToken string `json:"device_token"`
	}
	_ = json.Unmarshal(raw, &paired)
	if paired.DeviceToken == "" {
		t.Fatalf("missing device token: %s", raw)
	}
	devGet := func(target string) (int, []byte) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, e.ts.URL+target, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+paired.DeviceToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, body
	}
	code, raw = devGet("/api/v1/watch/v1/catalog?include_peers=0")
	if code != http.StatusOK {
		t.Fatalf("device catalog: %d %s", code, raw)
	}
	var devCat struct {
		Items []struct {
			ItemID    string `json:"item_id"`
			RootID    string `json:"root_id"`
			Title     string `json:"title"`
			StreamURL string `json:"stream_url"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &devCat); err != nil {
		t.Fatal(err)
	}
	streamByRoot := map[string]string{}
	devTitleByRoot := map[string]string{}
	for _, it := range devCat.Items {
		streamByRoot[it.RootID] = it.StreamURL
		devTitleByRoot[it.RootID] = it.Title
	}
	if devTitleByRoot[mainID] != "Echo Main Edition" || devTitleByRoot[nas] != "Echo NAS Edition" {
		t.Fatalf("device catalog titles wrong: %v", devTitleByRoot)
	}
	if streamByRoot[mainID] == "" || streamByRoot[nas] == "" || streamByRoot[mainID] == streamByRoot[nas] {
		t.Fatalf("device catalog stream URLs must be distinct per root: %v", streamByRoot)
	}
	if c, body := devGet(streamByRoot[mainID]); c != http.StatusOK || string(body) != "MAIN-PAYLOAD" {
		t.Fatalf("main device stream = %d %q, want MAIN-PAYLOAD", c, string(body))
	}
	if c, body := devGet(streamByRoot[nas]); c != http.StatusOK || string(body) != "NAS-PAYLOAD" {
		t.Fatalf("NAS device stream = %d %q, want NAS-PAYLOAD", c, string(body))
	}

	// 4. Main-root Continue Watching deletion (using concrete mainID) must succeed and preserve NAS copy.
	delQ := url.Values{"path": {rel}, "root_id": {mainID}}
	if c, b := e.do(t, e.member, "", http.MethodDelete, "/api/v1/player/progress?"+delQ.Encode(), nil); c != http.StatusOK {
		t.Fatalf("delete main copy progress: %d %s", c, b)
	}
	// Re-save main progress and verify conversion updates ONLY main copy, never NAS copy.
	if c, b := e.do(t, e.member, "", http.MethodPut, "/api/v1/player/progress", map[string]any{
		"path": rel, "root_id": mainID, "position_s": 500, "duration_s": 7200,
	}); c != http.StatusOK {
		t.Fatalf("re-save main progress: %d %s", c, b)
	}
	writeFile(t, e.mainDir, relConverted, "MAIN-MP4")
	// Simulate real in-place conversion replacing the original Main .mkv file while leaving NAS .mkv intact.
	if err := os.Remove(filepath.Join(e.mainDir, filepath.FromSlash(rel))); err != nil {
		t.Fatalf("remove replaced main mkv: %v", err)
	}
	mediaStore := media.NewTranscodeStore(e.dbm)
	if err := mediaStore.UpdateLibraryPaths(context.Background(), rel, relConverted, int64(len("MAIN-MP4"))); err != nil {
		t.Fatalf("UpdateLibraryPaths: %v", err)
	}
	var mainAfter, nasAfter float64
	if err := e.dbm.ReadMain().QueryRow("SELECT position_s FROM watch_progress WHERE root_id = '' AND rel_path = ?", relConverted).Scan(&mainAfter); err != nil || mainAfter != 500 {
		t.Fatalf("main converted progress = %v (err=%v), want 500", mainAfter, err)
	}
	if err := e.dbm.ReadMain().QueryRow("SELECT position_s FROM watch_progress WHERE root_id = ? AND rel_path = ?", nas, rel).Scan(&nasAfter); err != nil || nasAfter != 1260 {
		t.Fatalf("NAS untouched progress = %v (err=%v), want 1260", nasAfter, err)
	}

	// 5. Browser casting must keep main and NAS copies AND sidecar subtitles distinct when paths match.
	const castRel = "Movies/Echo (2021)/EchoCast.mp4"
	const castSubRel = "Movies/Echo (2021)/EchoCast.en.srt"
	writeFile(t, e.mainDir, castRel, "CAST-MAIN-BYTES")
	writeFile(t, nasDir, castRel, "CAST-NAS-BYTES")
	writeFile(t, e.mainDir, castSubRel, "1\n00:00:01,000 --> 00:00:03,000\nCAST-MAIN-SUBTITLE\n")
	writeFile(t, nasDir, castSubRel, "1\n00:00:01,000 --> 00:00:03,000\nCAST-NAS-SUBTITLE\n")
	for _, tc := range []struct {
		root    string
		wantVid string
		wantSub string
	}{
		{mainID, "CAST-MAIN-BYTES", "CAST-MAIN-SUBTITLE"},
		{nas, "CAST-NAS-BYTES", "CAST-NAS-SUBTITLE"},
	} {
		c, b := e.do(t, e.member, "", http.MethodPost, "/api/v1/player/cast-token", map[string]any{
			"path": castRel, "root_id": tc.root, "subtitle": castSubRel,
		})
		if c != http.StatusOK {
			t.Fatalf("cast-token %s: %d %s", tc.root, c, b)
		}
		var tok struct {
			StreamURL   string `json:"stream_url"`
			SubtitleURL string `json:"subtitle_url"`
		}
		_ = json.Unmarshal(b, &tok)
		resp, err := http.Get(e.ts.URL + tok.StreamURL)
		if err != nil {
			t.Fatal(err)
		}
		gotBytes, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || string(gotBytes) != tc.wantVid {
			t.Fatalf("cast stream %s = %d %q, want %q", tc.root, resp.StatusCode, string(gotBytes), tc.wantVid)
		}
		if tok.SubtitleURL == "" {
			t.Fatalf("cast-token %s missing subtitle_url: %s", tc.root, string(b))
		}
		subResp, err := http.Get(e.ts.URL + tok.SubtitleURL)
		if err != nil {
			t.Fatal(err)
		}
		gotSub, _ := io.ReadAll(subResp.Body)
		subResp.Body.Close()
		if subResp.StatusCode != http.StatusOK || !strings.Contains(string(gotSub), tc.wantSub) {
			t.Fatalf("cast subtitle %s = %d %q, want substring %q", tc.root, subResp.StatusCode, string(gotSub), tc.wantSub)
		}
	}

	// 6. Device-originated first-time progress must record exact movie AND TV episode metadata per root.
	const nasDeviceRel = "Movies/DeviceFirst (2024)/DeviceFirst (2024).mp4"
	writeFile(t, nasDir, nasDeviceRel, "DEV-NAS-MP4")
	if c, b := e.do(t, e.owner, "", http.MethodPost, "/api/v1/scanner/import", map[string]any{
		"root_id": nas,
		"items":   []map[string]any{{"rel_path": nasDeviceRel, "kind": "movie", "title": "Device First NAS Film", "year": 2024, "tmdb_id": 8299}},
	}); c != http.StatusOK {
		t.Fatalf("import device-first film: %d %s", c, b)
	}
	const dupEpRel = "TV/DuplicateShow/Season 01/DuplicateShow - S01E01.mp4"
	writeFile(t, e.mainDir, dupEpRel, "TV-MAIN-EP")
	writeFile(t, nasDir, dupEpRel, "TV-NAS-EP")
	for _, it := range []struct {
		root  string
		tmdb  int
		title string
	}{{"", 9301, "Duplicate Show Main"}, {nas, 9302, "Duplicate Show NAS"}} {
		body := map[string]any{
			"items": []map[string]any{{
				"rel_path": dupEpRel, "kind": "tv", "title": it.title, "year": 2024,
				"tmdb_id": it.tmdb, "season": 1, "episode": 1,
			}},
		}
		if it.root != "" {
			body["root_id"] = it.root
		}
		if c, b := e.do(t, e.owner, "", http.MethodPost, "/api/v1/scanner/import", body); c != http.StatusOK {
			t.Fatalf("import %s: %d %s", it.title, c, b)
		}
	}
	// Verify Library Movies & TV endpoints expose concrete root_id on slots and episodes for play navigation.
	if c, raw := e.do(t, e.owner, "", http.MethodGet, "/api/v1/movies", nil); c != http.StatusOK {
		t.Fatalf("list movies: %d %s", c, raw)
	} else {
		var mList []struct {
			Title string `json:"title"`
			Slots []struct {
				FilePath string `json:"file_path"`
				RootID   string `json:"root_id"`
			} `json:"slots"`
		}
		_ = json.Unmarshal(raw, &mList)
		slotRoots := map[string]string{}
		for _, m := range mList {
			if len(m.Slots) > 0 {
				slotRoots[m.Title] = m.Slots[0].RootID
			}
		}
		if slotRoots["Echo NAS Edition"] != nas || slotRoots["Echo Main Edition"] != mainID {
			t.Fatalf("movies API missing concrete root_id on slots: %v", slotRoots)
		}
	}
	if c, raw := e.do(t, e.owner, "", http.MethodGet, "/api/v1/tv", nil); c != http.StatusOK {
		t.Fatalf("list tv: %d %s", c, raw)
	} else {
		var tvList []struct {
			Title    string `json:"title"`
			Episodes []struct {
				FilePath string `json:"file_path"`
				RootID   string `json:"root_id"`
			} `json:"episodes"`
		}
		_ = json.Unmarshal(raw, &tvList)
		epRoots := map[string]string{}
		for _, sr := range tvList {
			if len(sr.Episodes) > 0 {
				epRoots[sr.Title] = sr.Episodes[0].RootID
			}
		}
		if epRoots["Duplicate Show NAS"] != nas || epRoots["Duplicate Show Main"] != mainID {
			t.Fatalf("tv API missing concrete root_id on episodes: %v", epRoots)
		}
	}

	devPut := func(payload map[string]any) {
		t.Helper()
		b, _ := json.Marshal(payload)
		req, _ := http.NewRequest(http.MethodPut, e.ts.URL+"/api/v1/watch/v1/progress", bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+paired.DeviceToken)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("device-first PUT progress %v = %d", payload, resp.StatusCode)
		}
	}
	devPut(map[string]any{"progress_key": nasDeviceRel, "root_id": nas, "position_s": 333, "duration_s": 3600})
	devPut(map[string]any{"progress_key": dupEpRel, "root_id": mainID, "position_s": 444, "duration_s": 2400})
	devPut(map[string]any{"progress_key": dupEpRel, "root_id": nas, "position_s": 777, "duration_s": 2400})

	// Verify exact catalog IDs for DeviceFirst movie AND BOTH Main & NAS duplicate TV episodes.
	var wantMovieTitleID, wantMovieSlotID int64
	if err := e.dbm.ReadMain().QueryRow(
		"SELECT t.id, s.id FROM slots s INNER JOIN titles t ON t.id = s.title_id WHERE t.tmdb_id = 8299 AND s.file_path = ? LIMIT 1",
		nasDeviceRel,
	).Scan(&wantMovieTitleID, &wantMovieSlotID); err != nil {
		t.Fatalf("lookup expected movie ids: %v", err)
	}
	var devTitleID, devTMDB int64
	var devMediaType, devUID string
	if err := e.dbm.ReadMain().QueryRow(
		"SELECT COALESCE(title_id, 0), COALESCE(tmdb_id, 0), media_type, media_uid FROM watch_progress WHERE root_id = ? AND rel_path = ?",
		nas, nasDeviceRel,
	).Scan(&devTitleID, &devTMDB, &devMediaType, &devUID); err != nil ||
		devTitleID != wantMovieTitleID || devTMDB != 8299 || devMediaType != "movie" || devUID != fmt.Sprintf("slot:%d", wantMovieSlotID) {
		t.Fatalf("device-first movie progress mismatch: title=%d(want %d) tmdb=%d(want 8299) type=%q uid=%q(want slot:%d) err=%v",
			devTitleID, wantMovieTitleID, devTMDB, devMediaType, devUID, wantMovieSlotID, err)
	}
	type wantTVIdentity struct {
		rootKey string
		tmdb    int64
		tid     int64
		eid     int64
	}
	var wantTV []wantTVIdentity
	for _, tc := range []struct {
		rootKey string
		tmdb    int64
	}{{"", 9301}, {nas, 9302}} {
		var wantTID, wantEID int64
		if err := e.dbm.ReadMain().QueryRow(
			"SELECT t.id, ep.id FROM episodes ep INNER JOIN titles t ON t.id = ep.title_id WHERE t.tmdb_id = ? AND ep.file_path = ? LIMIT 1",
			tc.tmdb, dupEpRel,
		).Scan(&wantTID, &wantEID); err != nil {
			t.Fatalf("lookup expected TV ids tmdb=%d: %v", tc.tmdb, err)
		}
		wantTV = append(wantTV, wantTVIdentity{rootKey: tc.rootKey, tmdb: tc.tmdb, tid: wantTID, eid: wantEID})
		var gotTID, gotEID, gotTMDB int64
		var gotType, gotUID string
		if err := e.dbm.ReadMain().QueryRow(
			"SELECT COALESCE(title_id, 0), COALESCE(episode_id, 0), COALESCE(tmdb_id, 0), media_type, media_uid FROM watch_progress WHERE root_id = ? AND rel_path = ?",
			tc.rootKey, dupEpRel,
		).Scan(&gotTID, &gotEID, &gotTMDB, &gotType, &gotUID); err != nil ||
			gotTID != wantTID || gotEID != wantEID || gotTMDB != tc.tmdb || gotType != "tv" || gotUID != fmt.Sprintf("episode:%d", wantEID) {
			t.Fatalf("device-first TV progress (%q) mismatch: title=%d/%d ep=%d/%d tmdb=%d/%d type=%q uid=%q err=%v",
				tc.rootKey, gotTID, wantTID, gotEID, wantEID, gotTMDB, tc.tmdb, gotType, gotUID, err)
		}
	}

	// Verify coherent identity replacement: moving a path from a TV episode to a movie must
	// clear episode_id to NULL and replace all five enrichment fields atomically.
	const reassignRel = "TV/Reassigned/Season 01/Reassigned - S01E02.mp4"
	writeFile(t, nasDir, reassignRel, "REASSIGN-BYTES")
	if c, b := e.do(t, e.owner, "", http.MethodPost, "/api/v1/scanner/import", map[string]any{
		"root_id": nas,
		"items":   []map[string]any{{"rel_path": reassignRel, "kind": "tv", "title": "Old Show", "year": 2024, "tmdb_id": 9401, "season": 1, "episode": 2}},
	}); c != http.StatusOK {
		t.Fatalf("import old show for reassign: %d %s", c, b)
	}
	devPut(map[string]any{"progress_key": reassignRel, "root_id": nas, "position_s": 120, "duration_s": 1800})
	var initEpID *int64
	var initTMDB int64
	var initType, initUID string
	if err := e.dbm.ReadMain().QueryRow(
		"SELECT episode_id, COALESCE(tmdb_id, 0), media_type, media_uid FROM watch_progress WHERE root_id = ? AND rel_path = ?",
		nas, reassignRel,
	).Scan(&initEpID, &initTMDB, &initType, &initUID); err != nil || initEpID == nil || *initEpID <= 0 || initTMDB != 9401 || initType != "tv" || !strings.HasPrefix(initUID, "episode:") {
		t.Fatalf("initial TV progress before reassign wrong: ep=%v tmdb=%d type=%q uid=%q err=%v", initEpID, initTMDB, initType, initUID, err)
	}
	// Reassign the exact path to a movie (removing the old TV episode's file_path first).
	if _, err := e.dbm.Main.Exec("UPDATE episodes SET file_path = '' WHERE file_path = ?", reassignRel); err != nil {
		t.Fatal(err)
	}
	if c, b := e.do(t, e.owner, "", http.MethodPost, "/api/v1/scanner/import", map[string]any{
		"root_id": nas,
		"items":   []map[string]any{{"rel_path": reassignRel, "kind": "movie", "title": "New Film", "year": 2025, "tmdb_id": 9402}},
	}); c != http.StatusOK {
		t.Fatalf("import new movie for reassign: %d %s", c, b)
	}
	// Completed=1 bypasses the 5s progress throttle so the update writes immediately.
	devPut(map[string]any{"progress_key": reassignRel, "root_id": nas, "position_s": 1750, "duration_s": 1800})
	var rEpID *int64
	var rTMDB int64
	var rType, rUID string
	if err := e.dbm.ReadMain().QueryRow(
		"SELECT episode_id, COALESCE(tmdb_id, 0), media_type, media_uid FROM watch_progress WHERE root_id = ? AND rel_path = ?",
		nas, reassignRel,
	).Scan(&rEpID, &rTMDB, &rType, &rUID); err != nil || rEpID != nil || rTMDB != 9402 || rType != "movie" || !strings.HasPrefix(rUID, "slot:") {
		t.Fatalf("reassigned progress kept stale TV metadata: ep=%v tmdb=%d type=%q uid=%q err=%v", rEpID, rTMDB, rType, rUID, err)
	}

	// Verify legacy main-root fallback: a movie slot with NULL root_id and NO title_locations row
	// AND a download with final_root_id persisted (even after title_id/slot_id are NULL) BOTH return concrete root_id.
	if _, err := e.dbm.Main.Exec(`
		INSERT INTO titles (tmdb_id, media_type, title, year, monitored, created_at, updated_at)
		VALUES (9499, 'movie', 'Legacy Unassigned Main', 2020, 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.dbm.Main.Exec(`
		INSERT INTO slots (title_id, label, profile, status, file_path, root_id, created_at, updated_at)
		VALUES ((SELECT id FROM titles WHERE tmdb_id = 9499), '1080p', 'any', 'available', 'Movies/Legacy.mkv', NULL, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.dbm.Main.Exec(`
		INSERT INTO downloads (title_id, slot_id, release_title, protocol, state, final_path, final_root_id, created_at, updated_at)
		VALUES (NULL, NULL, 'Detached.NAS.Import.2026', 'usenet', 'imported', 'Movies/Detached.mkv', ?, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, nas); err != nil {
		t.Fatal(err)
	}
	if c, raw := e.do(t, e.owner, "", http.MethodGet, "/api/v1/movies", nil); c != http.StatusOK {
		t.Fatalf("list movies for legacy check: %d %s", c, raw)
	} else {
		var ms []struct {
			Title string `json:"title"`
			Slots []struct {
				RootID string `json:"root_id"`
			} `json:"slots"`
		}
		_ = json.Unmarshal(raw, &ms)
		foundLegacy := false
		for _, m := range ms {
			if m.Title == "Legacy Unassigned Main" {
				foundLegacy = true
				if len(m.Slots) == 0 || m.Slots[0].RootID != mainID {
					t.Fatalf("legacy unassigned main slot root_id = %+v, want concrete mainID %q", m.Slots, mainID)
				}
			}
		}
		if !foundLegacy {
			t.Fatal("Legacy Unassigned Main movie missing from /api/v1/movies")
		}
	}
	if c, raw := e.do(t, e.owner, "", http.MethodGet, "/api/v1/downloads", nil); c != http.StatusOK {
		t.Fatalf("list downloads for final_root_id check: %d %s", c, raw)
	} else {
		var dls []struct {
			ReleaseTitle string `json:"release_title"`
			RootID       string `json:"root_id"`
		}
		_ = json.Unmarshal(raw, &dls)
		foundDL := false
		for _, d := range dls {
			if d.ReleaseTitle == "Detached.NAS.Import.2026" {
				foundDL = true
				if d.RootID != nas {
					t.Fatalf("detached download root_id = %q, want persisted final_root_id %q", d.RootID, nas)
				}
			}
		}
		if !foundDL {
			t.Fatal("Detached.NAS.Import.2026 missing from /api/v1/downloads")
		}
	}

	// Capture pre-restart opaque device catalog ItemIDs (also populating watch_media_index)
	// so post-restart assertions verify BOTH exact opaque ID stability AND cold indexed lookup.
	preItemIDs := map[string]string{}
	{
		req, _ := http.NewRequest(http.MethodGet, e.ts.URL+"/api/v1/watch/v1/catalog?include_peers=0", nil)
		req.Header.Set("Authorization", "Bearer "+paired.DeviceToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("pre-restart device catalog: %v %v", err, resp)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		var pcat struct {
			Items []struct {
				ItemID      string `json:"item_id"`
				RootID      string `json:"root_id"`
				ProgressKey string `json:"progress_key"`
			} `json:"items"`
		}
		_ = json.Unmarshal(raw, &pcat)
		for _, it := range pcat.Items {
			preItemIDs[it.RootID+"|"+it.ProgressKey] = it.ItemID
		}
		if preItemIDs[mainID+"|"+castRel] == "" || preItemIDs[nas+"|"+castRel] == "" ||
			preItemIDs[mainID+"|"+dupEpRel] == "" || preItemIDs[nas+"|"+dupEpRel] == "" {
			t.Fatalf("pre-restart catalog missing expected items for stability check: %v", preItemIDs)
		}
	}

	// 7. Full cold restart via OpenWithRecovery: close DB & server, reopen with recovery, boot a
	// fresh api.Server, and verify browser playback, connected-device auth/catalog/continue-watching/streams,
	// AND browser cast video + subtitles across both roots.
	cfgDir := filepath.Join(filepath.Dir(e.base), "config")
	e.ts.Close()
	if err := e.dbm.Close(); err != nil {
		t.Fatalf("close db before restart check: %v", err)
	}
	reopened, _, err := db.OpenWithRecovery(filepath.Join(cfgDir, "vibarr.db"), filepath.Join(cfgDir, "activity.db"), filepath.Join(cfgDir, "backups"))
	if err != nil {
		t.Fatalf("OpenWithRecovery after restart: %v", err)
	}
	defer reopened.Close()
	cfg2, err := config.Load("127.0.0.1", 0, cfgDir)
	if err != nil {
		t.Fatalf("reload config: %v", err)
	}
	srv2 := api.NewServer(cfg2, reopened, auth.NewService(reopened, 168), events.NewBus(reopened), jobs.NewQueue(reopened))
	ts2 := httptest.NewServer(srv2.Handler())
	defer ts2.Close()

	lr2, err := http.Post(ts2.URL+"/api/v1/auth/login", "application/json", strings.NewReader(`{"username":"rootmember","password":"UserPass123!x"}`))
	if err != nil || lr2.StatusCode != http.StatusOK {
		t.Fatalf("post-restart member login: %v %v", err, lr2)
	}
	member2 := sessionCookie(lr2)
	lr2.Body.Close()

	do2 := func(path string) (int, []byte) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, ts2.URL+path, nil)
		req.AddCookie(member2)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}
	// Verify Continue Watching metadata on the fresh server (including DeviceFirst pos=333).
	c2, raw2 := do2("/api/v1/player/continue-watching")
	if c2 != http.StatusOK {
		t.Fatalf("post-restart continue-watching: %d %s", c2, raw2)
	}
	var cw2 struct {
		Items []struct {
			RootID    string  `json:"root_id"`
			RelPath   string  `json:"rel_path"`
			Title     string  `json:"title"`
			PositionS float64 `json:"position_s"`
		} `json:"items"`
	}
	_ = json.Unmarshal(raw2, &cw2)
	cw2ByKey := map[string]struct {
		title string
		pos   float64
	}{}
	for _, it := range cw2.Items {
		cw2ByKey[it.RootID+"|"+it.RelPath] = struct {
			title string
			pos   float64
		}{it.Title, it.PositionS}
	}
	if got := cw2ByKey[mainID+"|"+relConverted]; got.pos != 500 || got.title != "Echo Main Edition" {
		t.Fatalf("post-restart main converted continue-watching = %+v", got)
	}
	if got := cw2ByKey[nas+"|"+rel]; got.pos != 1260 || got.title != "Echo NAS Edition" {
		t.Fatalf("post-restart NAS continue-watching = %+v", got)
	}
	if got := cw2ByKey[nas+"|"+dupEpRel]; got.pos != 777 || got.title != "Duplicate Show NAS" {
		t.Fatalf("post-restart NAS TV episode continue-watching = %+v", got)
	}
	if got := cw2ByKey[nas+"|"+nasDeviceRel]; got.pos != 333 || got.title != "Device First NAS Film" {
		t.Fatalf("post-restart device-first movie continue-watching = %+v", got)
	}
	// Verify player library metadata on the fresh server.
	c2, raw2 = do2("/api/v1/player/library")
	if c2 != http.StatusOK {
		t.Fatalf("post-restart player library: %d %s", c2, raw2)
	}
	var lib2 struct {
		Files []struct {
			RootID    string  `json:"root_id"`
			RelPath   string  `json:"rel_path"`
			Title     string  `json:"title"`
			PositionS float64 `json:"position_s"`
		} `json:"files"`
	}
	_ = json.Unmarshal(raw2, &lib2)
	lib2Title := map[string]string{}
	for _, f := range lib2.Files {
		lib2Title[f.RootID+"|"+f.RelPath] = f.Title
	}
	if lib2Title[mainID+"|"+relConverted] != "Echo Main Edition" || lib2Title[nas+"|"+rel] != "Echo NAS Edition" {
		t.Fatalf("post-restart player library metadata mismatch: %v", lib2Title)
	}
	// Verify actual playback bytes on the fresh server for both roots.
	if c, body := do2("/api/v1/player/stream?path=" + url.QueryEscape(relConverted) + "&root_id=" + url.QueryEscape(mainID)); c != http.StatusOK || string(body) != "MAIN-MP4" {
		t.Fatalf("post-restart main playback = %d %q, want MAIN-MP4", c, string(body))
	}
	if c, body := do2("/api/v1/player/stream?path=" + url.QueryEscape(rel) + "&root_id=" + url.QueryEscape(nas)); c != http.StatusOK || string(body) != "NAS-PAYLOAD" {
		t.Fatalf("post-restart NAS playback = %d %q, want NAS-PAYLOAD", c, string(body))
	}
	// Verify previously paired connected device STILL authenticates after cold restart, receives
	// playable item_id/stream_url in Continue Watching, and streams distinct Main & NAS bytes.
	devGet2 := func(target string) (int, []byte) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, ts2.URL+target, nil)
		req.Header.Set("Authorization", "Bearer "+paired.DeviceToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}
	if c, raw := devGet2("/api/v1/watch/v1/continue-watching"); c != http.StatusOK {
		t.Fatalf("post-restart device continue-watching: %d %s", c, raw)
	} else {
		var dcw struct {
			Items []struct {
				ItemID    string `json:"item_id"`
				StreamURL string `json:"stream_url"`
				RootID    string `json:"root_id"`
				RelPath   string `json:"rel_path"`
			} `json:"items"`
		}
		_ = json.Unmarshal(raw, &dcw)
		byKey := map[string]string{}
		for _, it := range dcw.Items {
			if it.ItemID == "" || it.StreamURL == "" {
				t.Fatalf("post-restart device continue-watching item missing playable item_id/stream_url: %+v", it)
			}
			byKey[it.RootID+"|"+it.RelPath] = it.StreamURL
		}
		if s, b := devGet2(byKey[mainID+"|"+relConverted]); s != http.StatusOK || string(b) != "MAIN-MP4" {
			t.Fatalf("post-restart device main stream = %d %q, want MAIN-MP4", s, string(b))
		}
		if s, b := devGet2(byKey[nas+"|"+rel]); s != http.StatusOK || string(b) != "NAS-PAYLOAD" {
			t.Fatalf("post-restart device NAS stream = %d %q, want NAS-PAYLOAD", s, string(b))
		}
	}
	// Verify cold indexed lookup BEFORE calling /catalog on the restarted server (must resolve via
	// watch_media_index PRIMARY KEY B-tree index with zero table scan).
	{
		var planDetail string
		var id1, id2, id3 int
		if err := reopened.ReadMain().QueryRow(
			"EXPLAIN QUERY PLAN SELECT root_id, rel_path FROM watch_media_index WHERE opaque_id = ? LIMIT 1",
			preItemIDs[nas+"|"+castRel],
		).Scan(&id1, &id2, &id3, &planDetail); err != nil || !strings.Contains(strings.ToUpper(planDetail), "SEARCH WATCH_MEDIA_INDEX USING") {
			t.Fatalf("expected indexed PRIMARY KEY lookup on watch_media_index, got plan=%q err=%v", planDetail, err)
		}
		if s, b := devGet2("/api/v1/watch/v1/stream?item=" + url.QueryEscape(preItemIDs[nas+"|"+castRel])); s != http.StatusOK || string(b) != "CAST-NAS-BYTES" {
			t.Fatalf("cold post-restart device stream before catalog failed: %d %q", s, string(b))
		}
		if hits := srv2.WatchPersistedHits(); hits < 1 {
			t.Fatalf("expected cold post-restart stream to hit persisted watch_media_index (hits=%d, want >= 1)", hits)
		}
	}
	// Verify post-restart device catalog reconstruction, opaque ItemID stability, AND subtitle bytes across BOTH roots.
	if c, raw := devGet2("/api/v1/watch/v1/catalog?include_peers=0"); c != http.StatusOK {
		t.Fatalf("post-restart device catalog: %d %s", c, raw)
	} else {
		var dcat struct {
			Items []struct {
				ItemID      string `json:"item_id"`
				RootID      string `json:"root_id"`
				ProgressKey string `json:"progress_key"`
				StreamURL   string `json:"stream_url"`
				Subtitles   []struct {
					URL string `json:"url"`
				} `json:"subtitles"`
			} `json:"items"`
		}
		_ = json.Unmarshal(raw, &dcat)
		subByRoot := map[string]string{}
		postItemIDs := map[string]string{}
		for _, it := range dcat.Items {
			postItemIDs[it.RootID+"|"+it.ProgressKey] = it.ItemID
			if it.ProgressKey == castRel && len(it.Subtitles) > 0 {
				subByRoot[it.RootID] = it.Subtitles[0].URL
			}
		}
		for _, key := range []string{mainID + "|" + castRel, nas + "|" + castRel, mainID + "|" + dupEpRel, nas + "|" + dupEpRel} {
			if postItemIDs[key] != preItemIDs[key] {
				t.Fatalf("opaque device ItemID drifted across restart for %s: before=%q after=%q", key, preItemIDs[key], postItemIDs[key])
			}
		}
		if subByRoot[mainID] == "" || subByRoot[nas] == "" {
			t.Fatalf("post-restart device catalog missing cast subtitle URLs for both roots: %v", subByRoot)
		}
		if s, b := devGet2(subByRoot[mainID]); s != http.StatusOK || !strings.Contains(string(b), "CAST-MAIN-SUBTITLE") {
			t.Fatalf("post-restart device main subtitle = %d %q", s, string(b))
		}
		if s, b := devGet2(subByRoot[nas]); s != http.StatusOK || !strings.Contains(string(b), "CAST-NAS-SUBTITLE") {
			t.Fatalf("post-restart device NAS subtitle = %d %q", s, string(b))
		}
	}
	// Re-verify exact persisted watch_progress database IDs & UIDs after cold reopen for BOTH movie AND main/NAS TV episodes.
	var postMovieTID, postMovieTMDB int64
	var postMovieType, postMovieUID string
	if err := reopened.ReadMain().QueryRow(
		"SELECT COALESCE(title_id, 0), COALESCE(tmdb_id, 0), media_type, media_uid FROM watch_progress WHERE root_id = ? AND rel_path = ?",
		nas, nasDeviceRel,
	).Scan(&postMovieTID, &postMovieTMDB, &postMovieType, &postMovieUID); err != nil ||
		postMovieTID != wantMovieTitleID || postMovieTMDB != 8299 || postMovieType != "movie" || postMovieUID != fmt.Sprintf("slot:%d", wantMovieSlotID) {
		t.Fatalf("post-restart device-first movie DB identity mismatch: tid=%d tmdb=%d type=%q uid=%q err=%v",
			postMovieTID, postMovieTMDB, postMovieType, postMovieUID, err)
	}
	for _, tc := range wantTV {
		var gotTID, gotEID, gotTMDB int64
		var gotType, gotUID string
		if err := reopened.ReadMain().QueryRow(
			"SELECT COALESCE(title_id, 0), COALESCE(episode_id, 0), COALESCE(tmdb_id, 0), media_type, media_uid FROM watch_progress WHERE root_id = ? AND rel_path = ?",
			tc.rootKey, dupEpRel,
		).Scan(&gotTID, &gotEID, &gotTMDB, &gotType, &gotUID); err != nil ||
			gotTID != tc.tid || gotEID != tc.eid || gotTMDB != tc.tmdb || gotType != "tv" || gotUID != fmt.Sprintf("episode:%d", tc.eid) {
			t.Fatalf("post-restart TV identity mismatch (%q): tid=%d/%d eid=%d/%d tmdb=%d/%d type=%q uid=%q err=%v",
				tc.rootKey, gotTID, tc.tid, gotEID, tc.eid, gotTMDB, tc.tmdb, gotType, gotUID, err)
		}
	}
	// Verify post-restart browser cast-token resolves distinct video & subtitle bytes for both roots.
	for _, tc := range []struct {
		root    string
		wantVid string
		wantSub string
	}{
		{mainID, "CAST-MAIN-BYTES", "CAST-MAIN-SUBTITLE"},
		{nas, "CAST-NAS-BYTES", "CAST-NAS-SUBTITLE"},
	} {
		payload, _ := json.Marshal(map[string]any{"path": castRel, "root_id": tc.root, "subtitle": castSubRel})
		req, _ := http.NewRequest(http.MethodPost, ts2.URL+"/api/v1/player/cast-token", bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(member2)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("post-restart cast-token %s = %d %s", tc.root, resp.StatusCode, string(raw))
		}
		var tok struct {
			StreamURL   string `json:"stream_url"`
			SubtitleURL string `json:"subtitle_url"`
		}
		_ = json.Unmarshal(raw, &tok)
		vResp, err := http.Get(ts2.URL + tok.StreamURL)
		if err != nil {
			t.Fatal(err)
		}
		vb, _ := io.ReadAll(vResp.Body)
		vResp.Body.Close()
		if vResp.StatusCode != http.StatusOK || string(vb) != tc.wantVid {
			t.Fatalf("post-restart cast video %s = %d %q, want %q", tc.root, vResp.StatusCode, string(vb), tc.wantVid)
		}
		sResp, err := http.Get(ts2.URL + tok.SubtitleURL)
		if err != nil {
			t.Fatal(err)
		}
		sb, _ := io.ReadAll(sResp.Body)
		sResp.Body.Close()
		if sResp.StatusCode != http.StatusOK || !strings.Contains(string(sb), tc.wantSub) {
			t.Fatalf("post-restart cast subtitle %s = %d %q, want %q", tc.root, sResp.StatusCode, string(sb), tc.wantSub)
		}
	}
}

func TestConnectedDeviceStreamsAndSubtitlesBeyond500FileCap(t *testing.T) {
	e := newRootsEnv(t)
	// Create 504 bulk files plus an excluded sample inside the first 500 names, plus items #505..#508
	// sorting strictly past the 500-file default page (including Creators/... and an MKV for real GET remux).
	for i := 1; i <= 504; i++ {
		writeFile(t, e.mainDir, fmt.Sprintf("Movies/Bulk/Bulk_%03d.mp4", i), "filler")
	}
	const excludedSample = "Movies/Bulk/Bulk_010_sample.mp4"
	writeFile(t, e.mainDir, excludedSample, "SAMPLE-SHOULD-BE-EXCLUDED")
	const catalogedBeyond = "Movies/Bulk/Z_Item_505.mp4"
	const catalogedSub = "Movies/Bulk/Z_Item_505.en.srt"
	const uncatalogedBeyond = "Movies/Bulk/Z_Item_506.mp4"
	const uncatalogedSub = "Movies/Bulk/Z_Item_506.en.srt"
	const creatorRel = "Creators/TechChannel/Z_Creator_507.mp4"
	const creatorSub = "Creators/TechChannel/Z_Creator_507.en.srt"
	const remuxRel = "Movies/Bulk/Z_Remux_508.mkv"
	writeFile(t, e.mainDir, catalogedBeyond, "BEYOND-505-VIDEO")
	writeFile(t, e.mainDir, catalogedSub, "1\n00:00:01,000 --> 00:00:02,000\nBEYOND-505-SUB\n")
	writeFile(t, e.mainDir, uncatalogedBeyond, "BEYOND-506-VIDEO")
	writeFile(t, e.mainDir, uncatalogedSub, "1\n00:00:01,000 --> 00:00:02,000\nBEYOND-506-SUB\n")
	writeFile(t, e.mainDir, creatorRel, "CREATOR-507-VIDEO")
	writeFile(t, e.mainDir, creatorSub, "1\n00:00:01,000 --> 00:00:02,000\nCREATOR-507-SUB\n")
	writeFile(t, e.mainDir, remuxRel, "REMUX-508-BYTES")

	// Install a deterministic fake ffmpeg binary on PATH so concurrent GET /remux exercises the
	// full resolver, authorization, demuxer selection, remux semaphore, subprocess spawn, and streamed bytes.
	if runtime.GOOS != "windows" {
		fakeBin := t.TempDir()
		fakeFFmpeg := filepath.Join(fakeBin, "ffmpeg")
		fakeScript := "#!/bin/sh\nin=\"\"\nwhile [ $# -gt 0 ]; do\n  if [ \"$1\" = \"-i\" ]; then shift; in=\"$1\"; fi\n  shift\ndone\nprintf 'REMUXED:'\ncat \"$in\"\n"
		if err := os.WriteFile(fakeFFmpeg, []byte(fakeScript), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	}

	// Import #505 into catalog DB; leave #506 uncataloged to test both fast path and uncapped walk fallback.
	if c, b := e.do(t, e.owner, "", http.MethodPost, "/api/v1/scanner/import", map[string]any{
		"items": []map[string]any{{"rel_path": catalogedBeyond, "kind": "movie", "title": "Beyond Cap 505", "year": 2025, "tmdb_id": 9505}},
	}); c != http.StatusOK {
		t.Fatalf("import 505: %d %s", c, b)
	}

	// Pair a connected watch device.
	c, raw := e.do(t, nil, "", http.MethodPost, "/api/v1/connect/v1/quick-code", map[string]any{
		"device_name": "Large Library TV", "platform": "tvos",
	})
	if c != http.StatusCreated && c != http.StatusOK {
		t.Fatalf("quick-code: %d %s", c, raw)
	}
	var qc struct {
		DisplayCode string `json:"display_code"`
		PollSecret  string `json:"poll_secret"`
	}
	_ = json.Unmarshal(raw, &qc)
	if c, raw = e.do(t, e.member, "", http.MethodPost, "/api/v1/connect/quick-code/approve", map[string]any{
		"code": qc.DisplayCode,
	}); c != http.StatusOK {
		t.Fatalf("approve: %d %s", c, raw)
	}
	c, raw = e.do(t, nil, "", http.MethodPost, "/api/v1/connect/v1/quick-code/poll", map[string]any{
		"poll_secret": qc.PollSecret,
	})
	if c != http.StatusOK {
		t.Fatalf("poll: %d %s", c, raw)
	}
	var paired struct {
		DeviceToken string `json:"device_token"`
	}
	_ = json.Unmarshal(raw, &paired)

	devGet := func(ctx context.Context, target string) (int, []byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, e.ts.URL+target, nil)
		if err != nil {
			return 0, nil, err
		}
		req.Header.Set("Authorization", "Bearer "+paired.DeviceToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b, nil
	}

	// Default unpaginated catalog call on a 508-eligible-file library (plus 1 excluded sample) must
	// accurately report exact total=508, len=500, and has_more=true (never counting excluded samples
	// and never capping total at 501).
	status, rawDef, err := devGet(context.Background(), "/api/v1/watch/v1/catalog?include_peers=0")
	if err != nil || status != http.StatusOK {
		t.Fatalf("default device catalog: %d %s (err=%v)", status, string(rawDef), err)
	}
	var defPage struct {
		Total   int               `json:"total"`
		HasMore bool              `json:"has_more"`
		Items   []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(rawDef, &defPage); err != nil {
		t.Fatal(err)
	}
	if defPage.Total != 508 || !defPage.HasMore || len(defPage.Items) != 500 {
		t.Fatalf("default catalog on 508-file+1-sample library: total=%d len=%d has_more=%v, want 508/500/true",
			defPage.Total, len(defPage.Items), defPage.HasMore)
	}

	// Discover items #505, #506, Creators #507, and MKV remux #508 purely through the PUBLIC paginated catalog API.
	status, rawPage, err := devGet(context.Background(), "/api/v1/watch/v1/catalog?include_peers=0&offset=500&limit=50")
	if err != nil || status != http.StatusOK {
		t.Fatalf("paginated device catalog: %d %s (err=%v)", status, string(rawPage), err)
	}
	var page struct {
		Total   int  `json:"total"`
		HasMore bool `json:"has_more"`
		Items   []struct {
			ItemID      string `json:"item_id"`
			ProgressKey string `json:"progress_key"`
			StreamURL   string `json:"stream_url"`
			RemuxURL    string `json:"remux_url"`
			Subtitles   []struct {
				URL string `json:"url"`
			} `json:"subtitles"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rawPage, &page); err != nil {
		t.Fatal(err)
	}
	if page.Total != 508 || page.HasMore || len(page.Items) != 8 {
		t.Fatalf("paginated catalog missed beyond-500 items or wrong total/has_more: total=%d has_more=%v pageLen=%d", page.Total, page.HasMore, len(page.Items))
	}
	byKey := map[string]struct {
		id, streamURL, remuxURL, subURL string
	}{}
	for _, it := range page.Items {
		subURL := ""
		if len(it.Subtitles) > 0 {
			subURL = it.Subtitles[0].URL
		}
		byKey[it.ProgressKey] = struct{ id, streamURL, remuxURL, subURL string }{it.ItemID, it.StreamURL, it.RemuxURL, subURL}
	}
	item505, ok505 := byKey[catalogedBeyond]
	item506, ok506 := byKey[uncatalogedBeyond]
	item507, ok507 := byKey[creatorRel]
	item508, ok508 := byKey[remuxRel]
	if !ok505 || !ok506 || !ok507 || !ok508 || item505.streamURL == "" || item505.subURL == "" || item506.streamURL == "" || item506.subURL == "" || item507.streamURL == "" || item507.subURL == "" || item508.remuxURL == "" {
		t.Fatalf("beyond-500/Creator/remux items missing URLs from paginated catalog: 505=%+v 506=%+v 507=%+v 508=%+v", item505, item506, item507, item508)
	}

	// Walk all 508 items using keyset cursor pagination (?cursor=...&limit=200) to verify O(log N)
	// deep pagination returns exact 508 unique items with zero duplicates or omissions, and verify
	// an unknown opaque ID returns 404 via the bounded cold-miss path.
	{
		var planDetail string
		var id1, id2, id3 int
		if err := e.dbm.ReadMain().QueryRow(
			"EXPLAIN QUERY PLAN SELECT opaque_id FROM watch_media_index WHERE (sort_name, opaque_id) > (?, ?) ORDER BY sort_name ASC, opaque_id ASC LIMIT 50",
			"m", "0",
		).Scan(&id1, &id2, &id3, &planDetail); err != nil {
			t.Fatalf("EXPLAIN QUERY PLAN cursor query failed: %v", err)
		}
		upperPlan := strings.ToUpper(planDetail)
		if !strings.Contains(upperPlan, "SEARCH") || !strings.Contains(upperPlan, "IDX_WATCH_MEDIA_INDEX_SORT") || strings.Contains(upperPlan, "SCAN") {
			t.Fatalf("cursor pagination query must use indexed range SEARCH on idx_watch_media_index_sort (no SCAN): plan=%q", planDetail)
		}
		seenCursor := map[string]bool{}
		cursor := ""
		for hops := 0; hops < 10; hops++ {
			qURL := "/api/v1/watch/v1/catalog?include_peers=0&limit=200"
			if cursor != "" {
				qURL += "&cursor=" + url.QueryEscape(cursor)
			}
			st, rawC, gerr := devGet(context.Background(), qURL)
			if gerr != nil || st != http.StatusOK {
				t.Fatalf("cursor page hop=%d failed: %d %s (err=%v)", hops, st, string(rawC), gerr)
			}
			var cp struct {
				Total      int    `json:"total"`
				HasMore    bool   `json:"has_more"`
				NextCursor string `json:"next_cursor"`
				Items      []struct {
					ItemID string `json:"item_id"`
				} `json:"items"`
			}
			if err := json.Unmarshal(rawC, &cp); err != nil {
				t.Fatal(err)
			}
			for _, it := range cp.Items {
				if seenCursor[it.ItemID] {
					t.Fatalf("cursor pagination returned duplicate item_id %q", it.ItemID)
				}
				seenCursor[it.ItemID] = true
			}
			if !cp.HasMore {
				break
			}
			if cp.NextCursor == "" {
				t.Fatalf("cursor page hop=%d has_more=true without next_cursor", hops)
			}
			cursor = cp.NextCursor
		}
		if len(seenCursor) != 508 {
			t.Fatalf("cursor pagination collected %d unique items, want 508", len(seenCursor))
		}
		// Unknown opaque ID must return 404 cleanly without scanning media tables.
		if st, _, gerr := devGet(context.Background(), "/api/v1/watch/v1/stream?item=deadbeefdeadbeefdeadbeefdeadbeef"); gerr != nil || st != http.StatusNotFound {
			t.Fatalf("unknown opaque ID stream = %d (err=%v), want 404", st, gerr)
		}
	}

	// Verify unified sample eligibility policy: excluded sample files are rejected by BOTH device
	// and browser progress endpoints so they can never be advertised in Continue Watching.
	{
		sb, _ := json.Marshal(map[string]any{"progress_key": excludedSample, "position_s": 30, "duration_s": 300})
		sreq, _ := http.NewRequest(http.MethodPut, e.ts.URL+"/api/v1/watch/v1/progress", bytes.NewReader(sb))
		sreq.Header.Set("Authorization", "Bearer "+paired.DeviceToken)
		sreq.Header.Set("Content-Type", "application/json")
		sresp, serr := http.DefaultClient.Do(sreq)
		if serr != nil || sresp.StatusCode != http.StatusNotFound {
			t.Fatalf("device PUT progress on excluded sample = %v %v, want 404", serr, sresp)
		}
		sresp.Body.Close()
		if sc, sbody := e.do(t, e.member, "", http.MethodPut, "/api/v1/player/progress", map[string]any{
			"path": excludedSample, "position_s": 30, "duration_s": 300,
		}); sc != http.StatusNotFound {
			t.Fatalf("browser PUT progress on excluded sample = %d %s, want 404", sc, string(sbody))
		}
	}

	// Allow 16 concurrent streams on the test member so 8 simultaneous video+remux requests +
	// 3 concurrent subtitle requests can stress the 2-connection ReadMain pool without hitting per-user stream caps.
	if _, err := e.dbm.Main.Exec("UPDATE users SET max_streams = 16 WHERE username = 'rootmember'"); err != nil {
		t.Fatal(err)
	}

	// Stress concurrent video, subtitle, Creator, and REAL GET remux requests against the 2-connection
	// ReadMain pool with a tight 5s deadline to prove zero reader-pool deadlock, verify Creators/...
	// playback, and validate real remuxed bytes from the resolver + ffmpeg pipeline.
	stressCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	errCh := make(chan error, 32)
	targets := []struct {
		url, want string
		substr    bool
	}{
		{item505.streamURL, "BEYOND-505-VIDEO", false},
		{item505.subURL, "BEYOND-505-SUB", true},
		{item506.streamURL, "BEYOND-506-VIDEO", false},
		{item506.subURL, "BEYOND-506-SUB", true},
		{item507.streamURL, "CREATOR-507-VIDEO", false},
		{item507.subURL, "CREATOR-507-SUB", true},
		{item508.remuxURL, "REMUXED:REMUX-508-BYTES", false},
	}
	for round := 0; round < 2; round++ {
		for _, tgt := range targets {
			if tgt.substr && round > 0 {
				// Keep simultaneous subtitle requests within subtitleSem (cap 4) while still running
				// 3 concurrent subtitles + 6 concurrent video streams + 2 concurrent real GET remuxes.
				continue
			}
			wg.Add(1)
			go func(u, want string, substr bool) {
				defer wg.Done()
				st, body, gerr := devGet(stressCtx, u)
				if gerr != nil {
					errCh <- fmt.Errorf("%s: %w", u, gerr)
					return
				}
				if st != http.StatusOK {
					errCh <- fmt.Errorf("%s: status=%d body=%q", u, st, string(body))
					return
				}
				if substr {
					if !strings.Contains(string(body), want) {
						errCh <- fmt.Errorf("%s: got %q, want substring %q", u, string(body), want)
					}
				} else if string(body) != want {
					errCh <- fmt.Errorf("%s: got %q, want %q", u, string(body), want)
				}
			}(tgt.url, tgt.want, tgt.substr)
		}
	}
	wg.Wait()
	close(errCh)
	for cerr := range errCh {
		t.Fatalf("concurrent beyond-500 playback/remux failed: %v", cerr)
	}

	// Verify restricted child viewer authorization on BOTH warm (in-memory watchIDIndex) and cold
	// (fresh server backed by persisted watch_media_index) lookups: allowed item #505 succeeds,
	// while forbidden items #506 and #508 are denied even though they exist in both indexes.
	{
		var title505ID int64
		if err := e.dbm.ReadMain().QueryRow("SELECT id FROM titles WHERE tmdb_id = 9505 LIMIT 1").Scan(&title505ID); err != nil {
			t.Fatal(err)
		}
		if c, raw := e.do(t, e.owner, "", http.MethodPost, "/api/v1/users/"+e.kidID+"/title-allowlist", map[string]any{"title_id": title505ID}); c >= 300 {
			t.Fatalf("grant child allowlist for title #505: %d %s", c, raw)
		}
		var kidUserID int64
		if err := e.dbm.ReadMain().QueryRow("SELECT id FROM users WHERE username = 'rootkid' LIMIT 1").Scan(&kidUserID); err != nil {
			t.Fatal(err)
		}
		qr, err := connect.NewService(e.dbm).CreateQRPairPass(context.Background(), kidUserID, "test-srv", "Test", e.ts.URL)
		if err != nil {
			t.Fatalf("create child QR pass: %v", err)
		}
		cRedeem, rawRedeem := e.do(t, nil, "", http.MethodPost, "/api/v1/connect/v1/redeem", map[string]any{
			"code": qr.Code, "device_name": "Child Tablet", "platform": "ios",
		})
		if cRedeem != http.StatusCreated && cRedeem != http.StatusOK {
			t.Fatalf("redeem child QR: %d %s", cRedeem, rawRedeem)
		}
		var cPaired struct {
			DeviceToken string `json:"device_token"`
		}
		_ = json.Unmarshal(rawRedeem, &cPaired)
		checkChild := func(baseURL, phase string) {
			t.Helper()
			call := func(target string) (int, []byte) {
				req, _ := http.NewRequest(http.MethodGet, baseURL+target, nil)
				req.Header.Set("Authorization", "Bearer "+cPaired.DeviceToken)
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				b, _ := io.ReadAll(resp.Body)
				return resp.StatusCode, b
			}
			if st, b := call(item505.streamURL); st != http.StatusOK || string(b) != "BEYOND-505-VIDEO" {
				t.Fatalf("child %s allowed stream = %d %q, want 200 BEYOND-505-VIDEO", phase, st, string(b))
			}
			if st, b := call(item506.streamURL); st != http.StatusNotFound && st != http.StatusForbidden {
				t.Fatalf("child %s forbidden stream #506 = %d %q, want 404/403", phase, st, string(b))
			}
			if st, b := call(item508.remuxURL); st != http.StatusNotFound && st != http.StatusForbidden {
				t.Fatalf("child %s forbidden remux #508 = %d %q, want 404/403", phase, st, string(b))
			}
		}
		// Warm lookup (watchIDIndex populated by member catalog above).
		checkChild(e.ts.URL, "warm")
		// Cold lookup (fresh api.Server with empty watchIDIndex, hitting persisted watch_media_index).
		cfgCold, err := config.Load("127.0.0.1", 0, filepath.Join(filepath.Dir(e.base), "config"))
		if err != nil {
			t.Fatal(err)
		}
		srvCold := api.NewServer(cfgCold, e.dbm, auth.NewService(e.dbm, 168), events.NewBus(e.dbm), jobs.NewQueue(e.dbm))
		tsCold := httptest.NewServer(srvCold.Handler())
		defer tsCold.Close()
		checkChild(tsCold.URL, "cold")
		if srvCold.WatchPersistedHits() < 3 {
			t.Fatalf("expected cold restricted-viewer checks to hit persisted watch_media_index (>= 3 hits), got %d", srvCold.WatchPersistedHits())
		}
	}

	// Save progress on #505 and confirm device Continue Watching returns a directly playable item_id/stream_url.
	pb, _ := json.Marshal(map[string]any{"progress_key": catalogedBeyond, "position_s": 210, "duration_s": 3600})
	preq, _ := http.NewRequest(http.MethodPut, e.ts.URL+"/api/v1/watch/v1/progress", bytes.NewReader(pb))
	preq.Header.Set("Authorization", "Bearer "+paired.DeviceToken)
	preq.Header.Set("Content-Type", "application/json")
	presp, err := http.DefaultClient.Do(preq)
	if err != nil || presp.StatusCode != http.StatusOK {
		t.Fatalf("put progress 505: %v %v", err, presp)
	}
	presp.Body.Close()

	st, rawCW, err := devGet(context.Background(), "/api/v1/watch/v1/continue-watching")
	if err != nil || st != http.StatusOK {
		t.Fatalf("device continue-watching 505: %d %s (err=%v)", st, string(rawCW), err)
	}
	var cw struct {
		Items []struct {
			ItemID    string `json:"item_id"`
			StreamURL string `json:"stream_url"`
			RelPath   string `json:"rel_path"`
		} `json:"items"`
	}
	_ = json.Unmarshal(rawCW, &cw)
	foundCW505 := false
	for _, it := range cw.Items {
		if it.RelPath == catalogedBeyond {
			foundCW505 = true
			if it.ItemID != item505.id || it.StreamURL == "" {
				t.Fatalf("device continue-watching 505 returned wrong playback id: %+v want %s", it, item505.id)
			}
			s2, b2, gerr := devGet(context.Background(), it.StreamURL)
			if gerr != nil || s2 != http.StatusOK || string(b2) != "BEYOND-505-VIDEO" {
				t.Fatalf("streaming #505 from continue-watching stream_url failed: %d %q (err=%v)", s2, string(b2), gerr)
			}
		}
	}
	if !foundCW505 {
		t.Fatalf("beyond-500 item #505 missing from device continue-watching: %s", string(rawCW))
	}
}

func TestHistoricalRootRepairAndRealImporterPersistence(t *testing.T) {
	ctx := context.Background()
	e := newRootsEnv(t)
	mainID := e.list(t).Roots[0].ID

	// 1. Simulate an already-seeded installation upgraded with a historical imported download
	// whose final_root_id is still empty, while only the main root exists.
	resT, err := e.dbm.Main.Exec(
		`INSERT INTO titles (tmdb_id, media_type, title, year, monitored, created_at, updated_at)
		 VALUES (8801, 'movie', 'Historical Seeded Film', 2023, 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`)
	if err != nil {
		t.Fatal(err)
	}
	histTitleID, _ := resT.LastInsertId()
	resDL, err := e.dbm.Main.Exec(
		`INSERT INTO downloads (title_id, release_title, protocol, state, final_path, final_root_id, created_at, updated_at)
		 VALUES (?, 'Historical.Seeded.2023', 'usenet', 'imported', 'Movies/Historical Seeded Film (2023)/Historical Seeded Film (2023).mkv', '', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		histTitleID)
	if err != nil {
		t.Fatal(err)
	}
	histDLID, _ := resDL.LastInsertId()

	// EnsureSeeded on an already-seeded installation MUST repair empty final_root_id rows.
	libSvc := library.New(e.dbm, library.Options{
		MainPath: func(context.Context) string { return e.mainDir },
	})
	if err := libSvc.EnsureSeeded(ctx); err != nil {
		t.Fatalf("EnsureSeeded repair: %v", err)
	}
	// Now add a secondary NAS root and reassign the title to NAS; History MUST stay pinned to mainID!
	nasID := e.addRoot(t, "nas-import", "any")
	nasDir := filepath.Join(e.base, "nas-import")
	if _, err := e.dbm.Main.Exec(
		`INSERT INTO title_locations (title_id, root_id, folder_rel, source, created_at, updated_at)
		 VALUES (?, ?, 'Movies/Historical Seeded Film (2023)', 'owner', '2026-01-02T00:00:00Z', '2026-01-02T00:00:00Z')`,
		histTitleID, nasID); err != nil {
		t.Fatal(err)
	}
	var repairedRoot string
	if err := e.dbm.ReadMain().QueryRow("SELECT final_root_id FROM downloads WHERE id = ?", histDLID).Scan(&repairedRoot); err != nil || repairedRoot != mainID {
		t.Fatalf("repaired historical download final_root_id = %q (err=%v), want mainID %q", repairedRoot, err, mainID)
	}

	// 2. Run a REAL single-file import into the secondary NAS root with MediaRoot wired, then
	// detach title_id/slot_id and reassign the title back to main -> final_root_id & slots.root_id MUST stay NAS!
	stageDir := filepath.Join(e.base, "staging")
	if err := os.MkdirAll(stageDir, 0o750); err != nil {
		t.Fatal(err)
	}
	srcFile := filepath.Join(stageDir, "Real.NAS.Import.2026.mp4")
	if err := os.WriteFile(srcFile, bytes.Repeat([]byte("REAL-IMPORT-BYTES-"), 64), 0o600); err != nil {
		t.Fatal(err)
	}
	rMT, err := e.dbm.Main.Exec(
		`INSERT INTO titles (tmdb_id, media_type, title, year, monitored, created_at, updated_at)
		 VALUES (8802, 'movie', 'Real NAS Import', 2026, 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`)
	if err != nil {
		t.Fatal(err)
	}
	realTitleID, _ := rMT.LastInsertId()
	rMS, err := e.dbm.Main.Exec(
		`INSERT INTO slots (title_id, label, profile, status, created_at, updated_at)
		 VALUES (?, '1080p', 'any', 'wanted', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, realTitleID)
	if err != nil {
		t.Fatal(err)
	}
	realSlotID, _ := rMS.LastInsertId()
	if _, err := e.dbm.Main.Exec(
		`INSERT INTO title_locations (title_id, root_id, folder_rel, source, created_at, updated_at)
		 VALUES (?, ?, 'Movies/Real NAS Import (2026)', 'owner', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		realTitleID, nasID); err != nil {
		t.Fatal(err)
	}
	rDL, err := e.dbm.Main.Exec(
		`INSERT INTO downloads (title_id, slot_id, release_title, protocol, state, staging_path, created_at, updated_at)
		 VALUES (?, ?, 'Real.NAS.Import.2026.1080p', 'usenet', 'completed', ?, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		realTitleID, realSlotID, srcFile)
	if err != nil {
		t.Fatal(err)
	}
	realDLID, _ := rDL.LastInsertId()

	imp := importer.New(e.dbm, downloads.NewService(e.dbm), events.NewBus(e.dbm), importer.Config{
		StagingDir: func(context.Context) string { return stageDir },
		MediaRoot: func(ctx context.Context) (string, string) {
			if tid, ok := library.TitleFromContext(ctx); ok && tid == realTitleID {
				return nasID, nasDir
			}
			return mainID, e.mainDir
		},
	}, importer.Options{StableFor: 0, VerifyMediaHeaders: false})
	if res, err := imp.ImportOne(ctx, realDLID, srcFile); err != nil || res.Status != "imported" {
		t.Fatalf("real ImportOne into NAS root failed: res=%+v err=%v", res, err)
	}
	// Detach title_id/slot_id and reassign title_locations back to mainID; persisted root MUST stay nasID!
	if _, err := e.dbm.Main.Exec("UPDATE downloads SET title_id = NULL, slot_id = NULL WHERE id = ?", realDLID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.dbm.Main.Exec("UPDATE title_locations SET root_id = ? WHERE title_id = ?", mainID, realTitleID); err != nil {
		t.Fatal(err)
	}
	var gotDLRoot, gotSlotRoot string
	if err := e.dbm.ReadMain().QueryRow("SELECT final_root_id FROM downloads WHERE id = ?", realDLID).Scan(&gotDLRoot); err != nil || gotDLRoot != nasID {
		t.Fatalf("real import downloads.final_root_id = %q (err=%v), want nasID %q", gotDLRoot, err, nasID)
	}
	if err := e.dbm.ReadMain().QueryRow("SELECT COALESCE(root_id, '') FROM slots WHERE id = ?", realSlotID).Scan(&gotSlotRoot); err != nil || gotSlotRoot != nasID {
		t.Fatalf("real import slots.root_id = %q (err=%v), want nasID %q", gotSlotRoot, err, nasID)
	}

	// 3. Multi-root unresolvable historical download regression: an orphaned download with
	// final_root_id='' whose file is absent from all roots MUST NOT cause EnsureSeeded/ListRoots
	// to recurse or fail when multiple roots exist, AND MUST stay visibly unresolved (RootID==""
	// and RootUnresolved==true) even when its title is later reassigned to NAS!
	rAmbT, err := e.dbm.Main.Exec(
		`INSERT INTO titles (tmdb_id, media_type, title, year, monitored, created_at, updated_at)
		 VALUES (8803, 'movie', 'Ambiguous Two-Root Film', 2022, 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`)
	if err != nil {
		t.Fatal(err)
	}
	ambTitleID, _ := rAmbT.LastInsertId()
	rAmbDL, err := e.dbm.Main.Exec(
		`INSERT INTO downloads (title_id, release_title, protocol, state, final_path, final_root_id, created_at, updated_at)
		 VALUES (?, 'Orphaned.MultiRoot.Missing.2026', 'usenet', 'imported', 'Movies/Gone (2026)/Gone (2026).mkv', '', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		ambTitleID,
	)
	if err != nil {
		t.Fatal(err)
	}
	ambDLID, _ := rAmbDL.LastInsertId()
	libSvc2 := library.New(e.dbm, library.Options{
		MainPath: func(context.Context) string { return e.mainDir },
	})
	if err := libSvc2.EnsureSeeded(ctx); err != nil {
		t.Fatalf("EnsureSeeded with multi-root unresolvable download: %v", err)
	}
	rootsList, err := libSvc2.ListRoots(ctx)
	if err != nil || len(rootsList) < 2 {
		t.Fatalf("ListRoots after multi-root unresolvable download: len=%d err=%v", len(rootsList), err)
	}
	dlSvcCheck := downloads.NewService(e.dbm)
	beforeAmb, err := dlSvcCheck.GetDownload(ctx, ambDLID)
	if err != nil || beforeAmb.RootID != "" || !beforeAmb.RootUnresolved {
		t.Fatalf("ambiguous historical download before reassignment: root=%q unresolved=%v err=%v, want empty/true", beforeAmb.RootID, beforeAmb.RootUnresolved, err)
	}
	// Reassign the title to NAS; the unresolved historical download MUST NOT silently drift to NAS.
	if _, err := e.dbm.Main.Exec(
		`INSERT INTO title_locations (title_id, root_id, folder_rel, source, created_at, updated_at)
		 VALUES (?, ?, 'Movies/Ambiguous Two-Root Film (2022)', 'owner', '2026-01-03T00:00:00Z', '2026-01-03T00:00:00Z')`,
		ambTitleID, nasID); err != nil {
		t.Fatal(err)
	}
	afterAmb, err := dlSvcCheck.GetDownload(ctx, ambDLID)
	if err != nil || afterAmb.RootID != "" || !afterAmb.RootUnresolved {
		t.Fatalf("ambiguous historical download drifted after title reassignment: root=%q unresolved=%v err=%v, want empty/true", afterAmb.RootID, afterAmb.RootUnresolved, err)
	}
	// Simulate a full process restart (fresh library.Service + EnsureSeeded): the unresolved
	// historical row MUST NOT be overwritten with the reassigned title_locations root on boot.
	libSvcRestart := library.New(e.dbm, library.Options{
		MainPath: func(context.Context) string { return e.mainDir },
	})
	if err := libSvcRestart.EnsureSeeded(ctx); err != nil {
		t.Fatalf("EnsureSeeded on restart after reassignment: %v", err)
	}
	afterRestartAmb, err := dlSvcCheck.GetDownload(ctx, ambDLID)
	if err != nil || afterRestartAmb.RootID != "" || !afterRestartAmb.RootUnresolved {
		t.Fatalf("ambiguous historical download drifted after restart: root=%q unresolved=%v err=%v, want empty/true", afterRestartAmb.RootID, afterRestartAmb.RootUnresolved, err)
	}

	// 4. Imported download attached to a slot whose slots.root_id is later mutated (upgrade/prune/restore):
	// historical download MUST NOT borrow mutable slots.root_id when final_root_id is unresolved.
	rSlotDrift, err := e.dbm.Main.Exec(
		`INSERT INTO slots (title_id, label, profile, status, file_path, root_id, created_at, updated_at)
		 VALUES (?, '1080p', 'any', 'available', 'Movies/Upgraded.mkv', ?, '2026-01-04T00:00:00Z', '2026-01-04T00:00:00Z')`,
		ambTitleID, nasID)
	if err != nil {
		t.Fatal(err)
	}
	driftSlotID, _ := rSlotDrift.LastInsertId()
	rSlotDL, err := e.dbm.Main.Exec(
		`INSERT INTO downloads (title_id, slot_id, release_title, protocol, state, final_path, final_root_id, created_at, updated_at)
		 VALUES (?, ?, 'Historical.Slot.Upgrade.2022', 'usenet', 'imported', 'Movies/OldCopy.mkv', '', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		ambTitleID, driftSlotID)
	if err != nil {
		t.Fatal(err)
	}
	slotDLID, _ := rSlotDL.LastInsertId()
	if gotSlotDL, err := dlSvcCheck.GetDownload(ctx, slotDLID); err != nil || gotSlotDL.RootID != "" || !gotSlotDL.RootUnresolved {
		t.Fatalf("historical imported download borrowed mutable slots.root_id: root=%q unresolved=%v err=%v, want empty/true", gotSlotDL.RootID, gotSlotDL.RootUnresolved, err)
	}
}

func TestRestrictedViewerGlobalPaginationAcross250ItemsAndMultipleRoots(t *testing.T) {
	e := newRootsEnv(t)
	nasID := e.addRoot(t, "nas-kid-pages", "any")
	nasDir := filepath.Join(e.base, "nas-kid-pages")

	// Create 260 eligible files across BOTH main (130) and NAS (130), deliberately sharing
	// identical basenames across roots to exercise equal-name tie-breaking and >200 allowlist pairs.
	var kidUserID int64
	if err := e.dbm.ReadMain().QueryRow("SELECT id FROM users WHERE username = 'rootkid' LIMIT 1").Scan(&kidUserID); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 130; i++ {
		rel := fmt.Sprintf("Movies/Kid_%03d/Kid_%03d.mp4", i, i)
		writeFile(t, e.mainDir, rel, fmt.Sprintf("MAIN-%03d", i))
		writeFile(t, nasDir, rel, fmt.Sprintf("NAS-%03d", i))
		// Seed direct title + slot rows and grant both titles to the restricted child allowlist.
		for rootIdx, rootVal := range []string{"", nasID} {
			tmdb := 50000 + i*10 + rootIdx
			resT, err := e.dbm.Main.Exec(
				`INSERT INTO titles (tmdb_id, media_type, title, year, monitored, created_at, updated_at)
				 VALUES (?, 'movie', ?, 2025, 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
				tmdb, fmt.Sprintf("Kid Film %03d (%d)", i, rootIdx),
			)
			if err != nil {
				t.Fatal(err)
			}
			tid, _ := resT.LastInsertId()
			var ridArg any
			if rootVal != "" {
				ridArg = rootVal
			}
			if _, err := e.dbm.Main.Exec(
				`INSERT INTO slots (title_id, label, profile, status, file_path, root_id, created_at, updated_at)
				 VALUES (?, '1080p', 'any', 'available', ?, ?, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
				tid, rel, ridArg,
			); err != nil {
				t.Fatal(err)
			}
			if _, err := e.dbm.Main.Exec(
				`INSERT INTO kids_title_allowlist (kid_user_id, title_id, created_at) VALUES (?, ?, '2026-01-01T00:00:00Z')`,
				kidUserID, tid,
			); err != nil {
				t.Fatal(err)
			}
		}
	}

	qr, err := connect.NewService(e.dbm).CreateQRPairPass(context.Background(), kidUserID, "test-srv", "Test", e.ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	cRedeem, rawRedeem := e.do(t, nil, "", http.MethodPost, "/api/v1/connect/v1/redeem", map[string]any{
		"code": qr.Code, "device_name": "Child MultiPage", "platform": "ios",
	})
	if cRedeem != http.StatusCreated && cRedeem != http.StatusOK {
		t.Fatalf("redeem child QR: %d %s", cRedeem, rawRedeem)
	}
	var cPaired struct {
		DeviceToken string `json:"device_token"`
	}
	_ = json.Unmarshal(rawRedeem, &cPaired)

	fetchAllOffset := func() []string {
		t.Helper()
		var all []string
		seen := map[string]bool{}
		for offset := 0; offset < 300; offset += 60 {
			req, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/api/v1/watch/v1/catalog?include_peers=0&offset=%d&limit=60", e.ts.URL, offset), nil)
			req.Header.Set("Authorization", "Bearer "+cPaired.DeviceToken)
			resp, err := http.DefaultClient.Do(req)
			if err != nil || resp.StatusCode != http.StatusOK {
				t.Fatalf("child offset=%d failed: %v %v", offset, err, resp)
			}
			raw, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			var page struct {
				Total   int  `json:"total"`
				HasMore bool `json:"has_more"`
				Items   []struct {
					ItemID string `json:"item_id"`
				} `json:"items"`
			}
			if err := json.Unmarshal(raw, &page); err != nil {
				t.Fatal(err)
			}
			if page.Total != 260 {
				t.Fatalf("child offset=%d total=%d, want 260", offset, page.Total)
			}
			for _, it := range page.Items {
				if seen[it.ItemID] {
					t.Fatalf("child pagination returned duplicate item_id %q at offset=%d", it.ItemID, offset)
				}
				seen[it.ItemID] = true
				all = append(all, it.ItemID)
			}
			if !page.HasMore {
				break
			}
		}
		if len(all) != 260 {
			t.Fatalf("child offset pagination returned %d items, want 260", len(all))
		}
		return all
	}

	// Run offset pagination twice AND keyset cursor pagination once; all three must produce
	// the EXACT same globally ordered sequence of 260 unique item IDs with zero duplicates/omissions.
	run1 := fetchAllOffset()
	run2 := fetchAllOffset()
	for i := range run1 {
		if run1[i] != run2[i] {
			t.Fatalf("child pagination order nondeterministic at index %d: %q != %q", i, run1[i], run2[i])
		}
	}
	var runCursor []string
	cursor := ""
	for hops := 0; hops < 10; hops++ {
		qURL := e.ts.URL + "/api/v1/watch/v1/catalog?include_peers=0&limit=60"
		if cursor != "" {
			qURL += "&cursor=" + url.QueryEscape(cursor)
		}
		req, _ := http.NewRequest(http.MethodGet, qURL, nil)
		req.Header.Set("Authorization", "Bearer "+cPaired.DeviceToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("child cursor hop=%d failed: %v %v", hops, err, resp)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		var cp struct {
			Total      int    `json:"total"`
			HasMore    bool   `json:"has_more"`
			NextCursor string `json:"next_cursor"`
			Items      []struct {
				ItemID string `json:"item_id"`
			} `json:"items"`
		}
		_ = json.Unmarshal(raw, &cp)
		if cp.Total != 260 {
			t.Fatalf("child cursor total=%d, want 260", cp.Total)
		}
		for _, it := range cp.Items {
			runCursor = append(runCursor, it.ItemID)
		}
		if !cp.HasMore {
			break
		}
		cursor = cp.NextCursor
	}
	if len(runCursor) != 260 {
		t.Fatalf("child cursor pagination returned %d items, want 260", len(runCursor))
	}
	for i := range run1 {
		if run1[i] != runCursor[i] {
			t.Fatalf("child cursor pagination diverged from offset order at index %d: %q != %q", i, run1[i], runCursor[i])
		}
	}
}

func TestDeepCursorPaginationUsesIndexedRangeSeekWithinBudget(t *testing.T) {
	e := newRootsEnv(t)
	ctx := context.Background()

	// Seed 10,000 indexed watch_media_index rows with a SPARSE 2,051-item kid allowlist
	// positioned at items 1..50 and 8,000..10,000 (a 7,949-row gap!) plus 10,000 watch_progress rows.
	// Verify:
	//  1. Owner deep cursor uses indexed SEARCH on idx_watch_media_index_sort (no SCAN/TEMP B-TREE).
	//  2. Sparse restricted cursor uses watch_viewer_index PRIMARY KEY (no SCAN/TEMP B-TREE) and
	//     jumps cleanly across the 7,949-row gap from item 50 to item 8,000 well within budget.
	//  3. watch_index_counts maintains exact O(1) totals (all=10000, kid=2051).
	//  4. watch_progress enrichment uses idx_watch_progress_user_lower_rel (no full user scan).
	tx, err := e.dbm.Main.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO watch_media_index
			(opaque_id, root_id, rel_path, name, sort_name, media_type, title, year, size_bytes, ext, catalog_title_id, updated_at)
		VALUES (?, '', ?, ?, ?, 'movie', ?, 2025, 1024, 'mp4', ?, '2026-01-01T00:00:00Z')`)
	if err != nil {
		t.Fatal(err)
	}
	progStmt, err := tx.PrepareContext(ctx, `
		INSERT INTO watch_progress (user_id, root_id, rel_path, media_type, position_s, duration_s, completed, updated_at)
		VALUES (?, '', ?, 'movie', 120, 3600, 0, '2026-01-01T00:00:00Z')`)
	if err != nil {
		t.Fatal(err)
	}
	var kidID int64
	if err := e.dbm.ReadMain().QueryRow("SELECT id FROM users WHERE username = 'rootkid' LIMIT 1").Scan(&kidID); err != nil {
		t.Fatal(err)
	}
	resT, err := tx.ExecContext(ctx, `INSERT INTO titles (tmdb_id, media_type, title, year, monitored, created_at, updated_at) VALUES (91919, 'movie', 'Deep Cursor Kid Title', 2025, 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`)
	if err != nil {
		t.Fatal(err)
	}
	kidTitleID, _ := resT.LastInsertId()
	if _, err := tx.ExecContext(ctx, `INSERT INTO kids_title_allowlist (kid_user_id, title_id, added_by, created_at) VALUES (?, ?, 1, '2026-01-01T00:00:00Z')`, kidID, kidTitleID); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 10000; i++ {
		oid := fmt.Sprintf("deep_%06d", i)
		name := fmt.Sprintf("item_%06d.mp4", i)
		rel := "Movies/" + name
		catTID := int64(0)
		if i <= 50 || i >= 8000 {
			catTID = kidTitleID
		}
		if _, err := stmt.ExecContext(ctx, oid, rel, name, name, name, catTID); err != nil {
			t.Fatal(err)
		}
		if _, err := progStmt.ExecContext(ctx, kidID, rel); err != nil {
			t.Fatal(err)
		}
	}
	_ = stmt.Close()
	_ = progStmt.Close()
	if _, err := tx.ExecContext(ctx, `
		INSERT OR IGNORE INTO watch_viewer_index(user_id, opaque_id, sort_name)
		SELECT ka.kid_user_id, w.opaque_id, w.sort_name
		FROM kids_title_allowlist ka
		INNER JOIN watch_media_index w ON w.catalog_title_id = ka.title_id`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO watch_index_counts(scope_key, item_count) SELECT 'all', COUNT(*) FROM watch_media_index"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO watch_index_counts(scope_key, item_count) SELECT 'user:' || user_id, COUNT(*) FROM watch_viewer_index GROUP BY user_id"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Verify O(1) incrementally maintained counts.
	var allCnt, kidCnt int
	if err := e.dbm.ReadMain().QueryRowContext(ctx, "SELECT item_count FROM watch_index_counts WHERE scope_key = 'all'").Scan(&allCnt); err != nil || allCnt != 10000 {
		t.Fatalf("watch_index_counts(all) = %d (err=%v), want 10000", allCnt, err)
	}
	if err := e.dbm.ReadMain().QueryRowContext(ctx, "SELECT item_count FROM watch_index_counts WHERE scope_key = ?", fmt.Sprintf("user:%d", kidID)).Scan(&kidCnt); err != nil || kidCnt != 2051 {
		t.Fatalf("watch_index_counts(kid) = %d (err=%v), want 2051", kidCnt, err)
	}

	assertPlanContains := func(label, q string, mustHave []string, args ...any) {
		t.Helper()
		rows, err := e.dbm.ReadMain().QueryContext(ctx, "EXPLAIN QUERY PLAN "+q, args...)
		if err != nil {
			t.Fatalf("%s EXPLAIN failed: %v", label, err)
		}
		defer rows.Close()
		var details []string
		for rows.Next() {
			var a, b, c int
			var d string
			if rows.Scan(&a, &b, &c, &d) == nil {
				details = append(details, d)
			}
		}
		joined := strings.ToUpper(strings.Join(details, " | "))
		for _, tok := range mustHave {
			if !strings.Contains(joined, tok) {
				t.Fatalf("%s plan missing %q: %s", label, tok, joined)
			}
		}
		if strings.Contains(joined, "SCAN") || strings.Contains(joined, "TEMP B-TREE") {
			t.Fatalf("%s must not SCAN or build TEMP B-TREE, got: %s", label, joined)
		}
	}

	ownerQ := `SELECT opaque_id, sort_name FROM watch_media_index WHERE (sort_name, opaque_id) > (?, ?) ORDER BY sort_name ASC, opaque_id ASC LIMIT 50`
	assertPlanContains("owner deep cursor", ownerQ, []string{"SEARCH", "IDX_WATCH_MEDIA_INDEX_SORT"}, "item_009000.mp4", "deep_009000")

	kidSparseQ := `SELECT w.opaque_id, w.sort_name
		FROM watch_viewer_index vi
		INNER JOIN watch_media_index w ON w.opaque_id = vi.opaque_id
		WHERE vi.user_id = ?
		  AND (vi.sort_name, vi.opaque_id) > (?, ?)
		ORDER BY vi.sort_name ASC, vi.opaque_id ASC LIMIT 50`
	assertPlanContains("sparse restricted cursor", kidSparseQ, []string{"SEARCH", "PRIMARY KEY"}, kidID, "item_000050.mp4", "deep_000050")

	// Measure sparse restricted jump across the 7,949-row gap (page 2 right after item 50 -> must start at 8,000!).
	kStart := time.Now()
	kRows, err := e.dbm.ReadMain().QueryContext(ctx, kidSparseQ, kidID, "item_000050.mp4", "deep_000050")
	if err != nil {
		t.Fatal(err)
	}
	var kidGot []string
	for kRows.Next() {
		var oid, sn string
		if kRows.Scan(&oid, &sn) == nil {
			kidGot = append(kidGot, oid)
		}
	}
	_ = kRows.Close()
	if len(kidGot) != 50 || kidGot[0] != "deep_008000" || kidGot[49] != "deep_008049" || time.Since(kStart) > 100*time.Millisecond {
		t.Fatalf("sparse restricted jump: len=%d first=%q last=%q elapsed=%v, want 50 deep_008000..deep_008049 within 100ms",
			len(kidGot), firstOrEmpty(kidGot), lastOrEmpty(kidGot), time.Since(kStart))
	}

	// Verify watch_progress enrichment against 10,000 rows uses idx_watch_progress_user_lower_rel.
	progArgs := make([]any, 0, 51)
	progPlaceholders := make([]string, 50)
	progArgs = append(progArgs, kidID)
	for i := 0; i < 50; i++ {
		progPlaceholders[i] = "?"
		progArgs = append(progArgs, fmt.Sprintf("movies/item_%06d.mp4", 8000+i))
	}
	progQ := "SELECT root_id, rel_path, position_s, duration_s, completed FROM watch_progress WHERE user_id = ? AND LOWER(rel_path) IN (" + strings.Join(progPlaceholders, ",") + ")"
	assertPlanContains("watch_progress enrichment", progQ, []string{"SEARCH", "IDX_WATCH_PROGRESS_USER_LOWER_REL"}, progArgs...)
	pStart := time.Now()
	pRows, err := e.dbm.ReadMain().QueryContext(ctx, progQ, progArgs...)
	if err != nil {
		t.Fatal(err)
	}
	pCount := 0
	for pRows.Next() {
		pCount++
	}
	_ = pRows.Close()
	if pCount != 50 || time.Since(pStart) > 100*time.Millisecond {
		t.Fatalf("watch_progress enrichment: count=%d elapsed=%v, want 50 within 100ms", pCount, time.Since(pStart))
	}

	start := time.Now()
	rows, err := e.dbm.ReadMain().QueryContext(ctx, ownerQ, "item_009000.mp4", "deep_009000")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var oid, sn string
		if rows.Scan(&oid, &sn) == nil {
			got = append(got, oid)
		}
	}
	_ = rows.Close()
	elapsed := time.Since(start)
	if len(got) != 50 || got[0] != "deep_009001" || got[49] != "deep_009050" {
		t.Fatalf("deep cursor returned %d rows first=%q last=%q, want 50 rows deep_009001..deep_009050", len(got), firstOrEmpty(got), lastOrEmpty(got))
	}
	if elapsed > 100*time.Millisecond {
		t.Fatalf("deep cursor seek took %v (want < 100ms)", elapsed)
	}
}

func firstOrEmpty(s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[0]
}

func lastOrEmpty(s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[len(s)-1]
}

func TestPreIndexUnknownPlaybackIDsCoalesceAndStayBounded(t *testing.T) {
	e := newRootsEnv(t)
	ctx := context.Background()
	writeFile(t, e.mainDir, "Movies/PreIdx/PreIdx.mp4", "PREIDX-VIDEO")

	// Confirm watch_media_index and watch_index_fingerprint are completely empty before any catalog call.
	var idxCount int
	if err := e.dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM watch_media_index").Scan(&idxCount); err != nil || idxCount != 0 {
		t.Fatalf("expected empty pre-index watch_media_index, got %d (err=%v)", idxCount, err)
	}

	// Pair both an owner device and a restricted child device without ever calling /catalog.
	var ownerID, kidID int64
	if err := e.dbm.ReadMain().QueryRow("SELECT id FROM users WHERE role = 'owner' LIMIT 1").Scan(&ownerID); err != nil {
		t.Fatal(err)
	}
	if err := e.dbm.ReadMain().QueryRow("SELECT id FROM users WHERE username = 'rootkid' LIMIT 1").Scan(&kidID); err != nil {
		t.Fatal(err)
	}
	pairDevice := func(uid int64, name string) string {
		t.Helper()
		cs := connect.NewService(e.dbm)
		pass, err := cs.CreateQRPairPass(ctx, uid, "test-srv", "Test", e.ts.URL)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(map[string]string{"code": pass.Code, "device_name": name, "platform": "ios"})
		resp, err := http.Post(e.ts.URL+"/api/v1/connect/v1/redeem", "application/json", bytes.NewReader(body))
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("redeem %s: %v %v", name, err, resp)
		}
		defer resp.Body.Close()
		var out struct {
			DeviceToken string `json:"device_token"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return out.DeviceToken
	}
	ownerTok := pairDevice(ownerID, "OwnerPreIdx")
	kidTok := pairDevice(kidID, "KidPreIdx")

	// Fire 20 distinct unknown opaque IDs across owner & child BEFORE any /catalog request.
	for i := 0; i < 20; i++ {
		tok := ownerTok
		if i%2 == 1 {
			tok = kidTok
		}
		req, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/api/v1/watch/v1/stream?item=%032x", e.ts.URL, 0xdead0000+i), nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("unknown pre-index stream #%d: %v", i, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("unknown pre-index stream #%d status=%d, want 404", i, resp.StatusCode)
		}
	}
	if builds := e.srv.WatchRebuildCount(); builds != 1 {
		t.Fatalf("expected exactly 1 coalesced background index build across 20 pre-index misses, got %d", builds)
	}
	// Once the single coalesced background build finishes, a genuine pre-index item MUST play via
	// the indexed watch_media_index lookup without requiring a catalog call.
	var realItemID string
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if err := e.dbm.ReadMain().QueryRowContext(ctx,
			"SELECT opaque_id FROM watch_media_index WHERE rel_path = 'Movies/PreIdx/PreIdx.mp4' LIMIT 1",
		).Scan(&realItemID); err == nil && realItemID != "" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if realItemID == "" {
		t.Fatal("coalesced background build did not populate watch_media_index for Movies/PreIdx/PreIdx.mp4")
	}
	reqValid, _ := http.NewRequest(http.MethodGet, e.ts.URL+"/api/v1/watch/v1/stream?item="+realItemID, nil)
	reqValid.Header.Set("Authorization", "Bearer "+ownerTok)
	respValid, err := http.DefaultClient.Do(reqValid)
	if err != nil {
		t.Fatalf("valid pre-index stream: %v", err)
	}
	gotBody, _ := io.ReadAll(respValid.Body)
	_ = respValid.Body.Close()
	if respValid.StatusCode != http.StatusOK || string(gotBody) != "PREIDX-VIDEO" {
		t.Fatalf("valid pre-index stream = %d %q, want 200 PREIDX-VIDEO", respValid.StatusCode, string(gotBody))
	}
}

func TestWatchCatalogAutoFreshnessForNestedAdditionAndDeletion(t *testing.T) {
	e := newRootsEnv(t)
	ctx := context.Background()

	// Seed 4 movies so page limit=2 tests full-page top-up when an entry is deleted on disk.
	writeFile(t, e.mainDir, "Movies/A_Alpha/A_Alpha.mp4", "ALPHA")
	writeFile(t, e.mainDir, "Movies/B_Bravo/B_Bravo.mp4", "BRAVO")
	writeFile(t, e.mainDir, "Movies/C_Charlie/C_Charlie.mp4", "CHARLIE")
	writeFile(t, e.mainDir, "Movies/D_Delta/D_Delta.mp4", "DELTA")

	var ownerID int64
	if err := e.dbm.ReadMain().QueryRow("SELECT id FROM users WHERE role = 'owner' LIMIT 1").Scan(&ownerID); err != nil {
		t.Fatal(err)
	}
	cs := connect.NewService(e.dbm)
	pass, err := cs.CreateQRPairPass(ctx, ownerID, "test-srv", "Test", e.ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]string{"code": pass.Code, "device_name": "FreshnessTV", "platform": "tvos"})
	resp, err := http.Post(e.ts.URL+"/api/v1/connect/v1/redeem", "application/json", bytes.NewReader(body))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("redeem: %v %v", err, resp)
	}
	var paired struct {
		DeviceToken string `json:"device_token"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&paired)
	resp.Body.Close()

	getCat := func(q string) (int, []string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, e.ts.URL+"/api/v1/watch/v1/catalog?include_peers=0"+q, nil)
		req.Header.Set("Authorization", "Bearer "+paired.DeviceToken)
		r, err := http.DefaultClient.Do(req)
		if err != nil || r.StatusCode != http.StatusOK {
			t.Fatalf("catalog %s: %v %v", q, err, r)
		}
		defer r.Body.Close()
		var out struct {
			Total int `json:"total"`
			Items []struct {
				ProgressKey string `json:"progress_key"`
			} `json:"items"`
		}
		_ = json.NewDecoder(r.Body).Decode(&out)
		keys := make([]string, 0, len(out.Items))
		for _, it := range out.Items {
			keys = append(keys, it.ProgressKey)
		}
		return out.Total, keys
	}

	// Initial browse warms the index with 4 files.
	tot, keys := getCat("&limit=2")
	if tot != 4 || len(keys) != 2 {
		t.Fatalf("initial catalog: total=%d keys=%v, want total=4 len=2", tot, keys)
	}

	// Delete B_Bravo.mp4 AND add a deeply nested new file WITHOUT calling ?refresh=1.
	if err := os.Remove(filepath.Join(e.mainDir, "Movies/B_Bravo/B_Bravo.mp4")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, e.mainDir, "Movies/Nested/Deep/E_Echo.mp4", "ECHO-NESTED")

	// Next browse (still without ?refresh=1) MUST immediately prune B_Bravo, top up page 1 to
	// full limit=2 (A_Alpha + C_Charlie), and report accurate pruned total=3 while triggering
	// the background refresh that discovers E_Echo.mp4 automatically!
	tot2, keys2 := getCat("&limit=2")
	if len(keys2) != 2 || keys2[0] != "Movies/A_Alpha/A_Alpha.mp4" || keys2[1] != "Movies/C_Charlie/C_Charlie.mp4" {
		t.Fatalf("post-deletion page 1 was underfilled or served deleted file: total=%d keys=%v", tot2, keys2)
	}
	if tot2 != 3 {
		t.Fatalf("post-deletion pruned total=%d, want 3", tot2)
	}

	// Wait briefly for the debounced async refresh triggered by the deletion to complete,
	// then verify E_Echo.mp4 appears automatically WITHOUT any ?refresh=1!
	deadline := time.Now().Add(5 * time.Second)
	foundNested := false
	for time.Now().Before(deadline) {
		_, allKeys := getCat("&limit=10")
		for _, k := range allKeys {
			if k == "Movies/Nested/Deep/E_Echo.mp4" {
				foundNested = true
				break
			}
		}
		if foundNested {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !foundNested {
		t.Fatal("nested filesystem addition Movies/Nested/Deep/E_Echo.mp4 was not discovered automatically without ?refresh=1")
	}
}

func TestKidCatalogUpdatesImmediatelyOnTitleDelete(t *testing.T) {
	e := newRootsEnv(t)
	if code, raw := e.do(t, e.owner, "", http.MethodPatch, "/api/v1/settings", map[string]any{"module_web_player": true}); code != http.StatusOK {
		t.Fatalf("enable web player: %d %s", code, raw)
	}
	writeFile(t, e.mainDir, "Movies/KidFilm (2025)/KidFilm.mp4", "KID-FILM-BYTES")

	// Insert a movie title + slot and allowlist it for the child-safe account.
	res, err := e.dbm.Main.Exec(`INSERT INTO titles (tmdb_id, media_type, title, year, monitored, created_at, updated_at)
		VALUES (88401, 'movie', 'KidFilm', 2025, 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`)
	if err != nil {
		t.Fatalf("insert movie title: %v", err)
	}
	titleID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("last insert id: %v", err)
	}
	if _, err := e.dbm.Main.Exec(`INSERT INTO slots (title_id, label, profile, status, file_path, created_at, updated_at)
		VALUES (?, '1080p', 'any', 'available', 'Movies/KidFilm (2025)/KidFilm.mp4', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, titleID); err != nil {
		t.Fatalf("insert slot: %v", err)
	}

	cAllow, rawAllow := e.do(t, e.owner, "", http.MethodPost,
		"/api/v1/users/"+e.kidID+"/title-allowlist",
		map[string]any{"title_id": titleID})
	if cAllow != http.StatusOK && cAllow != http.StatusCreated {
		t.Fatalf("allowlist movie: %d %s", cAllow, rawAllow)
	}

	var kidUserID int64
	if err := e.dbm.ReadMain().QueryRow("SELECT id FROM users WHERE username = 'rootkid'").Scan(&kidUserID); err != nil {
		t.Fatalf("lookup rootkid: %v", err)
	}
	qr, err := connect.NewService(e.dbm).CreateQRPairPass(context.Background(), kidUserID, "kid-srv", "Test", e.ts.URL)
	if err != nil {
		t.Fatalf("create child QR: %v", err)
	}
	cRedeem, rawRedeem := e.do(t, nil, "", http.MethodPost, "/api/v1/connect/v1/redeem", map[string]any{
		"code": qr.Code, "device_name": "Kid iPad", "platform": "ios",
	})
	if cRedeem != http.StatusOK && cRedeem != http.StatusCreated {
		t.Fatalf("redeem child QR: %d %s", cRedeem, rawRedeem)
	}
	var paired struct {
		DeviceToken string `json:"device_token"`
	}
	_ = json.Unmarshal(rawRedeem, &paired)

	fetchKidCatalog := func() (int, int) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, e.ts.URL+"/api/v1/watch/v1/catalog?limit=10", nil)
		req.Header.Set("Authorization", "Bearer "+paired.DeviceToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("kid catalog %d: %s", resp.StatusCode, b)
		}
		var out struct {
			Total int              `json:"total"`
			Items []map[string]any `json:"items"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return out.Total, len(out.Items)
	}

	tot1, n1 := fetchKidCatalog()
	if tot1 != 1 || n1 != 1 {
		t.Fatalf("kid catalog before delete: total=%d items=%d, want 1/1", tot1, n1)
	}

	// Owner deletes the movie via API: kid catalog must immediately drop the deleted title
	// without waiting for a manual refresh or stale watch_viewer_index rebuild.
	cDel, rawDel := e.do(t, e.owner, "", http.MethodDelete, fmt.Sprintf("/api/v1/movies/%d", titleID), nil)
	if cDel != http.StatusOK {
		t.Fatalf("delete movie: %d %s", cDel, rawDel)
	}

	tot2, n2 := fetchKidCatalog()
	if tot2 != 0 || n2 != 0 {
		t.Fatalf("kid catalog after movie delete still returned stale items: total=%d items=%d, want 0/0", tot2, n2)
	}
}
