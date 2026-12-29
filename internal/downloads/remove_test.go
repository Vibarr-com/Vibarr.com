package downloads

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestRemoveFromClientRejectsWildcardAndDelimiters(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()

	svc := NewService(dbm)
	for _, bad := range []string{"all", "ALL", "abc|def", "abc,def", "abc;def", "abc def"} {
		if err := svc.RemoveFromClient(context.Background(), 1, bad, true); err == nil || !strings.Contains(err.Error(), "wildcards") {
			t.Fatalf("RemoveFromClient(%q) = %v, want wildcard/delimiter rejection", bad, err)
		}
	}
}
