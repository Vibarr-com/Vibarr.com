package api_test

import (
	"net/http"
	"strings"
	"testing"
)

func TestFirstRunSetupHoldsTheOwnerNameTo32Characters(t *testing.T) {
	dbm, ts := newSetupTestServer(t)

	res := postSetup(t, ts, `{"username":"`+strings.Repeat("u", 33)+`","password":"abcdefgh1"}`)
	res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("33-character owner name: status %d, want 400", res.StatusCode)
	}
	var users int
	if err := dbm.Main.QueryRow("SELECT COUNT(*) FROM users").Scan(&users); err != nil {
		t.Fatalf("count users: %v", err)
	}
	if users != 0 {
		t.Fatalf("a refused setup left %d account(s) behind", users)
	}

	// Letters are counted, not bytes, and surrounding spaces do not count.
	res = postSetup(t, ts, `{"username":"  `+strings.Repeat("é", 32)+`  ","password":"abcdefgh1"}`)
	res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("32-letter owner name: status %d, want 201", res.StatusCode)
	}
}
