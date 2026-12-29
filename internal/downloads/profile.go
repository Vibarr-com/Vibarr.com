package downloads

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/vibarr/vibarr/internal/db"
)

const (
	DownloadModeUsenet  = "usenet"
	DownloadModeTorrent = "torrent"
	DownloadModeBoth    = "both"

	// Stack modes. Legacy values saved by older releases upgrade transparently:
	// standalone -> vibarr, bridge -> mixed, companion -> apps_only.
	StackModeVibarr   = "vibarr"
	StackModeMixed    = "mixed"
	StackModeAppsOnly = "apps_only"

	// DownloaderModeBuiltin is the only downloader mode: Vibarr's built-in Usenet and BitTorrent downloaders.
	DownloaderModeBuiltin = "builtin"
)

// ErrProtocolDisabled is returned when a grab attempts a protocol disabled by Workspace Profile
// (for example, torrent grabs while Download Mode is set to Usenet Only).
var ErrProtocolDisabled = errors.New("download protocol is disabled in workspace profile")

type ProtocolDisabledError struct {
	Protocol string
}

func (e *ProtocolDisabledError) Error() string {
	if e.Protocol == "torrent" {
		return "torrents are disabled in Workspace Profile — enable Torrents in Settings → General"
	}
	return fmt.Sprintf("%s downloads are disabled in Workspace Profile — update Download Mode in Settings → General", e.Protocol)
}

func (e *ProtocolDisabledError) Unwrap() error { return ErrProtocolDisabled }

// NormalizeDownloadMode validates a Workspace Profile download_mode value.
func NormalizeDownloadMode(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case DownloadModeUsenet:
		return DownloadModeUsenet, nil
	case DownloadModeTorrent:
		return DownloadModeTorrent, nil
	case DownloadModeBoth:
		return DownloadModeBoth, nil
	default:
		return "", fmt.Errorf("download_mode must be usenet, torrent, or both")
	}
}

// NormalizeStackMode validates a Workspace Profile stack_mode value.
func NormalizeStackMode(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case StackModeVibarr, "vibarr_only", "standalone":
		return StackModeVibarr, nil
	case StackModeMixed, "bridge":
		return StackModeMixed, nil
	case StackModeAppsOnly, "apps-only", "companion":
		return StackModeAppsOnly, nil
	default:
		return "", fmt.Errorf("stack_mode must be vibarr, mixed, or apps_only")
	}
}

// ModeAllowsProtocol reports whether mode permits the normalized protocol ("usenet" or "torrent").
func ModeAllowsProtocol(mode, proto string) bool {
	switch mode {
	case DownloadModeBoth:
		return true
	case DownloadModeTorrent:
		return proto == "torrent"
	default: // DownloadModeUsenet (safe default: torrents OFF)
		return proto == "usenet"
	}
}

// EffectiveDownloadMode resolves the active download_mode without mutating the database.
// Priority:
//  1. Explicit saved setting in settings(namespace='general', key='download_mode') -> (val, "saved").
//  2. If unsaved and any enabled Torznab indexer or VPN kill switch already exists -> ("both", "inferred")
//     so upgrading existing torrent users never breaks their stack.
//  3. Otherwise -> ("usenet", "default") so fresh installs start with Torrents OFF by default.
func EffectiveDownloadMode(ctx context.Context, dbm *db.Manager) (mode string, source string) {
	if dbm == nil || dbm.Main == nil {
		return DownloadModeUsenet, "default"
	}
	return effectiveDownloadModeFrom(ctx, dbm.ReadMain())
}

// settingsReader is the read access the workspace-profile resolvers need; both the database handle
// and an open transaction provide it.
type settingsReader interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func effectiveDownloadModeFrom(ctx context.Context, q settingsReader) (mode string, source string) {
	var raw string
	if err := q.QueryRowContext(
		ctx,
		"SELECT value_json FROM settings WHERE namespace = 'general' AND key = 'download_mode'",
	).Scan(&raw); err == nil {
		var saved string
		if json.Unmarshal([]byte(raw), &saved) == nil {
			if norm, nerr := NormalizeDownloadMode(saved); nerr == nil {
				return norm, "saved"
			}
		}
	}

	// Unsaved: infer "both" only if torznab indexers or an active VPN kill-switch already exist.
	var torCount int
	_ = q.QueryRowContext(
		ctx,
		`SELECT (
			(SELECT COUNT(*) FROM indexers WHERE enabled = 1 AND lower(protocol) = 'torznab') +
			(SELECT COUNT(*) FROM settings WHERE namespace = 'vpn' AND key = 'kill_switch_enabled' AND value_json = 'true')
		)`,
	).Scan(&torCount)
	if torCount > 0 {
		return DownloadModeBoth, "inferred"
	}
	return DownloadModeUsenet, "default"
}

// NormalizeDownloaderMode maps any saved downloader_mode value to "builtin".
func NormalizeDownloaderMode(string) string {
	return DownloaderModeBuiltin
}

// EffectiveDownloaderMode is always "builtin": Vibarr downloads only with its built-in downloaders.
func EffectiveDownloaderMode(context.Context, *db.Manager) string {
	return DownloaderModeBuiltin
}
