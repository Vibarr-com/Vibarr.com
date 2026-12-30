package diagnostics

import (
	"context"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/procutil"
)

var (
	runtimeToolsOnce sync.Once
	cachedTools      RuntimeVersions
)

func detectRuntimeVersions(ctx context.Context, dbm *db.Manager) RuntimeVersions {
	runtimeToolsOnce.Do(func() {
		cachedTools = RuntimeVersions{
			GoVersion: runtime.Version(),
			Has7z:     hasAnyBinary("7z", "7zz", "7za"),
			HasUnar:   hasAnyBinary("unar"),
			HasPar2:   hasAnyBinary("par2", "par2repair"),
		}
		if ffPath, err := exec.LookPath("ffmpeg"); err == nil {
			tctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			cmd := exec.CommandContext(tctx, ffPath, "-version")
			procutil.Configure(cmd)
			out, err := cmd.Output()
			cancel()
			if err == nil {
				firstLine := strings.TrimSpace(strings.SplitN(string(out), "\n", 2)[0])
				if len(firstLine) > 120 {
					firstLine = firstLine[:120]
				}
				cachedTools.FFmpegVersion = firstLine
			}
		}
	})
	out := cachedTools
	if dbm != nil && dbm.Main != nil {
		var sv string
		if err := dbm.Main.QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&sv); err == nil {
			out.SQLiteVersion = sv
		}
	}
	return out
}

func hasAnyBinary(names ...string) bool {
	for _, n := range names {
		if _, err := exec.LookPath(n); err == nil {
			return true
		}
	}
	return false
}
