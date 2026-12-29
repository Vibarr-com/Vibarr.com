package indexers

import (
	"context"
	"net"
	"strings"
	"testing"
)

func TestTestFeedConnectionRefusedSaysWhatToCheck(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()

	s := NewService(nil, nil)
	res, err := s.TestFeed(context.Background(), "newznab", "http://"+addr+"/api", "k")
	if err != nil {
		t.Fatal(err)
	}
	if res.OK {
		t.Fatal("expected failure")
	}
	if strings.Contains(res.Detail, "dial tcp") || !strings.Contains(res.Detail, "port") {
		t.Fatalf("detail should be plain and name the port, got %q", res.Detail)
	}
}
