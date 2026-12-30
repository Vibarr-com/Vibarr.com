package api

import (
	"context"
	"fmt"
	"strings"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/metadata"
)

type libraryTitleStatus struct {
	TitleID  int64
	Playable bool
}

// decorateHitsWithLibraryStatus populates TitleID and Playable in place for all authenticated
// users (owners, members, and kids — respecting kid allowlist visibility) and sets RequestStatus
// to "in_library" for non-owners when a title is tracked.
func (s *Server) decorateHitsWithLibraryStatus(ctx context.Context, user *auth.User, hits []metadata.MovieSearchHit) {
	if len(hits) == 0 || s == nil || s.db == nil || s.db.Main == nil || user == nil {
		return
	}
	allowed := s.visibleTitleIDs(ctx, user)
	if allowed != nil && len(allowed) == 0 {
		return
	}

	seenIDs := make(map[int64]bool, len(hits))
	tmdbIDs := make([]int64, 0, len(hits))
	for _, h := range hits {
		if h.TMDBID > 0 && !seenIDs[h.TMDBID] {
			seenIDs[h.TMDBID] = true
			tmdbIDs = append(tmdbIDs, h.TMDBID)
		}
	}
	if len(tmdbIDs) == 0 {
		return
	}

	statusByKey := make(map[string]libraryTitleStatus, len(tmdbIDs))
	const chunkSize = 400
	for start := 0; start < len(tmdbIDs); start += chunkSize {
		end := start + chunkSize
		if end > len(tmdbIDs) {
			end = len(tmdbIDs)
		}
		chunk := tmdbIDs[start:end]
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		query := "SELECT t.id, lower(trim(t.media_type)), t.tmdb_id, " +
			"CASE WHEN lower(trim(t.media_type)) = 'tv' THEN " +
			"EXISTS(SELECT 1 FROM episodes e WHERE e.title_id = t.id AND e.status = 'available') " +
			"ELSE " +
			"EXISTS(SELECT 1 FROM slots sl WHERE sl.title_id = t.id AND sl.status = 'available') " +
			"END AS playable " +
			"FROM titles t WHERE t.tmdb_id IN (" + placeholders + ")"
		rows, err := s.db.ReadMain().QueryContext(ctx, query, args...)
		if err != nil {
			return
		}
		for rows.Next() {
			var tid, tmdbID int64
			var mt string
			var playableInt int
			if err := rows.Scan(&tid, &mt, &tmdbID, &playableInt); err != nil {
				continue
			}
			if allowed != nil && !allowed[tid] {
				continue
			}
			key := fmt.Sprintf("%s:%d", mt, tmdbID)
			statusByKey[key] = libraryTitleStatus{
				TitleID:  tid,
				Playable: playableInt != 0,
			}
		}
		rowErr := rows.Err()
		_ = rows.Close()
		if rowErr != nil {
			return
		}
	}

	isOwner := hasOwnerPrivilege(user)
	for i := range hits {
		mt := strings.ToLower(strings.TrimSpace(hits[i].MediaType))
		key := fmt.Sprintf("%s:%d", mt, hits[i].TMDBID)
		st, ok := statusByKey[key]
		if !ok {
			continue
		}
		hits[i].TitleID = st.TitleID
		hits[i].Playable = st.Playable
		if !isOwner {
			hits[i].RequestStatus = "in_library"
		}
	}
}

func (s *Server) ownedTMDBKeysForUser(ctx context.Context, user *auth.User) map[string]bool {
	if s == nil || s.db == nil || s.db.Main == nil || user == nil {
		return map[string]bool{}
	}
	allowed := s.visibleTitleIDs(ctx, user)
	if allowed != nil && len(allowed) == 0 {
		return map[string]bool{}
	}
	if allowed == nil {
		return s.ownedTMDBKeys(ctx)
	}
	out := make(map[string]bool, len(allowed))
	rows, err := s.db.ReadMain().QueryContext(ctx, "SELECT id, lower(trim(media_type)), tmdb_id FROM titles WHERE tmdb_id IS NOT NULL AND tmdb_id > 0")
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id, tid int64
		var mt string
		if rows.Scan(&id, &mt, &tid) == nil && allowed[id] {
			out[fmt.Sprintf("%s:%d", mt, tid)] = true
		}
	}
	return out
}
