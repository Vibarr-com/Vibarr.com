package api_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/vibarr/vibarr/internal/config"
)

func TestSettingsShowDefaultFoldersToTheOwnerOnly(t *testing.T) {
	_, ts := newTestServer(t)
	cl, owner := setupOwnerClient(t, ts.URL)

	login := func(user, pass, role string) []*http.Cookie {
		r := doAuthedJSON(t, cl, owner, http.MethodPost, ts.URL+"/api/v1/users",
			`{"username":"`+user+`","password":"`+pass+`","role":"`+role+`"}`)
		_ = r.Body.Close()
		if r.StatusCode != http.StatusCreated {
			t.Fatalf("create %s: status %d", role, r.StatusCode)
		}
		r = doAuthedJSON(t, cl, nil, http.MethodPost, ts.URL+"/api/v1/auth/login", `{"username":"`+user+`","password":"`+pass+`"}`)
		_ = r.Body.Close()
		if r.StatusCode != http.StatusOK {
			t.Fatalf("login %s: status %d", role, r.StatusCode)
		}
		return r.Cookies()
	}
	member := login("member1", "MemberPassword1!", "member")
	kid := login("kid1", "KidPassword1!", "kid")

	get := func(cookies []*http.Cookie) (int, map[string]any) {
		r := doAuthedJSON(t, cl, cookies, http.MethodGet, ts.URL+"/api/v1/settings", "")
		defer r.Body.Close()
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		return r.StatusCode, m
	}

	code, m := get(owner)
	if code != http.StatusOK || m["media_dir_default"] != config.DefaultMediaDir() || m["staging_dir_default"] != config.DefaultStagingDir() {
		t.Fatalf("owner: status %d, media_dir_default=%v staging_dir_default=%v", code, m["media_dir_default"], m["staging_dir_default"])
	}
	for name, cookies := range map[string][]*http.Cookie{"member": member, "kid": kid} {
		_, m := get(cookies)
		for _, k := range []string{"media_dir_default", "staging_dir_default"} {
			if _, ok := m[k]; ok {
				t.Fatalf("%s received %s", name, k)
			}
		}
	}
	if code, _ := get(nil); code != http.StatusUnauthorized && code != http.StatusForbidden {
		t.Fatalf("anonymous: status %d", code)
	}

	r := doAuthedJSON(t, cl, owner, http.MethodPatch, ts.URL+"/api/v1/settings",
		`{"media_dir_default":"/elsewhere","staging_dir_default":"/elsewhere2","instance_name":"Home"}`)
	_ = r.Body.Close()
	if r.StatusCode != http.StatusOK {
		t.Fatalf("sending the read-only defaults back must be accepted, got %d", r.StatusCode)
	}
	if _, m = get(owner); m["media_dir_default"] != config.DefaultMediaDir() {
		t.Fatalf("read-only default was stored: %v", m["media_dir_default"])
	}
}
