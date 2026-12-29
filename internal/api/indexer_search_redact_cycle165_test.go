package api_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCycle165IndexerSearchRedactsEmbeddedAPIKeysInLinks(t *testing.T) {
	const secretKey = "SUPER_SECRET_NEWZNAB_KEY_9988"
	mockIdx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		if r.URL.Query().Get("t") == "caps" {
			_, _ = w.Write([]byte(`<caps><server title="MockIdx"/><categories><category id="2000" name="Movies"/></categories></caps>`))
			return
		}
		_, _ = fmt.Fprintf(w, `<?xml version="1.0" encoding="utf-8"?>
<rss version="2.0" xmlns:newznab="http://www.newznab.com/DTD/2010/feeds/attributes/">
  <channel>
    <item>
      <title>Dune.Part.Two.2024.2160p.WEB-DL.DDP5.1.Atmos.H.265-FLUX</title>
      <link>https://idx.example.test/api?t=get&amp;id=abc123&amp;apikey=%s</link>
      <enclosure url="https://idx.example.test/api?t=get&amp;id=abc123&amp;apikey=%s" length="19000000000" type="application/x-nzb"/>
      <newznab:attr name="size" value="19000000000"/>
    </item>
  </channel>
</rss>`, secretKey, secretKey)
	}))
	defer mockIdx.Close()

	_, ts := newTestServer(t)
	cl, ownerCookies := setupOwnerClient(t, ts.URL)

	addBody := fmt.Sprintf(`{"name":"MockIdx","protocol":"newznab","base_url":%q,"api_key":%q}`, mockIdx.URL, secretKey)
	resAdd := doAuthedJSON(t, cl, ownerCookies, http.MethodPost, ts.URL+"/api/v1/indexers", addBody)
	_ = resAdd.Body.Close()
	if resAdd.StatusCode != http.StatusCreated && resAdd.StatusCode != http.StatusOK {
		t.Fatalf("add indexer status=%d", resAdd.StatusCode)
	}

	resSearch := doAuthedJSON(t, cl, ownerCookies, http.MethodPost, ts.URL+"/api/v1/indexers/search",
		`{"query":"Dune Part Two 2024","profile_id":"2160p-dv-remux"}`)
	raw, _ := io.ReadAll(resSearch.Body)
	_ = resSearch.Body.Close()
	if resSearch.StatusCode != http.StatusOK {
		t.Fatalf("search status=%d body=%s", resSearch.StatusCode, string(raw))
	}
	if strings.Contains(string(raw), secretKey) {
		t.Fatalf("POST /api/v1/indexers/search leaked indexer API key in response: %s", string(raw))
	}
	if !strings.Contains(string(raw), "Dune.Part.Two.2024") {
		t.Fatalf("expected search result in response, got: %s", string(raw))
	}
}
