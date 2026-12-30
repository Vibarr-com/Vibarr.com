package unpack

import (
	"context"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"testing"
)

func TestCheckSFVMatchesNamesWithoutRegardToCase(t *testing.T) {
	dir := t.TempDir()
	data := []byte("payload")
	if err := os.WriteFile(filepath.Join(dir, "a.bin"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "Sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Sub", "b.bin"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := crc32.ChecksumIEEE(data)
	sfv := fmt.Sprintf("; comment\nA.BIN %08x\nsub\\B.BIN %08x\n", sum, sum)
	if err := os.WriteFile(filepath.Join(dir, "set.sfv"), []byte(sfv), 0o644); err != nil {
		t.Fatal(err)
	}
	report, err := CheckSFV(context.Background(), dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if report.Checked != 2 || len(report.Missing) != 0 || len(report.Damaged) != 0 {
		t.Fatalf("expected 2 checked and nothing missing or damaged, got %+v", report)
	}
}

func TestCheckSFVStillReportsDamageUnderAnotherCase(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.bin"), []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "set.sfv"), []byte("A.BIN 00000001\ngone.bin 00000001\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	report, err := CheckSFV(context.Background(), dir)
	wantKind(t, err, KindCorrupt)
	if len(report.Damaged) != 1 || len(report.Missing) != 1 {
		t.Fatalf("expected one damaged and one missing, got %+v", report)
	}
}

func TestCheckSFVSkipsFolders(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "extras"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "set.sfv"), []byte("extras 00000000\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	report, err := CheckSFV(context.Background(), dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if report.Checked != 0 {
		t.Fatalf("a folder must not be counted, got %+v", report)
	}
}
