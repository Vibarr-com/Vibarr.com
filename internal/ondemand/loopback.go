package ondemand

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"path"
	"strings"
	"sync"
	"time"
)

// StreamOpener opens a fresh, independent ReadSeekCloser for one HTTP Range request.
// Opening a fresh cursor per request ensures concurrent FFmpeg probes and seeks never race.
type StreamOpener func(ctx context.Context) (io.ReadSeekCloser, error)

type registeredStream struct {
	id      string
	token   string
	name    string
	size    int64
	modTime time.Time
	opener  StreamOpener
	ctx     context.Context
	cancel  context.CancelFunc
}

// LoopbackServer serves active virtual media streams strictly over 127.0.0.1 with per-session
// 256-bit random path tokens so Vibarr's own FFmpeg/ffprobe can seek via HTTP Range requests
// without exposing the stream on any LAN interface or relying on FUSE/Rclone mounts.
type LoopbackServer struct {
	mu      sync.RWMutex
	ln      net.Listener
	srv     *http.Server
	addr    string
	streams map[string]*registeredStream // keyed by id
	byToken map[string]*registeredStream // keyed by token
	closed  bool
}

// NewLoopbackServer binds an ephemeral HTTP server strictly on 127.0.0.1:0.
func NewLoopbackServer() (*LoopbackServer, error) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("bind loopback stream server: %w", err)
	}
	ls := &LoopbackServer{
		ln:      ln,
		addr:    ln.Addr().String(),
		streams: make(map[string]*registeredStream),
		byToken: make(map[string]*registeredStream),
	}
	ls.srv = &http.Server{
		Handler:           http.HandlerFunc(ls.serveHTTP),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		_ = ls.srv.Serve(ln)
	}()
	return ls, nil
}

// Addr returns the bound loopback host:port (always 127.0.0.1:<port>).
func (ls *LoopbackServer) Addr() string {
	return ls.addr
}

func randomHex(nBytes int) (string, error) {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func safeStreamFilename(name string) string {
	base := path.Base(strings.ReplaceAll(strings.TrimSpace(name), "\\", "/"))
	if base == "" || base == "." || base == "/" {
		return "stream.mkv"
	}
	var out strings.Builder
	for _, r := range base {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-':
			out.WriteRune(r)
		default:
			out.WriteByte('_')
		}
	}
	s := out.String()
	if s == "" || s == "." || s == ".." {
		return "stream.mkv"
	}
	return s
}

// Register exposes opener at an unguessable 127.0.0.1 URL and returns (streamID, loopbackURL).
func (ls *LoopbackServer) Register(opener StreamOpener, name string, size int64) (string, string, error) {
	if opener == nil {
		return "", "", errors.New("stream opener is required")
	}
	id, err := randomHex(16)
	if err != nil {
		return "", "", err
	}
	tok, err := randomHex(32) // 256-bit CSPRNG token
	if err != nil {
		return "", "", err
	}
	safeName := safeStreamFilename(name)
	ctx, cancel := context.WithCancel(context.Background())
	rs := &registeredStream{
		id:      id,
		token:   tok,
		name:    safeName,
		size:    size,
		modTime: time.Now().UTC(),
		opener:  opener,
		ctx:     ctx,
		cancel:  cancel,
	}

	ls.mu.Lock()
	if ls.closed {
		ls.mu.Unlock()
		cancel()
		return "", "", errors.New("loopback stream server is closed")
	}
	ls.streams[id] = rs
	ls.byToken[tok] = rs
	addr := ls.addr
	ls.mu.Unlock()

	return id, fmt.Sprintf("http://%s/s/%s/%s", addr, tok, safeName), nil
}

// Unregister removes a registered stream and immediately cancels any in-flight readers.
func (ls *LoopbackServer) Unregister(id string) {
	ls.mu.Lock()
	rs, ok := ls.streams[id]
	if ok {
		delete(ls.streams, id)
		delete(ls.byToken, rs.token)
	}
	ls.mu.Unlock()
	if ok && rs.cancel != nil {
		rs.cancel()
	}
}

// IsOwnedLoopbackURL reports whether rawURL points to this exact loopback server instance.
func (ls *LoopbackServer) IsOwnedLoopbackURL(rawURL string) bool {
	if ls == nil || ls.addr == "" {
		return false
	}
	prefix := "http://" + ls.addr + "/s/"
	return strings.HasPrefix(rawURL, prefix)
}

func isLoopbackRemote(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	addr, err := netip.ParseAddr(strings.Trim(host, "[]"))
	return err == nil && addr.IsLoopback()
}

func (ls *LoopbackServer) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !isLoopbackRemote(r.RemoteAddr) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	// Path format: /s/<64-hex-token>/<filename>
	if !strings.HasPrefix(r.URL.Path, "/s/") {
		http.NotFound(w, r)
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/s/")
	slash := strings.IndexByte(rest, '/')
	if slash <= 0 {
		http.NotFound(w, r)
		return
	}
	tok := rest[:slash]
	reqName := rest[slash+1:]

	ls.mu.RLock()
	rs := ls.byToken[tok]
	ls.mu.RUnlock()
	if rs == nil || reqName != rs.name {
		http.NotFound(w, r)
		return
	}

	// Merge HTTP request cancellation with stream unregister cancellation.
	reqCtx, cancel := context.WithCancel(r.Context())
	defer cancel()
	// A stopped stream also ends a response its client is no longer reading.
	rc := http.NewResponseController(w)
	stopWatch := context.AfterFunc(rs.ctx, func() {
		cancel()
		_ = rc.SetWriteDeadline(time.Now())
	})
	defer stopWatch()

	reader, err := rs.opener(reqCtx)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return
		}
		slog.Warn("ondemand loopback opener failed", "stream", rs.id, "file", rs.name, "range", r.Header.Get("Range"), "err", err)
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	defer func() { _ = reader.Close() }()

	lr := &loggedLoopbackReader{
		rs:        reader,
		streamID:  rs.id,
		fileName:  rs.name,
		rangeHdr:  r.Header.Get("Range"),
		reqCtx:    reqCtx,
		startedAt: time.Now(),
	}
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, rs.name, rs.modTime, lr)
}

type loggedLoopbackReader struct {
	rs        io.ReadSeekCloser
	streamID  string
	fileName  string
	rangeHdr  string
	reqCtx    context.Context
	startedAt time.Time
	bytesRead int64
	loggedErr bool
}

func (l *loggedLoopbackReader) Read(p []byte) (int, error) {
	n, err := l.rs.Read(p)
	l.bytesRead += int64(n)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, context.Canceled) && l.reqCtx.Err() == nil && !l.loggedErr {
		l.loggedErr = true
		slog.Warn("ondemand loopback read error",
			"stream", l.streamID, "file", l.fileName, "range", l.rangeHdr,
			"bytes_read", l.bytesRead, "elapsed_ms", time.Since(l.startedAt).Milliseconds(), "err", err)
	}
	return n, err
}

func (l *loggedLoopbackReader) Seek(offset int64, whence int) (int64, error) {
	return l.rs.Seek(offset, whence)
}

func (l *loggedLoopbackReader) Close() error {
	return l.rs.Close()
}

// Close stops the loopback server and cancels every active stream.
func (ls *LoopbackServer) Close() error {
	ls.mu.Lock()
	if ls.closed {
		ls.mu.Unlock()
		return nil
	}
	ls.closed = true
	streams := make([]*registeredStream, 0, len(ls.streams))
	for _, rs := range ls.streams {
		streams = append(streams, rs)
	}
	ls.streams = map[string]*registeredStream{}
	ls.byToken = map[string]*registeredStream{}
	ls.mu.Unlock()

	for _, rs := range streams {
		if rs.cancel != nil {
			rs.cancel()
		}
	}
	return ls.srv.Close()
}
