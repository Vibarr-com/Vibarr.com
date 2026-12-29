package api

import (
	"context"
	"strings"
)

// maxKidPicks bounds how many titles an owner may pick for one child.
const maxKidPicks = 2000

// kidPicksFull reports whether the child already holds maxKidPicks picks and this title is not one of them.
func (s *Server) kidPicksFull(ctx context.Context, kidID int64, mediaType string, tmdbID int64) (bool, error) {
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	if mt != "tv" {
		mt = "movie"
	}
	var total, same int
	err := s.db.ReadMain().QueryRowContext(ctx,
		"SELECT COUNT(*), COALESCE(SUM(CASE WHEN media_type = ? AND tmdb_id = ? THEN 1 ELSE 0 END), 0) FROM kids_allowlist WHERE kid_user_id = ?",
		mt, tmdbID, kidID,
	).Scan(&total, &same)
	if err != nil {
		return false, err
	}
	return total >= maxKidPicks && same == 0, nil
}
