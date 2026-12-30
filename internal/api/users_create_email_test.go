package api_test

import (
	"net/http"
	"strings"
	"testing"
)

func TestCreateUserKeepsAndValidatesEmail(t *testing.T) {
	h := newAccountHousehold(t)
	st, body := h.do(h.owner, "POST", "/api/v1/users", `{"username":"withmail","password":"UserPassword1!","role":"member","email":"Reader@Example.com"}`)
	if st != http.StatusCreated {
		t.Fatalf("create: %d %s", st, body)
	}
	if !strings.Contains(body, `"email":"reader@example.com"`) {
		t.Fatalf("email typed at create was not kept: %s", body)
	}
	_, list := h.do(h.owner, "GET", "/api/v1/users", "")
	if !strings.Contains(list, `"reader@example.com"`) {
		t.Fatalf("email missing from user list: %s", list)
	}
	if st, body := h.do(h.owner, "POST", "/api/v1/users", `{"username":"badmail","password":"UserPassword1!","role":"member","email":"not an address"}`); st != http.StatusBadRequest {
		t.Fatalf("invalid email must be refused, got %d %s", st, body)
	}
}
