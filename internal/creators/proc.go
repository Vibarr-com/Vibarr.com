package creators

import (
	"os/exec"

	"github.com/vibarr/vibarr/internal/procutil"
)

// configureCmd places yt-dlp in its own process group so cancelling its context stops yt-dlp
// and every ffmpeg child it spawned (shared with the transcoder via procutil).
func configureCmd(cmd *exec.Cmd) {
	procutil.Configure(cmd)
}
