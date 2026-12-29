package downloads

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFetchReleasePayloadGzippedNZBAndXMLErrorDetails(t *testing.T) {
	t.Run("raw gzipped nzb without Content-Encoding is decompressed and accepted", func(t *testing.T) {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		_, _ = gz.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><file subject="test"><segments><segment bytes="100" number="1">id</segment></segments></file></nzb>`))
		_ = gz.Close()

		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/x-nzb")
			_, _ = w.Write(buf.Bytes())
		}))
		defer ts.Close()

		got, err := fetchReleasePayload(context.Background(), "usenet", ts.URL+"/getnzb/123")
		if err != nil {
			t.Fatalf("expected gzipped NZB to succeed, got err: %v", err)
		}
		if !bytes.Contains(got.Bytes, []byte("<nzb")) {
			t.Fatalf("expected decompressed NZB XML bytes, got %q", string(got.Bytes))
		}
	})

	t.Run("newznab XML error surfaces code and description", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><error code="500" description="Daily download limit reached"/>`))
		}))
		defer ts.Close()

		_, err := fetchReleasePayload(context.Background(), "usenet", ts.URL+"/getnzb/123")
		if err == nil {
			t.Fatalf("expected error on Newznab XML error")
		}
		if !errors.Is(err, errPolicyRejected) {
			t.Fatalf("expected errPolicyRejected, got %v", err)
		}
		if !strings.Contains(err.Error(), "500") || !strings.Contains(err.Error(), "Daily download limit reached") {
			t.Fatalf("expected error code & description in %q", err.Error())
		}
	})

	t.Run("HTTP 429 includes Retry-After guidance", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer ts.Close()

		_, err := fetchReleasePayload(context.Background(), "usenet", ts.URL+"/getnzb/123")
		if err == nil || !strings.Contains(err.Error(), "429") || !strings.Contains(err.Error(), "120") {
			t.Fatalf("expected HTTP 429 with Retry-After, got %v", err)
		}
	})
}
