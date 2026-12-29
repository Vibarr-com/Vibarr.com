package downloads

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFetchReleasePayloadTorrentNZBAndMagnetRedirect(t *testing.T) {
	// 1. Valid bencoded .torrent
	torSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("d8:announce15:http://test/ann4:infod4:name4:testee"))
	}))
	defer torSrv.Close()
	fp, err := fetchReleasePayload(context.Background(), "torrent", torSrv.URL+"/dl.torrent")
	if err != nil || len(fp.Bytes) == 0 {
		t.Fatalf("valid torrent fetch failed: fp=%+v err=%v", fp, err)
	}

	// 2. Magnet redirect handled cleanly for torrent, rejected for usenet
	mag := "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567"
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", mag)
		w.WriteHeader(http.StatusFound)
	}))
	defer redirSrv.Close()
	fpMag, err := fetchReleasePayload(context.Background(), "torrent", redirSrv.URL+"/dl")
	if err != nil || fpMag.RedirectLink != mag {
		t.Fatalf("magnet redirect failed: fp=%+v err=%v", fpMag, err)
	}
	if _, err := fetchReleasePayload(context.Background(), "usenet", redirSrv.URL+"/dl"); !errors.Is(err, errPolicyRejected) {
		t.Fatalf("expected policy rejection for magnet redirect on usenet, got %v", err)
	}

	// 3. Indexer XML <error> body rejected by policy (must not upload garbage or fall back)
	errNZBSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<?xml version="1.0"?><error code="100" description="Bad key"/>`))
	}))
	defer errNZBSrv.Close()
	if _, err := fetchReleasePayload(context.Background(), "usenet", errNZBSrv.URL+"/get"); !errors.Is(err, errPolicyRejected) {
		t.Fatalf("expected policy rejection for XML error on NZB, got %v", err)
	}
}
