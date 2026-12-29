package unpack

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

const (
	par2Magic        = "PAR2\x00PKT"
	par2HeaderSize   = 64
	par2TypeMain     = "PAR 2.0\x00Main\x00\x00\x00\x00"
	par2TypeFileDesc = "PAR 2.0\x00FileDesc"
	par2TypeChecksum = "PAR 2.0\x00IFSC\x00\x00\x00\x00"
	par2TypeRecovery = "PAR 2.0\x00RecvSlic"
	par2MaxMetadata  = 64 << 20
	par2MaxSlices    = 32768
	par2MaxExponent  = 65534
	par2HashWorkers  = 4
)

type par2ID [16]byte

// par2Sum is the recorded checksum of one slice of a protected file.
type par2Sum struct {
	md5 [16]byte
	crc uint32
}

// par2File is one file protected by a recovery set.
type par2File struct {
	id        par2ID
	name      string
	size      int64
	md5       [16]byte
	md516k    [16]byte
	sums      []par2Sum // nil when the set carries no slice checksums for the file
	first     int       // index of the file's first slice within the whole set
	described bool
}

// par2Recovery locates one recovery slice inside a .par2 file.
type par2Recovery struct {
	path     string
	packet   int64 // offset of the packet header
	length   int64 // whole packet length
	exponent uint32
	md5      [16]byte
}

// par2Set is everything known about one recovery set.
type par2Set struct {
	id        par2ID
	sliceSize int64
	order     []par2ID // protected files in slice order
	files     map[par2ID]*par2File
	recovery  map[uint32]*par2Recovery
	paths     map[string]bool // recovery files holding packets of this set

	namesUnclear bool // a file description was left out or gave a second name to a file

	probedSlices int64 // slices hashed while looking for damaged files under other names
}

// Par2Options controls verification and repair.
type Par2Options struct {
	// Repair makes CheckPar2 rebuild damaged and missing files when the set
	// holds enough recovery blocks.
	Repair bool
	// Quick skips checksumming when every protected file is present with its
	// recorded size, which is enough when the download itself reported no loss.
	Quick bool
	// RenameOnly restores scrambled file names from the set and skips the
	// full verification pass.
	RenameOnly bool
	// AllowUnposted accepts a set whose only damage is files that are not in the folder at all
	// and are not archive volumes or numbered parts (posts whose recovery set also covers the
	// unpacked source or a sidecar that was never posted), as long as every file that is there
	// is intact. Those files are listed in Par2Report.Unposted and are not rebuilt.
	AllowUnposted bool
	// MemoryBytes bounds the working memory used while repairing. Zero means 256 MiB.
	MemoryBytes int64
	// Progress, when set, is called with the fraction of the current phase
	// done. Calls are never made concurrently.
	Progress func(phase string, fraction float64)
}

// Par2File is the state of one protected file.
type Par2File struct {
	Name              string
	Size              int64
	Missing           bool
	BadBlocks         int // blocks that are damaged or absent
	Blocks            int
	SliceSize         int64 // block size of this file's recovery set when reported by CheckPar2
	SetRecoveryBlocks int   // valid recovery blocks belonging to this file's recovery set
}

// Par2Report is the outcome of CheckPar2.
type Par2Report struct {
	// Sets is the number of usable recovery sets found.
	Sets int
	// Files lists every protected file with its state before any repair.
	Files []Par2File
	// BlocksNeeded is how many recovery blocks a full repair needs.
	BlocksNeeded int
	// BlocksAvailable is how many recovery blocks were found.
	BlocksAvailable int
	// Renamed maps original file names to the protected names they were given back.
	Renamed map[string]string
	// Repaired is true when damage was found and fixed.
	Repaired bool
	// Par2Files lists the recovery files that were read.
	Par2Files []string
	// DamagedSet is a recovery file of the set whose damage stopped the check, for a tool to
	// repair that set and no other.
	DamagedSet string
	// Unposted lists protected files accepted as never posted (see Par2Options.AllowUnposted).
	Unposted []string
	// UnreadableSets holds one recovery file of each set too incomplete to check here.
	UnreadableSets []string

	protected  map[string]bool // paths listed by the sets that were checked
	unreadable map[string]bool // paths listed by the sets in UnreadableSets
}

// Covers reports whether a set that was checked lists the file name in dir.
func (r *Par2Report) Covers(dir, name string) bool {
	p, ok := par2Path(dir, name)
	return ok && r.protected[foldKey(p)]
}

// UnreadableCovers reports whether a set too incomplete to check here lists the file name in dir.
func (r *Par2Report) UnreadableCovers(dir, name string) bool {
	p, ok := par2Path(dir, name)
	return ok && r.unreadable[foldKey(p)]
}

// Damaged returns the names of the files that were damaged or missing.
func (r *Par2Report) Damaged() []string {
	var names []string
	for _, f := range r.Files {
		if f.Missing || f.BadBlocks > 0 {
			names = append(names, f.Name)
		}
	}
	return names
}

// CheckPar2 verifies every file protected by the PAR2 recovery sets in dir.
// Files whose names were scrambled are recognised by content and renamed
// back. With opts.Repair, damaged and missing files are rebuilt in place.
//
// The report is returned even when an error is: a KindCorrupt error means
// damage remains, either because Repair was off or because the set does not
// hold enough recovery blocks.
func CheckPar2(ctx context.Context, dir string, opts Par2Options) (*Par2Report, error) {
	report := &Par2Report{Renamed: map[string]string{}, protected: map[string]bool{}, unreadable: map[string]bool{}}
	sets, unreadable, par2Files, err := loadPar2Sets(ctx, dir)
	if err != nil {
		return report, classify("", err)
	}
	report.Par2Files = par2Files
	// A repair that was stopped part-way leaves files with the right names and sizes.
	marker := filepath.Join(dir, repairMarkerName)
	if _, err := os.Lstat(marker); err == nil {
		opts.Quick = false
	}
	for _, set := range unreadable {
		report.UnreadableSets = append(report.UnreadableSets, set.indexFile())
		for _, f := range set.files {
			if p, ok := par2Path(dir, f.name); ok {
				report.unreadable[foldKey(p)] = true
			}
		}
	}
	for _, set := range sets {
		report.Sets++
		if opts.RenameOnly {
			if _, _, err := set.locate(ctx, dir, report); err != nil {
				return report, err
			}
			continue
		}
		states, err := set.verify(ctx, dir, report, opts)
		if err != nil {
			return report, classify("", err)
		}
		damaged := false
		for _, st := range states {
			report.protected[foldKey(st.path)] = true
			damaged = damaged || !st.intact && !st.unpacked
		}
		if damaged && opts.AllowUnposted {
			if names := unpostedOnly(states); names != nil {
				report.Unposted = append(report.Unposted, names...)
				report.BlocksAvailable += len(set.recovery)
				continue
			}
		}
		needed := 0
		firstFile := len(report.Files)
		for _, st := range states {
			if st.unpacked && !damaged {
				continue
			}
			pf := Par2File{
				Name:              st.file.name,
				Size:              st.file.size,
				Missing:           !st.exists,
				BadBlocks:         len(st.bad),
				Blocks:            st.file.slices(set.sliceSize),
				SliceSize:         set.sliceSize,
				SetRecoveryBlocks: len(set.recovery),
			}
			report.Files = append(report.Files, pf)
			needed += len(st.bad)
		}
		report.BlocksNeeded += needed
		report.BlocksAvailable += len(set.recovery)
		if !damaged {
			continue
		}
		if !opts.Repair || needed > len(set.recovery) {
			report.DamagedSet = set.indexFile()
			return report, damageError(report.Files[firstFile:], opts.Repair, needed, len(set.recovery))
		}
		if err := set.repair(ctx, states, opts, marker); err != nil {
			report.DamagedSet = set.indexFile()
			return report, err
		}
		report.Repaired = true
	}
	if !opts.RenameOnly {
		_ = os.Remove(marker)
	}
	return report, nil
}

// unpostedOnly returns the names of the set's damaged files when every one of them is absent
// from the folder and is not an archive volume or numbered part; otherwise nil.
func unpostedOnly(states []*par2State) []string {
	var names []string
	for _, st := range states {
		if st.intact || st.unpacked {
			continue
		}
		if st.exists || looksLikeVolume(filepath.Base(st.path)) {
			return nil
		}
		names = append(names, st.file.name)
	}
	return names
}

// looksLikeVolume reports whether name is an archive or a numbered part of a split file.
func looksLikeVolume(name string) bool {
	low := strings.ToLower(name)
	switch filepath.Ext(low) {
	case ".rar", ".zip", ".7z":
		return true
	}
	return reRarOld.MatchString(low) || reNumbered.MatchString(low)
}

// damageError describes the unrepaired damage of one set in plain words, counting that set's own
// recovery blocks.
func damageError(files []Par2File, triedRepair bool, needed, available int) error {
	names := (&Par2Report{Files: files}).Damaged()
	shown := names
	if len(shown) > 3 {
		shown = shown[:3]
	}
	list := strings.Join(shown, ", ")
	if extra := len(names) - len(shown); extra > 0 {
		list += fmt.Sprintf(" and %d more", extra)
	}
	detail := fmt.Sprintf("%d damaged or missing file(s): %s. Repair needs %d recovery block(s) and %d are available",
		len(names), list, needed, available)
	if !triedRepair && needed <= available {
		detail += ", so it can be repaired"
	}
	return &Error{Kind: KindCorrupt, Archive: "the download", Detail: detail}
}

// repairMarkerName is the file that stays in the folder while a repair is writing to it.
const repairMarkerName = ".vibarr-repairing"

const par2MaxSliceSize = 128 << 20 // 128 MiB upper bound prevents crafted-packet verification hangs

func (f *par2File) slices(sliceSize int64) int {
	if sliceSize <= 0 || f.size <= 0 {
		return 0
	}
	q := f.size / sliceSize
	if f.size%sliceSize != 0 {
		q++
	}
	if q > par2MaxSlices+1 {
		return par2MaxSlices + 1
	}
	return int(q)
}

// NameRecoveryFiles gives every file in dir that is a PAR2 recovery file by its content but not by
// its name (posts that give every file a random name) the ".par2" extension, so it is used for
// verifying and repairing and removed with the other recovery files afterwards. It returns how
// many files were renamed; a file is never renamed over another.
func NameRecoveryFiles(dir string) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	renamed := 0
	for _, ent := range entries {
		if !ent.Type().IsRegular() || strings.HasSuffix(strings.ToLower(ent.Name()), ".par2") {
			continue
		}
		p := filepath.Join(dir, ent.Name())
		if !startsWithPar2Packet(p) {
			continue
		}
		dst := p + ".par2"
		if err := os.Link(p, dst); err != nil {
			if _, statErr := os.Lstat(dst); statErr == nil || os.Rename(p, dst) != nil {
				continue
			}
		} else if os.Remove(p) != nil {
			_ = os.Remove(dst)
			continue
		}
		renamed++
	}
	return renamed
}

func startsWithPar2Packet(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, len(par2Magic))
	_, err = io.ReadFull(f, head)
	return err == nil && string(head) == par2Magic
}

// loadPar2Sets reads the packets of every .par2 file in dir and returns the
// sets that are complete enough to verify with, and those that are not.
func loadPar2Sets(ctx context.Context, dir string) (usable, unreadable []*par2Set, par2Files []string, err error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, nil, err
	}
	byID := map[par2ID]*par2Set{}
	var metaBudget int64
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(strings.ToLower(ent.Name()), ".par2") {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, nil, nil, err
		}
		p := filepath.Join(dir, ent.Name())
		par2Files = append(par2Files, p)
		scanPar2File(ctx, p, byID, &metaBudget)
	}
	for _, set := range byID {
		if set.usable() {
			usable = append(usable, set)
		} else {
			unreadable = append(unreadable, set)
		}
	}
	byOrder := func(sets []*par2Set) {
		sort.Slice(sets, func(i, j int) bool { return bytes.Compare(sets[i].id[:], sets[j].id[:]) < 0 })
	}
	byOrder(usable)
	byOrder(unreadable)
	return usable, unreadable, par2Files, nil
}

// indexFile picks the recovery file to name the set by: the index file when present, which
// holds no recovery blocks and so carries ".vol" nowhere in its name.
func (s *par2Set) indexFile() string {
	paths := make([]string, 0, len(s.paths))
	for p := range s.paths {
		paths = append(paths, p)
	}
	sort.Slice(paths, func(i, j int) bool {
		vi := strings.Contains(strings.ToLower(filepath.Base(paths[i])), ".vol")
		vj := strings.Contains(strings.ToLower(filepath.Base(paths[j])), ".vol")
		if vi != vj {
			return !vi
		}
		if len(paths[i]) != len(paths[j]) {
			return len(paths[i]) < len(paths[j])
		}
		return paths[i] < paths[j]
	})
	if len(paths) == 0 {
		return ""
	}
	return paths[0]
}

// usable reports whether the set has its main packet and a description of
// every protected file, and assigns each file its slice range.
func (s *par2Set) usable() bool {
	if s.sliceSize <= 0 || s.sliceSize%4 != 0 || s.sliceSize > par2MaxSliceSize || len(s.order) == 0 {
		return false
	}
	next := 0
	paths := make(map[string]bool, len(s.order))
	for _, id := range s.order {
		f := s.files[id]
		if f == nil || !f.described || f.size < 0 {
			return false
		}
		// Two entries for one file cannot both be right, and each would be read in full.
		if p, ok := par2Path("", f.name); ok {
			if paths[p] {
				s.namesUnclear = true
				return false
			}
			paths[p] = true
		}
		sc := f.slices(s.sliceSize)
		if sc < 0 || sc > par2MaxSlices-next {
			return false
		}
		f.first = next
		next += sc
		if f.sums != nil && len(f.sums) != sc {
			f.sums = nil
		}
	}
	if next > par2MaxSlices {
		return false
	}
	wantRecLen := par2HeaderSize + 4 + s.sliceSize
	for exp, rec := range s.recovery {
		if exp > par2MaxExponent || rec.length != wantRecLen {
			delete(s.recovery, exp)
		}
	}
	return true
}

func (s *par2Set) file(id par2ID) *par2File {
	f := s.files[id]
	if f == nil {
		f = &par2File{id: id}
		s.files[id] = f
	}
	return f
}

const (
	par2MaxSets        = 64
	par2MaxFilesPerSet = 16384
	par2MaxTotalMeta   = 64 << 20
	par2MaxRecovery    = 65536
)

// scanPar2File walks the packets of one recovery file. Damaged packets are
// skipped: every packet carries its own checksum and important ones are
// repeated across the files of a set. Sets are only registered after a packet's
// MD5 validates so crafted files with bogus set IDs cannot exhaust memory.
func scanPar2File(ctx context.Context, path string, sets map[par2ID]*par2Set, metaBudget *int64) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return
	}
	size := st.Size()
	header := make([]byte, par2HeaderSize)
	scanBuf := make([]byte, 64<<10)
	var scanStart int64 = -1
	var scanLen int

	type pendingRec struct {
		setID par2ID
		rec   *par2Recovery
	}
	var pending []pendingRec

	getOrCreateSet := func(setID par2ID) *par2Set {
		if set := sets[setID]; set != nil {
			set.paths[path] = true
			return set
		}
		if len(sets) >= par2MaxSets {
			return nil
		}
		set := &par2Set{id: setID, files: map[par2ID]*par2File{}, recovery: map[uint32]*par2Recovery{}, paths: map[string]bool{path: true}}
		sets[setID] = set
		return set
	}

	nextMagic := func(from int64) int64 {
		for from < size {
			if ctx != nil && ctx.Err() != nil {
				return -1
			}
			// Reuse the already-loaded window when from lies inside [scanStart, scanStart+scanLen-len(par2Magic)].
			if scanStart >= 0 && from >= scanStart && from+int64(len(par2Magic)) <= scanStart+int64(scanLen) {
				off := int(from - scanStart)
				if i := bytes.Index(scanBuf[off:scanLen], []byte(par2Magic)); i >= 0 {
					return from + int64(i)
				}
				from = scanStart + int64(scanLen-len(par2Magic)+1)
				if from >= size {
					return -1
				}
			}
			n, rerr := f.ReadAt(scanBuf, from)
			if n < len(par2Magic) {
				return -1
			}
			scanStart = from
			scanLen = n
			if i := bytes.Index(scanBuf[:n], []byte(par2Magic)); i >= 0 {
				return from + int64(i)
			}
			if rerr != nil {
				return -1
			}
			from += int64(n - len(par2Magic) + 1)
		}
		return -1
	}

	for pos := int64(0); pos+par2HeaderSize <= size; {
		if ctx != nil && ctx.Err() != nil {
			return
		}
		if _, err := f.ReadAt(header, pos); err != nil {
			return
		}
		length := int64(binary.LittleEndian.Uint64(header[8:16]))
		if string(header[:8]) != par2Magic || length < par2HeaderSize || length%4 != 0 || length > size-pos {
			pos = nextMagic(pos + 1)
			if pos < 0 {
				break
			}
			continue
		}
		var setID par2ID
		copy(setID[:], header[32:48])
		kind := string(header[48:64])
		bodyLen := length - par2HeaderSize
		switch {
		case kind == par2TypeRecovery && bodyLen > 4:
			var exp [4]byte
			if _, err := f.ReadAt(exp[:], pos+par2HeaderSize); err == nil {
				exponent := binary.LittleEndian.Uint32(exp[:])
				if exponent > par2MaxExponent {
					break
				}
				rec := &par2Recovery{path: path, packet: pos, length: length, exponent: exponent}
				copy(rec.md5[:], header[16:32])
				if set := sets[setID]; set != nil {
					set.paths[path] = true
					if set.sliceSize > 0 && length != par2HeaderSize+4+set.sliceSize {
						break
					}
					if len(set.recovery) < par2MaxRecovery {
						if _, dup := set.recovery[rec.exponent]; !dup {
							set.recovery[rec.exponent] = rec
						}
					}
				} else if len(pending) < par2MaxRecovery {
					pending = append(pending, pendingRec{setID: setID, rec: rec})
				}
			}
		case (kind == par2TypeMain || kind == par2TypeFileDesc || kind == par2TypeChecksum) && bodyLen <= par2MaxMetadata:
			if metaBudget != nil && *metaBudget+bodyLen > par2MaxTotalMeta {
				if set := sets[setID]; set != nil && kind == par2TypeFileDesc {
					set.namesUnclear = true
				}
				pos += length
				continue
			}
			body := make([]byte, bodyLen)
			if _, err := f.ReadAt(body, pos+par2HeaderSize); err != nil {
				return
			}
			sum := md5.New()
			sum.Write(header[32:])
			sum.Write(body)
			if bytes.Equal(sum.Sum(nil), header[16:32]) {
				if metaBudget != nil {
					*metaBudget += bodyLen
				}
				if set := getOrCreateSet(setID); set != nil {
					set.addPacket(kind, body)
				}
			}
		}
		pos += length
	}

	// Attach any recovery packets that preceded an MD5-verified metadata packet for the same set.
	for _, pr := range pending {
		if set := sets[pr.setID]; set != nil {
			set.paths[path] = true
			if len(set.recovery) < par2MaxRecovery {
				if _, dup := set.recovery[pr.rec.exponent]; !dup {
					set.recovery[pr.rec.exponent] = pr.rec
				}
			}
		}
	}
}

func (s *par2Set) addPacket(kind string, body []byte) {
	switch kind {
	case par2TypeMain:
		if len(body) < 12 || len(s.order) > 0 {
			return
		}
		count := int(binary.LittleEndian.Uint32(body[8:12]))
		if count <= 0 || count > par2MaxSlices || count > par2MaxFilesPerSet || len(body) < 12+16*count {
			return
		}
		order := make([]par2ID, count)
		listed := make(map[par2ID]bool, count)
		for i := range order {
			copy(order[i][:], body[12+16*i:])
			if listed[order[i]] {
				s.namesUnclear = true
				return // a valid set lists each file once; every listing would be read in full again
			}
			listed[order[i]] = true
		}
		s.sliceSize = int64(binary.LittleEndian.Uint64(body[:8]))
		s.order = order
	case par2TypeFileDesc:
		if len(body) < 56 {
			return
		}
		var id par2ID
		copy(id[:], body[:16])
		if _, exists := s.files[id]; !exists && len(s.files) >= par2MaxFilesPerSet {
			s.namesUnclear = true
			return
		}
		f := s.file(id)
		if f.described {
			if f.name != string(bytes.TrimRight(body[56:], "\x00")) {
				s.namesUnclear = true
			}
			return
		}
		copy(f.md5[:], body[16:32])
		copy(f.md516k[:], body[32:48])
		f.size = int64(binary.LittleEndian.Uint64(body[48:56]))
		f.name = string(bytes.TrimRight(body[56:], "\x00"))
		f.described = f.size >= 0 && f.name != ""
	case par2TypeChecksum:
		if len(body) < 16 || (len(body)-16)%20 != 0 {
			return
		}
		var id par2ID
		copy(id[:], body[:16])
		if _, exists := s.files[id]; !exists && len(s.files) >= par2MaxFilesPerSet {
			return
		}
		f := s.file(id)
		if f.sums != nil {
			return
		}
		f.sums = make([]par2Sum, (len(body)-16)/20)
		for i := range f.sums {
			rec := body[16+20*i:]
			copy(f.sums[i].md5[:], rec[:16])
			f.sums[i].crc = binary.LittleEndian.Uint32(rec[16:20])
		}
	}
}

// par2State is what verification found out about one protected file.
type par2State struct {
	file   *par2File
	path   string
	exists bool
	intact bool
	bad    []int // slices of the file that are damaged or absent
	// unpacked marks an absent archive volume whose set was already extracted.
	unpacked bool
}

// par2Path maps a protected file name to a path inside dir, refusing names
// that would leave it.
func par2Path(dir, name string) (string, bool) {
	name = strings.ReplaceAll(name, "\\", "/")
	if strings.HasPrefix(name, "/") || (len(name) >= 2 && name[1] == ':') {
		return "", false
	}
	var parts []string
	for _, part := range strings.Split(name, "/") {
		switch part {
		case "", ".":
		case "..":
			return "", false
		default:
			parts = append(parts, part)
		}
	}
	if len(parts) == 0 {
		return "", false
	}
	base := parts[len(parts)-1]
	if IsUnpackedMarkerName(base) || strings.HasPrefix(strings.ToLower(base), ".vibarr-") {
		return "", false
	}
	return filepath.Join(append([]string{dir}, parts...)...), true
}

// throughLink reports whether p, a path inside dir, or any folder between the two is a link.
func throughLink(dir, p string) bool {
	root := filepath.Clean(dir)
	for cur := filepath.Clean(p); cur != root; {
		if info, err := os.Lstat(cur); err == nil && info.Mode()&os.ModeSymlink != 0 {
			return true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return false
}

// locate finds each protected file on disk, renaming back any that carry a
// scrambled name, and returns their states with the total protected size.
func (s *par2Set) locate(ctx context.Context, dir string, report *Par2Report) ([]*par2State, int64, error) {
	states := make([]*par2State, 0, len(s.order))
	claimed := map[string]bool{}
	var total int64
	for _, id := range s.order {
		if err := ctx.Err(); err != nil {
			return nil, 0, classify("the download", err)
		}
		f := s.files[id]
		p, ok := par2Path(dir, f.name)
		if !ok {
			return nil, 0, &Error{Kind: KindUnsafe, Archive: "the recovery set",
				Detail: fmt.Sprintf("it names a file outside the download folder (%q)", displayName(f.name))}
		}
		st := &par2State{file: f, path: p}
		if throughLink(dir, p) {
			return nil, 0, &Error{Kind: KindUnsafe, Archive: "the recovery set",
				Detail: fmt.Sprintf("%q is reached through a link in the download folder, and links are never followed", displayName(f.name))}
		}
		if info, err := os.Lstat(p); err == nil && info.Mode().IsRegular() {
			st.exists = true
			claimed[p] = true
		}
		states = append(states, st)
		total += f.size
	}
	if err := s.reclaimRenamed(ctx, dir, states, claimed, report); err != nil {
		return nil, 0, classify("the download", err)
	}
	return states, total, nil
}

// verify checks every protected file of the set against its checksums.
func (s *par2Set) verify(ctx context.Context, dir string, report *Par2Report, opts Par2Options) ([]*par2State, error) {
	states, total, err := s.locate(ctx, dir, report)
	if err != nil {
		return nil, err
	}
	extracted := unpackedIndex{}
	for _, st := range states {
		if !st.exists && extracted.goneAfterUnpack(st.path) {
			st.unpacked = true
			for i := 0; i < st.file.slices(s.sliceSize); i++ {
				st.bad = append(st.bad, i)
			}
			total -= st.file.size
		}
	}
	if opts.Quick && allSized(states) {
		for _, st := range states {
			st.intact = !st.unpacked
		}
		return states, nil
	}

	var (
		mu       sync.Mutex
		done     int64
		firstErr error
		wg       sync.WaitGroup
	)
	work := make(chan *par2State)
	for w := 0; w < par2HashWorkers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for st := range work {
				err := s.verifyFile(ctx, st, func(n int64) {
					if opts.Progress == nil || total == 0 {
						return
					}
					// Called under the lock so the callback never runs
					// concurrently and always sees increasing fractions.
					mu.Lock()
					done += n
					opts.Progress("verify", float64(done)/float64(total))
					mu.Unlock()
				})
				if err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					mu.Unlock()
				}
			}
		}()
	}
	for _, st := range states {
		if !st.unpacked {
			work <- st
		}
	}
	close(work)
	wg.Wait()
	return states, firstErr
}

// allSized reports whether every protected file exists with its recorded size.
func allSized(states []*par2State) bool {
	for _, st := range states {
		if st.unpacked {
			continue
		}
		info, err := os.Stat(st.path)
		if err != nil || info.Size() != st.file.size {
			return false
		}
	}
	return true
}

// reclaimRenamed finds protected files that are on disk under another name,
// by the checksum of their first 16 KiB, and gives them their own names back.
// That covers scrambled names and also files that carry the name of another
// protected file (names shifted or swapped among the set). Nothing is deleted:
// a file that sits in the way is kept under another name. Cancelling ctx stops the search before
// any file is moved.
func (s *par2Set) reclaimRenamed(ctx context.Context, dir string, states []*par2State, claimed map[string]bool, report *Par2Report) error {
	byHead := map[[16]byte]*par2State{}
	shared := map[[16]byte]bool{}
	for _, st := range states {
		if byHead[st.file.md516k] != nil {
			shared[st.file.md516k] = true
		}
		byHead[st.file.md516k] = st
	}
	settled := map[*par2State]bool{}
	missing := 0
	for _, st := range states {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !st.exists {
			missing++
			continue
		}
		if sum, ok := hashHead(st.path); ok && sum == st.file.md516k {
			settled[st] = true
		}
	}
	if missing == 0 && len(settled) == len(states) {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}

	type move struct {
		from, tmp, name string
		to              *par2State
	}
	var moves []move
	planned := map[*par2State]bool{}
	for _, ent := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		p := filepath.Join(dir, ent.Name())
		if !ent.Type().IsRegular() || strings.HasSuffix(strings.ToLower(ent.Name()), ".par2") {
			continue
		}
		sum, ok := hashHead(p)
		if !ok || shared[sum] {
			continue
		}
		st := byHead[sum]
		if st == nil || st.path == p || settled[st] || planned[st] {
			continue
		}
		if st.exists {
			// Another file holds this name. Only a complete file may take its place.
			if info, err := ent.Info(); err != nil || info.Size() != st.file.size {
				continue
			}
		}
		planned[st] = true
		moves = append(moves, move{from: p, name: ent.Name(), to: st})
	}
	// A damaged file under a scrambled name may have lost its first bytes; its other slices
	// still say which file it is, and repair then only rebuilds the damage.
	taken := map[string]bool{}
	for _, m := range moves {
		taken[m.from] = true
	}
	type candidate struct{ path, name string }
	var bySize map[int64][]candidate
	sampled := map[sampleKey][][16]byte{}
	for _, st := range states {
		if st.exists || planned[st] || st.file.sums == nil || st.file.size <= 0 {
			continue
		}
		if bySize == nil {
			bySize = map[int64][]candidate{}
			for _, ent := range entries {
				if err := ctx.Err(); err != nil {
					return err
				}
				p := filepath.Join(dir, ent.Name())
				if !ent.Type().IsRegular() || strings.HasSuffix(strings.ToLower(ent.Name()), ".par2") || claimed[p] || taken[p] {
					continue
				}
				if info, err := ent.Info(); err == nil {
					bySize[info.Size()] = append(bySize[info.Size()], candidate{p, ent.Name()})
				}
			}
		}
		for _, c := range bySize[st.file.size] {
			if err := ctx.Err(); err != nil {
				return err
			}
			if taken[c.path] || !s.sliceMatches(ctx, c.path, st.file, sampled) {
				continue
			}
			planned[st] = true
			taken[c.path] = true
			moves = append(moves, move{from: c.path, name: c.name, to: st})
			break
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(moves) == 0 {
		return nil
	}

	// Two steps, so that names can be passed along a chain or swapped.
	freeSibling := func(base string) (string, bool) {
		if _, err := os.Lstat(base); os.IsNotExist(err) {
			return base, true
		}
		for n := 1; n <= 100; n++ {
			cand := fmt.Sprintf("%s.%d", base, n)
			if _, err := os.Lstat(cand); os.IsNotExist(err) {
				return cand, true
			}
		}
		return "", false
	}
	for i := range moves {
		tmp, ok := freeSibling(fmt.Sprintf("%s.renaming-%d", moves[i].from, i))
		if ok && os.Rename(moves[i].from, tmp) == nil {
			moves[i].tmp = tmp
		}
	}
	for _, m := range moves {
		if m.tmp == "" {
			continue
		}
		ok := os.MkdirAll(filepath.Dir(m.to.path), 0o755) == nil
		if _, err := os.Lstat(m.to.path); ok && err == nil {
			dst, free := freeSibling(m.to.path + ".misnamed")
			ok = free && os.Rename(m.to.path, dst) == nil
		}
		if ok && os.Rename(m.tmp, m.to.path) == nil {
			report.Renamed[m.name] = m.to.file.name
			continue
		}
		_ = os.Rename(m.tmp, m.from)
	}
	for _, st := range states {
		info, err := os.Stat(st.path)
		st.exists = err == nil && info.Mode().IsRegular()
		if st.exists {
			claimed[st.path] = true
		} else {
			delete(claimed, st.path)
		}
	}
	return nil
}

// sliceMatchSamples bounds how many slices of a candidate file are read to recognise it.
const sliceMatchSamples = 8

// sliceProbeBudget bounds the bytes one set may hash while recognising files by their slices.
const sliceProbeBudget = 8 << 30

type sampleKey struct {
	path   string
	slices int
}

// sliceMatches reports whether at least one of a few slices spread over the file at path has the
// checksum the set records for that slice of f. Each file is read once per slice count; sampled
// keeps what was read, so a set listing many files of the same size does not read it again.
func (s *par2Set) sliceMatches(ctx context.Context, path string, f *par2File, sampled map[sampleKey][][16]byte) bool {
	n := f.slices(s.sliceSize)
	if n <= 0 || len(f.sums) != n || s.sliceSize <= 0 {
		return false
	}
	samples := n
	if samples > sliceMatchSamples {
		samples = sliceMatchSamples
	}
	index := func(k int) int {
		if samples < n {
			return k * (n - 1) / (samples - 1)
		}
		return k
	}
	key := sampleKey{path, n}
	sums, ok := sampled[key]
	if !ok {
		sums = s.sampleSlices(ctx, path, samples, index)
		sampled[key] = sums
	}
	for k, sum := range sums {
		if sum != ([16]byte{}) && sum == f.sums[index(k)].md5 {
			return true
		}
	}
	return false
}

// sampleSlices hashes the slices of the file at path picked by index; an unreadable slice or one
// past the probe budget is left zero.
func (s *par2Set) sampleSlices(ctx context.Context, path string, samples int, index func(int) int) [][16]byte {
	sums := make([][16]byte, samples)
	if (s.probedSlices+int64(samples))*s.sliceSize > sliceProbeBudget {
		return sums
	}
	fh, err := os.Open(path)
	if err != nil {
		return sums
	}
	defer fh.Close()
	buf := make([]byte, s.sliceSize)
	for k := range sums {
		if ctx.Err() != nil {
			break
		}
		s.probedSlices++
		got, err := fh.ReadAt(buf, int64(index(k))*s.sliceSize)
		if got == 0 || (err != nil && err != io.EOF) {
			continue
		}
		clear(buf[got:])
		sums[k] = md5.Sum(buf)
	}
	return sums
}

// hashHead returns the MD5 of the first 16 KiB of a file.
func hashHead(path string) (sum [16]byte, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return sum, false
	}
	defer f.Close()
	h := md5.New()
	if _, err := io.CopyN(h, f, 16<<10); err != nil && err != io.EOF {
		return sum, false
	}
	copy(sum[:], h.Sum(nil))
	return sum, true
}

// verifyFile fills in st. A file whose size and whole-file checksum match is
// intact after one pass; otherwise a second pass checks it slice by slice.
func (s *par2Set) verifyFile(ctx context.Context, st *par2State, progress func(int64)) error {
	slices := st.file.slices(s.sliceSize)
	st.bad, st.intact = nil, false
	if !st.exists {
		for i := 0; i < slices; i++ {
			st.bad = append(st.bad, i)
		}
		progress(st.file.size)
		return nil
	}
	f, err := os.Open(st.path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	buf := make([]byte, 1<<20)
	if info.Size() == st.file.size {
		whole := md5.New()
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			n, err := f.Read(buf)
			whole.Write(buf[:n])
			progress(int64(n))
			if err == io.EOF {
				break
			}
			if err != nil {
				return err
			}
		}
		if bytes.Equal(whole.Sum(nil), st.file.md5[:]) {
			st.intact = true
			return nil
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return err
		}
	} else {
		progress(st.file.size)
	}
	if st.file.sums == nil {
		for i := 0; i < slices; i++ {
			st.bad = append(st.bad, i)
		}
		return nil
	}
	zeros := make([]byte, 64<<10)
	for i := 0; i < slices; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		h := md5.New()
		got, err := io.CopyBuffer(h, io.LimitReader(f, s.sliceSize), buf)
		if err != nil {
			return err
		}
		if got == 0 {
			st.bad = append(st.bad, i)
			continue
		}
		for pad := s.sliceSize - got; pad > 0; {
			if err := ctx.Err(); err != nil {
				return err
			}
			n := int64(len(zeros))
			if pad < n {
				n = pad
			}
			h.Write(zeros[:n])
			pad -= n
		}
		if !bytes.Equal(h.Sum(nil), st.file.sums[i].md5[:]) {
			st.bad = append(st.bad, i)
		}
	}
	return nil
}
