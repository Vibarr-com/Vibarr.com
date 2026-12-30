package mcp

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
)

func toolCallRows(t *testing.T, dbm *db.Manager) int {
	t.Helper()
	var n int
	if err := dbm.Activity.QueryRow("SELECT COUNT(*) FROM events WHERE type = 'mcp.tool_called'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestRejectedToolCallsAreRecordedAtABoundedPace(t *testing.T) {
	dbm := openGuardDB(t)
	h := NewHandler(Deps{DB: dbm, Events: events.NewBus(dbm)})
	now := time.Unix(1_800_000_000, 0)
	h.now = func() time.Time { return now }
	kid := &auth.User{ID: 7, Username: "kid", Role: "kid", AuthMethod: "session", Scopes: []string{auth.ScopeRead}}

	for i := 0; i < 200; i++ {
		out := callTool(t, h, kid, fmt.Sprintf("made_up_%d", i), `{"note":"x"}`)
		if out["error"] == nil && !mcpRespIsErr(out) {
			t.Fatalf("call %d to an unknown tool was not refused: %+v", i, out)
		}
	}
	flood := toolCallRows(t, dbm)
	if flood == 0 || flood > rejectedAuditBurst {
		t.Fatalf("200 refused calls from one caller left %d activity rows, want 1..%d", flood, rejectedAuditBurst)
	}

	callTool(t, h, guardMember, "no_such_tool", `{}`)
	if got := toolCallRows(t, dbm); got != flood+1 {
		t.Fatalf("another caller's refused call must still be recorded: rows %d, want %d", got, flood+1)
	}

	now = now.Add(time.Minute)
	callTool(t, h, kid, "made_up_later", `{}`)
	if got := toolCallRows(t, dbm); got != flood+2 {
		t.Fatalf("a refused call after a quiet minute must be recorded again: rows %d, want %d", got, flood+2)
	}
}

func TestToolCallsAreLimitedPerCaller(t *testing.T) {
	dbm := openGuardDB(t)
	h := NewHandler(Deps{DB: dbm, Events: events.NewBus(dbm)})
	now := time.Unix(1_800_000_000, 0)
	h.now = func() time.Time { return now }
	limited := func(out map[string]any) bool {
		return mcpRespIsErr(out) && strings.Contains(mcpRespText(out), "rate limit")
	}

	const calls = callBurst + 90
	refused := 0
	for i := 0; i < calls; i++ {
		out := callTool(t, h, guardMember, "library_search", `{"query":"dune"}`)
		if limited(out) {
			refused++
		} else if refused > 0 {
			t.Fatalf("call %d ran after the limit was reached", i)
		}
	}
	if refused != calls-callBurst {
		t.Fatalf("refused %d of %d rapid calls, want %d", refused, calls, calls-callBurst)
	}
	if got, max := toolCallRows(t, dbm), callBurst+rejectedAuditBurst; got < callBurst || got > max {
		t.Fatalf("activity rows = %d, want every call that ran (%d) and at most %d in all", got, callBurst, max)
	}

	if out := callTool(t, h, guardOwner, "library_search", `{"query":"dune"}`); limited(out) {
		t.Fatal("another caller must have its own budget")
	}
	now = now.Add(5 * time.Second)
	if out := callTool(t, h, guardMember, "library_search", `{"query":"dune"}`); limited(out) {
		t.Fatal("the budget must refill with time")
	}
}
