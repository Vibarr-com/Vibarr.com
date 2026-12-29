package downloads

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vibarr/vibarr/internal/torrent"
)

const MaxSwappedReplacementSearches = 5

var (
	swappedHooksMu sync.RWMutex
	swappedHooks   = map[*Service]func(ctx context.Context, targets []SwappedTarget){}
)

// SetOnSwappedTargets registers an optional callback invoked after a live Queue Guard sweep
// swaps stalled or blocked downloads and AutoSearchReplacement is enabled (bounded to 5 targets).
func (s *Service) SetOnSwappedTargets(fn func(ctx context.Context, targets []SwappedTarget)) {
	if s == nil {
		return
	}
	swappedHooksMu.Lock()
	if fn == nil {
		delete(swappedHooks, s)
	} else {
		swappedHooks[s] = fn
	}
	swappedHooksMu.Unlock()
}

// HasOnSwappedTargets reports whether a replacement-search callback is already registered on s.
func (s *Service) HasOnSwappedTargets() bool {
	if s == nil {
		return false
	}
	swappedHooksMu.RLock()
	fn := swappedHooks[s]
	swappedHooksMu.RUnlock()
	return fn != nil
}

func (s *Service) onSwappedTargets() func(ctx context.Context, targets []SwappedTarget) {
	if s == nil {
		return nil
	}
	swappedHooksMu.RLock()
	fn := swappedHooks[s]
	swappedHooksMu.RUnlock()
	return fn
}

func captureSwappedTargetsTx(ctx context.Context, tx *sql.Tx, clientID int64, externalID string) []SwappedTarget {
	if tx == nil || clientID <= 0 || strings.TrimSpace(externalID) == "" {
		return nil
	}
	rows, err := tx.QueryContext(ctx,
		"SELECT d.title_id, COALESCE(d.episode_id, 0), COALESCE(lower(trim(t.media_type)), 'movie'), COALESCE(t.title, '') "+
			"FROM downloads d LEFT JOIN titles t ON t.id = d.title_id "+
			"WHERE d.client_id = ? AND lower(d.external_id) = lower(?) "+
			"AND d.state NOT IN ('imported', 'failed', 'blocked') AND d.title_id IS NOT NULL AND d.title_id > 0",
		clientID, externalID,
	)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []SwappedTarget
	for rows.Next() {
		var st SwappedTarget
		if rows.Scan(&st.TitleID, &st.EpisodeID, &st.MediaType, &st.Title) == nil && st.TitleID > 0 {
			if st.MediaType != "tv" {
				st.MediaType = "movie"
			}
			out = append(out, st)
		}
	}
	return out
}

func appendUniqueSwappedTargets(dst []SwappedTarget, more ...SwappedTarget) []SwappedTarget {
	if len(more) == 0 {
		return dst
	}
	type key struct {
		titleID   int64
		episodeID int64
	}
	seen := make(map[key]bool, len(dst)+len(more))
	for _, t := range dst {
		seen[key{titleID: t.TitleID, episodeID: t.EpisodeID}] = true
	}
	for _, t := range more {
		if t.TitleID <= 0 {
			continue
		}
		k := key{titleID: t.TitleID, episodeID: t.EpisodeID}
		if !seen[k] {
			seen[k] = true
			dst = append(dst, t)
		}
	}
	return dst
}

// SwaparrConfig holds the unified Queue Guard configuration (Stalled & Swap and Malware Shield). Stored in settings (namespace='swaparr', key='config') for
// zero-migration compatibility with existing installations.
type SwaparrConfig struct {
	Enabled               bool     `json:"enabled"`
	DryRun                bool     `json:"dry_run"` // safe default: true until user opts in to live removals
	MaxStrikes            int      `json:"max_strikes"`
	MaxDownloadMin        int      `json:"max_download_min"`
	MinSpeedKBps          int      `json:"min_speed_kbps"`  // 0 = disabled; strike slow crawlers below this KB/s
	MaxETASeconds         int      `json:"max_eta_seconds"` // 0 = disabled; strike active downloads whose ETA exceeds this limit
	IgnoreAboveGB         int      `json:"ignore_above_gb"`
	IgnoreUsenetQueued    bool     `json:"ignore_usenet_queued"`
	BlocklistOnRemove     bool     `json:"blocklist_on_remove"`
	RemoveFromClient      bool     `json:"remove_from_client"` // remove exhausted stalled items from client
	DeleteFilesOnRemove   bool     `json:"delete_files_on_remove"`
	RemoveFailedImports   bool     `json:"remove_failed_imports"`
	AutoSearchReplacement bool     `json:"auto_search_replacement"`
	MalwareGuardEnabled   bool     `json:"malware_guard_enabled"`
	ExtraBlockedExts      []string `json:"extra_blocked_exts"`
	ProtectCategories     []string `json:"protect_categories"` // e.g. ["private", "keep"]
}

type SwappedTarget struct {
	TitleID   int64  `json:"title_id"`
	EpisodeID int64  `json:"episode_id,omitempty"`
	MediaType string `json:"media_type"`
	Title     string `json:"title,omitempty"`
}

type SwaparrStrike struct {
	ID           int64  `json:"id"`
	ClientID     int64  `json:"client_id"`
	ExternalID   string `json:"external_id"`
	ReleaseTitle string `json:"release_title"`
	Strikes      int    `json:"strikes"`
	LastReason   string `json:"last_reason"`
	Status       string `json:"status"` // watching | dry_run_hit | swapped
	UpdatedAt    string `json:"updated_at"`
}

type SwaparrSweepReport struct {
	Checked        int             `json:"checked"`
	Stalled        int             `json:"stalled"`
	Swapped        int             `json:"swapped"`
	RemovedClient  int             `json:"removed_from_client"`
	FailedCleaned  int             `json:"failed_cleaned"`
	DryRun         bool            `json:"dry_run"`
	Strikes        []SwaparrStrike `json:"strikes"`
	SwappedTargets []SwappedTarget `json:"swapped_targets,omitempty"`
	Errors         []string        `json:"errors,omitempty"`
}

// BuiltinBlockedExtensions returns the sorted list of dangerous executable/script extensions
// automatically rejected by Queue Guard's Malware Shield.
func BuiltinBlockedExtensions() []string {
	out := make([]string, 0, len(BlockedExtensions))
	for ext := range BlockedExtensions {
		out = append(out, ext)
	}
	sort.Strings(out)
	return out
}

func normalizeBlockedExts(exts []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, raw := range exts {
		e := strings.ToLower(strings.TrimSpace(raw))
		if e == "" {
			continue
		}
		if !strings.HasPrefix(e, ".") {
			e = "." + e
		}
		if len(e) > 16 || strings.ContainsAny(e, " /\\:*?\"<>|\r\n") {
			continue
		}
		if !seen[e] {
			seen[e] = true
			out = append(out, e)
		}
	}
	sort.Strings(out)
	return out
}

func normalizeCategories(cats []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, raw := range cats {
		c := strings.TrimSpace(raw)
		if c == "" || len(c) > 64 {
			continue
		}
		low := strings.ToLower(c)
		if !seen[low] {
			seen[low] = true
			out = append(out, c)
		}
	}
	return out
}

func checkMalwareFilename(filename string, cfg SwaparrConfig, includeBuiltinWhenDisabled bool) (bool, string) {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(filename)))
	if ext == "" {
		return false, ""
	}
	if (includeBuiltinWhenDisabled || cfg.MalwareGuardEnabled) && BlockedExtensions[ext] {
		return true, fmt.Sprintf("blocked built-in dangerous extension %s", ext)
	}
	if !cfg.MalwareGuardEnabled {
		return false, ""
	}
	for _, extra := range cfg.ExtraBlockedExts {
		if strings.EqualFold(extra, ext) {
			return true, fmt.Sprintf("blocked by custom Queue Guard extension %s", ext)
		}
	}
	return false, ""
}

// IsBlockedByMalwareGuard checks a filename against built-in blocked extensions PLUS owner-configured extra extensions.
func (s *Service) IsBlockedByMalwareGuard(ctx context.Context, filename string) (bool, string) {
	return checkMalwareFilename(filename, s.GetSwaparrConfig(ctx), true)
}

// MalwareChecker compiles the active Malware Shield policy (built-in dangerous extensions plus
// owner-configured ExtraBlockedExts when MalwareGuardEnabled is active) once per sweep/unpack/import.
func (s *Service) MalwareChecker(ctx context.Context) func(string) bool {
	if s == nil || s.db == nil {
		return IsMalwareFilename
	}
	cfg := s.GetSwaparrConfig(ctx)
	return func(name string) bool {
		blocked, _ := checkMalwareFilename(name, cfg, true)
		return blocked
	}
}

func (s *Service) GetSwaparrConfig(ctx context.Context) SwaparrConfig {
	cfg := SwaparrConfig{
		Enabled:               false,
		DryRun:                true,
		MaxStrikes:            3,
		MaxDownloadMin:        120,
		MinSpeedKBps:          0,
		IgnoreAboveGB:         25,
		IgnoreUsenetQueued:    true,
		BlocklistOnRemove:     true,
		RemoveFromClient:      true,
		DeleteFilesOnRemove:   true,
		RemoveFailedImports:   false,
		AutoSearchReplacement: true,
		MalwareGuardEnabled:   true,
		ExtraBlockedExts:      []string{},
		ProtectCategories:     []string{"private"},
	}
	var raw string
	if err := s.db.ReadMain().QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = 'swaparr' AND key = 'config'").Scan(&raw); err == nil {
		_ = json.Unmarshal([]byte(raw), &cfg)
	}
	if cfg.MaxStrikes < 1 {
		cfg.MaxStrikes = 3
	}
	if cfg.MaxDownloadMin < 5 {
		cfg.MaxDownloadMin = 120
	}
	if cfg.MinSpeedKBps < 0 {
		cfg.MinSpeedKBps = 0
	}
	if cfg.ExtraBlockedExts == nil {
		cfg.ExtraBlockedExts = []string{}
	}
	if cfg.ProtectCategories == nil {
		cfg.ProtectCategories = []string{}
	}
	return cfg
}

func (s *Service) SaveSwaparrConfig(ctx context.Context, cfg SwaparrConfig) (SwaparrConfig, error) {
	if cfg.MaxStrikes < 1 {
		cfg.MaxStrikes = 3
	}
	if cfg.MaxDownloadMin < 5 {
		cfg.MaxDownloadMin = 120
	}
	if cfg.MinSpeedKBps < 0 {
		cfg.MinSpeedKBps = 0
	}
	cfg.ExtraBlockedExts = normalizeBlockedExts(cfg.ExtraBlockedExts)
	cfg.ProtectCategories = normalizeCategories(cfg.ProtectCategories)

	raw, _ := json.Marshal(cfg)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('swaparr', 'config', ?, ?) "+
				"ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at",
			string(raw), now,
		)
		return err
	})
	return cfg, err
}

func (s *Service) ListSwaparrStrikes(ctx context.Context) ([]SwaparrStrike, error) {
	rows, err := s.db.ReadMain().QueryContext(ctx,
		"SELECT id, client_id, external_id, release_title, strikes, last_reason, status, updated_at FROM swaparr_strikes ORDER BY updated_at DESC LIMIT 100")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SwaparrStrike{}
	for rows.Next() {
		var st SwaparrStrike
		if err := rows.Scan(&st.ID, &st.ClientID, &st.ExternalID, &st.ReleaseTitle, &st.Strikes, &st.LastReason, &st.Status, &st.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

func (s *Service) DeleteSwaparrStrike(ctx context.Context, id int64) error {
	return s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var relTitle string
		if err := tx.QueryRowContext(ctx, "SELECT release_title FROM swaparr_strikes WHERE id = ?", id).Scan(&relTitle); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, "DELETE FROM swaparr_strikes WHERE id = ?", id)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return sql.ErrNoRows
		}
		if clean := strings.TrimSpace(relTitle); clean != "" {
			_, _ = tx.ExecContext(ctx,
				"DELETE FROM release_blocklist WHERE lower(release_title) = lower(?) AND reason LIKE 'Queue Guard%'",
				clean,
			)
		}
		return nil
	})
}

type queueOwnership struct {
	clientCats map[int64]string
	tracked    map[string]bool // "clientID:lower(extID)"
}

func (s *Service) loadQueueOwnership(ctx context.Context) (queueOwnership, error) {
	own := queueOwnership{
		clientCats: map[int64]string{},
		tracked:    map[string]bool{},
	}
	clients, err := s.listCreds(ctx)
	if err != nil {
		return own, err
	}
	for _, c := range clients {
		own.clientCats[c.ID] = strings.ToLower(strings.TrimSpace(c.Category))
	}
	rows, err := s.db.ReadMain().QueryContext(ctx, "SELECT client_id, external_id FROM downloads WHERE client_id IS NOT NULL AND external_id != ''")
	if err != nil {
		return own, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int64
		var ext string
		if err := rows.Scan(&cid, &ext); err != nil {
			return own, err
		}
		own.tracked[fmt.Sprintf("%d:%s", cid, strings.ToLower(strings.TrimSpace(ext)))] = true
	}
	if err := rows.Err(); err != nil {
		return own, err
	}
	return own, nil
}

// tracks reports whether Vibarr itself grabbed the download, as opposed to one added by hand.
func (o queueOwnership) tracks(clientID int64, externalID string) bool {
	return o.tracked[fmt.Sprintf("%d:%s", clientID, strings.ToLower(strings.TrimSpace(externalID)))]
}

func (o queueOwnership) owns(clientID int64, externalID, itemCategory string) bool {
	if o.tracks(clientID, externalID) {
		return true
	}
	wantCat := o.clientCats[clientID]
	if wantCat == "" {
		// Client has no configured category filter: never claim uncategorized foreign/manual downloads.
		// Tracked Vibarr downloads are already matched above via o.tracked.
		low := strings.ToLower(strings.TrimSpace(itemCategory))
		return low == "vibarr"
	}
	if strings.TrimSpace(itemCategory) == "" {
		return false
	}
	for _, part := range strings.Split(itemCategory, ",") {
		if strings.EqualFold(strings.TrimSpace(part), wantCat) {
			return true
		}
	}
	return false
}

func hasProtectedCategory(itemCategory string, protected map[string]bool) bool {
	if itemCategory == "" || len(protected) == 0 {
		return false
	}
	for _, part := range strings.Split(itemCategory, ",") {
		if protected[strings.ToLower(strings.TrimSpace(part))] {
			return true
		}
	}
	return false
}

// EvaluateStalled evaluates live queue items against Queue Guard strike & slow-speed thresholds,
// spacing strikes across MaxDownloadMin, protecting non-Vibarr categories and speed-capped clients,
// recording strikes in SQLite, deduplicating blocklist entries, retrying failed client removals,
// and pruning stale rows.
func (s *Service) EvaluateStalled(ctx context.Context, live []LiveQueueItem, pollErrs []string) SwaparrSweepReport {
	return s.evaluateStalledWithLimits(ctx, live, pollErrs, nil)
}

const (
	noSeedsReason     = "no seeds"
	noSeedsMinStrikes = 2
)

// markSeedlessTorrents flags built-in torrents that have the file list but no seeds and no
// incoming data after minAge. It stays quiet unless a tracker or another peer has answered, so a
// lost internet connection is never blamed on the release. Torrents added by hand are left to wait.
func markSeedlessTorrents(live []LiveQueueItem, own queueOwnership, statuses []torrent.TorrentStatus, now time.Time, minAge time.Duration) {
	byHash := make(map[string]torrent.TorrentStatus, len(statuses))
	anyPeers := false
	for _, st := range statuses {
		byHash[strings.ToLower(st.InfoHash)] = st
		anyPeers = anyPeers || st.Peers > 0
	}
	for i := range live {
		item := &live[i]
		if item.Kind != ClientKindVibarrTorrent || item.Stalled || !own.tracks(item.ClientID, item.ExternalID) {
			continue
		}
		st, ok := byHash[strings.ToLower(item.ExternalID)]
		if !ok || st.State != "downloading" || st.VPNBlocked || st.Complete || st.TotalBytes <= 0 ||
			st.Seeds > 0 || st.DownloadRate > 0 || now.Sub(time.Unix(st.AddedAt, 0)) < minAge {
			continue
		}
		trackerAnswered := st.TrackerError == "" && st.TrackerSeeds+st.TrackerPeers > 0
		if !anyPeers && !trackerAnswered {
			continue
		}
		item.Stalled = true
		item.StallReason = fmt.Sprintf("%s, stopped at %.2f%%", noSeedsReason, st.Progress*100)
	}
}

func (s *Service) evaluateStalledWithLimits(ctx context.Context, live []LiveQueueItem, pollErrs []string, clientLimitKBps map[int64]int64) SwaparrSweepReport {
	cfg := s.GetSwaparrConfig(ctx)
	rep := SwaparrSweepReport{Checked: 0, DryRun: cfg.DryRun, Errors: pollErrs}
	nowTime := s.nowUTC()
	now := nowTime.Format(time.RFC3339Nano)
	strikeGap := time.Duration(max(1, cfg.MaxDownloadMin/cfg.MaxStrikes)) * time.Minute
	ownership, err := s.loadQueueOwnership(ctx)
	if err != nil {
		rep.Errors = append(rep.Errors, "load queue ownership: "+RedactError(err))
		return rep
	}
	protected := map[string]bool{}
	for _, cat := range cfg.ProtectCategories {
		protected[strings.ToLower(strings.TrimSpace(cat))] = true
	}

	// Preload watching keys once so healthy items do not trigger N individual SQLite write transactions.
	type strikeKey struct {
		clientID   int64
		externalID string
	}
	watching := map[strikeKey]bool{}
	if rows, err := s.db.ReadMain().QueryContext(ctx, "SELECT client_id, external_id FROM swaparr_strikes WHERE status = 'watching'"); err == nil {
		for rows.Next() {
			var k strikeKey
			if rows.Scan(&k.clientID, &k.externalID) == nil {
				watching[k] = true
			}
		}
		_ = rows.Err()
		_ = rows.Close()
	}

	type removeAction struct {
		clientID   int64
		externalID string
		title      string
		wasRetry   bool
	}
	var toRemove []removeAction
	var toClear []strikeKey

	for _, item := range live {
		// Ownership guard: never strike, blocklist, or delete another app's or manual downloads.
		if !ownership.owns(item.ClientID, item.ExternalID, item.Category) {
			continue
		}
		if hasProtectedCategory(item.Category, protected) {
			continue
		}
		rep.Checked++

		stalled := item.Stalled
		reason := item.StallReason
		isMalware := false

		// Active Malware Shield: immediately catch dangerous executable/script/custom-blocked filenames
		// in live download queues (bypasses IgnoreAboveGB and strike-gap waits so malware is halted fast).
		if cfg.MalwareGuardEnabled {
			if blocked, malReason := checkMalwareFilename(item.Title, cfg, false); blocked {
				stalled = true
				isMalware = true
				reason = "Malware Shield: " + malReason
			}
		}

		// Slow-speed crawler detection: skip paused/unpacking/checking items AND skip when user's
		// configured client Download Speed Limit caps the client at or below MinSpeedKBps.
		throttledBelowFloor := false
		if clientLimitKBps != nil {
			if lim := clientLimitKBps[item.ClientID]; lim > 0 && lim <= int64(cfg.MinSpeedKBps) {
				throttledBelowFloor = true
			}
		}
		if !stalled && !throttledBelowFloor && cfg.MinSpeedKBps > 0 && item.ProgressPct < 99.9 &&
			!item.Paused && item.State != "unpacking" && item.State != "checking" && item.State != "queued" {
			if cfg.IgnoreUsenetQueued && item.Kind == ClientKindVibarrUsenet && item.ProgressPct == 0 {
				// Respect queued Usenet items waiting their turn.
			} else if item.SpeedKBps > 0 && item.SpeedKBps < float64(cfg.MinSpeedKBps) {
				stalled = true
				reason = fmt.Sprintf("slow download (%.0f KB/s < %d KB/s floor)", item.SpeedKBps, cfg.MinSpeedKBps)
			} else if item.SpeedKBps == 0 && item.State == "downloading" && item.RemainingMB > 0 &&
				(item.AddedAt == 0 || nowTime.Unix()-item.AddedAt >= 300) {
				stalled = true
				reason = fmt.Sprintf("zero speed (0 KB/s < %d KB/s floor)", cfg.MinSpeedKBps)
			}
		}

		// High-ETA crawler detection: strike active downloads with unrealistically huge ETAs
		// (exempting paused, unpacking, checking, queued, speed-throttled, unknown/infinite sentinels, and young items < 5m).
		if !stalled && !throttledBelowFloor && cfg.MaxETASeconds > 0 && item.ProgressPct < 99.9 &&
			!item.Paused && item.State == "downloading" && item.ETASeconds > 0 && item.ETASeconds < 8640000 &&
			item.ETASeconds > int64(cfg.MaxETASeconds) &&
			(item.AddedAt == 0 || nowTime.Unix()-item.AddedAt >= 300) {
			stalled = true
			reason = fmt.Sprintf("excessive ETA (%dh > %dh limit)", item.ETASeconds/3600, cfg.MaxETASeconds/3600)
		}

		// Queue recovered items for a single batched clear instead of per-item writes.
		if !stalled {
			// A built-in torrent waiting for its turn has not recovered: its strikes stay.
			if item.Kind == ClientKindVibarrTorrent && item.State == "queued" {
				continue
			}
			k := strikeKey{clientID: item.ClientID, externalID: item.ExternalID}
			if watching[k] {
				toClear = append(toClear, k)
				delete(watching, k)
			}
			continue
		}
		// Never strike finished 100% items (waiting for import), or non-stalled >=99.9% items,
		// or host-side disk-full/permission errors (never blame/blocklist a good release when the local disk is full).
		if item.ProgressPct >= 100 || (!item.Stalled && !isMalware && item.ProgressPct >= 99.9) {
			continue
		}
		if !isMalware && isNonReleaseClientError(reason) {
			continue
		}
		// IgnoreAboveGB protects slow huge downloads (e.g. 60 GB 4K Remuxes), but NEVER shields
		// explicitly errored, password-protected/encrypted, or Malware Shield hits.
		if cfg.IgnoreAboveGB > 0 && item.State != "error" && !isMalware && item.SizeMB >= float64(cfg.IgnoreAboveGB*1024) {
			continue
		}
		rep.Stalled++
		seedless := !isMalware && item.Kind == ClientKindVibarrTorrent && strings.HasPrefix(reason, noSeedsReason)

		shouldRemoveFromClient := false
		isRemoveRetry := false
		txErr := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
			var existingID int64
			var strikes int
			var prevStatus, prevAt, prevReason string
			err := tx.QueryRowContext(ctx,
				"SELECT id, strikes, status, updated_at, last_reason FROM swaparr_strikes WHERE client_id = ? AND external_id = ?",
				item.ClientID, item.ExternalID,
			).Scan(&existingID, &strikes, &prevStatus, &prevAt, &prevReason)
			if err == nil {
				if prevStatus == "swapped" {
					// Already swapped & removed — do not re-insert duplicate blocklist rows.
					return nil
				}
				if prevStatus == "remove_failed" {
					// Retry client removal without creating a duplicate blocklist entry.
					if !cfg.DryRun && cfg.RemoveFromClient {
						shouldRemoveFromClient = true
						isRemoveRetry = true
					}
					return nil
				}
				if prevStatus == "dry_run_hit" {
					if cfg.DryRun {
						// Stop unbounded strike growth while Dry-Run remains enabled.
						return nil
					}
					// Safe transition from Dry-Run -> Live: reset stale dry-run record to 1 fresh strike
					// instead of immediately deleting on the first live tick!
					strikes = 0
				}
				// Enforce strike spacing across MaxDownloadMin so rapid manual sweeps never prematurely swap
				// (Malware Shield hits act immediately without waiting hours across strike gaps).
				if prevStatus == "watching" && seedless && strings.HasPrefix(prevReason, noSeedsReason) && prevReason != reason {
					// The percentage moved since the last strike, so data is still arriving.
					strikes = 0
				} else if prevStatus == "watching" && !isMalware {
					if pt, perr := time.Parse(time.RFC3339Nano, prevAt); perr == nil && nowTime.Sub(pt) < strikeGap {
						return nil
					}
				}
			}
			nextStrikes := 1
			if err == nil {
				nextStrikes = strikes + 1
			}
			if isMalware && nextStrikes < cfg.MaxStrikes {
				nextStrikes = cfg.MaxStrikes
			}
			strikeLimit := cfg.MaxStrikes
			if seedless {
				strikeLimit = max(strikeLimit, noSeedsMinStrikes)
			}
			status := "watching"
			strikeTitle := item.Title
			if nextStrikes >= strikeLimit {
				if cfg.DryRun {
					status = "dry_run_hit"
				} else {
					status = "swapped"
					rep.Swapped++
					if cfg.RemoveFromClient {
						shouldRemoveFromClient = true
					}
					if cfg.BlocklistOnRemove {
						// Prefer canonical release title & media_type from downloads/titles when linked.
						blTitle := item.Title
						blMediaType := "movie"
						var dlTitle, dlType sql.NullString
						_ = tx.QueryRowContext(ctx,
							"SELECT d.release_title, t.media_type FROM downloads d LEFT JOIN titles t ON t.id = d.title_id "+
								"WHERE d.client_id = ? AND lower(d.external_id) = lower(?) ORDER BY d.id DESC LIMIT 1",
							item.ClientID, item.ExternalID,
						).Scan(&dlTitle, &dlType)
						if dlTitle.Valid && strings.TrimSpace(dlTitle.String) != "" {
							blTitle = strings.TrimSpace(dlTitle.String)
						}
						if dlType.Valid && (dlType.String == "movie" || dlType.String == "tv") {
							blMediaType = dlType.String
						}
						strikeTitle = blTitle
						// Deduplicate release_blocklist entries cleanly.
						var dup int
						_ = tx.QueryRowContext(ctx,
							"SELECT COUNT(*) FROM release_blocklist WHERE lower(release_title) = lower(?)",
							blTitle,
						).Scan(&dup)
						if dup == 0 {
							_, _ = tx.ExecContext(ctx,
								"INSERT INTO release_blocklist (release_title, indexer_name, media_type, reason, created_at) VALUES (?, ?, ?, ?, ?)",
								blTitle, item.ClientName, blMediaType, "Queue Guard: "+reason, now,
							)
						}
					}
					// Capture linked download targets before ReleaseGrabbedTargetsByExternalTx resets slots/episodes to 'missing'.
					swappedForItem := captureSwappedTargetsTx(ctx, tx, item.ClientID, item.ExternalID)
					rep.SwappedTargets = appendUniqueSwappedTargets(rep.SwappedTargets, swappedForItem...)
					// Mark matching active Vibarr download failed and reset grabbed slot/episode back to missing.
					ReleaseGrabbedTargetsByExternalTx(ctx, tx, item.ClientID, item.ExternalID, "Queue Guard swapped stalled release: "+reason, now)
				}
			}
			_, err = tx.ExecContext(ctx,
				"INSERT INTO swaparr_strikes (client_id, external_id, release_title, strikes, last_reason, status, updated_at) "+
					"VALUES (?, ?, ?, ?, ?, ?, ?) "+
					"ON CONFLICT(client_id, external_id) DO UPDATE SET release_title = excluded.release_title, strikes = excluded.strikes, last_reason = excluded.last_reason, status = excluded.status, updated_at = excluded.updated_at",
				item.ClientID, item.ExternalID, strikeTitle, nextStrikes, reason, status, now,
			)
			return err
		})
		if txErr != nil {
			// Never remove the download if strike/blocklist state failed to commit.
			rep.Errors = append(rep.Errors, fmt.Sprintf("persist strike %s: %v", item.Title, txErr))
			continue
		}
		if shouldRemoveFromClient {
			toRemove = append(toRemove, removeAction{clientID: item.ClientID, externalID: item.ExternalID, title: item.Title, wasRetry: isRemoveRetry})
		}
	}

	if len(toClear) > 0 {
		_ = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
			for _, k := range toClear {
				_, _ = tx.ExecContext(ctx,
					"DELETE FROM swaparr_strikes WHERE client_id = ? AND external_id = ? AND status = 'watching'",
					k.clientID, k.externalID,
				)
			}
			return nil
		})
	}

	for _, act := range toRemove {
		if err := s.RemoveFromClient(ctx, act.clientID, act.externalID, cfg.DeleteFilesOnRemove); err != nil {
			errMsg := RedactError(err)
			rep.Errors = append(rep.Errors, fmt.Sprintf("remove %s: %s", act.title, errMsg))
			_ = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
				_, uerr := tx.ExecContext(ctx,
					"UPDATE swaparr_strikes SET status = 'remove_failed', last_reason = ?, updated_at = ? WHERE client_id = ? AND external_id = ?",
					"remove failed: "+errMsg, now, act.clientID, act.externalID,
				)
				return uerr
			})
		} else {
			rep.RemovedClient++
			if act.wasRetry {
				_ = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
					_, uerr := tx.ExecContext(ctx,
						"UPDATE swaparr_strikes SET status = 'swapped', updated_at = ? WHERE client_id = ? AND external_id = ?",
						now, act.clientID, act.externalID,
					)
					return uerr
				})
			}
		}
	}

	// Prune stale watching (>24h) and aged swapped/dry_run_hit/remove_failed (>7d) rows so tracker stays clean.
	staleWatchCutoff := nowTime.Add(-24 * time.Hour).Format(time.RFC3339Nano)
	staleDoneCutoff := nowTime.Add(-7 * 24 * time.Hour).Format(time.RFC3339Nano)
	var staleCount int
	_ = s.db.ReadMain().QueryRowContext(ctx,
		"SELECT COUNT(*) FROM swaparr_strikes WHERE (status = 'watching' AND updated_at < ?) OR (status IN ('swapped','dry_run_hit','remove_failed') AND updated_at < ?)",
		staleWatchCutoff, staleDoneCutoff,
	).Scan(&staleCount)
	if staleCount > 0 {
		_ = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx,
				"DELETE FROM swaparr_strikes WHERE (status = 'watching' AND updated_at < ?) OR (status IN ('swapped','dry_run_hit','remove_failed') AND updated_at < ?)",
				staleWatchCutoff, staleDoneCutoff,
			)
			return err
		})
	}

	rep.Strikes, _ = s.ListSwaparrStrikes(ctx)
	if !cfg.DryRun && cfg.AutoSearchReplacement && len(rep.SwappedTargets) > 0 {
		if fn := s.onSwappedTargets(); fn != nil {
			capped := rep.SwappedTargets
			if len(capped) > MaxSwappedReplacementSearches {
				capped = capped[:MaxSwappedReplacementSearches]
			}
			fn(ctx, append([]SwappedTarget(nil), capped...))
		}
	}
	return rep
}

// isLocalStorageOrPermissionError detects host-side disk-full / read-only / permission errors
// reported by the built-in downloaders (for example "No space left on device" or the Low-Disk Safety
// Brake) so Queue Guard never falsely strikes, deletes, or
// permanently blocklists a healthy release.
func isLocalStorageOrPermissionError(msg string) bool {
	low := strings.ToLower(strings.TrimSpace(msg))
	if low == "" {
		return false
	}
	for _, tok := range []string{
		"no space left",
		"disk full",
		"drive is full",
		"enospc",
		"low-disk safety brake",
		"disk write error",
		"unable to open staging file",
		"not enough space",
		"not enough disk space",
		"insufficient disk space",
		"insufficient space",
		"out of disk space",
		"permission denied",
		"access is denied",
		"read-only file system",
		"read-only filesystem",
		"cannot create directory",
	} {
		if strings.Contains(low, tok) {
			return true
		}
	}
	return false
}

// isNonReleaseClientError detects local storage/permission errors OR Usenet provider credential /
// connection-limit misconfigurations so Queue Guard never permanently blocklists a healthy release
// when the fault is on the user's host or provider settings.
func isNonReleaseClientError(msg string) bool {
	if isLocalStorageOrPermissionError(msg) {
		return true
	}
	low := strings.ToLower(strings.TrimSpace(msg))
	if low == "" {
		return false
	}
	for _, tok := range []string{
		"usenet authentication failed",
		"connection limit reached",
		"too many connections",
	} {
		if strings.Contains(low, tok) {
			return true
		}
	}
	return false
}

// EvaluateFailedImports sweeps failed client jobs (corrupted PAR2, failed unpack, encrypted NZBs)
// owned by Vibarr when RemoveFailedImports is enabled, optionally blocklisting and removing them.
func (s *Service) EvaluateFailedImports(ctx context.Context, completed []CompletedDownload) (cleaned int, errs []string) {
	cfg := s.GetSwaparrConfig(ctx)
	if !cfg.RemoveFailedImports {
		return 0, nil
	}
	ownership, err := s.loadQueueOwnership(ctx)
	if err != nil {
		return 0, []string{"load queue ownership: " + RedactError(err)}
	}
	protected := map[string]bool{}
	for _, cat := range cfg.ProtectCategories {
		protected[strings.ToLower(strings.TrimSpace(cat))] = true
	}
	now := s.nowUTC().Format(time.RFC3339Nano)

	for _, c := range completed {
		if !c.Failed || strings.TrimSpace(c.ExternalID) == "" {
			continue
		}
		if hasProtectedCategory(c.Category, protected) {
			continue
		}
		if c.LocalFault || isNonReleaseClientError(c.FailReason) {
			continue
		}
		// CompletedDownload doesn't always carry category, so require tracked Vibarr download row
		// OR client-level Vibarr category match (never delete untracked Sonarr/Radarr failures!).
		if !ownership.tracked[fmt.Sprintf("%d:%s", c.ClientID, strings.ToLower(strings.TrimSpace(c.ExternalID)))] {
			continue
		}
		if cfg.DryRun {
			cleaned++
			continue
		}
		reason := strings.TrimSpace(c.FailReason)
		if reason == "" {
			reason = "failed download/unpack"
		}
		if werr := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
			if cfg.BlocklistOnRemove && strings.TrimSpace(c.Name) != "" {
				blTitle := strings.TrimSpace(c.Name)
				blMediaType := "movie"
				var dlTitle, dlType sql.NullString
				_ = tx.QueryRowContext(ctx,
					"SELECT d.release_title, t.media_type FROM downloads d LEFT JOIN titles t ON t.id = d.title_id "+
						"WHERE d.client_id = ? AND lower(d.external_id) = lower(?) ORDER BY d.id DESC LIMIT 1",
					c.ClientID, c.ExternalID,
				).Scan(&dlTitle, &dlType)
				if dlTitle.Valid && strings.TrimSpace(dlTitle.String) != "" {
					blTitle = strings.TrimSpace(dlTitle.String)
				}
				if dlType.Valid && (dlType.String == "movie" || dlType.String == "tv") {
					blMediaType = dlType.String
				}
				var dup int
				_ = tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM release_blocklist WHERE lower(release_title) = lower(?)", blTitle).Scan(&dup)
				if dup == 0 {
					_, _ = tx.ExecContext(ctx,
						"INSERT INTO release_blocklist (release_title, indexer_name, media_type, reason, created_at) VALUES (?, ?, ?, ?, ?)",
						blTitle, c.ClientName, blMediaType, "Queue Guard (failed unpack/import): "+reason, now,
					)
				}
			}
			ReleaseGrabbedTargetsByExternalTx(ctx, tx, c.ClientID, c.ExternalID, "Queue Guard cleaned failed job: "+reason, now)
			return nil
		}); werr != nil {
			errs = append(errs, fmt.Sprintf("failed-import db update %s: %s", c.Name, RedactError(werr)))
			continue
		}
		if err := s.RemoveFromClient(ctx, c.ClientID, c.ExternalID, cfg.DeleteFilesOnRemove); err != nil {
			errs = append(errs, fmt.Sprintf("failed-import cleanup %s: %s", c.Name, RedactError(err)))
		} else {
			cleaned++
		}
	}
	return cleaned, errs
}

func (s *Service) RunSwaparrSweep(ctx context.Context) SwaparrSweepReport {
	cfg := s.GetSwaparrConfig(ctx)
	live, errs := s.PollLiveQueues(ctx)
	for _, item := range live {
		if item.Kind == ClientKindVibarrTorrent {
			// A failed read marks nothing here, and the evaluation below reports the error.
			if own, err := s.loadQueueOwnership(ctx); err == nil {
				markSeedlessTorrents(live, own, s.BuiltInTorrent(ctx).List(), s.nowUTC(), time.Duration(cfg.MaxDownloadMin)*time.Minute)
			}
			break
		}
	}

	// Read client speed limits when MinSpeedKBps is configured so throttled clients are never falsely struck.
	var limitMap map[int64]int64
	if cfg.MinSpeedKBps > 0 {
		limitMap = map[int64]int64{}
		for _, cl := range s.PollClientSpeedLimits(ctx) {
			if cl.Error == "" && cl.LimitKBps > 0 {
				limitMap[cl.ClientID] = cl.LimitKBps
			}
		}
	}

	rep := s.evaluateStalledWithLimits(ctx, live, errs, limitMap)
	if cfg.RemoveFailedImports {
		comp, cerrs := s.PollCompleted(ctx)
		rep.Errors = append(rep.Errors, cerrs...)
		fc, ferrs := s.EvaluateFailedImports(ctx, comp)
		rep.FailedCleaned = fc
		rep.Errors = append(rep.Errors, ferrs...)
	}
	return rep
}
