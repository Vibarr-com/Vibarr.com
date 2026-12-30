package api

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/calendar"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/diagnostics"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/events"
)

type DashboardSummary struct {
	Version       string              `json:"version"`
	Role          string              `json:"role"`
	GeneratedAt   string              `json:"generated_at"`
	QueuedJobs    int                 `json:"queued_jobs"`
	RecentEvents  []events.Event      `json:"recent_events"`
	EventsCount   int                 `json:"events_count"`
	ChannelsCount int                 `json:"channels_count"`
	Modules       []map[string]string `json:"modules,omitempty"`
	Library       LibraryStats        `json:"library"`
	Upcoming      UpcomingStrip       `json:"upcoming"`
	Requests      RequestStats        `json:"requests"`
	Ops           *OpsTelemetry       `json:"ops,omitempty"`
	Partial       []string            `json:"partial,omitempty"`
}

type LibraryStats struct {
	Movies              int `json:"movies"`
	MovieSlots          int `json:"movie_slots"`
	MovieSlotsAvailable int `json:"movie_slots_available"`
	MovieSlotsMissing   int `json:"movie_slots_missing"`
	Series              int `json:"series"`
	Episodes            int `json:"episodes"`
	EpisodesAvailable   int `json:"episodes_available"`
	EpisodesGrabbed     int `json:"episodes_grabbed"`
	EpisodesMissing     int `json:"episodes_missing"`
	EpisodesUndated     int `json:"episodes_undated"`
	SeriesUnsynced      int `json:"series_unsynced"`
}

type UpcomingStrip struct {
	Start        string          `json:"start"`
	End          string          `json:"end"`
	Items        []calendar.Item `json:"items"`
	Total        int             `json:"total"`
	AirDateGuard bool            `json:"air_date_guard"`
}

type RequestStats struct {
	PendingMine int  `json:"pending_mine"`
	PendingAll  *int `json:"pending_all,omitempty"`
}

type OpsStorage struct {
	BrakeOn bool    `json:"brake_on"`
	FreeGB  float64 `json:"free_gb"`
	FloorGB float64 `json:"floor_gb"`
}

type OpsVPN struct {
	KillSwitchEnabled bool   `json:"kill_switch_enabled"`
	Healthy           bool   `json:"healthy"`
	Status            string `json:"status"`
}

type OpsAutoImport struct {
	Enabled      bool `json:"enabled"`
	WorkerPaused bool `json:"worker_paused"`
}

type OpsMissingHunt struct {
	Enabled     bool   `json:"enabled"`
	DryRun      bool   `json:"dry_run"`
	NextRunAt   string `json:"next_run_at,omitempty"`
	LastRunAt   string `json:"last_run_at,omitempty"`
	LastStatus  string `json:"last_status,omitempty"`
	LastSummary string `json:"last_summary,omitempty"`
}

type OpsNextTask struct {
	Task      string `json:"task"`
	NextRunAt string `json:"next_run_at"`
}

type OpsIndexers struct {
	Total   int `json:"total"`
	Healthy int `json:"healthy"`
}

type OpsIPTV struct {
	Channels int `json:"channels"`
	Guides   int `json:"guides"`
}

type OpsTelemetry struct {
	Storage          OpsStorage     `json:"storage"`
	VPN              OpsVPN         `json:"vpn"`
	AutoImport       OpsAutoImport  `json:"auto_import"`
	MissingHunt      OpsMissingHunt `json:"missing_hunt"`
	NextTask         OpsNextTask    `json:"next_task"`
	ActiveTranscodes int            `json:"active_transcodes"`
	ActiveDownloads  int            `json:"active_downloads"`
	Indexers         OpsIndexers    `json:"indexers"`
	DownloadClients  int            `json:"download_clients"`
	// Downloaders counts the downloaders that can take a download now; the setup walkthrough uses it.
	Downloaders      downloads.DownloaderReadiness `json:"downloaders"`
	IPTV             OpsIPTV                       `json:"iptv"`
	Webhooks         int                           `json:"webhooks"`
	LedgerHosts      int                           `json:"ledger_hosts"`
	HasCustomTMDBKey bool                          `json:"has_custom_tmdb_key"`
}

func (s *Server) handleDashboardSummary(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()

	user, _ := auth.UserFromContext(ctx)
	isOwner := hasOwnerPrivilege(user)
	role := "unknown"
	if user != nil && user.Role != "" {
		role = user.Role
	}

	nowUTC := s.calendar.Now().UTC()
	today := nowUTC.Format("2006-01-02")
	endDay := nowUTC.AddDate(0, 0, 6).Format("2006-01-02")

	sum := DashboardSummary{
		Version:      config.Version,
		Role:         role,
		GeneratedAt:  nowUTC.Format(time.RFC3339),
		RecentEvents: []events.Event{},
		Upcoming: UpcomingStrip{
			Start:        today,
			End:          endDay,
			Items:        []calendar.Item{},
			AirDateGuard: s.db.GeneralBool(ctx, "air_date_guard", true),
		},
	}

	allowed := s.visibleTitleIDs(ctx, user)
	failClosedEmpty := allowed != nil && len(allowed) == 0

	// 1. Library stats (movies + slots, tv + episodes) — fail-closed for Kids
	if !failClosedEmpty {
		if err := s.fillLibraryStats(ctx, allowed, isOwner, &sum.Library); err != nil {
			sum.Partial = append(sum.Partial, "library")
		}
		// 2. Upcoming 7-day Calendar strip (reuses calendar.Range RBAC & Air-Date Guard!)
		if rng, err := s.calendar.Range(ctx, today, endDay, calendar.KindAll, allowed); err == nil {
			sum.Upcoming.AirDateGuard = rng.AirDateGuard
			sum.Upcoming.Total = len(rng.Items)
			if len(rng.Items) > 12 {
				sum.Upcoming.Items = rng.Items[:12]
			} else {
				sum.Upcoming.Items = rng.Items
			}
		} else {
			sum.Partial = append(sum.Partial, "upcoming")
		}
		// 3. Sports & Creator counts
		if sp, err := s.sports.List(ctx, allowed); err == nil {
			sum.EventsCount = len(sp)
		}
		if ch, err := s.creators.List(ctx, allowed); err == nil {
			sum.ChannelsCount = len(ch)
		}
	}

	// 4. Household request counts (own pending for real accounts; pending_all for owner only)
	if user != nil && user.ID > 0 {
		if err := s.db.ReadMain().QueryRowContext(
			ctx,
			"SELECT COUNT(*) FROM requests WHERE status = 'pending' AND (user_id = ? OR (user_id = 0 AND requested_by = ?))",
			user.ID, user.Username,
		).Scan(&sum.Requests.PendingMine); err != nil {
			sum.Partial = append(sum.Partial, "requests")
		}
		if isOwner {
			var allPending int
			if err := s.db.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM requests WHERE status = 'pending'").Scan(&allPending); err == nil {
				sum.Requests.PendingAll = &allPending
			} else {
				sum.Partial = append(sum.Partial, "requests")
			}
		}
	}

	// 5. Owner-only ops telemetry, modules, queued jobs & recent events (NEVER built for non-owners!)
	if isOwner {
		if recentJobs, err := s.jobs.List(ctx, 50); err == nil {
			for _, j := range recentJobs {
				if j.State == "queued" || j.State == "running" {
					sum.QueuedJobs++
				}
			}
		}
		if evs, err := s.events.ListLatest(ctx, 15); err == nil && evs != nil {
			sum.RecentEvents = evs
		}
		sum.Modules = []map[string]string{
			{"id": "movie_hunt", "name": "Movie Hunt", "group": "Media Hunt", "status": "ready", "description": "Multi-slot movie automation with Plain-English Intent Profiles"},
			{"id": "tv_hunt", "name": "TV Hunt", "group": "Media Hunt", "status": "ready", "description": "Canonical TV & Anime episode tracking with TMDB air-date sync"},
			{"id": "index_master", "name": "Index Master", "group": "Indexers", "status": "ready", "description": "Centralized Newznab/Torznab search with smart circuit-breaker health"},
			{"id": "requests", "name": "Requests", "group": "Discovery", "status": "ready", "description": "Multi-user media requests, approvals & auto-add with quality slots"},
			{"id": "arr_bridge", "name": "Migration Bridge", "group": "Integrations", "status": "ready", "description": "One-click import from latest Radarr v5+, Sonarr v4+, and Prowlarr v1+"},
		}
		sum.Ops = s.buildOpsTelemetry(ctx, &sum.Partial)
	}

	writeJSON(w, http.StatusOK, sum)
}

// The counts name their covering indexes so they are read from the index alone whatever planner
// statistics the database carries.
const movieSlotCountsSQL = `
		SELECT t.id, COUNT(s.id), COALESCE(SUM(CASE WHEN s.status = 'available' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN s.status = 'missing' THEN 1 ELSE 0 END), 0)
		FROM titles t
		LEFT JOIN slots s INDEXED BY idx_slots_title_status ON s.title_id = t.id
		WHERE t.media_type = 'movie'
		GROUP BY t.id`

const seriesEpisodeCountsSQL = `
		SELECT t.id, COALESCE(t.tmdb_id, 0), t.meta_synced_at, COUNT(e.id),
		       COALESCE(SUM(CASE WHEN e.status = 'available' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN e.status = 'grabbed' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN e.status = 'missing' AND (e.air_date = '' OR e.air_date <= ?) THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN e.air_date = '' THEN 1 ELSE 0 END), 0)
		FROM titles t
		LEFT JOIN episodes e INDEXED BY idx_episodes_title_status_air ON e.title_id = t.id
		WHERE t.media_type = 'tv'
		GROUP BY t.id`

func (s *Server) fillLibraryStats(ctx context.Context, allowed map[int64]bool, isOwner bool, out *LibraryStats) error {
	// Movies + slots grouped by title_id
	mRows, err := s.db.ReadMain().QueryContext(ctx, movieSlotCountsSQL)
	if err != nil {
		return err
	}
	for mRows.Next() {
		var tid int64
		var total, avail, miss int
		if err := mRows.Scan(&tid, &total, &avail, &miss); err != nil {
			_ = mRows.Close()
			return err
		}
		if allowed != nil && !allowed[tid] {
			continue
		}
		out.Movies++
		out.MovieSlots += total
		out.MovieSlotsAvailable += avail
		out.MovieSlotsMissing += miss
	}
	if err := mRows.Err(); err != nil {
		_ = mRows.Close()
		return err
	}
	_ = mRows.Close()

	// TV series + episodes grouped by title_id (unaired future episodes do not count as missing).
	today := time.Now().UTC().Format("2006-01-02")
	tRows, err := s.db.ReadMain().QueryContext(ctx, seriesEpisodeCountsSQL, today)
	if err != nil {
		return err
	}
	for tRows.Next() {
		var tid, tmdbID int64
		var syncedAt string
		var total, avail, grab, miss, undated int
		if err := tRows.Scan(&tid, &tmdbID, &syncedAt, &total, &avail, &grab, &miss, &undated); err != nil {
			_ = tRows.Close()
			return err
		}
		if allowed != nil && !allowed[tid] {
			continue
		}
		out.Series++
		out.Episodes += total
		out.EpisodesAvailable += avail
		out.EpisodesGrabbed += grab
		out.EpisodesMissing += miss
		out.EpisodesUndated += undated
		if isOwner && (tmdbID <= 0 || syncedAt == "") {
			out.SeriesUnsynced++
		}
	}
	if err := tRows.Err(); err != nil {
		_ = tRows.Close()
		return err
	}
	_ = tRows.Close()
	return nil
}

func (s *Server) buildOpsTelemetry(ctx context.Context, partial *[]string) *OpsTelemetry {
	ops := &OpsTelemetry{}

	// Storage brake + free disk from worker snapshot + floor from settings
	st := s.worker.Snapshot()
	ops.Storage.BrakeOn = st.LowDiskBrakeOn
	ops.Storage.FreeGB = st.FreeDiskGB
	ops.Storage.FloorGB = 10
	var rawFloor string
	if err := s.db.ReadMain().QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = 'general' AND key = 'disk_floor_gb'").Scan(&rawFloor); err == nil {
		var fl float64
		if json.Unmarshal([]byte(rawFloor), &fl) == nil && fl >= 0 {
			ops.Storage.FloorGB = fl
		}
	}
	// On cold start before the first disk_sweep runs, query live disk free space so Home never shows 0.0 GB LOW.
	if st.LastSweepAt == "" && ops.Storage.FreeGB <= 0 && !ops.Storage.BrakeOn {
		rep := diagnostics.CheckDiskFloor(s.cfg.ConfigDir, "", "", ops.Storage.FloorGB)
		ops.Storage.FreeGB = rep.Config.FreeGB
		ops.Storage.BrakeOn = rep.Config.Below
	}

	// VPN kill-switch cached health (zero network I/O!)
	vpnSum := s.vpnGuard.PublicHealthSummary(ctx)
	ops.VPN.KillSwitchEnabled, _ = vpnSum["kill_switch_enabled"].(bool)
	ops.VPN.Healthy, _ = vpnSum["healthy"].(bool)
	ops.VPN.Status, _ = vpnSum["status"].(string)

	// Auto-import state
	ops.AutoImport.Enabled = s.db.GeneralBool(ctx, "auto_import_enabled", true)
	ops.AutoImport.WorkerPaused = s.worker.IsPaused()

	// Scheduler: missing_hunt status + earliest next enabled task
	if scheds, err := s.scheduler.List(ctx); err == nil {
		for _, sc := range scheds {
			if sc.Enabled && sc.NextRunAt != "" {
				if ops.NextTask.NextRunAt == "" || sc.NextRunAt < ops.NextTask.NextRunAt {
					ops.NextTask.Task = sc.Task
					ops.NextTask.NextRunAt = sc.NextRunAt
				}
			}
			if sc.Task == "missing_hunt" {
				ops.MissingHunt.Enabled = sc.Enabled
				ops.MissingHunt.DryRun = true
				if raw, ok := sc.Payload["dry_run"]; ok {
					if b, ok := raw.(bool); ok {
						ops.MissingHunt.DryRun = b
					}
				}
				ops.MissingHunt.NextRunAt = sc.NextRunAt
				ops.MissingHunt.LastRunAt = sc.LastRunAt
				ops.MissingHunt.LastStatus = sc.LastStatus
				ops.MissingHunt.LastSummary = sc.LastSummary
			}
		}
	} else {
		*partial = append(*partial, "schedules")
	}

	// Active transcodes & downloads (aligned with live downloader queues so Top Bar, Dock badge,
	// and Activity Queue tab always report the exact same count).
	_ = s.db.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM transcode_jobs WHERE state IN ('queued','running')").Scan(&ops.ActiveTranscodes)
	ops.ActiveDownloads, _ = s.activeDownloadsSnapshot(ctx)

	// Indexers, download clients, webhooks, ledger hosts, custom TMDB key flag
	if idxs, err := s.indexers.List(ctx); err == nil {
		ops.Indexers.Total = len(idxs)
		for _, idx := range idxs {
			if idx.HealthStatus == "healthy" {
				ops.Indexers.Healthy++
			}
		}
	}
	if cls, err := s.downloads.ListClients(ctx); err == nil {
		for _, c := range cls {
			if !c.Retired {
				ops.DownloadClients++
			}
		}
	}
	ops.Downloaders = s.downloads.Readiness(ctx)
	_ = s.db.ReadMain().QueryRowContext(ctx, "SELECT COALESCE(SUM(channel_count), 0) FROM iptv_playlists WHERE enabled = 1").Scan(&ops.IPTV.Channels)
	_ = s.db.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM iptv_epg_sources WHERE enabled = 1 AND program_count > 0").Scan(&ops.IPTV.Guides)
	if whs, err := s.webhooks.List(ctx); err == nil {
		ops.Webhooks = len(whs)
	}
	_ = s.db.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM network_ledger").Scan(&ops.LedgerHosts)
	ops.HasCustomTMDBKey = s.meta.HasTMDBKey(ctx)

	return ops
}

// activeDownloadsSnapshot returns the live queue count and aggregate transfer rate in bytes/sec.
// When at least one enabled download client is configured and polled cleanly, the count mirrors
// the live downloader queue (plus any undispatched local rows) so Top Bar, Dock badge, and
// Activity Queue always stay in sync.
func (s *Server) activeDownloadsSnapshot(ctx context.Context) (int, int64) {
	var totalBps int64
	if s.downloads != nil {
		live := s.downloads.SharedLiveView(ctx)
		for _, it := range live.Items {
			if it.SpeedKBps > 0 {
				totalBps += int64(it.SpeedKBps * 1024)
			}
		}
		if len(live.Errors) == 0 {
			if clients, err := s.downloads.ListClients(ctx); err == nil {
				hasEnabled := false
				for _, c := range clients {
					if c.Enabled {
						hasEnabled = true
						break
					}
				}
				if hasEnabled {
					count := len(live.Items)
					if s.db != nil {
						var undispatched int
						_ = s.db.ReadMain().QueryRowContext(ctx,
							"SELECT COUNT(*) FROM downloads WHERE client_id IS NULL AND state IN ('grabbed','downloading','completed','stable','unpacked')",
						).Scan(&undispatched)
						count += undispatched
					}
					return count, totalBps
				}
			}
		}
	}
	var dbCount int
	if s.db != nil {
		_ = s.db.ReadMain().QueryRowContext(ctx,
			"SELECT COUNT(*) FROM downloads WHERE state IN ('grabbed','downloading','completed','stable','unpacked')",
		).Scan(&dbCount)
	}
	return dbCount, totalBps
}
