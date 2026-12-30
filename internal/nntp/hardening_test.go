package nntp

import (
	"bufio"
	"context"
	"net"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestReadStatusRejectsOversizedLine(t *testing.T) {
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()

	go func() {
		// Stream more than maxLineLengthHint bytes without a newline.
		payload := strings.Repeat("A", maxLineLengthHint+2048) + "\r\n"
		_, _ = c2.Write([]byte(payload))
	}()

	conn := &Conn{
		raw:     c1,
		br:      bufio.NewReaderSize(c1, 1024),
		bw:      bufio.NewWriterSize(c1, 1024),
		timeout: 2 * time.Second,
	}
	_, _, err := conn.readStatus(context.Background())
	if err == nil || !strings.Contains(err.Error(), "exceeds maximum length") {
		t.Fatalf("expected oversized NNTP status line error, got %v", err)
	}
}

func TestSanitizeBannerStripsControlsAndPreservesUTF8(t *testing.T) {
	raw := "502 \x1b[31msecretPW\r\n" + strings.Repeat("日本語", 80)
	got := sanitizeBanner(raw, "secretPW")
	if strings.Contains(got, "secretPW") {
		t.Fatalf("secret leaked in banner: %q", got)
	}
	if strings.ContainsAny(got, "\r\n\x1b\x00") {
		t.Fatalf("control chars survived in banner: %q", got)
	}
	if !utf8.ValidString(got) {
		t.Fatalf("banner truncation produced invalid UTF-8")
	}
	if len([]rune(got)) > 160 {
		t.Fatalf("expected <= 160 runes, got %d", len([]rune(got)))
	}
}
