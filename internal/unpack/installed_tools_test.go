package unpack

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// installedToolsEnv turns on the tests that drive the real command-line
// tools. They are meant to run inside the container image, where the tools
// are installed, and are skipped everywhere else.
const installedToolsEnv = "VIBARR_UNPACK_TOOLS_TEST"

// toolCase is one archive handed to a single external tool. want is the
// expected error kind, or -1 for a successful unpack.
type toolCase struct {
	label, set, start string
	damage            func(t *testing.T, dir string)
	passwords         []string
	want              Kind
	volume            string
	sources           []string
}

const unpacked Kind = -1

func removeVolume(name string) func(*testing.T, string) {
	return func(t *testing.T, dir string) {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
}

func flipVolume(name string, offset int64) func(*testing.T, string) {
	return func(t *testing.T, dir string) { flipBytes(t, filepath.Join(dir, name), offset, 16) }
}

var (
	rightPassword = []string{"-not-it", fixturePassword}
	wrongPassword = []string{"not-it"}
	bothSources   = []string{"payload.bin", "notes.txt"}
	payloadOnly   = []string{"payload.bin"}
)

var rarToolCases = []toolCase{
	{label: "RAR5 stored", set: "single", start: "stored5.rar", want: unpacked, sources: bothSources},
	{label: "RAR5 compressed", set: "single", start: "packed5.rar", want: unpacked, sources: bothSources},
	{label: "RAR4 stored", set: "single", start: "stored4.rar", want: unpacked, sources: bothSources},
	{label: "RAR4 compressed", set: "single", start: "packed4.rar", want: unpacked, sources: bothSources},
	{label: "RAR5 volumes", set: "parts5", start: "set.part1.rar", want: unpacked, sources: bothSources},
	{label: "RAR5 volumes from a later one", set: "parts5", start: "set.part3.rar", want: unpacked, sources: bothSources},
	{label: "RAR4 volumes", set: "parts4", start: "set.part1.rar", want: unpacked, sources: bothSources},
	{label: "RAR4 old-style volumes", set: "old4", start: "set.rar", want: unpacked, sources: bothSources},
	{label: "RAR4 solid", set: "solid", start: "many4.rar", want: unpacked},
	{label: "RAR5 solid", set: "solid", start: "many5.rar", want: unpacked},
	{label: "awkward names", set: "names", start: "names5.rar", want: unpacked},
	{label: "RAR5 middle volume absent", set: "parts5", start: "set.part1.rar", damage: removeVolume("set.part3.rar"), want: KindMissingVolume, volume: "set.part3.rar"},
	{label: "RAR5 last volume absent", set: "parts5", start: "set.part1.rar", damage: removeVolume("set.part4.rar"), want: KindMissingVolume, volume: "set.part4.rar"},
	{label: "RAR4 old-style volume absent", set: "old4", start: "set.rar", damage: removeVolume("set.r01"), want: KindMissingVolume, volume: "set.r01"},
	{label: "RAR5 damaged volume", set: "parts5", start: "set.part1.rar", damage: flipVolume("set.part2.rar", 1000), want: KindCorrupt},
	{label: "RAR4 damaged volume", set: "parts4", start: "set.part1.rar", damage: flipVolume("set.part2.rar", 1000), want: KindCorrupt},
	{label: "link inside", set: "hostile", start: "symlink5.rar", want: KindUnsafe},
	{label: "program inside", set: "fake", start: "only_exe.rar", want: KindFake},
	{label: "RAR5 encrypted data, no password", set: "locked", start: "data5.rar", want: KindPasswordRequired},
	{label: "RAR5 encrypted data, wrong password", set: "locked", start: "data5.rar", passwords: wrongPassword, want: KindWrongPassword},
	{label: "RAR5 encrypted data", set: "locked", start: "data5.rar", passwords: rightPassword, want: unpacked, sources: payloadOnly},
	{label: "RAR5 encrypted headers, no password", set: "locked", start: "headers5.rar", want: KindPasswordRequired},
	{label: "RAR5 encrypted headers, wrong password", set: "locked", start: "headers5.rar", passwords: wrongPassword, want: KindWrongPassword},
	{label: "RAR5 encrypted headers", set: "locked", start: "headers5.rar", passwords: rightPassword, want: unpacked, sources: payloadOnly},
	{label: "RAR5 encrypted volumes", set: "locked", start: "vol5.part1.rar", passwords: rightPassword, want: unpacked, sources: payloadOnly},
	{label: "RAR4 encrypted data, no password", set: "locked", start: "data4.rar", want: KindPasswordRequired},
	{label: "RAR4 encrypted data, wrong password", set: "locked", start: "data4.rar", passwords: wrongPassword, want: KindWrongPassword},
	{label: "RAR4 encrypted data", set: "locked", start: "data4.rar", passwords: rightPassword, want: unpacked, sources: payloadOnly},
	{label: "RAR4 encrypted headers", set: "locked", start: "headers4.rar", passwords: rightPassword, want: unpacked, sources: payloadOnly},
}

var sevenZipToolCases = []toolCase{
	{label: "7z", set: "sevenzip", start: "plain.7z", want: unpacked, sources: bothSources},
	{label: "7z split", set: "sevenzip", start: "split.7z.001", want: unpacked, sources: bothSources},
	{label: "7z split, middle part absent", set: "sevenzip", start: "split.7z.001", damage: removeVolume("split.7z.002"), want: KindMissingVolume, volume: "split.7z.002"},
	{label: "7z split, last part absent", set: "sevenzip", start: "split.7z.001", damage: removeVolume("split.7z.004"), want: KindMissingVolume, volume: "split.7z.004"},
	{label: "7z split, damaged part", set: "sevenzip", start: "split.7z.001", damage: flipVolume("split.7z.002", 700), want: KindCorrupt},
	{label: "7z encrypted data, no password", set: "sevenzip", start: "data.7z", want: KindPasswordRequired},
	{label: "7z encrypted data, wrong password", set: "sevenzip", start: "data.7z", passwords: wrongPassword, want: KindWrongPassword},
	{label: "7z encrypted data", set: "sevenzip", start: "data.7z", passwords: rightPassword, want: unpacked, sources: payloadOnly},
	{label: "7z encrypted headers, no password", set: "sevenzip", start: "headers.7z", want: KindPasswordRequired},
	{label: "7z encrypted headers, wrong password", set: "sevenzip", start: "headers.7z", passwords: wrongPassword, want: KindWrongPassword},
	{label: "7z encrypted headers", set: "sevenzip", start: "headers.7z", passwords: rightPassword, want: unpacked, sources: payloadOnly},
}

// toolLimits lists archives a tool is known not to handle; the built-in
// readers unpack all of them. A listed case must still fail cleanly.
var toolLimits = map[string][]string{
	"unar": {"RAR5 solid", "RAR4 encrypted data", "RAR4 encrypted headers"},
}

func TestInstalledToolsOnTheCorpus(t *testing.T) {
	if os.Getenv(installedToolsEnv) == "" {
		t.Skipf("set %s=1 where the external tools are installed", installedToolsEnv)
	}
	every := externalTools
	t.Cleanup(func() { externalTools = every })
	ran := 0
	for _, tool := range every {
		name, bin := lookTool(tool.names)
		if bin == "" {
			continue
		}
		var cases []toolCase
		if contains(tool.formats, "rar") && toolReadsRAR(t, bin, name) {
			cases = append(cases, rarToolCases...)
		}
		if contains(tool.formats, "7z") {
			cases = append(cases, sevenZipToolCases...)
		}
		for _, tc := range cases {
			ran++
			t.Run(name+"/"+tc.label, func(t *testing.T) {
				externalTools = []externalTool{tool}
				dir := fixture(t, tc.set)
				if tc.damage != nil {
					tc.damage(t, dir)
				}
				before := tree(t, dir)
				dest := filepath.Join(t.TempDir(), "out")
				_, err := ExternalExtract(context.Background(), filepath.Join(dir, tc.start), Options{Dest: dest, Passwords: tc.passwords})
				if after := tree(t, dir); strings.Join(after, "|") != strings.Join(before, "|") {
					t.Errorf("the tool changed the download folder: %v", after)
				}
				if contains(toolLimits[name], tc.label) {
					if err == nil {
						t.Errorf("%s now handles this archive; remove it from the list of limits", name)
					}
					wantUntouched(t, dest)
					return
				}
				if tc.want == unpacked {
					if err != nil {
						t.Fatalf("unpack: %v", err)
					}
					wantSources(t, dest, tc.sources...)
					return
				}
				if tc.want == KindUnsafe && err == nil {
					// A tool may drop the link instead of failing; what
					// matters is that no link reaches the destination.
					for _, name := range tree(t, dest) {
						if info, statErr := os.Lstat(filepath.Join(dest, name)); statErr != nil || !info.Mode().IsRegular() {
							t.Errorf("%s is not a regular file", name)
						}
					}
					return
				}
				ue := wantKind(t, err, tc.want)
				if ue.Volume != tc.volume {
					t.Errorf("expected volume %q to be named, got %q", tc.volume, ue.Volume)
				}
				wantUntouched(t, dest)
			})
		}
	}
	if ran == 0 {
		t.Fatal("no external unpack tool was found")
	}
}

// toolReadsRAR reports whether this build of a general-purpose tool can open
// RAR archives at all; some distributions ship it without that support.
func toolReadsRAR(t *testing.T, bin, name string) bool {
	t.Helper()
	if name == "unrar" || name == "unar" {
		return true
	}
	archive, err := filepath.Abs(filepath.Join("testdata", "single", "packed5.rar"))
	if err != nil {
		t.Fatal(err)
	}
	return exec.Command(bin, "t", "--", archive).Run() == nil
}

func TestInstalledToolUnpacksEncryptedZip(t *testing.T) {
	if os.Getenv(installedToolsEnv) == "" {
		t.Skipf("set %s=1 where the external tools are installed", installedToolsEnv)
	}
	name, bin := lookTool([]string{"7zz", "7z", "7za"})
	if bin == "" {
		t.Skip("no 7-Zip tool is installed to build the archive with")
	}
	dir := t.TempDir()
	copyFile(t, filepath.Join("testdata", "sevenzip", "plain.7z"), filepath.Join(dir, "plain.7z"))
	if _, err := extract(t, filepath.Join(dir, "plain.7z"), Options{Dest: filepath.Join(dir, "src")}); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(dir, "-locked.zip")
	build := exec.Command(bin, "a", "-tzip", "-mem=AES256", "-p"+fixturePassword, "--", archive, filepath.Join(dir, "src", "payload.bin"))
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%s could not build the archive: %v\n%s", name, err, out)
	}

	dest := filepath.Join(dir, "out")
	_, err := ExtractWithFallback(context.Background(), archive, Options{Dest: dest})
	wantKind(t, err, KindPasswordRequired)
	_, err = ExtractWithFallback(context.Background(), archive, Options{Dest: dest, Passwords: wrongPassword})
	wantKind(t, err, KindWrongPassword)
	wantUntouched(t, dest)
	if _, err := ExtractWithFallback(context.Background(), archive, Options{Dest: dest, Passwords: rightPassword}); err != nil {
		t.Fatalf("unpack: %v", err)
	}
	wantSources(t, dest, "payload.bin")
}

func TestInstalledPar2Repairs(t *testing.T) {
	if os.Getenv(installedToolsEnv) == "" {
		t.Skipf("set %s=1 where the external tools are installed", installedToolsEnv)
	}
	if _, found := FindTool("par2"); !found {
		t.Fatal("par2 was not found")
	}
	dir := fixture(t, "par2")
	flipBytes(t, filepath.Join(dir, "set.part2.rar"), 1000, 16)
	if err := os.Remove(filepath.Join(dir, "set.part4.rar")); err != nil {
		t.Fatal(err)
	}
	if err := ExternalPar2Repair(context.Background(), filepath.Join(dir, "set.par2")); err != nil {
		t.Fatalf("repair: %v", err)
	}
	wantRestored(t, dir)

	short := fixture(t, "par2")
	for _, name := range []string{"set.part2.rar", "set.part3.rar"} {
		if err := os.Remove(filepath.Join(short, name)); err != nil {
			t.Fatal(err)
		}
	}
	err := ExternalPar2Repair(context.Background(), filepath.Join(short, "set.par2"))
	ue := wantKind(t, err, KindCorrupt)
	if !strings.Contains(ue.Error(), "2 more recovery block(s) are needed") {
		t.Fatalf("message should say how many blocks are short: %v", ue)
	}
}
