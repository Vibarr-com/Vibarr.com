package worker

import (
	"context"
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

func TestSourceUnchangedDetectsSwappedAndRewrittenFiles(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "Movie.mkv")
	if err := os.WriteFile(src, []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := sourceUnchanged(src, before); err != nil {
		t.Fatalf("untouched source reported as changed: %v", err)
	}

	// Rewritten in place with a different size.
	if err := os.WriteFile(src, []byte("a longer upgraded release"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := sourceUnchanged(src, before); err == nil {
		t.Fatal("expected a rewritten source to be reported as changed")
	}

	// Swapped for another file of identical size (what an import that renames into place does).
	before, _ = os.Stat(src)
	incoming := filepath.Join(dir, ".incoming")
	if err := os.WriteFile(incoming, []byte("A LONGER UPGRADED RELEASE"), 0o644); err != nil {
		t.Fatal(err)
	}
	future := before.ModTime().Add(2 * time.Second)
	if err := os.Chtimes(incoming, future, future); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(incoming, src); err != nil {
		t.Fatal(err)
	}
	if err := sourceUnchanged(src, before); err == nil {
		t.Fatal("expected a swapped source to be reported as changed")
	}

	if err := os.Remove(src); err != nil {
		t.Fatal(err)
	}
	if err := sourceUnchanged(src, before); err == nil {
		t.Fatal("expected a deleted source to be reported as changed")
	}
}

func TestReplaceOriginalHandlesExtensionThatDiffersOnlyByCase(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "Movie.MKV")
	tmp := filepath.Join(dir, ".Movie.vibarr.tmp.1.mkv")
	final := filepath.Join(dir, "Movie.mkv")
	if err := os.WriteFile(src, []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmp, []byte("converted"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(final); err != nil {
		t.Skip("filesystem is case-sensitive; Movie.MKV and Movie.mkv are different files here")
	}
	if err := replaceOriginalSafely(src, tmp, final); err != nil {
		t.Fatalf("in-place replace of a file with an upper-case extension failed: %v", err)
	}
	got, err := os.ReadFile(final)
	if err != nil || string(got) != "converted" {
		t.Fatalf("expected converted content at %s, got %q err=%v", final, got, err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		names := []string{}
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("expected exactly one file left, got %v", names)
	}
}

// writeStubTools installs fake ffmpeg/ffprobe scripts. The fake ffmpeg writes its output file and then
// swaps the source for a different file, the way an upgrade import does while a long encode is running.
func writeStubTools(t *testing.T, dir string) (ffmpeg, ffprobe string) {
	t.Helper()
	ffprobe = filepath.Join(dir, "ffprobe")
	probeScript := `#!/bin/sh
cat <<'JSON'
{"format":{"format_name":"matroska,webm","duration":"10.0","size":"1000"},
 "streams":[{"index":0,"codec_type":"video","codec_name":"mpeg2video","width":64,"height":48}]}
JSON
`
	if err := os.WriteFile(ffprobe, []byte(probeScript), 0o755); err != nil {
		t.Fatal(err)
	}
	ffmpeg = filepath.Join(dir, "ffmpeg")
	encodeScript := `#!/bin/sh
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
printf 'converted from the old release' > "$out"
printf 'a newer upgraded release' > "$in.incoming"
mv "$in.incoming" "$in"
echo "out_time_us=10000000"
echo "progress=end"
`
	if err := os.WriteFile(ffmpeg, []byte(encodeScript), 0o755); err != nil {
		t.Fatal(err)
	}
	return ffmpeg, ffprobe
}

func TestTranscodeDoesNotReplaceSourceThatChangedDuringEncode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("stub encoder is a POSIX shell script")
	}
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	mediaDir := filepath.Join(dir, "media")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(mediaDir, "Movies"), 0o755); err != nil {
		t.Fatal(err)
	}
	ffmpegBin, ffprobeBin := writeStubTools(t, binDir)
	// Only the stubs are reachable, so hardware detection can never start a real encoder.
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+"/bin"+string(os.PathListSeparator)+"/usr/bin")

	src := filepath.Join(mediaDir, "Movies", "Movie.mkv")
	if err := os.WriteFile(src, []byte("the old release"), 0o644); err != nil {
		t.Fatal(err)
	}

	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	ctx := context.Background()
	if _, err := dbm.Main.ExecContext(ctx,
		"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('general', 'media_dir', ?, '2026-12-11T00:00:00Z')",
		`"`+filepath.ToSlash(mediaDir)+`"`,
	); err != nil {
		t.Fatal(err)
	}

	queue := jobs.NewQueue(dbm)
	store := media.NewTranscodeStore(dbm)
	eng := NewEngine(dbm, queue, events.NewBus(dbm), nil, nil, nil, dir)
	eng.SetTranscoder(store, media.Runner{FFmpeg: ffmpegBin, FFprobe: ffprobeBin})

	tj, err := store.Create(ctx, "Movies/Movie.mkv", "1080p-h264-compat", "software", media.StoredOptions{}, true, 15, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := queue.Enqueue(ctx, "media.transcode", map[string]any{"transcode_id": tj.ID, "origin": "api.transcodes"}, 1, "transcode:test"); err != nil {
		t.Fatal(err)
	}

	if !eng.ProcessOneTranscode(ctx) {
		t.Fatal("expected the queued transcode to be processed")
	}

	got, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("the file that replaced the source during the encode is gone: %v", err)
	}
	if string(got) != "a newer upgraded release" {
		t.Fatalf("source that changed during the encode was overwritten, content=%q", got)
	}
	entries, _ := os.ReadDir(filepath.Dir(src))
	for _, e := range entries {
		if e.Name() != "Movie.mkv" {
			t.Fatalf("unexpected leftover file %q next to the source", e.Name())
		}
	}
	row, err := store.Load(ctx, tj.ID)
	if err != nil {
		t.Fatal(err)
	}
	if row.State != "failed" || !strings.Contains(row.Error, "changed") {
		t.Fatalf("expected a failed job explaining the source changed, got state=%q error=%q", row.State, row.Error)
	}
}
