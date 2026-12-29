package importer

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/vibarr/vibarr/internal/fserr"
	"github.com/vibarr/vibarr/internal/player"
)

// HardlinkProbe reports whether Vibarr can hardlink a finished download from staging_dir into
// media_dir. Hardlinks only work when both folders live on the same filesystem (and, in Docker,
// inside the SAME bind mount); otherwise every import falls back to a full copy.
type HardlinkProbe struct {
	Checked  bool   `json:"checked"`
	OK       bool   `json:"ok"`
	Staging  string `json:"staging_dir"`
	Media    string `json:"media_dir"`
	Reason   string `json:"reason,omitempty"`
	Hint     string `json:"hint,omitempty"`
	ErrorRaw string `json:"error,omitempty"`
}

// ProbeHardlink creates a tiny temp file in stagingDir, hardlinks it into mediaDir, then removes
// both. It never touches existing files and always cleans up after itself.
func ProbeHardlink(stagingDir, mediaDir string) HardlinkProbe {
	p := HardlinkProbe{Staging: strings.TrimSpace(stagingDir), Media: strings.TrimSpace(mediaDir)}
	if p.Staging == "" || p.Media == "" {
		p.Reason = "Staging folder and media folder must both be set before hardlinks can be checked."
		return p
	}
	realStage, err := filepath.EvalSymlinks(p.Staging)
	if err != nil {
		p.Reason = "The staging folder does not exist or cannot be opened."
		p.ErrorRaw = err.Error()
		return p
	}
	realMedia, err := filepath.EvalSymlinks(p.Media)
	if err != nil {
		p.Reason = "The media folder does not exist or cannot be opened."
		p.ErrorRaw = err.Error()
		return p
	}
	if player.IsContained(realStage, realMedia) || player.IsContained(realMedia, realStage) {
		p.Reason = "Staging and media folders cannot be the same directory or nested inside each other."
		p.Hint = "Use sibling folders under one shared parent mount (for example /data/staging and /data/media)."
		return p
	}

	var nonce [6]byte
	_, _ = rand.Read(nonce[:])
	name := ".vibarr-linkprobe-" + hex.EncodeToString(nonce[:])
	src := filepath.Join(realStage, name)
	dst := filepath.Join(realMedia, name)

	f, err := os.OpenFile(src, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		p.Reason = "Vibarr cannot write to the staging folder (check folder permissions / PUID / PGID)."
		p.ErrorRaw = err.Error()
		return p
	}
	_, _ = f.WriteString("vibarr")
	_ = f.Close()
	defer os.Remove(src)

	p.Checked = true
	if err := linkFn(src, dst); err != nil {
		p.Reason, p.Hint = DescribeLinkError(err)
		p.ErrorRaw = err.Error()
		return p
	}
	_ = os.Remove(dst)
	p.OK = true
	p.Reason = "Hardlinks work: imports are instant and use no extra disk space."
	return p
}

// DescribeLinkError turns an os.Link failure into a plain-English reason plus a next step.
func DescribeLinkError(err error) (reason, hint string) {
	switch {
	case err == nil:
		return "", ""
	case fserr.IsCrossDevice(err):
		return "Staging and media folders are on different filesystems or different Docker mounts, so hardlinks are impossible and every import is a full copy.",
			"Put both folders under one shared parent mount (for example /data/staging and /data/media inside a single /data volume) on the same disk or pool."
	case fserr.IsReadOnly(err):
		return "The destination filesystem is mounted read-only, so Vibarr cannot hardlink or write imported media.",
			"Check Docker volume flags (remove :ro) or NAS share write permissions."
	case errors.Is(err, syscall.EPERM), errors.Is(err, os.ErrPermission):
		return "The filesystem refused to create a hardlink (permission denied or hardlinks disabled on this share).",
			"Check that Vibarr's user owns both folders, and that the NAS/SMB/NFS share allows hardlinks."
	case errors.Is(err, syscall.EMLINK):
		return "The source file already has the maximum number of hardlinks allowed by this filesystem.", ""
	case fserr.IsUnsupported(err):
		return "This filesystem does not support hardlinks (common with FUSE, exFAT, or some network shares).",
			"Use a native Linux filesystem (ext4, XFS, Btrfs, ZFS) or an unRAID user share with hardlink support enabled."
	default:
		return fmt.Sprintf("Hardlink failed: %v", err), ""
	}
}
