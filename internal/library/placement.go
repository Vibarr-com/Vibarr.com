package library

import (
	"context"
	"database/sql"
	"errors"
	"path"
	"strings"
)

// TitleLocation returns the folder assignment of a title, if it has one.
func (s *Service) TitleLocation(ctx context.Context, titleID int64) (TitleLocation, bool, error) {
	var loc TitleLocation
	err := s.dbm.Main.QueryRowContext(ctx,
		"SELECT title_id, root_id, folder_rel, source, revision FROM title_locations WHERE title_id = ?", titleID,
	).Scan(&loc.TitleID, &loc.RootID, &loc.FolderRel, &loc.Source, &loc.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return TitleLocation{}, false, nil
	}
	if err != nil {
		return TitleLocation{}, false, err
	}
	return loc, true, nil
}

// fileRootsTx lists the distinct folders a title's existing files are recorded in (empty for the main folder).
func fileRootsTx(ctx context.Context, tx *sql.Tx, titleID int64) (map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT DISTINCT COALESCE(root_id, '') FROM slots WHERE title_id = ?1 AND file_path <> ''
		UNION SELECT DISTINCT COALESCE(root_id, '') FROM episodes WHERE title_id = ?1 AND file_path <> ''
		UNION SELECT DISTINCT COALESCE(root_id, '') FROM channel_items WHERE title_id = ?1 AND file_path <> ''`, titleID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// PlaceTitle returns the folder new files of titleID go into, assigning one the first time:
// a title whose files already live in one folder stays there; a new title goes to the default
// folder for its kind. Changing a default never moves a title that already has a folder.
func (s *Service) PlaceTitle(ctx context.Context, titleID int64) (RootFolder, error) {
	if titleID <= 0 {
		return s.MainRoot(ctx)
	}
	if loc, ok, err := s.TitleLocation(ctx, titleID); err != nil {
		return RootFolder{}, err
	} else if ok {
		return s.Root(ctx, loc.RootID)
	}
	main, err := s.MainRoot(ctx)
	if err != nil {
		return RootFolder{}, err
	}
	var chosen RootID
	err = s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		var existing string
		if err := tx.QueryRowContext(ctx, "SELECT root_id FROM title_locations WHERE title_id = ?", titleID).Scan(&existing); err == nil {
			chosen = RootID(existing)
			return nil
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var mediaType string
		if err := tx.QueryRowContext(ctx, "SELECT media_type FROM titles WHERE id = ?", titleID).Scan(&mediaType); err != nil {
			return err
		}
		roots, err := fileRootsTx(ctx, tx, titleID)
		if err != nil {
			return err
		}
		source := SourceDefault
		switch {
		case len(roots) > 1:
			return ErrLocationConflict
		case len(roots) == 1:
			source = SourceExisting
			for id := range roots {
				chosen = RootID(id)
			}
			if chosen == "" {
				chosen = main.ID
			}
		default:
			chosen = main.ID
			col := ""
			switch titleKind(mediaType) {
			case KindMovie:
				col = "default_movie_root_id"
			case KindTV:
				col = "default_tv_root_id"
			}
			if col != "" {
				var def string
				if err := tx.QueryRowContext(ctx, "SELECT "+col+" FROM library_root_config WHERE singleton = 1").Scan(&def); err == nil && def != "" {
					chosen = RootID(def)
				}
			}
		}
		now := s.now()
		_, err = tx.ExecContext(ctx,
			"INSERT INTO title_locations (title_id, root_id, folder_rel, source, created_at, updated_at) VALUES (?, ?, '', ?, ?, ?)",
			titleID, string(chosen), source, now, now)
		return err
	})
	if err != nil {
		return RootFolder{}, err
	}
	return s.Root(ctx, chosen)
}

// AssignTitle pins titleID to a folder without moving any file. It is refused when the title
// already has files in a different folder, or the folder does not take this kind of media.
func (s *Service) AssignTitle(ctx context.Context, titleID int64, id RootID, source string) (TitleLocation, error) {
	r, err := s.Root(ctx, id)
	if err != nil {
		return TitleLocation{}, err
	}
	main, err := s.MainRoot(ctx)
	if err != nil {
		return TitleLocation{}, err
	}
	switch source {
	case SourceOwner, SourceScanner, SourceDefault, SourceExisting:
	default:
		source = SourceOwner
	}
	err = s.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		var mediaType string
		if err := tx.QueryRowContext(ctx, "SELECT media_type FROM titles WHERE id = ?", titleID).Scan(&mediaType); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrTitleNotFound
			}
			return err
		}
		if !r.Accepts(mediaType) {
			return ErrKindMismatch
		}
		var cur string
		curErr := tx.QueryRowContext(ctx, "SELECT root_id FROM title_locations WHERE title_id = ?", titleID).Scan(&cur)
		if curErr != nil && !errors.Is(curErr, sql.ErrNoRows) {
			return curErr
		}
		if cur == string(id) {
			return nil
		}
		roots, err := fileRootsTx(ctx, tx, titleID)
		if err != nil {
			return err
		}
		for fr := range roots {
			eff := fr
			if eff == "" {
				eff = cur
				if eff == "" {
					eff = string(main.ID)
				}
			}
			if eff != string(id) {
				return ErrLocationConflict
			}
		}
		now := s.now()
		_, err = tx.ExecContext(ctx, `
			INSERT INTO title_locations (title_id, root_id, folder_rel, source, created_at, updated_at) VALUES (?, ?, '', ?, ?, ?)
			ON CONFLICT(title_id) DO UPDATE SET root_id = excluded.root_id, source = excluded.source,
			  revision = title_locations.revision + 1, updated_at = excluded.updated_at`,
			titleID, string(id), source, now, now)
		return err
	})
	if err != nil {
		return TitleLocation{}, err
	}
	loc, _, err := s.TitleLocation(ctx, titleID)
	return loc, err
}

// TitleFolders derives the title folder (and, for an episode inside a season folder, the season
// folder) from a library-relative file path.
func TitleFolders(relFile string, isEpisode bool) (titleDir, seasonDir string) {
	clean, err := CleanRelPath(relFile)
	if err != nil {
		return "", ""
	}
	dir := path.Dir(clean)
	titleDir = dir
	if isEpisode {
		if base := strings.ToLower(path.Base(dir)); strings.HasPrefix(base, "season") || strings.HasPrefix(base, "specials") {
			seasonDir = dir
			titleDir = path.Dir(dir)
		}
	}
	if titleDir == "." {
		titleDir = ""
	}
	return titleDir, seasonDir
}
