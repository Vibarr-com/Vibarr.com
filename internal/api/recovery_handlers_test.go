package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestSearchAgainForDownloadByRole(t *testing.T) {
	h := newAccountHousehold(t)
	st, body := h.do(h.owner, "POST", "/api/v1/downloads", `{"release_title":"Some.Movie.2020.1080p.WEB-DL-GRP","protocol":"usenet"}`)
	if st != http.StatusCreated {
		t.Fatalf("create download: %d %s", st, body)
	}
	var dl struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal([]byte(body), &dl)
	path := fmt.Sprintf("/api/v1/downloads/%d/search-again", dl.ID)

	if st, _ := h.do(nil, "POST", path, ""); st != http.StatusUnauthorized {
		t.Fatalf("anonymous: expected 401, got %d", st)
	}
	for _, name := range []string{"viewer", "kiddo"} {
		if st, _ := h.do(h.login(name, accountUserPassword), "POST", path, ""); st != http.StatusForbidden {
			t.Fatalf("%s: expected 403, got %d", name, st)
		}
	}
	if st, body := h.do(h.owner, "POST", path, ""); st != http.StatusConflict || !strings.Contains(body, "failed or blocked") {
		t.Fatalf("a download that has not failed: expected 409, got %d %s", st, body)
	}
	if st, body := h.do(h.owner, "POST", fmt.Sprintf("/api/v1/downloads/%d/transition", dl.ID), `{"next_state":"failed"}`); st != http.StatusOK {
		t.Fatalf("mark failed: %d %s", st, body)
	}
	if st, body := h.do(h.owner, "POST", path, ""); st != http.StatusConflict || !strings.Contains(body, "not linked") {
		t.Fatalf("a failed download without a library title: expected 409, got %d %s", st, body)
	}
	if st, _ := h.do(h.owner, "POST", "/api/v1/downloads/999999/search-again", ""); st != http.StatusNotFound {
		t.Fatalf("unknown download: expected 404, got %d", st)
	}
}

func TestAutomaticRetryOfFailedDownloadsIsOffUntilTheOwnerTurnsItOn(t *testing.T) {
	h := newAccountHousehold(t)
	read := func() bool {
		_, body := h.do(h.owner, "GET", "/api/v1/settings", "")
		var v struct {
			On bool `json:"failed_download_auto_retry"`
		}
		_ = json.Unmarshal([]byte(body), &v)
		return v.On
	}
	if read() {
		t.Fatal("automatic retry must be off on a new install")
	}
	if st, _ := h.do(h.login("viewer", accountUserPassword), "PATCH", "/api/v1/settings", `{"failed_download_auto_retry":true}`); st != http.StatusForbidden {
		t.Fatalf("a member must not change the setting, got %d", st)
	}
	if st, body := h.do(h.owner, "PATCH", "/api/v1/settings", `{"failed_download_auto_retry":true}`); st != http.StatusOK {
		t.Fatalf("owner enable: %d %s", st, body)
	}
	if !read() {
		t.Fatal("the setting must read back as on")
	}
}
