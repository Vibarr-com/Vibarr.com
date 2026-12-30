package api_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

// The Home summary is read on every page load and after every burst of server events. It must be
// answered from the read pool so a busy writer (an import, a large save) never delays it, and so
// it never makes writers wait.
func TestDashboardSummaryDoesNotWaitForTheWriter(t *testing.T) {
	srv, _, dbm, ownerC, _, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	if rec := doAs(h, http.MethodGet, "/api/v1/dashboard/summary", "", "", ownerC, nil); rec.Code != http.StatusOK {
		t.Fatalf("warm-up summary = %d %s", rec.Code, rec.Body.String())
	}

	held := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- dbm.WriteMain(context.Background(), func(tx *sql.Tx) error {
			close(held)
			<-release
			return nil
		})
	}()
	<-held
	defer func() {
		close(release)
		if err := <-done; err != nil {
			t.Errorf("held write: %v", err)
		}
	}()

	start := time.Now()
	rec := doAs(h, http.MethodGet, "/api/v1/dashboard/summary", "", "", ownerC, nil)
	took := time.Since(start)
	if rec.Code != http.StatusOK {
		t.Fatalf("summary = %d %s", rec.Code, rec.Body.String())
	}
	var sum struct {
		Partial []string `json:"partial"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &sum); err != nil {
		t.Fatal(err)
	}
	if len(sum.Partial) > 0 || took > time.Second {
		t.Fatalf("summary waited for the writer: took %s, partial sections %v", took, sum.Partial)
	}
}
