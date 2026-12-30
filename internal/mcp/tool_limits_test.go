package mcp

import (
	"strings"
	"testing"
)

func TestToolsThatReachOutsideOrWalkDisksHaveTheirOwnLimit(t *testing.T) {
	h := NewHandler(Deps{})
	heavy := map[string]bool{"scanner_scan": true, "cleanup_preview": true}
	for i := range h.tools {
		tool := &h.tools[i]
		if (tool.OpenWorld || heavy[tool.Name]) && h.limits[tool.Name] == nil {
			t.Errorf("%s has no per-caller limit", tool.Name)
		}
	}

	limited := func(out map[string]any) bool {
		return mcpRespIsErr(out) && strings.Contains(mcpRespText(out), "rate limit")
	}
	hit := false
	for i := 0; i < 30 && !hit; i++ {
		hit = limited(callTool(t, h, guardOwner, "apps_queue", `{}`))
	}
	if !hit {
		t.Fatal("rapid apps_queue calls must be rate limited")
	}
	if limited(callTool(t, h, guardOwner, "library_search", `{"query":"dune"}`)) {
		t.Fatal("local tools must not share the budget")
	}
}
