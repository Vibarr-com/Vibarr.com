package logring

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

const (
	sinkQuerySecret = "query-secret-71c4e0"
	sinkPathSecret  = "pathsecret0123456789abcdef"
	sinkBearer      = "bearer-secret-55d1a9"
)

func openSinkTestDB(t *testing.T, dir string) *db.Manager {
	t.Helper()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	return dbm
}

// databaseBytes returns everything the main database holds on disk, including its write-ahead log.
func databaseBytes(t *testing.T, dir string) string {
	t.Helper()
	var all []byte
	for _, name := range []string{"vibarr.db", "vibarr.db-wal"} {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		all = append(all, raw...)
	}
	return string(all)
}

// The remote log server address can carry a credential in its query string or path, and the bearer
// token is a credential too. Neither is returned by the API, and neither is stored readable.
func TestLogSinkCredentialsAreMaskedOnReadAndSealedAtRest(t *testing.T) {
	var mu sync.Mutex
	var gotURLs, gotAuth []string
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotURLs = append(gotURLs, r.URL.String())
		gotAuth = append(gotAuth, r.Header.Get("Authorization"))
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer sink.Close()
	target := sink.URL + "/ingest/" + sinkPathSecret + "/logs?token=" + sinkQuerySecret + "&stream=main"

	dir := t.TempDir()
	dbm := openSinkTestDB(t, dir)
	mgr := NewManager(dbm, New(50), dir)
	ctx := context.Background()

	saved, err := mgr.SaveConfig(ctx, Config{FileEnabled: false, SinkType: "http_json", SinkTarget: target, SinkToken: sinkBearer})
	if err != nil {
		t.Fatal(err)
	}
	for label, cfg := range map[string]Config{"save reply": saved, "GetConfig": mgr.GetConfig(), "Status": mgr.Status().Config} {
		raw, _ := json.Marshal(cfg)
		for _, secret := range []string{sinkQuerySecret, sinkPathSecret, sinkBearer} {
			if strings.Contains(string(raw), secret) {
				t.Errorf("%s returns %q: %s", label, secret, raw)
			}
		}
		if !strings.HasPrefix(cfg.SinkTarget, sink.URL+"/ingest/") || !cfg.HasSinkToken {
			t.Errorf("%s: target %q has_token %v, want the host and path kept", label, cfg.SinkTarget, cfg.HasSinkToken)
		}
	}
	if _, err := dbm.Main.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}
	onDisk := databaseBytes(t, dir)
	for _, secret := range []string{sinkQuerySecret, sinkPathSecret, sinkBearer} {
		if strings.Contains(onDisk, secret) {
			t.Errorf("database holds %q in plain text", secret)
		}
	}

	// The settings page sends the masked address back unchanged: the saved address and token stay.
	masked := mgr.GetConfig()
	masked.MinLevel = "warn"
	if _, err := mgr.SaveConfig(ctx, masked); err != nil {
		t.Fatalf("re-save with the masked address: %v", err)
	}
	if res := mgr.TestSink(ctx, "http_json", mgr.GetConfig().SinkTarget, ""); !res.OK {
		t.Fatalf("test with the masked address: %+v", res)
	}
	mu.Lock()
	if len(gotURLs) != 1 || !strings.Contains(gotURLs[0], sinkPathSecret) || !strings.Contains(gotURLs[0], "token="+sinkQuerySecret) || gotAuth[0] != "Bearer "+sinkBearer {
		t.Errorf("sink received %v %v, want the saved address and token", gotURLs, gotAuth)
	}
	mu.Unlock()

	// A masked address pointed at another host cannot inherit the saved credentials.
	other := strings.Replace(mgr.GetConfig().SinkTarget, "127.0.0.1", "localhost", 1)
	if _, err := mgr.SaveConfig(ctx, Config{SinkType: "http_json", SinkTarget: other}); err == nil {
		t.Error("a masked address on a different host was accepted")
	}

	// After a restart the saved address and token are still in use.
	mgr.Close()
	_ = dbm.Close()
	dbm = openSinkTestDB(t, dir)
	defer dbm.Close()
	mgr = NewManager(dbm, New(50), dir)
	defer mgr.Close()
	if res := mgr.TestSink(ctx, "http_json", mgr.GetConfig().SinkTarget, ""); !res.OK {
		t.Fatalf("test after restart: %+v", res)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(gotURLs) != 2 || !strings.Contains(gotURLs[1], "token="+sinkQuerySecret) || gotAuth[1] != "Bearer "+sinkBearer {
		t.Errorf("after restart the sink received %v %v", gotURLs, gotAuth)
	}
}

// A log configuration saved by an earlier version keeps working and is sealed the first time it loads.
func TestLogSinkCredentialsSavedInPlainTextAreSealedOnLoad(t *testing.T) {
	dir := t.TempDir()
	dbm := openSinkTestDB(t, dir)
	defer dbm.Close()
	ctx := context.Background()
	legacy, _ := json.Marshal(Config{MinLevel: "info", SinkType: "http_json", SinkTarget: "http://127.0.0.1:9/in?token=" + sinkQuerySecret, SinkToken: sinkBearer})
	if _, err := dbm.Main.ExecContext(ctx, "INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('logging', 'config', ?, '2026-01-01T00:00:00Z')", string(legacy)); err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(dbm, New(50), dir)
	defer mgr.Close()

	mgr.cfgMu.RLock()
	live := mgr.cfg
	mgr.cfgMu.RUnlock()
	if live.SinkToken != sinkBearer || !strings.Contains(live.SinkTarget, sinkQuerySecret) {
		t.Fatalf("earlier configuration was not kept: %+v", live)
	}
	rows, err := dbm.Main.QueryContext(ctx, "SELECT key, value_json FROM settings WHERE namespace = 'logging'")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var key, val string
		if err := rows.Scan(&key, &val); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(val, sinkBearer) || strings.Contains(val, sinkQuerySecret) {
			t.Errorf("settings row %q still holds a credential in plain text: %s", key, val)
		}
	}
}
