package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
)

// A film that is already playing stops when bedtime starts; a viewer without a bedtime keeps it.
func TestDirectStreamEndsWhenBedtimeStarts(t *testing.T) {
	prev := playbackPolicyRecheck
	playbackPolicyRecheck = 50 * time.Millisecond
	t.Cleanup(func() { playbackPolicyRecheck = prev })

	const size = 64 << 20
	play := func(bedtime bool) (int64, error, *httptest.Server, *http.Cookie, string) {
		t.Helper()
		srv, ts, cookie, mediaDir := newCapTestServer(t)
		const name = "Long Film (2020).mp4"
		full := filepath.Join(mediaDir, name)
		if err := os.WriteFile(full, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(full, size); err != nil {
			t.Fatal(err)
		}
		target := ts.URL + "/api/v1/player/stream?" + url.Values{"path": {name}}.Encode()
		req, _ := http.NewRequest(http.MethodGet, target, nil)
		req.AddCookie(cookie)
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("open stream = %d", resp.StatusCode)
		}
		if _, err := io.ReadFull(resp.Body, make([]byte, 64<<10)); err != nil {
			t.Fatalf("stream start: %v", err)
		}
		if bedtime {
			now := time.Now().UTC()
			curfew := fmt.Sprintf(`{"enabled":true,"start_hhmm":%q,"end_hhmm":%q,"tz":"UTC"}`,
				now.Add(-time.Hour).Format("15:04"), now.Add(2*time.Hour).Format("15:04"))
			if _, err := srv.db.Main.Exec("UPDATE users SET curfew_json = ? WHERE role = 'member'", curfew); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(400 * time.Millisecond)
		n, err := io.Copy(io.Discard, resp.Body)
		return n + 64<<10, err, ts, cookie, target
	}

	if n, err, _, _, _ := play(false); err != nil || n != size {
		t.Fatalf("viewer without a bedtime got %d of %d bytes, %v", n, size, err)
	}
	n, err, ts, cookie, target := play(true)
	if err == nil || n >= size {
		t.Fatalf("bedtime started but the whole film arrived: %d of %d bytes, %v", n, size, err)
	}
	req, _ := http.NewRequest(http.MethodGet, target, nil)
	req.Header.Set("Range", "bytes=1048576-")
	req.AddCookie(cookie)
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("resuming during bedtime = %d, want 403", resp.StatusCode)
	}
}

// What a child sends to a TV, plays on a paired device or downloads stops at bedtime as well.
func TestCastDeviceAndDownloadEndWhenBedtimeStarts(t *testing.T) {
	prev := playbackPolicyRecheck
	playbackPolicyRecheck = 50 * time.Millisecond
	t.Cleanup(func() { playbackPolicyRecheck = prev })

	for _, kind := range []string{"cast", "cast remux", "device", "device remux", "download"} {
		t.Run(kind, func(t *testing.T) {
			srv, ts, _ := newStreamStopServer(t)
			child, err := srv.auth.CreateHouseholdUser(t.Context(), auth.CreateUserInput{
				Username: "viewer", Password: "ViewerPass123!", Role: "member", CanDownload: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			session, err := srv.auth.CreateSession(t.Context(), child.ID)
			if err != nil {
				t.Fatal(err)
			}
			call := func(method, path, bearer string, body, out any) {
				t.Helper()
				raw, _ := json.Marshal(body)
				req, _ := http.NewRequest(method, ts.URL+path, bytes.NewReader(raw))
				req.Header.Set("Content-Type", "application/json")
				if bearer != "" {
					req.Header.Set("Authorization", "Bearer "+bearer)
				} else {
					req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: session})
				}
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				got, _ := io.ReadAll(resp.Body)
				if resp.StatusCode >= 300 || json.Unmarshal(got, out) != nil {
					t.Fatalf("%s %s = %d %s", method, path, resp.StatusCode, got)
				}
			}

			req, _ := http.NewRequest(http.MethodGet, ts.URL, nil)
			target := "/api/v1/player/download?path=Movies/Film/Film.mp4"
			req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: session})
			switch kind {
			case "cast", "cast remux":
				tok, err := srv.signCastToken(t.Context(), castTokenClaims{
					UserID: child.ID, Role: "member", Method: "session", SessionID: castSessionPrefix(session),
					Path: "Movies/Film/Film.mp4", Remux: kind == "cast remux", Exp: time.Now().Add(time.Hour).Unix(),
				})
				if err != nil {
					t.Fatal(err)
				}
				target = "/api/v1/player/cast/stream?ct=" + url.QueryEscape(tok)
				req.Header.Del("Cookie")
			case "device", "device remux":
				var qr struct {
					Payload string `json:"payload"`
				}
				call(http.MethodPost, "/api/v1/connect/qr", "", map[string]any{"server_url": ts.URL}, &qr)
				var paired struct {
					DeviceToken string `json:"device_token"`
				}
				call(http.MethodPost, "/api/v1/connect/v1/redeem", "", map[string]any{"code": qr.Payload, "device_name": "Phone", "platform": "ios", "app_version": "1.0"}, &paired)
				var cat struct {
					Items []struct {
						ItemID string `json:"item_id"`
					} `json:"items"`
				}
				call(http.MethodGet, "/api/v1/watch/v1/catalog", paired.DeviceToken, nil, &cat)
				if len(cat.Items) != 1 {
					t.Fatalf("catalog = %d items, want the one film", len(cat.Items))
				}
				route := "stream"
				if kind == "device remux" {
					route = "remux"
				}
				target = "/api/v1/watch/v1/" + route + "?item=" + url.QueryEscape(cat.Items[0].ItemID)
				req.Header.Del("Cookie")
				req.Header.Set("Authorization", "Bearer "+paired.DeviceToken)
			}
			req.URL, _ = url.Parse(ts.URL + target)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				got, _ := io.ReadAll(resp.Body)
				t.Fatalf("open = %d %s", resp.StatusCode, got)
			}
			if _, err := io.ReadFull(resp.Body, make([]byte, 64<<10)); err != nil {
				t.Fatalf("start: %v", err)
			}
			now := time.Now().UTC()
			curfew := fmt.Sprintf(`{"enabled":true,"start_hhmm":%q,"end_hhmm":%q,"tz":"UTC"}`,
				now.Add(-time.Hour).Format("15:04"), now.Add(2*time.Hour).Format("15:04"))
			if _, err := srv.db.Main.Exec("UPDATE users SET curfew_json = ? WHERE id = ?", curfew, child.ID); err != nil {
				t.Fatal(err)
			}
			time.Sleep(400 * time.Millisecond)
			// The stand-in for ffmpeg never stops writing, so the remuxes are read up to a limit.
			n, _ := io.Copy(io.Discard, io.LimitReader(resp.Body, stopTestFilmSize-64<<10))
			if n >= stopTestFilmSize-64<<10 {
				t.Fatal("bedtime started but the film kept coming")
			}
		})
	}
}
