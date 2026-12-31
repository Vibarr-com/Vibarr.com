package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/vibarr/vibarr/internal/apps"
	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/blacklist"
	"github.com/vibarr/vibarr/internal/calendar"
	"github.com/vibarr/vibarr/internal/cleanup"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/creators"
	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/downloads"
	"github.com/vibarr/vibarr/internal/events"
	"github.com/vibarr/vibarr/internal/indexers"
	"github.com/vibarr/vibarr/internal/jobs"
	"github.com/vibarr/vibarr/internal/media"
	"github.com/vibarr/vibarr/internal/metadata"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/ratelimit"
	"github.com/vibarr/vibarr/internal/requests"
	"github.com/vibarr/vibarr/internal/scheduler"
	"github.com/vibarr/vibarr/internal/sports"
	"github.com/vibarr/vibarr/internal/tv"
	"github.com/vibarr/vibarr/internal/vpn"
	"github.com/vibarr/vibarr/internal/worker"
)

const (
	MaxRequestBytes      = 64 << 10 // 64 KiB cap on MCP JSON-RPC payloads
	DefaultProtocolVer   = "2025-06-18"
	backupRateLimitEvery = 10 * time.Minute

	// Each caller may make callBurst tool calls at once, then callsPerMinute.
	callBurst      = 60
	callsPerMinute = 60
	// Calls that ran nothing (unknown tool, not allowed, rate limited) are recorded at this pace per caller.
	rejectedAuditBurst     = 10
	rejectedAuditPerMinute = 6
)

// SafeScheduleTasks is the strict allowlist of built-in schedules runnable via MCP.
// smart_cleanup (can delete files if armed) and creator_sync (starts outbound yt-dlp) are intentionally excluded.
var SafeScheduleTasks = map[string]bool{
	"disk_sweep":      true,
	"swaparr_sweep":   true,
	"verified_backup": true,
}

// Deps supplies all Vibarr services and shared access-control hooks to the native MCP handler.
type Deps struct {
	Cfg        *config.Config
	DB         *db.Manager
	Auth       *auth.Service
	Movies     *movies.Service
	TV         *tv.Service
	Sports     *sports.Service
	Creators   *creators.Service
	Downloads  *downloads.Service
	Indexers   *indexers.Service
	Jobs       *jobs.Queue
	Events     *events.Bus
	Scheduler  *scheduler.Engine
	Cleanup    *cleanup.Service
	Transcodes *media.TranscodeStore
	VPNGuard   *vpn.Guard
	Worker     *worker.Engine
	Requests   *requests.Service
	Blacklist  *blacklist.Service
	Metadata   *metadata.Client
	Calendar   *calendar.Service
	Apps       *apps.Service

	MediaDir func(ctx context.Context) string
	// LibraryRoots lists every configured library folder (main first or flagged IsMain).
	LibraryRoots     func(ctx context.Context) []LibraryRoot
	VisibleTitleIDs  func(ctx context.Context, u *auth.User) map[int64]bool
	ContinueWatching func(ctx context.Context, u *auth.User) (any, error)
	// Doctor runs the full owner Doctor health report (same data as GET /api/v1/system/doctor).
	Doctor          func(ctx context.Context) any
	ForwardApproved func(ctx context.Context, req *requests.MediaRequest) []apps.ForwardResult
	AppsQueue       func(ctx context.Context) ([]apps.AppQueueItem, []string)
	TryLockScan     func() bool
	UnlockScan      func()
	// MemberRequestsEnabled reports the owner's "requests for members" switch (same gate as POST /api/v1/requests).
	MemberRequestsEnabled func(ctx context.Context) bool
}

// hasOwnerPrivilege reports whether u carries active owner privileges: an owner
// session cookie or proxy_auth identity (never local_bypass, no_auth, or pin_session),
// or an owner API key explicitly granted ScopeAdmin.
func hasOwnerPrivilege(u *auth.User) bool {
	if u == nil || !u.IsOwner() || u.AuthMethod == "local_bypass" || u.AuthMethod == "no_auth" || u.AuthMethod == "pin_session" {
		return false
	}
	if u.AuthMethod == "api_key" {
		return u.Can(auth.ScopeAdmin)
	}
	return true
}

type toolSpec struct {
	Name       string
	Aliases    []string
	Desc       string
	Schema     map[string]any
	Scope      string // auth.ScopeRead | auth.ScopeMCPWrite
	OwnerOnly  bool
	DenyKid    bool
	ReadOnly   bool
	Idempotent bool
	// Destructive marks tools that change or remove existing state rather than only adding to it.
	Destructive bool
	// OpenWorld marks tools that contact services outside Vibarr (TMDB, indexers, download clients, apps).
	OpenWorld bool
	// Untrusted lists result keys whose string values come from users or outside services.
	Untrusted []string
	// Limit, when set, rate-limits the tool per API key (or per user for session callers).
	Limit *toolLimit
	Run   func(ctx context.Context, u *auth.User, args json.RawMessage) (any, error)
}

type Handler struct {
	deps  Deps
	tools []toolSpec
	// byID maps a tool name or alias to its index in tools. Indexes (not pointers) are stored so a
	// later append that reallocates the slice can never leave a stale pointer behind.
	byID map[string]int

	backupMu     sync.Mutex
	lastBackupAt time.Time
	now          func() time.Time
	limits       map[string]*ratelimit.Buckets
	calls        *ratelimit.Buckets
	rejected     *ratelimit.Buckets
}

func NewHandler(d Deps) *Handler {
	h := &Handler{
		deps:   d,
		byID:   map[string]int{},
		now:    time.Now,
		limits: map[string]*ratelimit.Buckets{},
	}
	clock := func() time.Time { return h.now() }
	h.calls = ratelimit.New(callBurst, callsPerMinute/60.0, 10000)
	h.calls.Now = clock
	h.rejected = ratelimit.New(rejectedAuditBurst, rejectedAuditPerMinute/60.0, 10000)
	h.rejected.Now = clock
	h.registerTools()
	return h
}

// RegisteredToolNames returns every primary tool name registered on the handler (used by security tests).
func (h *Handler) RegisteredToolNames() []string {
	out := make([]string, 0, len(h.tools))
	for _, t := range h.tools {
		out = append(out, t.Name)
		out = append(out, t.Aliases...)
	}
	return out
}

func (h *Handler) canInvoke(u *auth.User, t *toolSpec) bool {
	if u == nil || t == nil {
		return false
	}
	if t.OwnerOnly && !hasOwnerPrivilege(u) {
		return false
	}
	if t.DenyKid && u.Role == "kid" {
		return false
	}
	return u.Can(t.Scope)
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if ct != "" && !strings.HasPrefix(ct, "application/json") {
		http.Error(w, "unsupported media type: application/json required", http.StatusUnsupportedMediaType)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, MaxRequestBytes)
	rawBody, err := io.ReadAll(r.Body)
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeRPC(w, rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32600, Message: "request too large (64 KiB max)"}})
			return
		}
		writeRPC(w, rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "parse error"}})
		return
	}
	trimmed := bytes.TrimSpace(rawBody)
	if len(trimmed) == 0 {
		writeRPC(w, rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "empty request"}})
		return
	}
	// JSON-RPC batch arrays are not supported in MCP 2025-06-18
	if trimmed[0] == '[' {
		writeRPC(w, rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32600, Message: "batch requests are not supported"}})
		return
	}

	var req rpcRequest
	if err := json.Unmarshal(trimmed, &req); err != nil {
		writeRPC(w, rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "parse error"}})
		return
	}
	if req.JSONRPC != "2.0" || strings.TrimSpace(req.Method) == "" {
		writeRPC(w, rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32600, Message: "invalid JSON-RPC 2.0 request"}})
		return
	}

	// JSON-RPC notifications (absent ID or notifications/*) get HTTP 202 Accepted with empty body.
	if len(bytes.TrimSpace(req.ID)) == 0 || strings.HasPrefix(req.Method, "notifications/") {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	user, ok := auth.UserFromContext(r.Context())
	if !ok || user == nil {
		writeRPC(w, rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32001, Message: "unauthenticated"}})
		return
	}

	switch req.Method {
	case "initialize":
		var initParams struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &initParams)
		ver := DefaultProtocolVer
		if initParams.ProtocolVersion == "2025-03-26" || initParams.ProtocolVersion == "2025-06-18" {
			ver = initParams.ProtocolVersion
		}
		w.Header().Set("Mcp-Protocol-Version", ver)
		writeRPC(w, rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": ver,
				"serverInfo":      map[string]string{"name": "vibarr", "version": config.Version},
				"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
				"instructions": "Vibarr native MCP server for media library automation and inspection. Deletions, restores and key management are never exposed; " +
					"tools marked destructiveHint change existing state (approving or denying requests, running maintenance, rotating backups) and should be confirmed with the user first. " +
					untrustedNotice,
			},
		})

	case "ping":
		writeRPC(w, rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}})

	case "tools/list":
		visible := make([]map[string]any, 0, len(h.tools))
		for i := range h.tools {
			t := &h.tools[i]
			if !h.canInvoke(user, t) {
				continue
			}
			visible = append(visible, map[string]any{
				"name":        t.Name,
				"description": t.Desc,
				"inputSchema": t.Schema,
				"annotations": map[string]any{
					"readOnlyHint":    t.ReadOnly,
					"destructiveHint": t.Destructive && !t.ReadOnly,
					"idempotentHint":  t.Idempotent,
					"openWorldHint":   t.OpenWorld,
				},
				"x-vibarr-scope":      t.Scope,
				"x-vibarr-owner-only": t.OwnerOnly,
			})
		}
		writeRPC(w, rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"tools": visible},
		})

	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || strings.TrimSpace(params.Name) == "" {
			writeRPC(w, rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32602, Message: "invalid params: tool name required"}})
			return
		}
		started := time.Now()
		args := params.Arguments
		if len(bytes.TrimSpace(args)) == 0 {
			args = json.RawMessage(`{}`)
		}
		if ok, wait := h.calls.Allow(rateKey(user)); !ok {
			h.auditRejected(r.Context(), user, params.Name, nil, args, "rate_limited", started)
			writeRPC(w, rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]any{
					"content": []map[string]string{{"type": "text", "text": fmt.Sprintf("rate limit reached; retry in %d seconds", wait)}},
					"isError": true,
				},
			})
			return
		}
		idx, found := h.byID[params.Name]
		var t *toolSpec
		if found {
			t = &h.tools[idx]
		}
		if !found || !h.canInvoke(user, t) {
			h.auditRejected(r.Context(), user, params.Name, nil, args, "denied", started)
			// Intentionally identical error for unknown vs unauthorized so hidden owner tools are never enumerated.
			writeRPC(w, rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32602, Message: "tool not available for this key"}})
			return
		}
		if lim := h.limits[t.Name]; lim != nil {
			if ok, wait := lim.Allow(rateKey(user)); !ok {
				h.auditRejected(r.Context(), user, t.Name, t, args, "rate_limited", started)
				writeRPC(w, rpcResponse{
					JSONRPC: "2.0",
					ID:      req.ID,
					Result: map[string]any{
						"content": []map[string]string{{"type": "text", "text": fmt.Sprintf("rate limit reached for %s; retry in %d seconds", t.Name, wait)}},
						"isError": true,
					},
				})
				return
			}
		}

		res, callErr := t.Run(r.Context(), user, args)
		outcome := "ok"
		if callErr != nil {
			outcome = "error"
		}
		h.auditCall(r.Context(), user, t.Name, t, args, outcome, started)
		if callErr != nil {
			// Credentials are stripped for every caller; owners keep the host and the cause.
			msg := downloads.RedactString(callErr.Error())
			if !hasOwnerPrivilege(user) {
				if isInternalErr(callErr) {
					msg = "internal error"
				} else {
					msg = redactUpstream(msg)
				}
			}
			writeRPC(w, rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]any{
					"content": []map[string]string{{"type": "text", "text": msg}},
					"isError": true,
				},
			})
			return
		}

		res, _ = h.prepareResult(t, user, res)
		text, _ := json.MarshalIndent(res, "", "  ")
		writeRPC(w, rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"content":           []map[string]string{{"type": "text", "text": string(text)}},
				"structuredContent": res,
				"isError":           false,
			},
		})

	default:
		writeRPC(w, rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32601, Message: "method not found"}})
	}
}

// auditRejected records a call that ran nothing, at a bounded pace per caller, so repeated
// refused calls cannot fill the activity log.
func (h *Handler) auditRejected(ctx context.Context, u *auth.User, tool string, t *toolSpec, args json.RawMessage, outcome string, started time.Time) {
	if ok, _ := h.rejected.Allow(rateKey(u)); !ok {
		return
	}
	h.auditCall(ctx, u, tool, t, args, outcome, started)
}

type validationErr struct{ msg string }

func (e validationErr) Error() string { return e.msg }

func isInternalErr(err error) bool {
	var ve validationErr
	return !errors.As(err, &ve)
}

func (h *Handler) register(t toolSpec) {
	if t.Limit != nil {
		h.limits[t.Name] = ratelimit.New(t.Limit.Burst, t.Limit.PerMinute/60, 10000)
	}
	h.tools = append(h.tools, t)
	idx := len(h.tools) - 1
	h.byID[t.Name] = idx
	for _, a := range t.Aliases {
		h.byID[a] = idx
	}
}

func (h *Handler) visibleIDs(ctx context.Context, u *auth.User) map[int64]bool {
	if h.deps.VisibleTitleIDs != nil {
		return h.deps.VisibleTitleIDs(ctx, u)
	}
	if u != nil && (u.Role == "owner" || u.Role == "member") {
		return nil
	}
	return map[int64]bool{}
}

// registerTools registers every tool; the call order is the order clients see in tools/list.
func (h *Handler) registerTools() {
	h.registerStatusTool()
	h.registerLibraryReadTools()
	h.registerDownloadReadTools()
	h.registerSystemReadTools()
	h.registerLibraryWriteTools()
	h.registerSystemWriteTools()
	h.registerDiscoveryTools()
	h.registerRequestTools()
	h.registerAppsQueueTool()
}

func emptyObjectSchema() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{}}
}
