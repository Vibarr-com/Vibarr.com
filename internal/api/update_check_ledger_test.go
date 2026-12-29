package api

import (
	"context"
	"testing"
)

func TestUpdateCheckHostsAppearInNetworkLedger(t *testing.T) {
	srv := newInternalTestServer(t)
	// A cancelled context lets each request start but never reach the network.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := srv.UpdateChecker().CheckNow(ctx); err == nil {
		t.Fatal("a cancelled update check must fail")
	}

	entries, err := srv.movies.ListNetworkLedger(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	purposes := map[string]string{}
	for _, e := range entries {
		purposes[e.Host] = e.Purpose
	}
	for _, host := range []string{"vibarr.com", "github.com"} {
		if purposes[host] != "Update check" {
			t.Errorf("ledger entry for %s = %q, want %q", host, purposes[host], "Update check")
		}
	}
}
