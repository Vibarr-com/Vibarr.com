package unpack

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fastToolPolling(t *testing.T) {
	t.Helper()
	prev := toolActivityPoll
	toolActivityPoll = 20 * time.Millisecond
	t.Cleanup(func() { toolActivityPoll = prev })
}

func TestExternalExtractKeepsRunningWhileOutputGrows(t *testing.T) {
	_, config, _ := isolateTools(t)
	fastToolPolling(t)
	// Writes for about 1.2 s, four times longer than the inactivity limit, without printing.
	stubTool(t, config, "unrar", `for last; do :; done
i=0
while [ "$i" -lt 12 ]; do
  printf 'chunk' >> "${last}movie.mkv"
  i=$((i + 1))
  sleep 0.1
done`)
	res, err, _ := externalExtract(t, Options{ToolTimeout: 300 * time.Millisecond})
	if err != nil {
		t.Fatalf("a tool that keeps writing must not be stopped: %v", err)
	}
	if len(res.Files) != 1 {
		t.Fatalf("unexpected result %+v", res)
	}
}

func TestExternalExtractKeepsRunningWhileToolReportsProgress(t *testing.T) {
	_, config, _ := isolateTools(t)
	fastToolPolling(t)
	stubTool(t, config, "unrar", `for last; do :; done
i=0
while [ "$i" -lt 12 ]; do
  echo "Extracting  movie.mkv  $i%"
  i=$((i + 1))
  sleep 0.1
done
echo video > "${last}movie.mkv"`)
	if _, err, _ := externalExtract(t, Options{ToolTimeout: 300 * time.Millisecond}); err != nil {
		t.Fatalf("a tool that keeps reporting progress must not be stopped: %v", err)
	}
}

func TestExternalExtractStopsToolWithoutProgress(t *testing.T) {
	_, config, _ := isolateTools(t)
	fastToolPolling(t)
	stubTool(t, config, "unrar", `for last; do :; done
echo video > "${last}movie.mkv"
sleep 30`)
	start := time.Now()
	_, err, dest := externalExtract(t, Options{ToolTimeout: 300 * time.Millisecond})
	ue := wantKind(t, err, KindIO)
	if !strings.Contains(ue.Error(), "no progress") || !IsLocalFault(err) {
		t.Fatalf("expected a local no-progress fault, got %v", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatalf("stalled tool stopped late: %s", time.Since(start))
	}
	wantUntouched(t, dest)
}

func TestExternalExtractStopsAtTheHardCeiling(t *testing.T) {
	_, config, _ := isolateTools(t)
	fastToolPolling(t)
	stubTool(t, config, "unrar", `while :; do echo working; sleep 0.05; done`)
	start := time.Now()
	_, err, _ := externalExtract(t, Options{ToolTimeout: time.Minute, ToolMaxRuntime: 400 * time.Millisecond})
	ue := wantKind(t, err, KindIO)
	if !strings.Contains(ue.Error(), "did not finish within") {
		t.Fatalf("expected the ceiling to stop the tool, got %v", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatalf("ceiling enforced late: %s", time.Since(start))
	}
}

func TestExternalPar2KeepsRunningWhileItReportsProgress(t *testing.T) {
	_, config, _ := isolateTools(t)
	fastToolPolling(t)
	prev := par2ToolTimeout
	par2ToolTimeout = 300 * time.Millisecond
	t.Cleanup(func() { par2ToolTimeout = prev })
	stubTool(t, config, "par2", `i=0
while [ "$i" -lt 12 ]; do echo "Verifying source files: $i%"; i=$((i + 1)); sleep 0.1; done`)
	if err := ExternalPar2Repair(context.Background(), filepath.Join(t.TempDir(), "set.par2")); err != nil {
		t.Fatalf("par2 reporting progress must not be stopped: %v", err)
	}
}
