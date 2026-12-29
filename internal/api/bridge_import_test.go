package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestBridgeImportPreviewLinkAndUndo(t *testing.T) {
	e := newRootsEnv(t)
	film := filepath.Join(e.mainDir, "Sintel (2010)", "Sintel (2010).mkv")
	if err := os.MkdirAll(filepath.Dir(film), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(film, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	radarr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("import sent %s %s to Radarr", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v3/system/status":
			_, _ = w.Write([]byte(`{"appName":"Radarr","version":"5.0.0"}`))
		case "/api/v3/rootfolder":
			_, _ = w.Write([]byte(`[{"path":"/movies"}]`))
		case "/api/v3/qualityprofile":
			_, _ = w.Write([]byte(`[]`))
		case "/api/v3/movie":
			_, _ = w.Write([]byte(`[{"title":"Sintel","year":2010,"tmdbId":45745,"monitored":true,"path":"/movies/Sintel (2010)",
				"hasFile":true,"movieFile":{"path":"/movies/Sintel (2010)/Sintel (2010).mkv"}},
				{"title":"Tears of Steel","year":2012,"tmdbId":133701,"monitored":true,"path":"/movies/Tears of Steel (2012)","hasFile":false}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer radarr.Close()

	body := map[string]any{"app": "radarr", "base_url": radarr.URL, "api_key": "lab-key"}
	preview := map[string]any{"app": "radarr", "base_url": radarr.URL, "api_key": "lab-key", "dry_run": true}

	for who, cookie := range map[string]*http.Cookie{"member": e.member, "kid": e.kid} {
		for _, path := range []string{"/api/v1/bridge/migrate", "/api/v1/bridge/undo"} {
			if code, _ := e.do(t, cookie, "", http.MethodPost, path, body); code != http.StatusForbidden {
				t.Fatalf("%s %s: got %d, want 403", who, path, code)
			}
		}
	}
	for _, path := range []string{"/api/v1/bridge/migrate", "/api/v1/bridge/undo"} {
		if code, _ := e.do(t, nil, "", http.MethodPost, path, body); code != http.StatusUnauthorized {
			t.Fatalf("anonymous %s: got %d, want 401", path, code)
		}
	}

	titles := func() int {
		var n int
		_ = e.dbm.Main.QueryRow("SELECT COUNT(*) FROM titles").Scan(&n)
		return n
	}
	code, raw := e.do(t, e.owner, "", http.MethodPost, "/api/v1/bridge/migrate", preview)
	var rep map[string]any
	_ = json.Unmarshal(raw, &rep)
	if code != http.StatusOK || rep["imported"] != float64(2) || rep["files_found"] != float64(1) || titles() != 0 {
		t.Fatalf("preview: %d %s titles=%d", code, raw, titles())
	}

	code, raw = e.do(t, e.owner, "", http.MethodPost, "/api/v1/bridge/migrate", body)
	_ = json.Unmarshal(raw, &rep)
	if code != http.StatusOK || rep["files_linked"] != float64(1) || rep["can_undo"] != true {
		t.Fatalf("import: %d %s", code, raw)
	}
	var status, fp string
	if err := e.dbm.Main.QueryRow("SELECT s.status, s.file_path FROM slots s JOIN titles t ON t.id = s.title_id WHERE t.title = 'Sintel'").Scan(&status, &fp); err != nil ||
		status != "available" || fp != "Sintel (2010)/Sintel (2010).mkv" {
		t.Fatalf("Sintel slot = %q %q %v", status, fp, err)
	}

	if code, raw := e.do(t, e.owner, "", http.MethodPost, "/api/v1/bridge/undo", nil); code != http.StatusOK || titles() != 0 {
		t.Fatalf("undo: %d %s titles=%d", code, raw, titles())
	}
	if _, err := os.Stat(film); err != nil {
		t.Fatalf("undo removed the file on disk: %v", err)
	}
	if code, _ := e.do(t, e.owner, "", http.MethodPost, "/api/v1/bridge/undo", nil); code != http.StatusConflict {
		t.Fatalf("second undo: got %d, want 409", code)
	}
}
