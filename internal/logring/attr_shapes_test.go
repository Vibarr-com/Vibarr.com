package logring

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// Request headers, form values and config structs logged as attributes keep their secrets out.
func TestHeaderFormAndStructAttrsAreScrubbed(t *testing.T) {
	hdr := http.Header{}
	hdr.Set("X-Api-Key", "CANARYhdrkey01")
	hdr.Set("Authorization", "Basic Q0FOQVJZYmFzaWMwMg==")
	hdr.Set("Cookie", "theme=dark; vibarr_session=CANARYcookie03")
	hdr.Set("User-Agent", "vibarr-test")
	form := url.Values{"apikey": {"CANARYform04"}, "password": {"CANARYform05"}, "q": {"some film"}}
	type provider struct {
		Host     string   `json:"host"`
		Password string   `json:"password"`
		PinCode  int      `json:"api_key"`
		Tokens   []string `json:"tokens"`
	}
	cfg := provider{Host: "news.example", Password: "CANARYstruct06", PinCode: 90817263, Tokens: []string{"CANARYstruct07"}}
	nested := map[string]any{"request": map[string]any{"headers": hdr, "form": form}}

	var console bytes.Buffer
	ring := New(16)
	lg := slog.New(NewSlogHandler(slog.NewTextHandler(&console, nil), ring))
	lg.Warn("request failed", "headers", hdr, "form", form, "provider", cfg, "provider_ptr", &cfg, "nested", nested)

	var mem strings.Builder
	for _, e := range ring.List("", "", 0, 16) {
		mem.WriteString(fmt.Sprint(e.Msg, e.Attrs))
	}
	for sink, text := range map[string]string{"console": console.String(), "ring": mem.String()} {
		for _, canary := range []string{"CANARYhdrkey01", "Q0FOQVJZYmFzaWMwMg==", "CANARYcookie03", "CANARYform04", "CANARYform05", "CANARYstruct06", "90817263", "CANARYstruct07"} {
			if strings.Contains(text, canary) {
				t.Errorf("%s holds %q", sink, canary)
			}
		}
		if !strings.Contains(text, "vibarr-test") || !strings.Contains(text, "some film") || !strings.Contains(text, "news.example") {
			t.Errorf("%s lost the harmless values: %s", sink, text)
		}
	}
}

// Numbers inside a struct stay numbers; a number under a secret name is still masked.
func TestStructAttrKeepsNumbersAsNumbers(t *testing.T) {
	type server struct {
		Host   string `json:"host"`
		Port   int    `json:"port"`
		ID     int64  `json:"id"`
		APIKey int    `json:"api_key"`
	}
	got := ScrubAttr("server", server{Host: "news.example", Port: 563, ID: 9007199254740993, APIKey: 90817263})
	want := `{"api_key":"[redacted]","host":"news.example","id":9007199254740993,"port":563}`
	if got != want {
		t.Fatalf("got %v\nwant %s", got, want)
	}
	if got := ScrubAttr("n", json.Number("password=hunter2hunter2")); got != "password=[redacted]" {
		t.Fatalf("text passed as a number was kept: %v", got)
	}
}
