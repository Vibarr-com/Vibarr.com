package downloads

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/vibarr/vibarr/internal/torrent"
)

// ClientKindVibarrTorrent identifies Vibarr's built-in pure-Go BitTorrent engine.
const ClientKindVibarrTorrent = "vibarr_torrent"

// builtInTorrentURL is the fixed base_url stored for the built-in torrent client.
const builtInTorrentURL = "vibarr://torrent"

const builtInTorrentName = "Vibarr Built-In Torrent"

// ErrBuiltInTorrentClientExists is returned when a second built-in torrent client is added.
var ErrBuiltInTorrentClientExists = errors.New("Vibarr Built-In Torrent is already set up; only one is allowed")

type builtInTorrent struct {
	mu                sync.Mutex
	applyMu           sync.Mutex // keeps an older read of the settings from being applied last
	engine            *torrent.Engine
	configDir         string
	vpnCheck          func(ctx context.Context) (bool, string)
	incomingAddrCheck func(local netip.Addr) bool
	vpnForced         func(ctx context.Context) bool
	applied           bool
	closed            bool
}

// SetBuiltInTorrentConfigDir sets where the built-in torrent engine keeps its resume state.
// It must be called before the engine is first used.
func (s *Service) SetBuiltInTorrentConfigDir(dir string) {
	s.bt.mu.Lock()
	defer s.bt.mu.Unlock()
	if s.bt.engine == nil {
		s.bt.configDir = strings.TrimSpace(dir)
	}
}

// SetBuiltInTorrentVPNCheck installs the VPN gate the engine consults before any network traffic.
func (s *Service) SetBuiltInTorrentVPNCheck(fn func(ctx context.Context) (bool, string)) {
	s.bt.mu.Lock()
	s.bt.vpnCheck = fn
	eng := s.bt.engine
	s.bt.mu.Unlock()
	if eng != nil {
		eng.SetVPNCheck(fn)
	}
}

// SetBuiltInTorrentIncomingAddrCheck installs the local-interface verifier checked on accepted
// incoming peer connections while RequireVPN is enabled.
func (s *Service) SetBuiltInTorrentIncomingAddrCheck(fn func(local netip.Addr) bool) {
	s.bt.mu.Lock()
	s.bt.incomingAddrCheck = fn
	s.bt.mu.Unlock()
}

// SetBuiltInTorrentVPNForced installs a check that makes the engine require the VPN whatever its own
// setting says. It must be called before the engine is first used.
func (s *Service) SetBuiltInTorrentVPNForced(fn func(ctx context.Context) bool) {
	s.bt.mu.Lock()
	s.bt.vpnForced = fn
	s.bt.mu.Unlock()
}

// BuiltInTorrentNeedsVPN reports whether the engine may only use the VPN with the saved settings cfg.
func (s *Service) BuiltInTorrentNeedsVPN(ctx context.Context, cfg torrent.EngineConfig) bool {
	s.bt.mu.Lock()
	forced := s.bt.vpnForced
	s.bt.mu.Unlock()
	return cfg.RequireVPN || (forced != nil && forced(ctx))
}

// ReapplyBuiltInTorrentVPN makes a running engine follow a changed kill switch at once.
func (s *Service) ReapplyBuiltInTorrentVPN(ctx context.Context) {
	s.bt.mu.Lock()
	eng := s.bt.engine
	s.bt.mu.Unlock()
	if eng == nil {
		return
	}
	if err := s.applyTorrentSettings(ctx, eng); err != nil && !errors.Is(err, torrent.ErrClosed) {
		slog.Warn("could not apply the VPN kill switch to the built-in torrent engine", "err", err)
	}
}

// BuiltInTorrentActive reports whether the built-in engine has torrents downloading or seeding.
// It never starts the engine.
func (s *Service) BuiltInTorrentActive() bool {
	s.bt.mu.Lock()
	eng := s.bt.engine
	s.bt.mu.Unlock()
	return eng != nil && eng.Stats().Active > 0
}

// BuiltInTorrent returns the engine, creating it and applying the saved settings on first use.
func (s *Service) BuiltInTorrent(ctx context.Context) *torrent.Engine {
	s.bt.mu.Lock()
	if s.bt.engine == nil {
		s.bt.engine = torrent.New(torrent.Options{
			ConfigDir: s.bt.configDir,
			DefaultSaveDir: func() string {
				return s.native.resolveStagingDir(context.Background())
			},
			VPNCheck:          s.bt.vpnCheck,
			IncomingAddrCheck: s.bt.incomingAddrCheck,
			OnCompleted:       func(string) { s.builtInTorrentCompleted() },
		})
	}
	eng, apply := s.bt.engine, !s.bt.applied && !s.bt.closed
	s.bt.applied = true
	s.bt.mu.Unlock()
	if apply {
		if err := s.applyTorrentSettings(ctx, eng); err != nil {
			s.bt.mu.Lock()
			s.bt.applied = false
			s.bt.mu.Unlock()
		}
	}
	return eng
}

// builtInTorrentCompleted starts an import sweep as soon as a built-in torrent finishes,
// instead of waiting for the next scheduled poll.
func (s *Service) builtInTorrentCompleted() {
	s.invalidateLiveView()
	if s.native == nil {
		return
	}
	s.native.mu.Lock()
	hook := s.native.onFinished
	stopped := s.native.stopped
	s.native.mu.Unlock()
	if hook != nil && !stopped {
		hook()
	}
}

// RestoreBuiltInTorrents applies the saved settings at startup; an engine that is turned off
// stays idle and touches no files.
func (s *Service) RestoreBuiltInTorrents(ctx context.Context) {
	if s == nil {
		return
	}
	s.BuiltInTorrent(ctx)
}

// ShutdownBuiltInTorrent stops every built-in torrent, sends "stopped" to trackers and saves state.
func (s *Service) ShutdownBuiltInTorrent(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.bt.mu.Lock()
	eng := s.bt.engine
	s.bt.closed = true
	s.bt.mu.Unlock()
	if eng == nil {
		return nil
	}
	return eng.Shutdown(ctx)
}

// TorrentSettings returns the saved built-in torrent settings, or the defaults. The engine is
// off by default while the workspace downloads Usenet only.
func (s *Service) TorrentSettings(ctx context.Context) torrent.EngineConfig {
	cfg := torrent.DefaultConfig()
	if s.db != nil && s.db.Main != nil {
		mode, _ := EffectiveDownloadMode(ctx, s.db)
		cfg.Enabled = ModeAllowsProtocol(mode, "torrent")
		var raw string
		if s.db.ReadMain().QueryRowContext(ctx,
			"SELECT value_json FROM settings WHERE namespace = 'native_torrent' AND key = 'config'",
		).Scan(&raw) == nil {
			saved := cfg
			if json.Unmarshal([]byte(raw), &saved) == nil && saved.Validate() == nil {
				cfg = saved
			}
		}
	}
	return cfg
}

// SaveTorrentSettings validates, saves and applies the built-in torrent settings. Turning the
// engine on also adds the built-in torrent download client when it is missing.
func (s *Service) SaveTorrentSettings(ctx context.Context, cfg torrent.EngineConfig) (torrent.EngineConfig, error) {
	if err := cfg.Validate(); err != nil {
		return torrent.EngineConfig{}, err
	}
	if cfg.SaveDir != "" {
		staging, err := filepath.Abs(s.native.resolveStagingDir(ctx))
		rel, rerr := filepath.Rel(staging, cfg.SaveDir)
		if err != nil || rerr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return torrent.EngineConfig{}, errors.New("save_dir must be inside the Staging folder so finished torrents can be imported")
		}
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return torrent.EngineConfig{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES ('native_torrent', 'config', ?, ?) "+
				"ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at",
			string(raw), now)
		return err
	}); err != nil {
		return torrent.EngineConfig{}, err
	}
	if cfg.Enabled {
		if err := s.ensureBuiltInTorrentClient(ctx); err != nil {
			return torrent.EngineConfig{}, err
		}
		if err := s.enableBuiltInTorrentClient(ctx); err != nil {
			return torrent.EngineConfig{}, err
		}
	}
	eng := s.BuiltInTorrent(ctx)
	if err := s.applyTorrentSettings(ctx, eng); err != nil {
		return torrent.EngineConfig{}, err
	}
	s.invalidateLiveView()
	return cfg, nil
}

func (s *Service) applyTorrentSettings(ctx context.Context, eng *torrent.Engine) error {
	s.bt.applyMu.Lock()
	defer s.bt.applyMu.Unlock()
	cfg := s.TorrentSettings(ctx)
	if s.ProtocolAllowed(ctx, "torrent") != nil {
		cfg.Enabled = false
	}
	cfg.RequireVPN = s.BuiltInTorrentNeedsVPN(ctx, cfg)
	cfg = s.applyRuntimeTorrentLimits(cfg)
	return eng.ApplyConfig(cfg)
}

func (s *Service) applyRuntimeTorrentLimits(cfg torrent.EngineConfig) torrent.EngineConfig {
	rtDown, rtUp := s.RuntimeThrottleBps()
	if rtDown > 0 {
		rtDownKB := int(min(max((rtDown+1023)/1024, 1), 10_000_000))
		if cfg.DownloadLimitKBps <= 0 || rtDownKB < cfg.DownloadLimitKBps {
			cfg.DownloadLimitKBps = rtDownKB
		}
	}
	if rtUp > 0 {
		rtUpKB := int(min(max((rtUp+1023)/1024, 1), 10_000_000))
		if cfg.UploadLimitKBps <= 0 || rtUpKB < cfg.UploadLimitKBps {
			cfg.UploadLimitKBps = rtUpKB
		}
	}
	return cfg
}

func (s *Service) reapplyTorrentRuntimeLimits(ctx context.Context) {
	s.bt.mu.Lock()
	eng := s.bt.engine
	ready := eng != nil && s.bt.applied && !s.bt.closed
	s.bt.mu.Unlock()
	if ready {
		_ = s.applyTorrentSettings(ctx, eng)
	}
}

// TorrentProtocolChanged re-applies the engine settings after the workspace profile changes, so
// switching to Usenet only stops every built-in torrent and switching back starts them again.
func (s *Service) TorrentProtocolChanged(ctx context.Context) {
	if s.TorrentSettings(ctx).Enabled {
		if err := s.enableBuiltInTorrentClient(ctx); err != nil {
			slog.Warn("could not turn the built-in torrent client on again", "err", err)
		}
	}
	s.bt.mu.Lock()
	eng := s.bt.engine
	s.bt.mu.Unlock()
	if eng != nil {
		_ = s.applyTorrentSettings(ctx, eng)
	}
}

func (s *Service) ensureBuiltInTorrentClient(ctx context.Context) error {
	var n int
	if err := s.db.ReadMain().QueryRowContext(ctx,
		"SELECT COUNT(*) FROM download_clients WHERE lower(kind) = ?", ClientKindVibarrTorrent,
	).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	_, err := s.AddClient(ctx, AddClientInput{Name: builtInTorrentName, Kind: ClientKindVibarrTorrent, BaseURL: builtInTorrentURL})
	return err
}

// enableBuiltInTorrentClient turns the client that CutoffProtocols turned off on again, once
// torrents are allowed.
func (s *Service) enableBuiltInTorrentClient(ctx context.Context) error {
	if s.ProtocolAllowed(ctx, "torrent") != nil {
		return nil
	}
	var id int64
	err := s.db.ReadMain().QueryRowContext(ctx,
		"SELECT id FROM download_clients WHERE lower(kind) = ? AND enabled = 0 LIMIT 1", ClientKindVibarrTorrent,
	).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	on := true
	_, err = s.PatchClient(ctx, id, PatchClientInput{Enabled: &on})
	return err
}

func (s *Service) hasBuiltInTorrentClient(ctx context.Context, exceptID int64) bool {
	var n int
	_ = s.db.ReadMain().QueryRowContext(ctx,
		"SELECT COUNT(*) FROM download_clients WHERE lower(kind) = ? AND id <> ?", ClientKindVibarrTorrent, exceptID,
	).Scan(&n)
	return n > 0
}

// submitBuiltInTorrent hands a fetched .torrent file or a magnet link to the built-in engine.
func (s *Service) submitBuiltInTorrent(ctx context.Context, c clientCreds, title, link string, payload fetchedPayload) (string, string, error) {
	eng := s.BuiltInTorrent(ctx)
	opts := torrent.AddOptions{Title: title, Category: c.Category}
	var st torrent.TorrentStatus
	var err error
	switch {
	case len(payload.Bytes) > 0:
		st, err = eng.AddTorrentBytes(payload.Bytes, opts)
	case strings.HasPrefix(strings.ToLower(strings.TrimSpace(link)), "magnet:"):
		st, err = eng.AddMagnet(link, opts)
	default:
		return "", "", errors.New("Vibarr Built-In Torrent needs a .torrent file or a magnet link")
	}
	if err != nil {
		if errors.Is(err, torrent.ErrDisabled) || errors.Is(err, torrent.ErrClosed) || errors.Is(err, torrent.ErrTooMany) {
			return "", "", err
		}
		return "", "", fmt.Errorf("Vibarr Built-In Torrent rejected the torrent: %w", err)
	}
	return st.InfoHash, "queued in Vibarr Built-In Torrent", nil
}

// AddBuiltInTorrent adds a magnet link or .torrent file directly (owner manual grabs).
func (s *Service) AddBuiltInTorrent(ctx context.Context, magnet string, torrentFile []byte, title, category string) (torrent.TorrentStatus, error) {
	if err := s.ProtocolAllowed(ctx, "torrent"); err != nil {
		return torrent.TorrentStatus{}, err
	}
	if blocked, berr := s.IsReleaseBlocklisted(ctx, title); berr == nil && blocked {
		return torrent.TorrentStatus{}, ErrReleaseBlocklisted
	}
	s.gateMu.RLock()
	gate := s.torrentGate
	s.gateMu.RUnlock()
	if gate != nil {
		if err := gate.CheckTorrent(ctx, grabSourceFromContext(ctx), firstNonEmpty(title, "manual torrent")); err != nil {
			return torrent.TorrentStatus{}, err
		}
	}
	eng := s.BuiltInTorrent(ctx)
	opts := torrent.AddOptions{Title: title, Category: firstNonEmpty(strings.TrimSpace(category), "vibarr")}
	defer s.invalidateLiveView()
	var st torrent.TorrentStatus
	var err error
	if len(torrentFile) > 0 {
		st, err = eng.AddTorrentBytes(torrentFile, opts)
	} else {
		st, err = eng.AddMagnet(magnet, opts)
	}
	if err != nil {
		return st, err
	}
	// Without the built-in client the queue never lists this torrent.
	if cerr := s.ensureBuiltInTorrentClient(ctx); cerr != nil {
		slog.Warn("built-in torrent client could not be added", "error", cerr.Error())
	}
	return st, nil
}

// builtInTorrentState maps an engine status to the queue's state and text. The queue shows what
// follows " - " beside the state word, so the reason a torrent is not moving goes there.
func builtInTorrentState(st torrent.TorrentStatus) (state, status string) {
	switch st.State {
	case "metadata", "downloading":
		state, status = "downloading", "Downloading"
	case "seeding":
		state, status = "seeding", "Seeding"
	case "completed":
		state, status = "completed", "Completed"
	case "paused":
		state, status = "paused", "Paused"
	case "queued":
		state, status = "queued", "Queued"
	case "checking":
		state, status = "checking", "Checking files"
	default:
		state, status = "error", firstNonEmpty(st.Error, "Error")
	}
	switch {
	case st.VPNBlocked:
		status += " - Waiting for the VPN"
	case st.State == "metadata":
		status = fmt.Sprintf("%s - Fetching metadata, %d peers", status, st.Peers)
	case state != "error" && st.TotalBytes > 0 && !st.Complete:
		status = fmt.Sprintf("%s - %d peers (%d seeds)", status, st.Peers, st.Seeds)
	}
	return state, status
}

// pollBuiltInTorrentQueue lists every built-in torrent for the unified queue.
func (s *Service) pollBuiltInTorrentQueue(ctx context.Context, c clientCreds) []LiveQueueItem {
	list := s.BuiltInTorrent(ctx).List()
	out := make([]LiveQueueItem, 0, len(list))
	for pos, st := range list {
		state, status := builtInTorrentState(st)
		total := float64(st.TotalBytes) / (1024 * 1024)
		rem := float64(max(st.TotalBytes-st.DoneBytes, 0)) / (1024 * 1024)
		stalled, reason := st.State == "error", ""
		if stalled {
			reason = st.Error
		}
		out = append(out, LiveQueueItem{
			ClientID: c.ID, ClientName: c.Name, Kind: ClientKindVibarrTorrent, Protocol: "torrent",
			ExternalID: st.InfoHash, Title: firstNonEmpty(st.Title, st.Name), Category: st.Category,
			Status: status, State: state, Paused: st.State == "paused",
			Priority: "normal", PriorityNum: 2, QueuePosition: pos,
			ProgressPct: st.Progress * 100, SizeMB: total, RemainingMB: rem,
			SpeedKBps: float64(st.DownloadRate) / 1024, UploadKBps: float64(st.UploadRate) / 1024,
			ETASeconds: st.ETASeconds, Ratio: st.Ratio, SeedSeconds: st.SeedSeconds, AddedAt: st.AddedAt,
			Stalled: stalled, StallReason: reason,
			Caps: ItemCaps{Pause: true},
		})
	}
	return out
}

// pollBuiltInTorrentCompleted reports finished (and failed) built-in torrents for import.
func (s *Service) pollBuiltInTorrentCompleted(ctx context.Context, c clientCreds) []CompletedDownload {
	out := []CompletedDownload{}
	eng := s.BuiltInTorrent(ctx)
	for _, st := range eng.List() {
		if st.State == "completed" && st.Complete && s.builtInTorrentFullyImported(ctx, c.ID, st.InfoHash) {
			if err := eng.Remove(st.InfoHash, true); err != nil && !errors.Is(err, torrent.ErrNotFound) {
				slog.Warn("finished built-in torrent could not be cleaned up", "torrent", firstNonEmpty(st.Title, st.Name), "error", err.Error())
			} else {
				s.invalidateLiveView()
				continue
			}
		}
		item := CompletedDownload{
			ClientID: c.ID, ClientName: c.Name, Kind: ClientKindVibarrTorrent, ExternalID: st.InfoHash,
			Name: firstNonEmpty(st.Title, st.Name), Category: st.Category, OutputPath: st.ContentPath, SizeBytes: st.TotalBytes,
		}
		switch {
		case st.Complete:
		case st.State == "error":
			item.Failed = true
			item.FailReason = st.Error
			item.LocalFault = strings.HasPrefix(st.Error, "could not")
		default:
			continue
		}
		out = append(out, item)
	}
	return out
}

// PartialImportPrefix marks an imported download that left unmatched videos in its download folder,
// so finished-torrent and aged-Usenet cleanup keep those files untouched.
const PartialImportPrefix = "partial_import:"

// PartialImportMarker formats the stored note for a download with leftBehind unplaced video files.
func PartialImportMarker(leftBehind int) string {
	if leftBehind <= 0 {
		return ""
	}
	return fmt.Sprintf("%s %d video file(s) left in download folder", PartialImportPrefix, leftBehind)
}

// builtInTorrentFullyImported reports whether Vibarr grabbed this torrent and every download that
// used it is completely in the library (with no leftover unplaced videos), so the files left after
// seeding can go.
func (s *Service) builtInTorrentFullyImported(ctx context.Context, clientID int64, hash string) bool {
	if s.db == nil {
		return false
	}
	var tracked, other int
	err := s.db.ReadMain().QueryRowContext(ctx,
		"SELECT COUNT(*), COALESCE(SUM(CASE WHEN state <> 'imported' OR last_error LIKE ? THEN 1 ELSE 0 END), 0) "+
			"FROM downloads WHERE client_id = ? AND lower(external_id) = lower(?)",
		PartialImportPrefix+"%", clientID, hash,
	).Scan(&tracked, &other)
	return err == nil && tracked > 0 && other == 0
}

func builtInTorrentNotFoundOK(err error) error {
	if errors.Is(err, torrent.ErrNotFound) {
		return nil
	}
	return err
}

// ControlBuiltInTorrent pauses, resumes or rechecks one built-in torrent.
func (s *Service) ControlBuiltInTorrent(ctx context.Context, hash, action string) error {
	if err := ValidateExternalID(ClientKindVibarrTorrent, hash); err != nil {
		return err
	}
	defer s.invalidateLiveView()
	eng := s.BuiltInTorrent(ctx)
	hash = strings.ToLower(hash)
	switch action {
	case "pause":
		return eng.Pause(hash)
	case "resume":
		if err := s.ProtocolAllowed(ctx, "torrent"); err != nil {
			return err
		}
		if err := s.checkTorrentResume(ctx, ClientKindVibarrTorrent, hash); err != nil {
			return err
		}
		return eng.Resume(hash)
	case "recheck":
		return eng.Recheck(hash)
	}
	return ErrUnsupportedAction
}

// RemoveBuiltInTorrent removes one built-in torrent and frees any library item waiting on it.
func (s *Service) RemoveBuiltInTorrent(ctx context.Context, hash string, deleteFiles bool) error {
	if err := ValidateExternalID(ClientKindVibarrTorrent, hash); err != nil {
		return err
	}
	defer s.invalidateLiveView()
	hash = strings.ToLower(hash)
	if err := s.BuiltInTorrent(ctx).Remove(hash, deleteFiles); err != nil {
		return err
	}
	var clientID int64
	if s.db.ReadMain().QueryRowContext(ctx,
		"SELECT id FROM download_clients WHERE lower(kind) = ? ORDER BY id LIMIT 1", ClientKindVibarrTorrent,
	).Scan(&clientID) == nil {
		now := time.Now().UTC().Format(time.RFC3339Nano)
		_ = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
			ReleaseGrabbedTargetsByExternalTx(ctx, tx, clientID, hash, "Removed from Vibarr Built-In Torrent", now)
			return nil
		})
	}
	return nil
}
