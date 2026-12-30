package unpack

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestArchiveHoldingOnlyAProgramIsRejected(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "out")
	_, err := extract(t, filepath.Join("testdata", "fake", "only_exe.rar"), Options{Dest: dest})
	ue := wantKind(t, err, KindFake)
	if !strings.Contains(ue.Error(), "setup.exe") {
		t.Fatalf("message should name the file: %v", ue)
	}
	wantUntouched(t, dest)
}

func TestProgramsAndShortcutsAmongOtherFilesAreRejected(t *testing.T) {
	for _, name := range []string{"movie.mkv.exe", "Movie.SCR", "open me.lnk", "sub/run.bat"} {
		path := writeRAR5(t, rarEntry{name: "movie.mkv", data: []byte("video")}, rarEntry{name: name, data: []byte("x")})
		dest := filepath.Join(t.TempDir(), "out")
		_, err := extract(t, path, Options{Dest: dest})
		wantKind(t, err, KindFake)
		wantUntouched(t, dest)
	}
}

func TestCallerSuppliedBlockList(t *testing.T) {
	path := writeRAR5(t, rarEntry{name: "movie.mkv", data: []byte("video")}, rarEntry{name: "extra.xyz", data: []byte("x")})
	blocked := func(name string) bool { return strings.HasSuffix(name, ".xyz") }
	_, err := extract(t, path, Options{Blocked: blocked})
	wantKind(t, err, KindFake)
}

func TestLockedInnerArchiveIsRejectedAsFake(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "out")
	_, err := extract(t, filepath.Join("testdata", "fake", "locked_inner.rar"), Options{Dest: dest})
	ue := wantKind(t, err, KindFake)
	if !strings.Contains(ue.Error(), "locked-inner.rar") || !strings.Contains(ue.Error(), "fake release") {
		t.Fatalf("message should explain the pattern: %v", ue)
	}
	wantUntouched(t, dest)

	_, err = extract(t, filepath.Join("testdata", "fake", "locked_inner.rar"), Options{Dest: dest, Passwords: []string{"guess"}})
	wantKind(t, err, KindFake)
	wantUntouched(t, dest)
}

func TestInnerArchiveWithKnownPasswordIsKept(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "out")
	opts := Options{Dest: dest, Passwords: []string{"nobody-knows"}}
	if _, err := extract(t, filepath.Join("testdata", "fake", "locked_inner.rar"), opts); err != nil {
		t.Fatalf("outer archive should unpack when the inner password is known: %v", err)
	}
	if _, err := extract(t, filepath.Join(dest, "locked-inner.rar"), opts); err != nil {
		t.Fatalf("inner archive: %v", err)
	}
	wantSources(t, dest, "payload.bin")
}
