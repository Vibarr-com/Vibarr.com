package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/library"
	"github.com/vibarr/vibarr/internal/photos"
	"github.com/vibarr/vibarr/internal/player"
)

const (
	photoCacheTTL        = 30 * time.Second
	photoRefreshCooldown = 5 * time.Second
)

type photoScanResult struct {
	items     []photos.PhotoItem
	albums    []photos.AlbumSummary
	truncated bool
	err       error
}

type photoInFlight struct {
	done chan struct{}
	res  photoScanResult
}

type photoScanCache struct {
	mu        sync.Mutex
	key       string
	items     []photos.PhotoItem
	albums    []photos.AlbumSummary
	truncated bool
	at        time.Time
	inflight  map[string]*photoInFlight
}

func requirePhotoAccess(w http.ResponseWriter, r *http.Request) (*auth.User, bool) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok || user == nil {
		if authed, wok := watchDeviceFromContext(r.Context()); wok && authed != nil && authed.User != nil {
			user = authed.User
			ok = true
		}
	}
	if !ok || user == nil || (!hasOwnerPrivilege(user) && !user.CanViewPhotos) {
		writeError(w, http.StatusForbidden, "Photos & GIFs access is not enabled for this account.")
		return nil, false
	}
	return user, true
}

func isWatchV1PhotoRequest(r *http.Request) bool {
	return r != nil && strings.HasPrefix(r.URL.Path, "/api/v1/watch/v1/photos/")
}

func rewritePhotoURLForRequest(r *http.Request, rawURL string) string {
	if !isWatchV1PhotoRequest(r) {
		return rawURL
	}
	return strings.Replace(rawURL, "/api/v1/photos/file", "/api/v1/watch/v1/photos/file", 1)
}

func (s *Server) photoRoots(ctx context.Context) []photos.RootSpec {
	if s.library != nil {
		roots, err := s.library.ListRoots(ctx)
		if err == nil {
			out := make([]photos.RootSpec, 0, len(roots))
			for _, r := range roots {
				if r.MediaKind == library.KindPhotos || r.MediaKind == library.KindAny || r.MediaKind == "" {
					out = append(out, photos.RootSpec{
						ID:        string(r.ID),
						Label:     r.Label,
						Path:      r.Path,
						MediaKind: r.MediaKind,
					})
				}
			}
			return out
		}
	}
	if dir := strings.TrimSpace(s.configuredMediaDirCtx(ctx)); dir != "" {
		return []photos.RootSpec{{
			ID:        "main",
			Label:     "Main library",
			Path:      dir,
			MediaKind: library.KindAny,
		}}
	}
	return nil
}

func photoFileURL(rootID, relPath string) string {
	q := url.Values{}
	if rootID != "" {
		q.Set("root_id", rootID)
	}
	q.Set("path", relPath)
	return "/api/v1/photos/file?" + q.Encode()
}

func photoRootsCacheKey(roots []photos.RootSpec) string {
	var b strings.Builder
	for _, r := range roots {
		b.WriteString(r.ID)
		b.WriteByte('|')
		b.WriteString(r.MediaKind)
		b.WriteByte('|')
		b.WriteString(r.Path)
		b.WriteByte('\n')
	}
	return b.String()
}

func (s *Server) scanPhotoLibrary(ctx context.Context, refresh bool) ([]photos.PhotoItem, []photos.AlbumSummary, bool, []photos.RootSpec, error) {
	roots := s.photoRoots(ctx)
	key := photoRootsCacheKey(roots)

	s.photoCache.mu.Lock()
	if s.photoCache.key == key && !s.photoCache.at.IsZero() {
		age := time.Since(s.photoCache.at)
		if (!refresh && age < photoCacheTTL) || (refresh && age < photoRefreshCooldown) {
			items := s.photoCache.items
			albums := s.photoCache.albums
			truncated := s.photoCache.truncated
			s.photoCache.mu.Unlock()
			return items, albums, truncated, roots, nil
		}
	}
	if call := s.photoCache.inflight[key]; call != nil {
		s.photoCache.mu.Unlock()
		select {
		case <-call.done:
			return call.res.items, call.res.albums, call.res.truncated, roots, call.res.err
		case <-ctx.Done():
			return nil, nil, false, roots, ctx.Err()
		}
	}
	if s.photoCache.inflight == nil {
		s.photoCache.inflight = make(map[string]*photoInFlight)
	}
	call := &photoInFlight{done: make(chan struct{})}
	s.photoCache.inflight[key] = call
	s.photoCache.mu.Unlock()

	scanCtx := context.WithoutCancel(ctx)
	go func() {
		items, albums, truncated, err := photos.ScanRoots(scanCtx, roots, photos.DefaultMaxFiles)
		if err == nil {
			for i := range items {
				items[i].URL = photoFileURL(items[i].RootID, items[i].RelPath)
			}
			for i := range albums {
				if albums[i].Cover != nil {
					albums[i].Cover.URL = photoFileURL(albums[i].Cover.RootID, albums[i].Cover.RelPath)
				}
			}
		}
		call.res = photoScanResult{items: items, albums: albums, truncated: truncated, err: err}

		s.photoCache.mu.Lock()
		if err == nil {
			s.photoCache.key = key
			s.photoCache.items = items
			s.photoCache.albums = albums
			s.photoCache.truncated = truncated
			s.photoCache.at = time.Now()
		}
		delete(s.photoCache.inflight, key)
		close(call.done)
		s.photoCache.mu.Unlock()
	}()

	select {
	case <-call.done:
		return call.res.items, call.res.albums, call.res.truncated, roots, call.res.err
	case <-ctx.Done():
		return nil, nil, false, roots, ctx.Err()
	}
}

func filterPhotoItems(items []photos.PhotoItem, rootID, album, kind, query string) []photos.PhotoItem {
	kindNorm := strings.ToLower(strings.TrimSpace(kind))
	switch kindNorm {
	case "photos":
		kindNorm = "photo"
	case "gifs":
		kindNorm = "gif"
	case "", "all":
		kindNorm = ""
	}
	qLow := strings.ToLower(strings.TrimSpace(query))
	filterAlbum := album != ""
	wantRootAlbum := album == "."

	out := make([]photos.PhotoItem, 0, len(items))
	for _, it := range items {
		if rootID != "" && it.RootID != rootID {
			continue
		}
		if filterAlbum {
			if wantRootAlbum {
				if it.Album != "" {
					continue
				}
			} else if it.Album != album {
				continue
			}
		}
		if kindNorm != "" && it.Kind != kindNorm {
			continue
		}
		if qLow != "" {
			if !strings.Contains(strings.ToLower(it.Name), qLow) &&
				!strings.Contains(strings.ToLower(it.AlbumName), qLow) &&
				!strings.Contains(strings.ToLower(it.RelPath), qLow) {
				continue
			}
		}
		out = append(out, it)
	}
	return out
}

func parsePhotoBool(raw string) bool {
	v := strings.ToLower(strings.TrimSpace(raw))
	return v == "1" || v == "true" || v == "yes"
}

func (s *Server) handlePhotosLibrary(w http.ResponseWriter, r *http.Request) {
	user, ok := requirePhotoAccess(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	refresh := parsePhotoBool(q.Get("refresh"))
	allItems, allAlbums, truncated, roots, err := s.scanPhotoLibrary(r.Context(), refresh)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to scan photo library")
		return
	}

	rootID := strings.TrimSpace(q.Get("root_id"))
	album := q.Get("album")
	kind := strings.TrimSpace(q.Get("kind"))
	searchQ := strings.TrimSpace(q.Get("q"))
	sortBy := strings.ToLower(strings.TrimSpace(q.Get("sort")))
	if sortBy == "" {
		sortBy = "newest"
	}

	var seed int64
	if rawSeed := strings.TrimSpace(q.Get("seed")); rawSeed != "" {
		if parsed, perr := strconv.ParseInt(rawSeed, 10, 64); perr == nil {
			seed = parsed
		}
	}

	limit := 60
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		if parsed, perr := strconv.Atoi(rawLimit); perr == nil && parsed > 0 {
			limit = parsed
		}
	}
	if limit > 500 {
		limit = 500
	}
	offset := 0
	if rawOffset := strings.TrimSpace(q.Get("offset")); rawOffset != "" {
		if parsed, perr := strconv.Atoi(rawOffset); perr == nil && parsed >= 0 {
			offset = parsed
		}
	}

	baseFiltered := filterPhotoItems(allItems, rootID, album, "", searchQ)
	allCount := len(baseFiltered)
	photoCount, gifCount := 0, 0
	for _, it := range baseFiltered {
		if it.Kind == "gif" {
			gifCount++
		} else {
			photoCount++
		}
	}
	filtered := baseFiltered
	if kind != "" {
		filtered = filterPhotoItems(baseFiltered, "", "", kind, "")
	}

	switch sortBy {
	case "oldest":
		sort.Slice(filtered, func(i, j int) bool {
			if filtered[i].ModUnix != filtered[j].ModUnix {
				return filtered[i].ModUnix < filtered[j].ModUnix
			}
			return filtered[i].RelPath < filtered[j].RelPath
		})
	case "name":
		sort.Slice(filtered, func(i, j int) bool {
			li, lj := strings.ToLower(filtered[i].Name), strings.ToLower(filtered[j].Name)
			if li != lj {
				return li < lj
			}
			return filtered[i].RelPath < filtered[j].RelPath
		})
	case "random", "shuffle":
		filtered, seed = photos.ShuffleItems(filtered, seed)
	default:
		sortBy = "newest"
	}

	total := len(filtered)
	page := []photos.PhotoItem{}
	if offset < total {
		end := offset + limit
		if end > total {
			end = total
		}
		page = make([]photos.PhotoItem, end-offset)
		copy(page, filtered[offset:end])
		if isWatchV1PhotoRequest(r) {
			for i := range page {
				page[i].URL = rewritePhotoURLForRequest(r, page[i].URL)
			}
		}
	}

	albums := allAlbums
	if rootID != "" {
		albums = make([]photos.AlbumSummary, 0, len(allAlbums))
		for _, a := range allAlbums {
			if a.RootID == rootID {
				albums = append(albums, a)
			}
		}
	} else if isWatchV1PhotoRequest(r) {
		copied := make([]photos.AlbumSummary, len(allAlbums))
		copy(copied, allAlbums)
		albums = copied
	}
	if isWatchV1PhotoRequest(r) {
		for i := range albums {
			if albums[i].Cover != nil {
				c := *albums[i].Cover
				c.URL = rewritePhotoURLForRequest(r, c.URL)
				albums[i].Cover = &c
			}
		}
	}
	if albums == nil {
		albums = []photos.AlbumSummary{}
	}
	type photoRootSummary struct {
		ID        string `json:"id"`
		Label     string `json:"label"`
		MediaKind string `json:"media_kind"`
	}
	photoRoots := make([]photoRootSummary, 0, len(roots))
	for _, r := range roots {
		photoRoots = append(photoRoots, photoRootSummary{
			ID:        r.ID,
			Label:     r.Label,
			MediaKind: r.MediaKind,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"items":        page,
		"albums":       albums,
		"photo_roots":  photoRoots,
		"total":        total,
		"all_count":    allCount,
		"photo_count":  photoCount,
		"gif_count":    gifCount,
		"truncated":    truncated,
		"limit":        limit,
		"offset":       offset,
		"has_more":     offset+len(page) < total,
		"sort":         sortBy,
		"seed":         seed,
		"can_download": hasOwnerPrivilege(user) || user.CanDownload,
	})
}

func (s *Server) handlePhotosRandom(w http.ResponseWriter, r *http.Request) {
	if _, ok := requirePhotoAccess(w, r); !ok {
		return
	}
	q := r.URL.Query()
	refresh := parsePhotoBool(q.Get("refresh"))
	allItems, _, _, _, err := s.scanPhotoLibrary(r.Context(), refresh)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to scan photo library")
		return
	}

	rootID := strings.TrimSpace(q.Get("root_id"))
	album := q.Get("album")
	kind := strings.TrimSpace(q.Get("kind"))

	var seed int64
	if rawSeed := strings.TrimSpace(q.Get("seed")); rawSeed != "" {
		if parsed, perr := strconv.ParseInt(rawSeed, 10, 64); perr == nil {
			seed = parsed
		}
	}

	count := 24
	rawCount := strings.TrimSpace(q.Get("count"))
	if rawCount == "" {
		rawCount = strings.TrimSpace(q.Get("limit"))
	}
	if rawCount != "" {
		if parsed, perr := strconv.Atoi(rawCount); perr == nil && parsed > 0 {
			count = parsed
		}
	}
	if count > 200 {
		count = 200
	}

	filtered := filterPhotoItems(allItems, rootID, album, kind, "")
	shuffled, usedSeed := photos.ShuffleItems(filtered, seed)
	total := len(shuffled)
	if len(shuffled) > count {
		shuffled = shuffled[:count]
	}
	if isWatchV1PhotoRequest(r) {
		out := make([]photos.PhotoItem, len(shuffled))
		copy(out, shuffled)
		for i := range out {
			out[i].URL = rewritePhotoURLForRequest(r, out[i].URL)
		}
		shuffled = out
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"items": shuffled,
		"total": total,
		"seed":  usedSeed,
	})
}

func sanitizePhotoFilename(name string) string {
	base := filepath.Base(strings.TrimSpace(name))
	var b strings.Builder
	for _, r := range base {
		if unicode.IsControl(r) || r == '"' || r == '\\' || r == '/' {
			continue
		}
		b.WriteRune(r)
	}
	out := strings.TrimSpace(b.String())
	if out == "" || out == "." || out == ".." {
		return "photo"
	}
	return out
}

func (s *Server) handlePhotosFile(w http.ResponseWriter, r *http.Request) {
	user, ok := requirePhotoAccess(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	wantDownload := parsePhotoBool(q.Get("download"))
	if wantDownload && !hasOwnerPrivilege(user) && !user.CanDownload {
		writeError(w, http.StatusForbidden, "Downloads are not enabled for this account.")
		return
	}
	rel := q.Get("path")
	if strings.TrimSpace(rel) == "" {
		writeError(w, http.StatusBadRequest, "path is required")
		return
	}
	ext := strings.ToLower(filepath.Ext(rel))
	if !photos.IsPhotoExt(ext) {
		writeError(w, http.StatusBadRequest, "unsupported photo file type")
		return
	}

	roots := s.photoRoots(r.Context())
	if len(roots) == 0 {
		writeError(w, http.StatusNotFound, "no photo library root configured")
		return
	}
	rootID := strings.TrimSpace(q.Get("root_id"))
	var targetRoot *photos.RootSpec
	if rootID == "" {
		targetRoot = &roots[0]
	} else {
		for i := range roots {
			if roots[i].ID == rootID {
				targetRoot = &roots[i]
				break
			}
		}
	}
	if targetRoot == nil {
		writeError(w, http.StatusNotFound, "photo library root not found")
		return
	}

	if !photos.IsAllowedRelPathInRoot(targetRoot.MediaKind, rel) {
		writeError(w, http.StatusForbidden, "photo path not allowed")
		return
	}

	full, err := player.SafeResolve(targetRoot.Path, rel)
	if err != nil {
		writeError(w, http.StatusForbidden, "photo path not allowed")
		return
	}

	absRoot, err := filepath.Abs(targetRoot.Path)
	if err != nil {
		writeError(w, http.StatusForbidden, "photo path not allowed")
		return
	}
	realRoot := absRoot
	if eval, rerr := filepath.EvalSymlinks(absRoot); rerr == nil {
		realRoot = eval
	}
	realFull, err := filepath.EvalSymlinks(full)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeError(w, http.StatusNotFound, "photo file not found")
			return
		}
		writeError(w, http.StatusForbidden, "photo path not allowed")
		return
	}
	if !player.IsContained(realRoot, realFull) {
		writeError(w, http.StatusForbidden, "photo path not allowed")
		return
	}
	realRel, err := filepath.Rel(realRoot, realFull)
	if err != nil || !photos.IsAllowedRelPathInRoot(targetRoot.MediaKind, filepath.ToSlash(realRel)) {
		writeError(w, http.StatusForbidden, "photo path not allowed")
		return
	}

	f, err := os.Open(realFull)
	if err != nil {
		writeError(w, http.StatusNotFound, "photo file not found")
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		writeError(w, http.StatusNotFound, "photo file not found")
		return
	}

	var hdr [512]byte
	n, err := io.ReadFull(f, hdr[:])
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		writeError(w, http.StatusInternalServerError, "failed to read photo file")
		return
	}
	if !photos.SniffSafeImage(hdr[:n], ext) {
		writeError(w, http.StatusUnsupportedMediaType, "file content does not match a supported image format")
		return
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read photo file")
		return
	}

	w.Header().Set("Content-Type", photos.PhotoContentType(ext))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src 'self'")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.Header().Set("ETag", fmt.Sprintf("\"%x-%x\"", info.ModTime().UnixNano(), info.Size()))
	if wantDownload {
		safeName := sanitizePhotoFilename(info.Name())
		disp := mime.FormatMediaType("attachment", map[string]string{"filename": safeName})
		if disp == "" {
			disp = `attachment; filename="photo"`
		}
		w.Header().Set("Content-Disposition", disp)
	}
	http.ServeContent(w, r, info.Name(), info.ModTime(), f)
}
