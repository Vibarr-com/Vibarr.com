package importlists

import (
	"errors"
	"testing"
)

func TestWebPageIsNotAcceptedAsAnEmptyFeed(t *testing.T) {
	for _, doc := range []string{
		"<!DOCTYPE html><html><head><title>Sign in</title></head><body><p>Please log in</p></body></html>",
		"<HTML lang=\"en\"><body>This watchlist is private</body></HTML>",
	} {
		if _, err := ParseFeed([]byte(doc), "rss"); !errors.Is(err, ErrFeedMalformed) {
			t.Fatalf("ParseFeed(%q) err = %v, want ErrFeedMalformed", doc, err)
		}
	}
	if _, err := ParseFeed([]byte(`<rss version="2.0"><channel><title>Empty</title></channel></rss>`), "rss"); err != nil {
		t.Fatalf("empty but valid feed rejected: %v", err)
	}
}
