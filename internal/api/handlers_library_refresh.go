package api

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/bridge"
	"github.com/vibarr/vibarr/internal/scanner"
)

const (
	libraryAutoScanBootDelay = 2 * time.Minute
	libraryAutoScanInterval  = 15 * time.Minute
)

func (s *Server) collectLibraryRefreshRoots(ctx context.Context) ([]scanner.RefreshRoot, error) {
	var roots []scanner.RefreshRoot
	seen := map[string]bool{}
	mainID := ""
	if s.library != nil {
		list, err := s.library.ListRoots(ctx)
		if err != nil {
			// Never fall back to an unscoped root on a transient DB error, or the missing-file
			// sweep would check files from other roots against only the main folder.
			return nil, err
		}
		for _, r := range list {
			if r.IsMain {
				mainID = string(r.ID)
			}
		}
		for _, r := range list {
			p := strings.TrimSpace(r.Path)
			if p == "" || seen[p] {
				continue
			}
			seen[p] = true
			roots = append(roots, scanner.RefreshRoot{
				ID:     string(r.ID),
				MainID: mainID,
				Path:   p,
			})
		}
	}
	if mediaDir := strings.TrimSpace(s.configuredMediaDirCtx(ctx)); mediaDir != "" && !seen[mediaDir] {
		roots = append(roots, scanner.RefreshRoot{
			ID:     mainID,
			MainID: mainID,
			Path:   mediaDir,
		})
	}
	return roots, nil
}

// bridgeLibraryRoots lists Vibarr's library folders for imports from other apps.
func (s *Server) bridgeLibraryRoots(ctx context.Context) ([]bridge.LibraryRoot, error) {
	roots, err := s.collectLibraryRefreshRoots(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]bridge.LibraryRoot, 0, len(roots))
	for _, r := range roots {
		out = append(out, bridge.LibraryRoot{ID: r.ID, MainID: r.MainID, Path: r.Path})
	}
	return out, nil
}

// RunLibraryRefresh scans all configured library folders on disk to update collected movies,
// TV episodes, and open approved requests. Single-flight guarded so concurrent calls never pile up I/O.
func (s *Server) RunLibraryRefresh(ctx context.Context) (scanner.RefreshResult, bool, error) {
	if !s.libScanBusy.CompareAndSwap(false, true) {
		s.libScanMu.Lock()
		last := s.libScanLast
		s.libScanMu.Unlock()
		return last, true, nil
	}
	defer s.libScanBusy.Store(false)

	roots, err := s.collectLibraryRefreshRoots(ctx)
	if err != nil {
		return scanner.RefreshResult{}, false, err
	}
	res, err := scanner.RefreshTrackedLibrary(ctx, s.db, roots)
	if err != nil {
		return res, false, err
	}
	s.libScanMu.Lock()
	s.libScanLast = res
	s.libScanLastAt = time.Now().UTC()
	s.libScanMu.Unlock()

	if res.Matched > 0 || res.Updated > 0 || res.ClearedMissing > 0 || res.RequestsFulfilled > 0 {
		s.invalidateWatchIndex()
		s.invalidateUnifiedQueueCache()
		if s.events != nil {
			_, _ = s.events.Publish(ctx, "library.refreshed", map[string]any{
				"scanned_roots":      res.ScannedRoots,
				"matched":            res.Matched,
				"updated":            res.Updated,
				"cleared_missing":    res.ClearedMissing,
				"requests_fulfilled": res.RequestsFulfilled,
			}, "scanner", "refresh")
		}
	}
	return res, false, nil
}

// RunPeriodicLibraryRefresh runs a gentle 15-minute background library scan until ctx is cancelled,
// so maintenance quiescing (backup restore) and graceful shutdown wait for any active scan to finish.
func (s *Server) RunPeriodicLibraryRefresh(ctx context.Context) {
	boot := time.NewTimer(libraryAutoScanBootDelay)
	defer boot.Stop()
	select {
	case <-ctx.Done():
		return
	case <-boot.C:
	}

	runOnce := func() {
		scanCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		res, skipped, err := s.RunLibraryRefresh(scanCtx)
		if err != nil {
			slog.Warn("periodic library refresh failed", "error", err)
		} else if !skipped && (res.Matched > 0 || res.ClearedMissing > 0 || res.RequestsFulfilled > 0) {
			slog.Info("periodic library refresh updated collection",
				"matched", res.Matched,
				"cleared_missing", res.ClearedMissing,
				"requests_fulfilled", res.RequestsFulfilled,
			)
		}
	}

	runOnce()
	ticker := time.NewTicker(libraryAutoScanInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			runOnce()
		}
	}
}

func (s *Server) handleLibraryRefresh(w http.ResponseWriter, r *http.Request) {
	res, alreadyRunning, err := s.RunLibraryRefresh(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"running":            alreadyRunning,
		"scanned_roots":      res.ScannedRoots,
		"matched":            res.Matched,
		"updated":            res.Updated,
		"cleared_missing":    res.ClearedMissing,
		"requests_fulfilled": res.RequestsFulfilled,
		"warnings":           res.Warnings,
	})
}

func (s *Server) handleLibraryRefreshStatus(w http.ResponseWriter, r *http.Request) {
	s.libScanMu.Lock()
	last := s.libScanLast
	lastAt := s.libScanLastAt
	s.libScanMu.Unlock()
	lastAtStr := ""
	if !lastAt.IsZero() {
		lastAtStr = lastAt.Format(time.RFC3339)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"running":       s.libScanBusy.Load(),
		"last_scan_at":  lastAtStr,
		"interval_mins": int(libraryAutoScanInterval / time.Minute),
		"last_result":   last,
	})
}
