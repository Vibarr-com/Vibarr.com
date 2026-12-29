package downloads

import (
	"context"
)

type CompletedDownload struct {
	ClientID   int64  `json:"client_id"`
	ClientName string `json:"client_name"`
	Kind       string `json:"kind"`
	ExternalID string `json:"external_id"`
	Name       string `json:"name"`
	Category   string `json:"category,omitempty"`
	OutputPath string `json:"output_path"`
	SizeBytes  int64  `json:"size_bytes"`
	Failed     bool   `json:"failed"`
	FailReason string `json:"fail_reason,omitempty"`
	// LocalFault marks a failure caused by this install (disk, provider login, a missing tool)
	// rather than by the release, so the release must not be blocklisted for it.
	LocalFault bool `json:"local_fault,omitempty"`
}

// PollCompleted lists finished or failed transfers of every built-in downloader, switched off or not.
func (s *Service) PollCompleted(ctx context.Context) ([]CompletedDownload, []string) {
	clients, err := s.listCreds(ctx)
	if err != nil {
		return []CompletedDownload{}, []string{RedactError(err)}
	}
	items := []CompletedDownload{}
	for _, c := range clients {
		switch c.Kind {
		case ClientKindVibarrUsenet:
			if s.native != nil {
				items = append(items, s.native.PollCompleted(c.ID)...)
			}
		case ClientKindVibarrTorrent:
			items = append(items, s.pollBuiltInTorrentCompleted(ctx, c)...)
		}
	}
	return items, []string{}
}
