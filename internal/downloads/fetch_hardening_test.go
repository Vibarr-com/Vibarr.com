package downloads

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestFetchReleasePayloadPreservesPolicyRejectedOnRedirectAndDial(t *testing.T) {
	loopSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/loop", http.StatusFound)
	}))
	defer loopSrv.Close()

	if _, err := fetchReleasePayload(context.Background(), "usenet", loopSrv.URL+"/loop"); !errors.Is(err, errPolicyRejected) {
		t.Fatalf("expected errPolicyRejected on excessive redirects, got %v", err)
	}

	schemeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "file:///etc/passwd")
		w.WriteHeader(http.StatusFound)
	}))
	defer schemeSrv.Close()

	if _, err := fetchReleasePayload(context.Background(), "usenet", schemeSrv.URL+"/start"); !errors.Is(err, errPolicyRejected) {
		t.Fatalf("expected errPolicyRejected on unsupported redirect scheme, got %v", err)
	}

	// 6to4 encoding of link-local cloud metadata 169.254.169.254 (a9fe:a9fe).
	if err := checkReleaseDialAddress("[2002:a9fe:a9fe::1]:80"); !errors.Is(err, errPolicyRejected) {
		t.Fatalf("expected 6to4 link-local address to fail with errPolicyRejected, got %v", err)
	}

	// Local indexer -> public host -> loopback bounce must be rejected.
	uOrig, _ := url.Parse("http://127.0.0.1:9696/1/download")
	uPub, _ := url.Parse("http://203.0.113.10/redirect")
	uBack, _ := url.Parse("http://127.0.0.1:9705/api/v1/settings")
	err := releaseFetchCheckRedirect(
		&http.Request{URL: uBack, Header: http.Header{}},
		[]*http.Request{
			{URL: uOrig, Header: http.Header{}},
			{URL: uPub, Header: http.Header{}},
		},
	)
	if !errors.Is(err, errPolicyRejected) {
		t.Fatalf("expected local->public->loopback bounce to fail with errPolicyRejected, got %v", err)
	}
}
