package webhooks

import (
	"strings"
	"testing"
)

func TestFailedBackupAndDamagedDatabaseAreAnnounced(t *testing.T) {
	cases := []struct {
		event, want string
		data        map[string]any
	}{
		{"system.backup_failed", "backup", map[string]any{"error": "open /srv/private/x.db: no space left", "auto": true}},
		{"system.db_integrity_failed", "vibarr.db", map[string]any{"database": "vibarr.db", "detail": "row 7 missing"}},
	}
	for _, tc := range cases {
		if !IsDispatchable(tc.event) {
			t.Errorf("%s reaches no notification channel", tc.event)
		}
		title, body, high := summarizeEvent(tc.event, tc.data)
		if !high || strings.Contains(title, "system.") || !strings.Contains(body, tc.want) {
			t.Errorf("%s: title=%q body=%q high=%v", tc.event, title, body, high)
		}
		if strings.Contains(body, "/srv/private") || strings.Contains(body, "row 7") {
			t.Errorf("%s: the message carries technical details: %q", tc.event, body)
		}
	}
}
