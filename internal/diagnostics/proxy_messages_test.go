package diagnostics

import (
	"strings"
	"testing"
)

func remoteExposureCheck(t *testing.T, in LaunchReadinessInput) LaunchReadinessCheck {
	t.Helper()
	for _, c := range EvaluateLaunchReadiness(in).Checks {
		if c.ID == "remote_exposure" {
			return c
		}
	}
	t.Fatal("remote_exposure check missing")
	return LaunchReadinessCheck{}
}

func TestReverseProxyNotTrustedIsExplainedInPlainWords(t *testing.T) {
	c := remoteExposureCheck(t, LaunchReadinessInput{UntrustedProxyDetected: true, HTTPSActive: true})
	if c.Status != LaunchCheckActionNeeded || c.Route != "system-general" {
		t.Fatalf("untrusted proxy = %+v, want action_needed + system-general", c)
	}
	text := c.Summary + " " + c.Recommendation
	for _, jargon := range []string{"CIDR", "peer address", "Forwarded proxy headers"} {
		if strings.Contains(text, jargon) {
			t.Errorf("message uses jargon %q: %s", jargon, text)
		}
	}
	for _, w := range []string{"reverse proxy", "Trusted Proxies", "address"} {
		if !strings.Contains(text, w) {
			t.Errorf("message lacks %q: %s", w, text)
		}
	}
}

func TestReverseProxyWithoutTrustedProxiesNamesTheRealCause(t *testing.T) {
	c := remoteExposureCheck(t, LaunchReadinessInput{BehindProxy: true})
	if c.Status != LaunchCheckWarn {
		t.Fatalf("proxy without trusted proxies = %+v, want warn", c)
	}
	if strings.Contains(c.Summary, "HTTPS is active") {
		t.Errorf("summary claims HTTPS is active when it is not: %s", c.Summary)
	}
	if !strings.Contains(c.Recommendation, "address of your reverse proxy") {
		t.Errorf("recommendation lacks the one thing to do: %s", c.Recommendation)
	}
}
