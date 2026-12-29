package blacklist

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/vibarr/vibarr/internal/db"
)

type Entry struct {
	ID        int64  `json:"id"`
	Scope     string `json:"scope"` // "global" | "personal"
	Username  string `json:"username"`
	TMDBID    int64  `json:"tmdb_id"`
	MediaType string `json:"media_type"` // "movie" | "tv"
	Title     string `json:"title"`
	Year      int    `json:"year"`
	PosterURL string `json:"poster_url"`
	Reason    string `json:"reason"`
	CreatedAt string `json:"created_at"`
}

// MaxPersonalEntries caps one account's personal list so it cannot grow the database without limit.
const MaxPersonalEntries = 2000

const (
	maxTitleBytes  = 500
	maxReasonBytes = 1000
	maxPosterBytes = 2048
)

type AddInput struct {
	Scope     string `json:"scope"`
	Username  string `json:"username"`
	TMDBID    int64  `json:"tmdb_id"`
	MediaType string `json:"media_type"`
	Title     string `json:"title"`
	Year      int    `json:"year"`
	PosterURL string `json:"poster_url"`
	Reason    string `json:"reason"`
}

type Service struct {
	db *db.Manager
}

func NewService(dbm *db.Manager) *Service {
	return &Service{db: dbm}
}

func (s *Service) List(ctx context.Context, scope, username string) ([]Entry, error) {
	scope = strings.ToLower(strings.TrimSpace(scope))
	var rows *sql.Rows
	var err error
	if scope == "personal" {
		rows, err = s.db.Main.QueryContext(ctx,
			"SELECT id, scope, username, tmdb_id, media_type, title, year, poster_url, reason, created_at "+
				"FROM media_blacklist WHERE scope = 'personal' AND username = ? ORDER BY id DESC", username)
	} else if scope == "global" {
		rows, err = s.db.Main.QueryContext(ctx,
			"SELECT id, scope, username, tmdb_id, media_type, title, year, poster_url, reason, created_at "+
				"FROM media_blacklist WHERE scope = 'global' ORDER BY id DESC")
	} else {
		rows, err = s.db.Main.QueryContext(ctx,
			"SELECT id, scope, username, tmdb_id, media_type, title, year, poster_url, reason, created_at "+
				"FROM media_blacklist WHERE scope = 'global' OR (scope = 'personal' AND username = ?) ORDER BY id DESC", username)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Entry{}
	for rows.Next() {
		var e Entry
		if err := rows.Scan(&e.ID, &e.Scope, &e.Username, &e.TMDBID, &e.MediaType, &e.Title, &e.Year, &e.PosterURL, &e.Reason, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Service) Add(ctx context.Context, in AddInput) (Entry, error) {
	scope := strings.ToLower(strings.TrimSpace(in.Scope))
	if scope != "personal" {
		scope = "global"
	}
	user := strings.TrimSpace(in.Username)
	if scope == "global" {
		user = ""
	}
	mtype := strings.ToLower(strings.TrimSpace(in.MediaType))
	switch mtype {
	case "tv", "series", "show", "anime":
		mtype = "tv"
	default:
		mtype = "movie"
	}
	title := strings.TrimSpace(in.Title)
	if title == "" || in.TMDBID <= 0 {
		return Entry{}, errors.New("tmdb_id and title are required")
	}
	posterURL := db.SafePosterURL(in.PosterURL)
	reason := strings.TrimSpace(in.Reason)
	if len(title) > maxTitleBytes || len(reason) > maxReasonBytes || len(posterURL) > maxPosterBytes {
		return Entry{}, errors.New("title, reason or poster address is too long")
	}
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z")
	var id int64
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if scope == "personal" {
			var exists, total int
			if err := tx.QueryRowContext(ctx,
				"SELECT EXISTS(SELECT 1 FROM media_blacklist WHERE scope = 'personal' AND username = ? AND tmdb_id = ? AND media_type = ?), "+
					"(SELECT COUNT(*) FROM media_blacklist WHERE scope = 'personal' AND username = ?)",
				user, in.TMDBID, mtype, user).Scan(&exists, &total); err != nil {
				return err
			}
			if exists == 0 && total >= MaxPersonalEntries {
				return fmt.Errorf("your hidden list is full (%d titles); remove some before adding more", MaxPersonalEntries)
			}
		}
		return tx.QueryRowContext(ctx,
			"INSERT INTO media_blacklist (scope, username, tmdb_id, media_type, title, year, poster_url, reason, created_at) "+
				"VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) "+
				"ON CONFLICT(scope, username, tmdb_id, media_type) DO UPDATE SET "+
				"title = excluded.title, reason = excluded.reason, "+
				"poster_url = CASE WHEN excluded.poster_url != '' THEN excluded.poster_url ELSE media_blacklist.poster_url END "+
				"RETURNING id",
			scope, user, in.TMDBID, mtype, title, in.Year, posterURL, reason, now,
		).Scan(&id)
	})
	if err != nil {
		return Entry{}, err
	}
	return Entry{
		ID: id, Scope: scope, Username: user, TMDBID: in.TMDBID, MediaType: mtype,
		Title: title, Year: in.Year, PosterURL: posterURL, Reason: reason, CreatedAt: now,
	}, nil
}

func (s *Service) Delete(ctx context.Context, id int64) error {
	return s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM media_blacklist WHERE id = ?", id)
		return err
	})
}

// DeleteForUser removes a blacklist entry; non-owners may only remove their own personal entries.
func (s *Service) DeleteForUser(ctx context.Context, id int64, isOwner bool, username string) error {
	return s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var res sql.Result
		var err error
		if isOwner {
			res, err = tx.ExecContext(ctx, "DELETE FROM media_blacklist WHERE id = ?", id)
		} else {
			res, err = tx.ExecContext(ctx, "DELETE FROM media_blacklist WHERE id = ? AND scope = 'personal' AND username = ?", id, username)
		}
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return sql.ErrNoRows
		}
		return nil
	})
}

// HiddenKeys returns a lookup map of "movie:123" / "tv:456" hidden for the given user (global + personal).
func (s *Service) HiddenKeys(ctx context.Context, username string) map[string]bool {
	items, err := s.List(ctx, "", username)
	keys := make(map[string]bool, len(items))
	if err != nil {
		return keys
	}
	for _, it := range items {
		keys[fmt.Sprintf("%s:%d", it.MediaType, it.TMDBID)] = true
	}
	return keys
}

// ErrBlacklistUnavailable wraps a database failure during a global blacklist check. Callers must
// treat it as "blocked" (fail closed) and refuse the request rather than let a possibly
// blacklisted title through.
var ErrBlacklistUnavailable = errors.New("global blacklist check unavailable")

// IsGloballyBlocked reports whether title is globally blacklisted. It fails closed: a database
// error is reported as blocked. Prefer CheckGlobalBlock where the caller can surface the error.
func (s *Service) IsGloballyBlocked(ctx context.Context, title, mediaType string) bool {
	return s.IsGloballyBlockedByTMDBOrTitle(ctx, 0, title, mediaType)
}

// IsGloballyBlockedByTMDBOrTitle is the bool form of CheckGlobalBlock. It fails closed: a database
// error is reported as blocked.
func (s *Service) IsGloballyBlockedByTMDBOrTitle(ctx context.Context, tmdbID int64, title, mediaType string) bool {
	blocked, err := s.CheckGlobalBlock(ctx, tmdbID, title, mediaType)
	return blocked || err != nil
}

// CheckGlobalBlock checks global blacklist entries by normalized media_type + title AND (when
// tmdbID > 0) by TMDB ID so punctuation/title-variation bypasses are blocked. Any database error
// is returned wrapped in ErrBlacklistUnavailable together with blocked=true (fail closed).
func (s *Service) CheckGlobalBlock(ctx context.Context, tmdbID int64, title, mediaType string) (bool, error) {
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	if mt == "series" || mt == "show" || mt == "anime" {
		mt = "tv"
	} else if mt == "" {
		mt = "movie"
	}
	if tmdbID > 0 {
		var cnt int
		if err := s.db.Main.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM media_blacklist WHERE scope = 'global' AND media_type = ? AND tmdb_id = ?",
			mt, tmdbID,
		).Scan(&cnt); err != nil {
			return true, fmt.Errorf("%w: %v", ErrBlacklistUnavailable, err)
		}
		if cnt > 0 {
			return true, nil
		}
	}
	want := normalizeBlacklistTitle(title)
	if want == "" {
		return false, nil
	}
	rows, err := s.db.Main.QueryContext(ctx,
		"SELECT title FROM media_blacklist WHERE scope = 'global' AND media_type = ?", mt)
	if err != nil {
		return true, fmt.Errorf("%w: %v", ErrBlacklistUnavailable, err)
	}
	defer rows.Close()
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return true, fmt.Errorf("%w: %v", ErrBlacklistUnavailable, err)
		}
		if strings.EqualFold(normalizeBlacklistTitle(t), want) {
			return true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return true, fmt.Errorf("%w: %v", ErrBlacklistUnavailable, err)
	}
	return false, nil
}

var blacklistIgnorableWords = map[string]bool{
	"the": true, "a": true, "an": true, "of": true, "and": true,
}

// Letters that have no Unicode decomposition but are commonly typed as plain ASCII.
var blacklistLetterFolds = map[rune]string{
	'ß': "ss", 'ø': "o", 'đ': "d", 'ð': "d", 'ł': "l", 'ı': "i", 'æ': "ae", 'œ': "oe", 'þ': "th",
}

// normalizeBlacklistTitle folds case, accents, width forms and invisible characters so that
// visually equal titles compare equal.
func normalizeBlacklistTitle(raw string) string {
	s := db.NormalizeTitle(raw)
	if s == "" {
		return ""
	}
	s = norm.NFKD.String(strings.ToLower(norm.NFKD.String(s)))
	s = strings.NewReplacer("'", "", "’", "", "ʼ", "", "&", " and ").Replace(s)
	var b strings.Builder
	// 0x115F and 0x1160 are Korean filler letters that draw nothing.
	// Accents are dropped only after Latin and Greek letters; in other scripts a mark changes the word.
	accentBase := true
	for _, r := range s {
		switch {
		case unicode.Is(unicode.Cf, r) || r == 0x115F || r == 0x1160:
		case unicode.Is(unicode.M, r):
			if !accentBase {
				b.WriteRune(r)
			}
		case blacklistLetterFolds[r] != "":
			b.WriteString(blacklistLetterFolds[r])
			accentBase = true
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
			accentBase = unicode.In(r, unicode.Latin, unicode.Greek) || unicode.IsDigit(r)
		default:
			b.WriteByte(' ')
			accentBase = true
		}
	}
	rawToks := strings.Fields(b.String())
	if len(rawToks) == 0 {
		return ""
	}
	kept := make([]string, 0, len(rawToks))
	for _, tok := range rawToks {
		if !blacklistIgnorableWords[tok] {
			kept = append(kept, tok)
		}
	}
	if len(kept) == 0 {
		kept = rawToks
	}
	return strings.Join(kept, " ")
}
