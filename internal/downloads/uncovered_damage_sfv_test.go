package downloads

import (
	"context"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"testing"
)

func TestChecksumListClearsAVideoTheRecoverySetDoesNotList(t *testing.T) {
	const name = "Show.S01E02.1080p.mkv"
	video := []byte("the whole video")
	run := func(t *testing.T, sum uint32) error {
		dir := stagedSet(t, "par2")
		list := fmt.Sprintf("%s %08x\nnever-posted.nfo 00000000\n", name, sum)
		for file, data := range map[string][]byte{name: video, "show.sfv": []byte(list)} {
			if err := os.WriteFile(filepath.Join(dir, file), data, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return finalizeNativeJobWithPolicy(context.Background(), dir, 1, 40, "", 0, []string{name}, nil, nil)
	}
	if err := run(t, crc32.ChecksumIEEE(video)); err != nil {
		t.Fatalf("a video with the right checksum is whole: %v", err)
	}
	if err := run(t, crc32.ChecksumIEEE(video)+1); err == nil {
		t.Fatal("a video with a wrong checksum must fail the download")
	}
}

func TestDamagedPartOfASplitVideoFailsTheDownload(t *testing.T) {
	dir := stagedSet(t, "par2")
	for _, part := range []string{"001", "002"} {
		if err := os.WriteFile(filepath.Join(dir, "Show.S01E02.1080p.mkv."+part), []byte("half a video"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	damaged := []string{"Show.S01E02.1080p.mkv.002"}
	if err := finalizeNativeJobWithPolicy(context.Background(), dir, 1, 40, "", 0, damaged, nil, nil); err == nil {
		t.Fatal("a split video with a damaged part must fail the download")
	}
}
