package api

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/vibarr/vibarr/internal/cleanup"
)

func TestFailedTitleDeleteSaysWhy(t *testing.T) {
	german, err := os.ReadFile("../../frontend/src/lib/locales/de.js")
	if err != nil {
		t.Fatal(err)
	}
	otherMount := fmt.Errorf("move Movies/a.mkv to the recycle bin: %w", cleanup.ErrOtherMount)
	for _, tc := range []struct {
		moved  int
		err    error
		status int
		code   string
	}{
		{0, otherMount, http.StatusConflict, "files_other_mount"},
		{2, otherMount, http.StatusConflict, "files_other_mount"},
		{0, errors.New("disk error"), http.StatusInternalServerError, "files_move_failed"},
		{1, errors.New("disk error"), http.StatusInternalServerError, "files_move_failed"},
	} {
		status, code, detail := titleMoveFailedAnswer(tc.moved, tc.err)
		if status != tc.status || code != tc.code {
			t.Errorf("%v: answered %d %s, want %d %s", tc.err, status, code, tc.status, tc.code)
		}
		if names := strings.Contains(detail, "different drive or mount"); names != (tc.code == "files_other_mount") {
			t.Errorf("%v: %q", tc.err, detail)
		}
		if says := strings.Contains(detail, "already moved"); says != (tc.moved > 0) {
			t.Errorf("%d files moved: %q", tc.moved, detail)
		}
		if key := `"` + detail + `": "`; !strings.Contains(string(german), key) {
			t.Errorf("%q has no translation", detail)
		}
	}
}
