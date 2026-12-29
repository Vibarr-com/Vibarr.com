package netguard

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestRedirectsToDisguisedPrivateHostsAreRefused(t *testing.T) {
	targets := map[string]string{
		"/mapped":    "https://[::ffff:10.0.0.1]/x",
		"/nat64":     "https://[64:ff9b::a9fe:a9fe]/x",
		"/sixtofour": "https://[2002:a00:1::1]/x",
		"/zone":      "https://[fd00::1%25lo0]/x",
		"/hex":       "https://0x0a.0.0.1/x",
		"/decimal":   "https://167772161/x",
		"/short":     "https://10.1/x",
		"/dot":       "https://10.0.0.1./x",
		"/wide":      "https://１０.０.０.１/x",
		"/userinfo":  "https://public.example.com@10.0.0.1/x",
		"/private":   "https://192.168.1.1:8443/x",
		"/any":       "https://0.0.0.0/x",
		"/chain":     "/mapped",
	}
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if to, ok := targets[r.URL.Path]; ok {
			http.Redirect(w, r, to, http.StatusFound)
		}
	}))
	defer origin.Close()

	var lookups atomic.Int32
	client := NewHTTPClient(ClientConfig{
		Timeout:       5 * time.Second,
		AllowLoopback: true,
		HTTPSOnly:     true,
		MaxRedirects:  3,
		LookupIPAddr: func(ctx context.Context, host string) ([]net.IPAddr, error) {
			lookups.Add(1)
			return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
		},
	})
	client.Transport.(*http.Transport).TLSClientConfig = origin.Client().Transport.(*http.Transport).TLSClientConfig

	for path, to := range targets {
		resp, err := client.Get(origin.URL + path)
		if err == nil {
			_ = resp.Body.Close()
			t.Errorf("redirect to %s was followed, want ErrUnsafeURL", to)
			continue
		}
		if !errors.Is(err, ErrUnsafeURL) {
			t.Errorf("redirect to %s: got %v, want ErrUnsafeURL", to, err)
		}
	}
	if n := lookups.Load(); n != 0 {
		t.Errorf("%d DNS lookups ran for redirect targets that are not names", n)
	}
}
