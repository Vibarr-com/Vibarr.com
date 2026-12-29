package hunt

import (
	"fmt"
	"testing"

	"github.com/vibarr/vibarr/internal/downloads"
)

func TestBadReleasePushErrorsDoNotParkBatch(t *testing.T) {
	badDetails := []string{
		"torrent add answered: Fails.",
		"Inconsistent hybrid torrent, file padding mismatch",
		"the downloader rejected the torrent: corrupt torrent data",
		"malformed bencode header",
		"invalid magnet URI",
		"Vibarr Built-In Usenet rejected NZB: XML syntax error on line 1",
		`Vibarr Built-In Usenet blocked dangerous file "setup.exe" inside NZB`,
	}
	for _, detail := range badDetails {
		err := fmt.Errorf("%w: %w", downloads.ErrClientPushFailed, &downloads.PushError{
			Attempts: []downloads.PushAttempt{{ClientName: "Torrent", Detail: detail}},
		})
		if !isBadReleasePushError(err) {
			t.Errorf("expected isBadReleasePushError(%q) = true so batch continues to fallback", detail)
		}
	}

	// Genuine client outage (connection refused / timeout) must NOT be treated as a bad release.
	outage := fmt.Errorf("%w: %w", downloads.ErrClientPushFailed, &downloads.PushError{
		Attempts: []downloads.PushAttempt{{ClientName: "Torrent", Detail: "dial tcp 127.0.0.1:8080: connection refused"}},
	})
	if isBadReleasePushError(outage) {
		t.Fatalf("expected connection refused outage to NOT be classified as a bad release")
	}
}
