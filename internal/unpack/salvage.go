package unpack

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const salvagePrefix = ".vibarr-salvage-"

var (
	salvageLink  = os.Link
	salvageWrite = (*os.File).Write
)

// SalvageUnposted writes out protected files that are absent from dir but stored inside a RAR
// archive there, as far as the archive can still be read: recovery sets that also cover the
// unpacked source then only have to repair the damage, not rebuild the whole file. Damaged parts
// are kept as read. It returns the paths written, files first and then the folders made for them,
// deepest first; the caller removes them in that order once the repair is done. When a write fails,
// such as on a full drive, everything written so far is removed and nothing is returned.
func SalvageUnposted(ctx context.Context, dir string, report *Par2Report) []string {
	removeStaleSalvage(dir)
	if report == nil {
		return nil
	}
	wanted := map[string]salvageWant{}
	for _, f := range report.Files {
		if f.Missing && f.BadBlocks > 0 && f.Blocks > 0 && !looksLikeVolume(filepath.Base(f.Name)) {
			block := f.SliceSize
			avail := f.SetRecoveryBlocks
			if block <= 0 {
				block = (f.Size + int64(f.Blocks) - 1) / int64(f.Blocks)
				avail = report.BlocksAvailable
			}
			var maxGap int64
			if block > 0 && avail > 0 {
				if block > math.MaxInt64/int64(avail) {
					maxGap = math.MaxInt64
				} else {
					maxGap = block * int64(avail)
				}
			}
			wanted[strings.ReplaceAll(f.Name, "\\", "/")] = salvageWant{size: f.Size, maxGap: maxGap}
		}
	}
	if len(wanted) == 0 {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var written, made []string
	seen := map[string]bool{}
	failed := false
	for _, ent := range entries {
		if len(wanted) == 0 || ctx.Err() != nil {
			break
		}
		if !ent.Type().IsRegular() || !strings.HasSuffix(strings.ToLower(ent.Name()), ".rar") {
			continue
		}
		a, err := locate(filepath.Join(dir, ent.Name()))
		if err != nil || a.format != "rar" || len(a.volumes) == 0 || seen[a.volumes[0]] {
			continue
		}
		seen[a.volumes[0]] = true
		files, dirs, err := salvageFrom(ctx, dir, a, wanted)
		written = append(written, files...)
		made = append(made, dirs...)
		if err != nil {
			failed = true
			break
		}
	}
	sort.SliceStable(made, func(i, j int) bool {
		return strings.Count(made[i], string(filepath.Separator)) > strings.Count(made[j], string(filepath.Separator))
	})
	written = append(written, made...)
	if failed {
		for _, p := range written {
			_ = os.Remove(p)
		}
		return nil
	}
	return written
}

// salvageWant is a protected file to take out of an archive: its size, and the most bytes that
// may be missing from what the archive gives, which the recovery blocks could still rebuild.
type salvageWant struct {
	size, maxGap int64
}

// salvageFrom takes the wanted files out of one archive. The error is only for a failed write.
func salvageFrom(ctx context.Context, dir string, a *archive, wanted map[string]salvageWant) (written, made []string, err error) {
	src, err := a.open("")
	if err != nil {
		return nil, nil, nil
	}
	defer src.Close()
	// The size limit covers everything taken out of the archive, as it does when unpacking.
	left := int64(math.MaxInt64)
	if a.packed > 0 && a.packed < math.MaxInt64/defaultMaxRatio {
		left = max(defaultRatioFloor, a.packed*defaultMaxRatio)
	}
	for len(wanted) > 0 && ctx.Err() == nil {
		e, err := src.next()
		if err != nil {
			return written, made, nil
		}
		name := strings.ReplaceAll(e.name, "\\", "/")
		want, ok := wanted[name]
		if !ok || e.dir || e.special != "" || e.encrypted || (e.size >= 0 && e.size != want.size) {
			continue
		}
		delete(wanted, name)
		if want.size > left {
			continue
		}
		target, ok := par2Path(dir, name)
		if !ok {
			continue
		}
		p, dirs, ok, werr := salvageEntry(ctx, dir, src, target, want)
		if werr != nil {
			return written, made, werr
		}
		if ok {
			left -= want.size
			written = append(written, p)
			made = append(made, dirs...)
		}
	}
	return written, made, nil
}

// salvageEntry copies the current entry to target through a temporary file and pads it to its
// size, so its blocks line up with the recovery set. It also returns the folders it had to make,
// and the error of a failed write.
func salvageEntry(ctx context.Context, rootDir string, src source, target string, want salvageWant) (p string, made []string, ok bool, writeErr error) {
	size := want.size
	if _, err := os.Lstat(target); err == nil {
		return "", nil, false, nil
	}
	targetDir := filepath.Dir(target)
	createdDirs := missingParents(targetDir, rootDir)
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return "", nil, false, nil
	}
	cleanupCreatedDirs := func() {
		for _, d := range createdDirs {
			if os.Remove(d) != nil {
				break
			}
		}
	}
	out, err := createSalvageTemp(targetDir)
	if err != nil {
		cleanupCreatedDirs()
		return "", nil, false, nil
	}
	tmp := out.Name()
	buf := make([]byte, copyBufferSize)
	var n int64
	for n < size && ctx.Err() == nil {
		want := int64(len(buf))
		if size-n < want {
			want = size - n
		}
		got, rerr := src.Read(buf[:want])
		if got > 0 {
			if _, werr := salvageWrite(out, buf[:got]); werr != nil {
				writeErr = werr
				break
			}
			n += int64(got)
		}
		if rerr != nil {
			break
		}
	}
	ok = ctx.Err() == nil && writeErr == nil && n > 0 && size-n <= want.maxGap && out.Truncate(size) == nil
	if cerr := out.Close(); cerr != nil {
		ok = false
	}
	if ok {
		if err := salvageLink(tmp, target); err != nil {
			// Not every file system has hard links; the name was free a moment ago.
			if _, statErr := os.Lstat(target); statErr == nil || os.Rename(tmp, target) != nil {
				ok = false
			}
		}
	}
	_ = os.Remove(tmp)
	if !ok {
		cleanupCreatedDirs()
		return "", nil, false, writeErr
	}
	return target, createdDirs, true, nil
}

// createSalvageTemp opens a uniquely named temporary file with the mode extracted files get.
func createSalvageTemp(dir string) (*os.File, error) {
	for range 8 {
		var suffix [8]byte
		if _, err := rand.Read(suffix[:]); err != nil {
			return nil, err
		}
		name := filepath.Join(dir, salvagePrefix+hex.EncodeToString(suffix[:]))
		out, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil || !errors.Is(err, fs.ErrExist) {
			return out, err
		}
	}
	return nil, fs.ErrExist
}

// missingParents returns non-existent directories from targetDir up toward (but excluding) rootDir,
// ordered deepest-first so they can be pruned cleanly if salvage fails.
func missingParents(targetDir, rootDir string) []string {
	cleanRoot := filepath.Clean(rootDir)
	cur := filepath.Clean(targetDir)
	var missing []string
	for cur != cleanRoot && cur != "." && cur != string(filepath.Separator) {
		if _, err := os.Lstat(cur); err == nil {
			break
		}
		missing = append(missing, cur)
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return missing
}

func removeStaleSalvage(dir string) {
	cleanRoot := filepath.Clean(dir)
	var touchedDirs []string
	_ = filepath.WalkDir(cleanRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if d.Type().IsRegular() && strings.HasPrefix(d.Name(), salvagePrefix) {
			if os.Remove(path) == nil {
				if parent := filepath.Dir(path); parent != cleanRoot {
					touchedDirs = append(touchedDirs, parent)
				}
			}
		}
		return nil
	})
	for _, parent := range touchedDirs {
		cur := parent
		for cur != cleanRoot && cur != "." && cur != string(filepath.Separator) {
			if os.Remove(cur) != nil {
				break
			}
			next := filepath.Dir(cur)
			if next == cur {
				break
			}
			cur = next
		}
	}
}
