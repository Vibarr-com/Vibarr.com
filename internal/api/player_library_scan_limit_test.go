package api

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"
)

// One account can only have a few library listings running at once; the rest are told to retry.
func TestPlayerLibraryLimitsListingsPerAccount(t *testing.T) {
	srv, ts, memberCookie, _ := newCapTestServer(t)
	var memberID int64
	if err := srv.db.Main.QueryRow("SELECT id FROM users WHERE role = 'member' LIMIT 1").Scan(&memberID); err != nil {
		t.Fatal(err)
	}
	oldWait := libraryScanWait
	libraryScanWait = 100 * time.Millisecond
	t.Cleanup(func() { libraryScanWait = oldWait })

	list := func() (int, string, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/player/library?limit=20", nil)
		req.AddCookie(memberCookie)
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header.Get("Retry-After"), string(body)
	}

	var releases []func()
	for i := 0; i < libraryScansPerUser; i++ {
		release, ok := acquireLibraryScanSlot(context.Background(), memberID)
		if !ok {
			t.Fatalf("listing %d of %d should get a slot", i+1, libraryScansPerUser)
		}
		releases = append(releases, release)
	}
	code, retry, body := list()
	if code != http.StatusTooManyRequests || retry == "" {
		t.Fatalf("listing while %d are running = %d (Retry-After %q) %s, want 429 with Retry-After", libraryScansPerUser, code, retry, body)
	}
	if release, ok := acquireLibraryScanSlot(context.Background(), memberID+1000); !ok {
		t.Fatal("another account must not be held back")
	} else {
		release()
	}
	for _, release := range releases {
		release()
	}
	if code, _, body := list(); code != http.StatusOK {
		t.Fatalf("listing after the others finished = %d %s, want 200", code, body)
	}
}
