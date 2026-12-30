package creators

import "testing"

func TestValidateChannelURLAcceptsHandlesInAnyScript(t *testing.T) {
	const encoded = "https://www.youtube.com/@%E6%97%A5%E6%9C%AC/videos"
	for _, raw := range []string{"@日本", "https://www.youtube.com/@日本", encoded} {
		got, key, err := ValidateChannelURL(raw)
		if err != nil || got != encoded || key != "@日本" {
			t.Errorf("ValidateChannelURL(%q) = (%q, %q, %v)", raw, got, key, err)
		}
	}
	for _, raw := range []string{"@Привет_мир", "@한국어", "@हिन्दी", "@cafè·bar"} {
		if _, _, err := ValidateChannelURL(raw); err != nil {
			t.Errorf("ValidateChannelURL(%q): %v", raw, err)
		}
	}
	for _, raw := range []string{"@", "@a\u202eb", "@日本%2F..%2Fx", "@日本\u3000x", "@日本%0A--exec"} {
		if got, _, err := ValidateChannelURL(raw); err == nil {
			t.Errorf("ValidateChannelURL(%q) = %q, want an error", raw, got)
		}
	}
}
