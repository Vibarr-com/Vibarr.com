package unpack

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestLocalFaultByKind(t *testing.T) {
	local := map[Kind]bool{
		KindIO:               true,
		KindDiskFull:         true,
		KindCancelled:        true,
		KindNoTool:           true,
		KindPasswordRequired: false,
		KindWrongPassword:    false,
		KindMissingVolume:    false,
		KindCorrupt:          false,
		KindUnsupported:      false,
		KindUnsafe:           false,
		KindTooLarge:         false,
		KindFake:             false,
	}
	if len(local) != int(KindNoTool)+1 {
		t.Fatalf("every error kind must be listed here; have %d of %d", len(local), int(KindNoTool)+1)
	}
	for kind, want := range local {
		err := &Error{Kind: kind, Archive: "a.rar"}
		if err.LocalFault() != want || IsLocalFault(fmt.Errorf("wrapped: %w", err)) != want {
			t.Errorf("kind %d (%v): local fault should be %v", kind, err, want)
		}
	}
}

func TestLocalFaultForUntypedErrors(t *testing.T) {
	cases := map[error]bool{
		nil:                                false,
		errors.New("something else"):       false,
		context.Canceled:                   true,
		context.DeadlineExceeded:           true,
		fs.ErrPermission:                   true,
		&os.PathError{Err: syscall.ENOSPC}: true,
	}
	for err, want := range cases {
		if IsLocalFault(err) != want {
			t.Errorf("%v: local fault should be %v", err, want)
		}
	}
}

// TestLocalFaultOfRealFailures drives each failure through the code that
// produces it, so the classification cannot drift from the behaviour.
func TestLocalFaultOfRealFailures(t *testing.T) {
	release := func(label string, err error) {
		t.Helper()
		if err == nil || IsLocalFault(err) {
			t.Errorf("%s: should be the release's fault, got %v", label, err)
		}
	}
	install := func(label string, err error) {
		t.Helper()
		if err == nil || !IsLocalFault(err) {
			t.Errorf("%s: should be this installation's fault, got %v", label, err)
		}
	}
	isolateTools(t)

	_, err := extract(t, filepath.Join("testdata", "locked", "data5.rar"), Options{})
	release("missing password", err)
	_, err = extract(t, filepath.Join("testdata", "locked", "data5.rar"), Options{Passwords: []string{"no"}})
	release("wrong password", err)
	_, err = extract(t, filepath.Join("testdata", "fake", "only_exe.rar"), Options{})
	release("program inside", err)
	_, err = extract(t, filepath.Join("testdata", "fake", "locked_inner.rar"), Options{})
	release("locked inner archive", err)
	_, err = extract(t, filepath.Join("testdata", "hostile", "symlink5.rar"), Options{})
	release("link inside", err)
	_, err = extract(t, writeRAR5(t, rarEntry{name: "../x", data: []byte("x")}), Options{})
	release("path traversal", err)
	_, err = extract(t, filepath.Join("testdata", "single", "stored5.rar"), Options{MaxBytes: 10})
	release("over the size ceiling", err)

	missing := fixture(t, "parts5")
	os.Remove(filepath.Join(missing, "set.part3.rar"))
	_, err = extract(t, filepath.Join(missing, "set.part1.rar"), Options{})
	release("missing volume", err)

	damaged := fixture(t, "parts5")
	flipBytes(t, filepath.Join(damaged, "set.part2.rar"), 1000, 8)
	_, err = extract(t, filepath.Join(damaged, "set.part1.rar"), Options{})
	release("damaged volume", err)

	short := fixture(t, "par2")
	os.Remove(filepath.Join(short, "set.part2.rar"))
	os.Remove(filepath.Join(short, "set.part3.rar"))
	_, err = CheckPar2(context.Background(), short, Par2Options{Repair: true})
	release("not enough recovery blocks", err)

	junk := filepath.Join(t.TempDir(), "junk.rar")
	os.WriteFile(junk, []byte("not an archive at all"), 0o644)
	_, err = ExtractWithFallback(context.Background(), junk, Options{Dest: t.TempDir()})
	release("not an archive", err)

	_, err = extract(t, filepath.Join("testdata", "single", "stored5.rar"), Options{FreeBytes: func(string) (uint64, error) { return 1, nil }})
	install("disk too small", err)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = Extract(ctx, filepath.Join("testdata", "single", "stored5.rar"), Options{Dest: t.TempDir()})
	install("cancelled", err)

	if os.Getuid() != 0 {
		locked := filepath.Join(t.TempDir(), "readonly")
		os.Mkdir(locked, 0o555)
		_, err = extract(t, filepath.Join("testdata", "single", "stored5.rar"), Options{Dest: filepath.Join(locked, "out")})
		install("permission denied", err)
	}

	encryptedZip := writeZip(t, func(zw *zip.Writer) {
		w, _ := zw.CreateRaw(&zip.FileHeader{Name: "secret.txt", Method: zip.Store, Flags: 0x1})
		w.Write([]byte("ciphertext"))
	})
	opts := Options{Dest: filepath.Join(t.TempDir(), "out"), Passwords: []string{"pw"}}
	_, err = ExtractWithFallback(context.Background(), encryptedZip, opts)
	install("no tool for a format the built-in readers lack", err)
	if !IsKind(err, KindNoTool) {
		t.Errorf("expected a missing-tool error, got %v", err)
	}
}

func TestFallbackToolOutcomes(t *testing.T) {
	encryptedZip := func(t *testing.T) string {
		return writeZip(t, func(zw *zip.Writer) {
			w, _ := zw.CreateRaw(&zip.FileHeader{Name: "secret.txt", Method: zip.Store, Flags: 0x1})
			w.Write([]byte("ciphertext"))
		})
	}
	t.Run("tool unpacks what the built-in reader cannot", func(t *testing.T) {
		_, config, _ := isolateTools(t)
		stubTool(t, config, "7zz", `for a; do case "$a" in -o*) out=${a#-o};; esac; done; echo plain > "$out/secret.txt"`)
		dest := filepath.Join(t.TempDir(), "out")
		res, err := ExtractWithFallback(context.Background(), encryptedZip(t), Options{Dest: dest, Passwords: []string{"pw"}})
		if err != nil || len(res.Files) != 1 {
			t.Fatalf("fallback failed: %+v, %v", res, err)
		}
	})
	t.Run("tool that hangs is stopped and blamed on the installation", func(t *testing.T) {
		_, config, _ := isolateTools(t)
		stubTool(t, config, "7zz", `sleep 30`)
		dest := filepath.Join(t.TempDir(), "out")
		start := time.Now()
		_, err := ExtractWithFallback(context.Background(), encryptedZip(t), Options{Dest: dest, Passwords: []string{"pw"}, ToolTimeout: 300 * time.Millisecond})
		wantKind(t, err, KindIO)
		if !IsLocalFault(err) || time.Since(start) > 20*time.Second {
			t.Fatalf("a timed-out tool must be a prompt local fault: %v after %s", err, time.Since(start))
		}
		wantUntouched(t, dest)
	})
	t.Run("tool that crashes is blamed on the installation", func(t *testing.T) {
		_, config, _ := isolateTools(t)
		stubTool(t, config, "7zz", `echo "Segmentation fault"; exit 139`)
		_, err := ExtractWithFallback(context.Background(), encryptedZip(t), Options{Dest: filepath.Join(t.TempDir(), "out"), Passwords: []string{"pw"}})
		wantKind(t, err, KindIO)
	})
	t.Run("tool that cannot read it either blames the release", func(t *testing.T) {
		_, config, _ := isolateTools(t)
		stubTool(t, config, "7zz", `echo "Can't open as archive: 1"; exit 2`)
		_, err := ExtractWithFallback(context.Background(), encryptedZip(t), Options{Dest: filepath.Join(t.TempDir(), "out"), Passwords: []string{"pw"}})
		wantKind(t, err, KindUnsupported)
		if IsLocalFault(err) {
			t.Fatalf("an archive no tool can read is the release's fault")
		}
	})
}
