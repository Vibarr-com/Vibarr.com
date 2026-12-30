package cleanup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/library"
	"github.com/vibarr/vibarr/internal/player"
)

// reasonTitleDeleted marks recycle bin entries whose title was removed together with its files.
// Restoring one puts the file back even when the title no longer exists.
const reasonTitleDeleted = "title_deleted"

// rollbackStepTimeout bounds each database step while moved files are put back.
var rollbackStepTimeout = 10 * time.Second

// folderHasEntries reports whether a library folder can be listed and is not empty.
var folderHasEntries = func(dir string) bool {
	f, err := os.Open(dir)
	if err != nil {
		return false
	}
	defer f.Close()
	names, err := f.Readdirnames(1)
	return err == nil && len(names) > 0
}

// ErrTitleFilesRefused means at least one of the title's files could not be moved safely, so none were.
var ErrTitleFilesRefused = errors.New("some of this title's files cannot be moved to the recycle bin safely")

// TitleFilesResult reports what TrashTitleFiles did.
type TitleFilesResult struct {
	Moved   int   `json:"moved"`
	Missing int   `json:"missing"`
	Bytes   int64 `json:"bytes"`
	// Shared counts files left in place because another title still records them.
	Shared  int            `json:"shared,omitempty"`
	Refused []RefusedEntry `json:"refused,omitempty"`
}

// RefusedEntry is one file that blocked the move.
type RefusedEntry struct {
	RelPath string `json:"rel_path"`
	Reason  string `json:"reason"`
}

type titleFile struct {
	it      RunItem
	coItems []RunItem
	dir     string
	target  string
	fi      os.FileInfo
	size    int64
}

type movedEntry struct {
	trashID int64
	size    int64
	rootKey string
	fi      os.FileInfo
	coItems []RunItem
}

// TrashTitleFiles moves every video file of a title into the recycle bin of the library folder it lives
// in. All files are checked first: if any one resolves outside its library folder, through a symlink,
// into the recycle bin, or sits on a folder that is offline, nothing is moved and ErrTitleFilesRefused
// is returned. Files that are already gone are counted as missing; files another title still records
// stay where they are and are counted as shared. A title of another media type is
// reported as sql.ErrNoRows.
func (s *Service) TrashTitleFiles(ctx context.Context, titleID int64, mediaType string) (TitleFilesResult, error) {
	var res TitleFilesResult
	if !s.mu.TryLock() {
		return res, ErrAlreadyRunning
	}
	defer s.mu.Unlock()

	var titleName string
	if err := s.dbm.ReadMain().QueryRowContext(ctx, "SELECT title FROM titles WHERE id = ? AND media_type = ?", titleID, mediaType).Scan(&titleName); err != nil {
		return res, err
	}
	items, err := s.titleFileItems(ctx, titleID, titleName)
	if err != nil {
		return res, err
	}
	if len(items) == 0 {
		return res, nil
	}
	mediaDir, err := s.mainFolder(ctx)
	if err != nil {
		return res, fmt.Errorf("%w: %v", ErrTitleFilesRefused, err)
	}

	others, err := s.pathRefCountsExcept(ctx, titleID)
	if err != nil {
		return res, fmt.Errorf("%w: %v", ErrTitleFilesRefused, err)
	}
	twins := caseTwinIndex(others)

	var plan []titleFile
	seen := map[string]bool{}
	planIdx := map[string]int{}
	folderOnline := map[string]bool{}
	for _, it := range items {
		refuse := func(reason string) {
			res.Refused = append(res.Refused, RefusedEntry{RelPath: it.RelPath, Reason: reason})
		}
		dir, root, ferr := s.itemFolder(ctx, it, mediaDir)
		if ferr != nil {
			refuse("library folder unknown")
			continue
		}
		it.rootKey = string(root)
		key := fileKey(it.rootKey, it.RelPath)
		if seen[key] {
			if idx, ok := planIdx[key]; ok {
				plan[idx].coItems = append(plan[idx].coItems, it)
			}
			continue
		}
		seen[key] = true
		if player.IsTrashPath(it.RelPath) {
			refuse("file is already in the recycle bin")
			continue
		}
		online, checked := folderOnline[dir]
		if !checked {
			online = folderHasEntries(dir)
			folderOnline[dir] = online
		}
		if !online {
			refuse("library folder appears empty or unmounted")
			continue
		}
		target, fi, missing, why := ResolveForDelete(dir, it.RelPath)
		if why != "" {
			refuse(why)
			continue
		}
		if missing {
			// The folder may have gone offline since it was first checked.
			if !folderHasEntries(dir) {
				folderOnline[dir] = false
				refuse("library folder appears empty or unmounted")
				continue
			}
			res.Missing++
			continue
		}
		if others[key] > 0 || keptUnderAnotherCase(dir, fi, key, twins[strings.ToLower(key)], others, nil) {
			res.Shared++
			continue
		}
		planIdx[key] = len(plan)
		plan = append(plan, titleFile{it: it, dir: dir, target: target, fi: fi, size: fi.Size()})
	}
	if len(res.Refused) > 0 {
		return res, ErrTitleFilesRefused
	}

	var moved []movedEntry
	movedIdx := map[string]int{}
	for _, f := range plan {
		// A disk that ignores case holds one file for two spellings, so it may have left already.
		foldKey := strings.ToLower(fileKey(f.it.rootKey, f.it.RelPath))
		if idx, ok := movedIdx[foldKey]; ok && os.SameFile(moved[idx].fi, f.fi) {
			if _, serr := os.Lstat(f.target); errors.Is(serr, os.ErrNotExist) {
				twins := append([]RunItem{f.it}, f.coItems...)
				moved[idx].coItems = append(moved[idx].coItems, twins...)
				s.markItemsPruned(ctx, twins)
				continue
			}
		}
		trashID, err := s.moveToTrashFor(ctx, f.dir, library.RootID(f.it.rootKey), f.target, f.fi, f.it, 0, f.size, reasonTitleDeleted)
		if err != nil {
			// Roll back files already moved in this batch so a kept title never loses its files to recycle-bin purge.
			s.rollBackMoved(ctx, titleID, moved, &res)
			return res, fmt.Errorf("move %s to the recycle bin: %w", f.it.RelPath, err)
		}
		moved = append(moved, movedEntry{trashID: trashID, size: f.size, rootKey: f.it.rootKey, fi: f.fi, coItems: f.coItems})
		movedIdx[foldKey] = len(moved) - 1
		res.Moved++
		res.Bytes += f.size
		s.markItemsPruned(ctx, append([]RunItem{f.it}, f.coItems...))
	}
	return res, nil
}

func (s *Service) markItemsPruned(ctx context.Context, items []RunItem) {
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	for _, it := range items {
		_ = s.markPruned(wctx, it.Kind, it.ItemID, it.RelPath)
	}
}

// rollBackMoved puts moved files back, newest first. Every step gets its own time budget so a slow disk
// cannot use up the time of the later ones. Files that cannot go back stay in the recycle bin, exempt from
// the automatic purge of removed titles.
func (s *Service) rollBackMoved(ctx context.Context, titleID int64, moved []movedEntry, res *TitleFilesResult) {
	step := func(fn func(ctx context.Context) error) error {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackStepTimeout)
		defer cancel()
		return fn(sctx)
	}
	stuck := false
	for i := len(moved) - 1; i >= 0; i-- {
		m := moved[i]
		if err := step(func(ctx context.Context) error {
			_, err := s.restoreTrashItemLocked(ctx, m.trashID)
			return err
		}); err != nil {
			stuck = true
			continue
		}
		res.Moved--
		res.Bytes -= m.size
		if len(m.coItems) > 0 {
			_ = step(func(ctx context.Context) error { return s.restoreCoItems(ctx, m) })
		}
	}
	if stuck {
		s.KeepTrashedTitleFiles(ctx, titleID)
	}
}

// restoreCoItems points the other rows that record a restored file back at it.
func (s *Service) restoreCoItems(ctx context.Context, m movedEntry) error {
	now := s.now().UTC().Format(time.RFC3339Nano)
	return s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		for _, co := range m.coItems {
			table := "episodes"
			if co.Kind == "slot" {
				table = "slots"
			}
			if _, err := tx.ExecContext(ctx,
				"UPDATE "+table+" SET status = 'available', file_path = ?, file_size_bytes = ?, root_id = NULLIF(?, ''), updated_at = ? WHERE id = ? AND status = 'pruned' AND file_path = ''",
				co.RelPath, m.size, m.rootKey, now, co.ItemID,
			); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Service) titleFileItems(ctx context.Context, titleID int64, titleName string) ([]RunItem, error) {
	var out []RunItem
	for _, q := range []struct{ kind, sql string }{
		{"slot", "SELECT id, file_path FROM slots WHERE title_id = ? AND file_path != '' ORDER BY id"},
		{"episode", "SELECT id, file_path FROM episodes WHERE title_id = ? AND file_path != '' ORDER BY id"},
	} {
		rows, err := s.dbm.ReadMain().QueryContext(ctx, q.sql, titleID)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			var rel string
			if err := rows.Scan(&id, &rel); err != nil {
				_ = rows.Close()
				return nil, err
			}
			if strings.TrimSpace(rel) == "" {
				continue
			}
			out = append(out, RunItem{Kind: q.kind, ItemID: id, TitleID: titleID, TitleName: titleName, RelPath: rel})
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}
