package unpack

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// A crafted recovery set can list thousands of absent files that all have the size of a file in the
// folder. Looking for those files under other names must read each file in the folder once, not once
// for every listed file.
func TestPar2RenameProbeReadsEachFileOnce(t *testing.T) {
	const (
		sliceSize = 4096
		fileSize  = 4 * sliceSize
		listed    = 60
		onDisk    = 30
	)
	dir := t.TempDir()
	var names []string
	for i := 0; i < listed; i++ {
		name := fmt.Sprintf("listed%02d.bin", i)
		writeRandomFile(t, filepath.Join(dir, name), fileSize, int64(1000+i))
		names = append(names, name)
	}
	writePar2Set(t, dir, sliceSize, 1, names...)
	for _, name := range names {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < onDisk; i++ {
		writeRandomFile(t, filepath.Join(dir, fmt.Sprintf("other%02d", i)), fileSize, int64(5000+i))
	}

	sets, _, _, err := loadPar2Sets(context.Background(), dir)
	if err != nil || len(sets) != 1 {
		t.Fatalf("load: %v, %d sets", err, len(sets))
	}
	set := sets[0]
	if _, _, err := set.locate(context.Background(), dir, &Par2Report{Renamed: map[string]string{}}); err != nil {
		t.Fatal(err)
	}
	if max := int64(onDisk * 4); set.probedSlices > max {
		t.Fatalf("hashed %d slices looking for renamed files, want at most %d (each file in the folder once)", set.probedSlices, max)
	}
}

// cancelWhen is a context that is cancelled from the moment done reports true.
type cancelWhen struct {
	context.Context
	done func() bool
}

func (c cancelWhen) Err() error {
	if c.done() {
		return context.Canceled
	}
	return nil
}

func TestPar2RenameProbeStopsWhenCancelled(t *testing.T) {
	const (
		sliceSize = 4096
		fileSize  = 4 * sliceSize
		onDisk    = 20
	)
	dir := t.TempDir()
	writeRandomFile(t, filepath.Join(dir, "listed.bin"), fileSize, 1)
	writePar2Set(t, dir, sliceSize, 1, "listed.bin")
	if err := os.Remove(filepath.Join(dir, "listed.bin")); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < onDisk; i++ {
		writeRandomFile(t, filepath.Join(dir, fmt.Sprintf("other%02d", i)), fileSize, int64(100+i))
	}

	for _, allowed := range []int64{0, 2} {
		sets, _, _, err := loadPar2Sets(context.Background(), dir)
		if err != nil || len(sets) != 1 {
			t.Fatalf("load: %v, %d sets", err, len(sets))
		}
		set := sets[0]
		ctx := cancelWhen{context.Background(), func() bool { return set.probedSlices >= allowed }}
		_, _, err = set.locate(ctx, dir, &Par2Report{Renamed: map[string]string{}})
		wantKind(t, err, KindCancelled)
		if set.probedSlices != allowed {
			t.Fatalf("hashed %d slices, want to stop at %d once cancelled", set.probedSlices, allowed)
		}
	}
}
