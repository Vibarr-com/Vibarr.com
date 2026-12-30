package api_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

var routeParam = regexp.MustCompile(`\{[^}]+\}`)

// Every owner route must answer malformed input with a JSON client error, never a panic or a 500.
func TestEveryRouteSurvivesHostileInput(t *testing.T) {
	srv, _, _, ownerC, _, _, _ := setupMCPRBACServer(t)
	h := srv.Handler()
	ids := []string{"0", "-1", "abc", "99999999999999999999", "%F0%9F%98%80"}
	bodies := []string{"", "{", "[]", "null", `"x"`, `{"id":"x","name":123,"enabled":"yes","limit":-1}`, `{"unknown_field_zz":1}`, `{"name":"😀 名前","title":"😀"}`}
	queries := []string{"", "?limit=-1&offset=-5", "?limit=1000000000&page=-1", "?sort=zz;DROP&order=sideways", "?q=%27%22%3B--"}
	var bad []string
	for _, rt := range srv.Routes() {
		method, pattern, ok := strings.Cut(rt.Pattern, " ")
		if !ok || !strings.HasPrefix(pattern, "/api/") {
			continue
		}
		// Session routes would sign the owner out; streams never end.
		if strings.HasPrefix(pattern, "/api/v1/auth/") || strings.Contains(pattern, "restart") || strings.Contains(pattern, "shutdown") || strings.HasSuffix(pattern, "/events") || strings.Contains(pattern, "/stream") {
			continue
		}
		inputs, inQuery := bodies, method == http.MethodGet || method == http.MethodDelete
		if inQuery {
			inputs = queries
		}
		for _, id := range ids {
			path := strings.TrimSuffix(routeParam.ReplaceAllString(pattern, id), "...")
			for _, in := range inputs {
				target, body := path, in
				if inQuery {
					target, body = path+in, ""
				}
				code, ctype, out, panicked := hostileDo(h, method, target, body, ownerC)
				switch {
				case panicked != "":
					bad = append(bad, fmt.Sprintf("panic %s %s body=%q: %s", method, target, body, panicked))
				case code == http.StatusInternalServerError:
					bad = append(bad, fmt.Sprintf("%d %s %s body=%q: %.200s", code, method, target, body, out))
				case code >= 400 && !strings.HasPrefix(ctype, "application/json"):
					bad = append(bad, fmt.Sprintf("%d %s %s body=%q: non-JSON error %q", code, method, target, body, ctype))
				}
			}
		}
	}
	for _, b := range bad {
		t.Error(b)
	}
}

func hostileDo(h http.Handler, method, path, body string, c *http.Cookie) (code int, ctype, out, panicked string) {
	defer func() {
		if r := recover(); r != nil {
			panicked = fmt.Sprint(r)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req := httptest.NewRequest(method, path, nil).WithContext(ctx)
	if body != "" {
		req = httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(ctx)
		req.Header.Set("Content-Type", "application/json")
	}
	req.AddCookie(c)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Header().Get("Content-Type"), rec.Body.String(), ""
}
