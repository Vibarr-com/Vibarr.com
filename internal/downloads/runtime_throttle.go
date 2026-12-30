package downloads

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

const (
	cinemaPriorityNamespace      = "downloads"
	cinemaPriorityKey            = "cinema_priority"
	DefaultStreamCooldownSeconds = 60
	maxStreamCooldownSeconds     = 600
	minThrottledSpeedKBps        = 64
)

// effectiveLimitBps returns the tighter positive byte-per-second cap when both userBps and
// runtimeBps are active (> 0), or whichever cap is positive (0 = unlimited).
func effectiveLimitBps(userBps, runtimeBps int64) int64 {
	if userBps < 0 {
		userBps = 0
	}
	if runtimeBps < 0 {
		runtimeBps = 0
	}
	if userBps > 0 && runtimeBps > 0 {
		return min(userBps, runtimeBps)
	}
	if runtimeBps > 0 {
		return runtimeBps
	}
	return userBps
}

// SetRuntimeThrottleBps sets a non-persistent in-memory bandwidth override (bytes/sec; 0 = none)
// applied dynamically to the built-in Usenet and BitTorrent rate limiters without modifying
// user-saved speed limits on disk or in SQLite.
func (s *Service) SetRuntimeThrottleBps(downBps, upBps int64) {
	if s == nil {
		return
	}
	if downBps < 0 {
		downBps = 0
	}
	if upBps < 0 {
		upBps = 0
	}
	prevDown := s.runtimeDownBps.Swap(downBps)
	prevUp := s.runtimeUpBps.Swap(upBps)
	if prevDown == downBps && prevUp == upBps {
		return
	}
	s.reapplyTorrentRuntimeLimits(context.Background())
	s.invalidateLiveView()
}

// RuntimeThrottleBps returns the active in-memory runtime download and upload caps (bytes/sec; 0 = none).
func (s *Service) RuntimeThrottleBps() (downBps, upBps int64) {
	if s == nil {
		return 0, 0
	}
	return s.runtimeDownBps.Load(), s.runtimeUpBps.Load()
}

// CinemaPriority returns the service's Cinema Priority auto-throttle controller.
func (s *Service) CinemaPriority() *CinemaPriorityController {
	if s == nil {
		return nil
	}
	return s.cinema
}

// CinemaPriorityConfig controls non-persistent download throttling during active remote streams
// and scheduled evening quiet hours.
type CinemaPriorityConfig struct {
	Enabled              bool  `json:"enabled"`
	IncludeLANStreams    bool  `json:"include_lan_streams"`
	IncludePausedStreams bool  `json:"include_paused_streams"`
	StreamDownloadKBps   int64 `json:"stream_download_kbps"`
	StreamUploadKBps     int64 `json:"stream_upload_kbps"`
	CooldownSeconds      int   `json:"cooldown_seconds"`

	QuietHoursEnabled bool  `json:"quiet_hours_enabled"`
	QuietStartHour    int   `json:"quiet_start_hour"`
	QuietEndHour      int   `json:"quiet_end_hour"`
	QuietDownloadKBps int64 `json:"quiet_download_kbps"`
	QuietUploadKBps   int64 `json:"quiet_upload_kbps"`
}

// DefaultCinemaPriorityConfig returns conservative defaults (disabled until opted in, 60s hysteresis).
func DefaultCinemaPriorityConfig() CinemaPriorityConfig {
	return CinemaPriorityConfig{
		Enabled:            false,
		StreamDownloadKBps: 4096,
		StreamUploadKBps:   1024,
		CooldownSeconds:    DefaultStreamCooldownSeconds,
		QuietHoursEnabled:  false,
		QuietStartHour:     19,
		QuietEndHour:       23,
		QuietDownloadKBps:  8192,
		QuietUploadKBps:    2048,
	}
}

// Validate normalizes and validates a CinemaPriorityConfig before saving.
func (c CinemaPriorityConfig) Validate() (CinemaPriorityConfig, error) {
	if c.CooldownSeconds <= 0 {
		c.CooldownSeconds = DefaultStreamCooldownSeconds
	}
	if c.CooldownSeconds > maxStreamCooldownSeconds {
		return CinemaPriorityConfig{}, fmt.Errorf("cooldown_seconds must be between 1 and %d", maxStreamCooldownSeconds)
	}
	if c.StreamDownloadKBps < 0 || c.StreamDownloadKBps > MaxSpeedLimitKiBps {
		return CinemaPriorityConfig{}, fmt.Errorf("stream_download_kbps must be between 0 and %d", MaxSpeedLimitKiBps)
	}
	if c.StreamDownloadKBps > 0 && c.StreamDownloadKBps < minThrottledSpeedKBps {
		return CinemaPriorityConfig{}, fmt.Errorf("stream_download_kbps must be 0 or at least %d KiB/s", minThrottledSpeedKBps)
	}
	if c.StreamUploadKBps < 0 || c.StreamUploadKBps > MaxSpeedLimitKiBps {
		return CinemaPriorityConfig{}, fmt.Errorf("stream_upload_kbps must be between 0 and %d", MaxSpeedLimitKiBps)
	}
	if c.StreamUploadKBps > 0 && c.StreamUploadKBps < minThrottledSpeedKBps {
		return CinemaPriorityConfig{}, fmt.Errorf("stream_upload_kbps must be 0 or at least %d KiB/s", minThrottledSpeedKBps)
	}
	if c.Enabled && c.StreamDownloadKBps == 0 && c.StreamUploadKBps == 0 {
		return CinemaPriorityConfig{}, errors.New("at least one stream speed cap must be greater than 0 when stream priority is enabled")
	}

	if c.QuietStartHour < 0 || c.QuietStartHour > 23 {
		return CinemaPriorityConfig{}, errors.New("quiet_start_hour must be between 0 and 23")
	}
	if c.QuietEndHour < 0 || c.QuietEndHour > 23 {
		return CinemaPriorityConfig{}, errors.New("quiet_end_hour must be between 0 and 23")
	}
	if c.QuietDownloadKBps < 0 || c.QuietDownloadKBps > MaxSpeedLimitKiBps {
		return CinemaPriorityConfig{}, fmt.Errorf("quiet_download_kbps must be between 0 and %d", MaxSpeedLimitKiBps)
	}
	if c.QuietDownloadKBps > 0 && c.QuietDownloadKBps < minThrottledSpeedKBps {
		return CinemaPriorityConfig{}, fmt.Errorf("quiet_download_kbps must be 0 or at least %d KiB/s", minThrottledSpeedKBps)
	}
	if c.QuietUploadKBps < 0 || c.QuietUploadKBps > MaxSpeedLimitKiBps {
		return CinemaPriorityConfig{}, fmt.Errorf("quiet_upload_kbps must be between 0 and %d", MaxSpeedLimitKiBps)
	}
	if c.QuietUploadKBps > 0 && c.QuietUploadKBps < minThrottledSpeedKBps {
		return CinemaPriorityConfig{}, fmt.Errorf("quiet_upload_kbps must be 0 or at least %d KiB/s", minThrottledSpeedKBps)
	}
	if c.QuietHoursEnabled {
		if c.QuietStartHour == c.QuietEndHour {
			return CinemaPriorityConfig{}, errors.New("quiet_start_hour and quiet_end_hour cannot be the same when quiet hours are enabled")
		}
		if c.QuietDownloadKBps == 0 && c.QuietUploadKBps == 0 {
			return CinemaPriorityConfig{}, errors.New("at least one quiet-hours speed cap must be greater than 0 when quiet hours are enabled")
		}
	}
	return c, nil
}

// LoadCinemaPriorityConfig reads the saved Cinema Priority settings or returns defaults.
func LoadCinemaPriorityConfig(ctx context.Context, dbm *db.Manager) CinemaPriorityConfig {
	cfg := DefaultCinemaPriorityConfig()
	if dbm == nil || dbm.Main == nil {
		return cfg
	}
	var raw string
	if err := dbm.ReadMain().QueryRowContext(ctx,
		"SELECT value_json FROM settings WHERE namespace = ? AND key = ?",
		cinemaPriorityNamespace, cinemaPriorityKey,
	).Scan(&raw); err == nil && raw != "" {
		saved := cfg
		if json.Unmarshal([]byte(raw), &saved) == nil {
			if valid, verr := saved.Validate(); verr == nil {
				return valid
			}
		}
	}
	return cfg
}

// SaveCinemaPriorityConfig validates and persists Cinema Priority settings.
func SaveCinemaPriorityConfig(ctx context.Context, dbm *db.Manager, in CinemaPriorityConfig) (CinemaPriorityConfig, error) {
	if dbm == nil || dbm.Main == nil {
		return CinemaPriorityConfig{}, errors.New("database unavailable")
	}
	valid, err := in.Validate()
	if err != nil {
		return CinemaPriorityConfig{}, err
	}
	raw, err := json.Marshal(valid)
	if err != nil {
		return CinemaPriorityConfig{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES (?, ?, ?, ?) "+
				"ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at",
			cinemaPriorityNamespace, cinemaPriorityKey, string(raw), now,
		)
		return err
	}); err != nil {
		return CinemaPriorityConfig{}, err
	}
	return valid, nil
}

// InQuietHoursWindow reports whether hour (0..23) falls within [startHour, endHour), handling
// both same-day evening windows (e.g. 19..23) and midnight crossover windows (e.g. 22..6).
func InQuietHoursWindow(hour, startHour, endHour int) bool {
	if startHour == endHour || hour < 0 || hour > 23 {
		return false
	}
	if startHour < endHour {
		return hour >= startHour && hour < endHour
	}
	return hour >= startHour || hour < endHour
}

// ActiveStreamSample summarizes current live playback activity for Cinema Priority evaluation.
type ActiveStreamSample struct {
	RemotePlaying int `json:"remote_playing"`
	LANPlaying    int `json:"lan_playing"`
	RemotePaused  int `json:"remote_paused"`
	LANPaused     int `json:"lan_paused"`
}

// CinemaPriorityStatus describes the live throttle state computed by CinemaPriorityController.
type CinemaPriorityStatus struct {
	Config               CinemaPriorityConfig `json:"config"`
	Active               bool                 `json:"active"`
	Reason               string               `json:"reason,omitempty"`
	Streams              ActiveStreamSample   `json:"streams"`
	StreamThrottleActive bool                 `json:"stream_throttle_active"`
	InCooldown           bool                 `json:"in_cooldown"`
	CooldownRemainingSec int                  `json:"cooldown_remaining_sec"`
	QuietHoursActive     bool                 `json:"quiet_hours_active"`
	LocalHour            int                  `json:"local_hour"`
	Timezone             string               `json:"timezone"`
	RuntimeDownloadBps   int64                `json:"runtime_download_bps"`
	RuntimeUploadBps     int64                `json:"runtime_upload_bps"`
	RuntimeDownloadKBps  int64                `json:"runtime_download_kbps"`
	RuntimeUploadKBps    int64                `json:"runtime_upload_kbps"`
	EvaluatedAt          string               `json:"evaluated_at"`
}

// CinemaPriorityController evaluates active remote playback (with hysteresis cooldown) and
// evening quiet hours, applying non-persistent runtime caps to downloads.Service.
type CinemaPriorityController struct {
	svc *Service
	db  *db.Manager

	mu                 sync.Mutex
	observer           func(ctx context.Context) ActiveStreamSample
	nowFn              func() time.Time
	locFn              func(ctx context.Context) *time.Location
	lastActiveStreamAt time.Time
	lastStatus         CinemaPriorityStatus
}

// NewCinemaPriorityController creates a controller bound to svc and dbm.
func NewCinemaPriorityController(svc *Service, dbm *db.Manager) *CinemaPriorityController {
	return &CinemaPriorityController{svc: svc, db: dbm}
}

// SetStreamObserver attaches a live stream counter (e.g. from the API watch session tracker).
func (c *CinemaPriorityController) SetStreamObserver(fn func(ctx context.Context) ActiveStreamSample) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.observer = fn
	c.mu.Unlock()
}

// SetLocationResolver overrides timezone resolution (defaults to reading general.timezone or time.Local).
func (c *CinemaPriorityController) SetLocationResolver(fn func(ctx context.Context) *time.Location) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.locFn = fn
	c.mu.Unlock()
}

// SetClockForTest overrides the wall clock for deterministic hysteresis and quiet-hours tests.
func (c *CinemaPriorityController) SetClockForTest(fn func() time.Time) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.nowFn = fn
	c.mu.Unlock()
}

func (c *CinemaPriorityController) resolveLocation(ctx context.Context) *time.Location {
	c.mu.Lock()
	fn := c.locFn
	c.mu.Unlock()
	if fn != nil {
		if loc := fn(ctx); loc != nil {
			return loc
		}
	}
	if c.db != nil && c.db.Main != nil {
		var raw string
		if c.db.ReadMain().QueryRowContext(ctx,
			"SELECT value_json FROM settings WHERE namespace = 'general' AND key = 'timezone'",
		).Scan(&raw) == nil {
			var tzName string
			if json.Unmarshal([]byte(raw), &tzName) == nil {
				tzName = strings.TrimSpace(tzName)
				if tzName != "" {
					if loc, err := time.LoadLocation(tzName); err == nil {
						return loc
					}
				}
			}
		}
	}
	return time.Local
}

// Evaluate samples active streams and local quiet hours, updates the service's in-memory runtime
// throttle, and returns the resulting status snapshot.
func (c *CinemaPriorityController) Evaluate(ctx context.Context) CinemaPriorityStatus {
	if c == nil {
		return CinemaPriorityStatus{}
	}
	cfg := LoadCinemaPriorityConfig(ctx, c.db)
	loc := c.resolveLocation(ctx)

	c.mu.Lock()
	obs := c.observer
	nowFn := c.nowFn
	c.mu.Unlock()

	now := time.Now()
	if nowFn != nil {
		now = nowFn()
	}
	var sample ActiveStreamSample
	if obs != nil {
		sample = obs(ctx)
	}

	qualifying := sample.RemotePlaying
	if cfg.IncludeLANStreams {
		qualifying += sample.LANPlaying
	}
	if cfg.IncludePausedStreams {
		qualifying += sample.RemotePaused
		if cfg.IncludeLANStreams {
			qualifying += sample.LANPaused
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	streamActive := false
	inCooldown := false
	cooldownRemSec := 0
	cooldownDur := time.Duration(max(cfg.CooldownSeconds, 1)) * time.Second

	if !cfg.Enabled {
		c.lastActiveStreamAt = time.Time{}
	} else if qualifying > 0 {
		c.lastActiveStreamAt = now
		streamActive = true
	} else if !c.lastActiveStreamAt.IsZero() {
		elapsed := now.Sub(c.lastActiveStreamAt)
		if elapsed < 0 {
			elapsed = 0
		}
		if elapsed < cooldownDur {
			streamActive = true
			inCooldown = true
			rem := cooldownDur - elapsed
			cooldownRemSec = int((rem + time.Second - 1) / time.Second)
		} else {
			c.lastActiveStreamAt = time.Time{}
		}
	}

	localNow := now.In(loc)
	localHour := localNow.Hour()
	quietActive := cfg.QuietHoursEnabled && InQuietHoursWindow(localHour, cfg.QuietStartHour, cfg.QuietEndHour)

	var downBps, upBps int64
	if streamActive {
		downBps = effectiveLimitBps(downBps, cfg.StreamDownloadKBps*1024)
		upBps = effectiveLimitBps(upBps, cfg.StreamUploadKBps*1024)
	}
	if quietActive {
		downBps = effectiveLimitBps(downBps, cfg.QuietDownloadKBps*1024)
		upBps = effectiveLimitBps(upBps, cfg.QuietUploadKBps*1024)
	}

	var reasons []string
	if streamActive {
		if inCooldown {
			reasons = append(reasons, "stream_cooldown")
		} else {
			reasons = append(reasons, "remote_stream")
		}
	}
	if quietActive {
		reasons = append(reasons, "quiet_hours")
	}

	if c.svc != nil {
		c.svc.SetRuntimeThrottleBps(downBps, upBps)
	}

	st := CinemaPriorityStatus{
		Config:               cfg,
		Active:               downBps > 0 || upBps > 0,
		Reason:               strings.Join(reasons, "+"),
		Streams:              sample,
		StreamThrottleActive: streamActive,
		InCooldown:           inCooldown,
		CooldownRemainingSec: cooldownRemSec,
		QuietHoursActive:     quietActive,
		LocalHour:            localHour,
		Timezone:             loc.String(),
		RuntimeDownloadBps:   downBps,
		RuntimeUploadBps:     upBps,
		RuntimeDownloadKBps:  (downBps + 512) / 1024,
		RuntimeUploadKBps:    (upBps + 512) / 1024,
		EvaluatedAt:          now.UTC().Format(time.RFC3339),
	}
	c.lastStatus = st
	return st
}

// Status returns the last evaluated status, running an initial evaluation if none has occurred yet.
func (c *CinemaPriorityController) Status(ctx context.Context) CinemaPriorityStatus {
	if c == nil {
		return CinemaPriorityStatus{}
	}
	c.mu.Lock()
	has := c.lastStatus.EvaluatedAt != ""
	st := c.lastStatus
	c.mu.Unlock()
	if has {
		return st
	}
	return c.Evaluate(ctx)
}

// Run polls Evaluate on interval until ctx is cancelled, clearing the runtime throttle on shutdown.
func (c *CinemaPriorityController) Run(ctx context.Context, interval time.Duration) {
	if c == nil {
		return
	}
	if interval <= 0 {
		interval = 5 * time.Second
	}
	c.Evaluate(ctx)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.Evaluate(ctx)
		}
	}
}
