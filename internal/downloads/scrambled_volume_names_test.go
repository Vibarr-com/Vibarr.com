package downloads

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func TestMagicRenameNeverMergesVolumesSharingAStem(t *testing.T) {
	dir := t.TempDir()
	rar := []byte{'R', 'a', 'r', '!', 0x1a, 0x07, 0x01, 0x00}
	want := map[string][]byte{}
	for i, name := range []string{"abc.01", "abc.02", "abc.03"} {
		body := append(append([]byte{}, rar...), bytes.Repeat([]byte{byte('a' + i)}, 64)...)
		want[name] = body
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	deobfuscateByMagic(dir, "archives")

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	if strings.Join(names, ",") != "abc.01.rar,abc.02.rar,abc.03.rar" {
		t.Fatalf("every volume must survive under its own name, got %v", names)
	}
	for old, body := range want {
		got, err := os.ReadFile(filepath.Join(dir, old+".rar"))
		if err != nil || !bytes.Equal(got, body) {
			t.Fatalf("%s lost its contents: %v", old, err)
		}
	}
}

func TestMagicRenameKeepsAnExistingFileAndASingleCandidateGetsTheShortName(t *testing.T) {
	dir := t.TempDir()
	rar := append([]byte{'R', 'a', 'r', '!', 0x1a, 0x07, 0x01, 0x00}, make([]byte, 32)...)
	existing := []byte("already here")
	if err := os.WriteFile(filepath.Join(dir, "show.rar"), existing, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "show.7"), rar, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "lone.bin"), rar, 0o644); err != nil {
		t.Fatal(err)
	}
	deobfuscateByMagic(dir, "archives")
	if got, _ := os.ReadFile(filepath.Join(dir, "show.rar")); !bytes.Equal(got, existing) {
		t.Fatal("an existing file must never be replaced")
	}
	if _, err := os.Stat(filepath.Join(dir, "show.7.rar")); err != nil {
		t.Fatalf("the candidate should keep its old name before the new extension: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "lone.rar")); err != nil {
		t.Fatalf("a candidate without a clash gets the short name: %v", err)
	}
}

func TestScrambledNumberedVolumesUnpackCompletely(t *testing.T) {
	src := filepath.Join("..", "unpack", "testdata", "parts5")
	dir := t.TempDir()
	for i := 1; i <= 4; i++ {
		data, err := os.ReadFile(filepath.Join(src, "set.part"+string(rune('0'+i))+".rar"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "f3c1.0"+string(rune('0'+i))), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := finalizeNativeJob(context.Background(), dir, 0, 1, ""); err != nil {
		t.Fatalf("finalize: %v", err)
	}
	sums := map[string]string{}
	raw, err := os.ReadFile(filepath.Join("..", "unpack", "testdata", "sources.sha256"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if f := strings.Fields(line); len(f) == 2 {
			sums[f[1]] = f[0]
		}
	}
	for _, name := range []string{"payload.bin", "notes.txt"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("%s was not unpacked: %v", name, err)
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != sums[name] {
			t.Fatalf("%s differs from the original", name)
		}
	}
}
