package unpack

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/nwaples/rardecode/v2"
)

const (
	// rarVirtualFirst is the name the decoder is told the first volume has.
	// The decoder derives later volume names from it, and volumeFS maps each
	// of those back to the real file, whatever that file is called.
	rarVirtualFirst  = "v.part00001.rar"
	rarVirtualStem   = "v.part"
	rarMaxDictionary = 128 << 20 // 128 MiB in-process cap; larger dictionaries fall back cleanly to external tools
)

// volumeFS serves the volumes of a set to the decoder under predictable names.
type volumeFS struct {
	set     *volumeSet
	current int // index of the volume opened last
	missing int // index of a volume the decoder asked for that is absent, or -1
}

func (v *volumeFS) Open(name string) (fs.File, error) {
	idx, ok := virtualVolumeIndex(name)
	if !ok {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	if idx >= len(v.set.paths) || v.set.paths[idx] == "" {
		v.missing = idx
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	f, err := os.Open(v.set.paths[idx])
	if err != nil {
		return nil, err
	}
	v.current = idx
	return f, nil
}

// virtualVolumeIndex inverts the two naming schemes the decoder can derive
// from rarVirtualFirst: v.partNNNNN.rar, and v.part00001.r00, .r01 ... .s00.
func virtualVolumeIndex(name string) (int, bool) {
	if !strings.HasPrefix(name, rarVirtualStem) {
		return 0, false
	}
	rest := name[len(rarVirtualStem):]
	if strings.HasSuffix(rest, ".rar") {
		n, err := strconv.Atoi(strings.TrimSuffix(rest, ".rar"))
		if err != nil || n < 1 {
			return 0, false
		}
		return n - 1, true
	}
	dot := strings.LastIndexByte(rest, '.')
	if dot < 0 || len(rest)-dot != 4 || rest[dot+1] < 'r' {
		return 0, false
	}
	n, err := strconv.Atoi(rest[dot+2:])
	if err != nil {
		return 0, false
	}
	return int(rest[dot+1]-'r')*100 + n + 1, true
}

func locateRAR(archivePath string) (*archive, error) {
	set, err := resolveRARSet(archivePath)
	if err != nil {
		return nil, err
	}
	present := set.present()
	name := filepath.Base(archivePath)
	if len(present) > 0 {
		name = filepath.Base(present[0])
	}
	a := &archive{format: "rar", name: name, volumes: present, packed: set.totalSize()}
	a.open = func(password string) (source, error) { return openRAR(a.name, set, password) }
	a.incomplete = func() error { return rarIncomplete(a.name, set) }
	return a, nil
}

// rarIncomplete names the first volume that is absent: a gap in the
// numbering, or the one after a last volume that says more follow.
func rarIncomplete(name string, set *volumeSet) error {
	if gap := set.firstGap(); gap >= 0 {
		return &Error{Kind: KindMissingVolume, Archive: name, Volume: set.expect(gap)}
	}
	last, _ := probeRAR(set.paths[len(set.paths)-1])
	if last.EndKnown && last.MoreVolumes {
		return &Error{Kind: KindMissingVolume, Archive: name, Volume: set.expect(len(set.paths))}
	}
	return nil
}

func openRAR(name string, set *volumeSet, password string) (source, error) {
	if err := rarIncomplete(name, set); err != nil {
		return nil, err
	}
	firstInfo, _ := probeRAR(set.paths[0])
	src := &rarSource{name: name, set: set, password: password, info: firstInfo}
	src.vfs = &volumeFS{set: set, missing: -1}
	opts := []rardecode.Option{rardecode.FileSystem(src.vfs), rardecode.MaxDictionarySize(rarMaxDictionary)}
	if password != "" {
		opts = append(opts, rardecode.Password(password))
	}
	rc, err := rardecode.OpenReader(rarVirtualFirst, opts...)
	if err != nil {
		return nil, src.mapErr(err)
	}
	src.rc = rc
	return src, nil
}

type rarSource struct {
	name     string
	set      *volumeSet
	vfs      *volumeFS
	rc       *rardecode.ReadCloser
	password string
	info     rarInfo
	cur      *entry
	startVol int // volume the current entry starts in
}

func (s *rarSource) Close() error { return s.rc.Close() }

func (s *rarSource) next() (*entry, error) {
	h, err := s.rc.Next()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil, io.EOF
		}
		return nil, s.mapErr(err)
	}
	e := &entry{name: h.Name, size: h.UnPackedSize, dir: h.IsDir, encrypted: h.Encrypted, modTime: h.ModificationTime}
	if h.UnKnownSize {
		e.size = -1
	}
	e.special = rarSpecial(h)
	s.cur = e
	s.startVol = s.vfs.current
	return e, nil
}

// rarSpecial names the kind of link or special file a header describes, or
// returns "" for a regular file or folder.
func rarSpecial(h *rardecode.FileHeader) string {
	switch h.LinkType {
	case rardecode.LinkTypeNone:
	case rardecode.LinkTypeHardLink:
		return "hard link"
	case rardecode.LinkTypeFileCopy:
		return "reference to another file"
	default:
		return "symlink"
	}
	if h.HostOS != rardecode.HostOSUnix {
		return ""
	}
	switch h.Attributes & 0xF000 {
	case 0xA000:
		return "symlink"
	case 0x2000, 0x6000:
		return "device file"
	case 0x1000:
		return "named pipe"
	case 0xC000:
		return "socket"
	}
	return ""
}

func (s *rarSource) Read(p []byte) (int, error) {
	n, err := s.rc.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		return n, s.mapErr(err)
	}
	return n, err
}

var rarUnsupported = []error{
	rardecode.ErrUnknownVersion, rardecode.ErrUnsupportedDecoder, rardecode.ErrUnknownDecoder,
	rardecode.ErrMultipleDecoders, rardecode.ErrUnknownEncryptMethod, rardecode.ErrDictionaryTooLarge,
	rardecode.ErrPlatformIntSize, rardecode.ErrUnknownFilter, rardecode.ErrSolidOpen,
}

var rarCorrupt = []error{
	rardecode.ErrBadFileChecksum, rardecode.ErrBadHeaderCRC, rardecode.ErrCorruptBlockHeader,
	rardecode.ErrCorruptFileHeader, rardecode.ErrDecoderOutOfData, rardecode.ErrShortFile,
	rardecode.ErrInvalidFileBlock, rardecode.ErrUnexpectedArcEnd, rardecode.ErrHuffDecodeFailed,
	rardecode.ErrInvalidLengthTable, rardecode.ErrCorruptPPM, rardecode.ErrInvalidVMInstruction,
	rardecode.ErrTooManyFilters, rardecode.ErrInvalidFilter, rardecode.ErrCorruptDecodeHeader,
	rardecode.ErrBadVolumeNumber, rardecode.ErrNoArchiveBlock, rardecode.ErrBadBlockHeader,
	rardecode.ErrCorruptEncryptData, rardecode.ErrVerMismatch, rardecode.ErrNoSig,
	rardecode.ErrInvalidHeaderOff, io.ErrUnexpectedEOF,
}

func matchesAny(err error, targets []error) bool {
	for _, t := range targets {
		if errors.Is(err, t) {
			return true
		}
	}
	return false
}

// mapErr turns a decoder error into a classified one that names the volume involved.
func (s *rarSource) mapErr(err error) error {
	var ue *Error
	if errors.As(err, &ue) {
		return ue
	}
	out := &Error{Archive: s.name, Err: err}
	if s.cur != nil {
		out.Entry = s.cur.name
	}
	switch {
	case errors.Is(err, fs.ErrNotExist):
		out.Kind = KindMissingVolume
		idx := s.vfs.missing
		if idx < 0 {
			idx = len(s.set.paths)
		}
		out.Volume = s.set.expect(idx)
	case errors.Is(err, rardecode.ErrArchiveEncrypted), errors.Is(err, rardecode.ErrArchivedFileEncrypted):
		out.Kind = KindPasswordRequired
	case errors.Is(err, rardecode.ErrBadPassword):
		out.Kind = KindWrongPassword
	case matchesAny(err, rarUnsupported):
		out.Kind = KindUnsupported
		out.ToolMayHelp = true
		out.Detail = strings.TrimPrefix(err.Error(), "rardecode: ")
	case matchesAny(err, rarCorrupt):
		// Without a stored password check, a wrong password is only visible
		// as data that fails to decode or to match its checksum.
		unchecked := s.info.HeaderEncrypted || (s.cur != nil && s.cur.encrypted && s.info.Version == 4)
		if s.password != "" && unchecked {
			out.Kind = KindWrongPassword
			return out
		}
		out.Kind = KindCorrupt
		out.Detail = s.corruptDetail(err)
		if s.startVol == s.vfs.current || s.cur == nil {
			out.Volume = filepath.Base(s.set.paths[s.vfs.current])
		}
	case strings.HasPrefix(err.Error(), "rardecode: "):
		// Any other complaint from the decoder is about the archive's content.
		out.Kind = KindCorrupt
		out.Detail = s.corruptDetail(err)
	default:
		return classify(s.name, err)
	}
	return out
}

func (s *rarSource) corruptDetail(err error) string {
	what := "the archive structure cannot be read"
	if s.cur != nil {
		what = fmt.Sprintf("%q cannot be unpacked intact", displayName(s.cur.name))
		if errors.Is(err, rardecode.ErrBadFileChecksum) {
			what = fmt.Sprintf("%q does not match its checksum", displayName(s.cur.name))
		}
	}
	if len(s.set.paths) == 1 {
		return what
	}
	first, last := filepath.Base(s.set.paths[s.vfs.current]), ""
	if s.cur != nil && s.startVol != s.vfs.current {
		first, last = filepath.Base(s.set.paths[s.startVol]), filepath.Base(s.set.paths[s.vfs.current])
	}
	if last == "" {
		return fmt.Sprintf("%s (volume %s)", what, first)
	}
	return fmt.Sprintf("%s (a volume between %s and %s)", what, first, last)
}
