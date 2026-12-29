package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func TestDashboardUpcomingStartsOnTheCalendarDay(t *testing.T) {
	f := newCloudflareFixture(t)
	// Evening of June 10 on the server's own clock, already June 11 in UTC.
	west := time.FixedZone("west", -7*60*60)
	f.s.calendar.SetClock(func() time.Time { return time.Date(2026, 6, 10, 20, 30, 0, 0, west) })

	var cal struct {
		Today string `json:"today"`
	}
	rec := f.do(http.MethodGet, "/api/v1/calendar", "", cfLoopback, f.owner, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("calendar: %d %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &cal); err != nil {
		t.Fatal(err)
	}

	var sum struct {
		Upcoming struct {
			Start string `json:"start"`
			End   string `json:"end"`
		} `json:"upcoming"`
	}
	rec = f.do(http.MethodGet, "/api/v1/dashboard/summary", "", cfLoopback, f.owner, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("dashboard: %d %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &sum); err != nil {
		t.Fatal(err)
	}
	if cal.Today != "2026-06-11" || sum.Upcoming.Start != cal.Today || sum.Upcoming.End != "2026-06-17" {
		t.Fatalf("upcoming runs %s to %s, calendar today is %s; want 2026-06-11 to 2026-06-17", sum.Upcoming.Start, sum.Upcoming.End, cal.Today)
	}
}
