package downloads

import (
	"context"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/unpack"
)

func TestIncompleteDownloadNeverReportsFullHealth(t *testing.T) {
	err := verifyWithoutRecoverySet(context.Background(), t.TempDir(), &unpack.Par2Report{}, 1, 3602)
	if err == nil {
		t.Fatal("a download with a missing article and nothing to repair it with must fail")
	}
	if strings.Contains(err.Error(), "health 100.0%") {
		t.Fatalf("a download with missing articles must not read as fully healthy: %v", err)
	}
	if !strings.Contains(err.Error(), "1/3602 missing articles, health 99.9%") {
		t.Fatalf("unexpected failure text: %v", err)
	}
}
