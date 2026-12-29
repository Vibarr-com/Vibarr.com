package downloads

import (
	"context"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeVolumeSFV(t *testing.T, dir string, names ...string) {
	t.Helper()
	var b strings.Builder
	for _, n := range names {
		data, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "%s %08x\n", n, crc32.ChecksumIEEE(data))
	}
	if err := os.WriteFile(filepath.Join(dir, "set.sfv"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

func restageVolume(t *testing.T, folder, name, dir string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(unpackFixtures, folder, name))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// An unpack interrupted after one archive set was extracted and some of its volumes deleted
// resumes cleanly: the deleted volumes are not counted as damage and the other archive is
// still unpacked.
func TestFinalizeResumesInterruptedUnpack(t *testing.T) {
	for _, tc := range []struct {
		name    string
		folder  string
		sfv     bool
		restage []string
	}{
		{name: "checked by PAR2", folder: "par2", restage: []string{"set.part3.rar", "set.part4.rar"}},
		{name: "checked by PAR2, every volume deleted", folder: "par2"},
		{name: "checked by SFV", folder: "parts5", sfv: true, restage: []string{"set.part4.rar"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := stagedSet(t, tc.folder)
			if tc.sfv {
				writeVolumeSFV(t, dir, "set.part1.rar", "set.part2.rar", "set.part3.rar", "set.part4.rar")
			}
			writeZip(t, filepath.Join(dir, "bonus.zip"), []zipEntry{{name: "bonus.txt", data: []byte("second archive of the release")}})

			// First run: the RAR set is extracted and its volumes deleted, then the run stops
			// before the zip is reached. Some deletions never happened.
			if err := unpackArchive(context.Background(), dir, filepath.Join(dir, "set.part1.rar"), "", 0, nil); err != nil {
				t.Fatalf("first unpack: %v", err)
			}
			for _, name := range tc.restage {
				restageVolume(t, tc.folder, name, dir)
			}

			if err := finalize(dir, 0, ""); err != nil {
				t.Fatalf("resumed unpack failed: %v", err)
			}
			wantPayload(t, dir)
			wantJobFiles(t, dir, "bonus.txt", "notes.txt", "payload.bin")
		})
	}
}

// A release cannot bring its own unpack marker to skip checks.
func TestFinalizeRejectsReleaseCarryingUnpackMarker(t *testing.T) {
	dir := stagedSet(t, "parts5")
	writeZip(t, filepath.Join(dir, "bonus.zip"), []zipEntry{{name: ".vibarr-unpacked.json", data: []byte(`{"version":1,"sets":[{"archive":"set.part1.rar","volumes":["set.part1.rar"]}]}`)}})
	if err := finalize(dir, 0, ""); err == nil {
		t.Fatal("an archive holding the unpack marker must not unpack")
	}
}
