package diagnostics

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHardlinkCheckStagingWithoutWritePermission(t *testing.T) {
	staging := lockedDir(t)
	media := t.TempDir()
	res := checkStagingToMediaHardlink(staging, media)
	if res.Status != "error" || res.Action != "open_roots" {
		t.Fatalf("staging without write permission = %+v, want error + open_roots", res)
	}
	assertPlain(t, res.Detail)
	if !strings.Contains(res.Detail, "not allowed to write") || !strings.Contains(res.Detail, staging) {
		t.Errorf("detail lacks the cause or the folder: %s", res.Detail)
	}
}

func TestHardlinkCheckMediaWithoutWritePermission(t *testing.T) {
	media := lockedDir(t)
	staging := filepath.Join(filepath.Dir(media), "downloads")
	if err := os.Mkdir(staging, 0o755); err != nil {
		t.Fatal(err)
	}
	res := checkStagingToMediaHardlink(staging, media)
	if res.Status != "error" || res.Action != "open_roots" {
		t.Fatalf("media without write permission = %+v, want error + open_roots", res)
	}
	assertPlain(t, res.Detail)
	if !strings.Contains(res.Detail, "not allowed to write") || !strings.Contains(res.Detail, media) {
		t.Errorf("detail lacks the cause or the folder: %s", res.Detail)
	}
}

func TestHardlinkCheckConfigFolderWithoutWritePermission(t *testing.T) {
	dir := lockedDir(t)
	res := checkSingleDirHardlink(dir)
	if res.Status != "error" {
		t.Fatalf("config folder without write permission = %+v, want error", res)
	}
	assertPlain(t, res.Detail)
	if !strings.Contains(res.Detail, "not allowed to write") || !strings.Contains(res.Detail, dir) {
		t.Errorf("detail lacks the cause or the folder: %s", res.Detail)
	}
}

func TestHardlinkFailureDetailNeverQuotesTheSystemError(t *testing.T) {
	err := &os.LinkError{Op: "link", Old: "/downloads/.vibarr_hl_probe_1", New: "/media/.vibarr_hl_dst_1", Err: os.ErrInvalid}
	got := hardlinkFailedDetail("/downloads", "/media", err)
	assertPlain(t, got)
	if strings.Contains(got, "invalid argument") || !strings.Contains(got, "copy") {
		t.Errorf("unexpected detail: %s", got)
	}
}
