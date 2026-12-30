package worker

import "testing"

func TestQuietHoursSameDayOvernightAndDisabled(t *testing.T) {
	// Same-day evening window: 18:00–23:00
	if !inQuietHours(18, 18, 23) || !inQuietHours(22, 18, 23) {
		t.Fatal("18 and 22 must be inside 18..23")
	}
	if inQuietHours(17, 18, 23) || inQuietHours(23, 18, 23) || inQuietHours(3, 18, 23) {
		t.Fatal("17, 23, and 3 must be outside 18..23")
	}

	// Overnight wrap-around window: 22:00–06:00
	if !inQuietHours(22, 22, 6) || !inQuietHours(0, 22, 6) || !inQuietHours(5, 22, 6) {
		t.Fatal("22, 0, and 5 must be inside 22..6")
	}
	if inQuietHours(6, 22, 6) || inQuietHours(12, 22, 6) || inQuietHours(21, 22, 6) {
		t.Fatal("6, 12, and 21 must be outside 22..6")
	}

	// parseQuietHours validation
	if _, _, ok := parseQuietHours(nil); ok {
		t.Fatal("nil payload must disable quiet hours")
	}
	if _, _, ok := parseQuietHours(map[string]any{"quiet_start_hour": -1, "quiet_end_hour": -1}); ok {
		t.Fatal("-1/-1 must disable quiet hours")
	}
	if _, _, ok := parseQuietHours(map[string]any{"quiet_start_hour": 18, "quiet_end_hour": 18}); ok {
		t.Fatal("equal start/end must disable quiet hours")
	}
	s, e, ok := parseQuietHours(map[string]any{"quiet_start_hour": float64(18), "quiet_end_hour": float64(23)})
	if !ok || s != 18 || e != 23 {
		t.Fatalf("expected 18..23 parsed from JSON floats, got %d..%d ok=%v", s, e, ok)
	}
}
