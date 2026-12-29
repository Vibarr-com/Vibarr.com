package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/cleanup"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/diagnostics"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/media"
	"github.com/vibarr/vibarr/internal/scanner"
)

// registerStatusTool registers the system status summary.
func (h *Handler) registerStatusTool() {
	emptySchema := emptyObjectSchema()

	// 1. system_status (alias vibarr_status)
	h.register(toolSpec{
		Name:       "system_status",
		Aliases:    []string{"vibarr_status"},
		Desc:       "Get Vibarr version, library counts, worker status, free disk space, and VPN kill-switch health summary.",
		Schema:     emptySchema,
		Scope:      auth.ScopeRead,
		ReadOnly:   true,
		Idempotent: true,
		Run: func(ctx context.Context, u *auth.User, _ json.RawMessage) (any, error) {
			var movieCount, tvCount, jobCount int
			allowed := h.visibleIDs(ctx, u)
			if h.deps.DB != nil {
				if allowed == nil {
					_ = h.deps.DB.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM titles WHERE media_type = 'movie'").Scan(&movieCount)
					_ = h.deps.DB.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM titles WHERE media_type = 'tv'").Scan(&tvCount)
				} else if len(allowed) > 0 {
					rows, err := h.deps.DB.Main.QueryContext(ctx, "SELECT id, media_type FROM titles WHERE media_type IN ('movie','tv')")
					if err == nil {
						for rows.Next() {
							var id int64
							var mt string
							if rows.Scan(&id, &mt) == nil && allowed[id] {
								if mt == "movie" {
									movieCount++
								} else if mt == "tv" {
									tvCount++
								}
							}
						}
						_ = rows.Close()
					}
				}
				if hasOwnerPrivilege(u) {
					_ = h.deps.DB.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM jobs WHERE state IN ('queued','running')").Scan(&jobCount)
				}
			}
			out := map[string]any{
				"app":         "Vibarr",
				"version":     config.Version,
				"movie_count": movieCount,
				"tv_count":    tvCount,
				"active_jobs": jobCount,
			}
			if h.deps.Worker != nil {
				st := h.deps.Worker.Snapshot()
				out["worker_running"] = st.Running
				out["low_disk_brake_on"] = st.LowDiskBrakeOn
				out["free_disk_gb"] = st.FreeDiskGB
			} else if h.deps.Cfg != nil {
				if gb, err := diagnostics.FreeSpaceGB(h.deps.Cfg.ConfigDir); err == nil {
					out["free_disk_gb"] = gb
				}
			}
			if h.deps.VPNGuard != nil {
				out["vpn"] = h.deps.VPNGuard.PublicHealthSummary(ctx)
			}
			if hasOwnerPrivilege(u) {
				if h.deps.MediaDir != nil {
					out["media_dir"] = h.deps.MediaDir(ctx)
				}
				if h.deps.VPNGuard != nil {
					vcfg := h.deps.VPNGuard.GetConfig(ctx)
					out["vpn_control_url"] = vcfg.GluetunControlURL
					out["vpn_public_ip"] = vcfg.LastPublicIP
				}
			}
			return out, nil
		},
	})
}

// registerSystemReadTools registers owner-only schedule, cleanup, indexer, job and health inspection tools.
func (h *Handler) registerSystemReadTools() {
	emptySchema := emptyObjectSchema()

	// 9. schedules_list (owner-only read)
	h.register(toolSpec{
		Name:       "schedules_list",
		Desc:       "List all persistent Vibarr background schedules, last run status, and next run times (owner-only).",
		Schema:     emptySchema,
		Scope:      auth.ScopeRead,
		OwnerOnly:  true,
		ReadOnly:   true,
		Idempotent: true,
		Untrusted:  []string{"last_error", "last_summary"},
		Run: func(ctx context.Context, _ *auth.User, _ json.RawMessage) (any, error) {
			if h.deps.Scheduler == nil {
				return map[string]any{"schedules": []any{}}, nil
			}
			list, err := h.deps.Scheduler.List(ctx)
			if err != nil {
				return nil, err
			}
			return map[string]any{"schedules": list}, nil
		},
	})

	// 10. transcodes_list (owner-only read)
	h.register(toolSpec{
		Name:       "transcodes_list",
		Desc:       "List detected hardware video encoders and active/recent FFmpeg transcode jobs (owner-only).",
		Schema:     emptySchema,
		Scope:      auth.ScopeRead,
		OwnerOnly:  true,
		ReadOnly:   true,
		Idempotent: true,
		Untrusted:  []string{"rel_path", "output_rel_path", "error"},
		Run: func(ctx context.Context, _ *auth.User, _ json.RawMessage) (any, error) {
			hw := media.DetectHardware(ctx)
			var jobsList []media.TranscodeJob
			if h.deps.Transcodes != nil {
				jobsList, _ = h.deps.Transcodes.List(ctx, 25)
			}
			if jobsList == nil {
				jobsList = []media.TranscodeJob{}
			}
			return map[string]any{
				"hardware": hw,
				"jobs":     jobsList,
			}, nil
		},
	})

	// 11. cleanup_rules_list (owner-only read)
	h.register(toolSpec{
		Name:       "cleanup_rules_list",
		Desc:       "List configured Smart Storage Cleanup rules and their dry-run / protection settings (owner-only).",
		Schema:     emptySchema,
		Scope:      auth.ScopeRead,
		OwnerOnly:  true,
		ReadOnly:   true,
		Idempotent: true,
		Run: func(ctx context.Context, _ *auth.User, _ json.RawMessage) (any, error) {
			if h.deps.Cleanup == nil {
				return map[string]any{"rules": []any{}}, nil
			}
			rules, err := h.deps.Cleanup.ListRules(ctx)
			if err != nil {
				return nil, err
			}
			return map[string]any{"rules": rules}, nil
		},
	})

	// 12. cleanup_preview (owner-only read — STRICTLY dry-run preview, NEVER deletes!)
	h.register(toolSpec{
		Name: "cleanup_preview",
		Desc: "Run a read-only dry-run preview of a Smart Storage Cleanup rule without deleting any files (owner-only).",
		Schema: map[string]any{
			"type":     "object",
			"required": []string{"rule_id"},
			"properties": map[string]any{
				"rule_id": map[string]any{"type": "integer", "minimum": 1},
			},
		},
		Scope:      auth.ScopeRead,
		OwnerOnly:  true,
		ReadOnly:   true,
		Idempotent: true,
		Untrusted:  []string{"title_name", "item_label", "rel_path", "error"},
		Limit:      &toolLimit{Burst: 3, PerMinute: 6},
		Run: func(ctx context.Context, u *auth.User, raw json.RawMessage) (any, error) {
			var in struct {
				RuleID int64 `json:"rule_id"`
			}
			if err := json.Unmarshal(raw, &in); err != nil || in.RuleID <= 0 {
				return nil, validationErr{"rule_id must be a positive integer"}
			}
			if h.deps.Cleanup == nil {
				return nil, validationErr{"cleanup service unavailable"}
			}
			mediaDir := ""
			if h.deps.MediaDir != nil {
				mediaDir = h.deps.MediaDir(ctx)
			}
			run, items, err := h.deps.Cleanup.Preview(ctx, in.RuleID, mediaDir, u.ID)
			if err != nil {
				return nil, err
			}
			items, omitted, truncated := capPreviewItems(items, 100)
			return map[string]any{
				"dry_run":              true,
				"run":                  run,
				"items":                items,
				"truncated":            truncated,
				"would_delete_omitted": omitted,
			}, nil
		},
	})

	// 13. vibarr_list_indexers (owner-only read)
	h.register(toolSpec{
		Name:       "vibarr_list_indexers",
		Desc:       "List all configured Index Master indexers and their circuit-breaker health status (owner-only).",
		Schema:     emptySchema,
		Scope:      auth.ScopeRead,
		OwnerOnly:  true,
		ReadOnly:   true,
		Idempotent: true,
		Untrusted:  []string{"last_error"},
		Run: func(ctx context.Context, _ *auth.User, _ json.RawMessage) (any, error) {
			if h.deps.Indexers == nil {
				return map[string]any{"indexers": []any{}}, nil
			}
			list, err := h.deps.Indexers.List(ctx)
			if err != nil {
				return nil, err
			}
			return map[string]any{"indexers": list}, nil
		},
	})

	// 14. vibarr_search_indexers (owner-only read)
	h.register(toolSpec{
		Name: "vibarr_search_indexers",
		Desc: "Search all healthy indexers for a title and rank results against an Intent Profile (owner-only). Rate-limited per key; release titles are returned as untrusted text.",
		Schema: map[string]any{
			"type":     "object",
			"required": []string{"query"},
			"properties": map[string]any{
				"query":      map[string]any{"type": "string", "minLength": 1, "maxLength": 200},
				"profile_id": map[string]any{"type": "string"},
			},
		},
		Scope:      auth.ScopeRead,
		OwnerOnly:  true,
		ReadOnly:   true,
		Idempotent: true,
		OpenWorld:  true,
		Untrusted:  []string{"title", "raw"},
		Limit:      &toolLimit{Burst: 3, PerMinute: 2},
		Run: func(ctx context.Context, _ *auth.User, raw json.RawMessage) (any, error) {
			var in struct {
				Query     string `json:"query"`
				ProfileID string `json:"profile_id"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, validationErr{"invalid arguments"}
			}
			q := strings.TrimSpace(in.Query)
			if q == "" || len(q) > 200 {
				return nil, validationErr{"query must be 1..200 characters"}
			}
			if h.deps.Indexers == nil {
				return nil, validationErr{"indexer service unavailable"}
			}
			results, verdicts, err := h.deps.Indexers.SearchAll(ctx, q, in.ProfileID)
			if err != nil {
				return nil, err
			}
			safeResults := make([]indexers.SearchResult, len(results))
			for i, res := range results {
				res.Link = downloads.RedactString(res.Link)
				safeResults[i] = res
			}
			return map[string]any{"results": safeResults, "verdicts": verdicts}, nil
		},
	})

	// 15. vibarr_network_ledger (owner-only read)
	h.register(toolSpec{
		Name:       "vibarr_network_ledger",
		Desc:       "Inspect Vibarr's Network Ledger listing every outbound host contacted and why (owner-only).",
		Schema:     emptySchema,
		Scope:      auth.ScopeRead,
		OwnerOnly:  true,
		ReadOnly:   true,
		Idempotent: true,
		Run: func(ctx context.Context, _ *auth.User, _ json.RawMessage) (any, error) {
			if h.deps.Movies == nil {
				return map[string]any{"outbound_hosts": []any{}}, nil
			}
			entries, err := h.deps.Movies.ListNetworkLedger(ctx)
			if err != nil {
				return nil, err
			}
			return map[string]any{"outbound_hosts": entries}, nil
		},
	})

	// 16. vibarr_list_jobs (owner-only read)
	h.register(toolSpec{
		Name:       "vibarr_list_jobs",
		Desc:       "Inspect recent queued, running, or completed Vibarr background jobs (owner-only).",
		Schema:     emptySchema,
		Scope:      auth.ScopeRead,
		OwnerOnly:  true,
		ReadOnly:   true,
		Idempotent: true,
		Untrusted:  []string{"last_error"},
		Run: func(ctx context.Context, _ *auth.User, _ json.RawMessage) (any, error) {
			if h.deps.Jobs == nil {
				return map[string]any{"jobs": []any{}}, nil
			}
			jList, err := h.deps.Jobs.List(ctx, 30)
			if err != nil {
				return nil, err
			}
			return map[string]any{"jobs": jList}, nil
		},
	})

	// 16b. system_doctor (owner-only read: Doctor health checks + runtime memory stats)
	h.register(toolSpec{
		Name:       "system_doctor",
		Desc:       "Run the read-only Vibarr Doctor health checks (database, disk, folders, SQLite WAL) and report live runtime memory and goroutine stats (owner-only).",
		Schema:     emptySchema,
		Scope:      auth.ScopeRead,
		OwnerOnly:  true,
		ReadOnly:   true,
		Idempotent: true,
		Run: func(ctx context.Context, _ *auth.User, _ json.RawMessage) (any, error) {
			mem := diagnostics.ReadRuntimeMemory()
			out := map[string]any{"memory": map[string]any{
				"alloc_mb":   mem.AllocMB,
				"sys_mb":     mem.SysMB,
				"limit_mb":   mem.LimitMB,
				"goroutines": mem.Goroutines,
			}}
			if h.deps.Doctor != nil {
				out["doctor"] = h.deps.Doctor(ctx)
			}
			return out, nil
		},
	})
}

// registerSystemWriteTools registers owner-only dry-run scans, safe schedule runs and backups.
func (h *Handler) registerSystemWriteTools() {
	emptySchema := emptyObjectSchema()

	// 19. scanner_scan (owner + mcp:write; strictly dry-run scan, NEVER imports!)
	h.register(toolSpec{
		Name: "scanner_scan",
		Desc: "Dry-run scan every configured library folder (or one, by root_id) for unimported movies/episodes without modifying the database (owner + mcp:write).",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"root_id":          map[string]any{"type": "string", "maxLength": 80, "description": "Limit the scan to one library folder; omit to scan all."},
				"sub_path":         map[string]any{"type": "string", "maxLength": 1024},
				"include_creators": map[string]any{"type": "boolean"},
				"max_files":        map[string]any{"type": "integer", "minimum": 1, "maximum": 500, "description": "Most new files to list; at most 100 are returned."},
			},
		},
		Scope:      auth.ScopeMCPWrite,
		OwnerOnly:  true,
		ReadOnly:   true,
		Idempotent: true,
		Untrusted:  []string{"rel_path", "title", "alt_titles", "edition", "raw", "overview", "error"},
		Limit:      &toolLimit{Burst: 3, PerMinute: 6},
		Run: func(ctx context.Context, _ *auth.User, raw json.RawMessage) (any, error) {
			var in struct {
				RootID          string `json:"root_id"`
				SubPath         string `json:"sub_path"`
				IncludeCreators bool   `json:"include_creators"`
				MaxFiles        int    `json:"max_files"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, validationErr{"invalid arguments"}
			}
			if len(in.SubPath) > 1024 || len(in.RootID) > 80 {
				return nil, validationErr{"argument too long"}
			}
			if in.MaxFiles <= 0 || in.MaxFiles > 500 {
				in.MaxFiles = 200
			}
			roots, mainID := h.scanRoots(ctx)
			if id := strings.TrimSpace(in.RootID); id != "" {
				var picked []LibraryRoot
				for _, r := range roots {
					if r.ID == id {
						picked = append(picked, r)
					}
				}
				if len(picked) == 0 {
					return nil, validationErr{"unknown root_id"}
				}
				roots = picked
			}
			if h.deps.TryLockScan != nil {
				if !h.deps.TryLockScan() {
					return nil, validationErr{"a media scan is already running"}
				}
				defer h.deps.UnlockScan()
			}

			type rootCandidate struct {
				scanner.Candidate
				RootID string `json:"root_id,omitempty"`
			}
			type rootReport struct {
				RootID     string            `json:"root_id,omitempty"`
				Label      string            `json:"label,omitempty"`
				Path       string            `json:"path"`
				Stats      scanner.WalkStats `json:"stats"`
				Candidates int               `json:"candidates"`
				Error      string            `json:"error,omitempty"`
			}
			var (
				all      []rootCandidate
				total    scanner.WalkStats
				reports  []rootReport
				firstErr error
				scanned  int
				cut      bool
			)
			limit := min(in.MaxFiles, 100)
			for _, root := range roots {
				rep := rootReport{RootID: root.ID, Label: root.Label, Path: root.Path}
				cands, stats, err := scanner.Walk(ctx, root.Path, scanner.WalkOptions{
					SubPath:         in.SubPath,
					IncludeCreators: in.IncludeCreators,
					MaxFiles:        20000,
				})
				if err != nil {
					if firstErr == nil {
						firstErr = err
					}
					rep.Error = err.Error()
					reports = append(reports, rep)
					continue
				}
				scanned++
				if h.deps.DB != nil {
					target := scanner.RootTarget{}
					if root.ID != "" {
						target = scanner.RootTarget{ID: root.ID, MainID: mainID}
					}
					existing := scanner.QueryExistingPathsIn(ctx, h.deps.DB, target)
					fresh := cands[:0]
					for _, c := range cands {
						if existing[scanner.PathKey(c.RelPath)] {
							stats.AlreadyImported++
							continue
						}
						fresh = append(fresh, c)
					}
					cands = fresh
				}
				addWalkStats(&total, stats)
				rep.Stats = stats
				rep.Candidates = len(cands)
				reports = append(reports, rep)
				if room := limit - len(all); len(cands) > room {
					cands = cands[:room]
					cut = true
				}
				// Always offline by default in MCP so scans are fast and zero-network.
				scanner.MatchCandidates(ctx, cands, nil, true)
				for _, c := range cands {
					all = append(all, rootCandidate{Candidate: c, RootID: root.ID})
				}
			}
			if scanned == 0 && firstErr != nil {
				return nil, validationErr{firstErr.Error()}
			}
			if all == nil {
				all = []rootCandidate{}
			}
			mainPath := ""
			for _, r := range roots {
				if r.IsMain {
					mainPath = r.Path
				}
			}
			return map[string]any{
				"dry_run":              true,
				"media_dir":            mainPath,
				"roots":                reports,
				"stats":                total,
				"candidates":           all,
				"candidates_truncated": cut,
			}, nil
		},
	})

	// 20. schedule_run_now (owner + mcp:write; strict allowlist of safe schedules)
	h.register(toolSpec{
		Name: "schedule_run_now",
		Desc: "Trigger one safe built-in schedule immediately (allowlisted: disk_sweep, swaparr_sweep, verified_backup; owner + mcp:write).",
		Schema: map[string]any{
			"type":     "object",
			"required": []string{"task"},
			"properties": map[string]any{
				"task": map[string]any{"type": "string", "enum": []string{"disk_sweep", "swaparr_sweep", "verified_backup"}},
			},
		},
		Scope:       auth.ScopeMCPWrite,
		OwnerOnly:   true,
		Destructive: true,
		Run: func(ctx context.Context, _ *auth.User, raw json.RawMessage) (any, error) {
			var in struct {
				Task string `json:"task"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, validationErr{"invalid arguments"}
			}
			task := strings.TrimSpace(in.Task)
			if !SafeScheduleTasks[task] {
				return nil, validationErr{"task not allowed over MCP (only disk_sweep, swaparr_sweep, verified_backup are permitted)"}
			}
			if h.deps.Scheduler == nil {
				return nil, validationErr{"scheduler unavailable"}
			}
			var (
				claimedBackup bool
				claimedAt     time.Time
				prevBackupAt  time.Time
			)
			restoreBackupCooldown := func() {
				if !claimedBackup {
					return
				}
				h.backupMu.Lock()
				if h.lastBackupAt.Equal(claimedAt) {
					h.lastBackupAt = prevBackupAt
				}
				h.backupMu.Unlock()
			}
			if task == "verified_backup" {
				// Share the same 10-minute backup cooldown as backup_create so rapid MCP calls can never rotate out good daily backups.
				h.backupMu.Lock()
				now := h.now()
				if !h.lastBackupAt.IsZero() && now.Sub(h.lastBackupAt) < backupRateLimitEvery {
					wait := (backupRateLimitEvery - now.Sub(h.lastBackupAt)).Round(time.Second)
					h.backupMu.Unlock()
					return nil, validationErr{fmt.Sprintf("backup rate limit active — retry in %s", wait)}
				}
				prevBackupAt = h.lastBackupAt
				claimedAt = now
				claimedBackup = true
				h.lastBackupAt = now
				h.backupMu.Unlock()
			}
			list, err := h.deps.Scheduler.List(ctx)
			if err != nil {
				restoreBackupCooldown()
				return nil, err
			}
			for _, sc := range list {
				if sc.Task == task {
					if err := h.deps.Scheduler.RunNow(ctx, sc.ID); err != nil {
						restoreBackupCooldown()
						return nil, err
					}
					return map[string]any{"triggered": true, "task": task, "schedule_id": sc.ID}, nil
				}
			}
			restoreBackupCooldown()
			return nil, validationErr{"schedule not found: " + task}
		},
	})

	// 21. backup_create (owner + mcp:write; rate-limited 1 per 10 minutes)
	h.register(toolSpec{
		Name:        "backup_create",
		Desc:        "Create an integrity-verified local SQLite backup snapshot; older backups rotate out (rate-limited to once per 10 minutes; owner + mcp:write).",
		Schema:      emptySchema,
		Scope:       auth.ScopeMCPWrite,
		OwnerOnly:   true,
		Destructive: true,
		Run: func(ctx context.Context, _ *auth.User, _ json.RawMessage) (any, error) {
			if h.deps.DB == nil || h.deps.Cfg == nil {
				return nil, validationErr{"backup service unavailable"}
			}
			h.backupMu.Lock()
			now := h.now()
			if !h.lastBackupAt.IsZero() && now.Sub(h.lastBackupAt) < backupRateLimitEvery {
				wait := (backupRateLimitEvery - now.Sub(h.lastBackupAt)).Round(time.Second)
				h.backupMu.Unlock()
				return nil, validationErr{fmt.Sprintf("backup rate limit active — retry in %s", wait)}
			}
			prevBackupAt := h.lastBackupAt
			h.lastBackupAt = now
			h.backupMu.Unlock()

			filename, size, err := h.deps.DB.CreateVerifiedBackup(ctx, h.deps.Cfg.BackupsDir(), "mcp")
			if err != nil {
				h.backupMu.Lock()
				if h.lastBackupAt.Equal(now) {
					h.lastBackupAt = prevBackupAt
				}
				h.backupMu.Unlock()
				return nil, err
			}
			if h.deps.Events != nil {
				_, _ = h.deps.Events.Publish(ctx, "system.backup_created", map[string]any{"filename": filename, "via": "mcp"}, "backup", filename)
			}
			return map[string]any{"filename": filename, "size_bytes": size}, nil
		},
	})
}

// LibraryRoot is one configured library folder as seen by MCP tools.
type LibraryRoot struct {
	ID     string
	Label  string
	Path   string
	IsMain bool
}

// scanRoots lists the library folders to scan and the main folder's ID. Without a LibraryRoots
// hook it falls back to the single configured media folder.
func (h *Handler) scanRoots(ctx context.Context) ([]LibraryRoot, string) {
	if h.deps.LibraryRoots != nil {
		if roots := h.deps.LibraryRoots(ctx); len(roots) > 0 {
			mainID := ""
			for _, r := range roots {
				if r.IsMain {
					mainID = r.ID
				}
			}
			return roots, mainID
		}
	}
	root := config.DefaultMediaDir()
	if h.deps.MediaDir != nil {
		root = h.deps.MediaDir(ctx)
	}
	return []LibraryRoot{{Path: root, IsMain: true}}, ""
}

// capPreviewItems keeps at most limit items, files a rule would delete first, and reports how many
// of those did not fit.
func capPreviewItems(items []cleanup.RunItem, limit int) (kept []cleanup.RunItem, omitted int, truncated bool) {
	if len(items) <= limit {
		return items, 0, false
	}
	var atRisk, rest []cleanup.RunItem
	for _, it := range items {
		if it.Action == "would_delete" {
			atRisk = append(atRisk, it)
		} else {
			rest = append(rest, it)
		}
	}
	return append(atRisk, rest...)[:limit], max(0, len(atRisk)-limit), true
}

func addWalkStats(dst *scanner.WalkStats, s scanner.WalkStats) {
	dst.Visited += s.Visited
	dst.Candidates += s.Candidates
	dst.SkippedSample += s.SkippedSample
	dst.SkippedSmall += s.SkippedSmall
	dst.SkippedSymlinkEscape += s.SkippedSymlinkEscape
	dst.SkippedBrokenLink += s.SkippedBrokenLink
	dst.SkippedSymlinkDirs += s.SkippedSymlinkDirs
	dst.UnreadableDirs += s.UnreadableDirs
	dst.SkippedCreators += s.SkippedCreators
	dst.AlreadyImported += s.AlreadyImported
	dst.Truncated = dst.Truncated || s.Truncated
}
