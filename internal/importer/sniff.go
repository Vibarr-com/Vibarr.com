package importer

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	ErrStuckUnpack      = errors.New("unpack folder appears stuck (>= 6h old); inspect or clean up in Download Manager → Archive Health")
	ErrFailedUnpack     = errors.New("download client marked this folder as a failed unpack (_FAILED_)")
	ErrNeedsExtraction  = errors.New("release contains packed archive files (RAR/7z/ZIP) with no extracted playable video")
	ErrEncryptedArchive = errors.New("release contains a password-protected (encrypted) archive and cannot be unpacked")
	ErrCorruptMedia     = errors.New("media file appears corrupted, truncated, or invalid")

	reNZBGetWorkDir = regexp.MustCompile(`\.#\d+$`)
	reRARVolumeExt  = regexp.MustCompile(`^\.r\d{2,3}$`)
	reZIPVolumeExt  = regexp.MustCompile(`^\.z\d{2,3}$`)
	rePartRAR       = regexp.MustCompile(`(?i)\.part(\d+)\.rar$`)
	reSplit7z       = regexp.MustCompile(`(?i)\.7z\.(\d{3})$`)
	reSplitNumeric  = regexp.MustCompile(`(?i)\.(\d{3})$`)
)

const (
	// MinPlayableVideoBytes rejects 0-byte and sub-1 MiB stub/corrupt files during import.
	// Unit tests may override this via Options.MinVideoBytes (defaulting to MinPlayableVideoBytes when 0,
	// or skipped when negative).
	MinPlayableVideoBytes = int64(1 << 20)
	// SoftTinyVideoBytes flags suspiciously small media files in staging health diagnostics (warning only).
	SoftTinyVideoBytes = int64(50 << 20)
)

// isUnpackingDirName matches temporary/active unpack directories created by NZBGet, SABnzbd, and Unpackerr.
func isUnpackingDirName(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	return strings.HasPrefix(low, "_unpack_") ||
		low == "_unpack" ||
		strings.HasSuffix(low, ".unpack") ||
		strings.HasSuffix(low, "_unpackerred") ||
		strings.HasPrefix(low, "__admin__") ||
		reNZBGetWorkDir.MatchString(low)
}

// isFailedDirName matches failed job folders left by SABnzbd/NZBGet.
func isFailedDirName(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	return strings.HasPrefix(low, "_failed_") || low == "_failed"
}

// isArchiveFilename returns true for RAR (including .r00/.r01/.part01.rar), 7z (including .7z.001),
// ZIP (including .z01/.z02), or split numeric (.001/.002/...) archives (excluding raw .264/.265 streams).
func isArchiveFilename(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	ext := filepath.Ext(low)
	if ext == ".rar" || ext == ".7z" || ext == ".zip" {
		return true
	}
	if reRARVolumeExt.MatchString(ext) || reZIPVolumeExt.MatchString(ext) {
		return true
	}
	if reSplit7z.MatchString(low) {
		return true
	}
	if m := reSplitNumeric.FindStringSubmatch(low); len(m) == 2 {
		if m[1] != "000" && m[1] != "264" && m[1] != "265" {
			return true
		}
	}
	return false
}

// isPrimaryArchiveVolume reports whether name is a header-bearing first/single archive volume
// (e.g. .rar, .part01.rar, .7z, .7z.001, .zip, .001) rather than a continuation volume (.r00, .part02.rar).
func isPrimaryArchiveVolume(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	if m := rePartRAR.FindStringSubmatch(low); len(m) == 2 {
		return strings.TrimLeft(m[1], "0") == "1"
	}
	if m := reSplit7z.FindStringSubmatch(low); len(m) == 2 {
		return m[1] == "001"
	}
	ext := filepath.Ext(low)
	return ext == ".rar" || ext == ".7z" || ext == ".zip" || ext == ".001"
}

// VideoIntegrityStatus classifies the result of SniffVideoReader.
type VideoIntegrityStatus string

const (
	VideoIntegrityOK         VideoIntegrityStatus = "ok"
	VideoIntegrityIncomplete VideoIntegrityStatus = "incomplete_or_preallocated"
	VideoIntegrityCorrupt    VideoIntegrityStatus = "corrupt"
)

// VideoIntegrityResult reports pure-Go container header validation for a video file.
type VideoIntegrityResult struct {
	Status VideoIntegrityStatus
	Reason string
}

// SniffVideoFile checks a video file's header & tail (reading at most 128 KiB via ReadAt)
// to catch 0-byte stubs, HTML/JSON/archive/executable masquerading, truncated MP4/MKV files,
// and pre-allocated all-zero files without reading multi-GB payloads.
func SniffVideoFile(f *os.File, ext string, size int64, minBytes int64) VideoIntegrityResult {
	if size <= 0 {
		return VideoIntegrityResult{Status: VideoIntegrityCorrupt, Reason: "file is empty (0 bytes)"}
	}
	if minBytes > 0 && size < minBytes {
		return VideoIntegrityResult{Status: VideoIntegrityCorrupt, Reason: fmt.Sprintf("file is too small to be a playable video (%d bytes)", size)}
	}
	return sniffVideoReaderAt(f, ext, size)
}

func sniffVideoReaderAt(ra io.ReaderAt, ext string, size int64) VideoIntegrityResult {
	headLen := int64(64 << 10)
	if size < headLen {
		headLen = size
	}
	head := make([]byte, headLen)
	n, err := ra.ReadAt(head, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return VideoIntegrityResult{Status: VideoIntegrityCorrupt, Reason: "unable to read media header"}
	}
	head = head[:n]
	if len(head) < 12 {
		return VideoIntegrityResult{Status: VideoIntegrityCorrupt, Reason: "media header is truncated"}
	}

	// 1. Pre-allocated / all-zero head check (first 4 KiB or full file if smaller)
	zeroHeadLen := 4096
	if len(head) < zeroHeadLen {
		zeroHeadLen = len(head)
	}
	if allZeroBytes(head[:zeroHeadLen]) {
		return VideoIntegrityResult{Status: VideoIntegrityIncomplete, Reason: "file header is all zeros (pre-allocated or incomplete transfer)"}
	}

	// 2. Tail all-zero check (last 64 KiB for files >= 256 KiB) to catch qBittorrent/sparse pre-allocation
	if size >= 256<<10 {
		tail := make([]byte, 64<<10)
		tn, terr := ra.ReadAt(tail, size-int64(len(tail)))
		if (terr == nil || errors.Is(terr, io.EOF)) && tn > 0 && allZeroBytes(tail[:tn]) {
			return VideoIntegrityResult{Status: VideoIntegrityIncomplete, Reason: "file tail is all zeros (pre-allocated or incomplete transfer)"}
		}
	}

	// 3. Reject obvious non-media payloads regardless of extension (HTML/XML, JSON, archives, executables, PDFs)
	trimmed := bytes.TrimLeft(head[:min(len(head), 256)], " \t\r\n\xef\xbb\xbf")
	if len(trimmed) > 0 {
		switch {
		case trimmed[0] == '<':
			return VideoIntegrityResult{Status: VideoIntegrityCorrupt, Reason: "file starts with HTML/XML markup instead of video data"}
		case trimmed[0] == '{' || trimmed[0] == '[':
			return VideoIntegrityResult{Status: VideoIntegrityCorrupt, Reason: "file starts with JSON text instead of video data"}
		}
	}
	switch {
	case bytes.HasPrefix(head, []byte("PK\x03\x04")), bytes.HasPrefix(head, []byte("PK\x07\x08")):
		return VideoIntegrityResult{Status: VideoIntegrityCorrupt, Reason: "file is a ZIP archive renamed with a video extension"}
	case bytes.HasPrefix(head, []byte("Rar!\x1a\x07")):
		return VideoIntegrityResult{Status: VideoIntegrityCorrupt, Reason: "file is a RAR archive renamed with a video extension"}
	case bytes.HasPrefix(head, []byte{0x37, 0x7A, 0xBC, 0xAF, 0x27, 0x1C}):
		return VideoIntegrityResult{Status: VideoIntegrityCorrupt, Reason: "file is a 7z archive renamed with a video extension"}
	case bytes.HasPrefix(head, []byte{0x1F, 0x8B, 0x08}):
		return VideoIntegrityResult{Status: VideoIntegrityCorrupt, Reason: "file is a gzip archive renamed with a video extension"}
	case bytes.HasPrefix(head, []byte("MZ")):
		return VideoIntegrityResult{Status: VideoIntegrityCorrupt, Reason: "file is a Windows executable masquerading as video"}
	case bytes.HasPrefix(head, []byte{0x7F, 'E', 'L', 'F'}):
		return VideoIntegrityResult{Status: VideoIntegrityCorrupt, Reason: "file is a Linux ELF binary masquerading as video"}
	case bytes.HasPrefix(head, []byte{0x4C, 0x00, 0x00, 0x00, 0x01, 0x14, 0x02, 0x00}):
		return VideoIntegrityResult{Status: VideoIntegrityCorrupt, Reason: "file is a Windows shortcut (.lnk) masquerading as video"}
	case bytes.HasPrefix(head, []byte("#!")):
		return VideoIntegrityResult{Status: VideoIntegrityCorrupt, Reason: "file is a shell script masquerading as video"}
	case bytes.HasPrefix(head, []byte("%PDF-")):
		return VideoIntegrityResult{Status: VideoIntegrityCorrupt, Reason: "file is a PDF document masquerading as video"}
	}

	// 4. Container-specific magic & structural checks
	lowExt := strings.ToLower(strings.TrimSpace(ext))
	switch lowExt {
	case ".mkv", ".webm", ".mka", ".mks":
		if !bytes.HasPrefix(head, []byte{0x1A, 0x45, 0xDF, 0xA3}) {
			return VideoIntegrityResult{Status: VideoIntegrityCorrupt, Reason: "missing EBML/Matroska header signature"}
		}
		probe := head[:min(len(head), 512)]
		if !bytes.Contains(probe, []byte("matroska")) && !bytes.Contains(probe, []byte("webm")) {
			return VideoIntegrityResult{Status: VideoIntegrityCorrupt, Reason: "EBML header missing matroska/webm DocType"}
		}
		if reason := checkEBMLSegmentTruncation(head, size); reason != "" {
			return VideoIntegrityResult{Status: VideoIntegrityCorrupt, Reason: reason}
		}

	case ".mp4", ".m4v", ".mov":
		if reason := checkISOBMFFBoxes(ra, size); reason != "" {
			return VideoIntegrityResult{Status: VideoIntegrityCorrupt, Reason: reason}
		}

	case ".avi":
		if len(head) < 12 || !bytes.HasPrefix(head, []byte("RIFF")) || string(head[8:12]) != "AVI " {
			return VideoIntegrityResult{Status: VideoIntegrityCorrupt, Reason: "invalid AVI RIFF header"}
		}

	case ".ts", ".m2ts":
		if !looksLikeMPEGTS(head) {
			return VideoIntegrityResult{Status: VideoIntegrityCorrupt, Reason: "missing MPEG-TS sync bytes"}
		}
	}

	return VideoIntegrityResult{Status: VideoIntegrityOK}
}

func sniffMasqueradeOnly(head []byte) VideoIntegrityResult {
	trimmed := bytes.TrimLeft(head[:min(len(head), 64)], " \t\r\n\xef\xbb\xbf")
	if len(trimmed) > 0 {
		switch {
		case trimmed[0] == '<':
			return VideoIntegrityResult{Status: VideoIntegrityCorrupt, Reason: "file starts with HTML/XML markup instead of video data"}
		case trimmed[0] == '{' || trimmed[0] == '[':
			return VideoIntegrityResult{Status: VideoIntegrityCorrupt, Reason: "file starts with JSON text instead of video data"}
		}
	}
	switch {
	case bytes.HasPrefix(head, []byte("PK\x03\x04")), bytes.HasPrefix(head, []byte("PK\x07\x08")):
		return VideoIntegrityResult{Status: VideoIntegrityCorrupt, Reason: "file is a ZIP archive renamed with a video extension"}
	case bytes.HasPrefix(head, []byte("Rar!\x1a\x07")):
		return VideoIntegrityResult{Status: VideoIntegrityCorrupt, Reason: "file is a RAR archive renamed with a video extension"}
	case bytes.HasPrefix(head, []byte{0x37, 0x7A, 0xBC, 0xAF, 0x27, 0x1C}):
		return VideoIntegrityResult{Status: VideoIntegrityCorrupt, Reason: "file is a 7z archive renamed with a video extension"}
	case bytes.HasPrefix(head, []byte{0x1F, 0x8B, 0x08}):
		return VideoIntegrityResult{Status: VideoIntegrityCorrupt, Reason: "file is a gzip archive renamed with a video extension"}
	case bytes.HasPrefix(head, []byte("MZ")):
		return VideoIntegrityResult{Status: VideoIntegrityCorrupt, Reason: "file is a Windows executable masquerading as video"}
	case bytes.HasPrefix(head, []byte{0x7F, 'E', 'L', 'F'}):
		return VideoIntegrityResult{Status: VideoIntegrityCorrupt, Reason: "file is a Linux ELF binary masquerading as video"}
	case bytes.HasPrefix(head, []byte{0x4C, 0x00, 0x00, 0x00, 0x01, 0x14, 0x02, 0x00}):
		return VideoIntegrityResult{Status: VideoIntegrityCorrupt, Reason: "file is a Windows shortcut (.lnk) masquerading as video"}
	case bytes.HasPrefix(head, []byte("#!")):
		return VideoIntegrityResult{Status: VideoIntegrityCorrupt, Reason: "file is a shell script masquerading as video"}
	case bytes.HasPrefix(head, []byte("%PDF-")):
		return VideoIntegrityResult{Status: VideoIntegrityCorrupt, Reason: "file is a PDF document masquerading as video"}
	}
	return VideoIntegrityResult{Status: VideoIntegrityOK}
}

func allZeroBytes(b []byte) bool {
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return len(b) > 0
}

// checkEBMLSegmentTruncation checks if the Matroska Segment element (18 53 80 67) declares a known size
// larger than the actual file length. Unknown-size (all-1s VINT) segments are allowed.
func checkEBMLSegmentTruncation(head []byte, fileSize int64) string {
	idx := bytes.Index(head, []byte{0x18, 0x53, 0x80, 0x67})
	if idx < 0 || idx+5 >= len(head) {
		return ""
	}
	val, width, unknown := readEBMLVint(head[idx+4:])
	if width == 0 || unknown {
		return ""
	}
	if fileSize < 0 {
		return ""
	}
	segEnd := uint64(idx+4+width) + val
	if segEnd > uint64(fileSize)+1024 {
		return fmt.Sprintf("MKV segment declares %d bytes but file is only %d bytes (truncated)", segEnd, fileSize)
	}
	return ""
}

func readEBMLVint(b []byte) (val uint64, width int, unknown bool) {
	if len(b) == 0 || b[0] == 0 {
		return 0, 0, false
	}
	first := b[0]
	mask := byte(0x80)
	width = 1
	for width <= 8 && (first&mask) == 0 {
		mask >>= 1
		width++
	}
	if width > 8 || width > len(b) {
		return 0, 0, false
	}
	val = uint64(first & (mask - 1))
	allOnes := uint64(mask - 1)
	for i := 1; i < width; i++ {
		val = (val << 8) | uint64(b[i])
		allOnes = (allOnes << 8) | 0xFF
	}
	return val, width, val == allOnes
}

// checkISOBMFFBoxes walks up to 256 top-level MP4/MOV boxes using ReadAt, verifying valid box framing,
// no truncation past EOF, and that a `moov` metadata atom exists (supporting fragmented fMP4/styp streams).
func checkISOBMFFBoxes(ra io.ReaderAt, fileSize int64) string {
	var offset int64
	var hasMoov bool
	var header [16]byte
	validFirst := map[string]bool{
		"ftyp": true, "styp": true, "moov": true, "mdat": true, "free": true, "skip": true, "wide": true, "pnot": true,
	}

	for i := 0; i < 256 && offset < fileSize; i++ {
		rem := fileSize - offset
		if rem < 8 {
			return "truncated MP4/MOV trailing box header"
		}
		readLen := 16
		if rem < 16 {
			readLen = int(rem)
		}
		n, err := ra.ReadAt(header[:readLen], offset)
		if (err != nil && !errors.Is(err, io.EOF)) || n < 8 {
			return "unable to read MP4/MOV box header"
		}
		size32 := binary.BigEndian.Uint32(header[0:4])
		boxType := string(header[4:8])
		if i == 0 && !validFirst[boxType] {
			return fmt.Sprintf("invalid MP4/MOV leading box %q", boxType)
		}
		if boxType == "moov" {
			hasMoov = true
		}

		var boxSize int64
		switch size32 {
		case 0:
			// Extends to end of file
			boxSize = fileSize - offset
		case 1:
			if n < 16 {
				return "truncated 64-bit MP4/MOV box size"
			}
			s64 := binary.BigEndian.Uint64(header[8:16])
			if s64 < 16 || s64 > uint64(fileSize-offset) {
				return fmt.Sprintf("MP4/MOV %q box extends past end of file (truncated)", boxType)
			}
			boxSize = int64(s64)
		default:
			if size32 < 8 {
				return fmt.Sprintf("invalid MP4/MOV %q box size %d", boxType, size32)
			}
			boxSize = int64(size32)
		}
		if offset+boxSize > fileSize {
			return fmt.Sprintf("MP4/MOV %q box declares %d bytes past EOF (truncated)", boxType, offset+boxSize-fileSize)
		}
		offset += boxSize
	}
	if !hasMoov {
		return "MP4/MOV is missing moov atom (truncated or unfinalized)"
	}
	return ""
}

func looksLikeMPEGTS(head []byte) bool {
	if len(head) >= 188*2 && head[0] == 0x47 && head[188] == 0x47 {
		return true
	}
	if len(head) >= 192*2+4 && head[4] == 0x47 && head[196] == 0x47 {
		return true
	}
	return false
}

// ArchiveInspection describes pure-Go header inspection of a RAR4, RAR5, ZIP, or 7z archive.
type ArchiveInspection struct {
	Format          string // rar5 | rar4 | zip | 7z | unknown
	Encrypted       bool
	LikelyEncrypted bool
	Corrupt         bool
	Detail          string
}

// InspectArchiveFile inspects the headers of a RAR4, RAR5, ZIP, or 7z file without extracting anything.
func InspectArchiveFile(f *os.File, size int64) ArchiveInspection {
	if size < 16 {
		return ArchiveInspection{Format: "unknown", Corrupt: true, Detail: "archive is truncated (< 16 bytes)"}
	}
	var magic [16]byte
	n, err := f.ReadAt(magic[:], 0)
	if (err != nil && !errors.Is(err, io.EOF)) || n < 8 {
		return ArchiveInspection{Format: "unknown", Corrupt: true, Detail: "unable to read archive header"}
	}

	switch {
	case bytes.HasPrefix(magic[:n], []byte{0x52, 0x61, 0x72, 0x21, 0x1A, 0x07, 0x01, 0x00}):
		return inspectRAR5(f, size)
	case bytes.HasPrefix(magic[:n], []byte{0x52, 0x61, 0x72, 0x21, 0x1A, 0x07, 0x00}):
		return inspectRAR4(f, size)
	case bytes.HasPrefix(magic[:n], []byte("PK\x05\x06")):
		return ArchiveInspection{Format: "zip", Corrupt: true, Detail: "ZIP archive is empty (no entries)"}
	case bytes.HasPrefix(magic[:n], []byte("PK\x03\x04")), bytes.HasPrefix(magic[:n], []byte("PK\x07\x08")):
		lowName := strings.ToLower(f.Name())
		isSplit := bytes.HasPrefix(magic[:n], []byte("PK\x07\x08")) ||
			reZIPVolumeExt.MatchString(filepath.Ext(lowName)) ||
			strings.HasSuffix(lowName, ".zip.001") ||
			strings.HasSuffix(lowName, ".001")
		return inspectZIP(f, size, isSplit)
	case bytes.HasPrefix(magic[:n], []byte{0x37, 0x7A, 0xBC, 0xAF, 0x27, 0x1C}):
		lowName := strings.ToLower(f.Name())
		isSplit := reSplit7z.MatchString(lowName) || strings.HasSuffix(lowName, ".001")
		return inspect7z(f, size, isSplit)
	default:
		return ArchiveInspection{Format: "unknown", Detail: "unrecognized archive header"}
	}
}

func readRAR5Vint(b []byte) (val uint64, n int) {
	for i := 0; i < len(b) && i < 10; i++ {
		if i == 9 && b[i] > 1 {
			return 0, 0
		}
		val |= uint64(b[i]&0x7F) << (7 * i)
		if (b[i] & 0x80) == 0 {
			return val, i + 1
		}
	}
	return 0, 0
}

// inspectRAR5 walks up to 32 RAR5 headers (capped at 1 MiB of header bytes read, seeking past
// multi-GB file payloads via ReadAt) to detect archive-level encryption (type 4), file-level
// encryption, truncated leading headers, or corrupted header CRC32 checksums.
func inspectRAR5(ra io.ReaderAt, fileSize int64) ArchiveInspection {
	res := ArchiveInspection{Format: "rar5"}
	offset := int64(8) // skip 8-byte RAR5 signature
	if offset+7 > fileSize {
		res.Corrupt = true
		res.Detail = "RAR5 leading header is truncated"
		return res
	}
	buf := make([]byte, 4096)
	var headerBytesRead int64

	for hdr := 0; hdr < 32 && offset < fileSize && headerBytesRead < (1<<20); hdr++ {
		if offset+7 > fileSize {
			break
		}
		n, err := ra.ReadAt(buf, offset)
		if (err != nil && !errors.Is(err, io.EOF)) || n < 7 {
			if hdr == 0 {
				res.Corrupt = true
				res.Detail = "RAR5 leading header is unreadable or truncated"
			}
			break
		}
		headerBytesRead += int64(n)
		storedCRC := binary.LittleEndian.Uint32(buf[0:4])
		pos := 4 // skip CRC32
		hdrSize, w := readRAR5Vint(buf[pos:n])
		if w == 0 || hdrSize == 0 || hdrSize > (1<<20) {
			if hdr == 0 {
				res.Corrupt = true
				res.Detail = "RAR5 leading header has invalid size"
			}
			break
		}
		hdrStart := pos + w
		hdrEnd := hdrStart + int(hdrSize)
		if offset+int64(hdrEnd) > fileSize {
			if hdr == 0 {
				res.Corrupt = true
				res.Detail = "RAR5 leading header extends past EOF (truncated)"
			}
			break
		}
		var h []byte
		if hdrEnd > n {
			// Re-read exact header slice if larger than 4 KiB
			exact := make([]byte, hdrSize)
			en, eerr := ra.ReadAt(exact, offset+int64(hdrStart))
			if (eerr != nil && !errors.Is(eerr, io.EOF)) || en < int(hdrSize) {
				if hdr == 0 {
					res.Corrupt = true
					res.Detail = "RAR5 leading header is truncated"
				}
				break
			}
			headerBytesRead += int64(en)
			h = exact
		} else {
			h = buf[hdrStart:hdrEnd]
		}
		if storedCRC != 0 {
			crc := crc32.NewIEEE()
			_, _ = crc.Write(buf[pos:hdrStart])
			_, _ = crc.Write(h)
			if crc.Sum32() != storedCRC {
				res.Corrupt = true
				res.Detail = "RAR5 header CRC32 mismatch (corrupt archive)"
				return res
			}
		}
		encrypted, stop, nextOff := parseRAR5HeaderBody(h, offset+int64(hdrEnd))
		if encrypted {
			res.Encrypted = true
			res.Detail = "RAR5 archive is password-protected"
			return res
		}
		if stop {
			break
		}
		offset = nextOff
	}
	return res
}

func parseRAR5HeaderBody(h []byte, headerEndOffset int64) (encrypted bool, stop bool, nextOffset int64) {
	pos := 0
	hdrType, w := readRAR5Vint(h[pos:])
	if w == 0 {
		return false, true, headerEndOffset
	}
	pos += w
	hdrFlags, w := readRAR5Vint(h[pos:])
	if w == 0 {
		return false, true, headerEndOffset
	}
	pos += w

	// Header type 4 = Archive Encryption Header (entire archive headers are encrypted)
	if hdrType == 4 {
		return true, true, headerEndOffset
	}

	var extraSize, dataSize uint64
	if (hdrFlags & 0x01) != 0 {
		extraSize, w = readRAR5Vint(h[pos:])
		if w == 0 {
			return false, true, headerEndOffset
		}
		pos += w
	}
	if (hdrFlags & 0x02) != 0 {
		dataSize, w = readRAR5Vint(h[pos:])
		if w == 0 {
			return false, true, headerEndOffset
		}
		pos += w
	}

	// Header type 2 = File header; check extra area at end of header for record type 0x01 (File Encryption)
	if hdrType == 2 && extraSize > 0 && extraSize <= uint64(len(h)) {
		extra := h[len(h)-int(extraSize):]
		ep := 0
		for ep < len(extra) {
			recSize, rw := readRAR5Vint(extra[ep:])
			if rw == 0 || recSize == 0 {
				break
			}
			ep += rw
			if recSize > uint64(len(extra)-ep) {
				break
			}
			recEnd := ep + int(recSize)
			recType, tw := readRAR5Vint(extra[ep:recEnd])
			if tw > 0 && recType == 0x01 {
				return true, true, headerEndOffset
			}
			ep = recEnd
		}
	}

	// Header type 5 = End of Archive
	if hdrType == 5 {
		return false, true, headerEndOffset
	}
	if dataSize > (1 << 50) {
		return false, true, headerEndOffset
	}
	return false, false, headerEndOffset + int64(dataSize)
}

// inspectRAR4 checks RAR4 main header (0x73, flag 0x0080) and file headers (0x74, flag 0x0004),
// including 64-bit LHD_LARGE (0x0100) HIGH_PACK_SIZE so >4 GiB movie entries walk accurately.
func inspectRAR4(ra io.ReaderAt, fileSize int64) ArchiveInspection {
	res := ArchiveInspection{Format: "rar4"}
	offset := int64(7) // skip 7-byte RAR4 marker
	var hdr [40]byte

	for i := 0; i < 64 && offset+7 <= fileSize; i++ {
		readLen := len(hdr)
		if fileSize-offset < int64(readLen) {
			readLen = int(fileSize - offset)
		}
		n, err := ra.ReadAt(hdr[:readLen], offset)
		if (err != nil && !errors.Is(err, io.EOF)) || n < 7 {
			break
		}
		blockType := hdr[2]
		flags := binary.LittleEndian.Uint16(hdr[3:5])
		hdrSize := int64(binary.LittleEndian.Uint16(hdr[5:7]))
		if hdrSize < 7 {
			break
		}
		if blockType == 0x73 && (flags&0x0080) != 0 {
			res.Encrypted = true
			res.Detail = "RAR4 archive headers are password-protected"
			return res
		}
		if blockType == 0x74 && (flags&0x0004) != 0 {
			res.Encrypted = true
			res.Detail = "RAR4 file entry is password-protected"
			return res
		}
		var addSize uint64
		if (flags&0x8000) != 0 && n >= 11 {
			addSize = uint64(binary.LittleEndian.Uint32(hdr[7:11]))
			// RAR4 LHD_LARGE (0x0100) stores HIGH_PACK_SIZE (uint32) at offset 32 of a file header (0x74).
			if blockType == 0x74 && (flags&0x0100) != 0 && hdrSize >= 36 && n >= 36 {
				highPack := uint64(binary.LittleEndian.Uint32(hdr[32:36]))
				addSize |= highPack << 32
			}
		}
		if addSize > (1 << 50) {
			break
		}
		next := offset + hdrSize + int64(addSize)
		if next <= offset {
			break
		}
		offset = next
	}
	return res
}

const (
	maxZIPCentralDirBytes   = 4 << 20
	maxZIPCentralDirEntries = 4096
)

var errZIPTableTooLarge = errors.New("zip file table is larger than declared")

// zipTableReader stops archive/zip once it has read more than an accepted file table needs.
// The sizes a ZIP declares for its table can be false, and every record found is kept in memory.
type zipTableReader struct {
	ra   io.ReaderAt
	left int64
}

func (z *zipTableReader) ReadAt(p []byte, off int64) (int, error) {
	if int64(len(p)) > z.left {
		return 0, errZIPTableTooLarge
	}
	z.left -= int64(len(p))
	n, err := z.ra.ReadAt(p, off)
	// This closing record declares the entry count archive/zip reserves memory for.
	if n == 56 && string(p[:4]) == "PK\x06\x06" && binary.LittleEndian.Uint64(p[32:40]) > maxZIPCentralDirEntries {
		return 0, errZIPTableTooLarge
	}
	return n, err
}

func inspectZIP(ra io.ReaderAt, fileSize int64, isSplitVolume bool) ArchiveInspection {
	res := ArchiveInspection{Format: "zip"}
	// Inspect the leading Local File Header first so encrypted split (.z01 / .zip.001) or
	// truncated ZIPs are still caught immediately even when EOCD lives in a later volume.
	var lfh [34]byte
	if n, err := ra.ReadAt(lfh[:], 0); (err == nil || errors.Is(err, io.EOF)) && n >= 14 {
		base := 0
		if bytes.HasPrefix(lfh[:n], []byte("PK\x07\x08")) {
			base = 4
		}
		if n >= base+10 && bytes.HasPrefix(lfh[base:n], []byte("PK\x03\x04")) {
			flags := binary.LittleEndian.Uint16(lfh[base+6 : base+8])
			method := binary.LittleEndian.Uint16(lfh[base+8 : base+10])
			if (flags&0x0001) != 0 || method == 99 {
				res.Encrypted = true
				res.Detail = "ZIP archive contains password-protected entries"
				return res
			}
		}
	}

	cdOff, cdSize, cdEntries, ok := locateZIPCentralDir(ra, fileSize)
	if !ok {
		if isSplitVolume {
			// Multi-volume split ZIPs store their central directory in the final volume.
			return res
		}
		res.Corrupt = true
		res.Detail = "ZIP central directory is unreadable or truncated"
		return res
	}
	if cdEntries == 0 && !isSplitVolume {
		res.Corrupt = true
		res.Detail = "ZIP archive is empty (no entries)"
		return res
	}
	// Bound central directory allocation before handing off to archive/zip.NewReader so a
	// crafted ZIP with a huge central directory cannot exhaust memory. For oversized directories,
	// walk up to 256 central-directory file headers directly with bounded ReadAt calls.
	if cdSize > maxZIPCentralDirBytes || cdEntries > maxZIPCentralDirEntries {
		if scanZIPCentralDirEncrypted(ra, fileSize, cdOff, cdSize, 256) {
			res.Encrypted = true
			res.Detail = "ZIP archive contains password-protected entries"
		}
		return res
	}

	// The extra 1 MiB covers the footers and read-ahead.
	zr, err := zip.NewReader(&zipTableReader{ra: ra, left: maxZIPCentralDirBytes + 1<<20}, fileSize)
	if err != nil {
		if isSplitVolume {
			// Multi-volume split ZIPs store their central directory in the final volume.
			return res
		}
		res.Corrupt = true
		res.Detail = "ZIP central directory is unreadable or truncated"
		return res
	}
	if len(zr.File) == 0 && !isSplitVolume {
		res.Corrupt = true
		res.Detail = "ZIP archive is empty (no entries)"
		return res
	}
	for i, f := range zr.File {
		if i > 256 {
			break
		}
		if (f.Flags&0x1) != 0 || f.Method == 99 {
			res.Encrypted = true
			res.Detail = "ZIP archive contains password-protected entries"
			return res
		}
	}
	return res
}

// locateZIPCentralDir scans the tail of a ZIP file (up to 64 KiB + 22 bytes) for the
// End-of-Central-Directory record and optional ZIP64 EOCD record so callers can enforce
// strict size/entry caps before invoking archive/zip.NewReader.
func locateZIPCentralDir(ra io.ReaderAt, fileSize int64) (cdOffset, cdSize, totalEntries int64, ok bool) {
	const (
		eocdMinLen   = 22
		eocdMaxTail  = 65535 + eocdMinLen
		eocdSig      = 0x06054b50
		zip64LocSig  = 0x07064b50
		zip64EOCDSig = 0x06064b50
		zip64LocLen  = 20
		zip64MinLen  = 56
	)
	if fileSize < eocdMinLen {
		return 0, 0, 0, false
	}
	tailLen := int64(eocdMaxTail)
	if fileSize < tailLen {
		tailLen = fileSize
	}
	tailStart := fileSize - tailLen
	buf := make([]byte, tailLen)
	n, err := ra.ReadAt(buf, tailStart)
	if err != nil && !errors.Is(err, io.EOF) {
		return 0, 0, 0, false
	}
	buf = buf[:n]
	if len(buf) < eocdMinLen {
		return 0, 0, 0, false
	}

	eocdIdx := -1
	for i := len(buf) - eocdMinLen; i >= 0; i-- {
		if binary.LittleEndian.Uint32(buf[i:i+4]) != eocdSig {
			continue
		}
		commentLen := int(binary.LittleEndian.Uint16(buf[i+20 : i+22]))
		if i+eocdMinLen+commentLen == len(buf) {
			eocdIdx = i
			break
		}
	}
	if eocdIdx < 0 {
		return 0, 0, 0, false
	}

	entries16 := binary.LittleEndian.Uint16(buf[eocdIdx+10 : eocdIdx+12])
	size32 := binary.LittleEndian.Uint32(buf[eocdIdx+12 : eocdIdx+16])
	off32 := binary.LittleEndian.Uint32(buf[eocdIdx+16 : eocdIdx+20])

	totalEntries = int64(entries16)
	cdSize = int64(size32)
	cdOffset = int64(off32)

	if entries16 == 0xffff || size32 == 0xffffffff || off32 == 0xffffffff {
		eocdAbs := tailStart + int64(eocdIdx)
		if eocdAbs >= zip64LocLen {
			var loc [zip64LocLen]byte
			if ln, lerr := ra.ReadAt(loc[:], eocdAbs-zip64LocLen); (lerr == nil || errors.Is(lerr, io.EOF)) && ln == zip64LocLen && binary.LittleEndian.Uint32(loc[0:4]) == zip64LocSig {
				z64Off := int64(binary.LittleEndian.Uint64(loc[8:16]))
				if z64Off >= 0 && z64Off+zip64MinLen <= fileSize {
					var rec [zip64MinLen]byte
					if rn, rerr := ra.ReadAt(rec[:], z64Off); (rerr == nil || errors.Is(rerr, io.EOF)) && rn == zip64MinLen && binary.LittleEndian.Uint32(rec[0:4]) == zip64EOCDSig {
						entries64 := binary.LittleEndian.Uint64(rec[32:40])
						size64 := binary.LittleEndian.Uint64(rec[40:48])
						off64 := binary.LittleEndian.Uint64(rec[48:56])
						if entries64 <= math.MaxInt64 {
							totalEntries = int64(entries64)
						} else {
							totalEntries = math.MaxInt64
						}
						if size64 <= math.MaxInt64 {
							cdSize = int64(size64)
						} else {
							cdSize = math.MaxInt64
						}
						if off64 <= math.MaxInt64 {
							cdOffset = int64(off64)
						}
					}
				}
			}
		}
	}
	return cdOffset, cdSize, totalEntries, true
}

// scanZIPCentralDirEncrypted walks at most maxEntries central-directory headers sequentially
// via bounded 46-byte ReadAt calls to check ZIP encryption bits without allocating the whole directory.
func scanZIPCentralDirEncrypted(ra io.ReaderAt, fileSize, cdOffset, cdSize int64, maxEntries int) bool {
	const (
		cdFileSig = 0x02014b50
		cdHdrLen  = 46
	)
	if cdOffset < 0 || cdSize <= 0 || cdOffset >= fileSize {
		return false
	}
	end := cdOffset + cdSize
	if end > fileSize || end < cdOffset {
		end = fileSize
	}
	pos := cdOffset
	var hdr [cdHdrLen]byte
	for i := 0; i < maxEntries && pos+cdHdrLen <= end; i++ {
		n, err := ra.ReadAt(hdr[:], pos)
		if (err != nil && !errors.Is(err, io.EOF)) || n < cdHdrLen {
			return false
		}
		if binary.LittleEndian.Uint32(hdr[0:4]) != cdFileSig {
			return false
		}
		flags := binary.LittleEndian.Uint16(hdr[8:10])
		method := binary.LittleEndian.Uint16(hdr[10:12])
		if (flags&0x1) != 0 || method == 99 {
			return true
		}
		nameLen := int64(binary.LittleEndian.Uint16(hdr[28:30]))
		extraLen := int64(binary.LittleEndian.Uint16(hdr[30:32]))
		commentLen := int64(binary.LittleEndian.Uint16(hdr[32:34]))
		step := int64(cdHdrLen) + nameLen + extraLen + commentLen
		if step <= cdHdrLen-1 {
			return false
		}
		pos += step
	}
	return false
}

// inspect7z checks the 7z signature header (32 bytes) and inspects NextHeader (capped at 1 MiB)
// for the 7z AES-256-SHA256 coder ID (06 F1 07 01).
// For multi-volume split archives (.7z.001 / .001), NextHeader legitimately lives in the final volume
// past this volume's EOF, so an out-of-volume NextHeader offset is not treated as corruption.
func inspect7z(ra io.ReaderAt, fileSize int64, isSplitVolume bool) ArchiveInspection {
	res := ArchiveInspection{Format: "7z"}
	if fileSize < 32 {
		res.Corrupt = true
		res.Detail = "7z header is truncated"
		return res
	}
	var hdr [32]byte
	if _, err := ra.ReadAt(hdr[:], 0); err != nil {
		res.Corrupt = true
		res.Detail = "unable to read 7z start header"
		return res
	}
	storedCRC := binary.LittleEndian.Uint32(hdr[8:12])
	if storedCRC != 0 && crc32.ChecksumIEEE(hdr[12:32]) != storedCRC {
		res.Corrupt = true
		res.Detail = "7z start header CRC32 mismatch (corrupt archive)"
		return res
	}
	nextOff := binary.LittleEndian.Uint64(hdr[12:20])
	nextSize := binary.LittleEndian.Uint64(hdr[20:28])
	rem := uint64(fileSize - 32)
	if nextOff > rem || nextSize > rem-nextOff {
		if isSplitVolume {
			return res
		}
		res.Corrupt = true
		res.Detail = "7z NextHeader points past EOF (truncated archive)"
		return res
	}
	start := int64(32 + nextOff)
	if nextSize == 0 {
		return res
	}
	readCap := nextSize
	if readCap > (1 << 20) {
		readCap = 1 << 20
	}
	block := make([]byte, readCap)
	n, err := ra.ReadAt(block, start)
	if (err != nil && !errors.Is(err, io.EOF)) || n == 0 {
		return res
	}
	if bytes.Contains(block[:n], []byte{0x06, 0xF1, 0x07, 0x01}) {
		res.LikelyEncrypted = true
		res.Encrypted = true
		res.Detail = "7z archive uses AES encryption (password-protected)"
	}
	return res
}
