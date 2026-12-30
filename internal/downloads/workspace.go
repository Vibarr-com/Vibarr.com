package downloads

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/torrent"
)

// EffectiveStackMode returns the saved stack_mode (legacy values upgraded) or "vibarr" when unset.
func EffectiveStackMode(ctx context.Context, dbm *db.Manager) string {
	if dbm == nil || dbm.Main == nil {
		return StackModeVibarr
	}
	var raw string
	if err := dbm.ReadMain().QueryRowContext(ctx,
		"SELECT value_json FROM settings WHERE namespace = 'general' AND key = 'stack_mode'",
	).Scan(&raw); err == nil {
		var saved string
		if json.Unmarshal([]byte(raw), &saved) == nil {
			if norm, nerr := NormalizeStackMode(saved); nerr == nil {
				return norm
			}
		}
	}
	return StackModeVibarr
}

// NativeProtocols reports which native download protocols Vibarr itself runs for a workspace.
// 3rd-Party Apps Only hands all downloading to the external apps, so both native protocols are off.
func NativeProtocols(downloadMode, stackMode string) (usenet, torrent bool) {
	if stackMode == StackModeAppsOnly {
		return false, false
	}
	return ModeAllowsProtocol(downloadMode, "usenet"), ModeAllowsProtocol(downloadMode, "torrent")
}

// WorkspaceAllowsProtocol is the single runtime check for whether a protocol may run right now.
// Accepts canonical ("usenet", "torrent") as well as indexer/transport aliases ("newznab", "torznab", "nzb", "magnet").
func WorkspaceAllowsProtocol(downloadMode, stackMode, proto string) bool {
	if norm, err := NormalizeProtocol(proto); err == nil {
		proto = norm
	} else {
		proto = strings.ToLower(strings.TrimSpace(proto))
	}
	u, t := NativeProtocols(downloadMode, stackMode)
	if proto == "torrent" {
		return t
	}
	return u
}

// DisabledByWorkspaceSwitch lists the protocols ("torrent", "usenet") that are on before and off after a switch.
func DisabledByWorkspaceSwitch(prevMode, prevStack, nextMode, nextStack string) []string {
	pu, pt := NativeProtocols(prevMode, prevStack)
	nu, nt := NativeProtocols(nextMode, nextStack)
	out := []string{}
	if pt && !nt {
		out = append(out, "torrent")
	}
	if pu && !nu {
		out = append(out, "usenet")
	}
	return out
}

// savedWorkspaceDenies enforces an explicitly saved workspace inside the download service itself, so a
// disabled protocol is rejected at runtime even if no external policy was injected. Unsaved (default or
// inferred) profiles are left to the injected policy to keep upgrades and isolated tests unaffected.
func (s *Service) savedWorkspaceDenies(ctx context.Context, proto string) error {
	if s.db == nil || s.db.Main == nil {
		return nil
	}
	rows, err := s.db.ReadMain().QueryContext(ctx,
		"SELECT key, value_json FROM settings WHERE namespace = 'general' AND key IN ('download_mode', 'stack_mode')")
	if err != nil {
		return fmt.Errorf("unable to verify workspace protocol policy: %w", err)
	}
	defer rows.Close()
	mode, stack := "", ""
	for rows.Next() {
		var k, raw, v string
		if rows.Scan(&k, &raw) != nil || json.Unmarshal([]byte(raw), &v) != nil {
			continue
		}
		switch k {
		case "download_mode":
			if n, nerr := NormalizeDownloadMode(v); nerr == nil {
				mode = n
			}
		case "stack_mode":
			if n, nerr := NormalizeStackMode(v); nerr == nil {
				stack = n
			}
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("unable to verify workspace protocol policy: %w", err)
	}
	if mode == "" && stack != StackModeAppsOnly {
		return nil
	}
	if mode == "" {
		mode = DownloadModeBoth
	}
	if norm, err := NormalizeProtocol(proto); err == nil {
		proto = norm
	}
	if !WorkspaceAllowsProtocol(mode, stack, proto) {
		return &ProtocolDisabledError{Protocol: proto}
	}
	return nil
}

// WorkspaceImpact summarizes what a Workspace Mode switch would stop.
type WorkspaceImpact struct {
	DisabledProtocols []string `json:"disabled_protocols"`
	TorrentActive     int      `json:"torrent_active"`
	UsenetActive      int      `json:"usenet_active"`
	ActiveCount       int      `json:"active_count"`
	ClientErrors      []string `json:"client_errors"`
}

func isLiveActive(state string) bool {
	switch state {
	case "downloading", "queued", "checking", "unpacking":
		return true
	}
	return false
}

// CountActiveForProtocols counts active/downloading/queued jobs on the given protocols, combining the
// live queues of enabled built-in downloaders and local downloads rows that are still in flight. A
// local row already visible in a live queue is counted once.
func (s *Service) CountActiveForProtocols(ctx context.Context, protos []string) WorkspaceImpact {
	imp := WorkspaceImpact{DisabledProtocols: append([]string{}, protos...), ClientErrors: []string{}}
	if len(protos) == 0 || s.db == nil || s.db.Main == nil {
		return imp
	}
	want := map[string]bool{}
	for _, p := range protos {
		want[p] = true
	}
	seen := map[string]bool{}
	bump := func(proto string) {
		if proto == "torrent" {
			imp.TorrentActive++
		} else {
			imp.UsenetActive++
		}
	}

	creds, err := s.listCreds(ctx)
	if err == nil {
		tracked := s.trackedIDsByClient(ctx)
		targets := make([]clientCreds, 0, len(creds))
		for _, c := range creds {
			if c.Enabled && want[clientProtocol(c.Kind)] {
				targets = append(targets, c)
			}
		}
		for _, c := range targets {
			var items []LiveQueueItem
			if err := runSafe("workspace_impact", c.Name, func() {
				items = s.pollClientQueue(ctx, c)
			}); err != nil {
				imp.ClientErrors = append(imp.ClientErrors, fmt.Sprintf("%s: %s", c.Name, err.Error()))
				continue
			}
			for _, it := range ownedLiveItems(items, c, tracked[c.ID]) {
				if !isLiveActive(it.State) {
					continue
				}
				seen[fmt.Sprintf("%d\x00%s", c.ID, strings.ToLower(it.ExternalID))] = true
				bump(clientProtocol(c.Kind))
			}
		}
	}

	rows, err := s.db.ReadMain().QueryContext(ctx,
		"SELECT protocol, COALESCE(client_id, 0), external_id FROM downloads WHERE state IN ('grabbed', 'downloading', 'queued')")
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var proto, ext string
			var cid int64
			if rows.Scan(&proto, &cid, &ext) != nil {
				continue
			}
			norm, nerr := NormalizeProtocol(proto)
			if nerr != nil || !want[norm] {
				continue
			}
			if ext != "" && seen[fmt.Sprintf("%d\x00%s", cid, strings.ToLower(ext))] {
				continue
			}
			bump(norm)
		}
	}
	imp.ActiveCount = imp.TorrentActive + imp.UsenetActive
	sort.Strings(imp.ClientErrors)
	return imp
}

// ProtocolCutoffResult reports what a protocol cutoff did.
type ProtocolCutoffResult struct {
	PausedClients    int      `json:"paused_clients"`
	DisabledClients  int64    `json:"disabled_clients"`
	DisabledIndexers int64    `json:"disabled_indexers"`
	StoppedDownloads int64    `json:"stopped_downloads"`
	ClientErrors     []string `json:"client_errors"`
}

// CutoffProtocols stops a protocol for real: it pauses the built-in downloader of that protocol, then
// disables its clients and the matching indexers, marks in-flight local rows as stopped and hands
// their movie slots / episodes back to "missing" so nothing keeps running and nothing stays stranded.
func (s *Service) CutoffProtocols(ctx context.Context, protos []string) (ProtocolCutoffResult, error) {
	out := ProtocolCutoffResult{ClientErrors: []string{}}
	if len(protos) == 0 || s.db == nil {
		return out, nil
	}
	want := map[string]bool{}
	for _, p := range protos {
		want[p] = true
	}
	creds, err := s.listCreds(ctx)
	if err != nil {
		return out, err
	}
	for _, c := range creds {
		if !c.Enabled || !want[clientProtocol(c.Kind)] {
			continue
		}
		if err := runSafe("cutoff_protocol", c.Name, func() {
			switch c.Kind {
			case ClientKindVibarrUsenet:
				if s.native != nil {
					s.native.PauseAll(true)
				}
			case ClientKindVibarrTorrent:
				s.BuiltInTorrent(ctx).PauseAll(true)
			}
		}); err != nil {
			out.ClientErrors = append(out.ClientErrors, fmt.Sprintf("%s: %s", c.Name, err.Error()))
			continue
		}
		out.PausedClients++
	}
	sort.Strings(out.ClientErrors)

	kinds := []string{}
	idxProtos := []string{}
	localProtos := []string{}
	if want["torrent"] {
		kinds = append(kinds, ClientKindVibarrTorrent)
		idxProtos = append(idxProtos, "torznab", "torrent")
		localProtos = append(localProtos, "torrent", "torznab", "magnet")
	}
	if want["usenet"] {
		kinds = append(kinds, ClientKindVibarrUsenet)
		idxProtos = append(idxProtos, "newznab", "usenet", "nzb")
		localProtos = append(localProtos, "usenet", "newznab", "nzb")
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	type stoppedRow struct {
		id, slotID, episodeID int64
		titleID               *int64
		clientKind            string
		externalID            string
	}
	var stopped []stoppedRow
	err = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		r, err := tx.ExecContext(ctx,
			"UPDATE download_clients SET enabled = 0, updated_at = ? WHERE enabled = 1 AND lower(kind) IN ("+placeholders(len(kinds))+")",
			append([]any{now}, toAny(kinds)...)...)
		if err != nil {
			return err
		}
		out.DisabledClients, _ = r.RowsAffected()
		r, err = tx.ExecContext(ctx,
			"UPDATE indexers SET enabled = 0, updated_at = ? WHERE enabled = 1 AND lower(protocol) IN ("+placeholders(len(idxProtos))+")",
			append([]any{now}, toAny(idxProtos)...)...)
		if err != nil {
			return err
		}
		out.DisabledIndexers, _ = r.RowsAffected()
		stopped = nil
		srows, err := tx.QueryContext(ctx,
			"SELECT d.id, d.title_id, COALESCE(d.slot_id, 0), COALESCE(d.episode_id, 0), COALESCE(lower(dc.kind), ''), COALESCE(d.external_id, '') "+
				"FROM downloads d LEFT JOIN download_clients dc ON dc.id = d.client_id "+
				"WHERE d.state IN ('grabbed', 'downloading', 'queued') AND lower(d.protocol) IN ("+placeholders(len(localProtos))+")",
			toAny(localProtos)...)
		if err != nil {
			return err
		}
		for srows.Next() {
			var row stoppedRow
			var tid sql.NullInt64
			if err := srows.Scan(&row.id, &tid, &row.slotID, &row.episodeID, &row.clientKind, &row.externalID); err != nil {
				_ = srows.Close()
				return err
			}
			if tid.Valid {
				v := tid.Int64
				row.titleID = &v
			}
			stopped = append(stopped, row)
		}
		if err := srows.Close(); err != nil {
			return err
		}
		r, err = tx.ExecContext(ctx,
			"UPDATE downloads SET state = 'failed', last_error = ?, updated_at = ? WHERE state IN ('grabbed', 'downloading', 'queued') AND lower(protocol) IN ("+placeholders(len(localProtos))+")",
			append([]any{"Stopped: protocol turned off in Workspace Mode", now}, toAny(localProtos)...)...)
		if err != nil {
			return err
		}
		out.StoppedDownloads, _ = r.RowsAffected()
		// A stopped grab no longer holds its target: without this the slot / episode stays "grabbed"
		// forever and is never searched again on the protocol that is still enabled.
		for _, row := range stopped {
			ReleaseGrabbedTargetsTx(ctx, tx, row.id, row.titleID, row.slotID, row.episodeID, now)
		}
		return nil
	})
	if err != nil {
		return out, err
	}
	// Remove stopped built-in engine jobs and their partial Staging files so they do not linger
	// orphaned on disk or resume untracked if the protocol is later re-enabled.
	for _, row := range stopped {
		if row.externalID == "" {
			continue
		}
		switch row.clientKind {
		case ClientKindVibarrUsenet:
			if s.native != nil {
				if rerr := s.native.Remove(row.externalID, true); rerr != nil && !errors.Is(rerr, errNativeUsenetNotFound) {
					out.ClientErrors = append(out.ClientErrors, fmt.Sprintf("usenet remove %s: %s", row.externalID, rerr.Error()))
				}
			}
		case ClientKindVibarrTorrent:
			if eng := s.BuiltInTorrent(ctx); eng != nil {
				if rerr := eng.Remove(row.externalID, true); rerr != nil && !errors.Is(rerr, torrent.ErrNotFound) {
					out.ClientErrors = append(out.ClientErrors, fmt.Sprintf("torrent remove %s: %s", row.externalID, rerr.Error()))
				}
			}
		}
	}
	sort.Strings(out.ClientErrors)
	s.invalidateLiveView()
	return out, nil
}

// trackedIDsByClient maps each download client to the lowercase client-side ids of the jobs Vibarr
// dispatched to it that are still in flight. Errors are non-fatal: ownership then rests on the category.
func (s *Service) trackedIDsByClient(ctx context.Context) map[int64]map[string]bool {
	out := map[int64]map[string]bool{}
	if s == nil || s.db == nil || s.db.Main == nil {
		return out
	}
	rows, err := s.db.ReadMain().QueryContext(ctx,
		"SELECT client_id, external_id FROM downloads WHERE client_id IS NOT NULL AND external_id <> '' AND state NOT IN ('imported', 'failed', 'blocked')")
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var cid int64
		var ext string
		if rows.Scan(&cid, &ext) != nil {
			continue
		}
		if out[cid] == nil {
			out[cid] = map[string]bool{}
		}
		out[cid][strings.ToLower(strings.TrimSpace(ext))] = true
	}
	return out
}

// ownedLiveItems keeps the live queue items that belong to Vibarr's own grabs: jobs filed under the
// client's configured category, plus jobs Vibarr dispatched itself.
func ownedLiveItems(items []LiveQueueItem, c clientCreds, tracked map[string]bool) []LiveQueueItem {
	want := strings.ToLower(strings.TrimSpace(c.Category))
	out := make([]LiveQueueItem, 0, len(items))
	for _, it := range items {
		owned := tracked[strings.ToLower(strings.TrimSpace(it.ExternalID))]
		if !owned && want != "" {
			owned = strings.ToLower(strings.TrimSpace(it.Category)) == want
		}
		if owned {
			out = append(out, it)
		}
	}
	return out
}

func placeholders(n int) string {
	if n <= 0 {
		return "''"
	}
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func toAny(in []string) []any {
	out := make([]any, len(in))
	for i, v := range in {
		out[i] = v
	}
	return out
}
