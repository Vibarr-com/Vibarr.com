package downloads

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// RemoveFromClient removes a download from its built-in downloader, optionally deleting its partial/local data.
// Automatic clean-ups use it, so a switched-off downloader is left alone.
func (s *Service) RemoveFromClient(ctx context.Context, clientID int64, externalID string, deleteFiles bool) error {
	return s.removeFromClient(ctx, clientID, externalID, deleteFiles, false)
}

func (s *Service) removeFromClient(ctx context.Context, clientID int64, externalID string, deleteFiles, evenIfOff bool) error {
	defer s.invalidateLiveView()
	externalID = strings.TrimSpace(externalID)
	if clientID <= 0 || externalID == "" {
		return errors.New("client_id and external_id are required")
	}
	if strings.EqualFold(externalID, "all") || strings.ContainsAny(externalID, "|,; \t\r\n") {
		return errors.New("invalid external_id: wildcards and multi-item delimiters are not allowed")
	}
	target, err := s.getCreds(ctx, clientID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("download client %d not found", clientID)
		}
		return err
	}
	if !target.Enabled && !evenIfOff {
		return ErrClientDisabled
	}

	switch target.Kind {
	case ClientKindVibarrUsenet:
		return s.native.Remove(externalID, deleteFiles)
	case ClientKindVibarrTorrent:
		if err := ValidateExternalID(target.Kind, externalID); err != nil {
			return err
		}
		return builtInTorrentNotFoundOK(s.BuiltInTorrent(ctx).Remove(externalID, deleteFiles))
	}
	return ErrUnsupportedClientKind
}
