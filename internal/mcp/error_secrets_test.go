package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
)

func TestToolErrorsNeverCarryCredentialsEvenForOwners(t *testing.T) {
	h := NewHandler(Deps{})
	idx := h.byID["vibarr_search_indexers"]
	h.tools[idx].Run = func(context.Context, *auth.User, json.RawMessage) (any, error) {
		return nil, errors.New(`Get "https://admin:hunter2pass@indexer.example/api?t=search&apikey=abc123secretkey&q=dune": dial tcp: i/o timeout`)
	}
	out := callTool(t, h, guardOwner, "vibarr_search_indexers", `{"query":"dune"}`)
	if !mcpRespIsErr(out) {
		t.Fatalf("expected a tool error, got %+v", out)
	}
	text := mcpRespText(out)
	for _, secret := range []string{"abc123secretkey", "hunter2pass"} {
		if strings.Contains(text, secret) {
			t.Errorf("owner error text leaks %q: %s", secret, text)
		}
	}
	if !strings.Contains(text, "indexer.example") || !strings.Contains(text, "timeout") {
		t.Errorf("owner should still see which host failed and why: %s", text)
	}
}
