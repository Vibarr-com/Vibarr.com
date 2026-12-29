package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/library"
	"github.com/vibarr/vibarr/internal/scanner"
)

// libraryProtectedPaths are folders no library folder may overlap.
func (s *Server) libraryProtectedPaths(ctx context.Context) []string {
	out := []string{s.configuredStagingDirCtx(ctx)}
	if s.cfg != nil && strings.TrimSpace(s.cfg.ConfigDir) != "" {
		out = append(out, s.cfg.ConfigDir, s.cfg.BackupsDir())
	}
	return out
}

// importMediaRootCtx returns both the concrete library_roots.id and folder path assigned to
// the title being imported (or the main root for downloads without a title). A title that cannot
// be placed returns empty strings so its import waits instead of landing somewhere else.
func (s *Server) importMediaRootCtx(ctx context.Context) (string, string) {
	titleID, ok := library.TitleFromContext(ctx)
	if !ok || s.library == nil {
		dir := s.configuredMediaDirCtx(ctx)
		if s.library != nil {
			if mr, err := s.library.MainRoot(ctx); err == nil {
				return string(mr.ID), dir
			}
		}
		return "", dir
	}
	root, err := s.library.PlaceTitle(ctx, titleID)
	if err != nil {
		slog.Warn("import is waiting: the title has no usable library folder", "title_id", titleID, "err", err)
		return "", ""
	}
	return string(root.ID), root.Path
}

// importMediaDirCtx is the importer's library folder path helper.
func (s *Server) importMediaDirCtx(ctx context.Context) string {
	_, dir := s.importMediaRootCtx(ctx)
	return dir
}

func writeLibraryError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, library.ErrRootNotFound), errors.Is(err, library.ErrTitleNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, library.ErrRootInvalid), errors.Is(err, library.ErrInvalidRelPath), errors.Is(err, library.ErrRootRequired):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, library.ErrRootOverlap), errors.Is(err, library.ErrRootInUse), errors.Is(err, library.ErrRootLimit),
		errors.Is(err, library.ErrMainRoot), errors.Is(err, library.ErrKindMismatch), errors.Is(err, library.ErrLocationConflict),
		errors.Is(err, library.ErrStaleRevision):
		writeError(w, http.StatusConflict, err.Error())
	default:
		slog.Warn("library folder request failed", "err", err)
		writeError(w, http.StatusInternalServerError, "library folder request failed")
	}
}

func (s *Server) handleListLibraryRoots(w http.ResponseWriter, r *http.Request) {
	sts, err := s.library.Statuses(r.Context())
	if err != nil {
		writeLibraryError(w, err)
		return
	}
	rev, err := s.library.Revision(r.Context())
	if err != nil {
		writeLibraryError(w, err)
		return
	}
	defaults := map[string]library.RootID{}
	for _, st := range sts {
		for _, k := range st.DefaultFor {
			defaults[k] = st.ID
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"revision":         rev,
		"max_roots":        library.MaxRoots,
		"default_movie_id": defaults[library.KindMovie],
		"default_tv_id":    defaults[library.KindTV],
		"roots":            sts,
	})
}

func decodeStrict(w http.ResponseWriter, r *http.Request, limit int64, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return false
	}
	return true
}

func (s *Server) handleValidateLibraryRoot(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Path string `json:"path"`
	}
	if !decodeStrict(w, r, 8<<10, &in) {
		return
	}
	clean, err := s.library.CheckCandidate(r.Context(), in.Path, "")
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": clean})
}

func (s *Server) handleAddLibraryRoot(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Path      string `json:"path"`
		Label     string `json:"label"`
		MediaKind string `json:"media_kind"`
	}
	if !decodeStrict(w, r, 8<<10, &in) {
		return
	}
	root, err := s.library.AddRoot(r.Context(), library.AddInput{Path: in.Path, Label: in.Label, MediaKind: in.MediaKind})
	if err != nil {
		writeLibraryError(w, err)
		return
	}
	s.syncUnpackToolDirs(r.Context())
	s.invalidateWatchIndex()
	_, _ = s.events.Publish(r.Context(), "library.root_added", map[string]any{"root_id": root.ID, "label": root.Label}, "library_root", string(root.ID))
	writeJSON(w, http.StatusCreated, root)
}

func (s *Server) handleUpdateLibraryRoot(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Label     *string `json:"label"`
		MediaKind *string `json:"media_kind"`
		Revision  int64   `json:"revision"`
	}
	if !decodeStrict(w, r, 8<<10, &in) {
		return
	}
	root, err := s.library.UpdateRoot(r.Context(), library.RootID(r.PathValue("id")), library.UpdateInput{
		Label: in.Label, MediaKind: in.MediaKind, Revision: in.Revision,
	})
	if err != nil {
		writeLibraryError(w, err)
		return
	}
	s.invalidateWatchIndex()
	writeJSON(w, http.StatusOK, root)
}

func (s *Server) handleSetDefaultLibraryRoot(w http.ResponseWriter, r *http.Request) {
	var in struct {
		MediaKind string `json:"media_kind"`
		RootID    string `json:"root_id"`
	}
	if !decodeStrict(w, r, 4<<10, &in) {
		return
	}
	if err := s.library.SetDefault(r.Context(), strings.ToLower(strings.TrimSpace(in.MediaKind)), library.RootID(in.RootID)); err != nil {
		writeLibraryError(w, err)
		return
	}
	_, _ = s.events.Publish(r.Context(), "library.default_changed", map[string]any{"media_kind": in.MediaKind, "root_id": in.RootID}, "library_root", in.RootID)
	s.handleListLibraryRoots(w, r)
}

func (s *Server) handleLibraryRootUsage(w http.ResponseWriter, r *http.Request) {
	u, err := s.library.RootUsage(r.Context(), library.RootID(r.PathValue("id")))
	if err != nil {
		writeLibraryError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"usage": u, "removable": !u.InUse()})
}

func (s *Server) handleDeleteLibraryRoot(w http.ResponseWriter, r *http.Request) {
	id := library.RootID(r.PathValue("id"))
	var rev int64
	if raw := strings.TrimSpace(r.URL.Query().Get("revision")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			writeError(w, http.StatusBadRequest, "invalid revision")
			return
		}
		rev = v
	}
	if err := s.library.DeleteRoot(r.Context(), id, rev); err != nil {
		if errors.Is(err, library.ErrRootInUse) {
			u, _ := s.library.RootUsage(r.Context(), id)
			writeJSON(w, http.StatusConflict, map[string]any{"detail": err.Error(), "code": "root_in_use", "usage": u})
			return
		}
		writeLibraryError(w, err)
		return
	}
	s.syncUnpackToolDirs(r.Context())
	s.invalidateWatchIndex()
	_, _ = s.events.Publish(r.Context(), "library.root_removed", map[string]any{"root_id": id}, "library_root", string(id))
	w.WriteHeader(http.StatusNoContent)
}

func parseTitleID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, err == nil && id > 0
}

func (s *Server) handleGetTitleLocation(w http.ResponseWriter, r *http.Request) {
	titleID, ok := parseTitleID(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid title id")
		return
	}
	var exists int
	if err := s.db.Main.QueryRowContext(r.Context(), "SELECT COUNT(*) FROM titles WHERE id = ?", titleID).Scan(&exists); err != nil || exists == 0 {
		writeError(w, http.StatusNotFound, "title not found")
		return
	}
	loc, found, err := s.library.TitleLocation(r.Context(), titleID)
	if err != nil {
		writeLibraryError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"title_id": titleID, "assigned": found, "location": loc})
}

func (s *Server) handlePutTitleLocation(w http.ResponseWriter, r *http.Request) {
	titleID, ok := parseTitleID(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid title id")
		return
	}
	var in struct {
		RootID string `json:"root_id"`
	}
	if !decodeStrict(w, r, 4<<10, &in) {
		return
	}
	loc, err := s.library.AssignTitle(r.Context(), titleID, library.RootID(strings.TrimSpace(in.RootID)), library.SourceOwner)
	if err != nil {
		writeLibraryError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"title_id": titleID, "assigned": true, "location": loc})
}

// checkNewTitleRoot validates the folder an owner picked for a title about to be added. An empty
// choice leaves the title to the default folder for its kind.
func (s *Server) checkNewTitleRoot(w http.ResponseWriter, r *http.Request, rootID, mediaType string) bool {
	rootID = strings.TrimSpace(rootID)
	if rootID == "" {
		return true
	}
	root, err := s.library.Root(r.Context(), library.RootID(rootID))
	if err != nil {
		writeLibraryError(w, err)
		return false
	}
	if !root.Accepts(mediaType) {
		writeLibraryError(w, library.ErrKindMismatch)
		return false
	}
	return true
}

// assignCreatedTitle pins a just-added title to the folder the owner picked. A title that already
// existed with files elsewhere keeps its folder.
func (s *Server) assignCreatedTitle(ctx context.Context, titleID int64, rootID string) {
	rootID = strings.TrimSpace(rootID)
	if rootID == "" || titleID <= 0 {
		return
	}
	if _, err := s.library.AssignTitle(ctx, titleID, library.RootID(rootID), library.SourceOwner); err != nil {
		slog.Warn("could not assign the new title to its library folder", "title_id", titleID, "err", err)
	}
}

// checkLibrarySettingPaths refuses changed media_dir and staging_dir values that target OS system
// folders or would overlap protected directories or library roots.
func (s *Server) checkLibrarySettingPaths(ctx context.Context, patch map[string]any) error {
	var media, staging string
	if raw, hasMedia := patch["media_dir"]; hasMedia {
		str, ok := raw.(string)
		if !ok {
			return fmt.Errorf("%w: media_dir must be a string", library.ErrRootInvalid)
		}
		media = strings.TrimSpace(str)
		if media == "" {
			media = strings.TrimSpace(config.DefaultMediaDir())
		}
		if cur := strings.TrimSpace(s.configuredMediaDirCtx(ctx)); cur != "" && media != "" && filepath.Clean(media) == filepath.Clean(cur) {
			media = ""
		}
	}
	if raw, hasStaging := patch["staging_dir"]; hasStaging {
		str, ok := raw.(string)
		if !ok {
			return fmt.Errorf("%w: staging_dir must be a string", library.ErrRootInvalid)
		}
		staging = strings.TrimSpace(str)
		if staging == "" {
			staging = strings.TrimSpace(config.DefaultStagingDir())
		}
		if cur := strings.TrimSpace(s.configuredStagingDirCtx(ctx)); cur != "" && staging != "" && filepath.Clean(staging) == filepath.Clean(cur) {
			staging = ""
		}
	}
	if media == "" && staging == "" {
		return nil
	}
	return s.library.CheckSettingsPaths(ctx, media, staging)
}

// playerRoot picks the library folder for a playback request: the root_id query parameter, else
// the folder the library catalog records for the path, else the main folder. scope is empty for
// the main folder.
func (s *Server) playerRoot(r *http.Request, rel string) (dir string, scope library.RootID, status int, err error) {
	requested := strings.TrimSpace(r.URL.Query().Get("root_id"))
	root, err := s.library.PickRoot(r.Context(), requested, rel)
	if err != nil {
		switch {
		case errors.Is(err, library.ErrInvalidRelPath) && requested == "":
			return s.configuredMediaDir(r), "", http.StatusOK, nil
		case errors.Is(err, library.ErrRootRequired):
			return "", "", http.StatusBadRequest, err
		case errors.Is(err, library.ErrRootNotFound), errors.Is(err, library.ErrInvalidRelPath):
			return "", "", http.StatusNotFound, errors.New("media file not found")
		default:
			slog.Warn("library folder lookup failed", "err", err)
			return "", "", http.StatusInternalServerError, errors.New("library folder lookup failed")
		}
	}
	if root.IsMain {
		return s.configuredMediaDir(r), "", http.StatusOK, nil
	}
	return root.Path, root.ID, http.StatusOK, nil
}

// scanTarget returns the folder a scan or import works in: root_id when given, else the main folder.
func (s *Server) scanTarget(w http.ResponseWriter, r *http.Request, rootID string) (string, scanner.RootTarget, bool) {
	main, err := s.library.MainRoot(r.Context())
	if err != nil {
		writeLibraryError(w, err)
		return "", scanner.RootTarget{}, false
	}
	rootID = strings.TrimSpace(rootID)
	if rootID == "" || rootID == string(main.ID) {
		return s.configuredMediaDir(r), scanner.RootTarget{ID: string(main.ID), MainID: string(main.ID)}, true
	}
	root, err := s.library.Root(r.Context(), library.RootID(rootID))
	if err != nil {
		writeLibraryError(w, err)
		return "", scanner.RootTarget{}, false
	}
	return root.Path, scanner.RootTarget{ID: string(root.ID), MainID: string(main.ID)}, true
}
