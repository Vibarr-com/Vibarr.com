package api_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestMemberDownloadListHidesHostDetails(t *testing.T) {
	srv, _, dbm, ownerC, memberC, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	if _, err := dbm.Main.ExecContext(context.Background(),
		"INSERT INTO downloads (release_title, state, client_name, external_id, staging_path, final_path, last_error, created_at, updated_at) "+
			"VALUES ('Some.Movie.2020.1080p', 'failed', 'box-in-the-closet', 'ext-job-77', '/srv/private/incoming/job', '/srv/private/library/Some Movie.mkv', "+
			"'Post http://10.255.0.1:8080/api: dial tcp 10.255.0.1:8080: connection refused', 'now', 'now')"); err != nil {
		t.Fatal(err)
	}
	leaks := []string{"10.255.0.1", "/srv/private", "box-in-the-closet", "ext-job-77"}
	for _, path := range []string{"/api/v1/downloads", "/api/v1/downloads?limit=10", "/api/v1/downloads?state=failed"} {
		rec := doAs(h, http.MethodGet, path, "", "", memberC, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("member %s = %d, want 200", path, rec.Code)
		}
		body := rec.Body.String()
		if !strings.Contains(body, "Some.Movie.2020.1080p") {
			t.Fatalf("member %s lost the release title: %s", path, body)
		}
		for _, leak := range leaks {
			if strings.Contains(body, leak) {
				t.Fatalf("member %s shows %q: %s", path, leak, body)
			}
		}
	}
	owner := doAs(h, http.MethodGet, "/api/v1/downloads", "", "", ownerC, nil).Body.String()
	for _, want := range leaks {
		if !strings.Contains(owner, want) {
			t.Fatalf("owner list is missing %q: %s", want, owner)
		}
	}
}
