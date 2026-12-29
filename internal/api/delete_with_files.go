package api

import (
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/vibarr/vibarr/internal/cleanup"
)

// trashTitleFilesIfAsked moves a title's video files to the recycle bin when the owner asked to delete
// them too (?delete_files=true). It writes the error answer itself and returns ok=false when the title
// must be kept: then no file has moved, or the ones that did are in the recycle bin.
func (s *Server) trashTitleFilesIfAsked(w http.ResponseWriter, r *http.Request, titleID int64, mediaType string) (*cleanup.TitleFilesResult, bool) {
	ask, _ := strconv.ParseBool(strings.TrimSpace(r.URL.Query().Get("delete_files")))
	if !ask {
		return nil, true
	}
	if s.cleanup == nil {
		writeError(w, http.StatusServiceUnavailable, "the recycle bin is not available")
		return nil, false
	}
	res, err := s.cleanup.TrashTitleFiles(r.Context(), titleID, mediaType)
	switch {
	case err == nil:
		return &res, true
	case errors.Is(err, sql.ErrNoRows):
		writeError(w, http.StatusNotFound, "title not found")
	case errors.Is(err, cleanup.ErrAlreadyRunning):
		writeError(w, http.StatusConflict, "A library clean-up is running. Try again in a moment.")
	case errors.Is(err, cleanup.ErrTitleFilesRefused):
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":  "files_refused",
			"detail": "Nothing was deleted: some files are outside the library folders, are links, or sit on a folder that is offline.",
			"files":  res,
		})
	default:
		slog.Warn("moving title files to the recycle bin failed", "title_id", titleID, "moved", res.Moved, "err", err)
		status, code, detail := titleMoveFailedAnswer(res.Moved, err)
		writeJSON(w, status, map[string]any{"error": code, "detail": detail, "files": res})
	}
	return nil, false
}

// titleMoveFailedAnswer words a failed move; moved counts the files that stayed in the recycle bin.
func titleMoveFailedAnswer(moved int, err error) (status int, code, detail string) {
	status, code, detail = http.StatusInternalServerError, "files_move_failed", "The title was kept and its files were not deleted."
	if moved > 0 {
		detail = "The title was kept. Files already moved are in the recycle bin."
	}
	if errors.Is(err, cleanup.ErrOtherMount) {
		status, code = http.StatusConflict, "files_other_mount"
		detail = "The title was kept: its files are on a different drive or mount than the library's recycle bin, so they cannot be moved there."
		if moved > 0 {
			detail += " Files already moved are in the recycle bin."
		}
	}
	return status, code, detail
}

func filesMoved(res *cleanup.TitleFilesResult) int {
	if res == nil {
		return 0
	}
	return res.Moved
}

func writeDeleted(w http.ResponseWriter, files *cleanup.TitleFilesResult) {
	out := map[string]any{"deleted": true}
	if files != nil {
		out["files"] = files
	}
	writeJSON(w, http.StatusOK, out)
}
