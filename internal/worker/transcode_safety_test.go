package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/jobs"
	"github.com/vibarr/vibarr/internal/media"
)

func TestReplaceFlushesTheConversionBeforeTouchingTheOriginal(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "Movie.mkv")
	tmp := filepath.Join(dir, ".Movie.vibarr.tmp.1.mkv")
	bak := src + media.BackupSuffix
	write := func(p, content string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	read := func(p string) string {
		b, _ := os.ReadFile(p)
		return string(b)
	}
	write(src, "original")
	write(tmp, "converted")

	realSync := syncPath
	defer func() { syncPath = realSync }()

	syncPath = func(path string, isDir bool) error { return errors.New("disk write error") }
	if err := replaceOriginalSafely(src, tmp, src); err == nil {
		t.Fatal("a conversion that could not be flushed to disk must not replace the original")
	}
	if read(src) != "original" {
		t.Fatalf("original was touched although the flush failed: %q", read(src))
	}
	if _, err := os.Lstat(bak); err == nil {
		t.Fatal("original was set aside although the flush failed")
	}

	steps := []string{}
	syncPath = func(path string, isDir bool) error {
		if isDir {
			if read(src) != "converted" {
				t.Errorf("folder flushed before the conversion was in place")
			}
			if read(bak) != "original" {
				t.Errorf("backup of the original was deleted before the folder was flushed")
			}
			steps = append(steps, "folder")
			return nil
		}
		if path != tmp {
			t.Errorf("unexpected file flushed: %s", path)
		}
		if read(src) != "original" {
			t.Errorf("original was replaced before the conversion was flushed")
		}
		steps = append(steps, "file")
		return nil
	}
	if err := replaceOriginalSafely(src, tmp, src); err != nil {
		t.Fatalf("replace failed: %v", err)
	}
	if strings.Join(steps, ",") != "file,folder" {
		t.Fatalf("expected the file then the folder to be flushed, got %v", steps)
	}
	if read(src) != "converted" {
		t.Fatalf("conversion not in place: %q", read(src))
	}
	if _, err := os.Lstat(bak); err == nil {
		t.Fatal("backup left behind after a clean replace")
	}
}

type laneFixture struct {
	t        *testing.T
	dir      string
	mediaDir string
	dbm      *db.Manager
	queue    *jobs.Queue
	store    *media.TranscodeStore
	eng      *Engine
}

// newLaneFixture wires a transcode lane to stub tools. ffmpegBody is a POSIX shell fragment that runs with
// $in and $out set to the source and temp output paths; probeDurations are the lengths the stub ffprobe
// reports for the source and for the converted file.
func newLaneFixture(t *testing.T, ffmpegBody string, srcSec, outSec string) *laneFixture {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("stub tools are POSIX shell scripts")
	}
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	mediaDir := filepath.Join(dir, "media")
	for _, d := range []string{binDir, filepath.Join(mediaDir, "Movies")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	probe := `#!/bin/sh
for a in "$@"; do last="$a"; done
dur="` + srcSec + `"
case "$last" in *.vibarr.tmp.*) dur="` + outSec + `" ;; esac
cat <<JSON
{"format":{"format_name":"matroska,webm","duration":"$dur","size":"1000"},
 "streams":[{"index":0,"codec_type":"video","codec_name":"mpeg2video","width":64,"height":48,"duration":"$dur"}]}
JSON
`
	encode := `#!/bin/sh
in=""
out=""
prev=""
for a in "$@"; do
  if [ "$prev" = "-i" ]; then in="${a#file:}"; fi
  prev="$a"
  out="$a"
done
case "$out" in
  file:*) out="${out#file:}" ;;
  *) exit 0 ;;
esac
echo ran >> "` + filepath.Join(dir, "encoder-runs") + `"
` + ffmpegBody + `
echo "out_time_us=10000000"
echo "progress=end"
`
	ffprobeBin := filepath.Join(binDir, "ffprobe")
	ffmpegBin := filepath.Join(binDir, "ffmpeg")
	if err := os.WriteFile(ffprobeBin, []byte(probe), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ffmpegBin, []byte(encode), 0o755); err != nil {
		t.Fatal(err)
	}
	// Only the stubs are reachable, so hardware detection can never start a real encoder.
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+"/bin"+string(os.PathListSeparator)+"/usr/bin")

	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	if _, err := dbm.Main.ExecContext(context.Background(),
		"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'media_dir', ?, '2026-12-11T00:00:00Z')",
		`"`+filepath.ToSlash(mediaDir)+`"`,
	); err != nil {
		t.Fatal(err)
	}
	queue := jobs.NewQueue(dbm)
	store := media.NewTranscodeStore(dbm)
	eng := NewEngine(dbm, queue, events.NewBus(dbm), nil, nil, nil, dir)
	eng.SetTranscoder(store, media.Runner{FFmpeg: ffmpegBin, FFprobe: ffprobeBin})
	return &laneFixture{t: t, dir: dir, mediaDir: mediaDir, dbm: dbm, queue: queue, store: store, eng: eng}
}

func (f *laneFixture) writeSource(name, content string) string {
	f.t.Helper()
	p := filepath.Join(f.mediaDir, "Movies", name)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
	return p
}

func (f *laneFixture) enqueue(rel, preset string, replace bool) int64 {
	f.t.Helper()
	ctx := context.Background()
	tj, err := f.store.Create(ctx, rel, preset, "software", media.StoredOptions{}, replace, 15, 1)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.queue.Enqueue(ctx, "media.transcode", map[string]any{"transcode_id": tj.ID, "origin": "api.transcodes"}, 1, "transcode:"+rel); err != nil {
		f.t.Fatal(err)
	}
	return tj.ID
}

func (f *laneFixture) row(id int64) media.TranscodeJob {
	f.t.Helper()
	row, err := f.store.Load(context.Background(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	return row
}

func (f *laneFixture) convert(rel, preset string, replace bool) media.TranscodeJob {
	f.t.Helper()
	id := f.enqueue(rel, preset, replace)
	if !f.eng.ProcessOneTranscode(context.Background()) {
		f.t.Fatal("expected the queued transcode to be processed")
	}
	return f.row(id)
}

func (f *laneFixture) encoderRuns() int {
	b, _ := os.ReadFile(filepath.Join(f.dir, "encoder-runs"))
	return strings.Count(string(b), "ran")
}

func (f *laneFixture) folder() []string {
	entries, _ := os.ReadDir(filepath.Join(f.mediaDir, "Movies"))
	names := []string{}
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	return string(b)
}

func TestSpaceSavingConversionThatGrowsTheFileKeepsTheOriginal(t *testing.T) {
	f := newLaneFixture(t, `printf 'this conversion came out larger than what it was meant to shrink' > "$out"`, "10.0", "10.0")
	src := f.writeSource("Movie.mkv", "small original")

	row := f.convert("Movies/Movie.mkv", "1080p-hevc-direct", true)
	if row.State != "completed" || row.Outcome != media.OutcomeOriginalKept || !strings.Contains(row.Error, "not smaller than the original") {
		t.Fatalf("expected the job to finish with the original kept and say why, got state=%q outcome=%q error=%q", row.State, row.Outcome, row.Error)
	}
	if row.OutputRelPath != "Movies/Movie.mkv" {
		t.Fatalf("the job must point at the kept original, got %q", row.OutputRelPath)
	}
	if got := readFile(t, src); got != "small original" {
		t.Fatalf("original was replaced by a larger file: %q", got)
	}
	if names := f.folder(); len(names) != 1 {
		t.Fatalf("expected only the original in the folder, got %v", names)
	}
}

func TestCompatibilityConversionMayGrowTheFile(t *testing.T) {
	f := newLaneFixture(t, `printf 'a compatibility copy is allowed to be larger than its source' > "$out"`, "10.0", "10.0")
	f.writeSource("Movie.mkv", "small original")

	row := f.convert("Movies/Movie.mkv", "1080p-h264-compat", true)
	if row.State != "completed" {
		t.Fatalf("a compatibility conversion must not be size-guarded, got state=%q error=%q", row.State, row.Error)
	}
	if got := readFile(t, filepath.Join(f.mediaDir, "Movies", "Movie.mp4")); !strings.HasPrefix(got, "a compatibility copy") {
		t.Fatalf("converted file not in place: %q", got)
	}
}

func TestSourceThatEndsEarlyIsNeverReplaced(t *testing.T) {
	f := newLaneFixture(t, `printf 'x' > "$out"
echo '[in#0/matroska,webm @ 0x1] File ended prematurely' >&2`, "10.0", "10.0")
	src := f.writeSource("Movie.mkv", "the complete original file")

	row := f.convert("Movies/Movie.mkv", "1080p-h264-compat", true)
	if row.State != "failed" || !strings.Contains(row.Error, "could not be read to its end") {
		t.Fatalf("expected a failed job explaining the source could not be read, got state=%q error=%q", row.State, row.Error)
	}
	if got := readFile(t, src); got != "the complete original file" {
		t.Fatalf("original was replaced by a conversion of a partly read source: %q", got)
	}
	if names := f.folder(); len(names) != 1 {
		t.Fatalf("expected only the original in the folder, got %v", names)
	}
}

func TestOutputMissingTheEndOfTheVideoIsNeverPutInPlace(t *testing.T) {
	f := newLaneFixture(t, `printf 'x' > "$out"`, "900.0", "858.7")
	src := f.writeSource("Movie.mkv", "the complete original file")

	row := f.convert("Movies/Movie.mkv", "1080p-h264-compat", true)
	if row.State != "failed" || !strings.Contains(row.Error, "shorter than the source") {
		t.Fatalf("expected verification to reject a conversion 41 seconds short, got state=%q error=%q", row.State, row.Error)
	}
	if got := readFile(t, src); got != "the complete original file" {
		t.Fatalf("original was replaced by a truncated conversion: %q", got)
	}
}

func TestNameConflictIsReportedBeforeAnyEncoding(t *testing.T) {
	f := newLaneFixture(t, `printf 'x' > "$out"`, "10.0", "10.0")
	src := f.writeSource("Movie.mkv", "original")
	other := f.writeSource("Movie.mp4", "another version the owner keeps")

	row := f.convert("Movies/Movie.mkv", "1080p-h264-compat", true)
	if row.State != "failed" || !strings.Contains(row.Error, `"Movie.mp4" already exists`) {
		t.Fatalf("expected the conflict to be named, got state=%q error=%q", row.State, row.Error)
	}
	if n := f.encoderRuns(); n != 0 {
		t.Fatalf("the encoder ran %d time(s) for a conversion that could never be put in place", n)
	}
	if readFile(t, src) != "original" || readFile(t, other) != "another version the owner keeps" {
		t.Fatal("a file was changed by a conversion that was refused")
	}
}

func TestLibraryUpdateFailureAfterRenamingReplaceFailsTheJobNamingBothPaths(t *testing.T) {
	f := newLaneFixture(t, `printf 'converted' > "$out"`, "10.0", "10.0")
	f.writeSource("Movie.mkv", "original")
	if _, err := f.dbm.Main.ExecContext(context.Background(), "ALTER TABLE watch_progress RENAME TO watch_progress_off"); err != nil {
		t.Fatal(err)
	}

	row := f.convert("Movies/Movie.mkv", "1080p-h264-compat", true)

	if row.State != "failed" {
		t.Fatalf("the library still points at a file that is gone, yet the job is %q", row.State)
	}
	if !strings.Contains(row.Error, `"Movies/Movie.mp4"`) || !strings.Contains(row.Error, `"Movies/Movie.mkv"`) {
		t.Fatalf("the error must name the new and the old path: %q", row.Error)
	}
}

func TestBootReconcileFinishesAReplaceThatOnlyMissedBackupRemoval(t *testing.T) {
	f := newLaneFixture(t, `printf 'x' > "$out"`, "10.0", "10.0")
	ctx := context.Background()
	src := f.writeSource("Movie.mkv", "verified conversion already moved into place")
	bak := f.writeSource("Movie.mkv"+media.BackupSuffix, "original set aside during the replace")

	tj, err := f.store.Create(ctx, "Movies/Movie.mkv", "strip-non-english", "auto", media.StoredOptions{}, true, 1024, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.MarkRunning(ctx, tj.ID, "copy", "Movies/Movie.mkv"); err != nil {
		t.Fatal(err)
	}

	f.eng.ReconcileTranscodesOnBoot(ctx)

	if _, err := os.Lstat(bak); err == nil {
		t.Fatal("the spare backup is still there and would block every later conversion of this file")
	}
	if got := readFile(t, src); got != "verified conversion already moved into place" {
		t.Fatalf("the finished conversion was disturbed: %q", got)
	}
	row, _ := f.store.Load(ctx, tj.ID)
	if row.State != "completed" {
		t.Fatalf("a replace that finished on disk must be recorded as completed, got %q (%s)", row.State, row.Error)
	}
}

func TestBootReconcileFinishesAReplaceThatChangedTheFileName(t *testing.T) {
	f := newLaneFixture(t, `printf 'x' > "$out"`, "10.0", "10.0")
	ctx := context.Background()
	src := filepath.Join(f.mediaDir, "Movies", "Movie.avi")
	bak := f.writeSource("Movie.avi"+media.BackupSuffix, "original set aside during the replace")
	out := f.writeSource("Movie.mkv", "verified conversion already moved into place")

	tj, err := f.store.Create(ctx, "Movies/Movie.avi", "1080p-h264-compat", "auto", media.StoredOptions{}, true, 1024, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.MarkRunning(ctx, tj.ID, "copy", "Movies/Movie.mkv"); err != nil {
		t.Fatal(err)
	}

	f.eng.ReconcileTranscodesOnBoot(ctx)

	if _, err := os.Lstat(src); err == nil {
		t.Fatal("the original was put back next to the finished conversion, leaving two copies")
	}
	if _, err := os.Lstat(bak); err == nil {
		t.Fatal("the spare backup is still there")
	}
	if got := readFile(t, out); got != "verified conversion already moved into place" {
		t.Fatalf("the finished conversion was disturbed: %q", got)
	}
	row, _ := f.store.Load(ctx, tj.ID)
	if row.State != "completed" || row.OutputRelPath != "Movies/Movie.mkv" {
		t.Fatalf("a replace that finished on disk must be recorded as completed, got %q (%s) out=%q", row.State, row.Error, row.OutputRelPath)
	}
}

func TestBootReconcileRestoresOriginalWhenRenamedOutputWasNotPlaced(t *testing.T) {
	f := newLaneFixture(t, `printf 'x' > "$out"`, "10.0", "10.0")
	ctx := context.Background()
	src := filepath.Join(f.mediaDir, "Movies", "Movie.avi")
	f.writeSource("Movie.avi"+media.BackupSuffix, "the only copy of the original")

	tj, err := f.store.Create(ctx, "Movies/Movie.avi", "1080p-h264-compat", "auto", media.StoredOptions{}, true, 1024, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.MarkRunning(ctx, tj.ID, "copy", "Movies/Movie.mkv"); err != nil {
		t.Fatal(err)
	}

	f.eng.ReconcileTranscodesOnBoot(ctx)

	if got := readFile(t, src); got != "the only copy of the original" {
		t.Fatalf("original was not restored: %q", got)
	}
}

func TestBootReconcileRestoresAnOriginalStrandedByAFailedReplace(t *testing.T) {
	f := newLaneFixture(t, `printf 'x' > "$out"`, "10.0", "10.0")
	ctx := context.Background()
	src := filepath.Join(f.mediaDir, "Movies", "Movie.mkv")
	f.writeSource("Movie.mkv"+media.BackupSuffix, "the only copy of the original")
	unrelated := f.writeSource("Other.mkv"+media.BackupSuffix, "a file this install never created")

	tj, err := f.store.Create(ctx, "Movies/Movie.mkv", "1080p-h264-compat", "auto", media.StoredOptions{}, true, 1024, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.MarkFailed(ctx, tj.ID, `replace original failed: rename: input/output error; the original could not be moved back and is still in the folder as "Movie.mkv.vibarr.bak" (it is restored automatically on the next start)`); err != nil {
		t.Fatal(err)
	}

	f.eng.ReconcileTranscodesOnBoot(ctx)

	if got := readFile(t, src); got != "the only copy of the original" {
		t.Fatalf("stranded original was not restored: %q", got)
	}
	if got := readFile(t, unrelated); got != "a file this install never created" {
		t.Fatalf("a backup file no job of this install refers to was touched: %q", got)
	}
}

func TestOneLaneWakeupConvertsEveryQueuedFile(t *testing.T) {
	f := newLaneFixture(t, `printf 'x' > "$out"`, "10.0", "10.0")
	ids := []int64{}
	for _, name := range []string{"One.mkv", "Two.mkv", "Three.mkv"} {
		f.writeSource(name, "original")
		ids = append(ids, f.enqueue("Movies/"+name, "1080p-h264-compat", false))
	}

	f.eng.drainTranscodes(context.Background())

	for _, id := range ids {
		if row := f.row(id); row.State != "completed" {
			t.Fatalf("job %d was left %q (%s) after the lane woke up; short jobs must not wait for another wakeup each", id, row.State, row.Error)
		}
	}
}

func TestShutdownDuringAnEncodeLeavesTheJobQueuedForTheNextStart(t *testing.T) {
	f := newLaneFixture(t, `printf 'partial' > "$out"
sleep 30`, "10.0", "10.0")
	src := f.writeSource("Movie.mkv", "original")
	id := f.enqueue("Movies/Movie.mkv", "1080p-h264-compat", true)

	ctx, shutdown := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.eng.ProcessOneTranscode(ctx)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for f.encoderRuns() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the encoder never started")
		}
		time.Sleep(20 * time.Millisecond)
	}
	shutdown()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("the lane did not stop after shutdown")
	}

	row := f.row(id)
	if row.State != "queued" {
		t.Fatalf("a conversion interrupted by a normal shutdown must wait for the next start, got %q (%s)", row.State, row.Error)
	}
	var jobState string
	if err := f.dbm.Main.QueryRow("SELECT state FROM jobs WHERE id = ?", row.JobID).Scan(&jobState); err == nil && jobState != "queued" {
		t.Fatalf("worker job should be queued again, got %q", jobState)
	}
	if got := readFile(t, src); got != "original" {
		t.Fatalf("original was changed by an interrupted conversion: %q", got)
	}
	if names := f.folder(); len(names) != 1 {
		t.Fatalf("an interrupted conversion left files behind: %v", names)
	}
}
