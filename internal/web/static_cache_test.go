package web

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func testBundle() (fstest.MapFS, []byte) {
	script := []byte(strings.Repeat("export const greeting = 'hello from the bundle';\n", 200))
	return fstest.MapFS{
		"index.html":           {Data: []byte("<html><head></head><body></body></html>")},
		"assets/app-abc123.js": {Data: script},
		"logo/32.png":          {Data: bytes.Repeat([]byte{0x89, 'P', 'N', 'G', 1, 2, 3, 4}, 400)},
	}, script
}

func get(h http.Handler, target string, header map[string]string) *http.Response {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Result()
}

func TestBundleScriptIsServedGzippedToClientsThatAcceptIt(t *testing.T) {
	bundle, script := testBundle()
	h := newSPAHandler(bundle, nil)

	res := get(h, "/assets/app-abc123.js", map[string]string{"Accept-Encoding": "gzip, br"})
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("status=%d Content-Encoding=%q, want 200 gzip", res.StatusCode, res.Header.Get("Content-Encoding"))
	}
	if ct := res.Header.Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Fatalf("Content-Type = %q, want a javascript type", ct)
	}
	if cc := res.Header.Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Fatalf("Cache-Control = %q, want immutable", cc)
	}
	wire, _ := io.ReadAll(res.Body)
	zr, err := gzip.NewReader(bytes.NewReader(wire))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	plain, _ := io.ReadAll(zr)
	if !bytes.Equal(plain, script) {
		t.Fatalf("decompressed script differs from the embedded file")
	}
	if len(wire)*4 > len(script) {
		t.Fatalf("script of %d bytes went out as %d, want at least 4x smaller", len(script), len(wire))
	}

	identity := get(h, "/assets/app-abc123.js", nil)
	body, _ := io.ReadAll(identity.Body)
	if identity.Header.Get("Content-Encoding") != "" || !bytes.Equal(body, script) {
		t.Fatalf("client without gzip must get the plain file")
	}
	if identity.Header.Get("ETag") == res.Header.Get("ETag") {
		t.Fatalf("plain and gzip representations share ETag %q", res.Header.Get("ETag"))
	}
}

func TestStaticFilesRevalidateWithNotModified(t *testing.T) {
	bundle, _ := testBundle()
	h := newSPAHandler(bundle, nil)
	for _, tc := range []struct {
		target string
		header map[string]string
	}{
		{"/logo/32.png", nil},
		{"/assets/app-abc123.js", map[string]string{"Accept-Encoding": "gzip"}},
		{"/assets/app-abc123.js", nil},
	} {
		first := get(h, tc.target, tc.header)
		etag := first.Header.Get("ETag")
		if first.StatusCode != http.StatusOK || etag == "" {
			t.Fatalf("%s: status=%d ETag=%q, want 200 with an ETag", tc.target, first.StatusCode, etag)
		}
		header := map[string]string{"If-None-Match": etag}
		for k, v := range tc.header {
			header[k] = v
		}
		again := get(h, tc.target, header)
		body, _ := io.ReadAll(again.Body)
		if again.StatusCode != http.StatusNotModified || len(body) != 0 {
			t.Fatalf("%s: revalidation status=%d body=%d bytes, want 304 with no body", tc.target, again.StatusCode, len(body))
		}
	}
}

func TestBinaryAndTinyFilesAreNotGzipped(t *testing.T) {
	bundle, _ := testBundle()
	bundle["assets/tiny-1.js"] = &fstest.MapFile{Data: []byte("export default 1;")}
	h := newSPAHandler(bundle, nil)
	for _, target := range []string{"/logo/32.png", "/assets/tiny-1.js"} {
		res := get(h, target, map[string]string{"Accept-Encoding": "gzip"})
		if res.StatusCode != http.StatusOK || res.Header.Get("Content-Encoding") != "" {
			t.Fatalf("%s: status=%d Content-Encoding=%q, want plain 200", target, res.StatusCode, res.Header.Get("Content-Encoding"))
		}
	}
}

func BenchmarkServeBundleScriptGzip(b *testing.B) {
	bundle, script := testBundle()
	h := newSPAHandler(bundle, nil)
	req := httptest.NewRequest(http.MethodGet, "/assets/app-abc123.js", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	b.SetBytes(int64(len(script)))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		h.ServeHTTP(httptest.NewRecorder(), req)
	}
}
