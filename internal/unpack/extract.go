package unpack

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	defaultMaxEntries = 100000
	defaultMaxRatio   = 1000
	defaultRatioFloor = 256 << 20
	stagePrefix       = ".unpack-"
	copyBufferSize    = 1 << 20
	progressInterval  = 250 * time.Millisecond
	maxInnerArchives  = 64
)

// listingBase is how long listing an archive with a password may take, on top of one second for
// each MiB of archive.
var listingBase = 5 * time.Minute

// Options controls one extraction.
type Options struct {
	// Dest is the folder the archive is unpacked into. Nothing is ever written outside it.
	Dest string
	// Passwords are tried in order when the archive is encrypted.
	Passwords []string
	// MaxBytes caps the total unpacked size. Zero means only free disk space limits it.
	MaxBytes int64
	// MaxEntries caps the number of entries. Zero means 100000.
	MaxEntries int
	// MaxRatio caps unpacked size relative to archive size for archives that
	// unpack to more than RatioFloor bytes. Zero means 1000.
	MaxRatio int64
	// RatioFloor is the unpacked size below which MaxRatio is not applied. Zero means 256 MiB.
	RatioFloor int64
	// FreeBytes reports free space for a folder. When nil, free space is not checked.
	FreeBytes func(dir string) (uint64, error)
	// ReserveBytes is free space that must remain after unpacking.
	ReserveBytes int64
	// Blocked reports file names that must never be unpacked. When nil, a
	// built-in list of executable and script extensions is used.
	Blocked func(name string) bool
	// Progress, when set, is called periodically while unpacking.
	Progress func(Progress)
	// ToolTimeout stops an external tool that shows no progress (no output and no growth of
	// what it writes) for this long. Zero means 30 minutes.
	ToolTimeout time.Duration
	// ToolMaxRuntime stops one run of an external tool however it progresses. Zero means 4 hours.
	ToolMaxRuntime time.Duration
}

// Progress describes how far an extraction has got.
type Progress struct {
	Archive      string
	Entry        string
	BytesDone    int64
	BytesTotal   int64
	EntriesDone  int
	EntriesTotal int
}

// Result describes a finished extraction.
type Result struct {
	Format  string   // "rar", "7z" or "zip"
	Files   []string // absolute paths of the files written
	Volumes []string // absolute paths of every archive volume that was read
	Bytes   int64    // bytes written
}

// entry is one archive member as described by its header.
type entry struct {
	name      string
	size      int64 // -1 when the header does not say
	dir       bool
	special   string // non-empty names the kind of link or special file
	encrypted bool
	modTime   time.Time
}

// source walks the entries of an opened archive in order. Read returns the
// data of the entry last returned by next.
type source interface {
	next() (*entry, error)
	io.Reader
	io.Closer
}

// archive is a located archive ready to be opened with a candidate password.
type archive struct {
	format  string
	name    string
	volumes []string
	packed  int64
	open    func(password string) (source, error)
	// incomplete, when set, reports a volume that is known to be absent.
	incomplete func() error
}

var defaultBlockedExt = map[string]bool{
	".exe": true, ".scr": true, ".lnk": true, ".bat": true, ".cmd": true, ".com": true,
	".pif": true, ".msi": true, ".vbs": true, ".vbe": true, ".js": true, ".jse": true,
	".wsf": true, ".hta": true, ".ps1": true, ".jar": true, ".reg": true,
}

func defaultBlocked(name string) bool {
	cleaned := strings.TrimRight(strings.TrimSpace(name), ". ")
	return defaultBlockedExt[strings.ToLower(filepath.Ext(cleaned))]
}

// Extract unpacks the archive that archivePath belongs to into opts.Dest.
// archivePath may be any volume of a multi-volume set. On failure nothing is
// left in opts.Dest and the archive volumes are untouched.
func Extract(ctx context.Context, archivePath string, opts Options) (*Result, error) {
	base := filepath.Base(archivePath)
	if opts.Dest == "" {
		return nil, &Error{Kind: KindIO, Archive: base, Detail: "no destination folder was given"}
	}
	a, err := locate(archivePath)
	if err != nil {
		return nil, classify(base, err)
	}
	return a.extract(ctx, opts)
}

// locate identifies the archive format from its content and resolves its volumes.
func locate(archivePath string) (*archive, error) {
	base := filepath.Base(archivePath)
	if _, err := os.Stat(archivePath); err != nil {
		return nil, &Error{Kind: KindMissingVolume, Archive: base, Volume: base, Err: err}
	}
	switch sniffFormat(archivePath) {
	case "rar":
		return locateRAR(archivePath)
	case "7z":
		return locateSevenZip(archivePath)
	case "zip":
		return locateZip(archivePath)
	}
	low := strings.ToLower(base)
	if _, _, idx, ok := rarNameIndex(base); ok && idx > 0 && !strings.Contains(low, ".7z.") && !strings.Contains(low, ".zip.") && !isNonRARZVolume(archivePath) {
		// A later volume was named; its own first bytes carry no signature
		// only when it continues a 7z or plain split, so try it as RAR.
		return locateRAR(archivePath)
	}
	if strings.Contains(low, ".7z.") {
		return locateSevenZip(archivePath)
	}
	return nil, &Error{Kind: KindUnsupported, Archive: base, Detail: "it is not a RAR, 7z or ZIP archive"}
}

func (a *archive) extract(ctx context.Context, opts Options) (*Result, error) {
	candidates := []string{""}
	seen := map[string]bool{"": true}
	for _, pw := range opts.Passwords {
		if !seen[pw] {
			seen[pw] = true
			candidates = append(candidates, pw)
		}
	}
	for _, pw := range candidates {
		res, err := a.extractWith(ctx, opts, pw)
		if err == nil {
			return res, nil
		}
		ue := classify(a.name, err)
		if ue.Kind != KindPasswordRequired && ue.Kind != KindWrongPassword {
			return nil, ue
		}
	}
	if len(candidates) == 1 {
		return nil, &Error{Kind: KindPasswordRequired, Archive: a.name}
	}
	return nil, &Error{Kind: KindWrongPassword, Archive: a.name}
}

// planned is an entry that passed every safety check, with the relative path
// it will be given in the destination folder.
type planned struct {
	entry
	rel  string
	from string // path inside the staging folder when it differs from rel
}

func (a *archive) extractWith(ctx context.Context, opts Options, password string) (*Result, error) {
	plan, total, err := a.plan(ctx, opts, password)
	if err != nil {
		return nil, err
	}
	limit, err := a.checkSpace(opts, total)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(opts.Dest, 0o755); err != nil {
		return nil, classify(a.name, err)
	}
	removeStaleStages(opts.Dest)
	stage, err := os.MkdirTemp(opts.Dest, stagePrefix)
	if err != nil {
		return nil, classify(a.name, err)
	}
	untrackStage := trackActiveStage(stage)
	committed := false
	defer func() {
		if !committed {
			_ = os.RemoveAll(stage)
		}
		untrackStage()
	}()

	written, err := a.writeStage(ctx, opts, password, plan, stage, total, limit)
	if err != nil {
		return nil, err
	}
	if err := a.rejectLockedInner(ctx, opts, plan, stage); err != nil {
		return nil, err
	}
	files, err := commitStage(stage, opts.Dest, plan)
	if err != nil {
		return nil, classify(a.name, err)
	}
	committed = true
	_ = os.RemoveAll(stage)
	return &Result{Format: a.format, Files: files, Volumes: a.volumes, Bytes: written}, nil
}

// plan reads every entry header, refuses anything unsafe, and assigns each
// entry a collision-free relative path. No data is read or written.
func (a *archive) plan(ctx context.Context, opts Options, password string) ([]planned, int64, error) {
	src, err := a.open(password)
	if err != nil {
		return nil, 0, err
	}
	defer src.Close()

	maxEntries := opts.MaxEntries
	if maxEntries <= 0 {
		maxEntries = defaultMaxEntries
	}
	blocked := opts.Blocked
	if blocked == nil {
		blocked = defaultBlocked
	}
	names := newNamespace()
	var plan []planned
	var total int64
	started := time.Now()
	// Each file can ask for a costly key of its own. A solid archive is decoded while it is
	// listed, so the time allowed grows with its size.
	allowed := listingBase + time.Duration(min(a.packed>>20, 1<<30))*time.Second
	for {
		if err := ctx.Err(); err != nil {
			return nil, 0, classify(a.name, err)
		}
		if password != "" && time.Since(started) > allowed {
			return nil, 0, &Error{Kind: KindTooLarge, Archive: a.name,
				Detail: "its password protection takes far longer to open than an archive of its size should need"}
		}
		e, err := src.next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, 0, err
		}
		if len(plan) >= maxEntries {
			return nil, 0, &Error{Kind: KindTooLarge, Archive: a.name,
				Detail: fmt.Sprintf("it holds more than %d entries", maxEntries)}
		}
		if e.special != "" {
			return nil, 0, &Error{Kind: KindUnsafe, Archive: a.name, Entry: e.name,
				Detail: fmt.Sprintf("it holds a %s (%q)", e.special, displayName(e.name))}
		}
		rel, reason := safeRelPath(e.name)
		if reason != "" {
			return nil, 0, &Error{Kind: KindUnsafe, Archive: a.name, Entry: e.name,
				Detail: fmt.Sprintf("it holds an entry with a %s (%q)", reason, displayName(e.name))}
		}
		if !e.dir && blocked(path.Base(rel)) {
			return nil, 0, &Error{Kind: KindFake, Archive: a.name, Entry: e.name,
				Detail: fmt.Sprintf("it holds %q, a program or script that is never part of a media release", path.Base(rel))}
		}
		if e.dir {
			rel = names.dir(rel)
		} else {
			rel = names.file(rel)
			if e.size > 0 {
				total += e.size
			}
		}
		plan = append(plan, planned{entry: *e, rel: rel})
	}
	hasFile := false
	for _, p := range plan {
		if !p.dir {
			hasFile = true
			break
		}
	}
	if !hasFile {
		return nil, 0, &Error{Kind: KindCorrupt, Archive: a.name, Detail: "it holds no files"}
	}
	return plan, total, nil
}

// plainExt returns the extension of rel when it is short and plain ASCII.
func plainExt(rel string) string {
	ext := path.Ext(rel)
	if len(ext) < 2 || len(ext) > 10 {
		return ""
	}
	for _, c := range []byte(ext[1:]) {
		if !isASCIILetter(c) && (c < '0' || c > '9') {
			return ""
		}
	}
	return ext
}

// displayName makes an untrusted entry name safe to put in a message.
func displayName(name string) string {
	name = strings.ToValidUTF8(name, "?")
	if len(name) > 120 {
		name = name[:120] + "..."
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || isBidiControl(r) {
			return '?'
		}
		return r
	}, name)
}

// checkSpace enforces the size ceilings before anything is written and
// returns the hard limit on bytes that may be written (0 for none).
func (a *archive) checkSpace(opts Options, total int64) (int64, error) {
	limit := opts.MaxBytes
	if limit > 0 && total > limit {
		return 0, &Error{Kind: KindTooLarge, Archive: a.name,
			Detail: fmt.Sprintf("it unpacks to %s, more than the %s allowed", formatBytes(total), formatBytes(limit))}
	}
	ratio, floor := opts.MaxRatio, opts.RatioFloor
	if ratio <= 0 {
		ratio = defaultMaxRatio
	}
	if floor <= 0 {
		floor = defaultRatioFloor
	}
	if a.packed > 0 && total > floor && total/a.packed > ratio {
		return 0, &Error{Kind: KindTooLarge, Archive: a.name,
			Detail: fmt.Sprintf("%s of archive unpacks to %s, which is how archive bombs are built", formatBytes(a.packed), formatBytes(total))}
	}
	if opts.FreeBytes == nil {
		return limit, nil
	}
	probe := opts.Dest
	for {
		if _, err := os.Stat(probe); err == nil {
			break
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			break
		}
		probe = parent
	}
	free, err := opts.FreeBytes(probe)
	if err != nil {
		return limit, nil
	}
	const huge = int64(1) << 62
	usable := huge
	if free < uint64(huge) {
		usable = int64(free) - opts.ReserveBytes
	}
	// A limit of 0 means none, so no usable space is refused even when the total is unknown.
	if usable <= 0 && total <= 0 {
		return 0, &Error{Kind: KindDiskFull, Archive: a.name, Detail: "no free space is left to unpack it"}
	}
	if total > usable {
		if usable < 0 {
			usable = 0
		}
		return 0, &Error{Kind: KindDiskFull, Archive: a.name,
			Detail: fmt.Sprintf("it needs %s and only %s is available", formatBytes(total), formatBytes(usable))}
	}
	if limit == 0 || usable < limit {
		limit = usable
	}
	return limit, nil
}

func formatBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// activeStages tracks staging folders and temp join files currently in use by this process
// so concurrent extractions never remove each other's active stage.
var activeStages sync.Map // cleaned path -> struct{}

func trackActiveStage(p string) func() {
	clean := filepath.Clean(p)
	activeStages.Store(clean, struct{}{})
	return func() { activeStages.Delete(clean) }
}

// removeStaleStages deletes staging folders and partly joined files left
// behind by a run that was killed, skipping any stage currently active in this process.
func removeStaleStages(dest string) {
	entries, err := os.ReadDir(dest)
	if err != nil {
		return
	}
	for _, ent := range entries {
		full := filepath.Clean(filepath.Join(dest, ent.Name()))
		if _, active := activeStages.Load(full); active {
			continue
		}
		switch {
		case ent.IsDir() && strings.HasPrefix(ent.Name(), stagePrefix):
			_ = os.RemoveAll(full)
		case ent.Type().IsRegular() && strings.HasPrefix(ent.Name(), stagePrefix+"join-"):
			_ = os.Remove(full)
		}
	}
}

// writeStage streams every planned file into the staging folder.
func (a *archive) writeStage(ctx context.Context, opts Options, password string, plan []planned, stage string, total, limit int64) (int64, error) {
	src, err := a.open(password)
	if err != nil {
		return 0, err
	}
	defer src.Close()

	ratio, floor := opts.MaxRatio, opts.RatioFloor
	if ratio <= 0 {
		ratio = defaultMaxRatio
	}
	if floor <= 0 {
		floor = defaultRatioFloor
	}
	buf := make([]byte, copyBufferSize)
	var done int64
	lastReport := time.Now()
	report := func(name string, index int, force bool) {
		if opts.Progress == nil || (!force && time.Since(lastReport) < progressInterval) {
			return
		}
		lastReport = time.Now()
		opts.Progress(Progress{Archive: a.name, Entry: name, BytesDone: done, BytesTotal: total, EntriesDone: index, EntriesTotal: len(plan)})
	}
	for i := range plan {
		p := &plan[i]
		e, err := src.next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return 0, &Error{Kind: KindCorrupt, Archive: a.name, Detail: "its contents changed while it was being read"}
			}
			return 0, err
		}
		if e.name != p.name || e.dir != p.dir {
			return 0, &Error{Kind: KindCorrupt, Archive: a.name, Detail: "its contents changed while it was being read"}
		}
		target := filepath.Join(stage, filepath.FromSlash(p.rel))
		if p.dir {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return 0, classify(a.name, err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return 0, classify(a.name, err)
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil && !isDiskFull(err) {
			// Some file systems refuse names they cannot encode; fall back
			// to a plain name rather than failing the whole archive.
			p.rel = path.Join(path.Dir(p.rel), fmt.Sprintf("file-%d%s", i+1, plainExt(p.rel)))
			target = filepath.Join(stage, filepath.FromSlash(p.rel))
			out, err = os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		}
		if err != nil {
			return 0, classify(a.name, err)
		}
		var written int64
		copyErr := func() error {
			for {
				if err := ctx.Err(); err != nil {
					return classify(a.name, err)
				}
				n, rerr := src.Read(buf)
				if n > 0 {
					written += int64(n)
					done += int64(n)
					if p.size >= 0 && written > p.size {
						return &Error{Kind: KindCorrupt, Archive: a.name, Entry: p.name,
							Detail: fmt.Sprintf("%q holds more data than its header declares", displayName(p.name))}
					}
					if limit > 0 && done > limit {
						return &Error{Kind: KindTooLarge, Archive: a.name, Entry: p.name,
							Detail: fmt.Sprintf("it unpacks to more than the %s allowed", formatBytes(limit))}
					}
					if a.packed > 0 && done > floor && done/a.packed > ratio {
						return &Error{Kind: KindTooLarge, Archive: a.name, Entry: p.name,
							Detail: fmt.Sprintf("%s of archive unpacked past %s, which is how archive bombs are built", formatBytes(a.packed), formatBytes(done))}
					}
					if _, werr := out.Write(buf[:n]); werr != nil {
						return classify(a.name, werr)
					}
					report(p.rel, i, false)
				}
				if errors.Is(rerr, io.EOF) {
					return nil
				}
				if rerr != nil {
					return rerr
				}
			}
		}()
		closeErr := out.Close()
		if copyErr != nil {
			return 0, copyErr
		}
		if closeErr != nil {
			return 0, classify(a.name, closeErr)
		}
		if p.size >= 0 && written != p.size {
			return 0, &Error{Kind: KindCorrupt, Archive: a.name, Entry: p.name,
				Detail: fmt.Sprintf("%q is shorter than its header declares", displayName(p.name))}
		}
		if !p.modTime.IsZero() {
			_ = os.Chtimes(target, p.modTime, p.modTime)
		}
	}
	report("", len(plan), true)
	return done, nil
}

// rejectLockedInner refuses an archive whose payload is another archive that
// no known password opens: the standard shape of a fake release, where an
// accompanying text file sends the user to a website for the password.
// Judging an archive lists its whole folder, so each volume set is judged once
// and only the first maxInnerArchives are looked at.
func (a *archive) rejectLockedInner(ctx context.Context, opts Options, plan []planned, stage string) error {
	judged := 0
	seen := map[string]bool{}
	for _, p := range plan {
		if err := ctx.Err(); err != nil {
			return classify(a.name, err)
		}
		if judged >= maxInnerArchives {
			return nil
		}
		if p.dir {
			continue
		}
		inner := filepath.Join(stage, filepath.FromSlash(p.rel))
		if seen[inner] || sniffFormat(inner) == "" {
			continue
		}
		judged++
		in, err := locate(inner)
		if err != nil {
			continue
		}
		for _, v := range in.volumes {
			seen[v] = true
		}
		if in.locked(ctx, opts.Passwords) {
			return &Error{Kind: KindFake, Archive: a.name, Entry: p.name,
				Detail: fmt.Sprintf("it holds the password-protected archive %q and no known password opens it", path.Base(p.rel))}
		}
	}
	return nil
}

// locked reports whether the archive is encrypted and none of the passwords
// opens it. An archive that cannot be judged is reported as not locked.
func (a *archive) locked(ctx context.Context, passwords []string) bool {
	sawEncryption := false
	for _, pw := range append([]string{""}, passwords...) {
		opened, encrypted := a.tryPassword(ctx, pw)
		if opened {
			return false
		}
		sawEncryption = sawEncryption || encrypted
	}
	return sawEncryption
}

// tryPassword reports whether password reads the archive: every header, and
// the first bytes of its first encrypted file. When a built-in reader reports
// KindUnsupported (for example an encrypted ZIP with a password supplied), the
// archive cannot be judged here and is reported as opened so it is not falsely
// marked as fake.
func (a *archive) tryPassword(ctx context.Context, password string) (opened, encrypted bool) {
	src, err := a.open(password)
	if err != nil {
		k := KindOf(err)
		if k == KindUnsupported {
			return true, false
		}
		return false, k == KindPasswordRequired || k == KindWrongPassword
	}
	defer src.Close()
	probe := make([]byte, 1)
	for ctx.Err() == nil {
		e, err := src.next()
		if errors.Is(err, io.EOF) {
			return true, false
		}
		if err != nil {
			k := KindOf(err)
			if k == KindUnsupported {
				return true, false
			}
			return false, k == KindPasswordRequired || k == KindWrongPassword
		}
		if e.dir || !e.encrypted || e.size == 0 {
			continue
		}
		if _, err := src.Read(probe); err != nil && !errors.Is(err, io.EOF) {
			k := KindOf(err)
			if k == KindUnsupported {
				return true, false
			}
			return false, k == KindPasswordRequired || k == KindWrongPassword
		}
		return true, false
	}
	return true, false
}
