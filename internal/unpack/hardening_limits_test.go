package unpack

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGFInvertMatrixRespectsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	m := [][]uint16{{1, 0}, {0, 1}}
	ok, err := gfInvertMatrixCtx(ctx, m)
	if ok || !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got ok=%v err=%v", ok, err)
	}
}

func TestPar2SolveRejectsExcessiveDamagedSlices(t *testing.T) {
	set := &par2Set{recovery: map[uint32]*par2Recovery{}}
	damaged := make([]par2Slice, 2049)
	_, _, err := set.solve(context.Background(), damaged, 0)
	if !IsKind(err, KindCorrupt) {
		t.Fatalf("expected KindCorrupt for >2048 damaged slices, got %v", err)
	}
}

func TestWithUTF8NamesPreservesProcessEnvironment(t *testing.T) {
	env := withUTF8Names(nil)
	if len(env) < 2 {
		t.Fatalf("expected inherited environment entries when env is nil, got %v", env)
	}
	foundUTF8 := false
	for _, kv := range env {
		key, val, _ := strings.Cut(kv, "=")
		if (key == "LC_CTYPE" || key == "LANG") && strings.Contains(strings.ToUpper(strings.ReplaceAll(val, "-", "")), "UTF8") {
			foundUTF8 = true
			break
		}
	}
	if !foundUTF8 {
		t.Fatalf("expected UTF-8 locale entry in %v", env)
	}
}

func TestCheckExternalOutputSizeEnforcesSpaceAndRatio(t *testing.T) {
	a := &archive{name: "bomb.zip", packed: 1024}
	opts := Options{MaxRatio: 100, RatioFloor: 64 << 10}
	if err := a.checkExternalOutputSize(opts, 0, 200<<10); !IsKind(err, KindTooLarge) {
		t.Fatalf("expected KindTooLarge for ratio bomb, got %v", err)
	}
	if err := a.checkExternalOutputSize(Options{}, 512<<10, 600<<10); !IsKind(err, KindDiskFull) {
		t.Fatalf("expected KindDiskFull when exceeding space limit, got %v", err)
	}
	if err := a.checkExternalOutputSize(opts, 1<<20, 32<<10); err != nil {
		t.Fatalf("expected safe output within ratio floor and space limit to pass, got %v", err)
	}
}

func TestRemoveStaleStagesSkipsActiveStages(t *testing.T) {
	dest := t.TempDir()
	activeDir, err := os.MkdirTemp(dest, stagePrefix)
	if err != nil {
		t.Fatal(err)
	}
	staleDir, err := os.MkdirTemp(dest, stagePrefix)
	if err != nil {
		t.Fatal(err)
	}
	untrack := trackActiveStage(activeDir)
	defer untrack()

	removeStaleStages(dest)

	if _, err := os.Stat(activeDir); err != nil {
		t.Fatalf("active stage directory must not be removed: %v", err)
	}
	if _, err := os.Stat(staleDir); !os.IsNotExist(err) {
		t.Fatalf("expected stale stage directory %s removed", filepath.Base(staleDir))
	}
}

func TestRarMaxDictionaryWithinSafeBound(t *testing.T) {
	if rarMaxDictionary > 128<<20 {
		t.Fatalf("expected rarMaxDictionary <= 128 MiB, got %d", rarMaxDictionary)
	}
}
