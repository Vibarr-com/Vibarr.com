package main

import (
	"net"
	"testing"
)

func TestPortHeldByAnIPv4OnlyProgramIsReported(t *testing.T) {
	held, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Skip("no IPv4 here")
	}
	defer held.Close()
	_, port, _ := net.SplitHostPort(held.Addr().String())

	for _, host := range []string{"0.0.0.0", ""} {
		ln, err := listenTCPWithIPv4Fallback(host, net.JoinHostPort(host, port))
		if err == nil {
			_ = ln.Close()
			t.Fatalf("host %q: listening on port %s although another program holds it", host, port)
		}
		if !isAddrInUse(err) {
			t.Fatalf("host %q: err = %v, want address in use", host, err)
		}
	}
}

func TestFreePortStillOpensOnEveryAddress(t *testing.T) {
	probe, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(probe.Addr().String())
	_ = probe.Close()
	ln, err := listenTCPWithIPv4Fallback("0.0.0.0", "0.0.0.0:"+port)
	if err != nil {
		t.Fatalf("free port %s: %v", port, err)
	}
	_ = ln.Close()
}
