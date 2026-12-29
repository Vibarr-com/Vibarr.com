package auth

import "testing"

func TestCurfewThatWouldNeverApplyIsRejected(t *testing.T) {
	bad := map[string]string{
		"start without end":         `{"enabled":true,"start_hhmm":"21:00"}`,
		"end without start":         `{"enabled":true,"end_hhmm":"07:00","daily_limit_min":60}`,
		"on with nothing to limit":  `{"enabled":true}`,
		"same start and end only":   `{"enabled":true,"start_hhmm":"21:00","end_hhmm":"21:00"}`,
		"times under unknown names": `{"enabled":true,"bedtime_start":"21:00","wake_time":"07:00"}`,
		"genres not a list":         `{"enabled":true,"daily_limit_min":60,"blocked_genres":"Horror"}`,
	}
	for name, raw := range bad {
		if _, err := ValidateCurfewJSON(raw); err == nil {
			t.Errorf("%s: %s was saved although it would never limit playback as written", name, raw)
		}
	}
	good := []string{
		``,
		`{}`,
		`{"enabled":false,"start_hhmm":"21:00"}`,
		`{"enabled":true,"start_hhmm":"21:00","end_hhmm":"07:00","daily_limit_min":0,"tz":"Europe/Berlin"}`,
		`{"enabled":true,"daily_limit_min":90}`,
		`{"enabled":true,"start_hhmm":"21:00","end_hhmm":"21:00","daily_limit_min":90}`,
		`{"enabled":true,"daily_limit_min":60,"blocked_genres":["Horror"]}`,
	}
	for _, raw := range good {
		if _, err := ValidateCurfewJSON(raw); err != nil {
			t.Errorf("%s was rejected: %v", raw, err)
		}
	}
}
