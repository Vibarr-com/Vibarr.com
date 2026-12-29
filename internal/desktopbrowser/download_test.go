package desktopbrowser

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestSlowDownloadFinishesWhileDataKeepsArriving(t *testing.T) {
	const parts = 15
	part := bytes.Repeat([]byte("x"), 1024)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(parts*len(part)))
		for i := 0; i < parts; i++ {
			_, _ = w.Write(part)
			w.(http.Flusher).Flush()
			time.Sleep(100 * time.Millisecond)
		}
	}))
	defer srv.Close()

	dst := filepath.Join(t.TempDir(), "archive.zip")
	// The whole transfer takes about 1.5 s, longer than the limit, but it is never quiet for long.
	if err := NewManager(t.TempDir()).downloadArchive(srv.URL, dst, "1", time.Second); err != nil {
		t.Fatalf("a slow but steady download was cut off: %v", err)
	}
	if got, err := os.ReadFile(dst); err != nil || len(got) != parts*len(part) {
		t.Fatalf("saved %d bytes (err %v), want %d", len(got), err, parts*len(part))
	}
}

func TestDownloadGivesUpWhenNoDataArrives(t *testing.T) {
	for name, sendFirst := range map[string]bool{"before the answer": false, "part way": true} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if sendFirst {
					w.Header().Set("Content-Length", "4096")
					_, _ = w.Write([]byte("start"))
					w.(http.Flusher).Flush()
				}
				<-r.Context().Done()
			}))
			defer srv.Close()

			done := make(chan error, 1)
			dst := filepath.Join(t.TempDir(), "archive.zip")
			m := NewManager(t.TempDir())
			go func() { done <- m.downloadArchive(srv.URL, dst, "1", 300*time.Millisecond) }()
			select {
			case err := <-done:
				if err == nil || !strings.Contains(err.Error(), "no data arrived") {
					t.Fatalf("got %v, want an error saying no data arrived", err)
				}
			case <-time.After(10 * time.Second):
				srv.CloseClientConnections()
				t.Fatal("the download is still waiting on a silent server")
			}
		})
	}
}
