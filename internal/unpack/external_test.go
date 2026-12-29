package unpack

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// unsupportedArchive returns a file the built-in readers cannot handle.
func unsupportedArchive(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "odd.rar")
	if err := os.WriteFile(path, []byte("a format only an external tool understands"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func externalExtract(t *testing.T, opts Options) (*Result, error, string) {
	t.Helper()
	if opts.Dest == "" {
		opts.Dest = filepath.Join(t.TempDir(), "out")
	}
	res, err := ExternalExtract(context.Background(), unsupportedArchive(t), opts)
	return res, err, opts.Dest
}

func TestExternalExtractWithoutAnyTool(t *testing.T) {
	isolateTools(t)
	_, err, dest := externalExtract(t, Options{})
	wantKind(t, err, KindNoTool)
	wantUntouched(t, dest)
}

func TestExternalExtractCommitsToolOutput(t *testing.T) {
	_, config, _ := isolateTools(t)
	log := filepath.Join(t.TempDir(), "args.log")
	// The last argument is the staging folder, ending in a separator.
	stubTool(t, config, "unrar", `printf '%s\n' "$@" > "`+log+`"
for last; do :; done
mkdir -p "${last}sub" && echo video > "${last}sub/movie.mkv"`)
	res, err, dest := externalExtract(t, Options{})
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	if len(res.Files) != 1 || len(res.Volumes) != 1 {
		t.Fatalf("unexpected result %+v", res)
	}
	if got := tree(t, dest); len(got) != 1 || got[0] != "sub/movie.mkv" {
		t.Fatalf("unexpected output %v", got)
	}
	args, _ := os.ReadFile(log)
	lines := strings.Split(strings.TrimSpace(string(args)), "\n")
	if lines[4] != "-ol-" || lines[5] != "-p-" || lines[6] != "--" || !filepath.IsAbs(lines[7]) {
		t.Fatalf("tool must get no-prompt, end-of-options and an absolute archive path: %q", lines)
	}
}

func TestExternalExtractAppliesTheSameSafetyRules(t *testing.T) {
	cases := map[string]struct {
		script string
		kind   Kind
	}{
		"symlink":    {`for last; do :; done; ln -s /etc/hostname "${last}link"`, KindUnsafe},
		"program":    {`for last; do :; done; echo x > "${last}setup.exe"`, KindFake},
		"no files":   {`exit 0`, KindCorrupt},
		"over limit": {`for last; do :; done; head -c 5000 /dev/zero > "${last}big.bin"`, KindTooLarge},
	}
	for label, tc := range cases {
		t.Run(label, func(t *testing.T) {
			_, config, _ := isolateTools(t)
			stubTool(t, config, "unrar", tc.script)
			_, err, dest := externalExtract(t, Options{MaxBytes: 1000})
			wantKind(t, err, tc.kind)
			wantUntouched(t, dest)
		})
	}
}

func TestExternalToolFailuresMapToTheSameErrorKinds(t *testing.T) {
	cases := []struct {
		label, tool, script string
		passwords           []string
		kind                Kind
		volume              string
	}{
		{"unrar no password", "unrar", `echo "Incorrect password for a.mkv"; exit 11`, nil, KindPasswordRequired, ""},
		{"unrar wrong password", "unrar", `echo "Incorrect password for a.mkv"; exit 11`, []string{"x"}, KindWrongPassword, ""},
		{"unrar old-format wrong password", "unrar", `echo "Checksum error in the encrypted file a.mkv. Corrupt file or wrong password."; exit 3`, []string{"x"}, KindWrongPassword, ""},
		{"unrar missing volume", "unrar", `echo "Cannot find volume /data/job/set.part3.rar"; echo "a.mkv - checksum error"; exit 3`, nil, KindMissingVolume, "set.part3.rar"},
		{"unrar damaged", "unrar", `echo "a.mkv - checksum error"; exit 3`, nil, KindCorrupt, ""},
		{"unrar disk full", "unrar", `echo "Write error in the file a.mkv"; exit 5`, nil, KindDiskFull, ""},
		{"7zz wrong password", "7zz", `echo "ERROR: Data Error in encrypted file. Wrong password? : a.mkv"; exit 2`, []string{"x"}, KindWrongPassword, ""},
		{"7zz missing part", "7zz", `echo "Unexpected end of archive"; exit 2`, nil, KindMissingVolume, ""},
		{"7zz damaged", "7zz", `echo "ERROR: CRC Failed : a.mkv"; exit 2`, nil, KindCorrupt, ""},
		{"7zz cannot read", "7zz", `echo "Can't open as archive: 1"; exit 2`, nil, KindUnsupported, ""},
		{"unar needs password", "unar", `echo "This archive requires a password to unpack."; exit 1`, nil, KindPasswordRequired, ""},
		{"unar damaged", "unar", `echo "a.mkv (6000 B)... Failed! (Wrong checksum)"; exit 1`, nil, KindCorrupt, ""},
		{"unar cannot read", "unar", `echo "Archive parsing failed! (File is not fully supported.)"; exit 1`, nil, KindUnsupported, ""},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			_, config, _ := isolateTools(t)
			stubTool(t, config, tc.tool, tc.script)
			_, err, dest := externalExtract(t, Options{Passwords: tc.passwords})
			ue := wantKind(t, err, tc.kind)
			if ue.Volume != tc.volume {
				t.Fatalf("expected volume %q, got %q", tc.volume, ue.Volume)
			}
			wantUntouched(t, dest)
		})
	}
}

func TestExternalExtractTriesTheNextToolWhenOneCannotReadTheArchive(t *testing.T) {
	_, config, _ := isolateTools(t)
	stubTool(t, config, "7zz", `echo "Can't open as archive: 1"; exit 2`)
	stubTool(t, config, "unar", `while [ $# -gt 1 ]; do [ "$1" = -output-directory ] && out=$2; shift; done; echo video > "$out/movie.mkv"`)
	_, err, dest := externalExtract(t, Options{})
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	if got := tree(t, dest); len(got) != 1 || got[0] != "movie.mkv" {
		t.Fatalf("unexpected output %v", got)
	}
}

func TestExternalExtractRefusesToolInsideTheDownloadFolder(t *testing.T) {
	isolateTools(t)
	archive := unsupportedArchive(t)
	prev := systemToolDirs
	systemToolDirs = func() []string { return []string{filepath.Dir(archive)} }
	t.Cleanup(func() { systemToolDirs = prev })
	stubTool(t, filepath.Dir(archive), "unrar", `exit 0`)
	_, err := ExternalExtract(context.Background(), archive, Options{Dest: filepath.Join(t.TempDir(), "out")})
	wantKind(t, err, KindNoTool)
}

func TestExternalToolGetsOnlyItsOwnSetStartingAtTheFirstVolume(t *testing.T) {
	_, config, _ := isolateTools(t)
	log := filepath.Join(t.TempDir(), "seen.log")
	stubTool(t, config, "unar", `for last; do :; done
echo "$last" > "`+log+`"; ls "$(dirname "$last")" >> "`+log+`"; env | grep '^LC_CTYPE=' >> "`+log+`"
while [ $# -gt 1 ]; do [ "$1" = -output-directory ] && out=$2; shift; done; echo video > "$out/movie.mkv"`)
	every := externalTools
	externalTools = []externalTool{every[len(every)-1]}
	t.Cleanup(func() { externalTools = every })
	t.Setenv("LANG", "C")
	t.Setenv("LC_CTYPE", "")

	dir := fixture(t, "parts5")
	copyFile(t, filepath.Join("testdata", "single", "stored5.rar"), filepath.Join(dir, "set.part9.unrelated.rar"))
	copyFile(t, filepath.Join("testdata", "single", "stored5.rar"), filepath.Join(dir, "set2.rar"))
	if _, err := ExternalExtract(context.Background(), filepath.Join(dir, "set.part3.rar"), Options{Dest: filepath.Join(t.TempDir(), "out")}); err != nil {
		t.Fatalf("extract: %v", err)
	}
	seen, _ := os.ReadFile(log)
	lines := strings.Split(strings.TrimSpace(string(seen)), "\n")
	want := []string{"set.part1.rar", "set.part2.rar", "set.part3.rar", "set.part4.rar", "LC_CTYPE=C.UTF-8"}
	if filepath.Base(lines[0]) != "set.part1.rar" || strings.Join(lines[1:], "|") != strings.Join(want, "|") {
		t.Fatalf("tool was given %q", lines)
	}
}

func TestExternalPar2Repair(t *testing.T) {
	_, config, _ := isolateTools(t)
	index := filepath.Join(t.TempDir(), "-set.par2")
	if err := ExternalPar2Repair(context.Background(), index); !IsKind(err, KindNoTool) {
		t.Fatalf("expected a missing-tool error, got %v", err)
	}
	log := filepath.Join(t.TempDir(), "args.log")
	stubTool(t, config, "par2", `printf '%s\n' "$@" > "`+log+`"; pwd >> "`+log+`"`)
	if err := ExternalPar2Repair(context.Background(), index); err != nil {
		t.Fatalf("repair: %v", err)
	}
	args, _ := os.ReadFile(log)
	want := "repair\n-p\n--\n-set.par2\n"
	if !strings.HasPrefix(string(args), want) {
		t.Fatalf("unexpected arguments %q", args)
	}
	stubTool(t, config, "par2", `echo "Repair is not possible."; echo "You need 2 more recovery blocks to be able to repair."; exit 2`)
	err := ExternalPar2Repair(context.Background(), index)
	ue := wantKind(t, err, KindCorrupt)
	if !strings.Contains(ue.Error(), "2 more recovery block") {
		t.Fatalf("message should carry the block count: %v", ue)
	}
}
