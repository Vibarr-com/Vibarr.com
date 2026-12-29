package nntp

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func startScriptedNNTP(t *testing.T, handler func(conn net.Conn, connNum int)) (string, int, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	var seq atomic.Int32
	go func() {
		for {
			c, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			n := int(seq.Add(1))
			go func(conn net.Conn, id int) {
				defer conn.Close()
				handler(conn, id)
			}(c, n)
		}
	}()
	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)
	return host, port, func() { _ = ln.Close() }
}

func TestCycle159NNTP502TooManyConnectionsNotAuthFailed(t *testing.T) {
	t.Run("greeting 502 too many connections", func(t *testing.T) {
		host, port, stop := startScriptedNNTP(t, func(conn net.Conn, _ int) {
			_, _ = conn.Write([]byte("502 Too many connections for this account\r\n"))
		})
		defer stop()

		_, _, err := Dial(context.Background(), ServerConfig{
			Host: host, Port: port, TLS: false, Username: "alice", Password: "SuperSecretPassword99", Timeout: 2 * time.Second,
		})
		if !errors.Is(err, ErrTooManyConns) {
			t.Fatalf("expected ErrTooManyConns, got %v", err)
		}
		if errors.Is(err, ErrAuthFailed) {
			t.Fatalf("502 too many connections must NOT wrap ErrAuthFailed: %v", err)
		}
		if strings.Contains(err.Error(), "SuperSecretPassword99") {
			t.Fatalf("error leaked password: %v", err)
		}
	})

	t.Run("AUTHINFO PASS 502 maximum connections reached", func(t *testing.T) {
		host, port, stop := startScriptedNNTP(t, func(conn net.Conn, _ int) {
			_, _ = conn.Write([]byte("200 News Ready\r\n"))
			r := bufio.NewReader(conn)
			line1, _ := r.ReadString('\n')
			if strings.HasPrefix(line1, "AUTHINFO USER") {
				_, _ = conn.Write([]byte("381 Password required\r\n"))
			}
			_, _ = r.ReadString('\n')
			_, _ = conn.Write([]byte("502 Maximum connections (30) reached for SecretPass123\r\n"))
		})
		defer stop()

		_, _, err := Dial(context.Background(), ServerConfig{
			Host: host, Port: port, TLS: false, Username: "alice", Password: "SecretPass123", Timeout: 2 * time.Second,
		})
		if !errors.Is(err, ErrTooManyConns) {
			t.Fatalf("expected ErrTooManyConns, got %v", err)
		}
		if errors.Is(err, ErrAuthFailed) {
			t.Fatalf("502 max connections after AUTHINFO must NOT wrap ErrAuthFailed: %v", err)
		}
		if strings.Contains(err.Error(), "SecretPass123") {
			t.Fatalf("error leaked password: %v", err)
		}
	})

	t.Run("AUTHINFO PASS 481 invalid credentials stays ErrAuthFailed", func(t *testing.T) {
		host, port, stop := startScriptedNNTP(t, func(conn net.Conn, _ int) {
			_, _ = conn.Write([]byte("200 News Ready\r\n"))
			r := bufio.NewReader(conn)
			_, _ = r.ReadString('\n')
			_, _ = conn.Write([]byte("381 Password required\r\n"))
			_, _ = r.ReadString('\n')
			_, _ = conn.Write([]byte("481 Invalid username or password\r\n"))
		})
		defer stop()

		_, _, err := Dial(context.Background(), ServerConfig{
			Host: host, Port: port, TLS: false, Username: "alice", Password: "wrong", Timeout: 2 * time.Second,
		})
		if !errors.Is(err, ErrAuthFailed) {
			t.Fatalf("expected ErrAuthFailed, got %v", err)
		}
		if errors.Is(err, ErrTooManyConns) {
			t.Fatalf("481 bad creds must NOT wrap ErrTooManyConns: %v", err)
		}
	})
}

func TestCycle159PoolRetriesTransient502ConnLimit(t *testing.T) {
	payload := []byte("hello world from recovered connection")
	art := buildYEncMultipart("test.bin", int64(len(payload)), 1, 1, 1, int64(len(payload)), payload)

	host, port, stop := startScriptedNNTP(t, func(conn net.Conn, connNum int) {
		if connNum == 1 {
			_, _ = conn.Write([]byte("502 Too many connections\r\n"))
			return
		}
		_, _ = conn.Write([]byte("200 News Ready\r\n"))
		r := bufio.NewReader(conn)
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimSpace(line)
			switch {
			case strings.HasPrefix(line, "AUTHINFO USER "):
				_, _ = conn.Write([]byte("381 pass\r\n"))
			case strings.HasPrefix(line, "AUTHINFO PASS "):
				_, _ = conn.Write([]byte("281 ok\r\n"))
			case strings.HasPrefix(line, "BODY "):
				_, _ = conn.Write([]byte("222 0 <seg@test> body\r\n"))
				_, _ = conn.Write(art)
				_, _ = conn.Write([]byte(".\r\n"))
			case line == "QUIT":
				_, _ = conn.Write([]byte("205 bye\r\n"))
				return
			default:
				_, _ = fmt.Fprintf(conn, "500 unknown %s\r\n", line)
			}
		}
	})
	defer stop()

	pool := NewPool(ServerConfig{
		Host: host, Port: port, TLS: false, Username: "u", Password: "p", MaxConns: 2, Timeout: 2 * time.Second,
	})
	pool.retryDelay = 5 * time.Millisecond
	defer pool.Close()

	body, err := pool.FetchBody(context.Background(), "seg@test")
	if err != nil {
		t.Fatalf("expected transient 502 retry to succeed, got %v", err)
	}
	part, err := DecodeYEnc(body)
	if err != nil {
		t.Fatalf("DecodeYEnc: %v", err)
	}
	if string(part.Data) != string(payload) {
		t.Fatalf("got payload %q, want %q", string(part.Data), string(payload))
	}
}
