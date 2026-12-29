package unpack

import (
	"bytes"
	"context"
	"crypto/md5"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"sync"
)

const (
	par2DefaultMemory = 256 << 20
	par2MinChunk      = 4 << 10
)

// par2Slice locates one slice of a protected file on disk.
type par2Slice struct {
	state  *par2State
	index  int   // slice number within the set
	offset int64 // offset within the file
	length int64 // bytes of real data; the rest of the slice is zero padding
}

// repair rebuilds every damaged slice from the intact ones and the recovery
// slices, writing the result in place, then verifies the repaired files.
//
// Each recovery slice is a known linear combination of all input slices, so
// subtracting the intact inputs leaves a linear system in the damaged ones,
// which is solved by inverting its coefficient matrix. The slice data is
// processed in chunks so memory stays bounded however large the slices are.
//
// marker is written before the first file is touched and is left behind when the repair fails.
func (s *par2Set) repair(ctx context.Context, states []*par2State, opts Par2Options, marker string) error {
	gfInit()
	var intact, damaged []par2Slice
	total := 0
	for _, st := range states {
		bad := map[int]bool{}
		for _, i := range st.bad {
			bad[i] = true
		}
		for i := 0; i < st.file.slices(s.sliceSize); i++ {
			sl := par2Slice{state: st, index: st.file.first + i, offset: int64(i) * s.sliceSize, length: s.sliceSize}
			if rest := st.file.size - sl.offset; rest < sl.length {
				sl.length = rest
			}
			if bad[i] {
				damaged = append(damaged, sl)
			} else {
				intact = append(intact, sl)
			}
			total++
		}
	}

	// Prove the repair can succeed before any file is created or resized.
	var recovery []*par2Recovery
	var inverse [][]uint16
	if len(damaged) > 0 {
		var err error
		if recovery, inverse, err = s.solve(ctx, damaged, total); err != nil {
			return err
		}
	}
	if err := os.WriteFile(marker, []byte("repair in progress\n"), 0o644); err != nil {
		return classify("the download", err)
	}
	files, err := openRepairTargets(states)
	defer func() {
		for _, f := range files {
			f.Close()
		}
	}()
	if err != nil {
		return classify("the download", err)
	}
	if len(damaged) > 0 {
		if err := s.rebuild(ctx, files, intact, damaged, recovery, inverse, total, opts); err != nil {
			return err
		}
	}
	for _, f := range files {
		if err := f.Sync(); err != nil {
			return classify("the download", err)
		}
	}
	for _, st := range states {
		if st.intact {
			continue
		}
		st.exists = true
		if err := s.verifyFile(ctx, st, func(int64) {}); err != nil {
			return classify("the download", err)
		}
		if !st.intact {
			return &Error{Kind: KindCorrupt, Archive: "the download",
				Detail: fmt.Sprintf("%q is still damaged after repair; the recovery data itself is damaged", displayName(st.file.name))}
		}
	}
	return nil
}

// openRepairTargets opens every protected file, creating missing ones and
// setting damaged ones to their recorded length.
func openRepairTargets(states []*par2State) (map[*par2State]*os.File, error) {
	files := map[*par2State]*os.File{}
	for _, st := range states {
		if st.intact {
			f, err := os.Open(st.path)
			if err != nil {
				return files, err
			}
			files[st] = f
			continue
		}
		if err := os.MkdirAll(filepath.Dir(st.path), 0o755); err != nil {
			return files, err
		}
		f, err := os.OpenFile(st.path, os.O_RDWR|os.O_CREATE, 0o644)
		if err != nil {
			return files, err
		}
		files[st] = f
		if err := f.Truncate(st.file.size); err != nil {
			return files, err
		}
	}
	return files, nil
}

// solve picks as many valid recovery slices as there are damaged slices and
// returns them with the inverse of the matrix that relates the two.
func (s *par2Set) solve(ctx context.Context, damaged []par2Slice, total int) ([]*par2Recovery, [][]uint16, error) {
	exponents := make([]uint32, 0, len(s.recovery))
	for e := range s.recovery {
		exponents = append(exponents, e)
	}
	sort.Slice(exponents, func(i, j int) bool { return exponents[i] < exponents[j] })
	logs := gfSliceLogs(total)
	need := len(damaged)
	// Cap the pure-Go O(n^2) matrix / O(n^3) solver so a crafted or extreme PAR2 set with tens of
	// thousands of damaged slices cannot OOM or stall the process; RepairWithPar2Tool can still
	// hand the set off to the external par2 CLI when installed.
	const par2MaxSolveBlocks = 2048
	if need > par2MaxSolveBlocks {
		return nil, nil, &Error{
			Kind:    KindCorrupt,
			Archive: "the download",
			Detail:  fmt.Sprintf("repair needs %d recovery blocks, exceeding the built-in solver limit (%d)", need, par2MaxSolveBlocks),
		}
	}

	var chosen []*par2Recovery
	next := 0
	// take appends valid recovery slices until need are chosen.
	take := func() error {
		for len(chosen) < need && next < len(exponents) {
			if err := ctx.Err(); err != nil {
				return classify("the download", err)
			}
			rec := s.recovery[exponents[next]]
			next++
			if s.recoveryValid(rec) {
				chosen = append(chosen, rec)
			}
		}
		if len(chosen) < need {
			return &Error{Kind: KindCorrupt, Archive: "the download",
				Detail: fmt.Sprintf("repair needs %d recovery block(s) and only %d usable ones were found", need, len(chosen))}
		}
		return nil
	}
	const maxSolveAttempts = 64
	for attempts := 0; attempts < maxSolveAttempts; attempts++ {
		if err := take(); err != nil {
			return nil, nil, err
		}
		matrix := make([][]uint16, need)
		for row, rec := range chosen {
			matrix[row] = make([]uint16, need)
			for col, sl := range damaged {
				matrix[row][col] = gfPowLog(logs[sl.index], rec.exponent)
			}
		}
		ok, cerr := gfInvertMatrixCtx(ctx, matrix)
		if cerr != nil {
			return nil, nil, classify("the download", cerr)
		}
		if ok {
			return chosen, matrix, nil
		}
		// This combination cannot be solved; swap the oldest choice for another slice.
		chosen = chosen[1:]
	}
	return nil, nil, &Error{
		Kind:    KindCorrupt,
		Archive: "the download",
		Detail:  "recovery blocks could not solve the damaged slices",
	}
}

// recoveryValid checks a recovery packet against its own checksum.
func (s *par2Set) recoveryValid(rec *par2Recovery) bool {
	if rec.length-par2HeaderSize-4 != s.sliceSize {
		return false
	}
	f, err := os.Open(rec.path)
	if err != nil {
		return false
	}
	defer f.Close()
	h := md5.New()
	if _, err := io.Copy(h, io.NewSectionReader(f, rec.packet+32, rec.length-32)); err != nil {
		return false
	}
	return bytes.Equal(h.Sum(nil), rec.md5[:])
}

// rebuild computes the damaged slices chunk by chunk and writes them out.
func (s *par2Set) rebuild(ctx context.Context, files map[*par2State]*os.File, intact, damaged []par2Slice,
	recovery []*par2Recovery, inverse [][]uint16, total int, opts Par2Options) error {
	need := len(damaged)
	memory := opts.MemoryBytes
	if memory <= 0 {
		memory = par2DefaultMemory
	}
	chunk := memory / int64(2*need+1)
	if chunk < par2MinChunk {
		chunk = par2MinChunk
	}
	if chunk > s.sliceSize {
		chunk = s.sliceSize
	}
	chunk &^= 7
	if chunk == 0 {
		chunk = s.sliceSize
	}

	recFiles := map[string]*os.File{}
	defer func() {
		for _, f := range recFiles {
			f.Close()
		}
	}()
	for _, rec := range recovery {
		if recFiles[rec.path] == nil {
			f, err := os.Open(rec.path)
			if err != nil {
				return classify("the download", err)
			}
			recFiles[rec.path] = f
		}
	}

	logs := gfSliceLogs(total)
	in := make([]byte, chunk)
	sums := makeBuffers(need, chunk)
	outs := makeBuffers(need, chunk)
	tables := make([]gfTable, need)
	pool := newStripePool()
	defer pool.close()

	for off := int64(0); off < s.sliceSize; off += chunk {
		n := chunk
		if rest := s.sliceSize - off; rest < n {
			n = rest
		}
		for i := range sums {
			clear(sums[i][:n])
			clear(outs[i][:n])
		}
		// Start from the recovery slices themselves.
		for row, rec := range recovery {
			if _, err := recFiles[rec.path].ReadAt(sums[row][:n], rec.packet+par2HeaderSize+4+off); err != nil {
				return classify("the download", err)
			}
		}
		// Remove the contribution of every intact input slice.
		for i, sl := range intact {
			if err := ctx.Err(); err != nil {
				return classify("the download", err)
			}
			if opts.Progress != nil && i%64 == 0 {
				within := float64(n) * float64(i) / float64(len(intact))
				opts.Progress("repair", (float64(off)+within)/float64(s.sliceSize))
			}
			if off >= sl.length {
				continue
			}
			have := n
			if rest := sl.length - off; rest < have {
				have = rest
			}
			if _, err := files[sl.state].ReadAt(in[:have], sl.offset+off); err != nil {
				return classify("the download", err)
			}
			clear(in[have:n])
			for row, rec := range recovery {
				tables[row].set(gfPowLog(logs[sl.index], rec.exponent))
			}
			pool.run(int(n), func(lo, hi int) {
				for row := range sums {
					tables[row].mulAdd(sums[row][lo:hi], in[lo:hi])
				}
			})
		}
		// Solve for the damaged slices.
		for row := 0; row < need; row++ {
			if err := ctx.Err(); err != nil {
				return classify("the download", err)
			}
			for col := 0; col < need; col++ {
				tables[col].set(inverse[col][row])
			}
			src := sums[row]
			pool.run(int(n), func(lo, hi int) {
				for col := range outs {
					tables[col].mulAdd(outs[col][lo:hi], src[lo:hi])
				}
			})
		}
		for col, sl := range damaged {
			if off >= sl.length {
				continue
			}
			have := n
			if rest := sl.length - off; rest < have {
				have = rest
			}
			if _, err := files[sl.state].WriteAt(outs[col][:have], sl.offset+off); err != nil {
				return classify("the download", err)
			}
		}
	}
	if opts.Progress != nil {
		opts.Progress("repair", 1)
	}
	return nil
}

func makeBuffers(count int, size int64) [][]byte {
	backing := make([]byte, int64(count)*size)
	out := make([][]byte, count)
	for i := range out {
		out[i] = backing[int64(i)*size : int64(i+1)*size]
	}
	return out
}

// stripePool runs a function over byte ranges of a buffer on several cores.
type stripePool struct {
	workers int
	jobs    chan func()
	wg      sync.WaitGroup
}

func newStripePool() *stripePool {
	p := &stripePool{workers: runtime.GOMAXPROCS(0), jobs: make(chan func())}
	for i := 0; i < p.workers; i++ {
		go func() {
			for job := range p.jobs {
				job()
				p.wg.Done()
			}
		}()
	}
	return p
}

func (p *stripePool) close() { close(p.jobs) }

// run splits [0,n) into stripes aligned to 8 bytes and calls fn on each.
func (p *stripePool) run(n int, fn func(lo, hi int)) {
	const minStripe = 16 << 10
	stripes := p.workers
	if n/minStripe < stripes {
		stripes = n / minStripe
	}
	if stripes <= 1 {
		fn(0, n)
		return
	}
	step := (n/stripes + 7) &^ 7
	for lo := 0; lo < n; lo += step {
		hi := lo + step
		if hi > n {
			hi = n
		}
		lo := lo
		p.wg.Add(1)
		p.jobs <- func() { fn(lo, hi) }
	}
	p.wg.Wait()
}
