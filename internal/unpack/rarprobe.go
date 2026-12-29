package unpack

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"io"
	"os"
)

var (
	rar4Signature = []byte{'R', 'a', 'r', '!', 0x1a, 0x07, 0x00}
	rar5Signature = []byte{'R', 'a', 'r', '!', 0x1a, 0x07, 0x01, 0x00}
	sevenZipMagic = []byte{'7', 'z', 0xbc, 0xaf, 0x27, 0x1c}
	zipMagic      = []byte{'P', 'K', 0x03, 0x04}
)

// rarInfo is what can be learned about one RAR volume without a password.
type rarInfo struct {
	Version         int  // 4 or 5
	MultiVolume     bool // the file is one volume of a set
	VolumeNumber    int  // zero-based position in the set, -1 when not recorded
	HeaderEncrypted bool // headers are encrypted, so little else is readable
	EndKnown        bool // the end-of-archive record was found and understood
	MoreVolumes     bool // the end-of-archive record says another volume follows
}

// sniffFormat returns "rar", "7z", "zip" or "" from the first bytes of path.
func sniffFormat(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	var head [8]byte
	n, _ := io.ReadFull(f, head[:])
	b := head[:n]
	switch {
	case bytes.HasPrefix(b, rar5Signature), bytes.HasPrefix(b, rar4Signature):
		return "rar"
	case bytes.HasPrefix(b, sevenZipMagic):
		return "7z"
	case bytes.HasPrefix(b, zipMagic):
		return "zip"
	}
	return ""
}

// probeRAR reads the unencrypted framing of a RAR volume. ok is false when the
// file does not start with a RAR signature.
func probeRAR(path string) (info rarInfo, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return info, false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return info, false
	}
	head := make([]byte, 64)
	n, _ := io.ReadFull(f, head)
	head = head[:n]
	info.VolumeNumber = -1
	switch {
	case bytes.HasPrefix(head, rar5Signature):
		info.Version = 5
		probeRAR5Head(head[len(rar5Signature):], &info)
	case bytes.HasPrefix(head, rar4Signature):
		info.Version = 4
		probeRAR4Head(head[len(rar4Signature):], &info)
	default:
		return info, false
	}
	if info.HeaderEncrypted {
		return info, true
	}
	tailLen := int64(rarTailProbe)
	if st.Size() < tailLen {
		tailLen = st.Size()
	}
	tail := make([]byte, tailLen)
	if _, err := f.ReadAt(tail, st.Size()-tailLen); err != nil {
		return info, true
	}
	if info.Version == 5 {
		probeRAR5Tail(tail, &info)
	} else {
		probeRAR4Tail(tail, &info)
	}
	return info, true
}

// readVint decodes a RAR5 variable-length integer and returns the bytes used,
// or 0 when b does not hold a complete value.
func readVint(b []byte) (uint64, int) {
	var v uint64
	for i := 0; i < len(b) && i < 10; i++ {
		v |= uint64(b[i]&0x7f) << (7 * uint(i))
		if b[i]&0x80 == 0 {
			return v, i + 1
		}
	}
	return 0, 0
}

func probeRAR5Head(b []byte, info *rarInfo) {
	if len(b) < 7 {
		return
	}
	b = b[4:] // header CRC
	fields := make([]uint64, 0, 6)
	for len(fields) < 6 {
		v, n := readVint(b)
		if n == 0 {
			break
		}
		fields = append(fields, v)
		b = b[n:]
	}
	// fields: size, type, header flags, then optional extra-area size, then type-specific values.
	if len(fields) < 3 {
		return
	}
	next := 3
	if fields[2]&0x0001 != 0 {
		next++
	}
	switch fields[1] {
	case 4:
		info.HeaderEncrypted = true
	case 1:
		if len(fields) <= next {
			return
		}
		arcFlags := fields[next]
		info.MultiVolume = arcFlags&0x0001 != 0
		if info.MultiVolume {
			info.VolumeNumber = 0
			if arcFlags&0x0002 != 0 && len(fields) > next+1 {
				info.VolumeNumber = int(min(fields[next+1], maxVolumes))
			}
		}
	}
}

func probeRAR4Head(b []byte, info *rarInfo) {
	if len(b) < 7 || b[2] != 0x73 {
		return
	}
	flags := binary.LittleEndian.Uint16(b[3:5])
	info.MultiVolume = flags&0x0001 != 0
	info.HeaderEncrypted = flags&0x0080 != 0
	if info.MultiVolume && flags&0x0100 != 0 {
		info.VolumeNumber = 0
	}
}

// rarTailProbe is how much of a volume's end is read to find its
// end-of-archive record, allowing for zero padding after it.
const rarTailProbe = 4096

// probeRAR5Tail reads the eight-byte end-of-archive record of an unencrypted
// RAR5 volume. A volume that is not the last may be padded with zeros to its
// nominal size, and the record itself ends in a zero byte on the last
// volume, so the record is looked for at the end and at both positions the
// padding allows, and accepted only when its checksum matches.
func probeRAR5Tail(tail []byte, info *rarInfo) {
	unpadded := len(bytes.TrimRight(tail, "\x00"))
	for _, end := range []int{len(tail), unpadded, unpadded + 1} {
		if end < 8 || end > len(tail) {
			continue
		}
		rec := tail[end-8 : end]
		if rec[4] != 3 || rec[5] != 5 || crc32.ChecksumIEEE(rec[4:]) != binary.LittleEndian.Uint32(rec[:4]) {
			continue
		}
		info.EndKnown = true
		info.MoreVolumes = rec[7]&0x01 != 0
		return
	}
}

// rarEdges is the first and last file entry recorded in one RAR volume. A volume
// continues the previous one when its first entry carries on the previous
// volume's last entry under the same name.
type rarEdges struct {
	ok        bool
	first     string
	last      string
	firstCont bool // the first entry's data started in the previous volume
	lastCont  bool // the last entry's data goes on in the next volume
}

const (
	rarMaxHeader = 1 << 20
	rarMaxBlocks = 1 << 16
)

func (e *rarEdges) add(name string, splitBefore, splitAfter bool) {
	if !e.ok {
		e.ok, e.first, e.firstCont = true, name, splitBefore
	}
	e.last, e.lastCont = name, splitAfter
}

// probeRAREdges walks the unencrypted headers of a RAR volume. ok is false when
// no file entry could be read, such as when the headers are encrypted.
func probeRAREdges(path string, version int) rarEdges {
	var e rarEdges
	f, err := os.Open(path)
	if err != nil {
		return e
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return e
	}
	if version == 5 {
		walkRAR5(f, st.Size(), &e)
	} else {
		walkRAR4(f, st.Size(), &e)
	}
	return e
}

// vintAt decodes a RAR5 variable-length integer at b[*pos] and advances pos.
func vintAt(b []byte, pos *int) (uint64, bool) {
	if *pos >= len(b) {
		return 0, false
	}
	v, n := readVint(b[*pos:])
	if n == 0 {
		return 0, false
	}
	*pos += n
	return v, true
}

func walkRAR5(f *os.File, size int64, e *rarEdges) {
	off := int64(len(rar5Signature))
	for i := 0; i < rarMaxBlocks && off < size; i++ {
		var lead [14]byte
		n, _ := f.ReadAt(lead[:], off)
		if n < 5 {
			return
		}
		hsize, k := readVint(lead[4:n])
		if k == 0 || hsize == 0 || hsize > rarMaxHeader || off+4+int64(k)+int64(hsize) > size {
			return
		}
		hdr := make([]byte, hsize)
		if _, err := f.ReadAt(hdr, off+4+int64(k)); err != nil {
			return
		}
		pos := 0
		typ, ok1 := vintAt(hdr, &pos)
		flags, ok2 := vintAt(hdr, &pos)
		if !ok1 || !ok2 {
			return
		}
		if flags&0x0001 != 0 {
			if _, ok := vintAt(hdr, &pos); !ok {
				return
			}
		}
		var dataSize uint64
		if flags&0x0002 != 0 {
			var ok bool
			if dataSize, ok = vintAt(hdr, &pos); !ok {
				return
			}
		}
		switch typ {
		case 4, 5: // encryption header, end of archive
			return
		case 2:
			fileFlags, ok := vintAt(hdr, &pos)
			_, ok1 := vintAt(hdr, &pos) // unpacked size
			_, ok2 := vintAt(hdr, &pos) // attributes
			if !ok || !ok1 || !ok2 {
				return
			}
			if fileFlags&0x0002 != 0 {
				pos += 4
			}
			if fileFlags&0x0004 != 0 {
				pos += 4
			}
			_, ok1 = vintAt(hdr, &pos) // compression
			_, ok2 = vintAt(hdr, &pos) // host system
			nameLen, ok3 := vintAt(hdr, &pos)
			if !ok1 || !ok2 || !ok3 || uint64(len(hdr)-pos) < nameLen {
				return
			}
			e.add(string(hdr[pos:pos+int(nameLen)]), flags&0x0008 != 0, flags&0x0010 != 0)
		}
		next := off + 4 + int64(k) + int64(hsize) + int64(dataSize)
		if dataSize > uint64(size) || next <= off {
			return
		}
		off = next
	}
}

func walkRAR4(f *os.File, size int64, e *rarEdges) {
	off := int64(len(rar4Signature))
	for i := 0; i < rarMaxBlocks && off+7 <= size; i++ {
		var head [7]byte
		if _, err := f.ReadAt(head[:], off); err != nil {
			return
		}
		typ := head[2]
		flags := binary.LittleEndian.Uint16(head[3:5])
		hsize := int64(binary.LittleEndian.Uint16(head[5:7]))
		if hsize < 7 || off+hsize > size {
			return
		}
		if typ == 0x73 && flags&0x0080 != 0 {
			return // encrypted headers
		}
		if typ == 0x7b {
			return
		}
		var add int64
		if typ == 0x74 {
			if hsize < 32 {
				return
			}
			hdr := make([]byte, hsize)
			if _, err := f.ReadAt(hdr, off); err != nil {
				return
			}
			add = int64(binary.LittleEndian.Uint32(hdr[7:11]))
			nameAt := 32
			if flags&0x0100 != 0 {
				if hsize < 40 {
					return
				}
				add |= int64(binary.LittleEndian.Uint32(hdr[32:36])) << 32
				nameAt += 8
			}
			nameLen := int(binary.LittleEndian.Uint16(hdr[26:28]))
			if nameAt+nameLen > len(hdr) {
				return
			}
			name := hdr[nameAt : nameAt+nameLen]
			if flags&0x0200 != 0 {
				// Unicode names follow the plain name after a zero byte.
				if z := bytes.IndexByte(name, 0); z >= 0 {
					name = name[:z]
				}
			}
			e.add(string(name), flags&0x0001 != 0, flags&0x0002 != 0)
		} else if flags&0x8000 != 0 {
			var b [4]byte
			if _, err := f.ReadAt(b[:], off+7); err != nil {
				return
			}
			add = int64(binary.LittleEndian.Uint32(b[:]))
		}
		next := off + hsize + add
		if add < 0 || next <= off {
			return
		}
		off = next
	}
}

// probeRAR4Tail finds the end-of-archive block at the end of a RAR4 volume.
// Its length depends on which optional fields are present, so each possible
// length is tried and accepted only when the block checksum matches.
func probeRAR4Tail(tail []byte, info *rarInfo) {
	for size := 7; size <= 20 && size <= len(tail); size++ {
		rec := tail[len(tail)-size:]
		if rec[2] != 0x7b || int(binary.LittleEndian.Uint16(rec[5:7])) != size {
			continue
		}
		if uint16(crc32.ChecksumIEEE(rec[2:])) != binary.LittleEndian.Uint16(rec[:2]) {
			continue
		}
		flags := binary.LittleEndian.Uint16(rec[3:5])
		info.EndKnown = true
		info.MoreVolumes = flags&0x0001 != 0
		off := 7
		if flags&0x0002 != 0 {
			off += 4
		}
		if flags&0x0008 != 0 && off+2 <= size {
			info.VolumeNumber = int(binary.LittleEndian.Uint16(rec[off : off+2]))
		}
		return
	}
}

// RARStreamEntry describes one file slice inside an unencrypted RAR4 or RAR5 volume with the
// exact byte offset where its payload begins, enabling direct zero-extraction streaming for
// Store-mode (-m0) archives.
type RARStreamEntry struct {
	Name         string
	DataOffset   int64
	PackedSize   int64
	UnpackedSize int64
	StoreMode    bool
	Encrypted    bool
	SplitBefore  bool
	SplitAfter   bool
}

// RARStreamVolume summarizes one probed RAR volume for direct streaming.
type RARStreamVolume struct {
	Version         int // 0 (not RAR), 4, or 5
	MultiVolume     bool
	VolumeNumber    int // -1 when not declared
	HeaderEncrypted bool
	Entries         []RARStreamEntry
}

// ProbeRARStreamEntries parses unencrypted RAR4 or RAR5 file headers directly from r without
// extracting any data. It exposes exact payload offsets and Store-mode (-m0) status so callers
// can stream uncompressed RAR archives in place and immediately reject compressed/encrypted ones.
func ProbeRARStreamEntries(r io.ReaderAt, size int64) RARStreamVolume {
	var out RARStreamVolume
	out.VolumeNumber = -1
	if r == nil || size < 14 {
		return out
	}
	var head [64]byte
	n, _ := r.ReadAt(head[:], 0)
	if n < 14 {
		return out
	}
	switch {
	case bytes.HasPrefix(head[:n], rar5Signature):
		out.Version = 5
		var info rarInfo
		info.VolumeNumber = -1
		probeRAR5Head(head[len(rar5Signature):n], &info)
		out.MultiVolume = info.MultiVolume
		out.VolumeNumber = info.VolumeNumber
		out.HeaderEncrypted = info.HeaderEncrypted
		if !out.HeaderEncrypted {
			walkRAR5Stream(r, size, &out)
		}
	case bytes.HasPrefix(head[:n], rar4Signature):
		out.Version = 4
		var info rarInfo
		info.VolumeNumber = -1
		probeRAR4Head(head[len(rar4Signature):n], &info)
		out.MultiVolume = info.MultiVolume
		out.VolumeNumber = info.VolumeNumber
		out.HeaderEncrypted = info.HeaderEncrypted
		if !out.HeaderEncrypted {
			walkRAR4Stream(r, size, &out)
		}
	}
	return out
}

func walkRAR5Stream(r io.ReaderAt, size int64, out *RARStreamVolume) {
	off := int64(len(rar5Signature))
	for i := 0; i < rarMaxBlocks && off < size; i++ {
		var lead [14]byte
		n, _ := r.ReadAt(lead[:], off)
		if n < 5 {
			return
		}
		hsize, k := readVint(lead[4:n])
		if k == 0 || hsize == 0 || hsize > rarMaxHeader || off+4+int64(k)+int64(hsize) > size {
			return
		}
		hdr := make([]byte, hsize)
		if _, err := r.ReadAt(hdr, off+4+int64(k)); err != nil {
			return
		}
		pos := 0
		typ, ok1 := vintAt(hdr, &pos)
		flags, ok2 := vintAt(hdr, &pos)
		if !ok1 || !ok2 {
			return
		}
		var extraSize uint64
		if flags&0x0001 != 0 {
			var ok bool
			if extraSize, ok = vintAt(hdr, &pos); !ok {
				return
			}
		}
		var dataSize uint64
		if flags&0x0002 != 0 {
			var ok bool
			if dataSize, ok = vintAt(hdr, &pos); !ok {
				return
			}
		}
		dataOff := off + 4 + int64(k) + int64(hsize)
		switch typ {
		case 4:
			out.HeaderEncrypted = true
			return
		case 5:
			return
		case 2:
			fileFlags, ok := vintAt(hdr, &pos)
			unpacked, ok1 := vintAt(hdr, &pos)
			_, ok2 := vintAt(hdr, &pos) // attributes
			if !ok || !ok1 || !ok2 {
				return
			}
			if fileFlags&0x0002 != 0 {
				pos += 4 // mtime
			}
			if fileFlags&0x0004 != 0 {
				pos += 4 // CRC32
			}
			compInfo, ok1 := vintAt(hdr, &pos)
			_, ok2 = vintAt(hdr, &pos) // host OS
			nameLen, ok3 := vintAt(hdr, &pos)
			if !ok1 || !ok2 || !ok3 || pos < 0 || uint64(len(hdr)-pos) < nameLen {
				return
			}
			name := string(hdr[pos : pos+int(nameLen)])
			pos += int(nameLen)
			// Check RAR5 extra area for file encryption record (type 0x01).
			encrypted := false
			if extraSize > 0 && uint64(len(hdr)-pos) >= extraSize {
				ep := pos
				eEnd := pos + int(extraSize)
				for ep < eEnd {
					rSize, rok := vintAt(hdr[:eEnd], &ep)
					if !rok || rSize == 0 || uint64(eEnd-ep) < rSize {
						break
					}
					recEnd := ep + int(rSize)
					rType, tok := vintAt(hdr[:recEnd], &ep)
					if tok && rType == 0x01 {
						encrypted = true
						break
					}
					ep = recEnd
				}
			}
			// RAR5 compression info bits 7..9 hold compression method (0 = Store / uncompressed).
			method := (compInfo >> 7) & 0x07
			isDir := fileFlags&0x0001 != 0
			if !isDir {
				out.Entries = append(out.Entries, RARStreamEntry{
					Name:         name,
					DataOffset:   dataOff,
					PackedSize:   int64(dataSize),
					UnpackedSize: int64(unpacked),
					StoreMode:    method == 0 && !encrypted,
					Encrypted:    encrypted,
					SplitBefore:  flags&0x0008 != 0,
					SplitAfter:   flags&0x0010 != 0,
				})
			}
		}
		next := dataOff + int64(dataSize)
		if dataSize > uint64(size) || next <= off {
			return
		}
		off = next
	}
}

func walkRAR4Stream(r io.ReaderAt, size int64, out *RARStreamVolume) {
	off := int64(len(rar4Signature))
	for i := 0; i < rarMaxBlocks && off+7 <= size; i++ {
		var head [7]byte
		if _, err := r.ReadAt(head[:], off); err != nil {
			return
		}
		typ := head[2]
		flags := binary.LittleEndian.Uint16(head[3:5])
		hsize := int64(binary.LittleEndian.Uint16(head[5:7]))
		if hsize < 7 || off+hsize > size {
			return
		}
		if typ == 0x73 && flags&0x0080 != 0 {
			out.HeaderEncrypted = true
			return
		}
		if typ == 0x7b {
			return
		}
		var add int64
		if typ == 0x74 {
			if hsize < 32 {
				return
			}
			hdr := make([]byte, hsize)
			if _, err := r.ReadAt(hdr, off); err != nil {
				return
			}
			add = int64(binary.LittleEndian.Uint32(hdr[7:11]))
			unpacked := int64(binary.LittleEndian.Uint32(hdr[11:15]))
			nameAt := 32
			if flags&0x0100 != 0 {
				if hsize < 40 {
					return
				}
				add |= int64(binary.LittleEndian.Uint32(hdr[32:36])) << 32
				unpacked |= int64(binary.LittleEndian.Uint32(hdr[36:40])) << 32
				nameAt += 8
			}
			nameLen := int(binary.LittleEndian.Uint16(hdr[26:28]))
			if nameAt+nameLen > len(hdr) {
				return
			}
			name := hdr[nameAt : nameAt+nameLen]
			if flags&0x0200 != 0 {
				if z := bytes.IndexByte(name, 0); z >= 0 {
					name = name[:z]
				}
			}
			method := hdr[25] // 0x30 = Store (-m0)
			encrypted := flags&0x0004 != 0
			isDir := (flags & 0x00e0) == 0x00e0
			if !isDir {
				out.Entries = append(out.Entries, RARStreamEntry{
					Name:         string(name),
					DataOffset:   off + hsize,
					PackedSize:   add,
					UnpackedSize: unpacked,
					StoreMode:    method == 0x30 && !encrypted,
					Encrypted:    encrypted,
					SplitBefore:  flags&0x0001 != 0,
					SplitAfter:   flags&0x0002 != 0,
				})
			}
		} else if flags&0x8000 != 0 {
			var b [4]byte
			if _, err := r.ReadAt(b[:], off+7); err != nil {
				return
			}
			add = int64(binary.LittleEndian.Uint32(b[:]))
		}
		next := off + hsize + add
		if add < 0 || next <= off {
			return
		}
		off = next
	}
}
