package downloads

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/nntp"
	"github.com/vibarr/vibarr/internal/unpack"
)

const (
	unpackFixtures     = "../unpack/testdata"
	fixturePayloadSum  = "14458145a190341fd866ff083e7b25767c87d3c6743226a43e95b94ed323d323"
	fixtureArchiveCode = "fixture-pass"
)

// stagedRelease copies archive fixtures into a fresh job folder. Each source
// is "<fixture path>" or "<fixture path>=<name in the job folder>". PATH is
// emptied so the test proves the work is done without any external tool.
func stagedRelease(t *testing.T, sources ...string) string {
	t.Helper()
	t.Setenv("PATH", t.TempDir())
	dir := t.TempDir()
	for _, source := range sources {
		from, name, renamed := strings.Cut(source, "=")
		if !renamed {
			name = filepath.Base(from)
		}
		data, err := os.ReadFile(filepath.Join(unpackFixtures, filepath.FromSlash(from)))
		if err != nil {
			t.Fatalf("read fixture: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatalf("stage %s: %v", name, err)
		}
	}
	return dir
}

func stagedSet(t *testing.T, folder string) string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(unpackFixtures, folder))
	if err != nil {
		t.Fatalf("read fixture folder: %v", err)
	}
	var sources []string
	for _, ent := range entries {
		sources = append(sources, folder+"/"+ent.Name())
	}
	return stagedRelease(t, sources...)
}

func jobFiles(t *testing.T, dir string) []string {
	t.Helper()
	var names []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			names = append(names, filepath.ToSlash(rel))
		}
		return err
	})
	if err != nil {
		t.Fatalf("walk job folder: %v", err)
	}
	sort.Strings(names)
	return names
}

func wantJobFiles(t *testing.T, dir string, want ...string) {
	t.Helper()
	sort.Strings(want)
	if got := jobFiles(t, dir); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("job folder holds %v, want %v", got, want)
	}
}

func wantPayload(t *testing.T, dir string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "payload.bin"))
	if err != nil {
		t.Fatalf("payload was not unpacked: %v", err)
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != fixturePayloadSum {
		t.Fatalf("unpacked payload differs from the source")
	}
}

func flipJobBytes(t *testing.T, path string, offset int64) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	buf := make([]byte, 16)
	if _, err := f.ReadAt(buf, offset); err != nil {
		t.Fatal(err)
	}
	for i := range buf {
		buf[i] ^= 0xff
	}
	if _, err := f.WriteAt(buf, offset); err != nil {
		t.Fatal(err)
	}
}

func finalize(dir string, missing int, password string) error {
	return finalizeNativeJob(context.Background(), dir, missing, 40, password)
}

func TestFinalizeUnpacksRARSetsWithoutExternalTools(t *testing.T) {
	for _, set := range []string{"parts5", "parts4", "old4"} {
		t.Run(set, func(t *testing.T) {
			dir := stagedSet(t, set)
			if err := os.WriteFile(filepath.Join(dir, "set.sample.mkv"), []byte("sample clip"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := finalize(dir, 0, ""); err != nil {
				t.Fatalf("finalize: %v", err)
			}
			wantPayload(t, dir)
			wantJobFiles(t, dir, "notes.txt", "payload.bin", "set.sample.mkv")
		})
	}
}

func TestFinalizeUnpacksSevenZipSets(t *testing.T) {
	dir := stagedRelease(t, "sevenzip/split.7z.001", "sevenzip/split.7z.002", "sevenzip/split.7z.003", "sevenzip/split.7z.004")
	if err := finalize(dir, 0, ""); err != nil {
		t.Fatalf("finalize: %v", err)
	}
	wantPayload(t, dir)
	wantJobFiles(t, dir, "notes.txt", "payload.bin")
}

func TestFinalizeUsesTheReleasePassword(t *testing.T) {
	locked := []string{"locked/vol5.part1.rar", "locked/vol5.part2.rar", "locked/vol5.part3.rar", "locked/vol5.part4.rar"}
	t.Run("from the title", func(t *testing.T) {
		title, password := nntp.ExtractTitlePassword("Some.Release.2026 {{" + fixtureArchiveCode + "}}")
		if title != "Some.Release.2026" {
			t.Fatalf("unexpected title %q", title)
		}
		dir := stagedRelease(t, locked...)
		if err := finalize(dir, 0, password); err != nil {
			t.Fatalf("finalize: %v", err)
		}
		wantPayload(t, dir)
		wantJobFiles(t, dir, "payload.bin")
	})
	t.Run("from the NZB", func(t *testing.T) {
		nzb := `<?xml version="1.0"?><nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><head><meta type="password">` + fixtureArchiveCode +
			`</meta></head><file poster="p" date="1" subject="s"><groups><group>g</group></groups><segments><segment bytes="1" number="1">id@example</segment></segments></file></nzb>`
		parsed, err := nntp.ParseNZB([]byte(nzb))
		if err != nil {
			t.Fatalf("parse NZB: %v", err)
		}
		for _, archive := range []string{"locked/headers5.rar", "locked/data4.rar", "sevenzip/headers.7z"} {
			dir := stagedRelease(t, archive)
			if err := finalize(dir, 0, parsed.Password); err != nil {
				t.Fatalf("%s: %v", archive, err)
			}
			wantPayload(t, dir)
		}
	})
	t.Run("missing", func(t *testing.T) {
		dir := stagedRelease(t, locked...)
		before := jobFiles(t, dir)
		err := finalize(dir, 0, "")
		if !unpack.IsKind(err, unpack.KindPasswordRequired) || !strings.Contains(err.Error(), "password-protected and no password was supplied") {
			t.Fatalf("expected a plain missing-password message, got %v", err)
		}
		wantJobFiles(t, dir, before...)
	})
	t.Run("wrong", func(t *testing.T) {
		dir := stagedRelease(t, locked...)
		before := jobFiles(t, dir)
		err := finalize(dir, 0, "not-the-password")
		if !unpack.IsKind(err, unpack.KindWrongPassword) || !strings.Contains(err.Error(), "the password supplied for") {
			t.Fatalf("expected a plain wrong-password message, got %v", err)
		}
		wantJobFiles(t, dir, before...)
	})
}

func TestFinalizeUnpacksVolumesWithScrambledNames(t *testing.T) {
	dir := stagedRelease(t,
		"parts5/set.part1.rar=7c1e9a40d2", "parts5/set.part2.rar=03bb5f6e11",
		"parts5/set.part3.rar=e90a77c3f8", "parts5/set.part4.rar=5d2c8b19a6")
	if err := finalize(dir, 0, ""); err != nil {
		t.Fatalf("finalize: %v", err)
	}
	wantPayload(t, dir)
	wantJobFiles(t, dir, "notes.txt", "payload.bin")
}

func TestFinalizeRestoresScrambledNamesFromTheRecoverySet(t *testing.T) {
	dir := stagedRelease(t,
		"par2/set.part1.rar=aa01.bin", "par2/set.part2.rar=bb02.bin", "par2/set.part3.rar=cc03.bin", "par2/set.part4.rar=dd04.bin",
		"par2/set.par2", "par2/set.vol0+2.par2", "par2/set.vol2+4.par2")
	if err := finalize(dir, 0, ""); err != nil {
		t.Fatalf("finalize: %v", err)
	}
	wantPayload(t, dir)
	wantJobFiles(t, dir, "notes.txt", "payload.bin")
}

func TestFinalizeUnpacksArchivesInsideArchives(t *testing.T) {
	for archive, want := range map[string][]string{
		"nested/rar_in_rar.rar": {"payload.bin"},
		"nested/zip_in_rar.rar": {"notes.txt"},
		"nested/iso_in_rar.rar": {"disc.iso"},
	} {
		dir := stagedRelease(t, archive)
		if err := finalize(dir, 0, ""); err != nil {
			t.Fatalf("%s: %v", archive, err)
		}
		wantJobFiles(t, dir, want...)
	}
}

func TestFinalizeReportsMissingVolumes(t *testing.T) {
	cases := []struct{ set, remove string }{
		{"parts5", "set.part3.rar"}, {"parts5", "set.part1.rar"}, {"old4", "set.rar"}, {"old4", "set.r01"},
	}
	for _, tc := range cases {
		t.Run(tc.set+"/"+tc.remove, func(t *testing.T) {
			dir := stagedSet(t, tc.set)
			if err := os.Remove(filepath.Join(dir, tc.remove)); err != nil {
				t.Fatal(err)
			}
			before := jobFiles(t, dir)
			err := finalize(dir, 0, "")
			if !unpack.IsKind(err, unpack.KindMissingVolume) || !strings.Contains(err.Error(), "volume "+tc.remove+" is missing") {
				t.Fatalf("expected the missing volume to be named, got %v", err)
			}
			wantJobFiles(t, dir, before...)
		})
	}
}

func TestFinalizeRepairsBeforeUnpacking(t *testing.T) {
	t.Run("damaged volume found by the article count", func(t *testing.T) {
		dir := stagedSet(t, "par2")
		flipJobBytes(t, filepath.Join(dir, "set.part2.rar"), 1000)
		if err := finalize(dir, 1, ""); err != nil {
			t.Fatalf("finalize: %v", err)
		}
		wantPayload(t, dir)
		wantJobFiles(t, dir, "notes.txt", "payload.bin")
	})
	t.Run("damaged volume found while unpacking", func(t *testing.T) {
		dir := stagedSet(t, "par2")
		flipJobBytes(t, filepath.Join(dir, "set.part3.rar"), 900)
		if err := finalize(dir, 0, ""); err != nil {
			t.Fatalf("finalize: %v", err)
		}
		wantPayload(t, dir)
		wantJobFiles(t, dir, "notes.txt", "payload.bin")
	})
	t.Run("absent volume rebuilt", func(t *testing.T) {
		dir := stagedSet(t, "par2")
		if err := os.Remove(filepath.Join(dir, "set.part3.rar")); err != nil {
			t.Fatal(err)
		}
		if err := finalize(dir, 3, ""); err != nil {
			t.Fatalf("finalize: %v", err)
		}
		wantPayload(t, dir)
		wantJobFiles(t, dir, "notes.txt", "payload.bin")
	})
	t.Run("damage in three volumes and one absent", func(t *testing.T) {
		dir := stagedSet(t, "par2")
		for _, name := range []string{"set.part1.rar", "set.part2.rar", "set.part3.rar"} {
			flipJobBytes(t, filepath.Join(dir, name), 700)
		}
		if err := os.Remove(filepath.Join(dir, "set.part4.rar")); err != nil {
			t.Fatal(err)
		}
		if err := finalize(dir, 3, ""); err != nil {
			t.Fatalf("finalize: %v", err)
		}
		wantPayload(t, dir)
		wantJobFiles(t, dir, "notes.txt", "payload.bin")
	})
}

func TestFinalizeSaysHowManyRecoveryBlocksAreShort(t *testing.T) {
	dir := stagedSet(t, "par2")
	flipJobBytes(t, filepath.Join(dir, "set.part1.rar"), 700)
	for _, name := range []string{"set.part2.rar", "set.part3.rar"} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	before := jobFiles(t, dir)
	err := finalize(dir, 9, "")
	if !unpack.IsKind(err, unpack.KindCorrupt) || unpack.IsLocalFault(err) {
		t.Fatalf("expected a repair failure blamed on the release, got %v", err)
	}
	for _, want := range []string{"3 damaged or missing file(s)", "needs 9 recovery block(s) and 6 are available"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message %q should mention %q", err.Error(), want)
		}
	}
	wantJobFiles(t, dir, before...)
}

func TestFinalizeFailsDamagedDownloadsThatCannotBeRepaired(t *testing.T) {
	t.Run("missing articles and no recovery set", func(t *testing.T) {
		dir := stagedSet(t, "parts5")
		flipJobBytes(t, filepath.Join(dir, "set.part2.rar"), 1000)
		before := jobFiles(t, dir)
		err := finalize(dir, 2, "")
		if err == nil || !strings.Contains(err.Error(), "2/40 missing articles") || !strings.Contains(err.Error(), "no PAR2 recovery blocks") {
			t.Fatalf("expected the missing-article message, got %v", err)
		}
		wantJobFiles(t, dir, before...)
	})
	t.Run("checksum list disagrees", func(t *testing.T) {
		dir := stagedSet(t, "parts5")
		if err := os.WriteFile(filepath.Join(dir, "set.sfv"), []byte("set.part1.rar 00000000\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		before := jobFiles(t, dir)
		if err := finalize(dir, 0, ""); !unpack.IsKind(err, unpack.KindCorrupt) {
			t.Fatalf("expected a checksum failure, got %v", err)
		}
		wantJobFiles(t, dir, before...)
	})
	t.Run("damage without any recovery set", func(t *testing.T) {
		dir := stagedSet(t, "old4")
		flipJobBytes(t, filepath.Join(dir, "set.r00"), 1000)
		before := jobFiles(t, dir)
		if err := finalize(dir, 0, ""); !unpack.IsKind(err, unpack.KindCorrupt) {
			t.Fatalf("expected a damage report, got %v", err)
		}
		wantJobFiles(t, dir, before...)
	})
}

func TestFinalizeRejectsFakeReleases(t *testing.T) {
	for _, archive := range []string{"fake/only_exe.rar", "fake/locked_inner.rar"} {
		t.Run(archive, func(t *testing.T) {
			dir := stagedRelease(t, archive)
			err := finalize(dir, 0, "")
			if !unpack.IsKind(err, unpack.KindFake) || !strings.Contains(err.Error(), "looks like a fake release") {
				t.Fatalf("expected the release to be rejected as fake, got %v", err)
			}
			if unpack.IsLocalFault(err) {
				t.Fatalf("a fake release is not a fault of this installation")
			}
			wantJobFiles(t, dir, filepath.Base(archive))
		})
	}
}

func TestFinalizeRejectsLinksInsideArchives(t *testing.T) {
	dir := stagedRelease(t, "hostile/symlink5.rar")
	if err := finalize(dir, 0, ""); !unpack.IsKind(err, unpack.KindUnsafe) {
		t.Fatalf("expected the archive to be refused, got %v", err)
	}
	wantJobFiles(t, dir, "symlink5.rar")
}

func TestFinalizeJoinsPlainSplitFiles(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	dir := t.TempDir()
	whole := []byte(strings.Repeat("\x1a\x45\xdf\xa3 split matroska stream ", 400))
	for i, name := range []string{"film.mkv.001", "film.mkv.002", "film.mkv.003"} {
		third := len(whole) / 3
		end := (i + 1) * third
		if i == 2 {
			end = len(whole)
		}
		if err := os.WriteFile(filepath.Join(dir, name), whole[i*third:end], 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := finalize(dir, 0, ""); err != nil {
		t.Fatalf("finalize: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "film.mkv"))
	if err != nil || string(got) != string(whole) {
		t.Fatalf("split file was not joined correctly: %v", err)
	}
	wantJobFiles(t, dir, "film.mkv")
}

func TestFinalizeKeepsOtherArchivesThatShareANamePrefix(t *testing.T) {
	dir := stagedRelease(t, "nested/iso_in_rar.rar=show.rar", "sevenzip/plain.7z=show.extras.7z")
	if err := finalize(dir, 0, ""); err != nil {
		t.Fatalf("finalize: %v", err)
	}
	wantPayload(t, dir)
	wantJobFiles(t, dir, "disc.iso", "notes.txt", "payload.bin")
}

func TestFinalizeUnpacksEveryVolumeNumberingStyle(t *testing.T) {
	t.Run("four-digit part numbers", func(t *testing.T) {
		dir := stagedRelease(t,
			"parts5/set.part1.rar=set.part0001.rar", "parts5/set.part2.rar=set.part0002.rar",
			"parts5/set.part3.rar=set.part0003.rar", "parts5/set.part4.rar=set.part0004.rar")
		if err := finalize(dir, 0, ""); err != nil {
			t.Fatalf("finalize: %v", err)
		}
		wantPayload(t, dir)
		wantJobFiles(t, dir, "notes.txt", "payload.bin")
	})
	t.Run("single archive whose name contains .part", func(t *testing.T) {
		dir := stagedRelease(t, "single/packed5.rar=birthday.party.rar")
		if err := finalize(dir, 0, ""); err != nil {
			t.Fatalf("finalize: %v", err)
		}
		wantPayload(t, dir)
		wantJobFiles(t, dir, "notes.txt", "payload.bin")
	})
}

func TestFinalizeUnpackingZipKeepsExistingFiles(t *testing.T) {
	dir := stagedRelease(t, "nested/zip_in_rar.rar")
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("already here"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := finalize(dir, 0, ""); err != nil {
		t.Fatalf("finalize: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "notes.txt")); string(got) != "already here" {
		t.Fatalf("an existing file was overwritten")
	}
	wantJobFiles(t, dir, "notes (2).txt", "notes.txt")
}
