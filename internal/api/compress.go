package api

import (
	"compress/gzip"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"
)

// compressMinBytes is the smallest response body worth compressing: below it the gzip framing and CPU
// cost more than the bytes saved.
const compressMinBytes = 1024

var gzipWriters = sync.Pool{New: func() any {
	zw, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
	return zw
}}

// compressResponses gzips text-like response bodies (JSON, playlists, calendars, CSV) for clients that
// accept it. Event streams, media, ranged and already-encoded responses pass through untouched.
func compressResponses(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Upgrade") != "" || carriesSecrets(r.URL.Path) || r.Header.Get("Range") != "" || !acceptsGzip(r.Header.Get("Accept-Encoding")) {
			next.ServeHTTP(w, r)
			return
		}
		cw := &compressWriter{ResponseWriter: w}
		defer cw.finish()
		next.ServeHTTP(cw, r)
	})
}

// carriesSecrets reports whether a path can answer with a secret (a key, a token, a sign-in
// challenge). The size of a compressed answer depends on its content, so an answer that holds
// a secret next to text a visitor can influence is never compressed. Answers that create a
// secret are replies to a write and are already left alone because only reads are compressed.
func carriesSecrets(path string) bool {
	for _, part := range []string{"/auth/", "/api-keys", "/invites", "/passkeys", "/backup"} {
		if strings.Contains(path, part) {
			return true
		}
	}
	return false
}

func acceptsGzip(header string) bool {
	for _, part := range strings.Split(header, ",") {
		name, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if !strings.EqualFold(strings.TrimSpace(name), "gzip") {
			continue
		}
		q := strings.TrimSpace(params)
		return q != "q=0" && q != "q=0.0" && q != "q=0.00" && q != "q=0.000"
	}
	return false
}

func compressibleContentType(value string) bool {
	mediaType, _, err := mime.ParseMediaType(value)
	if err != nil {
		return false
	}
	switch mediaType {
	case "text/event-stream":
		return false
	case "application/json", "application/javascript", "application/xml", "application/x-ndjson",
		"application/x-mpegurl", "application/vnd.apple.mpegurl", "image/svg+xml":
		return true
	}
	return strings.HasPrefix(mediaType, "text/")
}

const (
	compressUndecided = iota
	compressPending
	compressActive
	compressPassthrough
)

type compressWriter struct {
	http.ResponseWriter
	mode    int
	status  int
	pending []byte
	zw      *gzip.Writer
}

func (c *compressWriter) Unwrap() http.ResponseWriter { return c.ResponseWriter }

func (c *compressWriter) WriteHeader(status int) {
	if c.mode != compressUndecided {
		return
	}
	if status >= 100 && status < 200 {
		c.ResponseWriter.WriteHeader(status)
		return
	}
	c.status = status
	h := c.Header()
	bodyless := status == http.StatusNoContent || status == http.StatusNotModified
	if bodyless || status == http.StatusPartialContent || h.Get("Content-Encoding") != "" || !compressibleContentType(h.Get("Content-Type")) {
		c.mode = compressPassthrough
		c.ResponseWriter.WriteHeader(status)
		return
	}
	h.Add("Vary", "Accept-Encoding")
	c.mode = compressPending
}

func (c *compressWriter) Write(p []byte) (int, error) {
	if c.mode == compressUndecided {
		c.WriteHeader(http.StatusOK)
	}
	switch c.mode {
	case compressPassthrough:
		return c.ResponseWriter.Write(p)
	case compressActive:
		return c.zw.Write(p)
	}
	if len(c.pending)+len(p) < compressMinBytes {
		c.pending = append(c.pending, p...)
		return len(p), nil
	}
	h := c.Header()
	h.Set("Content-Encoding", "gzip")
	h.Del("Content-Length")
	h.Del("Accept-Ranges")
	c.ResponseWriter.WriteHeader(c.status)
	c.zw = gzipWriters.Get().(*gzip.Writer)
	c.zw.Reset(c.ResponseWriter)
	c.mode = compressActive
	if len(c.pending) > 0 {
		if _, err := c.zw.Write(c.pending); err != nil {
			return 0, err
		}
		c.pending = nil
	}
	return c.zw.Write(p)
}

// sendPendingPlain commits a response that stayed under compressMinBytes without compressing it.
func (c *compressWriter) sendPendingPlain() {
	c.mode = compressPassthrough
	c.ResponseWriter.WriteHeader(c.status)
	if len(c.pending) > 0 {
		_, _ = c.ResponseWriter.Write(c.pending)
		c.pending = nil
	}
}

func (c *compressWriter) Flush() {
	switch c.mode {
	case compressUndecided:
		c.mode = compressPassthrough
		c.ResponseWriter.WriteHeader(http.StatusOK)
	case compressPending:
		c.sendPendingPlain()
	case compressActive:
		_ = c.zw.Flush()
	}
	if f, ok := c.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (c *compressWriter) finish() {
	switch c.mode {
	case compressPending:
		c.sendPendingPlain()
	case compressActive:
		_ = c.zw.Close()
		c.zw.Reset(io.Discard)
		gzipWriters.Put(c.zw)
		c.zw = nil
		c.mode = compressPassthrough
	}
}
