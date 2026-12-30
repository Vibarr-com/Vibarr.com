package api_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestTimezoneChangeRecomputesDailyScheduleNextRun(t *testing.T) {
	_, ts := newTestServer(t)
	client := ts.Client()

	resp, err := client.Post(ts.URL+"/api/v1/auth/setup", "application/json", strings.NewReader(`{"setup_token":"api-tests-setup-token","username":"tzowner","password":"OwnerPassword1!"}`))
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("setup failed: %v", err)
	}
	ownerCookie := resp.Cookies()[0]
	resp.Body.Close()

	do := func(method, path, body string) (int, []byte) {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(ownerCookie)
		r, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return r.StatusCode, b
	}

	// Start in UTC and configure a daily schedule at 04:15.
	if st, b := do("PATCH", "/api/v1/settings", `{"timezone":"UTC"}`); st != http.StatusOK {
		t.Fatalf("set UTC: %d %s", st, b)
	}
	st, b := do("GET", "/api/v1/system/schedules", "")
	if st != http.StatusOK {
		t.Fatalf("list schedules: %d %s", st, b)
	}
	var scheds []struct {
		ID        int64  `json:"id"`
		Task      string `json:"task"`
		Preset    string `json:"preset"`
		AtHour    int    `json:"at_hour"`
		AtMinute  int    `json:"at_minute"`
		NextRunAt string `json:"next_run_at"`
	}
	if err := json.Unmarshal(b, &scheds); err != nil || len(scheds) == 0 {
		t.Fatalf("decode schedules: %v (%s)", err, b)
	}
	targetID := scheds[0].ID
	if st, b := do("PATCH", fmt.Sprintf("/api/v1/system/schedules/%d", targetID), `{"preset":"daily","at_hour":4,"at_minute":15,"enabled":true}`); st != http.StatusOK {
		t.Fatalf("update schedule: %d %s", st, b)
	}

	// Switch Settings timezone to Asia/Tokyo (UTC+9, fixed offset year-round).
	if st, b := do("PATCH", "/api/v1/settings", `{"timezone":"Asia/Tokyo"}`); st != http.StatusOK {
		t.Fatalf("set Asia/Tokyo: %d %s", st, b)
	}

	st, b = do("GET", "/api/v1/system/schedules", "")
	if st != http.StatusOK {
		t.Fatalf("list schedules after tz change: %d %s", st, b)
	}
	scheds = nil
	if err := json.Unmarshal(b, &scheds); err != nil {
		t.Fatalf("decode schedules: %v", err)
	}
	var nextStr string
	for _, sc := range scheds {
		if sc.ID == targetID {
			nextStr = sc.NextRunAt
			break
		}
	}
	parsed, err := time.Parse(time.RFC3339, nextStr)
	if err != nil {
		t.Fatalf("parse next_run_at %q: %v", nextStr, err)
	}
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	inTokyo := parsed.In(tokyo)
	if inTokyo.Hour() != 4 || inTokyo.Minute() != 15 {
		t.Fatalf("next_run_at in Asia/Tokyo = %s (hour=%d min=%d), want 04:15", inTokyo.Format(time.RFC3339), inTokyo.Hour(), inTokyo.Minute())
	}
}
