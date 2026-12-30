package indexers

import (
	"errors"
	"net/url"
	"testing"
)

func TestIsTransientConnResetIgnoresEOFInURL(t *testing.T) {
	err := &url.Error{
		Op:  "Get",
		URL: "https://indexer.example/api?q=geoffrey&apikey=eof123",
		Err: errors.New("dial tcp: connection refused"),
	}
	if isTransientConnReset(err) {
		t.Fatalf("expected hard connection refused with 'eof' in URL not to be treated as transient reset")
	}

	resetErr := &url.Error{
		Op:  "Get",
		URL: "https://indexer.example/api?q=matrix",
		Err: errors.New("read tcp: connection reset by peer"),
	}
	if !isTransientConnReset(resetErr) {
		t.Fatalf("expected connection reset by peer to be treated as transient reset")
	}
}
