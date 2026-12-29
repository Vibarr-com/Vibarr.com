package nntp

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"
)

func encodeYEncPayload(data []byte) []byte {
	var buf bytes.Buffer
	col := 0
	for _, b := range data {
		enc := (b + 42) & 0xFF
		if enc == 0x00 || enc == '\r' || enc == '\n' || enc == '=' || (col == 0 && enc == '.') {
			buf.WriteByte('=')
			buf.WriteByte((enc + 64) & 0xFF)
			col += 2
		} else {
			buf.WriteByte(enc)
			col++
		}
		if col >= 128 {
			buf.WriteString("\r\n")
			col = 0
		}
	}
	if col > 0 {
		buf.WriteString("\r\n")
	}
	return buf.Bytes()
}

func buildYEncMultipart(name string, fileSize int64, part, total int, begin, end int64, data []byte) []byte {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "=ybegin part=%d total=%d line=128 size=%d name=%s\r\n", part, total, fileSize, name)
	fmt.Fprintf(&buf, "=ypart begin=%d end=%d\r\n", begin, end)
	buf.Write(encodeYEncPayload(data))
	fmt.Fprintf(&buf, "=yend size=%d part=%d pcrc32=%08x\r\n", len(data), part, crc32.ChecksumIEEE(data))
	return buf.Bytes()
}

func TestParseNZBAndSanitizeFilenames(t *testing.T) {
	xmlData := `<?xml version="1.0" encoding="UTF-8"?>
<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb">
  <file poster="uploader@example.com" date="1700000000" subject='Sample Release "../../evil/movie.mkv" yEnc (1/2)'>
    <groups><group>alt.binaries.test</group></groups>
    <segments>
      <segment bytes="10" number="2">seg2@example.test</segment>
      <segment bytes="12" number="1">&lt;seg1@example.test&gt;</segment>
    </segments>
  </file>
</nzb>`
	parsed, err := ParseNZB([]byte(xmlData))
	if err != nil {
		t.Fatalf("ParseNZB failed: %v", err)
	}
	if len(parsed.Files) != 1 {
		t.Fatalf("got %d files, want 1", len(parsed.Files))
	}
	f := parsed.Files[0]
	if f.Filename != "movie.mkv" {
		t.Fatalf("filename = %q, want sanitized movie.mkv", f.Filename)
	}
	if parsed.TotalBytes != 22 || parsed.TotalSegments != 2 {
		t.Fatalf("totals = (%d bytes, %d segs), want (22, 2)", parsed.TotalBytes, parsed.TotalSegments)
	}
	if f.Segments[0].Number != 1 || f.Segments[0].MessageID != "seg1@example.test" {
		t.Fatalf("segments not sorted/cleaned: %+v", f.Segments)
	}
}

func TestParseNZBPasswordMetadataAndTitleNotation(t *testing.T) {
	xmlData := `<?xml version="1.0" encoding="UTF-8"?>
<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb">
  <head><meta type="password">MySecretPass42</meta></head>
  <file poster="u@e.test" date="1700000000" subject='"archive.rar" yEnc (1/1)'>
    <segments><segment bytes="10" number="1">s1@e.test</segment></segments>
  </file>
</nzb>`
	parsed, err := ParseNZB([]byte(xmlData))
	if err != nil {
		t.Fatalf("ParseNZB failed: %v", err)
	}
	if parsed.Password != "MySecretPass42" {
		t.Fatalf("Password = %q, want MySecretPass42", parsed.Password)
	}
	clean, pw := ExtractTitlePassword("Movie.2026.1080p{{InlinePass99}}")
	if clean != "Movie.2026.1080p" || pw != "InlinePass99" {
		t.Fatalf("ExtractTitlePassword = (%q, %q), want (Movie.2026.1080p, InlinePass99)", clean, pw)
	}
}

func TestDecodeYEncAndForeignArticleGuard(t *testing.T) {
	// Include tricky bytes: 0x00, '=', '\r', '\n', '.' at line start, high bytes.
	payload := []byte{0x00, '=', '\r', '\n', '.', 'H', 'e', 'l', 'l', 'o', 0xFF, 0xD6, 0x04}
	raw := buildYEncMultipart("Test Movie 2026.mkv", int64(len(payload)*2), 1, 2, 1, int64(len(payload)), payload)

	part, err := DecodeYEnc(raw)
	if err != nil {
		t.Fatalf("DecodeYEnc failed: %v", err)
	}
	if !bytes.Equal(part.Data, payload) {
		t.Fatalf("decoded mismatch: got %x want %x", part.Data, payload)
	}
	if part.Name != "Test Movie 2026.mkv" {
		t.Fatalf("part.Name = %q, want Test Movie 2026.mkv", part.Name)
	}
	if err := ValidateYEncSegment(part, 1, "Test Movie 2026.mkv", int64(len(payload)*2)); err != nil {
		t.Fatalf("ValidateYEncSegment unexpected error: %v", err)
	}

	// Foreign article with valid CRC32 but wrong filename/part must be rejected.
	if err := ValidateYEncSegment(part, 2, "Test Movie 2026.mkv", int64(len(payload)*2)); !errors.Is(err, ErrArticleMismatch) {
		t.Fatalf("expected ErrArticleMismatch for wrong part, got %v", err)
	}
	if err := ValidateYEncSegment(part, 1, "Different.File.mkv", 0); !errors.Is(err, ErrArticleMismatch) {
		t.Fatalf("expected ErrArticleMismatch for wrong filename, got %v", err)
	}
	// A post that names every article differently: part number and file size still confirm it.
	if err := ValidateYEncSegment(part, 1, "0f3a9c5e7b1d", int64(len(payload)*2)); err != nil {
		t.Fatalf("an article with its own name but the right part and file size was refused: %v", err)
	}

	// Corrupted CRC32 must fail with ErrCRCMismatch.
	corrupt := bytes.Replace(raw, []byte("pcrc32="), []byte("pcrc32=deadbeef "), 1)
	if _, err := DecodeYEnc(corrupt); err == nil {
		t.Fatalf("expected error on corrupted pcrc32")
	}
}

func TestServerURLParseAndNormalize(t *testing.T) {
	cfg, err := ParseServerURL("news.easynews.com")
	if err != nil {
		t.Fatalf("ParseServerURL bare host failed: %v", err)
	}
	if !cfg.TLS || cfg.Port != 563 || cfg.MaxConns != DefaultMaxConns {
		t.Fatalf("unexpected bare host defaults: %+v", cfg)
	}
	norm, err := NormalizeServerURL("nntps://news.easynews.com:443?conns=95")
	if err != nil {
		t.Fatalf("NormalizeServerURL failed: %v", err)
	}
	if norm != "nntps://news.easynews.com:443?conns=95" {
		t.Fatalf("normalized = %q, want conns=95", norm)
	}
	clamped, err := NormalizeServerURL("nntps://news.easynews.com:443?conns=250")
	if err != nil {
		t.Fatalf("NormalizeServerURL clamp failed: %v", err)
	}
	if clamped != "nntps://news.easynews.com:443?conns=100" {
		t.Fatalf("clamped = %q, want conns=100", clamped)
	}
	if _, err := ParseServerURL("http://news.easynews.com"); err == nil {
		t.Fatalf("expected http:// scheme to be rejected for NNTP")
	}
}

func startMockNNTPServer(t *testing.T, wantUser, wantPass string, articles map[string][]byte) (string, int, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	done := make(chan struct{})
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				select {
				case <-done:
					return
				default:
					return
				}
			}
			go func(nc net.Conn) {
				defer nc.Close()
				rw := bufio.NewReadWriter(bufio.NewReader(nc), bufio.NewWriter(nc))
				_, _ = rw.WriteString("200 Mock Vibarr NNTP Ready\r\n")
				_ = rw.Flush()
				authed := wantUser == ""
				var gotUser string
				for {
					line, err := rw.ReadString('\n')
					if err != nil {
						return
					}
					cmd := strings.TrimSpace(line)
					upper := strings.ToUpper(cmd)
					switch {
					case strings.HasPrefix(upper, "AUTHINFO USER "):
						gotUser = strings.TrimSpace(cmd[len("AUTHINFO USER "):])
						_, _ = rw.WriteString("381 Password required\r\n")
					case strings.HasPrefix(upper, "AUTHINFO PASS "):
						gotPass := strings.TrimSpace(cmd[len("AUTHINFO PASS "):])
						if gotUser == wantUser && gotPass == wantPass {
							authed = true
							_, _ = rw.WriteString("281 Authentication accepted\r\n")
						} else {
							_, _ = rw.WriteString("481 Authentication rejected\r\n")
						}
					case strings.HasPrefix(upper, "BODY "):
						if !authed {
							_, _ = rw.WriteString("480 Authentication required\r\n")
							break
						}
						mid := cleanMessageID(strings.TrimSpace(cmd[len("BODY "):]))
						body, ok := articles[mid]
						if !ok {
							_, _ = rw.WriteString("430 No such article\r\n")
							break
						}
						_, _ = rw.WriteString("222 0 <" + mid + "> body follows\r\n")
						// Dot-stuff lines starting with '.'
						for _, bl := range bytes.Split(bytes.TrimSuffix(body, []byte("\r\n")), []byte("\r\n")) {
							if bytes.HasPrefix(bl, []byte(".")) {
								_, _ = rw.WriteString(".")
							}
							_, _ = rw.Write(bl)
							_, _ = rw.WriteString("\r\n")
						}
						_, _ = rw.WriteString(".\r\n")
					case upper == "QUIT":
						_, _ = rw.WriteString("205 Bye\r\n")
						_ = rw.Flush()
						return
					default:
						_, _ = rw.WriteString("500 Unknown command\r\n")
					}
					_ = rw.Flush()
				}
			}(conn)
		}
	}()
	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)
	return host, port, func() {
		close(done)
		_ = ln.Close()
	}
}

func TestMockNNTPAuthPoolAndDotUnstuffing(t *testing.T) {
	payload := []byte(".leading-dot-line\r\nnormal-line-with-payload-1234567890")
	art := buildYEncMultipart("sample.mkv", int64(len(payload)), 1, 1, 1, int64(len(payload)), payload)
	host, port, stop := startMockNNTPServer(t, "alice", "s3cr3t", map[string][]byte{
		"part1@mock.test": art,
	})
	defer stop()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Wrong password must fail cleanly without leaking the password in the error text.
	badCfg := ServerConfig{Host: host, Port: port, TLS: false, Username: "alice", Password: "wrong-password-xyz", MaxConns: 2}
	if _, _, err := TestConnection(ctx, badCfg); !errors.Is(err, ErrAuthFailed) {
		t.Fatalf("expected ErrAuthFailed, got %v", err)
	} else if strings.Contains(err.Error(), "wrong-password-xyz") {
		t.Fatalf("password leaked in error: %v", err)
	}

	goodCfg := ServerConfig{Host: host, Port: port, TLS: false, Username: "alice", Password: "s3cr3t", MaxConns: 4}
	greeting, _, err := TestConnection(ctx, goodCfg)
	if err != nil {
		t.Fatalf("TestConnection failed: %v", err)
	}
	if !strings.Contains(greeting, "Mock Vibarr NNTP") {
		t.Fatalf("unexpected greeting: %q", greeting)
	}

	pool := NewPool(goodCfg)
	defer pool.Close()

	body, err := pool.FetchBody(ctx, "part1@mock.test")
	if err != nil {
		t.Fatalf("FetchBody failed: %v", err)
	}
	decoded, err := DecodeYEnc(body)
	if err != nil {
		t.Fatalf("DecodeYEnc failed: %v", err)
	}
	if !bytes.Equal(decoded.Data, payload) {
		t.Fatalf("round-trip mismatch: got %q want %q", decoded.Data, payload)
	}
	if _, err := pool.FetchBody(ctx, "missing@mock.test"); !errors.Is(err, ErrArticleNotFound) {
		t.Fatalf("expected ErrArticleNotFound, got %v", err)
	}
}
