package main

import (
	"errors"
	"syscall"
	"testing"
)

func TestOnlyMissingIPv6SupportCountsAsUnsupported(t *testing.T) {
	ln, err := listenTCPWithIPv4Fallback("127.0.0.1", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listenTCPWithIPv4Fallback loopback: %v", err)
	}
	_ = ln.Close()

	if !isIPv6UnsupportedErr(syscall.EAFNOSUPPORT) {
		t.Fatalf("expected EAFNOSUPPORT recognized")
	}
	if !isIPv6UnsupportedErr(syscall.EPROTONOSUPPORT) {
		t.Fatalf("expected EPROTONOSUPPORT recognized")
	}
	if isIPv6UnsupportedErr(errors.New("address already in use")) {
		t.Fatalf("address already in use must not be misclassified as IPv6 unsupported")
	}
}
