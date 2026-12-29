package calendar

import (
	"bufio"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vibarr/vibarr/internal/tv"
)

// EscapeText sanitizes and escapes a TEXT property value per RFC 5545 §3.3.11.
// All line breaks (CR, LF, CRLF, U+0085, U+2028, U+2029) and HTAB become a single space,
// other C0 controls and DEL are stripped, invalid UTF-8 becomes U+FFFD, and \, ;, , are escaped.
// No raw CR or LF ever survives into the returned string.
func EscapeText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		r, sz := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && sz == 1 {
			b.WriteRune(utf8.RuneError)
			i++
			continue
		}
		if r == '\r' {
			if i+1 < len(s) && s[i+1] == '\n' {
				i += 2
			} else {
				i++
			}
			b.WriteByte(' ')
			continue
		}
		i += sz
		switch r {
		case '\n', '\t', 0x0085, 0x2028, 0x2029:
			b.WriteByte(' ')
		case '\\':
			b.WriteString(`\\`)
		case ';':
			b.WriteString(`\;`)
		case ',':
			b.WriteString(`\,`)
		default:
			if r < 0x20 || r == 0x7f {
				continue
			}
			b.WriteRune(r)
		}
	}
	return b.String()
}

// foldLine writes an RFC 5545 content line folded at <= 75 octets per physical line
// using CRLF + single space continuations, without ever splitting a UTF-8 sequence.
func foldLine(w *bufio.Writer, line string) error {
	const maxOctets = 75
	first := true
	rem := line
	for len(rem) > 0 {
		limit := maxOctets
		if !first {
			limit = maxOctets - 1 // leading space takes 1 octet
		}
		if len(rem) <= limit {
			if !first {
				if err := w.WriteByte(' '); err != nil {
					return err
				}
			}
			if _, err := w.WriteString(rem); err != nil {
				return err
			}
			_, err := w.WriteString("\r\n")
			return err
		}
		cut := limit
		for cut > 0 && !utf8.RuneStart(rem[cut]) {
			cut--
		}
		if cut == 0 {
			// Should never happen for valid UTF-8 (max rune len 4 <= 74), but guard defensively.
			_, cut = utf8.DecodeRuneInString(rem)
		}
		if !first {
			if err := w.WriteByte(' '); err != nil {
				return err
			}
		}
		if _, err := w.WriteString(rem[:cut]); err != nil {
			return err
		}
		if _, err := w.WriteString("\r\n"); err != nil {
			return err
		}
		rem = rem[cut:]
		first = false
	}
	return nil
}

// WriteICS serializes a Range as an RFC 5545 iCalendar (VCALENDAR) feed with CRLF endings,
// all-day VEVENT entries, numeric-only UIDs, and zero host/URL leakage.
func WriteICS(w io.Writer, r Range, now time.Time) error {
	bw := bufio.NewWriter(w)
	dtstamp := now.UTC().Format("20060102T150405Z")

	headerLines := []string{
		"BEGIN:VCALENDAR",
		"VERSION:2.0",
		"PRODID:-//Vibarr//Vibarr Calendar//EN",
		"CALSCALE:GREGORIAN",
		"METHOD:PUBLISH",
		"X-WR-CALNAME:Vibarr",
	}
	for _, l := range headerLines {
		if err := foldLine(bw, l); err != nil {
			return err
		}
	}

	for _, it := range r.Items {
		if !tv.ValidAirDate(it.Date) || it.Date == "" {
			continue
		}
		startTime, err := time.Parse("2006-01-02", it.Date)
		if err != nil {
			continue
		}
		dtStart := startTime.Format("20060102")
		dtEnd := startTime.AddDate(0, 0, 1).Format("20060102")

		var uid, summary, categories string
		descParts := []string{
			"Status: " + EscapeText(it.Status),
		}
		monLabel := "no"
		if it.Monitored {
			monLabel = "yes"
		}
		descParts = append(descParts, "Monitored: "+monLabel)

		if it.Kind == "episode" {
			uid = fmt.Sprintf("ep-%d@vibarr", it.EpisodeID)
			base := fmt.Sprintf("%s S%02dE%02d", EscapeText(it.Title), it.SeasonNumber, it.EpisodeNumber)
			if strings.TrimSpace(it.EpisodeName) != "" {
				summary = base + " - " + EscapeText(it.EpisodeName)
			} else {
				summary = base
			}
			if it.AirDateGuarded {
				descParts = append(descParts, "Air-Date Guard: active (unaired)")
			}
			categories = "TV"
		} else {
			uid = fmt.Sprintf("ev-%d@vibarr", it.TitleID)
			var tail string
			if strings.TrimSpace(it.Participants) != "" {
				tail = EscapeText(it.Participants)
			} else if strings.TrimSpace(it.RoundLabel) != "" {
				tail = EscapeText(it.RoundLabel)
			}
			lead := EscapeText(it.League)
			if lead == "" {
				lead = EscapeText(it.Title)
			}
			if tail != "" {
				summary = lead + " - " + tail
			} else {
				summary = lead
			}
			if strings.TrimSpace(it.RoundLabel) != "" {
				descParts = append(descParts, "Round: "+EscapeText(it.RoundLabel))
			}
			if strings.TrimSpace(it.Sport) != "" {
				categories = "Sports," + EscapeText(it.Sport)
			} else {
				categories = "Sports"
			}
		}

		evLines := []string{
			"BEGIN:VEVENT",
			"UID:" + uid,
			"DTSTAMP:" + dtstamp,
			"DTSTART;VALUE=DATE:" + dtStart,
			"DTEND;VALUE=DATE:" + dtEnd,
			"SUMMARY:" + summary,
			"DESCRIPTION:" + strings.Join(descParts, `\n`),
			"CATEGORIES:" + categories,
			"TRANSP:TRANSPARENT",
			"END:VEVENT",
		}
		for _, l := range evLines {
			if err := foldLine(bw, l); err != nil {
				return err
			}
		}
	}

	if err := foldLine(bw, "END:VCALENDAR"); err != nil {
		return err
	}
	return bw.Flush()
}
