package api_test

import (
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
	"testing"
)

type flowEnv struct {
	t           *testing.T
	ts          *httptest.Server
	mediaDir    string
	owner       *http.Cookie
	member      *http.Cookie
	kid         *http.Cookie
	kidID       string
	allowedPath string
	otherPath   string
}

func (e *flowEnv) do(cookie *http.Cookie, method, path, body string) (int, map[string]any) {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.ts.URL+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp, err := e.ts.Client().Do(req)
	if err != nil {
		e.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

func (e *flowEnv) login(user, pass string) *http.Cookie {
	e.t.Helper()
	req, _ := http.NewRequest("POST", e.ts.URL+"/api/v1/auth/login", strings.NewReader(`{"username":"`+user+`","password":"`+pass+`"}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := e.ts.Client().Do(req)
	if err != nil || len(resp.Cookies()) == 0 {
		e.t.Fatalf("login %s failed: %v", user, err)
	}
	resp.Body.Close()
	return resp.Cookies()[0]
}

func newFlowEnv(t *testing.T) *flowEnv {
	t.Helper()
	_, ts := newTestServer(t)
	e := &flowEnv{t: t, ts: ts, mediaDir: t.TempDir(),
		allowedPath: "TV/Zoo Show/Season 01/Zoo.Show.S01E01.mkv",
		otherPath:   "Movies/Other Film/Other.Film.mkv",
	}
	for _, rel := range []string{e.allowedPath, e.otherPath} {
		full := filepath.Join(e.mediaDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("video"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	req, _ := http.NewRequest("POST", ts.URL+"/api/v1/auth/setup", strings.NewReader(`{"setup_token":"api-tests-setup-token","username":"owner","password":"StrongPassword!1"}`))
	req.Header.Set("Content-Type", "application/json")
	setup, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	e.owner = setup.Cookies()[0]
	setup.Body.Close()
	dirJSON, _ := json.Marshal(e.mediaDir)
	if code, _ := e.do(e.owner, "PATCH", "/api/v1/settings", `{"media_dir":`+string(dirJSON)+`}`); code != http.StatusOK {
		t.Fatalf("set media_dir: %d", code)
	}
	if code, _ := e.do(e.owner, "POST", "/api/v1/users", `{"username":"member1","password":"MemberPassword1!","role":"member"}`); code >= 300 {
		t.Fatalf("create member: %d", code)
	}
	code, kid := e.do(e.owner, "POST", "/api/v1/users", `{"username":"kid7","password":"KidPassword7!","role":"kid","weekly_quota":2}`)
	if code >= 300 {
		t.Fatalf("create kid: %d", code)
	}
	e.kidID = jsonNumber(kid["id"])
	e.member = e.login("member1", "MemberPassword1!")
	e.kid = e.login("kid7", "KidPassword7!")

	relJSON, _ := json.Marshal(e.allowedPath)
	e.do(e.owner, "POST", "/api/v1/scanner/import",
		`{"items":[{"rel_path":`+string(relJSON)+`,"kind":"episode","title":"Zoo Show","season":1,"episode":1}]}`)
	req, _ = http.NewRequest("GET", ts.URL+"/api/v1/tv", nil)
	req.AddCookie(e.owner)
	tvResp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var tv []map[string]any
	_ = json.NewDecoder(tvResp.Body).Decode(&tv)
	tvResp.Body.Close()
	if len(tv) != 1 {
		t.Fatalf("expected the imported show, got %d", len(tv))
	}
	e.do(e.owner, "POST", "/api/v1/users/"+e.kidID+"/title-allowlist", `{"title_id":`+jsonNumber(tv[0]["id"])+`}`)
	return e
}

func TestConvertFlowRoutesAreOwnerOnly(t *testing.T) {
	e := newFlowEnv(t)
	routes := []struct{ method, path, body string }{
		{"GET", "/api/v1/media/flows", ""},
		{"PUT", "/api/v1/media/flows", `{"flows":[],"active_flow_id":""}`},
		{"POST", "/api/v1/media/flows/evaluate", `{"flow_id":"space-saver-hevc","sample":{"video_codec":"h264","size_gb":8}}`},
		{"POST", "/api/v1/media/markers/detect", `{"rel_path":"` + e.allowedPath + `"}`},
	}
	for _, r := range routes {
		if code, _ := e.do(nil, r.method, r.path, r.body); code != http.StatusUnauthorized {
			t.Errorf("anonymous %s %s = %d, want 401", r.method, r.path, code)
		}
		for name, c := range map[string]*http.Cookie{"member": e.member, "kid": e.kid} {
			if code, _ := e.do(c, r.method, r.path, r.body); code != http.StatusForbidden {
				t.Errorf("%s %s %s = %d, want 403", name, r.method, r.path, code)
			}
		}
	}
	code, body := e.do(e.owner, "GET", "/api/v1/media/flows", "")
	if code != http.StatusOK {
		t.Fatalf("owner GET flows = %d", code)
	}
	if b, _ := body["builtin"].([]any); len(b) != 4 {
		t.Errorf("built-in flows = %d, want 4", len(b))
	}
	if _, ok := body["catalog"].(map[string]any); !ok {
		t.Error("flow catalog missing")
	}
}

func TestConvertFlowSaveValidatesGraph(t *testing.T) {
	e := newFlowEnv(t)
	cycle := `{"flows":[{"id":"loop","name":"Loop","nodes":[
	  {"id":"a","type":"condition","predicates":[{"field":"height","op":"gte","number":720}],"then":"b","else":"c"},
	  {"id":"b","type":"action","action":"detect_skip_markers","next":"a"},
	  {"id":"c","type":"action","action":"skip_file"}]}]}`
	if code, body := e.do(e.owner, "PUT", "/api/v1/media/flows", cycle); code != http.StatusBadRequest || !strings.Contains(fmt.Sprint(body["detail"]), "loops back") {
		t.Errorf("cycle: %d %v", code, body)
	}
	shell := `{"flows":[{"id":"sh","name":"Shell","nodes":[{"id":"a","type":"action","action":"run_command"}]}]}`
	if code, _ := e.do(e.owner, "PUT", "/api/v1/media/flows", shell); code != http.StatusBadRequest {
		t.Errorf("unknown action accepted: %d", code)
	}
	extra := `{"flows":[{"id":"x1","name":"Extra","nodes":[{"id":"a","type":"action","action":"skip_file","command":"rm -rf /"}]}]}`
	if code, _ := e.do(e.owner, "PUT", "/api/v1/media/flows", extra); code != http.StatusBadRequest {
		t.Errorf("unknown field accepted: %d", code)
	}
	good := `{"active_flow_id":"big-files","flows":[{"id":"big-files","name":"Big files","nodes":[
	  {"id":"gate","type":"condition","combinator":"AND","predicates":[{"field":"size_gb","op":"gte","number":10},{"field":"hdr","op":"is_not","value":"any"}],"then":"enc","else":"skip"},
	  {"id":"enc","type":"action","action":"transcode_preset","params":{"preset":"1080p-av1-compact"},"next":"out"},
	  {"id":"out","type":"action","action":"replace_or_sidecar","params":{"mode":"sidecar"}},
	  {"id":"skip","type":"action","action":"skip_file"}]}]}`
	if code, body := e.do(e.owner, "PUT", "/api/v1/media/flows", good); code != http.StatusOK {
		t.Fatalf("valid flow refused: %d %v", code, body)
	}
	_, got := e.do(e.owner, "GET", "/api/v1/media/flows", "")
	if got["active_flow_id"] != "big-files" {
		t.Errorf("active flow = %v", got["active_flow_id"])
	}
	if flows, _ := got["flows"].([]any); len(flows) != 1 {
		t.Errorf("saved flows = %v", got["flows"])
	}

	code, ev := e.do(e.owner, "POST", "/api/v1/media/flows/evaluate", `{"sample":{"video_codec":"h264","height":1080,"size_gb":12,"hdr":"sdr","audio_streams":2}}`)
	if code != http.StatusOK {
		t.Fatalf("evaluate active flow = %d %v", code, ev)
	}
	evaluation := ev["evaluation"].(map[string]any)
	if evaluation["flow_id"] != "big-files" || len(evaluation["actions"].([]any)) != 2 {
		t.Errorf("active flow evaluation = %v", evaluation)
	}
}

func TestConvertFlowEvaluateTrace(t *testing.T) {
	e := newFlowEnv(t)
	code, body := e.do(e.owner, "POST", "/api/v1/media/flows/evaluate",
		`{"flow_id":"lossless-tidy","sample":{"video_codec":"hevc","height":2160,"size_gb":20,"container":"mkv","audio_languages":["eng","fra","jpn"],"subtitle_languages":["eng","spa"]}}`)
	if code != http.StatusOK {
		t.Fatalf("evaluate = %d %v", code, body)
	}
	ev := body["evaluation"].(map[string]any)
	steps := ev["steps"].([]any)
	gate := steps[0].(map[string]any)
	if gate["combinator"] != "OR" || gate["branch"] != "then" || gate["matched"] != true {
		t.Fatalf("OR gate trace = %v", gate)
	}
	preds := gate["predicates"].([]any)
	if preds[0].(map[string]any)["matched"] != false || preds[1].(map[string]any)["matched"] != true {
		t.Errorf("container must miss and audio_streams must match: %v", preds)
	}
	if ev["output"] != "sidecar" || len(ev["actions"].([]any)) != 2 {
		t.Errorf("evaluation = %v", ev)
	}

	inline := `{"flow":{"id":"draft","name":"Draft","nodes":[{"id":"g","type":"condition","predicates":[{"field":"media_kind","op":"eq","value":"episode"}],"then":"m"},{"id":"m","type":"action","action":"detect_skip_markers"}]},"rel_path":"` + e.allowedPath + `"}`
	code, body = e.do(e.owner, "POST", "/api/v1/media/flows/evaluate", inline)
	if code != http.StatusOK || body["media_kind"] != "episode" || body["source"] != "file" {
		t.Fatalf("inline flow on a library file = %d %v", code, body)
	}
	if acts := body["evaluation"].(map[string]any)["actions"].([]any); len(acts) != 1 {
		t.Errorf("episode should get the marker step: %v", acts)
	}
	if raw, _ := json.Marshal(body); strings.Contains(string(raw), e.mediaDir) {
		t.Error("evaluation must not reveal the library folder path")
	}

	for name, req := range map[string]string{
		"both flow forms": `{"flow_id":"lossless-tidy","flow":{"id":"x","name":"X","nodes":[{"id":"a","type":"action","action":"skip_file"}]},"sample":{}}`,
		"no target":       `{"flow_id":"lossless-tidy"}`,
		"traversal":       `{"flow_id":"lossless-tidy","rel_path":"../../etc/passwd.mkv"}`,
		"bad sample":      `{"flow_id":"lossless-tidy","sample":{"hdr":"maybe"}}`,
	} {
		if code, _ := e.do(e.owner, "POST", "/api/v1/media/flows/evaluate", req); code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, code)
		}
	}
	if code, _ := e.do(e.owner, "POST", "/api/v1/media/flows/evaluate", `{"flow_id":"ghost","sample":{}}`); code != http.StatusNotFound {
		t.Errorf("unknown flow: %d, want 404", code)
	}
}

func TestSkipMarkerViewerAccess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as the prober")
	}
	e := newFlowEnv(t)
	bin := t.TempDir()
	answer := filepath.Join(bin, "answer.json")
	chapters := `{"chapters":[
	  {"start_time":"0","end_time":"60","tags":{"title":"Intro"}},
	  {"start_time":"60","end_time":"1200","tags":{"title":"Episode"}},
	  {"start_time":"1200","end_time":"1290","tags":{"title":"Credits"}}],
	  "format":{"duration":"1290"}}`
	if err := os.WriteFile(answer, []byte(chapters), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "ffprobe"), []byte("#!/bin/sh\ncat '"+answer+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	q := "/api/v1/player/markers?path=" + url.QueryEscape(e.allowedPath)
	if code, body := e.do(e.member, "GET", q, ""); code != http.StatusOK || body["detected"] != false || body["intro"] != nil {
		t.Fatalf("before detection: %d %v", code, body)
	}
	code, body := e.do(e.owner, "POST", "/api/v1/media/markers/detect", `{"rel_path":"`+e.allowedPath+`"}`)
	if code != http.StatusOK || body["source"] != "chapters" {
		t.Fatalf("detect = %d %v", code, body)
	}
	for name, c := range map[string]*http.Cookie{"owner": e.owner, "member": e.member, "allowed kid": e.kid} {
		code, body := e.do(c, "GET", q, "")
		if code != http.StatusOK || body["detected"] != true {
			t.Errorf("%s: %d %v", name, code, body)
			continue
		}
		intro, _ := body["intro"].(map[string]any)
		credits, _ := body["credits"].(map[string]any)
		if intro["end_s"] != 60.0 || credits["start_s"] != 1200.0 {
			t.Errorf("%s: markers intro=%v credits=%v", name, intro, credits)
		}
	}
	if code, _ := e.do(nil, "GET", q, ""); code != http.StatusUnauthorized {
		t.Errorf("anonymous markers = %d, want 401", code)
	}
	other := "/api/v1/player/markers?path=" + url.QueryEscape(e.otherPath)
	if code, _ := e.do(e.kid, "GET", other, ""); code != http.StatusForbidden {
		t.Errorf("kid reading a file off the allowlist = %d, want 403", code)
	}
	if code, _ := e.do(e.member, "GET", other, ""); code != http.StatusOK {
		t.Errorf("member reading another file = %d, want 200", code)
	}
	for _, bad := range []string{"../secret.mkv", "TV/notes.txt", ""} {
		if code, _ := e.do(e.member, "GET", "/api/v1/player/markers?path="+url.QueryEscape(bad), ""); code != http.StatusBadRequest {
			t.Errorf("path %q = %d, want 400", bad, code)
		}
	}
	if code, _ := e.do(e.member, "GET", "/api/v1/player/markers?path="+url.QueryEscape("TV/missing.mkv"), ""); code != http.StatusNotFound {
		t.Errorf("missing file = %d, want 404", code)
	}
	if code, _ := e.do(e.owner, "POST", "/api/v1/media/markers/detect", `{"rel_path":"TV/missing.mkv"}`); code != http.StatusNotFound {
		t.Errorf("detect on a missing file = %d, want 404", code)
	}
}
