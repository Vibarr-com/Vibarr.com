package api

import (
	"io"
	"net/http"
	"strings"
	"time"
)

// Request bodies must arrive promptly. Without a limit a client could announce a body, stop
// sending, and hold its connection (and goroutine) open for as long as it liked, even on a route
// that had already answered 401, because the server waits for the rest of the body.
var (
	// bodyReadTimeout bounds the whole body of an ordinary request (at most 1 MiB of JSON).
	bodyReadTimeout = 30 * time.Second
	// uploadStallTimeout is the longest pause tolerated while a large upload is in flight; any
	// data that arrives restarts it, so a slow but steady upload is never cut.
	uploadStallTimeout = 60 * time.Second
)

// isLargeUploadPath reports whether the request path takes file uploads (backups, playlists,
// guide data) that can legitimately run longer than bodyReadTimeout.
func isLargeUploadPath(path string) bool {
	return strings.HasSuffix(path, "/system/backups/verify") ||
		strings.HasSuffix(path, "/system/backups/restore") ||
		strings.Contains(path, "/api/v1/iptv/playlists") ||
		strings.Contains(path, "/api/v1/iptv/epg")
}

// limitBodyRead puts a read deadline on the connection for as long as the request body is
// outstanding. The deadline also covers the server's own draining of a body the handler never
// read. net/http lifts it once the body has been read in full, so event streams, long-running
// handlers and large responses are unaffected.
func limitBodyRead(w http.ResponseWriter, r *http.Request) {
	if r.Body == nil || r.Body == http.NoBody || r.ContentLength == 0 {
		return
	}
	rc := http.NewResponseController(w)
	if !isLargeUploadPath(r.URL.Path) {
		_ = rc.SetReadDeadline(time.Now().Add(bodyReadTimeout))
		return
	}
	if rc.SetReadDeadline(time.Now().Add(uploadStallTimeout)) == nil {
		r.Body = &steadyUploadBody{ReadCloser: r.Body, rc: rc}
	}
}

// steadyUploadBody restarts the stall deadline each time upload data arrives.
type steadyUploadBody struct {
	io.ReadCloser
	rc *http.ResponseController
}

func (b *steadyUploadBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err == nil && n > 0 {
		_ = b.rc.SetReadDeadline(time.Now().Add(uploadStallTimeout))
	}
	return n, err
}
