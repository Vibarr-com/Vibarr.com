package calendar

import (
	"bytes"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestEscapeTextInjectionAndSpecials(t *testing.T) {
	in := "Evil\r\nBEGIN:VEVENT\nUID:pwn\rNext;One,Two\\Three\u2028Four\u2029Five\u0085Six\tTab\x00Null\x07Bell"
	got := EscapeText(in)
	if strings.ContainsAny(got, "\r\n\x00\x07") {
		t.Fatalf("raw control or newline survived escaping: %q", got)
	}
	if !strings.Contains(got, `\;`) || !strings.Contains(got, `\,`) || !strings.Contains(got, `\\`) {
		t.Fatalf("expected semicolon/comma/backslash escaped: %q", got)
	}
	if !utf8.ValidString(got) {
		t.Fatalf("invalid utf8 output")
	}
	// Invalid UTF-8 bytes become U+FFFD
	inv := EscapeText("bad\xffbyte")
	if !strings.ContainsRune(inv, utf8.RuneError) {
		t.Fatalf("expected RuneError for invalid utf8, got %q", inv)
	}
}

func TestWriteICSComplianceFoldingAndNoInjection(t *testing.T) {
	now := time.Date(2026, 12, 11, 15, 30, 0, 0, time.UTC)
	rng := Range{
		Start: "2026-12-01",
		End:   "2026-12-31",
		Today: "2026-12-11",
		Items: []Item{
			{
				Kind:           "episode",
				Date:           "2026-12-15",
				TitleID:        10,
				SeriesID:       10,
				EpisodeID:      123,
				Title:          "Show\r\nBEGIN:VEVENT\r\nSUMMARY:Injected",
				SeasonNumber:   1,
				EpisodeNumber:  2,
				EpisodeName:    strings.Repeat("日本語テスト", 20) + "; Part, 2\\Final",
				Status:         "missing",
				Monitored:      true,
				AirDate:        "2026-12-15",
				AirDateGuarded: true,
			},
			{
				Kind:         "event",
				Date:         "2026-12-31",
				TitleID:      456,
				Title:        "UFC 320",
				Sport:        "mma",
				League:       "UFC",
				EventDate:    "2026-12-31",
				Participants: "Fighter A vs Fighter B",
				RoundLabel:   "Main Card",
				Status:       "upcoming",
				Monitored:    true,
			},
		},
	}

	var buf bytes.Buffer
	if err := WriteICS(&buf, rng, now); err != nil {
		t.Fatalf("WriteICS: %v", err)
	}
	raw := buf.String()

	// Must use CRLF endings exclusively (no bare LF or bare CR)
	if !strings.HasSuffix(raw, "\r\n") {
		t.Fatal("ICS must end with CRLF")
	}
	stripped := strings.ReplaceAll(raw, "\r\n", "")
	if strings.ContainsAny(stripped, "\r\n") {
		t.Fatal("found bare CR or LF in ICS output")
	}

	// Verify exact VEVENT count = 2 (injected BEGIN:VEVENT must NOT start a 3rd VEVENT!)
	lines := strings.Split(strings.TrimSuffix(raw, "\r\n"), "\r\n")
	vevents := 0
	for idx, l := range lines {
		if len(l) > 75 {
			t.Fatalf("line %d exceeds 75 octets (%d bytes): %q", idx, len(l), l)
		}
		if !utf8.ValidString(l) {
			t.Fatalf("line %d split a UTF-8 rune: %q", idx, l)
		}
		if l == "BEGIN:VEVENT" {
			vevents++
		}
	}
	if vevents != 2 {
		t.Fatalf("expected exactly 2 VEVENT blocks, got %d\n%s", vevents, raw)
	}

	// Unfold and check key properties
	unfolded := strings.ReplaceAll(raw, "\r\n ", "")
	for _, want := range []string{
		"UID:ep-123@vibarr",
		"DTSTART;VALUE=DATE:20261215",
		"DTEND;VALUE=DATE:20261216",
		"UID:ev-456@vibarr",
		"DTSTART;VALUE=DATE:20261231",
		"DTEND;VALUE=DATE:20270101", // year rollover check!
		"CATEGORIES:TV",
		"CATEGORIES:Sports,mma",
		"TRANSP:TRANSPARENT",
	} {
		if !strings.Contains(unfolded, want) {
			t.Fatalf("expected %q in unfolded ICS:\n%s", want, unfolded)
		}
	}
	if strings.Contains(unfolded, "http://") || strings.Contains(unfolded, "https://") || strings.Contains(unfolded, "9705") {
		t.Fatal("ICS must not leak host URLs or ports")
	}
}
