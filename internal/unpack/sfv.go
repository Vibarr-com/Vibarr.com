package unpack

import (
	"bufio"
	"context"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// SFVReport lists what an SFV checksum file says about the files it covers.
type SFVReport struct {
	Checked int
	Missing []string
	Damaged []string

	intact map[string]bool
}

// Intact reports whether a list holds the file name in dir with the checksum the file has.
func (r *SFVReport) Intact(dir, name string) bool {
	p, ok := par2Path(dir, name)
	return ok && r.intact[foldKey(p)]
}

// CheckSFV verifies the files listed in every .sfv file in dir against their
// CRC-32. SFV data can only detect damage, not repair it. A KindCorrupt error
// is returned, together with the report, when a listed file is missing or damaged.
func CheckSFV(ctx context.Context, dir string) (*SFVReport, error) {
	report := &SFVReport{intact: map[string]bool{}}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return report, classify("", err)
	}
	seen := map[string]bool{}
	done := unpackedIndex{}
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(strings.ToLower(ent.Name()), ".sfv") {
			continue
		}
		for name, want := range readSFV(filepath.Join(dir, ent.Name())) {
			p, ok := par2Path(dir, name)
			if !ok || seen[p] {
				continue
			}
			seen[p] = true
			st, err := os.Stat(p)
			if os.IsNotExist(err) {
				if actual, found := foldedPath(dir, p); found {
					p = actual
					st, err = os.Stat(p)
				}
			}
			if err == nil && st.IsDir() {
				continue
			}
			got, err := fileCRC32(ctx, p)
			switch {
			case os.IsNotExist(err) && done.has(p):
				continue
			case os.IsNotExist(err):
				report.Missing = append(report.Missing, name)
			case err != nil:
				return report, classify("", err)
			case got != want:
				report.Damaged = append(report.Damaged, name)
			default:
				report.intact[foldKey(p)] = true
			}
			report.Checked++
		}
	}
	if bad := len(report.Missing) + len(report.Damaged); bad > 0 {
		names := append(append([]string{}, report.Damaged...), report.Missing...)
		if len(names) > 3 {
			names = append(names[:3], fmt.Sprintf("and %d more", len(names)-3))
		}
		return report, &Error{Kind: KindCorrupt, Archive: "the download",
			Detail: fmt.Sprintf("%d file(s) are damaged and %d missing (%s), and there is no recovery data to repair them",
				len(report.Damaged), len(report.Missing), strings.Join(names, ", "))}
	}
	return report, nil
}

// foldedPath finds the file that p, a path below dir, names when the letter case of its
// folders or file name differs from what is on disk.
func foldedPath(dir, p string) (string, bool) {
	rel, err := filepath.Rel(dir, p)
	if err != nil {
		return "", false
	}
	current := dir
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		if exists(filepath.Join(current, part)) {
			current = filepath.Join(current, part)
			continue
		}
		entries, err := os.ReadDir(current)
		if err != nil {
			return "", false
		}
		actual := ""
		for _, ent := range entries {
			if foldKey(ent.Name()) == foldKey(part) {
				actual = ent.Name()
				break
			}
		}
		if actual == "" {
			return "", false
		}
		current = filepath.Join(current, actual)
	}
	return current, true
}

// readSFV parses "name checksum" lines; lines starting with ';' are comments.
func readSFV(path string) map[string]uint32 {
	out := map[string]uint32{}
	f, err := os.Open(path)
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(io.LimitReader(f, 4<<20))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, ";") {
			continue
		}
		cut := strings.LastIndexAny(line, " \t")
		if cut < 0 || len(line)-cut-1 != 8 {
			continue
		}
		sum, err := strconv.ParseUint(line[cut+1:], 16, 32)
		if err != nil {
			continue
		}
		out[strings.TrimSpace(line[:cut])] = uint32(sum)
	}
	return out
}

func fileCRC32(ctx context.Context, path string) (uint32, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	h := crc32.NewIEEE()
	buf := make([]byte, copyBufferSize)
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		n, err := f.Read(buf)
		h.Write(buf[:n])
		if err == io.EOF {
			return h.Sum32(), nil
		}
		if err != nil {
			return 0, err
		}
	}
}
