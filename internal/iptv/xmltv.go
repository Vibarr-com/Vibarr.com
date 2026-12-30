package iptv

import (
	"bufio"
	"compress/gzip"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// ParsedProgram is one XMLTV <programme> resolved to UTC.
type ParsedProgram struct {
	ChannelID   string    `json:"channel_id"`
	ChannelName string    `json:"channel_name"`
	Title       string    `json:"title"`
	Subtitle    string    `json:"subtitle"`
	Description string    `json:"description"`
	Category    string    `json:"category"`
	Start       time.Time `json:"start"`
	End         time.Time `json:"end"`
}

// Guide retention window relative to "now" when parsing.
const (
	GuidePast   = 2 * time.Hour
	GuideFuture = 48 * time.Hour
)

// ErrTooLarge is returned when a playlist or guide exceeds its configured size cap.
var ErrTooLarge = errors.New("source exceeds the maximum allowed size")

// capReader fails with ErrTooLarge once more than max bytes have been read (instead of silently truncating).
type capReader struct {
	r   io.Reader
	max int64
	n   int64
}

func newCapReader(r io.Reader, max int64) *capReader {
	return &capReader{r: io.LimitReader(r, max+1), max: max}
}

func (c *capReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	if c.n > c.max {
		return n, ErrTooLarge
	}
	return n, err
}

// maybeGunzip transparently decompresses gzip input (detected by magic bytes 0x1f 0x8b).
// The returned stream (decompressed or plain) is capped at max bytes when max > 0.
func maybeGunzip(r io.Reader, max int64) (io.Reader, func(), error) {
	br := bufio.NewReader(r)
	magic, _ := br.Peek(2)
	if len(magic) == 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		zr, err := gzip.NewReader(br)
		if err != nil {
			return nil, func() {}, fmt.Errorf("invalid gzip data: %w", err)
		}
		if max > 0 {
			return newCapReader(zr, max), func() { _ = zr.Close() }, nil
		}
		return zr, func() { _ = zr.Close() }, nil
	}
	if max > 0 {
		return newCapReader(br, max), func() {}, nil
	}
	return br, func() {}, nil
}

// maxXMLTVElementBytes bounds one XML token and one <channel>/<programme> element. The decoder buffers
// a whole token (and DecodeElement a whole element) in memory, so without it a single oversized
// element inside a small gzip file could take as much RAM as the full guide cap.
const maxXMLTVElementBytes = 1 << 20

// budgetReader fails with ErrTooLarge once the decoder has consumed its current byte allowance.
type budgetReader struct {
	r    io.Reader
	left int64
}

func (b *budgetReader) Read(p []byte) (int, error) {
	if b.left <= 0 {
		return 0, ErrTooLarge
	}
	if int64(len(p)) > b.left {
		p = p[:b.left]
	}
	n, err := b.r.Read(p)
	b.left -= int64(n)
	return n, err
}

type xmltvText struct {
	Lang  string `xml:"lang,attr"`
	Value string `xml:",chardata"`
}

type xmltvChannel struct {
	ID           string      `xml:"id,attr"`
	DisplayNames []xmltvText `xml:"display-name"`
}

type xmltvProgramme struct {
	Start      string      `xml:"start,attr"`
	Stop       string      `xml:"stop,attr"`
	Channel    string      `xml:"channel,attr"`
	Titles     []xmltvText `xml:"title"`
	SubTitles  []xmltvText `xml:"sub-title"`
	Descs      []xmltvText `xml:"desc"`
	Categories []xmltvText `xml:"category"`
}

// ParseXMLTV streams an XMLTV document (plain or gzip-compressed) and returns the programs
// that overlap [now-2h, now+48h]. Channel display-names are attached to each program.
// Input size is not capped here; callers wrap r with their own limit.
func ParseXMLTV(r io.Reader, now time.Time) ([]ParsedProgram, error) {
	return parseXMLTVCapped(r, now, MaxEPGBytes)
}

const maxXMLTVPrograms = 500_000

// ErrGuideNesting is returned when a guide nests tags far deeper than any real guide does.
var ErrGuideNesting = errors.New("the guide file is not a valid guide (its tags are nested too deeply)")

// maxXMLTVDepth bounds how many tags may be open at once outside a channel or listing. The decoder
// keeps every open tag in memory, and a real guide has only its root open there.
const maxXMLTVDepth = 32

// maxXMLTVChannels bounds the table of channel names.
var maxXMLTVChannels = 200_000

func parseXMLTVCapped(r io.Reader, now time.Time, maxDecompressed int64) ([]ParsedProgram, error) {
	return parseXMLTVCappedWithMaxPrograms(r, now, maxDecompressed, maxXMLTVPrograms)
}

func parseXMLTVCappedWithMaxPrograms(r io.Reader, now time.Time, maxDecompressed int64, maxProgs int) ([]ParsedProgram, error) {
	return parseXMLTVForLineup(r, now, maxDecompressed, maxProgs, nil)
}

// parseXMLTVForLineup parses like parseXMLTVCappedWithMaxPrograms. When the guide holds more than
// maxProgs listings and keep is set, it drops the listings keep rejects (channels nobody can watch)
// and goes on, failing only if the wanted listings alone are still too many.
func parseXMLTVForLineup(r io.Reader, now time.Time, maxDecompressed int64, maxProgs int, keep func(channelID, name string) bool) ([]ParsedProgram, error) {
	src, closeFn, err := maybeGunzip(r, maxDecompressed)
	if err != nil {
		return nil, err
	}
	defer closeFn()

	budget := &budgetReader{r: src}
	dec := xml.NewDecoder(budget)
	dec.Strict = false
	dec.AutoClose = xml.HTMLAutoClose
	dec.Entity = xml.HTMLEntity
	dec.CharsetReader = charsetReader

	now = now.UTC()
	winStart := now.Add(-GuidePast)
	winEnd := now.Add(GuideFuture)

	names := map[string]string{}
	var progs []ParsedProgram
	var openEnded []int // indexes of programs without a usable stop time
	sawRoot := false
	depth := 0
	lineupOnly := false
	// room makes space for one more listing of channelID, or reports that it is not wanted.
	room := func(channelID string) (bool, error) {
		if lineupOnly && !keep(channelID, names[channelID]) {
			return false, nil
		}
		if maxProgs <= 0 || len(progs) < maxProgs {
			return true, nil
		}
		if keep == nil || lineupOnly {
			return false, ErrTooLarge
		}
		lineupOnly = true
		open := make(map[int]bool, len(openEnded))
		for _, i := range openEnded {
			open[i] = true
		}
		kept, keptOpen := progs[:0], openEnded[:0]
		for i, p := range progs {
			if !keep(p.ChannelID, names[p.ChannelID]) {
				continue
			}
			if open[i] {
				keptOpen = append(keptOpen, len(kept))
			}
			kept = append(kept, p)
		}
		clear(progs[len(kept):])
		progs, openEnded = kept, keptOpen
		if !keep(channelID, names[channelID]) {
			return false, nil
		}
		if len(progs) >= maxProgs {
			return false, ErrTooLarge
		}
		return true, nil
	}

	for {
		budget.left = maxXMLTVElementBytes
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			if errors.Is(err, ErrTooLarge) {
				return nil, err
			}
			return nil, xmltvError("parse xmltv", err)
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			if _, end := tok.(xml.EndElement); end {
				depth--
			}
			continue
		}
		// A channel or listing is read to its end tag below; any other tag stays open.
		if se.Name.Local != "channel" && se.Name.Local != "programme" {
			if depth++; depth > maxXMLTVDepth {
				return nil, ErrGuideNesting
			}
		}
		switch se.Name.Local {
		case "tv":
			sawRoot = true
		case "channel":
			var c xmltvChannel
			if err := dec.DecodeElement(&c, &se); err != nil {
				return nil, xmltvError("parse xmltv channel", err)
			}
			id := clipXMLTVText(strings.TrimSpace(c.ID), 200)
			if id == "" {
				continue
			}
			if n := clipXMLTVText(pickText(c.DisplayNames), 200); n != "" {
				if _, known := names[id]; !known && len(names) >= maxXMLTVChannels {
					return nil, ErrTooLarge
				}
				names[id] = n
			}
		case "programme":
			var p xmltvProgramme
			if err := dec.DecodeElement(&p, &se); err != nil {
				return nil, xmltvError("parse xmltv programme", err)
			}
			start, err := ParseXMLTVTime(p.Start)
			if err != nil {
				continue
			}
			pp := ParsedProgram{
				ChannelID:   clipXMLTVText(strings.TrimSpace(p.Channel), 200),
				Title:       clipXMLTVText(pickText(p.Titles), 300),
				Subtitle:    clipXMLTVText(pickText(p.SubTitles), 300),
				Description: clipXMLTVText(pickText(p.Descs), 16000),
				Category:    clipXMLTVText(pickText(p.Categories), 120),
				Start:       start,
			}
			if pp.ChannelID == "" {
				continue
			}
			end, err := ParseXMLTVTime(p.Stop)
			if err != nil || !end.After(start) {
				// Resolve after the whole file is read (next program start, else +1h).
				if start.Before(winEnd) && start.After(winStart.Add(-24*time.Hour)) {
					if ok, err := room(pp.ChannelID); err != nil {
						return nil, err
					} else if !ok {
						continue
					}
					openEnded = append(openEnded, len(progs))
					progs = append(progs, pp)
				}
				continue
			}
			pp.End = end
			if pp.End.After(winStart) && pp.Start.Before(winEnd) {
				if ok, err := room(pp.ChannelID); err != nil {
					return nil, err
				} else if !ok {
					continue
				}
				progs = append(progs, pp)
			}
		}
	}
	if !sawRoot {
		return nil, errors.New("not an XMLTV document (missing <tv> root)")
	}

	if len(openEnded) > 0 {
		byChan := map[string][]time.Time{}
		for _, p := range progs {
			byChan[p.ChannelID] = append(byChan[p.ChannelID], p.Start)
		}
		for _, starts := range byChan {
			sort.Slice(starts, func(i, j int) bool { return starts[i].Before(starts[j]) })
		}
		for _, idx := range openEnded {
			p := &progs[idx]
			p.End = p.Start.Add(time.Hour)
			starts := byChan[p.ChannelID]
			k := sort.Search(len(starts), func(i int) bool { return starts[i].After(p.Start) })
			if k < len(starts) {
				p.End = starts[k]
			}
		}
		kept := progs[:0]
		for _, p := range progs {
			if p.End.After(winStart) && p.Start.Before(winEnd) {
				kept = append(kept, p)
			}
		}
		progs = kept
	}

	for i := range progs {
		progs[i].ChannelName = names[progs[i].ChannelID]
	}
	sort.SliceStable(progs, func(i, j int) bool {
		if progs[i].ChannelID != progs[j].ChannelID {
			return progs[i].ChannelID < progs[j].ChannelID
		}
		return progs[i].Start.Before(progs[j].Start)
	})
	return trimOverlappingPrograms(dropDuplicatePrograms(progs)), nil
}

// trimOverlappingPrograms makes each channel's listings follow one another in a list sorted by
// channel and start: a programme ends where the next one begins, and of several listings with the
// same start the first is kept.
func trimOverlappingPrograms(progs []ParsedProgram) []ParsedProgram {
	kept := progs[:0]
	for _, p := range progs {
		if n := len(kept); n > 0 && kept[n-1].ChannelID == p.ChannelID {
			prev := &kept[n-1]
			if !p.Start.After(prev.Start) {
				continue
			}
			if prev.End.After(p.Start) {
				prev.End = p.Start
			}
		}
		kept = append(kept, p)
	}
	clear(progs[len(kept):])
	return kept
}

// ErrGuideIncomplete is returned when a guide ends before its closing tag, as a download that
// stopped part-way does.
var ErrGuideIncomplete = errors.New("the guide file is incomplete (the download stopped before its end); refresh it again")

func xmltvError(what string, err error) error {
	var syntax *xml.SyntaxError
	if errors.Is(err, io.ErrUnexpectedEOF) || (errors.As(err, &syntax) && strings.Contains(syntax.Msg, "unexpected EOF")) {
		return ErrGuideIncomplete
	}
	return fmt.Errorf("%s: %w", what, err)
}

func clipXMLTVText(s string, maxRunes int) string {
	if maxRunes <= 0 || len(s) <= maxRunes {
		return s
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes])
}

// dropDuplicatePrograms removes repeats of the same programme (channel, start, stop and title) from a
// list sorted by channel and start, as produced by grabbers that merge overlapping feeds.
func dropDuplicatePrograms(progs []ParsedProgram) []ParsedProgram {
	kept := progs[:0]
	for _, p := range progs {
		dup := false
		for j := len(kept) - 1; j >= 0 && kept[j].ChannelID == p.ChannelID && kept[j].Start.Equal(p.Start); j-- {
			if kept[j].End.Equal(p.End) && kept[j].Title == p.Title {
				dup = true
				break
			}
		}
		if !dup {
			kept = append(kept, p)
		}
	}
	return kept
}

// pickText prefers an English (or untagged) value, else the first non-empty one.
func pickText(vals []xmltvText) string {
	var first string
	for _, v := range vals {
		t := strings.TrimSpace(v.Value)
		if t == "" {
			continue
		}
		lang := strings.ToLower(strings.TrimSpace(v.Lang))
		if lang == "" || lang == "en" || strings.HasPrefix(lang, "en-") || strings.HasPrefix(lang, "en_") {
			return t
		}
		if first == "" {
			first = t
		}
	}
	return first
}

// ParseXMLTVTime parses XMLTV timestamps such as "20261211143000 +0000", "20261211143000-0500",
// "202612111430 +01:00", "20261211143000" (UTC assumed) and "20261211", plus ISO-style
// "2026-12-11T14:30:00+01:00".
func ParseXMLTVTime(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, errors.New("empty timestamp")
	}
	digits := 0
	for digits < len(s) && s[digits] >= '0' && s[digits] <= '9' {
		digits++
	}
	base := s[:digits]
	rest := strings.TrimSpace(s[digits:])
	var layout string
	switch len(base) {
	case 14:
		layout = "20060102150405"
	case 12:
		layout = "200601021504"
	case 10:
		layout = "2006010215"
	case 8:
		layout = "20060102"
	default:
		if t, ok := parseDashedTime(s); ok {
			return t, nil
		}
		return time.Time{}, fmt.Errorf("invalid xmltv timestamp %q", s)
	}
	t, err := time.ParseInLocation(layout, base, time.UTC)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid xmltv timestamp %q: %w", s, err)
	}
	if rest == "" || strings.EqualFold(rest, "Z") || strings.EqualFold(rest, "UTC") || strings.EqualFold(rest, "GMT") {
		return t.UTC(), nil
	}
	offset, ok := parseTZOffset(rest)
	if !ok {
		if loc := xmltvLocation(rest); loc != nil {
			lt, err := time.ParseInLocation(layout, base, loc)
			if err == nil {
				return lt.UTC(), nil
			}
		}
		return time.Time{}, fmt.Errorf("invalid xmltv timezone %q", rest)
	}
	return t.Add(-time.Duration(offset) * time.Second).UTC(), nil
}

var dashedTimeLayouts = []string{
	time.RFC3339,
	"2006-01-02T15:04:05",
	"2006-01-02 15:04:05 -0700",
	"2006-01-02 15:04:05 -07:00",
	"2006-01-02 15:04:05",
}

// parseDashedTime reads the ISO-style times some guide makers write in place of the compact form.
// A time without a zone is taken as UTC, like the compact form.
func parseDashedTime(s string) (time.Time, bool) {
	for _, layout := range dashedTimeLayouts {
		if t, err := time.ParseInLocation(layout, s, time.UTC); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

var (
	loadLocation = time.LoadLocation
	locationMu   sync.Mutex
	locations    = map[string]*time.Location{}
)

// xmltvLocation resolves a named zone once per name; guides repeat it on every programme and each
// lookup reads the zone database. Unknown names are remembered as nil.
func xmltvLocation(name string) *time.Location {
	locationMu.Lock()
	defer locationMu.Unlock()
	if loc, ok := locations[name]; ok {
		return loc
	}
	loc, err := loadLocation(name)
	if err != nil {
		loc = nil
	}
	if len(locations) < 256 {
		locations[name] = loc
	}
	return loc
}

// Common XMLTV timezone abbreviations emitted by US/EU/APAC grabbers that are missing from
// minimal Docker/Alpine tzdata databases (e.g. EDT, PDT, CEST, BST).
var xmltvTZAbbrOffsets = map[string]int{
	"EST":  -5 * 3600,
	"EDT":  -4 * 3600,
	"CST":  -6 * 3600,
	"CDT":  -5 * 3600,
	"MST":  -7 * 3600,
	"MDT":  -6 * 3600,
	"PST":  -8 * 3600,
	"PDT":  -7 * 3600,
	"AST":  -4 * 3600,
	"ADT":  -3 * 3600,
	"AKST": -9 * 3600,
	"AKDT": -8 * 3600,
	"HST":  -10 * 3600,
	"WET":  0,
	"WEST": 1 * 3600,
	"BST":  1 * 3600,
	"CET":  1 * 3600,
	"CEST": 2 * 3600,
	"EET":  2 * 3600,
	"EEST": 3 * 3600,
	"IST":  5*3600 + 30*60,
	"JST":  9 * 3600,
	"AEST": 10 * 3600,
	"AEDT": 11 * 3600,
}

// parseTZOffset parses "+0100", "-05:30", "+01", or common XMLTV abbreviations (EST/EDT/CEST/BST) into seconds east of UTC.
func parseTZOffset(s string) (int, bool) {
	if off, ok := xmltvTZAbbrOffsets[strings.ToUpper(strings.TrimSpace(s))]; ok {
		return off, true
	}
	if len(s) < 3 || (s[0] != '+' && s[0] != '-') {
		return 0, false
	}
	sign := 1
	if s[0] == '-' {
		sign = -1
	}
	body := strings.ReplaceAll(s[1:], ":", "")
	if len(body) != 2 && len(body) != 4 {
		return 0, false
	}
	for _, c := range body {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	hh, _ := strconv.Atoi(body[:2])
	mm := 0
	if len(body) == 4 {
		mm, _ = strconv.Atoi(body[2:])
	}
	if hh > 14 || mm > 59 {
		return 0, false
	}
	return sign * (hh*3600 + mm*60), true
}

// charsetReader accepts UTF-8/ASCII as-is and decodes the single-byte Latin encodings common in
// older XMLTV grabbers; anything else is passed through unchanged rather than failing the import.
func charsetReader(charset string, input io.Reader) (io.Reader, error) {
	switch strings.ToLower(strings.TrimSpace(charset)) {
	case "iso-8859-1", "iso8859-1", "latin1", "latin-1", "windows-1252", "cp1252", "iso-8859-15":
		return &latin1Reader{r: bufio.NewReader(input)}, nil
	default:
		return input, nil
	}
}

type latin1Reader struct {
	r   *bufio.Reader
	raw [4096]byte
	buf []byte
}

func (l *latin1Reader) Read(p []byte) (int, error) {
	if len(l.buf) == 0 {
		n, err := l.r.Read(l.raw[:])
		if n == 0 {
			return 0, err
		}
		out := l.buf[:0]
		for _, b := range l.raw[:n] {
			if b < utf8.RuneSelf {
				out = append(out, b)
			} else {
				out = utf8.AppendRune(out, rune(b))
			}
		}
		l.buf = out
	}
	n := copy(p, l.buf)
	l.buf = l.buf[n:]
	return n, nil
}
