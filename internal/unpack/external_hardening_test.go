package unpack

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestExternalExtractAbortsLiveDecompressionBomb(t *testing.T) {
	_, config, _ := isolateTools(t)
	// Simulate an archive bomb that keeps expanding in the staging folder until killed.
	stubTool(t, config, "unrar", `for last; do :; done
i=0
while [ "$i" -lt 100 ]; do
  dd if=/dev/zero bs=4096 count=1 >> "${last}bomb.bin" 2>/dev/null
  i=$((i + 1))
  sleep 0.05
done`)

	start := time.Now()
	_, err, dest := externalExtract(t, Options{
		MaxBytes:    2048,
		ToolTimeout: 5 * time.Second,
	})
	elapsed := time.Since(start)

	wantKind(t, err, KindTooLarge)
	wantUntouched(t, dest)
	if elapsed >= 3*time.Second {
		t.Fatalf("live decompression bomb was not aborted early (took %v, expected <3s)", elapsed)
	}
}

func TestExternalExtractResolvesRelativeDestToAbsolutePaths(t *testing.T) {
	_, config, _ := isolateTools(t)
	work := t.TempDir()
	t.Chdir(work)

	logFile := filepath.Join(work, "args.log")
	stubTool(t, config, "unar", `printf '%s\n' "$@" > "`+logFile+`"
while [ $# -gt 1 ]; do [ "$1" = -output-directory ] && out=$2; shift; done
echo ok > "$out/movie.mkv"`)

	archive := filepath.Join(work, "sample.rar")
	if err := os.WriteFile(archive, []byte("not-native"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Relative destination starting with '@' would make isolate() pass an '@...'-prefixed
	// relative archive path to external tools (7z listfile syntax) if opts.Dest is not resolved.
	if _, err := ExternalExtract(context.Background(), archive, Options{Dest: "@rel-out"}); err != nil {
		t.Fatalf("ExternalExtract with relative dest: %v", err)
	}
	raw, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read args log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	lastArg := lines[len(lines)-1]
	if !filepath.IsAbs(lastArg) || strings.HasPrefix(lastArg, "@") || strings.HasPrefix(lastArg, "-") {
		t.Fatalf("archive argument must be absolute and never start with @ or -; got %q (all args: %q)", lastArg, lines)
	}
}

func TestCappedOutputBoundsMemoryAndKeepsHeadAndTail(t *testing.T) {
	var buf cappedOutput
	_, _ = buf.Write([]byte("HEAD-MARKER-MISSING-VOLUME\n"))
	chunk := []byte(strings.Repeat("x", 64*1024))
	for i := 0; i < 64; i++ {
		_, _ = buf.Write(chunk)
	}
	_, _ = buf.Write([]byte("\nTAIL-MARKER-WRONG-PASSWORD\n"))

	out := buf.Bytes()
	if len(out) > maxToolOutputBytes+1 {
		t.Fatalf("cappedOutput retained %d bytes, want <= %d", len(out), maxToolOutputBytes+1)
	}
	s := string(out)
	if !strings.Contains(s, "HEAD-MARKER-MISSING-VOLUME") {
		t.Fatalf("cappedOutput lost head diagnostic marker")
	}
	if !strings.Contains(s, "TAIL-MARKER-WRONG-PASSWORD") {
		t.Fatalf("cappedOutput lost tail diagnostic marker")
	}
}

func TestExternalPar2RepairEnforcesTimeout(t *testing.T) {
	_, config, _ := isolateTools(t)
	prev := par2ToolTimeout
	par2ToolTimeout = 300 * time.Millisecond
	t.Cleanup(func() { par2ToolTimeout = prev })

	stubTool(t, config, "par2", `sleep 10`)
	index := filepath.Join(t.TempDir(), "set.par2")
	start := time.Now()
	err := ExternalPar2Repair(context.Background(), index)
	elapsed := time.Since(start)

	wantKind(t, err, KindIO)
	if elapsed >= 3*time.Second {
		t.Fatalf("par2 repair did not time out promptly (took %v)", elapsed)
	}
}
