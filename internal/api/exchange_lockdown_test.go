package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/exchange"
)

func TestLockdownStopsLinkedServers(t *testing.T) {
	env := newSupporterTestEnv(t)
	srv, ctx := env.srv, context.Background()
	root := t.TempDir()
	setMediaDirForTest(t, srv, root)
	const film = "Movies/Arrival (2016).mkv"
	writeVideoForTest(t, root, film)
	CatalogMediaForTest(t, srv.db.Main, root)
	const size = 256 << 20
	if err := os.Truncate(filepath.Join(root, filepath.FromSlash(film)), size); err != nil {
		t.Fatal(err)
	}
	token := pairedPeerForTest(t, srv)
	if _, err := srv.db.Main.Exec("UPDATE exchange_peers SET allow_downloads = 1"); err != nil {
		t.Fatal(err)
	}
	unused, err := srv.exchange.CreatePass(ctx, exchange.CreatePassInput{ServerURL: "https://films.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	pass, err := exchange.DecodePass(unused.PassCode)
	if err != nil {
		t.Fatal(err)
	}
	redeem, _ := json.Marshal(exchange.RedeemRequest{Token: pass.Token, PeerUUID: "second-peer", PeerName: "Other", ProtocolVersion: exchange.ProtocolVersion})
	hash, err := srv.exchange.NewItemIDHasher(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const base = "/api/v1/exchange/v1/"
	open := func(method, path string, body []byte) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, env.ts.URL+base+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Vibarr-Peer-Token", token)
		res, err := (&http.Client{Transport: &http.Transport{}}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = res.Body.Close() })
		return res
	}
	lockdown := func(on bool) {
		t.Helper()
		if st, raw, _ := env.doJSON(http.MethodPost, "/api/v1/security/lockdown", map[string]any{"enabled": on}, []*http.Cookie{env.ownerCookie}); st != http.StatusOK {
			t.Fatalf("lockdown %v = %d %s", on, st, raw)
		}
	}

	item := "?item=" + hash(film)
	running := map[string]*http.Response{}
	for _, name := range []string{"stream", "download"} {
		res := open(http.MethodGet, name+item, nil)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("%s before lockdown = %d", name, res.StatusCode)
		}
		running[name] = res
	}
	lockdown(true)

	for name, res := range running {
		if n, err := io.Copy(io.Discard, res.Body); err == nil || n >= size {
			t.Errorf("a %s that was already open went on during lockdown (%d bytes, err %v)", name, n, err)
		}
	}
	for _, path := range []string{"ping", "catalog", "stream" + item, "download" + item, "subtitle" + item + "&sub=0"} {
		if res := open(http.MethodGet, path, nil); res.StatusCode != http.StatusLocked {
			t.Errorf("GET %s during lockdown = %d, want 423", path, res.StatusCode)
		}
	}
	if res := open(http.MethodPost, "redeem", redeem); res.StatusCode != http.StatusLocked {
		t.Errorf("use an exchange pass during lockdown = %d, want 423", res.StatusCode)
	}
	if t.Failed() {
		return
	}

	lockdown(false)
	if res := open(http.MethodGet, "catalog", nil); res.StatusCode != http.StatusOK {
		t.Errorf("catalog after lockdown = %d, want 200", res.StatusCode)
	}
	if res := open(http.MethodPost, "redeem", redeem); res.StatusCode != http.StatusOK {
		t.Errorf("the unused pass after lockdown = %d, want 200", res.StatusCode)
	}
	lockdown(true)
	if res := open(http.MethodPost, "disconnect", nil); res.StatusCode != http.StatusOK {
		t.Errorf("a linked server could not disconnect during lockdown: %d", res.StatusCode)
	}
}
