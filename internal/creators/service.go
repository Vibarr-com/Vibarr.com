package creators

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/player"
)

type Channel struct {
	ID             int64         `json:"id"`
	Title          string        `json:"title"`
	PosterURL      string        `json:"poster_url"`
	Monitored      bool          `json:"monitored"`
	Platform       string        `json:"platform"`
	ChannelKey     string        `json:"channel_key"`
	ChannelURL     string        `json:"channel_url"`
	FolderSlug     string        `json:"folder_slug"`
	MaxVideos      int           `json:"max_videos"`
	Quality        string        `json:"quality"`
	KeepSubtitles  bool          `json:"keep_subtitles"`
	SyncState      string        `json:"sync_state"`
	LastSyncedAt   string        `json:"last_synced_at"`
	LastArchivedAt string        `json:"last_archived_at"`
	ArchivedCount  int           `json:"archived_count"`
	TrackedCount   int           `json:"tracked_count"`
	LastError      string        `json:"last_error"`
	CreatedAt      string        `json:"created_at"`
	Items          []ChannelItem `json:"items,omitempty"`
}

type ChannelItem struct {
	ID           int64  `json:"id"`
	TitleID      int64  `json:"title_id"`
	VideoID      string `json:"video_id"`
	Name         string `json:"name"`
	UploadDate   string `json:"upload_date"`
	DurationS    int    `json:"duration_s"`
	ThumbnailURL string `json:"thumbnail_url"`
	Status       string `json:"status"`
	FilePath     string `json:"file_path"`
	CreatedAt    string `json:"created_at"`
	UpdatedAt    string `json:"updated_at"`
}

type CreateInput struct {
	Title         string `json:"title"`
	ChannelURL    string `json:"channel_url"`
	MaxVideos     int    `json:"max_videos"`
	Quality       string `json:"quality"`
	KeepSubtitles bool   `json:"keep_subtitles"`
}

type UpdateInput struct {
	MaxVideos     *int    `json:"max_videos"`
	Quality       *string `json:"quality"`
	KeepSubtitles *bool   `json:"keep_subtitles"`
	Monitored     *bool   `json:"monitored"`
}

type Service struct {
	db *db.Manager

	lockMu  sync.Mutex
	locks   map[int64]*sync.Mutex
	running map[int64]context.CancelFunc
}

func NewService(dbm *db.Manager) *Service {
	return &Service{
		db:      dbm,
		locks:   map[int64]*sync.Mutex{},
		running: map[int64]context.CancelFunc{},
	}
}

// beginRun registers the sync or archive run that holds the channel lock so Delete can stop it.
// The returned func must be called when the run ends.
func (s *Service) beginRun(ctx context.Context, id int64) (context.Context, func()) {
	runCtx, cancel := context.WithCancel(ctx)
	s.lockMu.Lock()
	s.running[id] = cancel
	s.lockMu.Unlock()
	return runCtx, func() {
		s.lockMu.Lock()
		delete(s.running, id)
		s.lockMu.Unlock()
		cancel()
	}
}

// stopRun cancels the channel's in-flight sync or archive run, if any.
func (s *Service) stopRun(id int64) {
	s.lockMu.Lock()
	cancel := s.running[id]
	s.lockMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *Service) channelLock(id int64) *sync.Mutex {
	s.lockMu.Lock()
	defer s.lockMu.Unlock()
	m, ok := s.locks[id]
	if !ok {
		m = &sync.Mutex{}
		s.locks[id] = m
	}
	return m
}

// forgetChannelLock evicts an idle channel mutex on Delete so long-running servers do not leak map entries.
func (s *Service) forgetChannelLock(id int64) {
	s.lockMu.Lock()
	if m := s.locks[id]; m != nil && m.TryLock() {
		delete(s.locks, id)
		m.Unlock()
	}
	s.lockMu.Unlock()
}

// safeAvatarURL allows only clean https:// avatar URLs without credentials or control characters.
func safeAvatarURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 500 {
		return ""
	}
	for _, r := range s {
		if unicode.IsControl(r) || r == ' ' {
			return ""
		}
	}
	u, err := url.Parse(s)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" || u.User != nil {
		return ""
	}
	return s
}

func (s *Service) List(ctx context.Context, allowedTitleIDs map[int64]bool) ([]Channel, error) {
	rows, err := s.db.ReadMain().QueryContext(ctx,
		"SELECT t.id, t.title, t.poster_url, t.monitored, t.created_at, "+
			"c.platform, c.channel_key, c.channel_url, c.folder_slug, c.max_videos, c.quality, "+
			"c.keep_subtitles, c.sync_state, c.last_synced_at, c.last_archived_at, c.archived_count, "+
			"(SELECT COUNT(*) FROM channel_items ci WHERE ci.title_id = t.id), c.last_error "+
			"FROM titles t INNER JOIN creator_channels c ON c.title_id = t.id "+
			"WHERE t.media_type = 'channel' ORDER BY t.id DESC",
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []Channel{}
	for rows.Next() {
		var ch Channel
		var mon, subs int
		if err := rows.Scan(
			&ch.ID, &ch.Title, &ch.PosterURL, &mon, &ch.CreatedAt,
			&ch.Platform, &ch.ChannelKey, &ch.ChannelURL, &ch.FolderSlug, &ch.MaxVideos, &ch.Quality,
			&subs, &ch.SyncState, &ch.LastSyncedAt, &ch.LastArchivedAt, &ch.ArchivedCount, &ch.TrackedCount, &ch.LastError,
		); err != nil {
			return nil, err
		}
		if allowedTitleIDs != nil && !allowedTitleIDs[ch.ID] {
			continue
		}
		ch.Monitored = mon != 0
		ch.KeepSubtitles = subs != 0
		out = append(out, ch)
	}
	return out, rows.Err()
}

func (s *Service) Get(ctx context.Context, id int64) (Channel, error) {
	var ch Channel
	var mon, subs int
	err := s.db.Main.QueryRowContext(ctx,
		"SELECT t.id, t.title, t.poster_url, t.monitored, t.created_at, "+
			"c.platform, c.channel_key, c.channel_url, c.folder_slug, c.max_videos, c.quality, "+
			"c.keep_subtitles, c.sync_state, c.last_synced_at, c.last_archived_at, c.archived_count, "+
			"(SELECT COUNT(*) FROM channel_items ci WHERE ci.title_id = t.id), c.last_error "+
			"FROM titles t INNER JOIN creator_channels c ON c.title_id = t.id "+
			"WHERE t.id = ? AND t.media_type = 'channel'",
		id,
	).Scan(
		&ch.ID, &ch.Title, &ch.PosterURL, &mon, &ch.CreatedAt,
		&ch.Platform, &ch.ChannelKey, &ch.ChannelURL, &ch.FolderSlug, &ch.MaxVideos, &ch.Quality,
		&subs, &ch.SyncState, &ch.LastSyncedAt, &ch.LastArchivedAt, &ch.ArchivedCount, &ch.TrackedCount, &ch.LastError,
	)
	if err != nil {
		return Channel{}, err
	}
	ch.Monitored = mon != 0
	ch.KeepSubtitles = subs != 0
	items, _ := s.ListItems(ctx, id, 100)
	ch.Items = items
	return ch, nil
}

// ListItems returns a channel's videos newest first: a sync stamps updated_at in listing order.
func (s *Service) ListItems(ctx context.Context, titleID int64, limit int) ([]ChannelItem, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.db.Main.QueryContext(ctx,
		"SELECT id, title_id, video_id, name, upload_date, duration_s, thumbnail_url, status, file_path, created_at, updated_at "+
			"FROM channel_items WHERE title_id = ? ORDER BY updated_at DESC, id ASC LIMIT ?",
		titleID, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []ChannelItem{}
	for rows.Next() {
		var it ChannelItem
		if err := rows.Scan(&it.ID, &it.TitleID, &it.VideoID, &it.Name, &it.UploadDate, &it.DurationS, &it.ThumbnailURL, &it.Status, &it.FilePath, &it.CreatedAt, &it.UpdatedAt); err != nil {
			return nil, err
		}
		if it.UploadDate == "" {
			it.UploadDate = uploadDateFromPath(it.FilePath)
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func (s *Service) mediaDir(ctx context.Context) string {
	var raw, dir string
	if err := s.db.Main.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = 'general' AND key = 'media_dir'").Scan(&raw); err == nil {
		if json.Unmarshal([]byte(raw), &dir) == nil && strings.TrimSpace(dir) != "" {
			return strings.TrimSpace(dir)
		}
	}
	return config.DefaultMediaDir()
}

func (s *Service) Create(ctx context.Context, in CreateInput) (Channel, error) {
	canonURL, key, err := ValidateChannelURL(strings.TrimSpace(in.ChannelURL))
	if err != nil {
		return Channel{}, err
	}
	quality := strings.ToLower(strings.TrimSpace(in.Quality))
	if quality == "" {
		quality = "1080p"
	}
	if _, ok := QualityFormats[quality]; !ok {
		return Channel{}, fmt.Errorf("unsupported quality %q", quality)
	}
	maxVid := in.MaxVideos
	if maxVid == 0 {
		maxVid = 25
	}
	if maxVid < 1 {
		maxVid = 1
	}
	if maxVid > 500 {
		maxVid = 500
	}
	displayTitle := strings.TrimSpace(in.Title)
	if displayTitle == "" {
		displayTitle = key
	}
	subs := 0
	if in.KeepSubtitles {
		subs = 1
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	mediaDir := s.mediaDir(ctx)

	var id int64
	err = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx,
			"INSERT INTO titles (media_type, title, year, overview, poster_url, monitored, created_at, updated_at) "+
				"VALUES ('channel', ?, ?, '', '', 1, ?, ?) RETURNING id",
			displayTitle, time.Now().UTC().Year(), now, now,
		).Scan(&id); err != nil {
			return err
		}
		baseSlug := SanitizeSlug(key, id)
		if player.IsSkippedDir(baseSlug) {
			baseSlug += "-ch" // the player leaves out folders named like "trailers" or "extras"
		}
		slug := baseSlug
		for attempt := 0; ; attempt++ {
			var clash int
			if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM creator_channels WHERE folder_slug = ?", slug).Scan(&clash); err != nil {
				return err
			}
			if clash == 0 && !folderHoldsOtherFiles(mediaDir, slug, key) {
				break
			}
			suffix := fmt.Sprintf("-%d", id)
			if attempt > 0 {
				suffix = fmt.Sprintf("-%d-%d", id, attempt+1)
			}
			trimmed := baseSlug
			if keep := 48 - len(suffix); len(trimmed) > keep {
				trimmed = strings.Trim(trimmed[:keep], "-")
			}
			slug = trimmed + suffix
		}
		_, err := tx.ExecContext(ctx,
			"INSERT INTO creator_channels (title_id, platform, channel_key, channel_url, folder_slug, max_videos, quality, keep_subtitles, sync_state) "+
				"VALUES (?, 'youtube', ?, ?, ?, ?, ?, ?, 'idle')",
			id, key, canonURL, slug, maxVid, quality, subs,
		)
		return err
	})
	if err != nil {
		return Channel{}, err
	}
	return s.Get(ctx, id)
}

func (s *Service) Update(ctx context.Context, id int64, in UpdateInput) (Channel, error) {
	if in.Quality != nil {
		q := strings.ToLower(strings.TrimSpace(*in.Quality))
		if _, ok := QualityFormats[q]; !ok {
			return Channel{}, fmt.Errorf("unsupported quality %q", q)
		}
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var mon, subs, maxVideos int
		var quality string
		if err := tx.QueryRowContext(ctx,
			"SELECT t.monitored, c.max_videos, c.quality, c.keep_subtitles "+
				"FROM titles t INNER JOIN creator_channels c ON c.title_id = t.id "+
				"WHERE t.id = ? AND t.media_type = 'channel'",
			id,
		).Scan(&mon, &maxVideos, &quality, &subs); err != nil {
			return err
		}
		if in.MaxVideos != nil {
			mv := *in.MaxVideos
			if mv < 1 {
				mv = 1
			}
			if mv > 500 {
				mv = 500
			}
			maxVideos = mv
		}
		if in.Quality != nil {
			quality = strings.ToLower(strings.TrimSpace(*in.Quality))
		}
		if in.KeepSubtitles != nil {
			if *in.KeepSubtitles {
				subs = 1
			} else {
				subs = 0
			}
		}
		if in.Monitored != nil {
			if *in.Monitored {
				mon = 1
			} else {
				mon = 0
			}
		}
		if _, err := tx.ExecContext(ctx, "UPDATE titles SET monitored = ?, updated_at = ? WHERE id = ? AND media_type = 'channel'", mon, now, id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			"UPDATE creator_channels SET max_videos = ?, quality = ?, keep_subtitles = ? WHERE title_id = ?",
			maxVideos, quality, subs, id,
		)
		return err
	})
	if err != nil {
		return Channel{}, err
	}
	return s.Get(ctx, id)
}

// Delete removes the channel row (cascading channel_items) and optionally deletes ONLY its verified jailed folder.
func (s *Service) Delete(ctx context.Context, id int64, deleteFiles bool, mediaDir string) error {
	ch, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	if err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := db.CleanupWatchViewerForDeletedTitleTx(ctx, tx, id); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, "DELETE FROM titles WHERE id = ? AND media_type = 'channel'", id)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return sql.ErrNoRows
		}
		return nil
	}); err != nil {
		return err
	}
	// Stop a downloader that is still working for this channel and wait for it to exit, so it
	// cannot keep filling (or re-create) the folder after the channel is gone.
	s.stopRun(id)
	mu := s.channelLock(id)
	mu.Lock()
	if jail, err := JailDir(mediaDir, ch.FolderSlug); err == nil {
		if deleteFiles {
			_ = os.RemoveAll(jail)
		} else {
			markFolderOwner(jail, ch.ChannelKey)
		}
	}
	mu.Unlock()
	s.forgetChannelLock(id)
	return nil
}

// SyncChannel reloads channel settings strictly from DB by id, runs flat-playlist metadata sync, and upserts channel_items.
func (s *Service) SyncChannel(ctx context.Context, id int64, mediaDir, customBin string) (Channel, error) {
	mu := s.channelLock(id)
	mu.Lock()
	defer mu.Unlock()
	ctx, endRun := s.beginRun(ctx, id)
	defer endRun()

	ch, err := s.Get(ctx, id)
	if err != nil {
		return Channel{}, err
	}
	bin, err := ResolveBinary(customBin, mediaDir)
	if err != nil {
		s.setSyncState(ctx, id, "error", err.Error())
		return Channel{}, err
	}
	if err := s.checkMediaMounted(ctx, mediaDir); err != nil {
		s.setSyncState(ctx, id, "error", err.Error())
		return Channel{}, err
	}
	jail, err := EnsureJailDir(mediaDir, ch.FolderSlug)
	if err != nil {
		s.setSyncState(ctx, id, "error", err.Error())
		return Channel{}, err
	}

	s.setSyncState(ctx, id, "syncing", "")
	res, stderrTail, err := RunSync(ctx, bin, ch, jail)
	if err != nil {
		msg := stderrTail
		if msg == "" {
			msg = err.Error()
		}
		s.setSyncState(ctx, id, "error", msg)
		return Channel{}, err
	}

	syncedAt := time.Now().UTC()
	now := syncedAt.Format(time.RFC3339Nano)
	if err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		safeAvatar := safeAvatarURL(res.AvatarURL)
		if res.ChannelTitle != "" || safeAvatar != "" {
			newTitle := ch.Title
			if res.ChannelTitle != "" && (ch.Title == ch.ChannelKey || strings.HasPrefix(ch.Title, "@")) {
				newTitle = res.ChannelTitle
			}
			newPoster := ch.PosterURL
			if safeAvatar != "" {
				newPoster = safeAvatar
			}
			if _, err := tx.ExecContext(ctx, "UPDATE titles SET title = ?, poster_url = ?, updated_at = ? WHERE id = ? AND media_type = 'channel'", newTitle, newPoster, now, id); err != nil {
				return err
			}
		}
		for i, v := range res.Videos {
			// Fixed width, so the stamps sort as text.
			stamp := syncedAt.Add(-time.Duration(i) * time.Microsecond).Format("2006-01-02T15:04:05.000000000Z07:00")
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO channel_items (title_id, video_id, name, upload_date, duration_s, thumbnail_url, status, created_at, updated_at) "+
					"VALUES (?, ?, ?, ?, ?, ?, 'discovered', ?, ?) "+
					"ON CONFLICT(title_id, video_id) DO UPDATE SET "+
					"name = CASE WHEN excluded.name != '' THEN excluded.name ELSE channel_items.name END, "+
					"upload_date = CASE WHEN excluded.upload_date != '' THEN excluded.upload_date ELSE channel_items.upload_date END, "+
					"duration_s = CASE WHEN excluded.duration_s > 0 THEN excluded.duration_s ELSE channel_items.duration_s END, "+
					"thumbnail_url = CASE WHEN excluded.thumbnail_url != '' THEN excluded.thumbnail_url ELSE channel_items.thumbnail_url END, "+
					"updated_at = excluded.updated_at",
				id, v.VideoID, v.Title, v.UploadDate, v.DurationS, v.ThumbnailURL, now, stamp,
			); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx,
			"UPDATE creator_channels SET sync_state = 'idle', last_synced_at = ?, last_error = '' WHERE title_id = ?",
			now, id,
		)
		return err
	}); err != nil {
		s.setSyncState(ctx, id, "error", err.Error())
		return Channel{}, err
	}
	return s.Get(ctx, id)
}

// ArchiveChannel reloads channel strictly from DB by id, runs hardened yt-dlp into its jailed folder,
// verifies every output path inside jail, and updates archived_count.
func (s *Service) ArchiveChannel(ctx context.Context, id int64, mediaDir, customBin string) (ArchiveResult, error) {
	mu := s.channelLock(id)
	mu.Lock()
	defer mu.Unlock()
	ctx, endRun := s.beginRun(ctx, id)
	defer endRun()

	ch, err := s.Get(ctx, id)
	if err != nil {
		return ArchiveResult{}, err
	}
	if ch.ArchivedCount >= ch.MaxVideos {
		return ArchiveResult{}, s.db.WriteMain(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx,
				"UPDATE creator_channels SET sync_state = 'idle', last_archived_at = ?, last_error = '' WHERE title_id = ?",
				time.Now().UTC().Format(time.RFC3339Nano), id,
			)
			return err
		})
	}
	bin, err := ResolveBinary(customBin, mediaDir)
	if err != nil {
		s.setSyncState(ctx, id, "error", err.Error())
		return ArchiveResult{}, err
	}
	if err := s.checkMediaMounted(ctx, mediaDir); err != nil {
		s.setSyncState(ctx, id, "error", err.Error())
		return ArchiveResult{}, err
	}
	jail, err := EnsureJailDir(mediaDir, ch.FolderSlug)
	if err != nil {
		s.setSyncState(ctx, id, "error", err.Error())
		return ArchiveResult{}, err
	}

	markFolderOwner(jail, ch.ChannelKey)

	s.setSyncState(ctx, id, "archiving", "")
	res, stderrTail, runErr := RunArchive(ctx, bin, ch, mediaDir, jail)

	now := time.Now().UTC().Format(time.RFC3339Nano)
	if runErr != nil {
		msg := stderrTail
		if msg == "" {
			msg = runErr.Error()
		}
		if len(msg) > maxStderrBytes {
			msg = msg[len(msg)-maxStderrBytes:]
		}
		// Record any videos that finished moving into the jail before yt-dlp exited with an error
		// (or hit timeout), since yt-dlp already wrote them to .vibarr-archive.txt and will not
		// re-download them on later runs.
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = s.db.WriteMain(wctx, func(tx *sql.Tx) error {
			for i, rel := range res.ArchivedRelPaths {
				vid := ""
				if i < len(res.VideoIDs) {
					vid = res.VideoIDs[i]
				}
				if vid != "" {
					if _, err := tx.ExecContext(wctx,
						"INSERT INTO channel_items (title_id, video_id, name, status, file_path, created_at, updated_at) "+
							"VALUES (?, ?, ?, 'archived', ?, ?, ?) "+
							"ON CONFLICT(title_id, video_id) DO UPDATE SET status = 'archived', file_path = excluded.file_path",
						id, vid, videoNameFromPath(rel), rel, now, now,
					); err != nil {
						return err
					}
				}
			}
			var archivedCount int
			_ = tx.QueryRowContext(wctx, "SELECT COUNT(*) FROM channel_items WHERE title_id = ? AND status = 'archived'", id).Scan(&archivedCount)
			_, err := tx.ExecContext(wctx,
				"UPDATE creator_channels SET sync_state = 'error', last_error = ?, archived_count = ?, last_archived_at = CASE WHEN ? > 0 THEN ? ELSE last_archived_at END WHERE title_id = ?",
				msg, archivedCount, len(res.ArchivedRelPaths), now, id,
			)
			return err
		})
		return res, runErr
	}

	wctx, wcancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer wcancel()
	err = s.db.WriteMain(wctx, func(tx *sql.Tx) error {
		for i, rel := range res.ArchivedRelPaths {
			vid := ""
			if i < len(res.VideoIDs) {
				vid = res.VideoIDs[i]
			}
			if vid != "" {
				if _, err := tx.ExecContext(wctx,
					"INSERT INTO channel_items (title_id, video_id, name, status, file_path, created_at, updated_at) "+
						"VALUES (?, ?, ?, 'archived', ?, ?, ?) "+
						"ON CONFLICT(title_id, video_id) DO UPDATE SET status = 'archived', file_path = excluded.file_path",
					id, vid, videoNameFromPath(rel), rel, now, now,
				); err != nil {
					return err
				}
			}
		}
		var archivedCount int
		_ = tx.QueryRowContext(wctx, "SELECT COUNT(*) FROM channel_items WHERE title_id = ? AND status = 'archived'", id).Scan(&archivedCount)
		_, err := tx.ExecContext(wctx,
			"UPDATE creator_channels SET sync_state = 'idle', last_archived_at = ?, archived_count = ?, last_error = ? WHERE title_id = ?",
			now, archivedCount, res.Warning, id,
		)
		return err
	})
	if err != nil {
		s.setSyncState(ctx, id, "error", err.Error())
		return res, err
	}
	return res, nil
}

var errMediaOffline = errors.New("the media folder is missing or empty but the library has files in it, so the drive or share looks unmounted; remount it and try again (if the folder is meant to be empty, create any folder inside it)")

// checkMediaMounted refuses a media folder that looks like an unmounted drive, so nothing is
// created or downloaded on the system disk in its place.
func (s *Service) checkMediaMounted(ctx context.Context, mediaDir string) error {
	if strings.TrimSpace(mediaDir) == "" {
		return nil
	}
	if entries, err := os.ReadDir(mediaDir); err == nil && len(entries) > 0 {
		return nil
	}
	var known int
	if err := s.db.ReadMain().QueryRowContext(ctx,
		"SELECT EXISTS(SELECT 1 FROM slots WHERE status = 'available' AND file_path <> '') "+
			"OR EXISTS(SELECT 1 FROM episodes WHERE status = 'available' AND file_path <> '') "+
			"OR EXISTS(SELECT 1 FROM channel_items WHERE status = 'archived' AND file_path <> '')",
	).Scan(&known); err != nil {
		return err
	}
	if known != 0 {
		return errMediaOffline
	}
	return nil
}

func (s *Service) setSyncState(ctx context.Context, id int64, state, errMsg string) {
	if len(errMsg) > maxStderrBytes {
		errMsg = errMsg[len(errMsg)-maxStderrBytes:]
	}
	// Detach from cancelled job context so timeouts/shutdowns still clear 'archiving'/'syncing' state cleanly.
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = s.db.WriteMain(wctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(wctx, "UPDATE creator_channels SET sync_state = ?, last_error = ? WHERE title_id = ?", state, errMsg, id)
		return err
	})
}

// AllowedFilePathsForTitles returns the set of relative file_paths belonging to the given title IDs
// (used for kids Web Player allowlist enforcement). Uses indexed title_id IN (...) batches so
// restricted viewer authorization never scans the full channel_items table.
func (s *Service) AllowedFilePathsForTitles(ctx context.Context, titleIDs map[int64]bool) (map[string]bool, error) {
	out := map[string]bool{}
	if len(titleIDs) == 0 {
		return out, nil
	}
	ids := make([]int64, 0, len(titleIDs))
	for id, ok := range titleIDs {
		if ok && id > 0 {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return out, nil
	}
	for start := 0; start < len(ids); start += 400 {
		end := start + 400
		if end > len(ids) {
			end = len(ids)
		}
		chunk := ids[start:end]
		placeholders := make([]string, len(chunk))
		args := make([]any, len(chunk))
		for i, id := range chunk {
			placeholders[i] = "?"
			args[i] = id
		}
		q := "SELECT file_path FROM channel_items WHERE title_id IN (" + strings.Join(placeholders, ",") + ") AND file_path != ''"
		rows, err := s.db.ReadMain().QueryContext(ctx, q, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var fp string
			if rows.Scan(&fp) == nil && fp != "" {
				out[fp] = true
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()
	}
	return out, nil
}
