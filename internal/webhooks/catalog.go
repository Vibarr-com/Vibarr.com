package webhooks

import (
	"fmt"
	"sort"
	"strings"
)

type EventType struct {
	Type        string `json:"type"`
	Category    string `json:"category"` // requests | library | downloads | automation | system
	Label       string `json:"label"`
	Description string `json:"description"`
}

// EventCatalog is the single source of truth shared by the worker webhook bridge and the Notifications UI.
var EventCatalog = []EventType{
	{Type: "request.created", Category: "requests", Label: "Request submitted", Description: "A household member submitted a media request"},
	{Type: "request.approved", Category: "requests", Label: "Request approved", Description: "A request was approved (manually or automatically)"},
	{Type: "request.denied", Category: "requests", Label: "Request denied", Description: "The owner denied a media request"},
	{Type: "movie.added", Category: "library", Label: "Movie added", Description: "A movie was added to Movie Hunt"},
	{Type: "movie.slot_deleted", Category: "library", Label: "Movie slot deleted", Description: "A quality slot was removed from a movie"},
	{Type: "tv.added", Category: "library", Label: "Series added", Description: "A TV or anime series was added to TV Hunt"},
	{Type: "title.monitored", Category: "library", Label: "Title monitoring toggled", Description: "A movie or series had its monitoring toggled"},
	{Type: "title.pinned", Category: "library", Label: "Title pin toggled", Description: "A title was pinned or unpinned against cleanup"},
	{Type: "bridge.imported", Category: "library", Label: "Arr import finished", Description: "Items imported from Radarr, Sonarr, or Prowlarr"},
	{Type: "download.grabbed", Category: "downloads", Label: "Release grabbed", Description: "A movie or TV release was grabbed from an indexer"},
	{Type: "download.push_failed", Category: "downloads", Label: "Client push failed", Description: "No enabled download client accepted a grabbed release"},
	{Type: "download.imported", Category: "downloads", Label: "Media imported", Description: "A completed download was verified and imported into your media library"},
	{Type: "download.partially_imported", Category: "downloads", Label: "Media partially imported", Description: "Some videos in a completed download were imported while others stayed in the download folder"},
	{Type: "download.import_failed", Category: "downloads", Label: "Import failed", Description: "A completed download could not be imported (malware, missing video, or conflict)"},
	{Type: "swaparr.swapped", Category: "automation", Label: "Queue Guard swapped", Description: "Queue Guard removed and blocklisted stalled or slow downloads"},
	{Type: "vpn.kill_switch_blocked", Category: "system", Label: "VPN kill-switch blocked", Description: "Torrent traffic was blocked because the VPN tunnel was down"},
	{Type: "vpn.kill_switch_bypassed_fail_open", Category: "system", Label: "VPN kill-switch bypassed (fail-open)", Description: "Gluetun was unreachable while fail-open mode was active"},
	{Type: "vpn.recovered", Category: "system", Label: "VPN tunnel recovered", Description: "VPN tunnel reconnected after a kill-switch outage"},
	{Type: "vpn.port_synced", Category: "system", Label: "VPN port synced", Description: "Gluetun forwarded port was synced to your torrent client"},
	{Type: "event.grabbed", Category: "downloads", Label: "Sports event grabbed", Description: "A sports or live event release was grabbed"},
	{Type: "channel.archived", Category: "downloads", Label: "Channel archived", Description: "A creator channel archive finished"},
	{Type: "media.transcode_completed", Category: "automation", Label: "Transcode finished", Description: "A hardware/software media transcode finished"},
	{Type: "media.transcode_failed", Category: "automation", Label: "Transcode failed", Description: "A media conversion job failed"},
	{Type: "cleanup.applied", Category: "automation", Label: "Cleanup applied", Description: "A Smart Storage Cleanup run removed expired files"},
	{Type: "system.backup_created", Category: "system", Label: "Backup created", Description: "An integrity-verified database snapshot was saved"},
	{Type: "system.backup_failed", Category: "system", Label: "Backup failed", Description: "A scheduled database backup could not be created"},
	{Type: "system.db_integrity_failed", Category: "system", Label: "Database damaged", Description: "The daily check found damage in a database file"},
	{Type: "system.backup_restored", Category: "system", Label: "Backup restored", Description: "A database backup was restored cleanly"},
	{Type: "system.db_recovered", Category: "system", Label: "Database auto-recovered", Description: "A corrupted SQLite database was quarantined and restored from a verified backup on startup"},
	{Type: "system.low_disk_brake", Category: "system", Label: "Low-disk brake", Description: "Downloads paused automatically due to low free disk space"},
	{Type: "system.low_disk_cleared", Category: "system", Label: "Low-disk cleared", Description: "Free disk space recovered above the safety floor"},
}

var dispatchableSet = map[string]bool{}

func init() {
	for _, ev := range EventCatalog {
		dispatchableSet[ev.Type] = true
	}
}

// IsDispatchable reports whether an event type is allowed to be routed to outbound webhooks.
func IsDispatchable(eventType string) bool {
	return dispatchableSet[strings.TrimSpace(eventType)]
}

// NormalizeEvents validates, deduplicates, and sorts a webhook's subscribed event list.
// Empty or containing "*"/"all" normalizes to ["*"]. Unknown event types return an error.
func NormalizeEvents(in []string) ([]string, error) {
	if len(in) == 0 {
		return []string{"*"}, nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, raw := range in {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		if t == "*" || strings.EqualFold(t, "all") {
			return []string{"*"}, nil
		}
		if !IsDispatchable(t) {
			return nil, fmt.Errorf("unknown event type %q", t)
		}
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	if len(out) == 0 {
		return []string{"*"}, nil
	}
	sort.Strings(out)
	return out, nil
}
