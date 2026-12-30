package api

import "testing"

func TestValidateDesktopPrefsPreservesFloatingWindowsAndClockIconsWidgets(t *testing.T) {
	in := map[string]any{
		"floating_windows": true,
		"zen_mode":         false,
		"widgets": map[string]any{
			"clock":  false,
			"icons":  false,
			"search": true,
		},
	}
	out, errMsg := validateDesktopPrefs(in)
	if errMsg != "" {
		t.Fatalf("unexpected validation error: %s", errMsg)
	}
	if fw, ok := out["floating_windows"].(bool); !ok || !fw {
		t.Fatalf("expected floating_windows=true preserved, got %#v", out["floating_windows"])
	}
	w, ok := out["widgets"].(map[string]bool)
	if !ok {
		t.Fatalf("expected widgets map[string]bool, got %#v", out["widgets"])
	}
	if v, exists := w["clock"]; !exists || v {
		t.Fatalf("expected widgets.clock=false preserved, got exists=%v val=%v", exists, v)
	}
	if v, exists := w["icons"]; !exists || v {
		t.Fatalf("expected widgets.icons=false preserved, got exists=%v val=%v", exists, v)
	}

	// Non-boolean floating_windows must be rejected.
	if _, msg := validateDesktopPrefs(map[string]any{"floating_windows": "yes"}); msg == "" {
		t.Fatal("expected non-boolean floating_windows to be rejected")
	}
}
