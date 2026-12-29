package unpack

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestArchiveInsideArchive(t *testing.T) {
	t.Run("rar in rar", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "out")
		if _, err := extract(t, filepath.Join("testdata", "nested", "rar_in_rar.rar"), Options{Dest: dest}); err != nil {
			t.Fatalf("outer: %v", err)
		}
		if _, err := extract(t, filepath.Join(dest, "inner.rar"), Options{Dest: dest}); err != nil {
			t.Fatalf("inner: %v", err)
		}
		wantSources(t, dest, "payload.bin")
	})
	t.Run("zip in rar", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "out")
		if _, err := extract(t, filepath.Join("testdata", "nested", "zip_in_rar.rar"), Options{Dest: dest}); err != nil {
			t.Fatalf("outer: %v", err)
		}
		res, err := extract(t, filepath.Join(dest, "inner.zip"), Options{Dest: dest})
		if err != nil {
			t.Fatalf("inner: %v", err)
		}
		if res.Format != "zip" {
			t.Fatalf("unexpected format %q", res.Format)
		}
		wantSources(t, dest, "notes.txt")
	})
	t.Run("disc image in rar", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "out")
		if _, err := extract(t, filepath.Join("testdata", "nested", "iso_in_rar.rar"), Options{Dest: dest}); err != nil {
			t.Fatalf("extract: %v", err)
		}
		wantSources(t, dest, "disc.iso")
	})
}

func writeZip(t *testing.T, build func(zw *zip.Writer)) string {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	build(zw)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "test.zip")
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestZip(t *testing.T) {
	t.Run("plain", func(t *testing.T) {
		path := writeZip(t, func(zw *zip.Writer) {
			w, _ := zw.Create("dir/a.txt")
			w.Write([]byte("alpha"))
			zw.Create("empty/")
		})
		dest := filepath.Join(t.TempDir(), "out")
		if _, err := extract(t, path, Options{Dest: dest}); err != nil {
			t.Fatalf("extract: %v", err)
		}
		if got, _ := os.ReadFile(filepath.Join(dest, "dir", "a.txt")); string(got) != "alpha" {
			t.Fatalf("wrong content %q", got)
		}
		if st, err := os.Stat(filepath.Join(dest, "empty")); err != nil || !st.IsDir() {
			t.Fatalf("empty folder not created: %v", err)
		}
	})
	t.Run("traversal", func(t *testing.T) {
		path := writeZip(t, func(zw *zip.Writer) {
			w, _ := zw.Create("../escape.txt")
			w.Write([]byte("x"))
		})
		_, err := extract(t, path, Options{})
		wantKind(t, err, KindUnsafe)
	})
	t.Run("symlink", func(t *testing.T) {
		path := writeZip(t, func(zw *zip.Writer) {
			h := &zip.FileHeader{Name: "link"}
			h.SetMode(os.ModeSymlink | 0o777)
			w, _ := zw.CreateHeader(h)
			w.Write([]byte("/etc/hostname"))
		})
		_, err := extract(t, path, Options{})
		wantKind(t, err, KindUnsafe)
	})
	t.Run("encrypted entry", func(t *testing.T) {
		path := writeZip(t, func(zw *zip.Writer) {
			h := &zip.FileHeader{Name: "secret.txt", Method: zip.Store, Flags: 0x1}
			w, _ := zw.CreateRaw(h)
			w.Write([]byte("ciphertext"))
		})
		_, err := extract(t, path, Options{})
		wantKind(t, err, KindPasswordRequired)
		_, err = extract(t, path, Options{Passwords: []string{"pw"}})
		wantKind(t, err, KindUnsupported)
	})
	t.Run("damaged data", func(t *testing.T) {
		path := writeZip(t, func(zw *zip.Writer) {
			h := &zip.FileHeader{Name: "a.bin", Method: zip.Store}
			w, _ := zw.CreateHeader(h)
			w.Write(bytes.Repeat([]byte("stored data "), 100))
		})
		flipBytes(t, path, 200, 8)
		dest := filepath.Join(t.TempDir(), "out")
		_, err := extract(t, path, Options{Dest: dest})
		wantKind(t, err, KindCorrupt)
		wantUntouched(t, dest)
	})
}
