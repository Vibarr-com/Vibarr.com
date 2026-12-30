package importer

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestStagingTrashNameKeepsTheExtensionOfALongPath(t *testing.T) {
	long := strings.Repeat("とても長いリリース名", 8) + "/" + strings.Repeat("Some.Long.Release.Name.", 6) + "mkv"
	got := stagingTrashLeaf(long)
	if !strings.HasSuffix(got, ".mkv") {
		t.Errorf("a long staging path lost its extension in the recycle bin: %q", got)
	}
	if len(got) > safeNameBytes || !utf8.ValidString(got) || strings.ContainsAny(got, `/\`) {
		t.Errorf("recycle bin name must be one valid name of at most %d bytes, got %d: %q", safeNameBytes, len(got), got)
	}
	if got, want := stagingTrashLeaf("Job/Some.Movie.2008.mkv"), "Job_Some.Movie.2008.mkv"; got != want {
		t.Errorf("short names stay as they were: got %q want %q", got, want)
	}
	folder := strings.Repeat("Stuck.Unpack.Folder ", 9)
	if got := stagingTrashLeaf(folder); got != SafeName(folder) {
		t.Errorf("a long folder name without an extension is cut as before: %q", got)
	}
}
