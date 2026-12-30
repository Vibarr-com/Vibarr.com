package nntp

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// MaxNZBBytes bounds incoming NZB XML payloads to prevent memory exhaustion on malformed uploads.
const (
	MaxNZBBytes     = 32 << 20
	maxSegmentBytes = 64 << 20
	maxNZBFiles     = 20000
	maxNZBSegments  = 1000000
)

var (
	errTooManyFiles    = fmt.Errorf("NZB contains too many files (more than %d)", maxNZBFiles)
	errTooManySegments = fmt.Errorf("NZB contains too many segments (more than %d)", maxNZBSegments)
)

func saturatingAddInt64(a, b int64) int64 {
	if b <= 0 {
		return a
	}
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

// NZB is a parsed NZB document ready for multi-connection NNTP downloading.
type NZB struct {
	Password      string
	Files         []NZBFile
	TotalBytes    int64
	TotalSegments int
}

// NZBFile represents one file entry inside an NZB document.
type NZBFile struct {
	Subject    string
	Poster     string
	Filename   string
	Date       int64
	Groups     []string
	Segments   []NZBSegment
	TotalBytes int64
}

// NZBSegment represents one NNTP article belonging to an NZBFile.
type NZBSegment struct {
	Number    int
	Bytes     int64
	MessageID string
}

type rawNZB struct {
	Meta  []rawNZBMeta
	Files []rawNZBFile
}

type rawNZBHead struct {
	Meta []rawNZBMeta `xml:"meta"`
}

type rawNZBMeta struct {
	Type  string `xml:"type,attr"`
	Value string `xml:",chardata"`
}

type rawNZBFile struct {
	Poster   string         `xml:"poster,attr"`
	Date     int64          `xml:"date,attr"`
	Subject  string         `xml:"subject,attr"`
	Groups   []string       `xml:"groups>group"`
	Segments rawNZBSegments `xml:"segments>segment"`
}

// rawNZBSegments reads one segment entry at a time so a file cannot list more than the limit.
type rawNZBSegments []rawNZBSegment

func (s *rawNZBSegments) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	if len(*s) >= maxNZBSegments {
		return errTooManySegments
	}
	var seg rawNZBSegment
	if err := d.DecodeElement(&seg, &start); err != nil {
		return err
	}
	*s = append(*s, seg)
	return nil
}

type rawNZBSegment struct {
	Bytes     int64  `xml:"bytes,attr"`
	Number    int    `xml:"number,attr"`
	MessageID string `xml:",chardata"`
}

var reQuotedSubjectName = regexp.MustCompile(`"([^"]+)"`)
var reTitlePassword = regexp.MustCompile(`\{\{([^\r\n{}]{1,128})\}\}`)

// ExtractTitlePassword extracts an inline Usenet archive password in "{{password}}" notation
// (common across Newznab indexers and SABnzbd/NZBGet) and returns the cleaned title and password.
func ExtractTitlePassword(title string) (clean string, password string) {
	m := reTitlePassword.FindStringSubmatch(title)
	if len(m) != 2 {
		return strings.TrimSpace(title), ""
	}
	pw := strings.TrimSpace(m[1])
	if strings.ContainsAny(pw, "\r\n\x00") {
		pw = ""
	}
	cleaned := strings.TrimSpace(reTitlePassword.ReplaceAllString(title, ""))
	return cleaned, pw
}

// ParseNZB parses and validates an NZB XML payload.
func ParseNZB(data []byte) (*NZB, error) {
	if len(data) == 0 {
		return nil, errors.New("NZB payload is empty")
	}
	if len(data) > MaxNZBBytes {
		return nil, fmt.Errorf("NZB payload exceeds %d MiB safety limit", MaxNZBBytes>>20)
	}
	// Strip UTF-8 BOM if present.
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})

	// An NZB that is not valid UTF-8 and does not say what it is instead is read as Latin-1,
	// which is what such files are in practice.
	if !utf8.Valid(data) && !declaresEncoding(data) {
		data = latin1ToUTF8(data)
	}
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = false
	dec.CharsetReader = nzbCharsetReader
	doc, err := decodeNZB(dec)
	if errors.Is(err, errTooManyFiles) || errors.Is(err, errTooManySegments) {
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("invalid NZB XML: %w", err)
	}
	if len(doc.Files) == 0 {
		return nil, errors.New("NZB contains no file entries")
	}

	out := &NZB{Files: make([]NZBFile, 0, len(doc.Files))}
	for _, m := range doc.Meta {
		if strings.EqualFold(strings.TrimSpace(m.Type), "password") {
			if pw := strings.TrimSpace(m.Value); pw != "" && !strings.ContainsAny(pw, "\r\n\x00") {
				out.Password = pw
				break
			}
		}
	}
	usedNames := map[string]bool{}
	nextSuffix := map[string]int{}
	// An article belongs to one file only: an entry listed twice is downloaded once.
	seenIDs := map[string]bool{}
	for i, rf := range doc.Files {
		segs := make([]NZBSegment, 0, len(rf.Segments))
		var fileBytes int64
		seenNumbers := make(map[int]bool, len(rf.Segments))
		for _, rs := range rf.Segments {
			mid := cleanMessageID(rs.MessageID)
			if mid == "" {
				continue
			}
			b := rs.Bytes
			if b < 0 {
				b = 0
			} else if b > maxSegmentBytes {
				b = maxSegmentBytes
			}
			num := rs.Number
			if num <= 0 {
				num = len(segs) + 1
			}
			// A part listed twice (same article or a second posting of the same part) is
			// downloaded once.
			if seenIDs[mid] || seenNumbers[num] {
				continue
			}
			seenIDs[mid] = true
			seenNumbers[num] = true
			segs = append(segs, NZBSegment{
				Number:    num,
				Bytes:     b,
				MessageID: mid,
			})
			fileBytes = saturatingAddInt64(fileBytes, b)
		}
		if len(segs) == 0 {
			continue
		}
		sort.SliceStable(segs, func(a, b int) bool {
			return segs[a].Number < segs[b].Number
		})
		fname := extractSubjectFilename(rf.Subject, i+1)
		low := strings.ToLower(fname)
		if usedNames[low] {
			ext := filepath.Ext(fname)
			stem := strings.TrimSuffix(fname, ext)
			suffix := nextSuffix[low]
			if suffix < 2 {
				suffix = 2
			}
			for {
				cand := fmt.Sprintf("%s_%d%s", stem, suffix, ext)
				candLow := strings.ToLower(cand)
				suffix++
				if !usedNames[candLow] {
					nextSuffix[low] = suffix
					fname = cand
					low = candLow
					break
				}
			}
		}
		usedNames[low] = true

		groups := make([]string, 0, len(rf.Groups))
		for _, g := range rf.Groups {
			if g = strings.TrimSpace(g); g != "" {
				groups = append(groups, g)
			}
		}
		out.Files = append(out.Files, NZBFile{
			Subject:    strings.TrimSpace(rf.Subject),
			Poster:     strings.TrimSpace(rf.Poster),
			Filename:   fname,
			Date:       rf.Date,
			Groups:     groups,
			Segments:   segs,
			TotalBytes: fileBytes,
		})
		out.TotalBytes = saturatingAddInt64(out.TotalBytes, fileBytes)
		out.TotalSegments += len(segs)
	}
	if len(out.Files) == 0 || out.TotalSegments == 0 {
		return nil, errors.New("NZB contains no downloadable segments")
	}
	return out, nil
}

// decodeNZB reads the document one entry at a time and stops as soon as a limit is passed,
// so an oversized list is never held in memory.
func decodeNZB(dec *xml.Decoder) (*rawNZB, error) {
	var root xml.StartElement
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		if se, ok := tok.(xml.StartElement); ok {
			root = se
			break
		}
	}
	if root.Name.Local != "nzb" {
		return nil, fmt.Errorf("expected element type <nzb> but have <%s>", root.Name.Local)
	}
	doc := &rawNZB{}
	segments := 0
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.EndElement:
			return doc, nil
		case xml.StartElement:
			switch t.Name.Local {
			case "head":
				var head rawNZBHead
				if err := dec.DecodeElement(&head, &t); err != nil {
					return nil, err
				}
				doc.Meta = append(doc.Meta, head.Meta...)
			case "file":
				if len(doc.Files) >= maxNZBFiles {
					return nil, errTooManyFiles
				}
				var f rawNZBFile
				if err := dec.DecodeElement(&f, &t); err != nil {
					return nil, err
				}
				segments += len(f.Segments)
				if segments > maxNZBSegments {
					return nil, errTooManySegments
				}
				doc.Files = append(doc.Files, f)
			default:
				if err := dec.Skip(); err != nil {
					return nil, err
				}
			}
		}
	}
}

// declaresEncoding reports whether the XML declaration names an encoding other than UTF-8.
func declaresEncoding(data []byte) bool {
	head := data
	if len(head) > 200 {
		head = head[:200]
	}
	end := bytes.Index(head, []byte("?>"))
	if !bytes.HasPrefix(bytes.TrimSpace(head), []byte("<?xml")) || end < 0 {
		return false
	}
	decl := strings.ToLower(string(head[:end]))
	idx := strings.Index(decl, "encoding")
	return idx >= 0 && !strings.Contains(decl[idx:], "utf-8") && !strings.Contains(decl[idx:], "utf8")
}

func latin1ToUTF8(data []byte) []byte {
	out := make([]byte, 0, len(data)+len(data)/8)
	for _, b := range data {
		out = utf8.AppendRune(out, rune(b))
	}
	return out
}

// nzbCharsetReader decodes the single-byte encodings old NZB files declare.
func nzbCharsetReader(label string, input io.Reader) (io.Reader, error) {
	switch strings.ToLower(strings.TrimSpace(label)) {
	case "utf-8", "utf8", "us-ascii", "ascii":
		return input, nil
	case "iso-8859-1", "iso8859-1", "latin1", "latin-1", "iso-8859-15", "windows-1252", "cp1252":
		raw, err := io.ReadAll(io.LimitReader(input, MaxNZBBytes+1))
		if err != nil {
			return nil, err
		}
		return bytes.NewReader(latin1ToUTF8(raw)), nil
	}
	return nil, fmt.Errorf("unsupported NZB text encoding %q", label)
}

func cleanMessageID(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "<")
	s = strings.TrimSuffix(s, ">")
	s = strings.TrimSpace(s)
	if s == "" || strings.ContainsAny(s, "\r\n\x00 \t") {
		return ""
	}
	return s
}

func extractSubjectFilename(subject string, fallbackIdx int) string {
	s := strings.TrimSpace(subject)
	if m := reQuotedSubjectName.FindStringSubmatch(s); len(m) == 2 {
		if clean := sanitizeArticleFilename(m[1]); clean != "" {
			return clean
		}
	}
	// Fallback: strip trailing "yEnc (1/20)" or "(1/20)" markers.
	if idx := strings.LastIndex(strings.ToLower(s), " yenc"); idx > 0 {
		s = strings.TrimSpace(s[:idx])
	}
	if clean := sanitizeArticleFilename(s); clean != "" {
		return clean
	}
	return fmt.Sprintf("file-%03d.bin", fallbackIdx)
}

const maxArticleFilenameBytes = 180

var windowsReservedArticleNames = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true,
	"COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true,
	"LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	var b strings.Builder
	b.Grow(maxBytes)
	for _, r := range s {
		rl := utf8.RuneLen(r)
		if rl < 0 {
			continue
		}
		if b.Len()+rl > maxBytes {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

// sanitizeArticleFilename reduces an untrusted NZB subject or yEnc name= to a single safe filename
// with no path separators, traversal segments, BiDi spoofing marks, Windows reserved device names,
// or control bytes, and caps UTF-8 byte length well below the 255-byte filesystem NAME_MAX.
func sanitizeArticleFilename(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.ReplaceAll(s, "\\", "/")
	s = filepath.Base(s)
	s = strings.Map(func(r rune) rune {
		if r == utf8.RuneError || r < 0x20 || (r >= 0x7f && r <= 0x9f) ||
			(r >= 0x200b && r <= 0x200f) || (r >= 0x202a && r <= 0x202e) ||
			(r >= 0x2066 && r <= 0x2069) || r == 0xfeff {
			return -1
		}
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|':
			return '_'
		}
		return r
	}, s)
	s = strings.Trim(s, ". ")
	if s == "" || s == "." || s == ".." {
		return ""
	}
	stem := s
	if dot := strings.IndexByte(stem, '.'); dot > 0 {
		stem = stem[:dot]
	}
	if windowsReservedArticleNames[strings.ToUpper(stem)] {
		s = "_" + s
	}
	if len(s) > maxArticleFilenameBytes {
		ext := filepath.Ext(s)
		if len(ext) > 16 {
			ext = ""
		}
		base := strings.TrimSuffix(s, ext)
		base = strings.TrimRight(truncateUTF8Bytes(base, maxArticleFilenameBytes-len(ext)), ". ")
		if base == "" {
			base = "file"
		}
		s = base + ext
	}
	return s
}
