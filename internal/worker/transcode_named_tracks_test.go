package worker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/media"
)

// The picked tracks are stored by number, which says nothing about a file that took the old one's place
// while the job was waiting.
func TestPickedTracksAreNotAppliedToAFileThatChangedInTheQueue(t *testing.T) {
	f := newLaneFixture(t, `printf 'converted' > "$out"`, "10.0", "10.0")
	probe := `#!/bin/sh
cat <<'JSON'
{"format":{"format_name":"matroska,webm","duration":"10.0","size":"1000"},
 "streams":[{"index":0,"codec_type":"video","codec_name":"mpeg2video","width":64,"height":48,"duration":"10.0"},
  {"index":1,"codec_type":"audio","codec_name":"aac","channels":2,"tags":{"language":"eng"}},
  {"index":2,"codec_type":"audio","codec_name":"aac","channels":2,"tags":{"language":"jpn"}}]}
JSON
`
	if err := os.WriteFile(filepath.Join(f.dir, "bin", "ffprobe"), []byte(probe), 0o755); err != nil {
		t.Fatal(err)
	}
	const picked = "the file that was picked"
	run := func(name, content string) media.TranscodeJob {
		t.Helper()
		ctx := context.Background()
		f.writeSource(name, content)
		tj, err := f.store.Create(ctx, "Movies/"+name, "audio-aac-remux", "software",
			media.StoredOptions{AudioStreams: []int{1}}, true, int64(len(picked)), 1)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.queue.Enqueue(ctx, "media.transcode", map[string]any{"transcode_id": tj.ID, "origin": "api.transcodes"}, 1, "transcode:"+name); err != nil {
			t.Fatal(err)
		}
		if !f.eng.ProcessOneTranscode(ctx) {
			t.Fatal("expected the queued transcode to be processed")
		}
		return f.row(tj.ID)
	}

	const upgraded = "a newer release with other tracks"
	row := run("Changed.mp4", upgraded)
	if row.State != "failed" || !strings.Contains(row.Error, "changed since it was queued") {
		t.Errorf("state %q, error %q", row.State, row.Error)
	}
	if got := readFile(t, filepath.Join(f.mediaDir, "Movies", "Changed.mp4")); got != upgraded {
		t.Errorf("the newer file was replaced with %q", got)
	}
	if n := f.encoderRuns(); n != 0 {
		t.Errorf("the encoder ran %d time(s)", n)
	}

	if row := run("Same.mp4", picked); row.State != "completed" {
		t.Errorf("unchanged file: state %q, error %q", row.State, row.Error)
	}
}
