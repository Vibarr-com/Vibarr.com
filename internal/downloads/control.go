package downloads

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

var (
	ErrUnsupportedAction = errors.New("action is not supported by this download client")
	ErrClientDisabled    = errors.New("download client is disabled")

	reHexHash40   = regexp.MustCompile(`^[a-fA-F0-9]{40}$`)
	reVibarrNzbID = regexp.MustCompile(`^vibarr_nzb_[A-Za-z0-9_-]+$`)
)

// ValidateExternalID strictly validates a single-item download ID so multi-item tokens ("all", "a|b", "a,b")
// can never affect unrelated items.
func ValidateExternalID(kind, id string) error {
	s := strings.TrimSpace(id)
	if s == "" {
		return errors.New("external_id is required")
	}
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case ClientKindVibarrTorrent:
		if !reHexHash40.MatchString(s) {
			return errors.New("Vibarr Built-In Torrent external_id must be a 40-character hex infohash")
		}
	case ClientKindVibarrUsenet:
		if !reVibarrNzbID.MatchString(s) {
			return errors.New("Vibarr Built-In Usenet external_id must be a valid vibarr_nzb_* ID")
		}
	default:
		return ErrUnsupportedClientKind
	}
	return nil
}

func clientProtocol(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case ClientKindVibarrTorrent:
		return "torrent"
	default:
		return "usenet"
	}
}

// RemovedByOwnerReason is the failure text of a download the owner took out of the queue by hand.
const RemovedByOwnerReason = "Removed from Download Manager"

// RemovedByOwner reports whether a failure text marks a download or built-in torrent the owner removed by hand.
func RemovedByOwner(failure string) bool {
	return failure == RemovedByOwnerReason || failure == "Removed from Vibarr Built-In Torrent"
}

type ControlItemInput struct {
	ClientID   int64  `json:"client_id"`
	ExternalID string `json:"external_id"`
	Action     string `json:"action"`             // pause | resume | top | up | down | bottom | priority | sequential | remove
	Priority   string `json:"priority,omitempty"` // force | high | normal | low (for action=priority)
	// CurrentPos and QueueLen are sent by the queue view; the built-in queues reorder by ID alone.
	CurrentPos   int    `json:"current_pos,omitempty"`
	QueueLen     int    `json:"queue_len,omitempty"`
	DeleteFiles  bool   `json:"delete_files,omitempty"`  // for action=remove
	Blocklist    bool   `json:"blocklist,omitempty"`     // for action=remove
	ReleaseTitle string `json:"release_title,omitempty"` // fallback title if not in downloads table
}

type ControlResult struct {
	OK     bool   `json:"ok"`
	Action string `json:"action"`
	Detail string `json:"detail"`
}

func (s *Service) findClient(ctx context.Context, clientID int64) (clientCreds, error) {
	c, err := s.getCreds(ctx, clientID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return clientCreds{}, fmt.Errorf("download client %d not found", clientID)
		}
		return clientCreds{}, err
	}
	if err := s.ProtocolAllowed(ctx, clientProtocol(c.Kind)); err != nil {
		return clientCreds{}, err
	}
	return c, nil
}

// checkTorrentResume applies the VPN kill switch to resuming torrents, the same as to new grabs.
func (s *Service) checkTorrentResume(ctx context.Context, kind, release string) error {
	if clientProtocol(kind) != "torrent" {
		return nil
	}
	s.gateMu.RLock()
	gate := s.torrentGate
	s.gateMu.RUnlock()
	if gate == nil {
		return nil
	}
	return gate.CheckTorrent(ctx, grabSourceFromContext(ctx), release)
}

// ControlItem executes a validated single-item download manager action on a built-in downloader.
func (s *Service) ControlItem(ctx context.Context, in ControlItemInput) (ControlResult, error) {
	defer s.invalidateLiveView()
	action := strings.ToLower(strings.TrimSpace(in.Action))
	if in.ClientID <= 0 {
		return ControlResult{}, errors.New("client_id is required")
	}
	c, err := s.findClient(ctx, in.ClientID)
	if err != nil {
		return ControlResult{}, err
	}
	extID := strings.TrimSpace(in.ExternalID)
	if err := ValidateExternalID(c.Kind, extID); err != nil {
		return ControlResult{}, err
	}

	switch action {
	case "pause", "resume":
		isPause := action == "pause"
		if !isPause {
			if err := s.checkTorrentResume(ctx, c.Kind, extID); err != nil {
				return ControlResult{}, err
			}
		}
		switch c.Kind {
		case ClientKindVibarrUsenet:
			err = s.native.PauseJob(extID, isPause)
		case ClientKindVibarrTorrent:
			if isPause {
				err = s.BuiltInTorrent(ctx).Pause(extID)
			} else {
				err = s.BuiltInTorrent(ctx).Resume(extID)
			}
		}
		if err != nil {
			return ControlResult{}, err
		}
		return ControlResult{OK: true, Action: action, Detail: fmt.Sprintf("%s sent to %s", strings.ToUpper(action[:1])+action[1:], c.Name)}, nil

	case "top", "up", "down", "bottom":
		if c.Kind == ClientKindVibarrTorrent {
			return ControlResult{}, fmt.Errorf("%w: Vibarr Built-In Torrent runs torrents in the order they were added", ErrUnsupportedAction)
		}
		if err := s.native.Reorder(extID, action); err != nil {
			return ControlResult{}, err
		}
		return ControlResult{OK: true, Action: action, Detail: fmt.Sprintf("Moved %s in %s queue", action, c.Name)}, nil

	case "priority":
		prio := strings.ToLower(strings.TrimSpace(in.Priority))
		switch prio {
		case "force", "high", "normal", "low":
		default:
			return ControlResult{}, errors.New("priority must be force, high, normal, or low")
		}
		if c.Kind == ClientKindVibarrTorrent {
			return ControlResult{}, fmt.Errorf("%w: Vibarr Built-In Torrent does not use priority levels", ErrUnsupportedAction)
		}
		if err := s.native.SetPriority(extID, prio); err != nil {
			return ControlResult{}, err
		}
		return ControlResult{OK: true, Action: action, Detail: fmt.Sprintf("Priority set to %s on %s", strings.ToUpper(prio), c.Name)}, nil

	case "remove":
		// Look up canonical release title in downloads table if available so blocklist matches exact indexer title.
		blTitle := strings.TrimSpace(in.ReleaseTitle)
		if s.db != nil && s.db.Main != nil {
			var dbTitle string
			if s.db.ReadMain().QueryRowContext(
				ctx,
				"SELECT release_title FROM downloads WHERE client_id = ? AND lower(external_id) = lower(?) ORDER BY id DESC LIMIT 1",
				c.ID, extID,
			).Scan(&dbTitle) == nil && strings.TrimSpace(dbTitle) != "" {
				blTitle = strings.TrimSpace(dbTitle)
			}
		}
		if err := s.removeFromClient(ctx, c.ID, extID, in.DeleteFiles, true); err != nil {
			return ControlResult{}, err
		}
		if s.db != nil && s.db.Main != nil {
			now := time.Now().UTC().Format(time.RFC3339Nano)
			_ = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
				ReleaseGrabbedTargetsByExternalTx(ctx, tx, c.ID, extID, RemovedByOwnerReason, now)
				return nil
			})
		}
		if in.Blocklist && blTitle != "" {
			_ = s.addReleaseBlocklist(ctx, blTitle, "Removed & blocklisted from Download Manager")
		}
		detail := fmt.Sprintf("Removed from %s", c.Name)
		if in.DeleteFiles {
			detail += " (files deleted)"
		}
		if in.Blocklist && blTitle != "" {
			detail += " & added to release blocklist"
		}
		return ControlResult{OK: true, Action: action, Detail: detail}, nil

	default:
		return ControlResult{}, errors.New("action must be pause, resume, top, up, down, bottom, priority, or remove")
	}
}

func (s *Service) addReleaseBlocklist(ctx context.Context, releaseTitle, reason string) error {
	if s.db == nil || s.db.Main == nil || strings.TrimSpace(releaseTitle) == "" {
		return nil
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		var exists int
		_ = tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM release_blocklist WHERE lower(release_title) = lower(?)", releaseTitle).Scan(&exists)
		if exists > 0 {
			return nil
		}
		_, err := tx.ExecContext(
			ctx,
			"INSERT INTO release_blocklist (release_title, reason, created_at) VALUES (?, ?, ?)",
			releaseTitle, reason, now,
		)
		return err
	})
}

// PauseTorrentClients stops all torrents on every enabled torrent client.
func (s *Service) PauseTorrentClients(ctx context.Context) error {
	return s.pauseTorrentClients(ctx, true)
}

// PauseExternalTorrentClients stops all torrents on every enabled torrent client except the
// built-in engine, which holds its own traffic while the VPN is down and carries on afterwards.
func (s *Service) PauseExternalTorrentClients(ctx context.Context) error {
	return s.pauseTorrentClients(ctx, false)
}

func (s *Service) pauseTorrentClients(ctx context.Context, builtIn bool) error {
	all, err := s.listCreds(ctx)
	if err != nil {
		return err
	}
	var errs []string
	for _, c := range all {
		if !c.Enabled || clientProtocol(c.Kind) != "torrent" || (!builtIn && c.Kind == ClientKindVibarrTorrent) {
			continue
		}
		if _, err := s.ControlBulk(ctx, c.ID, "pause_all"); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, " · "))
	}
	return nil
}

// ControlBulk executes pause_all or resume_all on a specific client (clientID > 0) or all enabled allowed clients (clientID == 0).
func (s *Service) ControlBulk(ctx context.Context, clientID int64, action string) (ControlResult, error) {
	defer s.invalidateLiveView()
	act := strings.ToLower(strings.TrimSpace(action))
	if act != "pause_all" && act != "resume_all" {
		return ControlResult{}, errors.New("action must be pause_all or resume_all")
	}
	isPause := act == "pause_all"
	var targets []clientCreds
	if clientID > 0 {
		c, err := s.findClient(ctx, clientID)
		if err != nil {
			return ControlResult{}, err
		}
		targets = []clientCreds{c}
	} else {
		all, err := s.listCreds(ctx)
		if err != nil {
			return ControlResult{}, err
		}
		for _, c := range all {
			if !c.Enabled {
				continue
			}
			if s.ProtocolAllowed(ctx, clientProtocol(c.Kind)) != nil {
				continue
			}
			targets = append(targets, c)
		}
	}
	if len(targets) == 0 {
		return ControlResult{}, errors.New("no enabled download clients available")
	}

	okCount := 0
	var errs []string
	for _, c := range targets {
		if !isPause {
			if gerr := s.checkTorrentResume(ctx, c.Kind, "resume_all"); gerr != nil {
				errs = append(errs, fmt.Sprintf("%s: %s", c.Name, RedactError(gerr, c.Secret)))
				continue
			}
		}
		switch c.Kind {
		case ClientKindVibarrUsenet:
			if s.native != nil {
				s.native.PauseAll(isPause)
			}
		case ClientKindVibarrTorrent:
			s.BuiltInTorrent(ctx).PauseAll(isPause)
		}
		okCount++
	}
	if okCount == 0 && len(errs) > 0 {
		return ControlResult{}, errors.New(strings.Join(errs, " · "))
	}
	verb := "Resumed"
	if isPause {
		verb = "Paused"
	}
	detail := fmt.Sprintf("%s %d client(s)", verb, okCount)
	if len(errs) > 0 {
		detail += " (partial errors: " + strings.Join(errs, "; ") + ")"
	}
	return ControlResult{OK: true, Action: act, Detail: detail}, nil
}
