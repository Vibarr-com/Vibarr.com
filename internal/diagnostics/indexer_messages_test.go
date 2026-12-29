package diagnostics

import (
	"strings"
	"testing"
)

func TestIndexerReadinessSaysWhatToDoNext(t *testing.T) {
	none := checkIndexersReadiness("both", "vibarr", 0, 0)
	if none.Status != "warn" || none.Action != "open_indexers" || !strings.Contains(none.Detail, "API key") {
		t.Errorf("no indexer: %+v, want warn that asks for the address and API key", none)
	}
	paused := checkIndexersReadiness("both", "vibarr", 2, 0)
	if paused.Status != "error" || paused.Action != "open_indexers" {
		t.Fatalf("all paused: %+v, want error + open_indexers", paused)
	}
	if strings.Contains(paused.Detail, "circuit-breaker") {
		t.Errorf("all paused: detail uses jargon: %s", paused.Detail)
	}
	for _, w := range []string{"failed", "press Test", "API key"} {
		if !strings.Contains(paused.Detail, w) {
			t.Errorf("all paused: detail %q lacks %q", paused.Detail, w)
		}
	}
	some := checkIndexersReadiness("both", "vibarr", 3, 1)
	if some.Status != "ok" || some.Action != "open_indexers" || !strings.Contains(some.Detail, "press Test") {
		t.Errorf("some paused: %+v, want ok that points at Test in Indexers", some)
	}
}
