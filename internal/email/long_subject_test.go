package email

import (
	"bytes"
	"mime"
	"net/mail"
	"strings"
	"testing"
)

func TestLongNonASCIISubjectIsFoldedAndStillReadsBack(t *testing.T) {
	subject := "[Vibarr] 新しいリクエスト: " + strings.Repeat("転生したら長い題名の作品だった件", 12)
	msg, err := buildMIME("vibarr@example.com", "Vibarr", "user@example.com", subject, "plain", "<p>html</p>")
	if err != nil {
		t.Fatal(err)
	}
	head, _, _ := bytes.Cut(msg, []byte("\r\n\r\n"))
	for _, line := range strings.Split(string(head), "\r\n") {
		if len(line) > 998 {
			t.Fatalf("header line is %d bytes; mail servers refuse lines over 998", len(line))
		}
		if len(line) > 78 && strings.HasPrefix(line, " =?") {
			t.Fatalf("folded subject line is %d bytes, want at most 78", len(line))
		}
	}
	parsed, err := mail.ReadMessage(bytes.NewReader(msg))
	if err != nil {
		t.Fatal(err)
	}
	got, err := new(mime.WordDecoder).DecodeHeader(parsed.Header.Get("Subject"))
	if err != nil {
		t.Fatal(err)
	}
	if got != subject {
		t.Fatalf("subject changed:\n got %q\nwant %q", got, subject)
	}
}

func TestShortSubjectStaysOnOneLine(t *testing.T) {
	msg, err := buildMIME("vibarr@example.com", "Vibarr", "user@example.com", "[Vibarr] Request approved: Sintel (2010)", "plain", "<p>html</p>")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(msg, []byte("Subject: [Vibarr] Request approved: Sintel (2010)\r\n")) {
		t.Fatalf("plain subject was altered:\n%s", msg[:200])
	}
}
