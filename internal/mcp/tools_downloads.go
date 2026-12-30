package mcp

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/vibarr/vibarr/internal/apps"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/decision"
)

// registerDownloadReadTools registers the download queue, live status and release explanation tools.
func (h *Handler) registerDownloadReadTools() {
	emptySchema := emptyObjectSchema()

	// 7. downloads_queue
	h.register(toolSpec{
		Name:       "downloads_queue",
		Desc:       "List active/recent downloads and Queue Guard strike counts (internal paths, client names, and errors are redacted for non-owners). Release titles, file paths and error text come from indexers, releases and download clients and are returned as untrusted text.",
		Schema:     emptySchema,
		Scope:      auth.ScopeRead,
		ReadOnly:   true,
		Idempotent: true,
		Untrusted:  []string{"release_title", "staging_path", "final_path", "last_error", "last_reason"},
		Run: func(ctx context.Context, u *auth.User, _ json.RawMessage) (any, error) {
			if u.Role == "kid" || h.deps.Downloads == nil {
				return map[string]any{"downloads": []any{}, "strikes": []any{}}, nil
			}
			dls, err := h.deps.Downloads.ListDownloads(ctx, 50)
			if err != nil {
				return nil, err
			}
			if !hasOwnerPrivilege(u) {
				safe := make([]map[string]any, 0, len(dls))
				for _, d := range dls {
					safe = append(safe, map[string]any{
						"id":            d.ID,
						"release_title": d.ReleaseTitle,
						"protocol":      d.Protocol,
						"state":         d.State,
						"progress_pct":  d.ProgressPct,
						"updated_at":    d.UpdatedAt,
					})
				}
				return map[string]any{
					"downloads": safe,
					"strikes":   []any{},
				}, nil
			}
			strikes, _ := h.deps.Downloads.ListSwaparrStrikes(ctx)
			cfg := h.deps.Downloads.GetSwaparrConfig(ctx)
			return map[string]any{
				"downloads":       dls,
				"swaparr_enabled": cfg.Enabled,
				"swaparr_dry_run": cfg.DryRun,
				"strikes":         strikes,
			}, nil
		},
	})

	// 7b. downloads_live_status (owner-only live queue & speed telemetry)
	h.register(toolSpec{
		Name:       "downloads_live_status",
		Desc:       "Poll live download progress, speeds (KB/s), ETAs, unpacking status, and stalled items from all enabled download clients (owner-only).",
		Schema:     emptySchema,
		Scope:      auth.ScopeRead,
		OwnerOnly:  true,
		ReadOnly:   true,
		Idempotent: true,
		OpenWorld:  true,
		Untrusted:  []string{"title", "category", "stall_reason", "errors"},
		Limit:      &toolLimit{Burst: 6, PerMinute: 6},
		Run: func(ctx context.Context, _ *auth.User, _ json.RawMessage) (any, error) {
			if h.deps.Downloads == nil {
				return map[string]any{"items": []any{}, "errors": []string{}}, nil
			}
			items, pollErrs := h.deps.Downloads.PollLiveQueues(ctx)
			var totalDL, totalUL, totalRem float64
			var active, unpacking, paused, stalled int
			for _, it := range items {
				totalDL += it.SpeedKBps
				totalUL += it.UploadKBps
				totalRem += it.RemainingMB
				switch it.State {
				case "downloading":
					active++
				case "unpacking", "checking":
					unpacking++
				case "paused":
					paused++
				}
				if it.Stalled {
					stalled++
				}
			}
			if pollErrs == nil {
				pollErrs = []string{}
			}
			return map[string]any{
				"items":               items,
				"errors":              pollErrs,
				"total_download_kbps": totalDL,
				"total_upload_kbps":   totalUL,
				"total_remaining_mb":  totalRem,
				"downloading_count":   active,
				"unpacking_count":     unpacking,
				"paused_count":        paused,
				"stalled_count":       stalled,
			}, nil
		},
	})

	// 8. vibarr_explain_releases
	h.register(toolSpec{
		Name: "vibarr_explain_releases",
		Desc: "Dry-run rank release names against an Intent Profile (2160p-dv-remux, 1080p-direct, 4k-web-compact) with plain-English Explain Why verdicts.",
		Schema: map[string]any{
			"type":     "object",
			"required": []string{"candidates"},
			"properties": map[string]any{
				"profile_id": map[string]any{"type": "string"},
				"candidates": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			},
		},
		Scope:      auth.ScopeRead,
		DenyKid:    true,
		ReadOnly:   true,
		Idempotent: true,
		Untrusted:  []string{"raw"},
		Run: func(ctx context.Context, _ *auth.User, raw json.RawMessage) (any, error) {
			var in struct {
				ProfileID  string `json:"profile_id"`
				Candidates []any  `json:"candidates"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, validationErr{"invalid arguments"}
			}
			profID := strings.TrimSpace(in.ProfileID)
			if profID == "" {
				profID = "2160p-dv-remux"
			}
			prof, ok := decision.Resolve(ctx, h.deps.DB, profID)
			if !ok {
				return nil, validationErr{"unknown profile_id: " + profID}
			}
			if len(in.Candidates) > 100 {
				return nil, validationErr{"maximum 100 candidates per evaluation"}
			}
			cands := make([]decision.CandidateInput, 0, len(in.Candidates))
			for _, item := range in.Candidates {
				switch v := item.(type) {
				case string:
					cands = append(cands, decision.CandidateInput{Title: v})
				case map[string]any:
					t, _ := v["title"].(string)
					sz, _ := v["size_gb"].(float64)
					cands = append(cands, decision.CandidateInput{Title: t, SizeGB: sz})
				}
			}
			return map[string]any{
				"profile":  prof.Name,
				"verdicts": decision.Rank(cands, prof),
			}, nil
		},
	})
}

// registerAppsQueueTool registers the connected-apps queue inspection tool.
func (h *Handler) registerAppsQueueTool() {
	// 29. apps_queue (owner + read: inspect live connected Sonarr/Radarr queues via coalesced snapshot cache)
	h.register(toolSpec{
		Name:       "apps_queue",
		Desc:       "Inspect live download & import queue items across connected Sonarr and Radarr instances, correlated with active downloaders (owner + read).",
		Scope:      auth.ScopeRead,
		OwnerOnly:  true,
		ReadOnly:   true,
		Idempotent: true,
		OpenWorld:  true,
		Untrusted:  []string{"title", "media_title", "status_messages", "errors"},
		Limit:      &toolLimit{Burst: 6, PerMinute: 6},
		Schema:     map[string]any{"type": "object", "properties": map[string]any{}},
		Run: func(ctx context.Context, _ *auth.User, _ json.RawMessage) (any, error) {
			if h.deps.AppsQueue != nil {
				items, errs := h.deps.AppsQueue(ctx)
				if items == nil {
					items = []apps.AppQueueItem{}
				}
				if errs == nil {
					errs = []string{}
				}
				return map[string]any{"count": len(items), "items": items, "errors": errs}, nil
			}
			if h.deps.Apps == nil {
				return map[string]any{"count": 0, "items": []apps.AppQueueItem{}, "errors": []string{}}, nil
			}
			items, errs := h.deps.Apps.PollQueues(ctx)
			if items == nil {
				items = []apps.AppQueueItem{}
			}
			if errs == nil {
				errs = []string{}
			}
			return map[string]any{"count": len(items), "items": items, "errors": errs}, nil
		},
	})
}
