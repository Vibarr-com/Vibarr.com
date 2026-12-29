package indexers_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/indexers"
)

const urlPassword = "url-embedded-pass-5527"

// A password typed into an indexer URL (http://user:pass@host) would be stored outside the
// credential vault and echoed in the indexer list and test results, so such a URL is refused on
// save, on edit and in the pre-save test.
func TestIndexerURLWithEmbeddedCredentialsIsRefused(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	svc := indexers.NewService(dbm, nil)
	ctx := context.Background()
	withCreds := "http://someone:" + urlPassword + "@127.0.0.1:1/feed"

	if _, err := svc.Add(ctx, indexers.AddIndexerInput{Name: "a", Protocol: "newznab", BaseURL: withCreds, APIKey: "k"}); err == nil {
		t.Error("add accepted a URL with embedded credentials")
	} else if strings.Contains(err.Error(), urlPassword) {
		t.Errorf("add error repeats the password: %v", err)
	}
	res, err := svc.TestFeed(ctx, "newznab", withCreds, "k")
	if err == nil {
		t.Error("pre-save test accepted a URL with embedded credentials")
	}
	if raw, _ := json.Marshal(res); strings.Contains(string(raw), urlPassword) {
		t.Errorf("pre-save test repeats the password: %s", raw)
	}
	saved, err := svc.Add(ctx, indexers.AddIndexerInput{Name: "b", Protocol: "newznab", BaseURL: "http://127.0.0.1:1/feed", APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Patch(ctx, saved.ID, indexers.PatchIndexerInput{BaseURL: &withCreds}); err == nil {
		t.Error("edit accepted a URL with embedded credentials")
	}
}

// An indexer row saved before that rule never shows its URL password in the indexer list or in the
// result of a connection test.
func TestStoredIndexerURLPasswordIsNeverShown(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	svc := indexers.NewService(dbm, nil)
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := dbm.Main.ExecContext(ctx,
		"INSERT INTO indexers (name, protocol, base_url, api_key, enabled, auto_hunt, health_status, created_at, updated_at) VALUES ('old', 'newznab', ?, '', 1, 1, 'unknown', ?, ?)",
		"http://someone:"+urlPassword+"@127.0.0.1:1/feed", now, now); err != nil {
		t.Fatal(err)
	}
	list, err := svc.List(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("list: %v %v", list, err)
	}
	if raw, _ := json.Marshal(list); strings.Contains(string(raw), urlPassword) {
		t.Errorf("indexer list shows the URL password: %s", raw)
	}
	tested, err := svc.Test(ctx, list[0].ID)
	if raw, _ := json.Marshal(tested); strings.Contains(string(raw), urlPassword) || (err != nil && strings.Contains(err.Error(), urlPassword)) {
		t.Errorf("connection test shows the URL password: %s %v", raw, err)
	}
	after, _ := svc.List(ctx)
	if raw, _ := json.Marshal(after); strings.Contains(string(raw), urlPassword) {
		t.Errorf("indexer list shows the URL password after a failed test: %s", raw)
	}
}
