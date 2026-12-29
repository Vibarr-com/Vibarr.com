package creators

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestCreateLongNamesSharingPrefixGetDistinctFolders(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "act.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })

	svc := NewService(dbm)
	prefix := strings.Repeat("a", 50)
	first, err := svc.Create(ctx, CreateInput{Title: "First", ChannelURL: "https://www.youtube.com/c/" + prefix + "first"})
	if err != nil {
		t.Fatalf("first Create: %v", err)
	}
	second, err := svc.Create(ctx, CreateInput{Title: "Second", ChannelURL: "https://www.youtube.com/c/" + prefix + "second"})
	if err != nil {
		t.Fatalf("second Create: %v", err)
	}
	if first.FolderSlug == second.FolderSlug {
		t.Fatalf("both channels got folder %q", first.FolderSlug)
	}
	if len(second.FolderSlug) > 48 {
		t.Fatalf("folder %q is longer than 48 characters", second.FolderSlug)
	}
}
