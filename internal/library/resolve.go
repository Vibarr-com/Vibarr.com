package library

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// RootOrMain returns folder id, or the main folder when id is empty.
func (s *Service) RootOrMain(ctx context.Context, id RootID) (RootFolder, error) {
	if id == "" {
		return s.MainRoot(ctx)
	}
	return s.Root(ctx, id)
}

// ItemRoot returns the folder holding the file of a library row: kind is "movie" (a slot),
// "episode" or "channel" (a creator video).
func (s *Service) ItemRoot(ctx context.Context, kind string, itemID int64) (RootFolder, error) {
	table, alias := "", ""
	switch kind {
	case "movie", "slot":
		table, alias = "slots", "sl"
	case "episode":
		table, alias = "episodes", "ep"
	case "channel":
		table, alias = "channel_items", "ci"
	default:
		return RootFolder{}, ErrRootNotFound
	}
	var id string
	err := s.dbm.Main.QueryRowContext(ctx, "SELECT "+effectiveRootExpr(alias)+" FROM "+table+" "+alias+" WHERE "+alias+".id = ?", itemID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return RootFolder{}, ErrRootNotFound
	}
	if err != nil {
		return RootFolder{}, err
	}
	return s.RootOrMain(ctx, RootID(id))
}

// CatalogRoots lists the folders whose library rows record a file at rel.
func (s *Service) CatalogRoots(ctx context.Context, rel string) ([]RootID, error) {
	clean, err := CleanRelPath(rel)
	if err != nil {
		return nil, err
	}
	main, err := s.MainRoot(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.dbm.Main.QueryContext(ctx, `
		SELECT `+effectiveRootExpr("sl")+` FROM slots sl WHERE sl.file_path = ?1
		UNION SELECT `+effectiveRootExpr("ep")+` FROM episodes ep WHERE ep.file_path = ?1
		UNION SELECT `+effectiveRootExpr("ci")+` FROM channel_items ci WHERE ci.file_path = ?1`, clean)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := map[RootID]bool{}
	out := []RootID{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		rid := RootID(id)
		if rid == "" {
			rid = main.ID
		}
		if !seen[rid] {
			seen[rid] = true
			out = append(out, rid)
		}
	}
	return out, rows.Err()
}

// PickRoot chooses the folder for a file request. An explicit folder wins; otherwise the library
// catalog decides, and a path recorded in several folders must be qualified. Paths the catalog
// does not know resolve in the main folder, as before multiple folders existed.
func (s *Service) PickRoot(ctx context.Context, requested string, rel string) (RootFolder, error) {
	requested = strings.TrimSpace(requested)
	if requested != "" {
		if !ValidRootID(requested) {
			return RootFolder{}, ErrRootNotFound
		}
		return s.Root(ctx, RootID(requested))
	}
	ids, err := s.CatalogRoots(ctx, rel)
	if err != nil {
		return RootFolder{}, err
	}
	switch len(ids) {
	case 0:
		return s.MainRoot(ctx)
	case 1:
		return s.Root(ctx, ids[0])
	default:
		return RootFolder{}, ErrRootRequired
	}
}

// EffectiveRootSQL is an SQL expression for the folder ID a file row lives in, where alias names
// a slots, episodes or channel_items row; an empty string means the main folder.
func EffectiveRootSQL(alias string) string { return effectiveRootExpr(alias) }

// OnMainRootSQL is a WHERE condition that holds when the file row aliased alias lives in the
// main folder (or no folders are registered yet).
func OnMainRootSQL(alias string) string {
	return effectiveRootExpr(alias) + " IN ('', COALESCE((SELECT id FROM library_roots WHERE is_main = 1), ''))"
}
