package api

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func sampleListJSON(rows int) []byte {
	type row struct {
		ID       int    `json:"id"`
		Title    string `json:"title"`
		Overview string `json:"overview"`
		Poster   string `json:"poster_url"`
		Status   string `json:"status"`
	}
	list := make([]row, rows)
	for i := range list {
		list[i] = row{ID: i, Title: fmt.Sprintf("Sample Title %d", i), Overview: strings.Repeat("A quiet town hides a secret. ", 6),
			Poster: fmt.Sprintf("https://images.example.invalid/p/%08x.jpg", i*7919), Status: "available"}
	}
	out, _ := json.Marshal(list)
	return out
}

func serveCompressed(t *testing.T, h http.HandlerFunc, header http.Header) *http.Response {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	for k, v := range header {
		req.Header[k] = v
	}
	rec := httptest.NewRecorder()
	compressResponses(h).ServeHTTP(rec, req)
	return rec.Result()
}

func TestLargeJSONIsGzippedAndRoundTrips(t *testing.T) {
	body := sampleListJSON(500)
	res := serveCompressed(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		_, _ = w.Write(body[:10])
		_, _ = w.Write(body[10:])
	}, http.Header{"Accept-Encoding": {"gzip, deflate, br"}})
	if got := res.Header.Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", got)
	}
	if res.Header.Get("Content-Length") != "" {
		t.Fatalf("stale Content-Length %q kept on a compressed response", res.Header.Get("Content-Length"))
	}
	if !strings.Contains(res.Header.Get("Vary"), "Accept-Encoding") {
		t.Fatalf("Vary = %q, want Accept-Encoding", res.Header.Get("Vary"))
	}
	wire, _ := io.ReadAll(res.Body)
	zr, err := gzip.NewReader(bytes.NewReader(wire))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	plain, _ := io.ReadAll(zr)
	if !bytes.Equal(plain, body) {
		t.Fatalf("decompressed body differs: %d bytes, want %d", len(plain), len(body))
	}
	if len(wire)*3 > len(body) {
		t.Fatalf("compressed %d bytes to %d, want at least 3x smaller", len(body), len(wire))
	}
}

func TestResponsesThatMustNotBeCompressedPassThrough(t *testing.T) {
	big := bytes.Repeat([]byte("data: tick\n\n"), 400)
	cases := []struct {
		name        string
		contentType string
		status      int
		body        []byte
		header      http.Header
	}{
		{"small json", "application/json", 200, []byte(`{"ok":true}`), http.Header{"Accept-Encoding": {"gzip"}}},
		{"event stream", "text/event-stream", 200, big, http.Header{"Accept-Encoding": {"gzip"}}},
		{"video", "video/mp4", 200, big, http.Header{"Accept-Encoding": {"gzip"}}},
		{"client without gzip", "application/json", 200, big, http.Header{}},
		{"gzip refused", "application/json", 200, big, http.Header{"Accept-Encoding": {"gzip;q=0, identity"}}},
		{"range request", "application/json", 200, big, http.Header{"Accept-Encoding": {"gzip"}, "Range": {"bytes=0-9"}}},
		{"partial content", "application/json", 206, big, http.Header{"Accept-Encoding": {"gzip"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := serveCompressed(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				w.WriteHeader(tc.status)
				_, _ = w.Write(tc.body)
			}, tc.header)
			if enc := res.Header.Get("Content-Encoding"); enc != "" {
				t.Fatalf("Content-Encoding = %q, want none", enc)
			}
			if res.StatusCode != tc.status {
				t.Fatalf("status = %d, want %d", res.StatusCode, tc.status)
			}
			got, _ := io.ReadAll(res.Body)
			if !bytes.Equal(got, tc.body) {
				t.Fatalf("body changed: %d bytes, want %d", len(got), len(tc.body))
			}
		})
	}
}

func TestAlreadyEncodedResponseIsNotCompressedAgain(t *testing.T) {
	body := bytes.Repeat([]byte("x"), 4096)
	res := serveCompressed(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css")
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write(body)
	}, http.Header{"Accept-Encoding": {"gzip"}})
	got, _ := io.ReadAll(res.Body)
	if !bytes.Equal(got, body) {
		t.Fatalf("pre-encoded body was altered")
	}
}

func TestFlushDeliversBufferedBytesImmediately(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	compressResponses(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = w.Write([]byte(`{"line":1}` + "\n"))
		w.(http.Flusher).Flush()
		if rec.Body.Len() == 0 {
			t.Errorf("nothing reached the client after Flush")
		}
		if !rec.Flushed {
			t.Errorf("Flush was not forwarded")
		}
	})).ServeHTTP(rec, req)
}

func BenchmarkCompressListJSON(b *testing.B) {
	body := sampleListJSON(5000)
	h := compressResponses(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	var wire int
	for i := 0; i < b.N; i++ {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		wire = rec.Body.Len()
	}
	b.ReportMetric(float64(len(body))/float64(wire), "ratio")
}

func TestAnswersThatCanCarrySecretsAreNeverCompressed(t *testing.T) {
	big := strings.Repeat(`{"key":"value"},`, 400)
	h := compressResponses(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, big)
	}))
	for _, tc := range []struct {
		method, path string
		gzipped      bool
	}{
		{http.MethodGet, "/api/v1/movies", true},
		{http.MethodGet, "/vibarr/api/v1/tv", true},
		{http.MethodPost, "/api/v1/movies", false},
		{http.MethodGet, "/api/v1/auth/session", false},
		{http.MethodGet, "/api/v1/auth/api-keys", false},
		{http.MethodGet, "/api/v1/invites", false},
		{http.MethodGet, "/api/v1/system/backup/list", false},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("Accept-Encoding", "gzip")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if got := rec.Header().Get("Content-Encoding") == "gzip"; got != tc.gzipped {
			t.Errorf("%s %s: compressed=%v, want %v", tc.method, tc.path, got, tc.gzipped)
		}
	}
}
