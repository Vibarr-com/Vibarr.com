package ondemand

import (
	"bufio"
	"context"
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/nntp"
)

// fixedReplyNNTP answers every STAT and BODY with one status line.
func fixedReplyNNTP(t *testing.T, reply string) nntp.ServerConfig {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(nc net.Conn) {
				defer nc.Close()
				rw := bufio.NewReadWriter(bufio.NewReader(nc), bufio.NewWriter(nc))
				_, _ = rw.WriteString("200 ready\r\n")
				_ = rw.Flush()
				for {
					line, err := rw.ReadString('\n')
					if err != nil {
						return
					}
					up := strings.ToUpper(strings.TrimSpace(line))
					switch {
					case strings.HasPrefix(up, "STAT"), strings.HasPrefix(up, "BODY"):
						_, _ = rw.WriteString(reply + "\r\n")
					case strings.HasPrefix(up, "QUIT"):
						_, _ = rw.WriteString("205 bye\r\n")
						_ = rw.Flush()
						return
					default:
						_, _ = rw.WriteString("200 ok\r\n")
					}
					_ = rw.Flush()
				}
			}(c)
		}
	}()
	addr := ln.Addr().(*net.TCPAddr)
	return nntp.ServerConfig{Host: "127.0.0.1", Port: addr.Port, MaxConns: 2}
}

const oneSegmentNZB = `<?xml version="1.0" encoding="UTF-8"?>
<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb">
  <file poster="a" date="1" subject="movie.mkv (1/1)">
    <segments>
      <segment bytes="100" number="1">seg1@example</segment>
    </segments>
  </file>
</nzb>`

func TestPoolChainKeepsServerErrorWhenOnlyBackupSaysNotFound(t *testing.T) {
	busy := fixedReplyNNTP(t, "503 temporary failure, try again later")
	gone := fixedReplyNNTP(t, "430 no such article")

	for _, tc := range []struct {
		name  string
		order []nntp.ServerConfig
	}{
		{"failing server first", []nntp.ServerConfig{busy, gone}},
		{"failing server last", []nntp.ServerConfig{gone, busy}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := NewPoolChainFetcher([]*nntp.Pool{nntp.NewPool(tc.order[0]), nntp.NewPool(tc.order[1])}, 2)
			defer f.Close()

			ok, err := f.Stat(context.Background(), "seg1@example")
			if ok || err == nil {
				t.Fatalf("Stat = %v, %v; want an error", ok, err)
			}
			if errors.Is(err, nntp.ErrArticleNotFound) {
				t.Errorf("Stat reports the article as missing although one server never said so: %v", err)
			}
			_, err = f.FetchBody(context.Background(), "seg1@example")
			if err == nil {
				t.Fatal("FetchBody returned no error")
			}
			if errors.Is(err, nntp.ErrArticleNotFound) {
				t.Errorf("FetchBody reports the article as missing although one server never said so: %v", err)
			}
			rep := ProbeNZBHealth(context.Background(), []byte(oneSegmentNZB), f)
			if rep.Status == "dead" || rep.MissingSegments != 0 {
				t.Errorf("health = %s with %d missing; a server error must not mark the release dead", rep.Status, rep.MissingSegments)
			}
		})
	}
}

func TestPoolChainReportsNotFoundWhenEveryServerSaysSo(t *testing.T) {
	a := fixedReplyNNTP(t, "430 no such article")
	b := fixedReplyNNTP(t, "430 no such article")
	f := NewPoolChainFetcher([]*nntp.Pool{nntp.NewPool(a), nntp.NewPool(b)}, 2)
	defer f.Close()

	if ok, err := f.Stat(context.Background(), "seg1@example"); ok || !errors.Is(err, nntp.ErrArticleNotFound) {
		t.Errorf("Stat = %v, %v; want not found", ok, err)
	}
	if _, err := f.FetchBody(context.Background(), "seg1@example"); !errors.Is(err, nntp.ErrArticleNotFound) {
		t.Errorf("FetchBody err = %v; want not found", err)
	}
	if rep := ProbeNZBHealth(context.Background(), []byte(oneSegmentNZB), f); rep.Status != "dead" {
		t.Errorf("health = %s; want dead when every server lacks the article", rep.Status)
	}
}
