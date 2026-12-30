package main

import (
	"errors"
	"net"
	"strings"
	"syscall"
	"testing"
)

func TestListenErrorsSayWhatToDo(t *testing.T) {
	_, err := net.Listen("tcp", "192.0.2.1:0")
	if err == nil {
		t.Skip("this computer answers for the documentation address")
	}
	msg := listenErrorMessage("192.0.2.1", 9705, "http://192.0.2.1:9705/", err)
	if !strings.Contains(msg, "192.0.2.1") || !strings.Contains(msg, "VIBARR_HOST") {
		t.Fatalf("address this computer does not have: %q", msg)
	}

	denied := &net.OpError{Op: "listen", Net: "tcp", Err: syscall.EACCES}
	msg = listenErrorMessage("0.0.0.0", 80, "http://localhost:80/", denied)
	if !strings.Contains(msg, "port 80") || !strings.Contains(msg, "--port 9705") {
		t.Fatalf("port this account may not use: %q", msg)
	}

	unknown := &net.OpError{Op: "listen", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: "nas.invalid", IsNotFound: true}}
	msg = listenErrorMessage("nas.invalid", 9705, "http://nas.invalid:9705/", unknown)
	if !strings.Contains(msg, "nas.invalid") || !strings.Contains(msg, "VIBARR_HOST") {
		t.Fatalf("host name nobody knows: %q", msg)
	}

	msg = listenErrorMessage("0.0.0.0", 9705, "http://localhost:9705/", syscall.EADDRINUSE)
	if msg != portInUseMessage(9705, "http://localhost:9705/") {
		t.Fatalf("port in use: %q", msg)
	}

	other := errors.New("something else")
	if msg = listenErrorMessage("0.0.0.0", 9705, "http://localhost:9705/", other); !strings.Contains(msg, "something else") {
		t.Fatalf("other errors keep their text: %q", msg)
	}
}
