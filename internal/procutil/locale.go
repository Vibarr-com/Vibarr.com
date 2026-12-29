package procutil

import (
	"os"
	"os/exec"
	"strings"
)

// applyCNumericLocale ensures child media/CLI processes (ffmpeg, ffprobe, yt-dlp) emit dot-decimal
// numbers and standard ASCII flag behavior even when the host runs under a European or Turkish
// locale (e.g. LC_ALL=de_DE.UTF-8 or tr_TR.UTF-8), while preserving UTF-8 filename handling via
// LANG / LC_CTYPE and keeping any caller-provided environment overrides intact.
func applyCNumericLocale(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.Env = WithCNumericLocale(cmd.Env)
}

// appEnvPrefix marks the app's own settings, which include secrets such as the master key.
const appEnvPrefix = "VIBARR_"

func isAppVariable(key string) bool {
	return len(key) >= len(appEnvPrefix) && strings.EqualFold(key[:len(appEnvPrefix)], appEnvPrefix)
}

// WithCNumericLocale returns an environment slice based on env (or os.Environ() when env is nil)
// with LC_ALL and LC_NUMERIC stripped and LC_NUMERIC=C appended so numeric CLI output is always
// portable across host locales without disturbing UTF-8 path encoding. The app's own VIBARR_*
// variables are dropped so helper programs that read downloaded files never see them; everything
// else, including hardware acceleration and proxy variables, is passed through.
func WithCNumericLocale(env []string) []string {
	base := env
	if base == nil {
		base = os.Environ()
	}
	out := make([]string, 0, len(base)+1)
	for _, kv := range base {
		if eq := strings.IndexByte(kv, '='); eq > 0 {
			k := kv[:eq]
			if strings.EqualFold(k, "LC_ALL") || strings.EqualFold(k, "LC_NUMERIC") || isAppVariable(k) {
				continue
			}
		}
		out = append(out, kv)
	}
	out = append(out, "LC_NUMERIC=C")
	return out
}
