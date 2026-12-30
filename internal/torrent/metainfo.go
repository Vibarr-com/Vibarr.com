package torrent

import (
	"crypto/sha1"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"unicode/utf8"
)

const (
	// MaxTorrentFileBytes caps .torrent files and fetched metadata.
	MaxTorrentFileBytes = 8 << 20
	maxPieceLength      = 64 << 20
	maxTorrentFiles     = 100000
	maxPathDepth        = 32
	maxPathComponentLen = 255
	maxTrackers         = 64
	maxTotalLength      = int64(1) << 44
)

// InfoHash is a v1 BitTorrent infohash (SHA-1 of the bencoded info dictionary).
type InfoHash [20]byte

func (h InfoHash) Hex() string { return hex.EncodeToString(h[:]) }

// ParseInfoHash accepts a 40-character hex infohash.
func ParseInfoHash(s string) (InfoHash, error) {
	var h InfoHash
	s = strings.TrimSpace(s)
	if len(s) != 40 {
		return h, errors.New("infohash must be 40 hex characters")
	}
	if _, err := hex.Decode(h[:], []byte(s)); err != nil {
		return h, errors.New("infohash must be 40 hex characters")
	}
	return h, nil
}

// FileEntry is one file of a torrent. Path is relative to the torrent's content root.
type FileEntry struct {
	Path   []string
	Length int64
	Offset int64
}

// MetaInfo is a parsed v1 torrent.
type MetaInfo struct {
	InfoHash    InfoHash
	Name        string
	PieceLength int64
	Pieces      [][20]byte
	Files       []FileEntry
	TotalLength int64
	Private     bool
	// MultiFile is true when the content is a folder named Name holding Files.
	MultiFile bool
	Trackers  []string
	URLList   []string
	InfoBytes []byte
}

// NumPieces is the number of pieces in the torrent.
func (m *MetaInfo) NumPieces() int { return len(m.Pieces) }

// PieceSize returns the length of piece i (the last piece may be shorter).
func (m *MetaInfo) PieceSize(i int) int64 {
	if i == len(m.Pieces)-1 {
		if r := m.TotalLength - int64(i)*m.PieceLength; r > 0 {
			return r
		}
	}
	return m.PieceLength
}

// ParseMetaInfo parses a .torrent file.
func ParseMetaInfo(data []byte) (*MetaInfo, error) {
	if len(data) == 0 || len(data) > MaxTorrentFileBytes {
		return nil, errors.New("torrent file is empty or too large")
	}
	top, err := Decode(data)
	if err != nil {
		return nil, fmt.Errorf("invalid torrent file: %w", err)
	}
	dict, ok := top.(map[string]any)
	if !ok {
		return nil, errors.New("invalid torrent file: not a dictionary")
	}
	info, err := RawDictValue(data, "info")
	if err != nil {
		return nil, errors.New("invalid torrent file: no info dictionary")
	}
	mi, err := metaInfoFrom(dict["info"], info)
	if err != nil {
		return nil, err
	}
	var trackers []string
	if s, ok := dict["announce"].(string); ok {
		trackers = append(trackers, s)
	}
	if tiers, ok := dict["announce-list"].([]any); ok {
		for _, tier := range tiers {
			if list, ok := tier.([]any); ok {
				for _, t := range list {
					if s, ok := t.(string); ok {
						trackers = append(trackers, s)
					}
				}
			}
		}
	}
	mi.Trackers = cleanTrackers(trackers)
	var webSeeds []string
	switch v := dict["url-list"].(type) {
	case string:
		webSeeds = append(webSeeds, v)
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok {
				webSeeds = append(webSeeds, s)
			}
		}
	}
	mi.URLList = cleanWebSeeds(webSeeds)
	return mi, nil
}

// ParseInfoDict parses a bencoded info dictionary (from a .torrent file or fetched from peers).
func ParseInfoDict(info []byte) (*MetaInfo, error) {
	if len(info) == 0 || len(info) > MaxTorrentFileBytes {
		return nil, errors.New("info dictionary is empty or too large")
	}
	v, err := Decode(info)
	if err != nil {
		return nil, fmt.Errorf("invalid info dictionary: %w", err)
	}
	return metaInfoFrom(v, info)
}

// metaInfoFrom checks a decoded info dictionary; info is the exact bytes it was decoded from.
func metaInfoFrom(v any, info []byte) (*MetaInfo, error) {
	d, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("invalid info dictionary")
	}
	mi := &MetaInfo{InfoHash: sha1.Sum(info), InfoBytes: append([]byte(nil), info...)}
	name, _ := d["name"].(string)
	if err := validPathComponent(name); err != nil {
		return nil, fmt.Errorf("invalid torrent name: %w", err)
	}
	mi.Name = name
	pl, _ := d["piece length"].(int64)
	if pl <= 0 || pl > maxPieceLength {
		return nil, errors.New("invalid piece length")
	}
	mi.PieceLength = pl
	pieces, ok := d["pieces"].(string)
	if !ok || len(pieces) == 0 || len(pieces)%20 != 0 {
		return nil, errors.New("torrent has no v1 piece hashes")
	}
	if p, _ := d["private"].(int64); p == 1 {
		mi.Private = true
	}
	if files, ok := d["files"].([]any); ok {
		if _, single := d["length"]; single {
			return nil, errors.New("torrent has both length and files")
		}
		if len(files) == 0 || len(files) > maxTorrentFiles {
			return nil, errors.New("torrent has no files or too many files")
		}
		mi.MultiFile = true
		seen := map[string]bool{}
		for _, f := range files {
			fd, ok := f.(map[string]any)
			if !ok {
				return nil, errors.New("invalid file entry")
			}
			length, ok := fd["length"].(int64)
			if !ok || length < 0 || length > maxTotalLength || length > maxTotalLength-mi.TotalLength {
				return nil, errors.New("invalid file length")
			}
			rawPath, ok := fd["path"].([]any)
			if !ok || len(rawPath) == 0 || len(rawPath) > maxPathDepth {
				return nil, errors.New("invalid file path")
			}
			parts := make([]string, 0, len(rawPath))
			for _, p := range rawPath {
				s, ok := p.(string)
				if !ok {
					return nil, errors.New("invalid file path")
				}
				if err := validPathComponent(s); err != nil {
					return nil, fmt.Errorf("unsafe file path in torrent: %w", err)
				}
				parts = append(parts, s)
			}
			key := diskKey(parts)
			if seen[key] {
				return nil, errors.New("torrent lists the same file twice")
			}
			seen[key] = true
			mi.Files = append(mi.Files, FileEntry{Path: parts, Length: length, Offset: mi.TotalLength})
			mi.TotalLength += length
			if mi.TotalLength > maxTotalLength {
				return nil, errors.New("torrent is too large")
			}
		}
		if err := checkFilePrefixes(mi.Files); err != nil {
			return nil, err
		}
	} else {
		length, ok := d["length"].(int64)
		if !ok || length < 0 || length > maxTotalLength {
			return nil, errors.New("invalid torrent length")
		}
		mi.Files = []FileEntry{{Path: []string{name}, Length: length}}
		mi.TotalLength = length
	}
	if mi.TotalLength <= 0 {
		return nil, errors.New("torrent has no data")
	}
	n := len(pieces) / 20
	if want := (mi.TotalLength + pl - 1) / pl; int64(n) != want {
		return nil, errors.New("piece count does not match torrent size")
	}
	mi.Pieces = make([][20]byte, n)
	for i := range mi.Pieces {
		copy(mi.Pieces[i][:], pieces[i*20:])
	}
	return mi, nil
}

// checkFilePrefixes rejects a torrent where one file's path is a folder of another file.
func checkFilePrefixes(files []FileEntry) error {
	full := make(map[string]bool, len(files))
	for _, f := range files {
		full[diskKey(f.Path)] = true
	}
	for _, f := range files {
		for i := 1; i < len(f.Path); i++ {
			if full[diskKey(f.Path[:i])] {
				return errors.New("torrent file path collides with another file")
			}
		}
	}
	return nil
}

// validPathComponent rejects anything that could leave the torrent's folder or misbehave on
// Windows: traversal, separators, drive letters, NUL and control characters.
func validPathComponent(s string) error {
	switch {
	case s == "" || s == "." || s == "..":
		return errors.New("empty or relative path component")
	case len(s) > maxPathComponentLen:
		return errors.New("path component too long")
	case !utf8.ValidString(s):
		return errors.New("path is not valid UTF-8")
	case strings.ContainsAny(s, "/\\"):
		return errors.New("path contains a separator")
	case strings.TrimRight(s, ". ") == "":
		return errors.New("path component is only dots or spaces")
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return errors.New("path contains a control character")
		}
	}
	return nil
}

// DiskName maps a validated path component to a name every supported filesystem accepts.
func DiskName(s string) string {
	out := strings.Map(func(r rune) rune {
		switch r {
		case ':', '<', '>', '"', '|', '?', '*':
			return '_'
		}
		return r
	}, strings.TrimRight(s, ". "))
	base := strings.ToUpper(out)
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	switch base {
	case "CON", "PRN", "AUX", "NUL", "COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		out = "_" + out
	}
	return out
}

func diskKey(parts []string) string {
	out := make([]string, len(parts))
	for i, p := range parts {
		out[i] = strings.ToLower(DiskName(p))
	}
	return strings.Join(out, "/")
}

func cleanTrackers(in []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, t := range in {
		t = strings.TrimSpace(t)
		u, err := url.Parse(t)
		if err != nil || u.Host == "" {
			continue
		}
		switch strings.ToLower(u.Scheme) {
		case "http", "https", "udp":
		default:
			continue
		}
		if u.User != nil || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
		if len(out) >= maxTrackers {
			break
		}
	}
	return out
}

const maxWebSeeds = 16

func cleanWebSeeds(raw []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range raw {
		s = strings.TrimSpace(s)
		u, err := url.Parse(s)
		if err != nil || u.Host == "" {
			continue
		}
		switch strings.ToLower(u.Scheme) {
		case "http", "https":
		default:
			continue
		}
		if u.User != nil || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
		if len(out) >= maxWebSeeds {
			break
		}
	}
	return out
}

// Magnet is a parsed magnet link.
type Magnet struct {
	InfoHash InfoHash
	Name     string
	Trackers []string
	WebSeeds []string
}

// ParseMagnet parses a magnet:?xt=urn:btih:... link with a 40-character hex or 32-character
// base32 infohash, an optional dn display name and tr trackers.
func ParseMagnet(uri string) (*Magnet, error) {
	uri = strings.TrimSpace(uri)
	if len(uri) > 16<<10 || !strings.HasPrefix(strings.ToLower(uri), "magnet:?") {
		return nil, errors.New("not a magnet link")
	}
	q, err := url.ParseQuery(uri[len("magnet:?"):])
	if err != nil {
		return nil, errors.New("invalid magnet link")
	}
	m := &Magnet{}
	found := false
	for _, xt := range q["xt"] {
		low := strings.ToLower(xt)
		if !strings.HasPrefix(low, "urn:btih:") {
			continue
		}
		raw := xt[len("urn:btih:"):]
		switch len(raw) {
		case 40:
			if _, err := hex.Decode(m.InfoHash[:], []byte(raw)); err != nil {
				return nil, errors.New("invalid magnet infohash")
			}
		case 32:
			b, err := base32.StdEncoding.DecodeString(strings.ToUpper(raw))
			if err != nil || len(b) != 20 {
				return nil, errors.New("invalid magnet infohash")
			}
			copy(m.InfoHash[:], b)
		default:
			return nil, errors.New("invalid magnet infohash")
		}
		found = true
		break
	}
	if !found {
		return nil, errors.New("magnet link has no BitTorrent infohash")
	}
	if dn := strings.TrimSpace(q.Get("dn")); dn != "" && validPathComponent(dn) == nil {
		m.Name = dn
	}
	m.Trackers = cleanTrackers(q["tr"])
	m.WebSeeds = cleanWebSeeds(q["ws"])
	return m, nil
}
