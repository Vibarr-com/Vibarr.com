package downloads

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/torrent"
)

// ErrAlreadyInLibrary is returned when the movie or episode of a kept stream already has its file.
var ErrAlreadyInLibrary = errors.New("this title is already in your library, so nothing was downloaded")

// KeptStream is an on-demand stream the owner wants in the library.
type KeptStream struct {
	TitleID      int64
	EpisodeID    int64
	Movie        bool
	ReleaseTitle string
	SizeBytes    int64
}

// KeepUsenetStream queues the release of a stream in the built-in Usenet downloader and returns
// the id of its download, which the importer follows like any other.
func (s *Service) KeepUsenetStream(ctx context.Context, in KeptStream, nzb []byte) (int64, error) {
	return s.keepStream(ctx, in, "usenet", ClientKindVibarrUsenet, func(ctx context.Context, c clientCreds, title string) (string, error) {
		return s.native.Submit(ctx, c, title, nzb)
	})
}

// KeepTorrentStream continues a stream in the built-in torrent client, starting with the pieces
// readPiece still has, and returns the id of its download.
func (s *Service) KeepTorrentStream(ctx context.Context, in KeptStream, mi *torrent.MetaInfo, readPiece func(idx int) ([]byte, bool)) (int64, error) {
	if mi == nil {
		return 0, errors.New("the torrent's file list is not known yet")
	}
	if strings.TrimSpace(in.ReleaseTitle) == "" {
		in.ReleaseTitle = mi.Name
	}
	return s.keepStream(ctx, in, "torrent", ClientKindVibarrTorrent, func(ctx context.Context, c clientCreds, title string) (string, error) {
		st, err := s.BuiltInTorrent(ctx).ImportSeededPieces(mi, torrent.AddOptions{Title: title, Category: c.Category}, readPiece)
		return st.InfoHash, err
	})
}

func (s *Service) keepStream(ctx context.Context, in KeptStream, protocol, kind string, submit func(context.Context, clientCreds, string) (string, error)) (int64, error) {
	title := strings.TrimSpace(in.ReleaseTitle)
	if title == "" {
		return 0, errors.New("the release of this stream has no name")
	}
	if err := s.ProtocolAllowed(ctx, protocol); err != nil {
		return 0, err
	}
	if blocked, err := s.IsReleaseBlocklisted(ctx, title); err == nil && blocked {
		return 0, ErrReleaseBlocklisted
	}
	release, ok := s.acquireInFlight(title)
	if !ok {
		return 0, &DuplicateError{State: "grabbing"}
	}
	defer release()
	if id, _, dup := s.findActiveDuplicate(ctx, title, true); dup {
		return id, nil
	}
	target, err := s.keepTarget(ctx, in)
	if err != nil {
		return 0, err
	}
	if protocol == "torrent" {
		s.gateMu.RLock()
		gate := s.torrentGate
		s.gateMu.RUnlock()
		if gate != nil {
			if err := gate.CheckTorrent(ctx, grabSourceFromContext(ctx), title); err != nil {
				return 0, err
			}
		}
		if !s.TorrentSettings(ctx).Enabled {
			return 0, torrent.ErrDisabled
		}
		if err := s.ensureBuiltInTorrentClient(ctx); err != nil {
			return 0, err
		}
	}
	client, err := s.keepClient(ctx, protocol, kind)
	if err != nil {
		return 0, err
	}

	// The record is written first, so a crash in between never loses track of the download.
	row, err := s.insertDownload(ctx, target, title, protocol, "pending_dispatch", "", &client, "", in.SizeBytes, 0)
	if err != nil {
		return 0, fmt.Errorf("record the download: %w", err)
	}
	extID, err := submit(ctx, client, title)
	if err != nil {
		_ = s.deletePendingDispatch(ctx, row.ID)
		return 0, err
	}
	if err := s.finalizeDispatchedDownload(ctx, row.ID, extID); err != nil {
		return 0, fmt.Errorf("the download started but could not be recorded: %w", err)
	}
	s.markTargetGrabbed(ctx, target)
	return row.ID, nil
}

func (s *Service) keepClient(ctx context.Context, protocol, kind string) (clientCreds, error) {
	clients, err := s.enabledForProtocol(ctx, protocol)
	if err != nil {
		return clientCreds{}, err
	}
	for _, c := range clients {
		if c.Kind == kind {
			return c, nil
		}
	}
	if kind == ClientKindVibarrTorrent {
		return clientCreds{}, errors.New("the Vibarr Built-In Torrent client is switched off")
	}
	return clientCreds{}, errors.New("no enabled Vibarr Built-In Usenet server is configured")
}

// keepTarget finds the episode or the movie version the kept file belongs to. A file that is
// already in the library is never replaced: a stream may well be the worse copy.
func (s *Service) keepTarget(ctx context.Context, in KeptStream) (DownloadTarget, error) {
	var target DownloadTarget
	db := s.db.ReadMain()
	if in.EpisodeID > 0 {
		var titleID int64
		var status string
		err := db.QueryRowContext(ctx, "SELECT title_id, status FROM episodes WHERE id = ?", in.EpisodeID).Scan(&titleID, &status)
		switch {
		case err == nil && status == "available":
			return target, ErrAlreadyInLibrary
		case err == nil:
			return DownloadTarget{TitleID: &titleID, EpisodeID: in.EpisodeID}, nil
		case !errors.Is(err, sql.ErrNoRows):
			return target, err
		}
	}
	if in.TitleID <= 0 {
		return target, nil
	}
	var titleID int64
	if err := db.QueryRowContext(ctx, "SELECT id FROM titles WHERE id = ?", in.TitleID).Scan(&titleID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return target, nil
		}
		return target, err
	}
	target.TitleID = &titleID
	if !in.Movie {
		return target, nil
	}
	var status string
	err := db.QueryRowContext(ctx,
		"SELECT id, status FROM slots WHERE title_id = ? ORDER BY CASE status WHEN 'missing' THEN 0 WHEN 'available' THEN 2 ELSE 1 END, id LIMIT 1",
		titleID).Scan(&target.SlotID, &status)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return target, err
	}
	if status == "available" {
		return target, ErrAlreadyInLibrary
	}
	return target, nil
}

// markTargetGrabbed keeps the automatic search from downloading a second copy.
func (s *Service) markTargetGrabbed(ctx context.Context, target DownloadTarget) {
	table, id := "slots", target.SlotID
	if target.EpisodeID > 0 {
		table, id = "episodes", target.EpisodeID
	}
	if id <= 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_ = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE "+table+" SET status = 'grabbed', updated_at = ? WHERE id = ? AND status != 'available'",
			time.Now().UTC().Format(time.RFC3339Nano), id)
		return err
	})
}
