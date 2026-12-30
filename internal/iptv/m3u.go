// Package iptv implements Live TV: M3U/M3U8 channel playlists, XMLTV program guides,
// and a guarded stream proxy/remuxer for the web player.
package iptv

import (
	"bufio"
	"errors"
	"io"
	"math"
	"strconv"
	"strings"
)

// ParsedChannel is one entry from an M3U/M3U8 playlist.
type ParsedChannel struct {
	TvgID      string `json:"tvg_id"`
	TvgName    string `json:"tvg_name"`
	Name       string `json:"name"`
	Number     string `json:"number"`
	GroupTitle string `json:"group_title"`
	LogoURL    string `json:"logo_url"`
	StreamURL  string `json:"stream_url"`
	// ShiftMinutes moves this channel's guide times (tvg-shift, given in hours by the playlist).
	ShiftMinutes int `json:"shift_minutes,omitempty"`

	hasShift bool
}

// maxGuideShiftMinutes bounds guide time corrections (a day either way covers every real time zone slip).
const maxGuideShiftMinutes = 24 * 60

// parseGuideShift reads a tvg-shift value: hours, optionally signed and fractional ("-1", "+5.5", "2,5").
// Unreadable or out-of-range values are ignored.
func parseGuideShift(raw string) (minutes int, ok bool) {
	raw = strings.ReplaceAll(strings.TrimSpace(raw), ",", ".")
	if raw == "" {
		return 0, false
	}
	hours, err := strconv.ParseFloat(raw, 64)
	if err != nil || hours != hours || hours < -24 || hours > 24 {
		return 0, false
	}
	return int(math.Round(hours * 60)), true
}

// ErrNotM3U is returned when the input contains no playable playlist entries.
var ErrNotM3U = errors.New("no channel entries found in playlist")

// ErrWebPage is returned when the source answers with an HTML/XML document instead of a playlist,
// which is how providers report expired accounts, wrong logins and blocked addresses (often with HTTP 200).
var ErrWebPage = errors.New("the server returned a web page instead of a playlist; check the link, the login and that the subscription is active")

// ErrProviderMessage is returned when the source answers with a short message or JSON instead of a
// playlist, which is how many providers report a wrong login or an expired subscription.
var ErrProviderMessage = errors.New("the server sent a message instead of a playlist; check the login and that the subscription is active")

// ErrTooManyChannels is returned when a playlist lists more than maxPlaylistChannels entries.
var ErrTooManyChannels = errors.New("the playlist has more than 250,000 channels, which is too many to load; check the link or ask the provider for a smaller list")

const maxM3ULine = 1 << 20 // 1 MiB per line is far beyond any sane #EXTINF

// maxPlaylistChannels keeps a flood of bare links from filling the channel table.
const maxPlaylistChannels = 250_000

// ParseM3U reads an extended M3U playlist (#EXTM3U / #EXTINF) and returns its channels.
// Entries without #EXTINF metadata are accepted and named after their URL.
func ParseM3U(r io.Reader) ([]ParsedChannel, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), maxM3ULine)

	var (
		out     []ParsedChannel
		pending *ParsedChannel
		extGrp  string
		first   = true
		started bool
		header  bool // saw #EXTM3U
		anyLink bool // saw an entry that looks like a link
		// A tvg-shift on the #EXTM3U header applies to every channel without its own.
		defaultShift int
	)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if first {
			line = strings.TrimSpace(strings.TrimPrefix(line, "\uFEFF"))
			first = false
		}
		if line == "" {
			continue
		}
		if !started {
			started = true
			if strings.HasPrefix(line, "<") {
				return nil, ErrWebPage
			}
			if strings.HasPrefix(line, "{") || strings.HasPrefix(line, "[") {
				return nil, ErrProviderMessage
			}
		}
		upper := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(upper, "#EXTM3U"):
			header = true
			attrs, _ := splitExtInf(line[len("#EXTM3U"):])
			defaultShift, _ = parseGuideShift(attrs["tvg-shift"])
			continue
		case strings.HasPrefix(upper, "#EXTINF:"):
			ch := parseExtInf(line[len("#EXTINF:"):])
			if !ch.hasShift {
				ch.ShiftMinutes = defaultShift
			}
			pending = &ch
			extGrp = ""
			continue
		case strings.HasPrefix(upper, "#EXTGRP:"):
			extGrp = strings.TrimSpace(line[len("#EXTGRP:"):])
			continue
		case strings.HasPrefix(line, "#"):
			// #EXTM3U header, #EXTVLCOPT, #KODIPROP and other directives carry no channel data we use.
			continue
		}

		if len(out) >= maxPlaylistChannels {
			return nil, ErrTooManyChannels
		}
		ch := ParsedChannel{}
		if pending != nil {
			ch = *pending
		}
		ch.StreamURL = stripStreamPipeOptions(line)
		anyLink = anyLink || strings.Contains(line, "://")
		if ch.GroupTitle == "" && extGrp != "" {
			ch.GroupTitle = extGrp
		}
		if ch.Name == "" {
			ch.Name = firstNonEmpty(ch.TvgName, ch.TvgID, nameFromURL(line))
		}
		out = append(out, ch)
		pending = nil
		extGrp = ""
	}
	if err := sc.Err(); err != nil {
		return out, err
	}
	if len(out) == 0 {
		return nil, ErrNotM3U
	}
	if !header && !anyLink {
		return nil, ErrProviderMessage
	}
	return out, nil
}

// parseExtInf parses `-1 key="value" key2=value2,Display Title`.
func parseExtInf(s string) ParsedChannel {
	attrs, title := splitExtInf(s)
	shift, hasShift := parseGuideShift(attrs["tvg-shift"])
	ch := ParsedChannel{
		ShiftMinutes: shift,
		hasShift:     hasShift,
		TvgID:        attrs["tvg-id"],
		TvgName:      attrs["tvg-name"],
		LogoURL:      firstNonEmpty(attrs["tvg-logo"], attrs["logo"]),
		Number:       firstNonEmpty(attrs["tvg-chno"], attrs["channel-number"], attrs["tvg-num"]),
		GroupTitle:   firstNonEmpty(attrs["group-title"], attrs["tvg-group"]),
		Name:         strings.TrimSpace(title),
	}
	return ch
}

// splitExtInf separates the attribute section from the display title. The title begins after the
// first comma that is not inside a quoted attribute value.
func splitExtInf(s string) (map[string]string, string) {
	attrs := map[string]string{}
	i := 0
	n := len(s)
	// Skip the duration token (e.g. "-1" or "0").
	for i < n && s[i] != ' ' && s[i] != '\t' && s[i] != ',' {
		i++
	}
	for i < n {
		for i < n && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= n {
			break
		}
		if s[i] == ',' {
			return attrs, s[i+1:]
		}
		keyStart := i
		for i < n && s[i] != '=' && s[i] != ' ' && s[i] != '\t' && s[i] != ',' {
			i++
		}
		key := strings.ToLower(strings.TrimSpace(s[keyStart:i]))
		if i >= n || s[i] != '=' {
			// Bare token without a value; ignore it.
			continue
		}
		i++ // skip '='
		var val string
		if i < n && (s[i] == '"' || s[i] == '\'') {
			q := s[i]
			i++
			vs := i
			for i < n && s[i] != q {
				i++
			}
			val = s[vs:i]
			if i < n {
				i++ // closing quote
			}
		} else {
			vs := i
			for i < n && s[i] != ' ' && s[i] != '\t' && s[i] != ',' {
				i++
			}
			val = s[vs:i]
		}
		if key != "" {
			attrs[key] = strings.TrimSpace(val)
		}
	}
	return attrs, ""
}

func nameFromURL(raw string) string {
	s := raw
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimRight(s, "/")
	if i := strings.LastIndex(s, "/"); i >= 0 {
		s = s[i+1:]
	}
	if s == "" {
		return "Channel"
	}
	return s
}

// stripStreamPipeOptions removes Kodi/VLC/Jellyfin pipe-appended request headers
// (e.g. "https://tv.example/ch1.m3u8|User-Agent=VLC/3.0&Referer=https://site.example")
// when the part before '|' is an HTTP(S) URL so upstream servers do not receive a literal "%7C...".
func stripStreamPipeOptions(raw string) string {
	idx := strings.IndexByte(raw, '|')
	if idx <= 0 {
		return raw
	}
	prefix := strings.TrimSpace(raw[:idx])
	low := strings.ToLower(prefix)
	if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") {
		return prefix
	}
	return raw
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}
