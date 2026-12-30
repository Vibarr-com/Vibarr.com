package unpack

import (
	"bytes"
	"compress/bzip2"
	"compress/flate"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"hash/crc32"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf16"

	"github.com/bodgit/sevenzip"
	"github.com/ulikunitz/xz/lzma"
)

// multiFile presents consecutive volume files as one io.ReaderAt.
type multiFile struct {
	files  []*os.File
	starts []int64 // starts[i] is the offset of files[i]; one extra entry holds the total size
}

func openMultiFile(paths []string) (*multiFile, error) {
	m := &multiFile{starts: []int64{0}}
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			m.Close()
			return nil, err
		}
		st, err := f.Stat()
		if err != nil {
			f.Close()
			m.Close()
			return nil, err
		}
		m.files = append(m.files, f)
		m.starts = append(m.starts, m.starts[len(m.starts)-1]+st.Size())
	}
	return m, nil
}

func (m *multiFile) size() int64 { return m.starts[len(m.starts)-1] }

func (m *multiFile) Close() error {
	for _, f := range m.files {
		f.Close()
	}
	return nil
}

func (m *multiFile) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, fs.ErrInvalid
	}
	total := 0
	for len(p) > 0 {
		if off >= m.size() {
			return total, io.EOF
		}
		i := sort.Search(len(m.files), func(i int) bool { return m.starts[i+1] > off })
		chunk := p
		if room := m.starts[i+1] - off; int64(len(chunk)) > room {
			chunk = chunk[:room]
		}
		n, err := m.files[i].ReadAt(chunk, off-m.starts[i])
		total += n
		off += int64(n)
		p = p[n:]
		if err != nil && !(errors.Is(err, io.EOF) && n == len(chunk)) {
			return total, err
		}
	}
	return total, nil
}

func locateSevenZip(archivePath string) (*archive, error) {
	set, err := resolveSevenZipSet(archivePath)
	if err != nil {
		return nil, err
	}
	present := set.present()
	name := filepath.Base(archivePath)
	if len(present) > 0 {
		name = filepath.Base(present[0])
	}
	a := &archive{format: "7z", name: name, volumes: present, packed: set.totalSize()}
	a.open = func(password string) (source, error) { return openSevenZip(a.name, set, password) }
	a.incomplete = func() error {
		mf, err := openSevenZipVolumes(a.name, set)
		if err != nil {
			return err
		}
		return mf.Close()
	}
	return a, nil
}

// openSevenZipVolumes opens the volumes as one stream after checking that
// none is absent.
func openSevenZipVolumes(name string, set *volumeSet) (*multiFile, error) {
	if gap := set.firstGap(); gap >= 0 {
		return nil, &Error{Kind: KindMissingVolume, Archive: name, Volume: set.expect(gap)}
	}
	mf, err := openMultiFile(set.paths)
	if err != nil {
		return nil, classify(name, err)
	}
	if err := sevenZipComplete(name, set, mf); err != nil {
		mf.Close()
		return nil, err
	}
	return mf, nil
}

func openSevenZip(name string, set *volumeSet, password string) (source, error) {
	mf, err := openSevenZipVolumes(name, set)
	if err != nil {
		return nil, err
	}
	if err := checkSevenZipHeader(name, mf, password); err != nil {
		mf.Close()
		return nil, err
	}
	src := &sevenZipSource{name: name, mf: mf, password: password}
	r, err := newSevenZipReader(mf, password)
	if err != nil {
		mf.Close()
		return nil, src.mapErr(err, true)
	}
	if len(r.File) > maxSevenZipHeaderFiles {
		mf.Close()
		return nil, &Error{Kind: KindCorrupt, Archive: name, Detail: fmt.Sprintf("7z header declares %d files (exceeds safety limit)", len(r.File))}
	}
	src.files = r.File
	return src, nil
}

// The archive chooses how much memory a PPMd decoder takes, up to 4 GiB per
// coder, so these archives are left to the external 7-Zip program.
func init() {
	sevenzip.RegisterDecompressor([]byte{0x03, 0x04, 0x01}, func([]byte, uint64, []io.ReadCloser) (io.ReadCloser, error) {
		return nil, errors.New("unsupported compression algorithm: PPMd")
	})
}

const (
	maxSevenZipHeaderFiles = 100000
	// maxSevenZipFolderStreams caps the coders of one folder, and the streams between them.
	// Real archives chain a handful.
	maxSevenZipFolderStreams = 32
	// maxSevenZipFolderMemory caps the dictionaries of one folder together. 7-Zip itself
	// goes up to 256 MiB; anything larger is left to the external program.
	maxSevenZipFolderMemory = 256 << 20
)

// sevenZipCoderMemory is the most memory a coder may take for its dictionary.
func sevenZipCoderMemory(id, props []byte) uint64 {
	switch {
	case bytes.Equal(id, []byte{0x03, 0x01, 0x01}): // LZMA
		if len(props) < 5 {
			return math.MaxUint32
		}
		return uint64(binary.LittleEndian.Uint32(props[1:5]))
	case bytes.Equal(id, []byte{0x21}) && len(props) > 0: // LZMA2
		if props[0] >= 40 {
			return math.MaxUint32
		}
		return uint64(2|props[0]&1) << (props[0]/2 + 11)
	case bytes.Equal(id, []byte{0x04, 0xF7, 0x11, 0x01}): // Zstandard; the size is in its data
		return 512 << 20
	}
	return 0
}

var errSevenZipUnusable = errors.New("archive is not usable")

// sevenZipGuard turns a decoder panic on a damaged archive into an error.
func sevenZipGuard(err *error) {
	if r := recover(); r != nil {
		*err = fmt.Errorf("%w: %v", errSevenZipUnusable, r)
	}
}

func newSevenZipReader(mf *multiFile, password string) (r *sevenzip.Reader, err error) {
	defer sevenZipGuard(&err)
	return sevenzip.NewReaderWithPassword(mf, mf.size(), password)
}

func openSevenZipFile(f *sevenzip.File) (rc io.ReadCloser, err error) {
	defer sevenZipGuard(&err)
	return f.Open()
}

func readSevenZipFile(rc io.Reader, p []byte) (n int, err error) {
	defer sevenZipGuard(&err)
	return rc.Read(p)
}

func closeSevenZipFile(rc io.Closer) (err error) {
	defer sevenZipGuard(&err)
	return rc.Close()
}

const maxSevenZipHeaderBytes = 32 << 20

// sevenZipComplete checks that the volumes start with a 7z signature and that the
// data the start header points at is on disk.
func sevenZipComplete(name string, set *volumeSet, mf *multiFile) error {
	var head [32]byte
	if _, err := mf.ReadAt(head[:], 0); err != nil {
		return &Error{Kind: KindCorrupt, Archive: name, Detail: "it is too short to be a 7z archive", Err: err}
	}
	// The decoder library searches for a signature further into the file, where the
	// header it finds would not be the one checked here.
	if !bytes.Equal(head[:len(sevenZipMagic)], sevenZipMagic) {
		return &Error{Kind: KindCorrupt, Archive: name, Detail: "it does not start with a 7z signature"}
	}
	totalSize := uint64(mf.size())
	if totalSize < 32 {
		return &Error{Kind: KindCorrupt, Archive: name, Detail: "the file is cut short"}
	}
	tableOffset := binary.LittleEndian.Uint64(head[12:20])
	tableSize := binary.LittleEndian.Uint64(head[20:28])
	avail := totalSize - 32
	if tableOffset > avail || tableSize > avail-tableOffset {
		if len(set.paths) > 1 || strings.HasSuffix(strings.ToLower(set.expect(0)), ".001") {
			return &Error{Kind: KindMissingVolume, Archive: name, Volume: set.expect(len(set.paths))}
		}
		return &Error{Kind: KindCorrupt, Archive: name, Detail: "the file is cut short"}
	}
	if tableSize > maxSevenZipHeaderBytes {
		return &Error{Kind: KindCorrupt, Archive: name, Detail: "7z header exceeds safety limit"}
	}
	return nil
}

// checkSevenZipHeader refuses a header the decoder library cannot safely parse. The
// archive must have passed sevenZipComplete.
func checkSevenZipHeader(name string, mf *multiFile, password string) error {
	var head [32]byte
	if _, err := mf.ReadAt(head[:], 0); err != nil {
		return classify(name, err)
	}
	hdr := make([]byte, binary.LittleEndian.Uint64(head[20:28]))
	if _, err := mf.ReadAt(hdr, int64(32+binary.LittleEndian.Uint64(head[12:20]))); err != nil {
		return &Error{Kind: KindCorrupt, Archive: name, Detail: "7z header is unreadable", Err: err}
	}
	return inspectSevenZipHeader(name, hdr, mf, password, maxSevenZipHeaderBytes, 0)
}

// read7zUint64 decodes a 7z variable-length unsigned 64-bit integer from b[pos:].
func read7zUint64(b []byte, pos int) (uint64, int, bool) {
	if pos >= len(b) {
		return 0, pos, false
	}
	first := b[pos]
	pos++
	var mask byte = 0x80
	var value uint64
	for i := 0; i < 8; i++ {
		if first&mask == 0 {
			high := uint64(first & (mask - 1))
			value |= high << uint(8*i)
			return value, pos, true
		}
		if pos >= len(b) {
			return 0, pos, false
		}
		value |= uint64(b[pos]) << uint(8*i)
		pos++
		mask >>= 1
	}
	return value, pos, true
}

// inspectSevenZipHeader validates 7z header section counts (pack streams, folders,
// out-streams, sub-streams, and file entries) before handing the archive to
// bodgit/sevenzip, preventing crafted headers from triggering huge slice allocations.
func inspectSevenZipHeader(name string, hdr []byte, mf *multiFile, password string, maxHeaderBytes uint64, depth int) error {
	if len(hdr) < 2 || depth > 2 {
		return nil
	}
	switch hdr[0] {
	case 0x01: // kHeader
		pos := 1
		for pos < len(hdr) {
			id := hdr[pos]
			pos++
			switch id {
			case 0x00: // kEnd
				return nil
			case 0x02: // kArchiveProperties
				for pos < len(hdr) {
					pid := hdr[pos]
					pos++
					if pid == 0x00 {
						break
					}
					sz, next, ok := read7zUint64(hdr, pos)
					if !ok || sz > uint64(len(hdr)-next) {
						return nil
					}
					pos = next + int(sz)
				}
			case 0x03, 0x04: // kAdditionalStreamsInfo / kMainStreamsInfo
				next, _, err := parse7zStreamsInfo(name, hdr, pos, false, maxHeaderBytes)
				if err != nil {
					return err
				}
				if next < 0 {
					return &Error{Kind: KindCorrupt, Archive: name, Detail: "its file table cannot be read"}
				}
				pos = next
			case 0x05: // kFilesInfo
				n, _, ok := read7zUint64(hdr, pos)
				if ok && n > maxSevenZipHeaderFiles {
					return &Error{Kind: KindCorrupt, Archive: name, Detail: fmt.Sprintf("7z header declares %d files (exceeds safety limit)", n)}
				}
				return nil
			default:
				return nil
			}
		}
	case 0x17: // kEncodedHeader
		next, enc, err := parse7zStreamsInfo(name, hdr, 1, true, maxHeaderBytes)
		if err != nil {
			return err
		}
		if next < 0 || enc.unpackSize == 0 || enc.unpackSize > maxHeaderBytes || mf == nil {
			return &Error{Kind: KindUnsupported, Archive: name, ToolMayHelp: true, Detail: "7z encoded header uses an unsupported compression method"}
		}
		if enc.hasAES {
			inner, ok, supported := readAESEncodedSevenZipHeader(enc, mf, password, maxHeaderBytes)
			if !supported {
				return &Error{Kind: KindUnsupported, Archive: name, ToolMayHelp: true, Detail: "7z encrypted header uses an unsupported compression method"}
			}
			if !ok {
				// Fail closed on decryption/decompression/CRC failure so bodgit/sevenzip never
				// parses an uninspected header; extract's password loop will try the next password.
				if password == "" {
					return &Error{Kind: KindPasswordRequired, Archive: name}
				}
				return &Error{Kind: KindWrongPassword, Archive: name}
			}
			return inspectSevenZipHeader(name, inner, mf, password, maxHeaderBytes, depth+1)
		}
		if !enc.singleCoder {
			return &Error{Kind: KindUnsupported, Archive: name, ToolMayHelp: true, Detail: "7z encoded header uses an unsupported compression method"}
		}
		inner, ok := readEncodedSevenZipHeader(enc, mf, maxHeaderBytes)
		if !ok {
			return &Error{Kind: KindUnsupported, Archive: name, ToolMayHelp: true, Detail: "7z encoded header uses an unsupported compression method"}
		}
		return inspectSevenZipHeader(name, inner, mf, password, maxHeaderBytes, depth+1)
	}
	return nil
}

func decode7zCoderStream(coderID, coderProps, packed []byte, unpackSize uint64) ([]byte, bool, bool) {
	switch {
	case bytes.Equal(coderID, []byte{0x00}): // Copy
		if uint64(len(packed)) > unpackSize {
			packed = packed[:unpackSize]
		}
		return packed, true, true
	case bytes.Equal(coderID, []byte{0x03, 0x01, 0x01}): // LZMA
		if len(coderProps) != 5 {
			return nil, false, true
		}
		var hdrBuf bytes.Buffer
		hdrBuf.Write(coderProps)
		_ = binary.Write(&hdrBuf, binary.LittleEndian, unpackSize)
		lr, err := lzma.NewReader(io.MultiReader(&hdrBuf, bytes.NewReader(packed)))
		if err != nil {
			return nil, false, true
		}
		out, err := io.ReadAll(io.LimitReader(lr, int64(unpackSize)))
		if err != nil || len(out) == 0 {
			return nil, false, true
		}
		return out, true, true
	case bytes.Equal(coderID, []byte{0x21}): // LZMA2
		if len(coderProps) != 1 || coderProps[0] > 40 {
			return nil, false, true
		}
		dictCap := (2 | (int(coderProps[0]) & 1)) << (coderProps[0]/2 + 11)
		if dictCap <= 0 {
			return nil, false, true
		}
		lr, err := (lzma.Reader2Config{DictCap: dictCap}).NewReader2(bytes.NewReader(packed))
		if err != nil {
			return nil, false, true
		}
		out, err := io.ReadAll(io.LimitReader(lr, int64(unpackSize)))
		if err != nil || len(out) == 0 {
			return nil, false, true
		}
		return out, true, true
	case bytes.Equal(coderID, []byte{0x04, 0x01, 0x08}): // Deflate
		fr := flate.NewReader(bytes.NewReader(packed))
		defer fr.Close()
		out, err := io.ReadAll(io.LimitReader(fr, int64(unpackSize)))
		if err != nil || len(out) == 0 {
			return nil, false, true
		}
		return out, true, true
	case bytes.Equal(coderID, []byte{0x04, 0x02, 0x02}): // BZip2
		br := bzip2.NewReader(bytes.NewReader(packed))
		out, err := io.ReadAll(io.LimitReader(br, int64(unpackSize)))
		if err != nil || len(out) == 0 {
			return nil, false, true
		}
		return out, true, true
	default:
		return nil, false, false
	}
}

func readEncodedSevenZipHeader(enc encodedHeaderMeta, mf *multiFile, maxHeaderBytes uint64) ([]byte, bool) {
	packed, ok := readEncodedHeaderPackedBytes(enc, mf, maxHeaderBytes)
	if !ok {
		return nil, false
	}
	out, decoded, _ := decode7zCoderStream(enc.coderID, enc.coderProps, packed, enc.unpackSize)
	return out, decoded
}

func readEncodedHeaderPackedBytes(enc encodedHeaderMeta, mf *multiFile, maxHeaderBytes uint64) ([]byte, bool) {
	total := uint64(mf.size())
	if total < 32 || enc.packPos > total-32 {
		return nil, false
	}
	packLen := enc.packSize
	if packLen == 0 {
		packLen = enc.unpackSize
	}
	if packLen == 0 || packLen > maxHeaderBytes || packLen > total-32-enc.packPos {
		return nil, false
	}
	packed := make([]byte, packLen)
	if _, err := mf.ReadAt(packed, int64(32+enc.packPos)); err != nil {
		return nil, false
	}
	return packed, true
}

func readAESEncodedSevenZipHeader(enc encodedHeaderMeta, mf *multiFile, password string, maxHeaderBytes uint64) (inner []byte, ok bool, supported bool) {
	if enc.numFolders != 1 || len(enc.coders) == 0 || len(enc.coders) > 2 {
		return nil, false, false
	}
	var aesCoder *sevenZipCoder
	var compCoder *sevenZipCoder
	aesIdx, compIdx := -1, -1
	for i := range enc.coders {
		if bytes.Equal(enc.coders[i].id, []byte{0x06, 0xF1, 0x07, 0x01}) {
			if aesCoder != nil {
				return nil, false, false
			}
			aesCoder = &enc.coders[i]
			aesIdx = i
		} else {
			if compCoder != nil {
				return nil, false, false
			}
			compCoder = &enc.coders[i]
			compIdx = i
		}
	}
	if aesCoder == nil {
		return nil, false, false
	}
	if compCoder != nil {
		// Require exactly one bind pair wiring AES output into the decompressor's input
		// (packed -> AES -> decompressor). Reject reordered chains like [LZMA -> AES].
		if !enc.hasBindPair || enc.bindIn != uint64(compIdx) || enc.bindOut != uint64(aesIdx) {
			return nil, false, false
		}
	}
	packed, pok := readEncodedHeaderPackedBytes(enc, mf, maxHeaderBytes)
	if !pok {
		return nil, false, false
	}
	plain, aok := decrypt7zAES(packed, aesCoder.props, password)
	if !aok {
		return nil, false, false
	}
	if aesCoder.unpackSize > 0 && uint64(len(plain)) > aesCoder.unpackSize {
		plain = plain[:aesCoder.unpackSize]
	}
	var out []byte
	if compCoder == nil {
		out = plain
	} else {
		outSize := compCoder.unpackSize
		if outSize == 0 {
			outSize = enc.unpackSize
		}
		if outSize == 0 || outSize > maxHeaderBytes {
			return nil, false, false
		}
		var decoded, sup bool
		out, decoded, sup = decode7zCoderStream(compCoder.id, compCoder.props, plain, outSize)
		if !sup {
			return nil, false, false
		}
		if !decoded {
			return nil, false, true
		}
	}
	if len(out) < 2 {
		return nil, false, true
	}
	if enc.hasFolderCRC && crc32.ChecksumIEEE(out) != enc.folderCRC {
		return nil, false, true
	}
	if out[0] != 0x01 && out[0] != 0x17 {
		return nil, false, true
	}
	return out, true, true
}

func decrypt7zAES(packed, props []byte, password string) ([]byte, bool) {
	if len(props) < 1 || len(packed) == 0 || len(packed)%aes.BlockSize != 0 {
		return nil, false
	}
	b0 := props[0]
	numCyclesPower := b0 & 0x3F
	if numCyclesPower > 24 && numCyclesPower != 0x3F {
		return nil, false
	}
	saltSize := int((b0 >> 7) & 1)
	ivSize := int((b0 >> 6) & 1)
	pos := 1
	if saltSize > 0 || ivSize > 0 {
		if pos >= len(props) {
			return nil, false
		}
		b1 := props[pos]
		pos++
		saltSize += int(b1 >> 4)
		ivSize += int(b1 & 0x0F)
	}
	if pos+saltSize+ivSize > len(props) || ivSize > aes.BlockSize {
		return nil, false
	}
	salt := props[pos : pos+saltSize]
	pos += saltSize
	var iv [aes.BlockSize]byte
	copy(iv[:], props[pos:pos+ivSize])

	// Encode password as UTF-16LE per 7z AES-256-SHA256 specification.
	u16 := utf16.Encode([]rune(password))
	pwBytes := make([]byte, len(u16)*2)
	for i, u := range u16 {
		binary.LittleEndian.PutUint16(pwBytes[i*2:], u)
	}
	var key [32]byte
	if numCyclesPower == 0x3F {
		copy(key[:], salt)
		if len(salt) < len(key) {
			copy(key[len(salt):], pwBytes)
		}
	} else {
		h := sha256.New()
		var cnt [8]byte
		rounds := uint64(1) << numCyclesPower
		for i := uint64(0); i < rounds; i++ {
			h.Write(salt)
			h.Write(pwBytes)
			binary.LittleEndian.PutUint64(cnt[:], i)
			h.Write(cnt[:])
		}
		copy(key[:], h.Sum(nil))
	}
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, false
	}
	out := make([]byte, len(packed))
	cipher.NewCBCDecrypter(block, iv[:]).CryptBlocks(out, packed)
	return out, true
}

type sevenZipCoder struct {
	id         []byte
	props      []byte
	unpackSize uint64
}

type encodedHeaderMeta struct {
	packPos      uint64
	packSize     uint64
	unpackSize   uint64
	numFolders   uint64
	singleCoder  bool
	hasAES       bool
	hasBindPair  bool
	bindIn       uint64
	bindOut      uint64
	hasFolderCRC bool
	folderCRC    uint32
	coderID      []byte
	coderProps   []byte
	coders       []sevenZipCoder
}

// parse7zStreamsInfo walks a 7z StreamsInfo structure (kPackInfo, kUnpackInfo,
// kSubStreamsInfo, kEnd) starting at hdr[pos:], enforcing safe upper bounds on all
// declared counts before bodgit/sevenzip allocates slices for them.
func parse7zStreamsInfo(name string, hdr []byte, pos int, isEncodedHeader bool, maxHeaderBytes uint64) (int, encodedHeaderMeta, error) {
	var meta encodedHeaderMeta
	var numFolders uint64
	var totalOutStreams uint64
	for pos < len(hdr) {
		id := hdr[pos]
		pos++
		switch id {
		case 0x00: // kEnd
			return pos, meta, nil
		case 0x06: // kPackInfo
			packPos, next, ok := read7zUint64(hdr, pos)
			if !ok {
				return -1, meta, nil
			}
			meta.packPos = packPos
			numPack, next, ok := read7zUint64(hdr, next)
			if !ok {
				return -1, meta, nil
			}
			if numPack > maxSevenZipHeaderFiles {
				return -1, meta, &Error{Kind: KindCorrupt, Archive: name, Detail: fmt.Sprintf("7z header declares %d pack streams (exceeds safety limit)", numPack)}
			}
			pos = next
			for pos < len(hdr) {
				pid := hdr[pos]
				pos++
				if pid == 0x00 { // kEnd
					break
				}
				switch pid {
				case 0x09: // kSize
					for i := uint64(0); i < numPack; i++ {
						sz, npos, ok := read7zUint64(hdr, pos)
						if !ok {
							return -1, meta, nil
						}
						if i == 0 && numPack == 1 {
							meta.packSize = sz
						}
						pos = npos
					}
				case 0x0A: // kCRC
					npos, ok := skip7zDigests(hdr, pos, numPack)
					if !ok {
						return -1, meta, nil
					}
					pos = npos
				default:
					return -1, meta, nil
				}
			}
		case 0x07: // kUnpackInfo
			for pos < len(hdr) {
				uid := hdr[pos]
				pos++
				if uid == 0x00 { // kEnd
					break
				}
				switch uid {
				case 0x0B: // kFolder
					nf, next, ok := read7zUint64(hdr, pos)
					if !ok {
						return -1, meta, nil
					}
					if nf > maxSevenZipHeaderFiles {
						return -1, meta, &Error{Kind: KindCorrupt, Archive: name, Detail: fmt.Sprintf("7z header declares %d folders (exceeds safety limit)", nf)}
					}
					numFolders = nf
					meta.numFolders = nf
					if next >= len(hdr) {
						return -1, meta, nil
					}
					external := hdr[next]
					pos = next + 1
					if external != 0 {
						return -1, meta, nil
					}
					totalOutStreams = 0
					singleCoder := numFolders == 1
					for f := uint64(0); f < numFolders; f++ {
						nc, npos, ok := read7zUint64(hdr, pos)
						if !ok {
							return -1, meta, nil
						}
						if nc > maxSevenZipFolderStreams {
							return -1, meta, &Error{Kind: KindCorrupt, Archive: name, Detail: fmt.Sprintf("7z folder declares %d coders (exceeds safety limit)", nc)}
						}
						pos = npos
						if nc != 1 {
							singleCoder = false
						}
						var folderIn, folderOut, folderMemory uint64
						for c := uint64(0); c < nc; c++ {
							if pos >= len(hdr) {
								return -1, meta, nil
							}
							flags := hdr[pos]
							pos++
							idSize := int(flags & 0x0F)
							if idSize > len(hdr)-pos {
								return -1, meta, nil
							}
							coderID := hdr[pos : pos+idSize]
							pos += idSize
							if bytes.Equal(coderID, []byte{0x06, 0xF1, 0x07, 0x01}) {
								meta.hasAES = true
							}
							inS, outS := uint64(1), uint64(1)
							if flags&0x10 != 0 {
								var ok1, ok2 bool
								inS, pos, ok1 = read7zUint64(hdr, pos)
								outS, pos, ok2 = read7zUint64(hdr, pos)
								if !ok1 || !ok2 {
									return -1, meta, nil
								}
							}
							var coderProps []byte
							if flags&0x20 != 0 {
								propSz, npos, ok := read7zUint64(hdr, pos)
								if !ok || propSz > uint64(len(hdr)-npos) {
									return -1, meta, nil
								}
								coderProps = hdr[npos : npos+int(propSz)]
								pos = npos + int(propSz)
							}
							if singleCoder && f == 0 && c == 0 {
								meta.coderID = coderID
								meta.coderProps = coderProps
							}
							if numFolders == 1 && nc <= 2 {
								meta.coders = append(meta.coders, sevenZipCoder{id: coderID, props: coderProps})
							}
							if folderMemory += sevenZipCoderMemory(coderID, coderProps); folderMemory > maxSevenZipFolderMemory {
								return -1, meta, &Error{Kind: KindUnsupported, Archive: name, ToolMayHelp: true, Detail: "it needs more memory than the built-in unpacker allows"}
							}
							if inS > maxSevenZipFolderStreams || outS > maxSevenZipFolderStreams ||
								folderIn > maxSevenZipFolderStreams-inS || folderOut > maxSevenZipFolderStreams-outS {
								return -1, meta, &Error{Kind: KindCorrupt, Archive: name, Detail: "7z folder streams exceed safety limit"}
							}
							folderIn += inS
							folderOut += outS
						}
						if folderOut > maxSevenZipHeaderFiles-totalOutStreams {
							return -1, meta, &Error{Kind: KindCorrupt, Archive: name, Detail: "7z unpack streams exceed safety limit"}
						}
						totalOutStreams += folderOut
						if folderOut > 1 {
							for b := uint64(0); b < folderOut-1; b++ {
								var inIdx, outIdx uint64
								var ok1, ok2 bool
								inIdx, pos, ok1 = read7zUint64(hdr, pos)
								outIdx, pos, ok2 = read7zUint64(hdr, pos)
								if !ok1 || !ok2 {
									return -1, meta, nil
								}
								if numFolders == 1 && folderOut == 2 && b == 0 {
									meta.hasBindPair = true
									meta.bindIn = inIdx
									meta.bindOut = outIdx
								}
							}
						}
						packedStreams := uint64(1)
						if folderIn > folderOut-1 {
							packedStreams = folderIn - (folderOut - 1)
						}
						if packedStreams > 1 {
							if packedStreams > maxSevenZipHeaderFiles {
								return -1, meta, &Error{Kind: KindCorrupt, Archive: name, Detail: "7z packed streams exceed safety limit"}
							}
							for p := uint64(0); p < packedStreams; p++ {
								var ok bool
								_, pos, ok = read7zUint64(hdr, pos)
								if !ok {
									return -1, meta, nil
								}
							}
						}
					}
					meta.singleCoder = singleCoder
				case 0x0C: // kCodersUnpackSize
					if totalOutStreams > maxSevenZipHeaderFiles {
						return -1, meta, &Error{Kind: KindCorrupt, Archive: name, Detail: fmt.Sprintf("7z unpack sizes (%d) exceed safety limit", totalOutStreams)}
					}
					for i := uint64(0); i < totalOutStreams; i++ {
						sz, npos, ok := read7zUint64(hdr, pos)
						if !ok {
							return -1, meta, nil
						}
						pos = npos
						if isEncodedHeader {
							if sz > maxHeaderBytes || meta.unpackSize > maxHeaderBytes-sz {
								return -1, meta, &Error{Kind: KindCorrupt, Archive: name, Detail: "7z encoded header unpack size exceeds safety limit"}
							}
							meta.unpackSize += sz
							if int(i) < len(meta.coders) {
								meta.coders[i].unpackSize = sz
							}
						}
					}
				case 0x0A: // kCRC
					if isEncodedHeader && numFolders == 1 && pos < len(hdr) {
						allDef := hdr[pos]
						if allDef != 0 && pos+5 <= len(hdr) {
							meta.hasFolderCRC = true
							meta.folderCRC = binary.LittleEndian.Uint32(hdr[pos+1 : pos+5])
						} else if allDef == 0 && pos+6 <= len(hdr) && hdr[pos+1]&0x80 != 0 {
							meta.hasFolderCRC = true
							meta.folderCRC = binary.LittleEndian.Uint32(hdr[pos+2 : pos+6])
						}
					}
					npos, ok := skip7zDigests(hdr, pos, numFolders)
					if !ok {
						return -1, meta, nil
					}
					pos = npos
				default:
					return -1, meta, nil
				}
			}
		case 0x08: // kSubStreamsInfo
			subCount := numFolders
			var subSizesToSkip uint64
			for pos < len(hdr) {
				sid := hdr[pos]
				pos++
				if sid == 0x00 { // kEnd
					break
				}
				switch sid {
				case 0x0D: // kNumUnpackStream
					subCount = 0
					subSizesToSkip = 0
					for i := uint64(0); i < numFolders; i++ {
						n, npos, ok := read7zUint64(hdr, pos)
						if !ok {
							return -1, meta, nil
						}
						if n > maxSevenZipHeaderFiles || subCount > maxSevenZipHeaderFiles-n {
							return -1, meta, &Error{Kind: KindCorrupt, Archive: name, Detail: "7z sub-streams exceed safety limit"}
						}
						subCount += n
						if n > 1 {
							subSizesToSkip += n - 1
						}
						pos = npos
					}
				case 0x09: // kSize
					if subCount > maxSevenZipHeaderFiles {
						return -1, meta, &Error{Kind: KindCorrupt, Archive: name, Detail: "7z sub-stream sizes exceed safety limit"}
					}
					for i := uint64(0); i < subSizesToSkip; i++ {
						_, npos, ok := read7zUint64(hdr, pos)
						if !ok {
							return -1, meta, nil
						}
						pos = npos
					}
				case 0x0A: // kCRC
					npos, ok := skip7zDigests(hdr, pos, subCount)
					if !ok {
						return -1, meta, nil
					}
					pos = npos
				default:
					return -1, meta, nil
				}
			}
		default:
			return -1, meta, nil
		}
	}
	return -1, meta, nil
}

func skip7zDigests(hdr []byte, pos int, count uint64) (int, bool) {
	if pos >= len(hdr) || count > maxSevenZipHeaderFiles {
		return pos, false
	}
	allDefined := hdr[pos]
	pos++
	defined := count
	if allDefined == 0 {
		bitBytes := int((count + 7) / 8)
		if bitBytes > len(hdr)-pos {
			return pos, false
		}
		defined = 0
		for i := uint64(0); i < count; i++ {
			if hdr[pos+int(i/8)]&(0x80>>(i%8)) != 0 {
				defined++
			}
		}
		pos += bitBytes
	}
	crcBytes := defined * 4
	if crcBytes > uint64(len(hdr)-pos) {
		return pos, false
	}
	return pos + int(crcBytes), true
}

type sevenZipSource struct {
	name     string
	mf       *multiFile
	password string
	files    []*sevenzip.File
	index    int // index of the entry after the current one
	cur      *sevenzip.File
	rc       io.ReadCloser
	sum      hash.Hash32
}

func (s *sevenZipSource) Close() error {
	s.closeEntry()
	return s.mf.Close()
}

func (s *sevenZipSource) closeEntry() {
	if s.rc != nil {
		closeSevenZipFile(s.rc)
		s.rc = nil
	}
}

func (s *sevenZipSource) next() (*entry, error) {
	s.closeEntry()
	if s.index >= len(s.files) {
		return nil, io.EOF
	}
	f := s.files[s.index]
	s.index++
	s.cur = f
	mode := f.Mode()
	if f.UncompressedSize > uint64(math.MaxInt64) {
		return nil, &Error{Kind: KindTooLarge, Archive: s.name, Entry: f.Name, Detail: "an entry declares an impossibly large uncompressed size"}
	}
	e := &entry{
		name:    f.Name,
		size:    int64(f.UncompressedSize),
		dir:     mode.IsDir(),
		modTime: f.Modified,
		// 7z does not say per file whether it is encrypted, so every file
		// with content is treated as possibly encrypted.
		encrypted: f.UncompressedSize > 0,
	}
	switch {
	case mode&fs.ModeSymlink != 0:
		e.special = "symlink"
	case mode&(fs.ModeDevice|fs.ModeCharDevice) != 0:
		e.special = "device file"
	case mode&fs.ModeNamedPipe != 0:
		e.special = "named pipe"
	case mode&fs.ModeSocket != 0:
		e.special = "socket"
	}
	return e, nil
}

func (s *sevenZipSource) Read(p []byte) (int, error) {
	if s.cur == nil {
		return 0, io.EOF
	}
	if s.rc == nil {
		rc, err := openSevenZipFile(s.cur)
		if err != nil {
			return 0, s.mapErr(err, false)
		}
		s.rc = rc
		s.sum = crc32.NewIEEE()
	}
	n, err := readSevenZipFile(s.rc, p)
	s.sum.Write(p[:n])
	if errors.Is(err, io.EOF) {
		if s.cur.CRC32 != 0 && s.sum.Sum32() != s.cur.CRC32 {
			return n, s.mapErr(errSevenZipChecksum, false)
		}
		return n, io.EOF
	}
	if err != nil {
		return n, s.mapErr(err, false)
	}
	return n, nil
}

var errSevenZipChecksum = errors.New("file checksum mismatch")

// dataEncrypted reports whether file content is encrypted, by trying to read
// the current file with no password at all.
func (s *sevenZipSource) dataEncrypted() bool {
	if s.cur == nil {
		return false
	}
	r, err := newSevenZipReader(s.mf, "")
	if err != nil {
		return !errors.Is(err, errSevenZipUnusable)
	}
	for _, f := range r.File {
		if f.Name != s.cur.Name || f.UncompressedSize == 0 {
			continue
		}
		rc, err := openSevenZipFile(f)
		if err != nil {
			return sevenZipEncryptedHint(err)
		}
		defer closeSevenZipFile(rc)
		var one [1]byte
		_, err = readSevenZipFile(rc, one[:])
		return err != nil && sevenZipEncryptedHint(err)
	}
	return false
}

func sevenZipEncryptedHint(err error) bool {
	var re *sevenzip.ReadError
	if errors.As(err, &re) && re.Encrypted {
		return true
	}
	return strings.Contains(err.Error(), "no password set")
}

// mapErr classifies a decoder error. opening is true while the file table is
// being read, where a failure with a password in play means the password is wrong.
func (s *sevenZipSource) mapErr(err error, opening bool) error {
	out := &Error{Archive: s.name, Err: err}
	if s.cur != nil {
		out.Entry = s.cur.Name
	}
	msg := err.Error()
	encrypted := sevenZipEncryptedHint(err)
	switch {
	case errors.Is(err, errSevenZipUnusable):
		out.Kind = KindCorrupt
		out.Detail = "it is damaged in a way the built-in unpacker cannot read"
	case strings.Contains(msg, "unsupported compression algorithm"):
		out.Kind = KindUnsupported
		out.ToolMayHelp = true
		out.Detail = "it uses a compression method the built-in unpacker does not have"
	case encrypted && s.password == "":
		out.Kind = KindPasswordRequired
	case encrypted, s.password != "" && (opening || s.dataEncrypted()):
		out.Kind = KindWrongPassword
	case opening:
		out.Kind = KindCorrupt
		out.Detail = "its file table cannot be read"
	default:
		out.Kind = KindCorrupt
		out.Detail = fmt.Sprintf("%q cannot be unpacked intact", displayName(s.cur.Name))
	}
	return out
}
