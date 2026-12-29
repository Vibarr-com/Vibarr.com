package cleanup

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTrashTitleFilesMovesAFileItsOwnRowsRecordUnderTwoCases(t *testing.T) {
	const rel = "TV/Show/Show - S01E01.mkv"
	lower := strings.ToLower(rel)
	dbm, svc, mediaDir, tid := seedShow(t, []string{rel, lower})
	full := filepath.Join(mediaDir, filepath.FromSlash(rel))
	upperInfo, err := os.Lstat(full)
	if err != nil {
		t.Fatal(err)
	}
	lowerInfo, err := os.Lstat(filepath.Join(mediaDir, filepath.FromSlash(lower)))
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(upperInfo, lowerInfo) {
		t.Skip("the test folder tells names apart by case")
	}

	res, err := svc.TrashTitleFiles(context.Background(), tid, "tv")
	if err != nil {
		t.Fatalf("TrashTitleFiles: %v (%+v)", err, res)
	}
	if res.Moved != 1 || res.Bytes != 16 {
		t.Fatalf("result = %+v, want the file moved once", res)
	}
	var pruned int
	if err := dbm.ReadMain().QueryRow("SELECT COUNT(*) FROM episodes WHERE title_id = ? AND status = 'pruned' AND file_path = ''", tid).Scan(&pruned); err != nil {
		t.Fatal(err)
	}
	if pruned != 2 {
		t.Fatalf("%d rows pruned, want both", pruned)
	}
}
