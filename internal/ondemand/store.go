package ondemand

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

const (
	SettingsNamespace  = "ondemand"
	SettingsConfigKey  = "config"
	aadStreamSourceURI = "stream_sources.source_uri"

	DeliveryModeBoth     = "both"
	DeliveryModeOnDemand = "ondemand"
	DeliveryModeDownload = "download"

	PreferProtocolAuto    = "auto"
	PreferProtocolUsenet  = "usenet"
	PreferProtocolTorrent = "torrent"

	StreamQuality1080pFast = "1080p_fast"
	StreamQuality4KBest    = "4k_best"
	StreamQuality720pSaver = "720p_saver"
)

// Config holds owner-configurable Watch on Demand settings persisted in settings(namespace='ondemand').
type Config struct {
	DeliveryMode         string `json:"delivery_mode"`          // both | ondemand | download
	CacheCapMB           int    `json:"cache_cap_mb"`           // 256 .. 32768 (default 2048 = 2 GB)
	MaxConcurrentStreams int    `json:"max_concurrent_streams"` // 1 .. 12 (default 3)
	PrewarmNextEpisode   bool   `json:"prewarm_next_episode"`   // prefetch head+tail 2 MiB at 80%
	AutoFailover         bool   `json:"auto_failover"`          // timestamp-seamless Usenet <-> Torrent failover
	PreferProtocol       string `json:"prefer_protocol"`        // auto | usenet | torrent
	StreamQuality        string `json:"stream_quality"`         // 1080p_fast | 4k_best | 720p_saver
	AutoPlayBest         *bool  `json:"auto_play_best,omitempty"`
}

func boolPtr(v bool) *bool { return &v }

// AutoPlayBestEnabled reports whether clicking a title should auto-pick and start the best stream immediately.
func (c Config) AutoPlayBestEnabled() bool {
	if c.AutoPlayBest == nil {
		return true
	}
	return *c.AutoPlayBest
}

// DefaultConfig returns safe defaults for new installs.
func DefaultConfig() Config {
	return Config{
		DeliveryMode:         DeliveryModeBoth,
		CacheCapMB:           2048,
		MaxConcurrentStreams: 3,
		PrewarmNextEpisode:   true,
		AutoFailover:         true,
		PreferProtocol:       PreferProtocolAuto,
		StreamQuality:        StreamQuality1080pFast,
		AutoPlayBest:         boolPtr(true),
	}
}

// NormalizeDeliveryMode returns a canonical delivery_mode value.
func NormalizeDeliveryMode(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case DeliveryModeBoth:
		return DeliveryModeBoth, true
	case DeliveryModeOnDemand, "stream", "stream_only":
		return DeliveryModeOnDemand, true
	case DeliveryModeDownload, "download_only", "traditional":
		return DeliveryModeDownload, true
	default:
		return DeliveryModeBoth, false
	}
}

// Validate normalizes and bounds-checks Config.
func (c *Config) Validate() error {
	mode, ok := NormalizeDeliveryMode(c.DeliveryMode)
	if !ok {
		return errors.New("delivery_mode must be 'both', 'ondemand', or 'download'")
	}
	c.DeliveryMode = mode
	if c.CacheCapMB == 0 {
		c.CacheCapMB = 2048
	}
	if c.CacheCapMB < 256 || c.CacheCapMB > 32768 {
		return errors.New("cache_cap_mb must be between 256 and 32768")
	}
	if c.MaxConcurrentStreams == 0 {
		c.MaxConcurrentStreams = 3
	}
	if c.MaxConcurrentStreams < 1 || c.MaxConcurrentStreams > 12 {
		return errors.New("max_concurrent_streams must be between 1 and 12")
	}
	switch strings.ToLower(strings.TrimSpace(c.PreferProtocol)) {
	case "", PreferProtocolAuto:
		c.PreferProtocol = PreferProtocolAuto
	case PreferProtocolUsenet:
		c.PreferProtocol = PreferProtocolUsenet
	case PreferProtocolTorrent:
		c.PreferProtocol = PreferProtocolTorrent
	default:
		return errors.New("prefer_protocol must be 'auto', 'usenet', or 'torrent'")
	}
	switch strings.ToLower(strings.TrimSpace(c.StreamQuality)) {
	case "", StreamQuality1080pFast:
		c.StreamQuality = StreamQuality1080pFast
	case StreamQuality4KBest:
		c.StreamQuality = StreamQuality4KBest
	case StreamQuality720pSaver:
		c.StreamQuality = StreamQuality720pSaver
	default:
		return errors.New("stream_quality must be '1080p_fast', '4k_best', or '720p_saver'")
	}
	if c.AutoPlayBest == nil {
		c.AutoPlayBest = boolPtr(true)
	}
	return nil
}

// Enabled reports whether on-demand streaming is allowed by the configured DeliveryMode.
func (c Config) Enabled() bool {
	return c.DeliveryMode == DeliveryModeBoth || c.DeliveryMode == DeliveryModeOnDemand
}

// CacheCapBytes returns the rolling cache cap in bytes.
func (c Config) CacheCapBytes() int64 {
	mb := c.CacheCapMB
	if mb <= 0 {
		mb = 2048
	}
	return int64(mb) << 20
}

// normalizeForLoad falls back only invalid fields to defaults when loading a persisted row,
// preserving valid settings across upgrades or downgrades.
func (c *Config) normalizeForLoad() {
	def := DefaultConfig()
	if mode, ok := NormalizeDeliveryMode(c.DeliveryMode); ok {
		c.DeliveryMode = mode
	} else {
		c.DeliveryMode = def.DeliveryMode
	}
	if c.CacheCapMB < 256 || c.CacheCapMB > 32768 {
		c.CacheCapMB = def.CacheCapMB
	}
	if c.MaxConcurrentStreams < 1 || c.MaxConcurrentStreams > 12 {
		c.MaxConcurrentStreams = def.MaxConcurrentStreams
	}
	switch strings.ToLower(strings.TrimSpace(c.PreferProtocol)) {
	case "", PreferProtocolAuto:
		c.PreferProtocol = PreferProtocolAuto
	case PreferProtocolUsenet:
		c.PreferProtocol = PreferProtocolUsenet
	case PreferProtocolTorrent:
		c.PreferProtocol = PreferProtocolTorrent
	default:
		c.PreferProtocol = def.PreferProtocol
	}
	switch strings.ToLower(strings.TrimSpace(c.StreamQuality)) {
	case "", StreamQuality1080pFast:
		c.StreamQuality = StreamQuality1080pFast
	case StreamQuality4KBest:
		c.StreamQuality = StreamQuality4KBest
	case StreamQuality720pSaver:
		c.StreamQuality = StreamQuality720pSaver
	default:
		c.StreamQuality = def.StreamQuality
	}
	if c.AutoPlayBest == nil {
		c.AutoPlayBest = boolPtr(true)
	}
}

// LoadConfig reads the on-demand config from SQLite, falling back to DefaultConfig.
func LoadConfig(ctx context.Context, dbm *db.Manager) Config {
	cfg := DefaultConfig()
	if dbm == nil || dbm.Main == nil {
		return cfg
	}
	var raw string
	if err := dbm.ReadMain().QueryRowContext(ctx,
		"SELECT value_json FROM settings WHERE namespace = ? AND key = ?",
		SettingsNamespace, SettingsConfigKey,
	).Scan(&raw); err == nil {
		saved := DefaultConfig()
		if err := json.Unmarshal([]byte(raw), &saved); err == nil {
			if verr := saved.Validate(); verr != nil {
				slog.Warn("saved ondemand config had invalid fields; falling back to defaults for those fields", "err", verr)
				saved.normalizeForLoad()
			}
			cfg = saved
		} else {
			slog.Warn("saved ondemand config could not be parsed; using defaults", "err", err)
		}
	}
	return cfg
}

// SaveConfig validates and persists Config into SQLite.
func SaveConfig(ctx context.Context, dbm *db.Manager, cfg Config) (Config, error) {
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	if dbm == nil || dbm.Main == nil {
		return cfg, nil
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		return Config{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	err = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO settings (namespace, key, value_json, updated_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at
		`, SettingsNamespace, SettingsConfigKey, string(b), now)
		return err
	})
	return cfg, err
}

// StreamSource represents a Library-bound virtual streaming source in SQLite.
// Every StreamSource MUST belong to an existing movie or TV episode in the Vibarr Library.
type StreamSource struct {
	ID                  int64  `json:"id"`
	MediaType           string `json:"media_type"` // movie | tv
	TitleID             int64  `json:"title_id"`
	EpisodeID           int64  `json:"episode_id"`
	Protocol            string `json:"protocol"` // torrent | usenet
	ReleaseTitle        string `json:"release_title"`
	SourceURI           string `json:"source_uri"`
	InfoHash            string `json:"info_hash,omitempty"`
	FileIndex           int    `json:"file_index"`
	FileName            string `json:"file_name"`
	FileSize            int64  `json:"file_size"`
	IndexerName         string `json:"indexer_name,omitempty"`
	QualityLabel        string `json:"quality_label,omitempty"`
	HealthStatus        string `json:"health_status"` // unknown | healthy | degraded | dead
	HealthSummary       string `json:"health_summary,omitempty"`
	StreamableContainer bool   `json:"streamable_container"`
	PromotedDownloadID  int64  `json:"promoted_download_id,omitempty"`
	CreatedAt           string `json:"created_at"`
	UpdatedAt           string `json:"updated_at"`
}

// Store manages Library-bound StreamSource rows in SQLite.
type Store struct {
	db *db.Manager
}

func NewStore(dbm *db.Manager) *Store {
	return &Store{db: dbm}
}

// UpsertSource saves or updates a Library-bound virtual stream source.
// Returns an error if the referenced movie/show is not in the Library (Library-first invariant).
func (st *Store) UpsertSource(ctx context.Context, src StreamSource) (StreamSource, error) {
	if st == nil || st.db == nil || st.db.Main == nil {
		return StreamSource{}, errors.New("database not available")
	}
	mt := strings.ToLower(strings.TrimSpace(src.MediaType))
	if mt != "movie" && mt != "tv" {
		return StreamSource{}, errors.New("media_type must be 'movie' or 'tv'")
	}
	if src.TitleID <= 0 {
		return StreamSource{}, errors.New("title must be added to your library before streaming on demand")
	}
	proto := strings.ToLower(strings.TrimSpace(src.Protocol))
	if proto != "torrent" && proto != "usenet" {
		return StreamSource{}, errors.New("protocol must be 'torrent' or 'usenet'")
	}
	src.MediaType = mt
	src.Protocol = proto
	src.SourceURI = strings.TrimSpace(src.SourceURI)
	if src.SourceURI == "" {
		return StreamSource{}, errors.New("source_uri is required")
	}
	src.InfoHash = strings.ToLower(strings.TrimSpace(src.InfoHash))
	switch strings.ToLower(strings.TrimSpace(src.HealthStatus)) {
	case "healthy", "degraded", "dead":
		src.HealthStatus = strings.ToLower(strings.TrimSpace(src.HealthStatus))
	default:
		src.HealthStatus = "unknown"
	}
	streamable := 0
	if src.StreamableContainer {
		streamable = 1
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	src.UpdatedAt = now
	if src.CreatedAt == "" {
		src.CreatedAt = now
	}

	err := st.db.WriteMain(ctx, func(tx *sql.Tx) error {
		// Enforce Library-first invariant: title must exist in titles table.
		var exists int
		if err := tx.QueryRowContext(ctx, "SELECT 1 FROM titles WHERE id = ? AND media_type = ?", src.TitleID, mt).Scan(&exists); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return errors.New("title must be added to your library before streaming on demand")
			}
			return err
		}
		if mt == "tv" && src.EpisodeID > 0 {
			var epExists int
			if err := tx.QueryRowContext(ctx, "SELECT 1 FROM episodes WHERE id = ? AND title_id = ?", src.EpisodeID, src.TitleID).Scan(&epExists); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return errors.New("episode not found in library")
				}
				return err
			}
		}
		sealedURI := st.db.EncryptSecret(aadStreamSourceURI, src.SourceURI)
		if src.ID > 0 {
			_, err := tx.ExecContext(ctx, `
				UPDATE stream_sources
				SET release_title = ?, source_uri = ?, info_hash = ?, file_index = ?, file_name = ?,
				    file_size = ?, indexer_name = ?, quality_label = ?, health_status = ?,
				    health_summary = ?, streamable_container = ?, promoted_download_id = ?, updated_at = ?
				WHERE id = ?
			`, src.ReleaseTitle, sealedURI, src.InfoHash, src.FileIndex, src.FileName,
				src.FileSize, src.IndexerName, src.QualityLabel, src.HealthStatus,
				src.HealthSummary, streamable, src.PromotedDownloadID, now, src.ID)
			return err
		}
		return tx.QueryRowContext(ctx, `
			INSERT INTO stream_sources (
				media_type, title_id, episode_id, protocol, release_title, source_uri,
				info_hash, file_index, file_name, file_size, indexer_name, quality_label,
				health_status, health_summary, streamable_container, promoted_download_id,
				created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			RETURNING id
		`, src.MediaType, src.TitleID, src.EpisodeID, src.Protocol, src.ReleaseTitle, sealedURI,
			src.InfoHash, src.FileIndex, src.FileName, src.FileSize, src.IndexerName, src.QualityLabel,
			src.HealthStatus, src.HealthSummary, streamable, src.PromotedDownloadID,
			src.CreatedAt, src.UpdatedAt).Scan(&src.ID)
	})
	if err != nil {
		return StreamSource{}, err
	}
	return src, nil
}

// GetSource loads a single StreamSource by ID.
func (st *Store) GetSource(ctx context.Context, id int64) (StreamSource, error) {
	if st == nil || st.db == nil || st.db.Main == nil {
		return StreamSource{}, sql.ErrNoRows
	}
	var src StreamSource
	var streamable int
	err := st.db.ReadMain().QueryRowContext(ctx, `
		SELECT id, media_type, title_id, episode_id, protocol, release_title, source_uri,
		       info_hash, file_index, file_name, file_size, indexer_name, quality_label,
		       health_status, health_summary, streamable_container, promoted_download_id,
		       created_at, updated_at
		FROM stream_sources WHERE id = ?
	`, id).Scan(
		&src.ID, &src.MediaType, &src.TitleID, &src.EpisodeID, &src.Protocol, &src.ReleaseTitle,
		&src.SourceURI, &src.InfoHash, &src.FileIndex, &src.FileName, &src.FileSize,
		&src.IndexerName, &src.QualityLabel, &src.HealthStatus, &src.HealthSummary,
		&streamable, &src.PromotedDownloadID, &src.CreatedAt, &src.UpdatedAt,
	)
	if err != nil {
		return StreamSource{}, err
	}
	if plain, derr := st.db.DecryptSecret(aadStreamSourceURI, src.SourceURI); derr == nil {
		src.SourceURI = plain
	}
	src.StreamableContainer = streamable != 0
	return src, nil
}

// ListForLibrary returns saved stream sources for a Library movie or TV episode (newest first).
func (st *Store) ListForLibrary(ctx context.Context, mediaType string, titleID, episodeID int64) ([]StreamSource, error) {
	if st == nil || st.db == nil || st.db.Main == nil {
		return nil, nil
	}
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	var rows *sql.Rows
	var err error
	if episodeID > 0 {
		rows, err = st.db.ReadMain().QueryContext(ctx, `
			SELECT id, media_type, title_id, episode_id, protocol, release_title, source_uri,
			       info_hash, file_index, file_name, file_size, indexer_name, quality_label,
			       health_status, health_summary, streamable_container, promoted_download_id,
			       created_at, updated_at
			FROM stream_sources
			WHERE media_type = ? AND title_id = ? AND episode_id = ?
			ORDER BY CASE health_status WHEN 'healthy' THEN 0 WHEN 'unknown' THEN 1 WHEN 'degraded' THEN 2 ELSE 3 END, id DESC
		`, mt, titleID, episodeID)
	} else {
		rows, err = st.db.ReadMain().QueryContext(ctx, `
			SELECT id, media_type, title_id, episode_id, protocol, release_title, source_uri,
			       info_hash, file_index, file_name, file_size, indexer_name, quality_label,
			       health_status, health_summary, streamable_container, promoted_download_id,
			       created_at, updated_at
			FROM stream_sources
			WHERE media_type = ? AND title_id = ?
			ORDER BY CASE health_status WHEN 'healthy' THEN 0 WHEN 'unknown' THEN 1 WHEN 'degraded' THEN 2 ELSE 3 END, id DESC
		`, mt, titleID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []StreamSource{}
	for rows.Next() {
		var src StreamSource
		var streamable int
		if err := rows.Scan(
			&src.ID, &src.MediaType, &src.TitleID, &src.EpisodeID, &src.Protocol, &src.ReleaseTitle,
			&src.SourceURI, &src.InfoHash, &src.FileIndex, &src.FileName, &src.FileSize,
			&src.IndexerName, &src.QualityLabel, &src.HealthStatus, &src.HealthSummary,
			&streamable, &src.PromotedDownloadID, &src.CreatedAt, &src.UpdatedAt,
		); err != nil {
			return nil, err
		}
		if plain, derr := st.db.DecryptSecret(aadStreamSourceURI, src.SourceURI); derr == nil {
			src.SourceURI = plain
		}
		src.StreamableContainer = streamable != 0
		out = append(out, src)
	}
	return out, rows.Err()
}

// MarkHealth updates the cached Health Radar status for a source.
func (st *Store) MarkHealth(ctx context.Context, id int64, status, summary string, streamable bool) error {
	if st == nil || st.db == nil || st.db.Main == nil || id <= 0 {
		return nil
	}
	switch status {
	case "healthy", "degraded", "dead", "unknown":
	default:
		status = "unknown"
	}
	sv := 0
	if streamable {
		sv = 1
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return st.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"UPDATE stream_sources SET health_status = ?, health_summary = ?, streamable_container = ?, updated_at = ? WHERE id = ?",
			status, summary, sv, now, id)
		return err
	})
}

// MarkPromoted records that a virtual stream source was promoted via 1-click "Download & Keep".
func (st *Store) MarkPromoted(ctx context.Context, id, downloadID int64) error {
	if st == nil || st.db == nil || st.db.Main == nil || id <= 0 {
		return nil
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return st.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"UPDATE stream_sources SET promoted_download_id = ?, updated_at = ? WHERE id = ?",
			downloadID, now, id)
		return err
	})
}

// DeleteSource removes a saved virtual stream source.
func (st *Store) DeleteSource(ctx context.Context, id int64) error {
	if st == nil || st.db == nil || st.db.Main == nil {
		return sql.ErrNoRows
	}
	return st.db.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "DELETE FROM stream_sources WHERE id = ?", id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fmt.Errorf("stream source %w", sql.ErrNoRows)
		}
		return nil
	})
}
