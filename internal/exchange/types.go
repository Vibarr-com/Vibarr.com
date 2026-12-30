package exchange

import "errors"

const (
	ProtocolVersion = 1
	PassPrefix      = "vbrx1."
	TokenPrefix     = "vbrx_"
	PassTokenPrefix = "vbrxp_"
)

var (
	ErrInvalidPass        = errors.New("invalid exchange pass")
	ErrPassExpired        = errors.New("exchange pass has expired")
	ErrPassUsed           = errors.New("exchange pass has already been used or revoked")
	ErrPeerNotFound       = errors.New("connected server not found")
	ErrPeerUnauthorized   = errors.New("peer server token is invalid or revoked")
	ErrPeerPaused         = errors.New("sharing is currently paused by this server")
	ErrStreamLimitReached = errors.New("peer concurrent stream limit reached")
	ErrUnsafePeerURL      = errors.New("peer server URL is not allowed")
	ErrSelfConnect        = errors.New("cannot connect a server to itself")
	ErrInvalidItem        = errors.New("requested media item is unavailable")
	ErrNoMutualOffer      = errors.New("no pending mutual exchange offer for this server")
	ErrPeerAlreadyExists  = errors.New("this server is already paired; disconnect the existing entry before re-pairing")
)

type Identity struct {
	ServerID        string `json:"server_id"`
	ServerName      string `json:"server_name"`
	PublicURL       string `json:"public_url"`
	ProtocolVersion int    `json:"protocol_version"`
}

type Pass struct {
	ID               int64  `json:"id"`
	VerificationCode string `json:"verification_code"`
	Label            string `json:"label"`
	ServerName       string `json:"server_name"`
	ServerURL        string `json:"server_url"`
	ShareMovies      bool   `json:"share_movies"`
	ShareTV          bool   `json:"share_tv"`
	AllowDownloads   bool   `json:"allow_downloads"`
	MaxStreams       int    `json:"max_streams"`
	ExpiresAt        string `json:"expires_at"`
	UsedAt           string `json:"used_at,omitempty"`
	RevokedAt        string `json:"revoked_at,omitempty"`
	CreatedAt        string `json:"created_at"`
	Active           bool   `json:"active"`
}

type CreatedPass struct {
	Pass     Pass   `json:"pass"`
	PassCode string `json:"pass_code"`
}

type PassPayload struct {
	V              int    `json:"v"`
	ServerID       string `json:"sid"`
	ServerName     string `json:"name"`
	URL            string `json:"url"`
	Token          string `json:"tok"`
	Code           string `json:"code"`
	ExpiresAt      string `json:"exp"`
	ShareMovies    bool   `json:"mov"`
	ShareTV        bool   `json:"tv"`
	AllowDownloads bool   `json:"allow_downloads"`
}

type Peer struct {
	ID                   int64  `json:"id"`
	PeerUUID             string `json:"peer_uuid"`
	Name                 string `json:"name"`
	BaseURL              string `json:"base_url"`
	AllowPrivateNet      bool   `json:"allow_private_net"`
	VerificationCode     string `json:"verification_code"`
	Direction            string `json:"direction"`
	ShareMovies          bool   `json:"share_movies"`
	ShareTV              bool   `json:"share_tv"`
	SharePaused          bool   `json:"share_paused"`
	AllowDownloads       bool   `json:"allow_downloads"`
	RemoteAllowDownloads bool   `json:"remote_allow_downloads"`
	MaxStreams           int    `json:"max_streams"`
	CanWatchRemote       bool   `json:"can_watch_remote"`
	CanServePeer         bool   `json:"can_serve_peer"`
	MutualStatus         string `json:"mutual_status"`
	PendingMutualURL     string `json:"pending_mutual_url,omitempty"`
	LastStatus           string `json:"last_status"`
	LastPingMs           int64  `json:"last_ping_ms"`
	LastSeenAt           string `json:"last_seen_at,omitempty"`
	LastError            string `json:"last_error,omitempty"`
	RemoteMoviesCount    int    `json:"remote_movies_count"`
	RemoteTVCount        int    `json:"remote_tv_count"`
	CreatedAt            string `json:"created_at"`
	UpdatedAt            string `json:"updated_at"`
}

type CreatePassInput struct {
	Label          string `json:"label"`
	ServerName     string `json:"server_name"`
	ServerURL      string `json:"server_url"`
	ShareMovies    *bool  `json:"share_movies"`
	ShareTV        *bool  `json:"share_tv"`
	AllowDownloads bool   `json:"allow_downloads"`
	MaxStreams     int    `json:"max_streams"`
	ExpiresHours   int    `json:"expires_hours"`
}

type ConnectInput struct {
	PassCode        string `json:"pass_code"`
	AllowPrivateNet bool   `json:"allow_private_net"`
	OfferMutual     bool   `json:"offer_mutual"`
	MyServerName    string `json:"my_server_name"`
	MyServerURL     string `json:"my_server_url"`
	ShareMovies     *bool  `json:"share_movies"`
	ShareTV         *bool  `json:"share_tv"`
	MaxStreams      int    `json:"max_streams"`
}

type UpdatePeerInput struct {
	Name            *string `json:"name"`
	ShareMovies     *bool   `json:"share_movies"`
	ShareTV         *bool   `json:"share_tv"`
	SharePaused     *bool   `json:"share_paused"`
	AllowDownloads  *bool   `json:"allow_downloads"`
	MaxStreams      *int    `json:"max_streams"`
	AllowPrivateNet *bool   `json:"allow_private_net"`
}

type RedeemRequest struct {
	Token           string `json:"token"`
	PeerUUID        string `json:"peer_uuid"`
	PeerName        string `json:"peer_name"`
	ProtocolVersion int    `json:"protocol_version"`
	OfferMutual     bool   `json:"offer_mutual"`
	ReturnURL       string `json:"return_url,omitempty"`
	ReturnToken     string `json:"return_token,omitempty"`
}

type RedeemResponse struct {
	ServerID         string `json:"server_id"`
	ServerName       string `json:"server_name"`
	VerificationCode string `json:"verification_code"`
	AccessToken      string `json:"access_token"`
	ShareMovies      bool   `json:"share_movies"`
	ShareTV          bool   `json:"share_tv"`
	AllowDownloads   bool   `json:"allow_downloads"`
	MaxStreams       int    `json:"max_streams"`
	ProtocolVersion  int    `json:"protocol_version"`
}

type SubtitleTrack struct {
	Index int    `json:"index"`
	Label string `json:"label"`
	Ext   string `json:"ext"`
}

type RemoteItem struct {
	ItemID      string          `json:"item_id"`
	Name        string          `json:"name"`
	SizeBytes   int64           `json:"size_bytes"`
	Ext         string          `json:"ext"`
	Subtitles   []SubtitleTrack `json:"subtitles"`
	TitleID     int64           `json:"title_id,omitempty"`
	MediaType   string          `json:"media_type"`
	Title       string          `json:"title"`
	Year        int             `json:"year,omitempty"`
	PosterURL   string          `json:"poster_url,omitempty"`
	Overview    string          `json:"overview,omitempty"`
	Season      int             `json:"season,omitempty"`
	Episode     int             `json:"episode,omitempty"`
	EpisodeName string          `json:"episode_name,omitempty"`
	Variant     string          `json:"variant,omitempty"`
	IsSample    bool            `json:"is_sample,omitempty"`
}

type RemoteCatalog struct {
	PeerID          int64        `json:"peer_id,omitempty"`
	ServerID        string       `json:"server_id"`
	ServerName      string       `json:"server_name"`
	ProtocolVersion int          `json:"protocol_version"`
	ShareMovies     bool         `json:"share_movies"`
	ShareTV         bool         `json:"share_tv"`
	AllowDownloads  bool         `json:"allow_downloads"`
	MoviesCount     int          `json:"movies_count"`
	TVCount         int          `json:"tv_count"`
	Items           []RemoteItem `json:"items"`
	// Truncated is set when the other server has more than it sent; TotalItems is its full file count when it says.
	Truncated  bool   `json:"truncated,omitempty"`
	TotalItems int    `json:"total_items,omitempty"`
	FetchedAt  string `json:"fetched_at,omitempty"`
	FromCache  bool   `json:"from_cache,omitempty"`
	Stale      bool   `json:"stale,omitempty"`
}

type PingResult struct {
	Online         bool   `json:"online"`
	Paused         bool   `json:"paused,omitempty"`
	AllowDownloads bool   `json:"allow_downloads"`
	LatencyMs      int64  `json:"latency_ms"`
	ServerName     string `json:"server_name,omitempty"`
	Version        string `json:"version,omitempty"`
	Error          string `json:"error,omitempty"`
}
