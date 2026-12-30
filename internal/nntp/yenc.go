package nntp

import (
	"bytes"
	"errors"
	"fmt"
	"hash/crc32"
	"strconv"
	"strings"
)

var (
	ErrMalformedYEnc   = errors.New("malformed yEnc article")
	ErrCRCMismatch     = errors.New("yEnc CRC32 checksum mismatch")
	ErrArticleMismatch = errors.New("yEnc article metadata does not match expected file/part")
)

// YEncPart holds one decoded single-part or multi-part yEnc article.
type YEncPart struct {
	Name     string
	FileSize int64
	Part     int
	Total    int
	Begin    int64 // 1-based inclusive start byte (0 if single-part)
	End      int64 // 1-based inclusive end byte (0 if single-part)
	Data     []byte
	CRC32    uint32
}

// DecodeYEnc decodes a raw NNTP article body encoded with yEnc 1.2/1.3 and verifies its CRC32 checksum.
func DecodeYEnc(raw []byte) (*YEncPart, error) {
	if len(raw) == 0 {
		return nil, ErrMalformedYEnc
	}
	part := &YEncPart{}
	var (
		inBody     bool
		sawBegin   bool
		sawPart    bool
		sawEnd     bool
		endSize    int64 = -1
		wantCRC    uint32
		hasWantCRC bool
	)

	// Pre-size output buffer close to raw length to avoid repeated reallocations.
	out := make([]byte, 0, len(raw))

	rest := raw
	for len(rest) > 0 {
		var line []byte
		if idx := bytes.IndexByte(rest, '\n'); idx >= 0 {
			line = rest[:idx]
			rest = rest[idx+1:]
		} else {
			line = rest
			rest = nil
		}
		line = bytes.TrimSuffix(line, []byte{'\r'})

		if !sawBegin {
			if bytes.HasPrefix(line, []byte("=ybegin ")) {
				if err := parseYBegin(string(line[len("=ybegin "):]), part); err != nil {
					return nil, err
				}
				sawBegin = true
				if part.Part == 0 {
					inBody = true
				}
			}
			continue
		}

		if part.Part > 0 && !sawPart && bytes.HasPrefix(line, []byte("=ypart ")) {
			if err := parseYPart(string(line[len("=ypart "):]), part); err != nil {
				return nil, err
			}
			sawPart = true
			inBody = true
			continue
		}

		if bytes.HasPrefix(line, []byte("=yend ")) {
			var err error
			endSize, wantCRC, hasWantCRC, err = parseYEnd(string(line[len("=yend "):]), part.Part > 0)
			if err != nil {
				return nil, err
			}
			sawEnd = true
			break
		}

		if !inBody {
			// Single-part with unexpected gap or multipart missing =ypart.
			if part.Part > 0 && !sawPart {
				return nil, fmt.Errorf("%w: multipart article missing =ypart header", ErrMalformedYEnc)
			}
			continue
		}

		// Decode one yEnc payload line.
		for i := 0; i < len(line); i++ {
			b := line[i]
			if b == '=' {
				i++
				if i >= len(line) {
					return nil, fmt.Errorf("%w: dangling escape byte", ErrMalformedYEnc)
				}
				b = (line[i] - 64 - 42) & 0xFF
			} else {
				b = (b - 42) & 0xFF
			}
			out = append(out, b)
		}
	}

	if !sawBegin || !sawEnd {
		return nil, fmt.Errorf("%w: missing =ybegin or =yend trailer", ErrMalformedYEnc)
	}
	if part.Part > 0 && !sawPart {
		return nil, fmt.Errorf("%w: missing =ypart header", ErrMalformedYEnc)
	}
	if endSize >= 0 && int64(len(out)) != endSize {
		return nil, fmt.Errorf("%w: decoded size %d does not match =yend size %d", ErrMalformedYEnc, len(out), endSize)
	}
	if part.Part > 0 && part.Begin > 0 && part.End >= part.Begin {
		expectedSpan := part.End - part.Begin + 1
		if int64(len(out)) != expectedSpan {
			return nil, fmt.Errorf("%w: decoded size %d does not match =ypart span %d", ErrMalformedYEnc, len(out), expectedSpan)
		}
	}
	gotCRC := crc32.ChecksumIEEE(out)
	if hasWantCRC && gotCRC != wantCRC {
		return nil, fmt.Errorf("%w: got %08x want %08x", ErrCRCMismatch, gotCRC, wantCRC)
	}
	part.Data = out
	part.CRC32 = gotCRC
	return part, nil
}

// ValidateYEncSegment guards against Usenet Message-ID collisions / foreign articles
// where a provider returns an unrelated article that still has a valid internal CRC32.
// Some posts give every article its own scrambled name, so a different name alone does not
// make an article foreign when its part number and stated file size are both confirmed.
func ValidateYEncSegment(part *YEncPart, expectedPart int, expectedName string, expectedFileSize int64) error {
	if part == nil {
		return ErrMalformedYEnc
	}
	if part.Part > 0 && expectedPart > 0 && part.Part != expectedPart {
		return fmt.Errorf("%w: got part %d want %d", ErrArticleMismatch, part.Part, expectedPart)
	}
	if expectedFileSize > 0 && part.FileSize > 0 && part.FileSize != expectedFileSize {
		return fmt.Errorf("%w: got file size %d want %d", ErrArticleMismatch, part.FileSize, expectedFileSize)
	}
	if expectedName != "" && part.Name != "" && !strings.EqualFold(part.Name, expectedName) {
		confirmed := expectedPart > 0 && part.Part == expectedPart && expectedFileSize > 0 && part.FileSize == expectedFileSize
		if !confirmed {
			return fmt.Errorf("%w: got filename %q want %q", ErrArticleMismatch, part.Name, expectedName)
		}
	}
	if part.Part > 0 {
		if part.Begin <= 0 || part.End < part.Begin {
			return fmt.Errorf("%w: invalid =ypart byte range %d..%d", ErrMalformedYEnc, part.Begin, part.End)
		}
		if part.FileSize > 0 && part.End > part.FileSize {
			return fmt.Errorf("%w: =ypart end %d exceeds file size %d", ErrMalformedYEnc, part.End, part.FileSize)
		}
	}
	return nil
}

func parseYBegin(rest string, out *YEncPart) error {
	// Per yEnc spec, name= is always the final field and may contain spaces.
	if idx := strings.Index(rest, "name="); idx >= 0 {
		out.Name = sanitizeArticleFilename(rest[idx+len("name="):])
		rest = strings.TrimSpace(rest[:idx])
	}
	for _, tok := range strings.Fields(rest) {
		k, v, ok := strings.Cut(tok, "=")
		if !ok {
			continue
		}
		switch strings.ToLower(k) {
		case "size":
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n < 0 {
				return fmt.Errorf("%w: invalid =ybegin size", ErrMalformedYEnc)
			}
			out.FileSize = n
		case "part":
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 {
				return fmt.Errorf("%w: invalid =ybegin part", ErrMalformedYEnc)
			}
			out.Part = n
		case "total":
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 {
				return fmt.Errorf("%w: invalid =ybegin total", ErrMalformedYEnc)
			}
			out.Total = n
		}
	}
	return nil
}

func parseYPart(rest string, out *YEncPart) error {
	for _, tok := range strings.Fields(rest) {
		k, v, ok := strings.Cut(tok, "=")
		if !ok {
			continue
		}
		switch strings.ToLower(k) {
		case "begin":
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n <= 0 {
				return fmt.Errorf("%w: invalid =ypart begin", ErrMalformedYEnc)
			}
			out.Begin = n
		case "end":
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n <= 0 {
				return fmt.Errorf("%w: invalid =ypart end", ErrMalformedYEnc)
			}
			out.End = n
		}
	}
	if out.Begin <= 0 || out.End < out.Begin {
		return fmt.Errorf("%w: missing or invalid =ypart range", ErrMalformedYEnc)
	}
	return nil
}

func parseYEnd(rest string, multipart bool) (size int64, wantCRC uint32, hasCRC bool, err error) {
	size = -1
	var partCRC, fileCRC uint32
	var hasPartCRC, hasFileCRC bool
	for _, tok := range strings.Fields(rest) {
		k, v, ok := strings.Cut(tok, "=")
		if !ok {
			continue
		}
		switch strings.ToLower(k) {
		case "size":
			n, perr := strconv.ParseInt(v, 10, 64)
			if perr != nil || n < 0 {
				return -1, 0, false, fmt.Errorf("%w: invalid =yend size", ErrMalformedYEnc)
			}
			size = n
		case "pcrc32":
			u, perr := strconv.ParseUint(strings.TrimSpace(v), 16, 32)
			if perr != nil {
				return -1, 0, false, fmt.Errorf("%w: invalid =yend pcrc32", ErrMalformedYEnc)
			}
			partCRC = uint32(u)
			hasPartCRC = true
		case "crc32":
			u, perr := strconv.ParseUint(strings.TrimSpace(v), 16, 32)
			if perr != nil {
				return -1, 0, false, fmt.Errorf("%w: invalid =yend crc32", ErrMalformedYEnc)
			}
			fileCRC = uint32(u)
			hasFileCRC = true
		}
	}
	if multipart {
		if hasPartCRC {
			return size, partCRC, true, nil
		}
		return size, 0, false, nil
	}
	if hasFileCRC {
		return size, fileCRC, true, nil
	}
	if hasPartCRC {
		return size, partCRC, true, nil
	}
	return size, 0, false, nil
}
