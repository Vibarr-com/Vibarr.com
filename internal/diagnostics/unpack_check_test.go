package diagnostics

import (
	"context"
	"strings"
	"testing"
)

func TestUnpackCheckIsHealthyWithNoToolsInstalled(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	unpackCheckMu.Lock()
	unpackCheckAt = unpackCheckAt.AddDate(-1, 0, 0)
	unpackCheckMu.Unlock()

	res := checkUnpackEngines(context.Background())
	if res.Status != "ok" {
		t.Fatalf("unpacking is built in, so the check must be healthy without any tool: %+v", res)
	}
	if !strings.Contains(res.Detail, "built in") {
		t.Fatalf("the row should say unpacking is built in, got %q", res.Detail)
	}
}
