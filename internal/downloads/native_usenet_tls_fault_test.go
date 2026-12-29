package downloads

import (
	"context"
	"crypto/tls"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/nntp/nntptest"
)

// A provider whose secure connection cannot be set up pauses the download with a plain reason,
// keeps retrying on its own, and leaves no sockets or goroutines behind when the job is removed.
func TestNativeUsenetTLSFailuresPauseWithAPlainReason(t *testing.T) {
	cert, _, err := nntptest.SelfSignedCert("127.0.0.1", time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		tlsCfg   *tls.Config
		scheme   string
		mustSay  string
		mustHide []string
	}{
		{"certificate nobody vouches for", &tls.Config{Certificates: []tls.Certificate{cert}}, "nntps", "certificate", []string{"x509", "tls:"}},
		{"SSL asked of a port without SSL", nil, "nntps", "SSL", []string{"x509", "tls:", "first record"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			good := nntptest.New()
			h := newProviderHarness(t, good, 2)
			bad := nntptest.New()
			bad.User, bad.Pass = "user", "pass"
			files := plainSet(1, 12)
			bad.AddSet("rel", files)
			addr, err := bad.Start("127.0.0.1:0", tc.tlsCfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(bad.Close)
			if err := h.svc.DeleteClient(context.Background(), h.cred.ID); err != nil {
				t.Fatalf("remove plain provider: %v", err)
			}
			cl, err := h.svc.AddClient(context.Background(), AddClientInput{
				Name: "Secure", Kind: ClientKindVibarrUsenet,
				BaseURL: fmt.Sprintf("%s://%s?conns=3", tc.scheme, addr), Username: "user", Secret: "pass",
			})
			if err != nil {
				t.Fatalf("AddClient: %v", err)
			}
			h.cred = clientCreds{ID: cl.ID, Name: cl.Name, Kind: ClientKindVibarrUsenet, Enabled: true}
			baseG := settledGoroutines()
			id, err := h.svc.native.Submit(context.Background(), h.cred, "Secure.Release.1080p", bad.NZB("rel", ""))
			if err != nil {
				t.Fatalf("Submit: %v", err)
			}
			it := h.waitQueue(id, 20*time.Second, "a pause that names the secure connection", func(it *LiveQueueItem) bool {
				return it != nil && it.Paused && strings.Contains(it.Status, tc.mustSay)
			})
			for _, raw := range tc.mustHide {
				if strings.Contains(it.Status, raw) {
					t.Fatalf("status shows raw error text %q: %s", raw, it.Status)
				}
			}
			if !strings.Contains(it.Status, "automatically") {
				t.Fatalf("status should say the download is tried again on its own: %s", it.Status)
			}
			if err := h.svc.native.Remove(id, true); err != nil {
				t.Fatalf("remove: %v", err)
			}
			if g := settledGoroutines(); g > baseG+4 {
				t.Fatalf("goroutines grew from %d to %d", baseG, g)
			}
			if got := bad.Stats().CurConns; got != 0 {
				t.Fatalf("%d sockets left open on the provider", got)
			}
		})
	}
}
