package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/player"
)

// Scrolling and searching use the folder walk of the first page; opening the library, or a change
// to it, walks the folder again.
func TestPlayerLibraryPagesAndSearchesShareOneWalk(t *testing.T) {
	srv, ts, memberCookie, mediaDir := newCapTestServer(t)
	add := func(name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(mediaDir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	add("Alpha (2001).mkv")
	add("Beta (2002).mkv")
	add("Gamma (2003).mkv")

	var walks atomic.Int64
	walkLibraryFolder = func(dir string, limit int, allow func(string) bool) ([]player.MediaFile, error) {
		walks.Add(1)
		return player.ScanLibraryAllowed(dir, limit, allow)
	}
	t.Cleanup(func() { walkLibraryFolder = player.ScanLibraryAllowed })

	list := func(query string, wantWalks int64, wantFiles ...string) {
		t.Helper()
		before := walks.Load()
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/player/library?"+query, nil)
		req.AddCookie(memberCookie)
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out struct {
			Files []player.MediaFile `json:"files"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("%s = %d %v", query, resp.StatusCode, err)
		}
		if len(out.Files) != len(wantFiles) {
			t.Fatalf("%s: files %v, want %v", query, out.Files, wantFiles)
		}
		for i, want := range wantFiles {
			if out.Files[i].Name != want {
				t.Fatalf("%s: file %d is %q, want %q", query, i, out.Files[i].Name, want)
			}
		}
		if got := walks.Load() - before; got != wantWalks {
			t.Fatalf("%s walked the library folders %d times, want %d", query, got, wantWalks)
		}
	}

	var roots int64 = 1
	if lr, err := srv.library.ListRoots(t.Context()); err == nil {
		for _, r := range lr {
			if !r.IsMain {
				roots++
			}
		}
	}
	list("limit=1", roots, "Alpha (2001).mkv")
	list("limit=1&offset=1", 0, "Beta (2002).mkv")
	list("limit=1&offset=2", 0, "Gamma (2003).mkv")
	list("limit=12&q=beta", 0, "Beta (2002).mkv")

	add("Aardvark (2000).mkv")
	list("limit=1", roots, "Aardvark (2000).mkv")
	list("limit=12&q=aardvark", 0, "Aardvark (2000).mkv")

	add("Beta Two (2004).mkv")
	srv.invalidateWatchIndex()
	list("limit=12&q=beta", roots, "Beta (2002).mkv", "Beta Two (2004).mkv")
}

// A restricted profile never sees more because another account's walk is reused.
func TestPlayerLibraryReusedWalkKeepsAllowlist(t *testing.T) {
	srv, _, _, mediaDir := newCapTestServer(t)
	for _, n := range []string{"Allowed (2001).mkv", "Hidden (2002).mkv"} {
		if err := os.WriteFile(filepath.Join(mediaDir, n), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	all, err := srv.scanWholeLibraryFolder(t.Context(), mediaDir, false, nil)
	if err != nil || len(all) != 2 {
		t.Fatalf("full listing = %v, %v, want both files", all, err)
	}
	some, err := srv.scanWholeLibraryFolder(t.Context(), mediaDir, true, func(rel string) bool { return rel == "Allowed (2001).mkv" })
	if err != nil || len(some) != 1 || some[0].Name != "Allowed (2001).mkv" {
		t.Fatalf("restricted listing = %v, %v, want only the allowed file", some, err)
	}
}

// Somebody who left does not stay in line for a slow folder walk another request started.
func TestWaitingListingEndsWhenTheCallerLeaves(t *testing.T) {
	srv, _, _, mediaDir := newCapTestServer(t)
	walking, finish := make(chan struct{}), make(chan struct{})
	var started sync.Once
	walkLibraryFolder = func(string, int, func(string) bool) ([]player.MediaFile, error) {
		started.Do(func() { close(walking) })
		<-finish
		return nil, nil
	}
	t.Cleanup(func() { walkLibraryFolder = player.ScanLibraryAllowed })
	first := make(chan struct{})
	go func() {
		defer close(first)
		_, _ = srv.scanWholeLibraryFolder(context.Background(), mediaDir, true, nil)
	}()
	<-walking

	ctx, leave := context.WithCancel(context.Background())
	left := make(chan error, 1)
	second := make(chan struct{})
	go func() {
		defer close(second)
		_, err := srv.scanWholeLibraryFolder(ctx, mediaDir, true, nil)
		left <- err
	}()
	leave()
	select {
	case err := <-left:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("listing after leaving = %v, want context canceled", err)
		}
	case <-time.After(3 * time.Second):
		t.Error("the listing still waits for the folder walk after its caller left")
	}
	close(finish)
	<-first
	<-second
}
