package unpack

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// JoinResult describes what JoinSplitFiles did.
type JoinResult struct {
	// Joined lists the files that were assembled from numbered parts.
	Joined []string
	// Archives lists first parts that are archive volumes rather than plain
	// splits; they must be unpacked, not joined.
	Archives []string
}

// JoinSplitFiles assembles files that were cut into numbered parts
// (name.ext.001, name.ext.002, ...) without any archive format. The joined
// file is written under a temporary name and renamed into place, and the
// parts are removed only after that succeeded. freeBytes may be nil.
func JoinSplitFiles(ctx context.Context, dir string, freeBytes func(string) (uint64, error)) (*JoinResult, error) {
	removeStaleStages(dir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, classify("", err)
	}
	type part struct {
		number int
		path   string
	}
	sets := map[string][]part{}
	for _, ent := range entries {
		if !ent.Type().IsRegular() {
			continue
		}
		m := reNumbered.FindStringSubmatch(ent.Name())
		if m == nil || len(m[2]) != 3 || m[1] == "" {
			continue
		}
		n, _ := strconv.Atoi(m[2])
		sets[m[1]] = append(sets[m[1]], part{number: n, path: filepath.Join(dir, ent.Name())})
	}
	stems := make([]string, 0, len(sets))
	for stem := range sets {
		stems = append(stems, stem)
	}
	sort.Strings(stems)

	result := &JoinResult{}
	for _, stem := range stems {
		parts := sets[stem]
		sort.Slice(parts, func(i, j int) bool { return parts[i].number < parts[j].number })
		first := parts[0].number
		if len(parts) < 2 || first > 1 {
			continue
		}
		if sniffFormat(parts[0].path) != "" || strings.HasSuffix(strings.ToLower(stem), ".7z") {
			result.Archives = append(result.Archives, parts[0].path)
			continue
		}
		if defaultBlocked(stem) {
			continue
		}
		target := filepath.Join(dir, stem)
		if _, err := os.Lstat(target); err == nil {
			continue
		}
		var total int64
		paths := make([]string, len(parts))
		for i, p := range parts {
			if p.number != first+i {
				return result, &Error{Kind: KindMissingVolume, Archive: stem, Volume: fmt.Sprintf("%s.%03d", stem, first+i)}
			}
			st, err := os.Stat(p.path)
			if err != nil {
				return result, classify(stem, err)
			}
			total += st.Size()
			paths[i] = p.path
		}
		if freeBytes != nil {
			if free, err := freeBytes(dir); err == nil && uint64(total) > free {
				return result, &Error{Kind: KindDiskFull, Archive: stem,
					Detail: fmt.Sprintf("joining its parts needs %s and only %s is available", formatBytes(total), formatBytes(int64(free)))}
			}
		}
		if err := joinFiles(ctx, target, paths); err != nil {
			return result, classify(stem, err)
		}
		for _, p := range paths {
			_ = os.Remove(p)
		}
		result.Joined = append(result.Joined, target)
	}
	return result, nil
}

func joinFiles(ctx context.Context, target string, parts []string) (err error) {
	// os.CreateTemp would leave the finished file readable by this user only.
	name := filepath.Join(filepath.Dir(target), fmt.Sprintf("%sjoin-%d", stagePrefix, time.Now().UnixNano()))
	untrackTmp := trackActiveStage(name)
	tmp, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o666)
	if err != nil {
		untrackTmp()
		return err
	}
	defer func() {
		if err != nil {
			tmp.Close()
			_ = os.Remove(tmp.Name())
		}
		untrackTmp()
	}()
	buf := make([]byte, copyBufferSize)
	for _, p := range parts {
		if err = appendFile(ctx, tmp, p, buf); err != nil {
			return err
		}
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), target)
}

func appendFile(ctx context.Context, dst *os.File, path string, buf []byte) error {
	src, err := os.Open(path)
	if err != nil {
		return err
	}
	defer src.Close()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, rerr := src.Read(buf)
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return werr
			}
		}
		if rerr == io.EOF {
			return nil
		}
		if rerr != nil {
			return rerr
		}
	}
}
