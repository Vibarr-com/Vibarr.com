package importer

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestResolveSourceRejectsTheStagingFolderItself(t *testing.T) {
	stage := t.TempDir()
	other := filepath.Join(stage, "Other.Release.2024.1080p")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "other.mkv"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{stage, stage + string(os.PathSeparator), filepath.Join(other, "..")} {
		if _, err := ResolveSource(stage, raw, nil); !errors.Is(err, ErrOutsideStaging) {
			t.Fatalf("ResolveSource(%q) = %v, want ErrOutsideStaging", raw, err)
		}
	}
	if got, err := ResolveSource(stage, other, nil); err != nil || filepath.Base(got) != filepath.Base(other) {
		t.Fatalf("job folder inside staging must resolve: %q %v", got, err)
	}
}
