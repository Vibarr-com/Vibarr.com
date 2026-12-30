package downloads

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFetchReleasePayloadFailsFastOnIndexer429And401WithoutLeakingURL(t *testing.T) {
	for _, code := range []int{http.StatusTooManyRequests, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound} {
		idxSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if code == http.StatusTooManyRequests {
				w.Header().Set("Retry-After", "60")
			}
			w.WriteHeader(code)
		}))
		_, err := fetchReleasePayload(context.Background(), "usenet", idxSrv.URL+"/getnzb/1?apikey=SECRET")
		idxSrv.Close()

		if err == nil || !errors.Is(err, errPolicyRejected) {
			t.Fatalf("HTTP %d: expected errPolicyRejected, got %v", code, err)
		}
		if strings.Contains(err.Error(), "SECRET") {
			t.Fatalf("HTTP %d: error leaks the indexer key: %v", code, err)
		}
	}
}

func TestFetchReleasePayloadBOMErrorAndValidNZBContainingErrorToken(t *testing.T) {
	// 1. UTF-8 BOM before Newznab XML <error> still extracts code & description cleanly.
	bomErrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(append([]byte{0xEF, 0xBB, 0xBF}, []byte(`<?xml version="1.0" encoding="UTF-8"?><error code="501" description="Download limit Reached"/>`)...))
	}))
	defer bomErrSrv.Close()

	_, err := fetchReleasePayload(context.Background(), "usenet", bomErrSrv.URL+"/nzb")
	if err == nil || !errors.Is(err, errPolicyRejected) || !strings.Contains(err.Error(), "501") || !strings.Contains(err.Error(), "Download limit Reached") {
		t.Fatalf("expected BOM XML error detail, got %v", err)
	}

	// 2. Valid NZB whose metadata/subject contains "<error" is NOT falsely rejected.
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `<?xml version="1.0"?><nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><head><meta type="title">Trial &amp; &lt;error&gt;</meta></head><!-- <error note> --><file subject="x"><segments><segment bytes="10" number="1">id</segment></segments></file></nzb>`)
	}))
	defer okSrv.Close()

	got, err := fetchReleasePayload(context.Background(), "usenet", okSrv.URL+"/nzb")
	if err != nil || len(got.Bytes) == 0 {
		t.Fatalf("valid NZB should not be rejected: err=%v", err)
	}
}
