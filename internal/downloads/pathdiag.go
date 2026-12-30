package downloads

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ClientPathDiagnostic reports where one enabled built-in downloader saves its downloads.
type ClientPathDiagnostic struct {
	ClientID    int64  `json:"client_id"`
	ClientName  string `json:"client_name"`
	Kind        string `json:"kind"`
	Protocol    string `json:"protocol"`
	Category    string `json:"category"`
	ReportedDir string `json:"reported_dir"`
	Source      string `json:"source"`
	MappedDir   string `json:"mapped_dir,omitempty"`
	Status      string `json:"status"`
	Detail      string `json:"detail"`
}

// PathDiagnosticsReport is returned by GET /api/v1/downloads/path-diagnostics.
type PathDiagnosticsReport struct {
	StagingDir    string                 `json:"staging_dir"`
	StagingExists bool                   `json:"staging_exists"`
	Clients       []ClientPathDiagnostic `json:"clients"`
	CheckedAt     string                 `json:"checked_at"`
}

// DiagnoseClientPaths reports, for each enabled and protocol-allowed built-in downloader, where it
// saves downloads relative to stagingDir.
func (s *Service) DiagnoseClientPaths(ctx context.Context, stagingDir string) PathDiagnosticsReport {
	rep := PathDiagnosticsReport{
		StagingDir: strings.TrimSpace(stagingDir),
		Clients:    []ClientPathDiagnostic{},
		CheckedAt:  time.Now().UTC().Format(time.RFC3339),
	}
	if rep.StagingDir != "" {
		if rs, err := filepath.EvalSymlinks(rep.StagingDir); err == nil {
			if st, serr := os.Stat(rs); serr == nil && st.IsDir() {
				rep.StagingExists = true
			}
		}
	}

	clients, err := s.listCreds(ctx)
	if err != nil {
		return rep
	}
	for _, c := range clients {
		if !c.Enabled || s.ProtocolAllowed(ctx, clientProtocol(c.Kind)) != nil {
			continue
		}
		res := ClientPathDiagnostic{
			ClientID:    c.ID,
			ClientName:  c.Name,
			Kind:        c.Kind,
			Protocol:    clientProtocol(c.Kind),
			Category:    c.Category,
			ReportedDir: rep.StagingDir,
			MappedDir:   rep.StagingDir,
			Source:      "native",
			Status:      "ok",
		}
		if c.Kind == ClientKindVibarrTorrent {
			res.Detail = "Vibarr Built-In Torrent downloads into your Staging folder unless another save folder is set in its settings — no remote path mapping required."
		} else {
			res.Detail = "Vibarr Built-In Usenet downloads directly into your Staging folder — no remote path mapping required."
		}
		rep.Clients = append(rep.Clients, res)
	}
	return rep
}
