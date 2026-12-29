package unpack

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// stageInner fills a staging folder with n small archives and returns the plan that lists them.
func stageInner(t *testing.T, n int, content []byte) (string, []planned) {
	t.Helper()
	stage := t.TempDir()
	plan := make([]planned, n)
	for i := range plan {
		name := fmt.Sprintf("file%05d.dat", i)
		if err := os.WriteFile(filepath.Join(stage, name), content, 0o644); err != nil {
			t.Fatal(err)
		}
		plan[i] = planned{entry: entry{name: name}, rel: name}
	}
	return stage, plan
}

func TestCancellingStopsTheCheckOfInnerArchives(t *testing.T) {
	stage, plan := stageInner(t, 3, rar5Signature)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := (&archive{name: "outer.rar"}).rejectLockedInner(ctx, Options{}, plan, stage)
	wantKind(t, err, KindCancelled)
}

// Judging one inner archive lists the whole folder, so an archive full of tiny ones must not be
// judged file by file to the end.
func TestOnlySoManyInnerArchivesAreJudged(t *testing.T) {
	locked, err := os.ReadFile(filepath.Join("testdata", "nested", "rar_in_rar.rar"))
	if err != nil {
		t.Fatal(err)
	}
	stage, plan := stageInner(t, maxInnerArchives+5, locked)
	// Every file is a readable archive but the last one, which only reports a locked header.
	last := plan[len(plan)-1]
	header := append(append([]byte{}, rar5Signature...), rarBlock([]byte{4, 0, 0, 0, 15, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16})...)
	if err := os.WriteFile(filepath.Join(stage, last.rel), header, 0o644); err != nil {
		t.Fatal(err)
	}
	outer := &archive{name: "outer.rar"}
	wantKind(t, outer.rejectLockedInner(context.Background(), Options{}, plan[len(plan)-1:], stage), KindFake)
	if err := outer.rejectLockedInner(context.Background(), Options{}, plan, stage); err != nil {
		t.Fatalf("archives past the limit were judged: %v", err)
	}
}
