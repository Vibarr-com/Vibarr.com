package webhooks

import (
	"net/url"
	"testing"
	"unicode/utf8"
)

func TestRedactedURLPreservesValidUTF8(t *testing.T) {
	raw := "https://hooks.example.com/notify/日本語トークン長いシークレット値"
	got := RedactedURL("generic", raw)
	if !utf8.ValidString(got) {
		t.Fatalf("RedactedURL returned invalid UTF-8: %q", got)
	}
	u, err := url.Parse(got)
	if err != nil {
		t.Fatalf("RedactedURL returned unparseable URL %q: %v", got, err)
	}
	if !utf8.ValidString(u.Path) {
		t.Fatalf("RedactedURL unescaped path is invalid UTF-8: %q", u.Path)
	}
	if u.Path != "/notify/••••••••" {
		t.Fatalf("expected the whole token to be masked, got %q", u.Path)
	}

	shortMultiByte := "https://hooks.example.com/notify/🎉🎊🎈🎁"
	gotShort := RedactedURL("generic", shortMultiByte)
	uShort, err := url.Parse(gotShort)
	if err != nil {
		t.Fatalf("RedactedURL returned unparseable URL %q: %v", gotShort, err)
	}
	if !utf8.ValidString(uShort.Path) || uShort.Path != "/notify/••••••••" {
		t.Fatalf("expected full mask for 4-rune multi-byte token, got %q", uShort.Path)
	}
}
