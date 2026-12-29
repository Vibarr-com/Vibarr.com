package downloads

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/nntp"
)

// ErrUnsupportedClientKind is returned for any download client kind other than the built-in ones.
var ErrUnsupportedClientKind = errors.New("only Vibarr built-in Usenet and BitTorrent downloaders are supported")

// IsSupportedClientKind reports whether kind is one of Vibarr's built-in downloaders.
func IsSupportedClientKind(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case ClientKindVibarrUsenet, ClientKindVibarrTorrent:
		return true
	}
	return false
}

// supportedKindsSQL limits client queries to the built-in downloaders.
const supportedKindsSQL = "lower(kind) IN ('" + ClientKindVibarrUsenet + "','" + ClientKindVibarrTorrent + "')"

type ItemCaps struct {
	Pause      bool     `json:"pause"`
	Reorder    bool     `json:"reorder"`
	Priorities []string `json:"priorities,omitempty"` // subset of ["force","high","normal","low"]
	Sequential bool     `json:"sequential,omitempty"`
}

type LiveQueueItem struct {
	ClientID      int64    `json:"client_id"`
	ClientName    string   `json:"client_name"`
	Kind          string   `json:"kind"`
	Protocol      string   `json:"protocol"` // usenet | torrent
	ExternalID    string   `json:"external_id"`
	Title         string   `json:"title"`
	Category      string   `json:"category,omitempty"`
	Status        string   `json:"status"`
	State         string   `json:"state"` // downloading | queued | paused | unpacking | checking | seeding | error
	Paused        bool     `json:"paused"`
	Priority      string   `json:"priority"`     // force | high | normal | low
	PriorityNum   int      `json:"priority_num"` // 4=force, 3=high, 2=normal, 1=low
	QueuePosition int      `json:"queue_position"`
	ProgressPct   float64  `json:"progress_pct"`
	SizeMB        float64  `json:"size_mb"`
	RemainingMB   float64  `json:"remaining_mb"`
	SpeedKBps     float64  `json:"speed_kbps,omitempty"`
	UploadKBps    float64  `json:"upload_kbps,omitempty"`
	ETASeconds    int64    `json:"eta_seconds"`
	HealthPct     float64  `json:"health_pct,omitempty"`
	Ratio         float64  `json:"ratio,omitempty"`
	SeedSeconds   int64    `json:"seed_seconds,omitempty"`
	SeqDL         bool     `json:"seq_dl,omitempty"`
	AddedAt       int64    `json:"added_at,omitempty"`
	Stalled       bool     `json:"stalled"`
	StallReason   string   `json:"stall_reason,omitempty"`
	Caps          ItemCaps `json:"caps"`
}

type ClientTestResult struct {
	ClientID  int64  `json:"client_id"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	OK        bool   `json:"ok"`
	Version   string `json:"version,omitempty"`
	LatencyMS int64  `json:"latency_ms"`
	Detail    string `json:"detail"`
}

type clientCreds struct {
	ID       int64
	Name     string
	Kind     string
	BaseURL  string
	Username string
	Secret   string
	Category string
	Enabled  bool
	Routing  clientRouting
}

const clientCredsColumns = "id, name, kind, base_url, username, secret, category, enabled, "

func (s *Service) listCreds(ctx context.Context) ([]clientCreds, error) {
	rows, err := s.db.ReadMain().QueryContext(ctx, "SELECT "+clientCredsColumns+clientRoutingColumns+" FROM download_clients WHERE "+supportedKindsSQL+" ORDER BY id ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []clientCreds{}
	for rows.Next() {
		var c clientCreds
		var en int
		if err := rows.Scan(append([]any{&c.ID, &c.Name, &c.Kind, &c.BaseURL, &c.Username, &c.Secret, &c.Category, &en}, c.Routing.scanDest()...)...); err != nil {
			return nil, err
		}
		c.Secret = s.db.MustDecryptSecret("download_clients.secret", c.Secret)
		c.Enabled = en != 0
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Service) getCreds(ctx context.Context, id int64) (clientCreds, error) {
	var c clientCreds
	var en int
	err := s.db.ReadMain().QueryRowContext(ctx,
		"SELECT "+clientCredsColumns+clientRoutingColumns+" FROM download_clients WHERE id = ? AND "+supportedKindsSQL, id,
	).Scan(append([]any{&c.ID, &c.Name, &c.Kind, &c.BaseURL, &c.Username, &c.Secret, &c.Category, &en}, c.Routing.scanDest()...)...)
	if err == nil {
		c.Secret = s.db.MustDecryptSecret("download_clients.secret", c.Secret)
	}
	c.Enabled = en != 0
	return c, err
}

// TestClientDraft tests unsaved download client credentials before saving.
func (s *Service) TestClientDraft(ctx context.Context, in AddClientInput) (ClientTestResult, error) {
	kind := strings.ToLower(strings.TrimSpace(in.Kind))
	if !IsSupportedClientKind(kind) {
		return ClientTestResult{}, ErrUnsupportedClientKind
	}
	baseURL := NormalizeClientURL(kind, in.BaseURL)
	if err := validateClientURL(kind, baseURL); err != nil {
		return ClientTestResult{}, err
	}
	sec := strings.TrimSpace(in.Secret)
	if sec == "" {
		sec = strings.TrimSpace(in.APISecret)
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = kind
	}
	return s.testCreds(ctx, clientCreds{
		Name:     name,
		Kind:     kind,
		BaseURL:  baseURL,
		Username: strings.TrimSpace(in.Username),
		Secret:   sec,
		Category: strings.TrimSpace(in.Category),
		Enabled:  true,
	}), nil
}

// TestClient verifies connectivity and credentials for a configured download client.
func (s *Service) TestClient(ctx context.Context, clientID int64) (ClientTestResult, error) {
	c, err := s.getCreds(ctx, clientID)
	if errors.Is(err, sql.ErrNoRows) {
		var name, kind string
		if s.db.ReadMain().QueryRowContext(ctx, "SELECT name, kind FROM download_clients WHERE id = ?", clientID).Scan(&name, &kind) == nil {
			return ClientTestResult{ClientID: clientID, Name: name, Kind: kind, Detail: fmt.Sprintf("%q: %s", name, RetiredClientDetail(kind))}, nil
		}
	}
	if err != nil {
		return ClientTestResult{}, err
	}
	return s.testCreds(ctx, c), nil
}

// DownloaderReadiness counts the downloaders that can take a new download right now.
type DownloaderReadiness struct {
	ReadyUsenet  int `json:"ready_usenet"`
	ReadyTorrent int `json:"ready_torrent"`
	Retired      int `json:"retired"`
}

// Readiness reports, per protocol, how many switched-on built-in downloaders the workspace allows,
// and how many clients are left over from an older version.
func (s *Service) Readiness(ctx context.Context) DownloaderReadiness {
	var out DownloaderReadiness
	clients, err := s.ListClients(ctx)
	if err != nil {
		return out
	}
	usenetOK := s.ProtocolAllowed(ctx, "nzb") == nil
	torrentOK := s.ProtocolAllowed(ctx, "torrent") == nil && s.TorrentSettings(ctx).Enabled
	for _, c := range clients {
		switch {
		case c.Retired:
			out.Retired++
		case !c.Enabled:
		case c.Kind == ClientKindVibarrUsenet && usenetOK:
			out.ReadyUsenet++
		case c.Kind == ClientKindVibarrTorrent && torrentOK:
			out.ReadyTorrent++
		}
	}
	return out
}

// RetiredClientDetail explains a download client entry saved by an older version that Vibarr no longer uses.
func RetiredClientDetail(kind string) string {
	label := RetiredClientLabel(kind)
	todo := "add your Usenet provider login (the one " + label + " used) under Settings → Downloaders"
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "qbittorrent", "transmission", "deluge":
		todo = "turn on the built-in torrent client under Settings → Downloaders"
	}
	return label + " is no longer supported: Vibarr now downloads by itself. To keep downloading, " + todo + ", then remove this entry."
}

// RetiredClientLabel is the product name of a download client kind saved by an older version.
func RetiredClientLabel(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "sabnzbd":
		return "SABnzbd"
	case "nzbget":
		return "NZBGet"
	case "qbittorrent":
		return "qBittorrent"
	case "transmission":
		return "Transmission"
	case "deluge":
		return "Deluge"
	}
	if k := strings.TrimSpace(kind); k != "" {
		return k
	}
	return "This download client"
}

// CountUsableClients counts the saved downloaders Vibarr can use, leaving out entries from older versions.
func CountUsableClients(clients []ClientConfig) int {
	n := 0
	for _, c := range clients {
		if IsSupportedClientKind(c.Kind) {
			n++
		}
	}
	return n
}

func (s *Service) testCreds(ctx context.Context, c clientCreds) ClientTestResult {
	start := time.Now()
	c.BaseURL = NormalizeClientURL(c.Kind, c.BaseURL)
	res := ClientTestResult{ClientID: c.ID, Name: c.Name, Kind: c.Kind}
	finish := func(r ClientTestResult) ClientTestResult {
		r.LatencyMS = time.Since(start).Milliseconds()
		return r
	}

	switch c.Kind {
	case ClientKindVibarrTorrent:
		if perr := s.ProtocolAllowed(ctx, "torrent"); perr != nil {
			res.Detail = perr.Error()
			return finish(res)
		}
		eng := s.BuiltInTorrent(ctx)
		st := eng.Stats()
		vpnOK, vpnReason := true, ""
		if st.Enabled && st.VPNRequired {
			vpnOK, vpnReason = eng.CheckVPN(ctx)
		}
		switch {
		case !st.Enabled:
			res.Detail = "Vibarr Built-In Torrent is turned off in Settings → Downloaders → Built-In Torrent"
		case !vpnOK:
			res.Detail = "Vibarr Built-In Torrent is switched on, but it will not download anything until your VPN is connected (" + vpnReason + "). Set up or fix the VPN under Settings → VPN & Webhooks."
		default:
			res.OK = true
			res.Version = "built-in"
			res.Detail = fmt.Sprintf("Vibarr Built-In Torrent is ready (peer port %d)", st.ListenPort)
		}
		return finish(res)
	case ClientKindVibarrUsenet:
		cfg, perr := nntp.ParseServerURL(c.BaseURL)
		if perr != nil {
			res.Detail = perr.Error()
			return finish(res)
		}
		cfg.Username = c.Username
		cfg.Password = c.Secret
		cfg.Timeout = 10 * time.Second
		if s.native != nil {
			cfg.DialControl = s.native.dialControl()
		}
		greeting, _, terr := nntp.TestConnection(ctx, cfg)
		if terr != nil {
			res.Detail = RedactString(terr.Error(), c.Secret)
			return finish(res)
		}
		res.OK = true
		proto := "NNTPS (TLS)"
		if !cfg.TLS {
			proto = "NNTP"
		}
		res.Version = fmt.Sprintf("%s · %d conns", proto, cfg.MaxConns)
		if greeting != "" {
			res.Detail = fmt.Sprintf("Connected via %s (%d conns) — %s", proto, cfg.MaxConns, greeting)
		} else {
			res.Detail = fmt.Sprintf("Connected to %s:%d via %s (%d conns)", cfg.Host, cfg.Port, proto, cfg.MaxConns)
		}
		return finish(res)
	}
	res.Detail = ErrUnsupportedClientKind.Error()
	return finish(res)
}

// pollClientQueue reads one built-in downloader's live queue from memory.
func (s *Service) pollClientQueue(ctx context.Context, c clientCreds) []LiveQueueItem {
	switch c.Kind {
	case ClientKindVibarrUsenet:
		if s.native != nil {
			return s.native.PollQueue(c.ID)
		}
	case ClientKindVibarrTorrent:
		return s.pollBuiltInTorrentQueue(ctx, c)
	}
	return nil
}

// PollLiveQueues lists the active downloads of every built-in downloader. A switched-off
// downloader only takes no new downloads, so the ones it already has are listed too.
func (s *Service) PollLiveQueues(ctx context.Context) ([]LiveQueueItem, []string) {
	clients, err := s.listCreds(ctx)
	if err != nil {
		return []LiveQueueItem{}, []string{RedactError(err)}
	}
	items := []LiveQueueItem{}
	errs := []string{}
	for _, c := range clients {
		var polled []LiveQueueItem
		if err := runSafe("poll_queue", c.Name, func() {
			polled = s.pollClientQueue(ctx, c)
		}); err != nil {
			errs = append(errs, fmt.Sprintf("%s: %s", c.Name, err.Error()))
			continue
		}
		items = append(items, polled...)
	}
	return items, errs
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return b
}
