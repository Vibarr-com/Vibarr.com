package hunt

import (
	"errors"
	"testing"

	"github.com/vibarr/vibarr/internal/downloads"
)

func TestIsBadReleasePushErrorMatchesFetchFailuresAndSkipsQuotaAuth(t *testing.T) {
	wrap := func(msg string) error {
		return &downloads.PushError{
			Protocol: "usenet",
			Attempts: []downloads.PushAttempt{{ClientName: "Provider", Detail: msg}},
		}
	}

	shouldFallback := []string{
		"release payload rejected by security/content policy: release removed from indexer (HTTP 410)",
		"release payload rejected by security/content policy: release no longer exists on indexer (HTTP 404)",
		"release payload rejected by security/content policy: indexer returned HTML page instead of .nzb",
		"release payload rejected by security/content policy: indexer returned HTML page instead of .torrent",
		"release payload rejected by security/content policy: downloaded file is not a valid .nzb XML document",
		"release payload rejected by security/content policy: downloaded file is not a valid bencoded .torrent",
		"release payload rejected by security/content policy: empty release payload",
		"release payload rejected by security/content policy: indexer returned error 300: No such item",
	}
	for _, msg := range shouldFallback {
		if !isBadReleasePushError(wrap(msg)) {
			t.Fatalf("expected fallback trigger for %q", msg)
		}
	}

	mustNotFallback := []string{
		"release payload rejected by security/content policy: indexer rate limited release download (HTTP 429)",
		"release payload rejected by security/content policy: indexer rejected release download (HTTP 401 — check API key or download quota)",
		"release payload rejected by security/content policy: indexer rejected release download (HTTP 403 — check API key or download quota)",
		"release payload rejected by security/content policy: indexer returned error 501: Download limit Reached",
		"dial tcp 127.0.0.1:8080: connect: connection refused",
	}
	for _, msg := range mustNotFallback {
		if isBadReleasePushError(wrap(msg)) {
			t.Fatalf("must NOT fallback on quota/auth/client error %q", msg)
		}
	}

	if isBadReleasePushError(errors.New("plain non-PushError HTTP 410")) {
		t.Fatal("non-PushError should not trigger fallback")
	}
}
