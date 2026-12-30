package web

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/fstest"
)

func TestShellServedOnANestedPathPointsBackAtTheAppRoot(t *testing.T) {
	bundle := fstest.MapFS{
		"index.html": {Data: []byte(`<html><head><link rel="manifest" href="./manifest.webmanifest" />` +
			`<script type="module" src="./assets/app-abc123.js"></script></head><body></body></html>`)},
		"assets/app-abc123.js": {Data: []byte("export {};")},
	}
	h := newSPAHandler(bundle, func() string { return "/vibarr" })

	for target, prefix := range map[string]string{
		"/":             "./",
		"/library":      "./",
		"/a%2Fb":        "./",
		"/library/":     "../",
		"/watch/movie":  "../",
		"/watch/movie/": "../../",
	} {
		res := get(h, target, nil)
		body, _ := io.ReadAll(res.Body)
		page := string(body)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("%s: status %d, want 200", target, res.StatusCode)
		}
		for _, want := range []string{`src="` + prefix + `assets/app-abc123.js"`, `href="` + prefix + `manifest.webmanifest"`} {
			if !strings.Contains(page, want) {
				t.Errorf("%s: shell does not contain %s:\n%s", target, want, page)
			}
		}
	}
}

func TestShellOnAVeryDeepPathStaysSmall(t *testing.T) {
	bundle := fstest.MapFS{
		"index.html": {Data: []byte(`<html><head><script type="module" src="./assets/app-abc123.js"></script></head><body></body></html>`)},
	}
	h := newSPAHandler(bundle, nil)
	res := get(h, "/"+strings.Repeat("a/", 5000), nil)
	body, _ := io.ReadAll(res.Body)
	if len(body) > 1024 {
		t.Fatalf("shell on a very deep path is %d bytes, want it no larger than the plain shell", len(body))
	}
}
