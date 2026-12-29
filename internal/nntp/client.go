package nntp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	DefaultTLSPort   = 563
	DefaultPlainPort = 119
	DefaultMaxConns  = 12
	MaxAllowedConns  = 100
	DefaultTimeout   = 15 * time.Second
	maxArticleBytes  = 16 << 20 // 16 MiB per single NNTP article safety cap
	// MaxArticleBytes is the largest article body the client accepts.
	MaxArticleBytes   = maxArticleBytes
	poolIdleTimeout   = 45 * time.Second
	maxLineLengthHint = 4096
	// minBodyProgress is how many article bytes must arrive within one read timeout.
	minBodyProgress = 4 << 10
)

var (
	ErrArticleNotFound = errors.New("article not found on Usenet server (430)")
	ErrAuthFailed      = errors.New("Usenet authentication failed")
	ErrTooManyConns    = errors.New("Usenet server connection limit reached")
	ErrTooLarge        = errors.New("NNTP article exceeds 16 MiB safety cap")
	// ErrServerUnreachable marks failures to establish a usable session (DNS, TCP connect, TLS
	// handshake, greeting). The article itself was never asked for, so it must not count as missing.
	ErrServerUnreachable = errors.New("Usenet server could not be reached")
)

// ServerConfig describes one NNTP Usenet provider connection profile.
type ServerConfig struct {
	Host        string
	Port        int
	TLS         bool
	Username    string
	Password    string
	MaxConns    int
	Timeout     time.Duration
	DialControl func(network, address string, c syscall.RawConn) error

	// tlsRootCAs overrides the system trust store (tests only).
	tlsRootCAs *x509.CertPool
}

// ParseServerURL parses a stored Vibarr Usenet URL such as:
//   - "nntps://news.easynews.com:563?conns=12"
//   - "nntp://news.example.com:119?conns=8"
//   - "news.easynews.com" (defaults to nntps://news.easynews.com:563?conns=12)
func ParseServerURL(raw string) (ServerConfig, error) {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return ServerConfig{}, errors.New("Usenet server host is required")
	}
	if !strings.Contains(clean, "://") {
		clean = "nntps://" + clean
	}
	u, err := url.Parse(clean)
	if err != nil {
		return ServerConfig{}, fmt.Errorf("invalid Usenet server address: %w", err)
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	var useTLS bool
	switch scheme {
	case "nntps", "snews":
		useTLS = true
	case "nntp":
		useTLS = false
	default:
		return ServerConfig{}, fmt.Errorf("Usenet server scheme must be nntps:// or nntp:// (got %q)", u.Scheme)
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return ServerConfig{}, errors.New("Usenet server host is required")
	}
	port := DefaultTLSPort
	if !useTLS {
		port = DefaultPlainPort
	}
	if rawPort := strings.TrimSpace(u.Port()); rawPort != "" {
		p, perr := strconv.Atoi(rawPort)
		if perr != nil || p < 1 || p > 65535 {
			return ServerConfig{}, fmt.Errorf("invalid NNTP port %q", rawPort)
		}
		port = p
	}
	conns := DefaultMaxConns
	if rawConns := strings.TrimSpace(u.Query().Get("conns")); rawConns != "" {
		n, cerr := strconv.Atoi(rawConns)
		if cerr != nil || n < 1 {
			n = DefaultMaxConns
		}
		if n > MaxAllowedConns {
			n = MaxAllowedConns
		}
		conns = n
	}
	return ServerConfig{
		Host:     host,
		Port:     port,
		TLS:      useTLS,
		MaxConns: conns,
		Timeout:  DefaultTimeout,
	}, nil
}

// NormalizeServerURL canonicalizes a Usenet server URL into nntps://host:port?conns=N (or nntp://).
func NormalizeServerURL(raw string) (string, error) {
	cfg, err := ParseServerURL(raw)
	if err != nil {
		return "", err
	}
	return FormatServerURL(cfg.Host, cfg.Port, cfg.TLS, cfg.MaxConns), nil
}

// FormatServerURL formats a canonical Usenet server URL.
func FormatServerURL(host string, port int, useTLS bool, maxConns int) string {
	scheme := "nntps"
	if !useTLS {
		scheme = "nntp"
	}
	if port <= 0 || port > 65535 {
		if useTLS {
			port = DefaultTLSPort
		} else {
			port = DefaultPlainPort
		}
	}
	if maxConns <= 0 {
		maxConns = DefaultMaxConns
	}
	if maxConns > MaxAllowedConns {
		maxConns = MaxAllowedConns
	}
	return fmt.Sprintf("%s://%s?conns=%d", scheme, net.JoinHostPort(strings.TrimSpace(host), strconv.Itoa(port)), maxConns)
}

// Conn is one authenticated NNTP TCP/TLS connection.
type Conn struct {
	raw      net.Conn
	br       *bufio.Reader
	bw       *bufio.Writer
	timeout  time.Duration
	lastUsed time.Time
	closed   bool
}

// Dial connects to an NNTP server, verifies TLS (when enabled), reads the greeting, and authenticates.
func Dial(ctx context.Context, cfg ServerConfig) (*Conn, string, error) {
	if strings.TrimSpace(cfg.Host) == "" {
		return nil, "", errors.New("Usenet server host is required")
	}
	port := cfg.Port
	if port <= 0 {
		if cfg.TLS {
			port = DefaultTLSPort
		} else {
			port = DefaultPlainPort
		}
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	dialer := &net.Dialer{
		Timeout:   timeout,
		KeepAlive: 30 * time.Second,
		Control:   cfg.DialControl,
	}
	addr := net.JoinHostPort(cfg.Host, strconv.Itoa(port))
	rawConn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, "", fmt.Errorf("%w: NNTP dial %s failed: %w", ErrServerUnreachable, addr, err)
	}
	var nc net.Conn = rawConn
	if cfg.TLS {
		tlsConn := tls.Client(rawConn, &tls.Config{
			ServerName: cfg.Host,
			MinVersion: tls.VersionTLS12,
			RootCAs:    cfg.tlsRootCAs,
		})
		hctx, cancel := context.WithTimeout(ctx, timeout)
		herr := tlsConn.HandshakeContext(hctx)
		cancel()
		if herr != nil {
			_ = rawConn.Close()
			return nil, "", fmt.Errorf("%w: NNTP TLS handshake failed: %w", ErrServerUnreachable, herr)
		}
		nc = tlsConn
	}

	c := &Conn{
		raw:      nc,
		br:       bufio.NewReaderSize(nc, 64<<10),
		bw:       bufio.NewWriterSize(nc, 4<<10),
		timeout:  timeout,
		lastUsed: time.Now(),
	}
	// A cancelled context must not wait out the read timeout of a silent server.
	stop := context.AfterFunc(ctx, func() { _ = nc.SetDeadline(time.Now()) })
	defer stop()
	code, msg, err := c.readStatus(ctx)
	if err != nil {
		_ = c.Close()
		return nil, "", fmt.Errorf("%w: NNTP greeting error: %w", ErrServerUnreachable, err)
	}
	if code != 200 && code != 201 {
		_ = c.Close()
		if isConnLimitResponse(code, msg) {
			return nil, "", fmt.Errorf("%w (%d %s) — lower Max Simultaneous Connections in Settings → Downloaders", ErrTooManyConns, code, sanitizeBanner(msg, cfg.Password))
		}
		return nil, "", fmt.Errorf("%w: NNTP server refused connection (%d %s)", ErrServerUnreachable, code, sanitizeBanner(msg, cfg.Password))
	}
	greeting := msg

	if strings.TrimSpace(cfg.Username) != "" {
		if err := c.authenticate(ctx, cfg.Username, cfg.Password); err != nil {
			_ = c.Close()
			return nil, "", err
		}
	}
	c.lastUsed = time.Now()
	return c, greeting, nil
}

// TestConnection performs a live NNTP dial + TLS + AUTHINFO handshake and clean QUIT.
func TestConnection(ctx context.Context, cfg ServerConfig) (string, time.Duration, error) {
	start := time.Now()
	conn, greeting, err := Dial(ctx, cfg)
	if err != nil {
		// The result is shown to the user as-is, so say it in plain English (the cause stays wrapped).
		return "", time.Since(start), &friendlyError{msg: FriendlyError(err), err: err}
	}
	defer conn.Close()
	_ = conn.Quit(ctx)
	return greeting, time.Since(start), nil
}

func (c *Conn) setDeadline(ctx context.Context) {
	dl := time.Now().Add(c.timeout)
	if ctxDL, ok := ctx.Deadline(); ok && ctxDL.Before(dl) {
		dl = ctxDL
	}
	_ = c.raw.SetDeadline(dl)
}

func (c *Conn) writeCmd(ctx context.Context, cmd string) error {
	c.setDeadline(ctx)
	if _, err := c.bw.WriteString(cmd + "\r\n"); err != nil {
		return err
	}
	return c.bw.Flush()
}

func (c *Conn) readStatus(ctx context.Context) (int, string, error) {
	c.setDeadline(ctx)
	var full []byte
	for {
		chunk, err := c.br.ReadSlice('\n')
		if len(full)+len(chunk) > maxLineLengthHint {
			return 0, "", errors.New("NNTP status line exceeds maximum length")
		}
		full = append(full, chunk...)
		if err == nil {
			break
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return 0, "", err
		}
	}
	line := strings.TrimRight(string(full), "\r\n")
	if len(line) < 3 {
		return 0, "", fmt.Errorf("short NNTP response %q", sanitizeBanner(line, ""))
	}
	code, err := strconv.Atoi(line[:3])
	if err != nil {
		return 0, "", fmt.Errorf("malformed NNTP status %q", sanitizeBanner(line[:3], ""))
	}
	msg := strings.TrimSpace(line[3:])
	return code, msg, nil
}

func (c *Conn) authenticate(ctx context.Context, user, pass string) error {
	if strings.ContainsAny(user, "\r\n") || strings.ContainsAny(pass, "\r\n") {
		return errors.New("NNTP credentials cannot contain newlines")
	}
	if err := c.writeCmd(ctx, "AUTHINFO USER "+user); err != nil {
		return fmt.Errorf("%w: connection lost during sign-in: %w", ErrServerUnreachable, err)
	}
	code, msg, err := c.readStatus(ctx)
	if err != nil {
		return fmt.Errorf("%w: connection lost during sign-in: %w", ErrServerUnreachable, err)
	}
	if code == 281 {
		return nil
	}
	if code != 381 {
		return signInRefusal(code, msg, pass)
	}
	if err := c.writeCmd(ctx, "AUTHINFO PASS "+pass); err != nil {
		return fmt.Errorf("%w: connection lost during sign-in: %w", ErrServerUnreachable, err)
	}
	code, msg, err = c.readStatus(ctx)
	if err != nil {
		return fmt.Errorf("%w: connection lost during sign-in: %w", ErrServerUnreachable, err)
	}
	if code != 281 {
		return signInRefusal(code, msg, pass)
	}
	return nil
}

func signInRefusal(code int, msg, pass string) error {
	switch {
	case isConnLimitResponse(code, msg):
		return fmt.Errorf("%w (%d %s) — lower Max Simultaneous Connections in Settings → Downloaders", ErrTooManyConns, code, sanitizeBanner(msg, pass))
	case isSignInServerFault(code, msg):
		return &signInFaultError{reply: fmt.Sprintf("%d %s", code, sanitizeBanner(msg, pass))}
	}
	return fmt.Errorf("%w (%d %s)", ErrAuthFailed, code, sanitizeBanner(msg, pass))
}

// signInFaultError is a sign-in the server could not process. It counts as the server being
// unavailable, and as a refused sign-in where the pool works out the account's connection limit.
type signInFaultError struct{ reply string }

func (e *signInFaultError) Error() string {
	return ErrServerUnreachable.Error() + ": NNTP sign-in could not be completed (" + e.reply + ")"
}
func (e *signInFaultError) Unwrap() error { return ErrServerUnreachable }

func signInRefused(err error) bool {
	var fault *signInFaultError
	return errors.Is(err, ErrAuthFailed) || errors.As(err, &fault)
}

// isSignInServerFault recognises a sign-in answered with a fault of the server itself (service
// unavailable, internal fault) rather than a verdict on the account, so it is tried again.
func isSignInServerFault(code int, msg string) bool {
	low := strings.ToLower(msg)
	for _, tok := range []string{
		"password", "credential", "login", "logon", "username", "user name", "account",
		"invalid", "incorrect", "denied", "rejected", "expired", "suspended", "disabled",
		"authentication failed", "not authorized", "unauthorized",
		"forbidden", "banned", "blocked", "not allowed", "not permitted", "unknown user", "no such user",
	} {
		if strings.Contains(low, tok) {
			return false
		}
	}
	switch code {
	case 400, 403, 503:
		return true
	case 481, 482:
		return false
	}
	for _, tok := range []string{
		"temporar", "unavailable", "try again", "try later", "overload", "busy", "maintenance",
		"internal", "timeout", "timed out",
	} {
		if strings.Contains(low, tok) {
			return true
		}
	}
	return false
}

// isConnLimitResponse identifies NNTP 502 / 400 responses indicating the provider's
// per-account simultaneous connection limit was exceeded rather than bad credentials.
func isConnLimitResponse(code int, msg string) bool {
	low := strings.ToLower(strings.TrimSpace(msg))
	switch code {
	case 502, 400:
	case 481, 482:
		// Some providers refuse the sign-in itself when the account is at its connection limit,
		// as in "Authentication failed (too many connections)"; wording about the credentials wins.
		for _, tok := range []string{"login", "logon", "password", "credential"} {
			if strings.Contains(low, tok) {
				return false
			}
		}
		return strings.Contains(low, "connection") && (strings.Contains(low, "too many") ||
			strings.Contains(low, "limit") || strings.Contains(low, "simultaneous") || strings.Contains(low, "concurrent"))
	default:
		return false
	}
	for _, tok := range []string{
		"too many",
		"connection limit",
		"connections limit",
		"max connections",
		"maximum connections",
		"maximum number of connections",
		"connections exceeded",
		"limit exceeded",
		"simultaneous",
		"concurrent",
		"too_many_connections",
	} {
		if strings.Contains(low, tok) {
			return true
		}
	}
	return false
}

func sanitizeBanner(msg, secret string) string {
	clean := strings.TrimSpace(msg)
	if secret != "" {
		clean = strings.ReplaceAll(clean, secret, "[REDACTED]")
	}
	clean = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, clean)
	clean = strings.TrimSpace(clean)
	if runes := []rune(clean); len(runes) > 160 {
		clean = string(runes[:160])
	}
	return clean
}

// Stat checks whether messageID exists on the NNTP server without downloading its body.
// Returns (true, nil) on 223, (false, ErrArticleNotFound) on 430/423.
func (c *Conn) Stat(ctx context.Context, messageID string) (bool, error) {
	mid := cleanMessageID(messageID)
	if mid == "" {
		return false, errors.New("invalid NNTP message-id")
	}
	if err := c.writeCmd(ctx, "STAT <"+mid+">"); err != nil {
		return false, err
	}
	code, msg, err := c.readStatus(ctx)
	if err != nil {
		return false, err
	}
	switch code {
	case 223:
		c.lastUsed = time.Now()
		return true, nil
	case 430, 423:
		c.lastUsed = time.Now()
		return false, ErrArticleNotFound
	case 480, 481, 482:
		if isConnLimitResponse(code, msg) {
			return false, fmt.Errorf("%w (%d %s)", ErrTooManyConns, code, sanitizeBanner(msg, ""))
		}
		return false, fmt.Errorf("%w (%d %s)", ErrAuthFailed, code, sanitizeBanner(msg, ""))
	case 502, 400:
		if isConnLimitResponse(code, msg) {
			return false, fmt.Errorf("%w (%d %s)", ErrTooManyConns, code, sanitizeBanner(msg, ""))
		}
		return false, fmt.Errorf("NNTP STAT failed (%d %s)", code, sanitizeBanner(msg, ""))
	default:
		return false, fmt.Errorf("NNTP STAT failed (%d %s)", code, sanitizeBanner(msg, ""))
	}
}

// Body fetches the dot-unstuffed article body for messageID (with or without angle brackets).
func (c *Conn) Body(ctx context.Context, messageID string) ([]byte, error) {
	mid := cleanMessageID(messageID)
	if mid == "" {
		return nil, errors.New("invalid NNTP message-id")
	}
	if err := c.writeCmd(ctx, "BODY <"+mid+">"); err != nil {
		return nil, err
	}
	code, msg, err := c.readStatus(ctx)
	if err != nil {
		return nil, err
	}
	switch code {
	case 222:
		// OK, multiline body follows until "\r\n.\r\n"
	case 430, 423:
		c.lastUsed = time.Now()
		return nil, ErrArticleNotFound
	case 480, 481, 482:
		if isConnLimitResponse(code, msg) {
			return nil, fmt.Errorf("%w (%d %s) — lower Max Simultaneous Connections in Settings → Downloaders", ErrTooManyConns, code, sanitizeBanner(msg, ""))
		}
		return nil, fmt.Errorf("%w (%d %s)", ErrAuthFailed, code, sanitizeBanner(msg, ""))
	case 502, 400:
		if isConnLimitResponse(code, msg) {
			return nil, fmt.Errorf("%w (%d %s) — lower Max Simultaneous Connections in Settings → Downloaders", ErrTooManyConns, code, sanitizeBanner(msg, ""))
		}
		return nil, fmt.Errorf("NNTP BODY failed (%d %s)", code, sanitizeBanner(msg, ""))
	default:
		return nil, fmt.Errorf("NNTP BODY failed (%d %s)", code, sanitizeBanner(msg, ""))
	}

	var buf bytes.Buffer
	buf.Grow(64 << 10)
	// The read deadline only moves forward as the article makes real progress, bounded by an
	// overall per-article cap so a slow-drip server cannot hold a connection indefinitely.
	maxArticleWall := c.timeout * 8
	if maxArticleWall < 3*time.Minute {
		maxArticleWall = 3 * time.Minute
	}
	articleCtx, articleCancel := context.WithTimeout(ctx, maxArticleWall)
	defer articleCancel()
	c.setDeadline(articleCtx)
	progress := 0
	for {
		if articleCtx.Err() != nil {
			return nil, articleCtx.Err()
		}
		if progress >= minBodyProgress {
			c.setDeadline(articleCtx)
			progress = 0
		}
		line, err := c.br.ReadSlice('\n')
		progress += len(line)
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) {
			return nil, err
		}
		// Handle lines longer than bufio buffer gracefully.
		if errors.Is(err, bufio.ErrBufferFull) {
			var full []byte
			full = append(full, line...)
			for errors.Is(err, bufio.ErrBufferFull) {
				if articleCtx.Err() != nil {
					return nil, articleCtx.Err()
				}
				if buf.Len()+len(full) > maxArticleBytes {
					return nil, ErrTooLarge
				}
				if progress >= minBodyProgress {
					c.setDeadline(articleCtx)
					progress = 0
				}
				line, err = c.br.ReadSlice('\n')
				progress += len(line)
				full = append(full, line...)
			}
			if err != nil {
				return nil, err
			}
			line = full
		}
		// End-of-article marker is "." alone on a line.
		if bytes.Equal(line, []byte(".\r\n")) || bytes.Equal(line, []byte(".\n")) {
			c.lastUsed = time.Now()
			return buf.Bytes(), nil
		}
		// RFC 3977 dot-unstuffing: a leading ".." becomes ".".
		if bytes.HasPrefix(line, []byte("..")) {
			line = line[1:]
		}
		if buf.Len()+len(line) > maxArticleBytes {
			return nil, ErrTooLarge
		}
		buf.Write(line)
	}
}

// Quit politely sends QUIT and closes the connection.
func (c *Conn) Quit(ctx context.Context) error {
	if c.closed {
		return nil
	}
	_ = c.writeCmd(ctx, "QUIT")
	return c.Close()
}

// Close closes the underlying socket.
func (c *Conn) Close() error {
	if c.closed {
		return nil
	}
	c.closed = true
	return c.raw.Close()
}

// Pool manages a bounded set of reusable authenticated NNTP connections for one server.
//
// When the server refuses a connection because the account's limit is reached while other
// connections of the pool are working, the pool settles at the number that works: callers wait
// for one of those connections instead of failing or dialling again.
type Pool struct {
	cfg        ServerConfig
	sem        chan struct{}
	retryDelay time.Duration
	mu         sync.Mutex
	idle       []*Conn
	closed     bool
	open       int           // connections established or being dialled
	allowed    int           // connections the server accepts at once; 0 until it refuses one
	wake       chan struct{} // closed and replaced whenever a waiting caller should look again
	refusals   uint64        // refusals that left the pool without a single connection
	refusedErr error
	limitAt    time.Time // last time the server refused a connection
	now        func() time.Time

	signedIn   bool      // a connection of this pool has signed in at least once
	failStreak int       // sign-in or connect failures in a row with no connection open
	downUntil  time.Time // no new connection is tried before this time
	downErr    error     // the failure that put the pool to rest
	stats      *Stats

	idleTimeout time.Duration // how long an unused connection is kept
	reaper      *time.Timer   // runs while idle connections are waiting to expire
}

const (
	// limitRegrowAfter is how long the pool goes without a refusal before it tries one more connection.
	limitRegrowAfter = 5 * time.Minute
	// After poolFailThreshold failures in a row the server is left alone for poolRestBase,
	// doubling with every further failure up to poolRestMax.
	poolFailThreshold = 3
	poolRestBase      = 2 * time.Second
	poolRestMax       = 2 * time.Minute
)

// SetStats makes the pool count its traffic into st, which may be shared across pools of the
// same server over time.
func (p *Pool) SetStats(st *Stats) {
	p.mu.Lock()
	p.stats = st
	p.mu.Unlock()
}

func (p *Pool) statsSink() *Stats {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stats
}

// restLocked records a failure to get a working connection while none is open and, after
// several in a row, keeps the pool from dialling for a growing while.
func (p *Pool) restLocked(err error) {
	p.failStreak++
	if p.failStreak < poolFailThreshold {
		return
	}
	rest := poolRestBase << min(p.failStreak-poolFailThreshold, 10)
	if rest > poolRestMax || rest <= 0 {
		rest = poolRestMax
	}
	p.downUntil = p.now().Add(rest)
	p.downErr = err
}

// RestingUntil reports when the pool will next try the server after repeated failures, or the
// zero time when it is not resting.
func (p *Pool) RestingUntil() time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.now().Before(p.downUntil) {
		return p.downUntil
	}
	return time.Time{}
}

// NewPool creates a connection pool bounded by cfg.MaxConns.
func NewPool(cfg ServerConfig) *Pool {
	n := cfg.MaxConns
	if n <= 0 {
		n = DefaultMaxConns
	}
	if n > MaxAllowedConns {
		n = MaxAllowedConns
	}
	cfg.MaxConns = n
	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultTimeout
	}
	return &Pool{
		cfg:        cfg,
		sem:        make(chan struct{}, n),
		retryDelay: 250 * time.Millisecond,
		wake:       make(chan struct{}),
		now:        time.Now,

		idleTimeout: poolIdleTimeout,
	}
}

// Limits returns the configured connection count and the lower count the server turned out to
// allow (0 while the server has not refused any connection).
func (p *Pool) Limits() (configured, allowed int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cfg.MaxConns, p.allowed
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Stat checks whether messageID exists on this pooled NNTP server without downloading its body.
func (p *Pool) Stat(ctx context.Context, messageID string) (bool, error) {
	select {
	case p.sem <- struct{}{}:
		defer func() { <-p.sem }()
	case <-ctx.Done():
		return false, ctx.Err()
	}
	const maxAttempts = 2
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		conn, reused, err := p.acquire(ctx)
		if err != nil {
			return false, err
		}
		stop := context.AfterFunc(ctx, func() { _ = conn.raw.SetDeadline(time.Now()) })
		ok, serr := conn.Stat(ctx, messageID)
		stopped := stop()
		if serr == nil {
			if stopped {
				p.release(conn)
			} else {
				p.discard(conn, false)
			}
			return ok, nil
		}
		if errors.Is(serr, ErrArticleNotFound) {
			if stopped {
				p.release(conn)
			} else {
				p.discard(conn, false)
			}
			return false, serr
		}
		p.discard(conn, errors.Is(serr, ErrTooManyConns))
		lastErr = serr
		if !reused || ctx.Err() != nil {
			break
		}
	}
	return false, lastErr
}

// FetchBody borrows a pooled connection (dialing if needed), fetches the article body,
// retries once on a stale idle socket, and applies bounded backoff on transient 502 connection-limit replies.
func (p *Pool) FetchBody(ctx context.Context, messageID string) ([]byte, error) {
	var took time.Duration
	body, err := p.fetchBody(ctx, messageID, &took)
	p.statsSink().record(ctx, len(body), took, err)
	return body, err
}

func (p *Pool) fetchBody(ctx context.Context, messageID string, took *time.Duration) ([]byte, error) {
	select {
	case p.sem <- struct{}{}:
		defer func() { <-p.sem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	const maxAttempts = 3
	baseDelay := p.retryDelay
	if baseDelay <= 0 {
		baseDelay = 250 * time.Millisecond
	}

	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		conn, reused, err := p.acquire(ctx)
		if err != nil {
			lastErr = err
			if errors.Is(err, ErrTooManyConns) && attempt+1 < maxAttempts && ctx.Err() == nil {
				if serr := sleepWithContext(ctx, baseDelay*time.Duration(attempt+1)); serr != nil {
					return nil, serr
				}
				continue
			}
			return nil, err
		}
		stop := context.AfterFunc(ctx, func() { _ = conn.raw.SetDeadline(time.Now()) })
		started := time.Now()
		body, berr := conn.Body(ctx, messageID)
		stopped := stop()
		if berr == nil {
			*took = time.Since(started)
			if stopped {
				p.release(conn)
			} else {
				p.discard(conn, false)
			}
			return body, nil
		}
		if errors.Is(berr, ErrArticleNotFound) {
			if stopped {
				p.release(conn)
			} else {
				p.discard(conn, false)
			}
			return nil, berr
		}
		p.discard(conn, errors.Is(berr, ErrTooManyConns))
		lastErr = berr
		if ctx.Err() != nil || errors.Is(berr, ErrTooLarge) {
			break
		}
		if errors.Is(berr, ErrAuthFailed) {
			if strings.TrimSpace(p.cfg.Username) == "" {
				break
			}
			// The server accepted this sign-in when the connection was opened, so it only
			// lost the session: ask again on a fresh connection.
			continue
		}
		if errors.Is(berr, ErrTooManyConns) && attempt+1 < maxAttempts {
			if serr := sleepWithContext(ctx, baseDelay*time.Duration(attempt+1)); serr != nil {
				return nil, serr
			}
			continue
		}
		// Only retry immediately if we hit a stale/reused idle socket and context is still live.
		if !reused {
			break
		}
	}
	return nil, lastErr
}

// signalLocked wakes every caller waiting in acquire. p.mu must be held.
func (p *Pool) signalLocked() {
	close(p.wake)
	p.wake = make(chan struct{})
}

// learnLimitLocked records that the server refused a connection while p.open others exist.
func (p *Pool) learnLimitLocked() {
	p.limitAt = p.now()
	if p.open > 0 && (p.allowed == 0 || p.open < p.allowed) {
		p.allowed = p.open
	}
}

// regrowLimitLocked lets a learned limit rise by one after a quiet period, so connections the
// server refused while another client held them come back within the same run.
func (p *Pool) regrowLimitLocked() {
	if p.allowed > 0 && p.allowed < p.cfg.MaxConns && p.now().Sub(p.limitAt) >= limitRegrowAfter {
		p.allowed++
		p.limitAt = p.now()
	}
}

func (p *Pool) acquire(ctx context.Context) (*Conn, bool, error) {
	p.mu.Lock()
	seen := p.refusals
	for {
		if p.closed {
			p.mu.Unlock()
			return nil, false, io.ErrClosedPipe
		}
		if p.refusals != seen {
			err := p.refusedErr
			p.mu.Unlock()
			return nil, false, err
		}
		now := time.Now()
		for len(p.idle) > 0 {
			c := p.idle[len(p.idle)-1]
			p.idle = p.idle[:len(p.idle)-1]
			if !c.closed && now.Sub(c.lastUsed) < p.idleTimeout {
				p.mu.Unlock()
				return c, true, nil
			}
			_ = c.Close()
			p.open--
		}
		p.regrowLimitLocked()
		if p.allowed == 0 || p.open < p.allowed {
			if p.open == 0 && p.now().Before(p.downUntil) {
				err := p.downErr
				p.mu.Unlock()
				return nil, false, err
			}
			p.open++
			p.mu.Unlock()
			c, _, err := Dial(ctx, p.cfg)
			p.mu.Lock()
			if err == nil {
				p.signedIn = true
				p.failStreak = 0
				p.downUntil = time.Time{}
				p.signalLocked()
				p.mu.Unlock()
				return c, false, nil
			}
			p.open--
			// Before any sign-in has worked, wait for the ones still under way: if one succeeds,
			// this refusal was the account's connection limit, not its password.
			for signInRefused(err) && !p.signedIn && p.open > 0 && !p.closed && ctx.Err() == nil {
				wake := p.wake
				p.mu.Unlock()
				select {
				case <-wake:
				case <-ctx.Done():
				}
				p.mu.Lock()
			}
			// A sign-in refused while connections with the same account work is the
			// account's connection limit, however the server words it.
			limited := errors.Is(err, ErrTooManyConns) || (signInRefused(err) && p.signedIn && p.open > 0)
			if limited {
				if p.open > 0 {
					// Other connections of this pool work: wait for one of them.
					p.learnLimitLocked()
					continue
				}
				p.refusals++
				p.refusedErr = err
			} else if p.open == 0 && ctx.Err() == nil && (errors.Is(err, ErrServerUnreachable) || errors.Is(err, ErrAuthFailed)) {
				p.restLocked(err)
			}
			p.signalLocked()
			p.mu.Unlock()
			return nil, false, err
		}
		wake := p.wake
		p.mu.Unlock()
		select {
		case <-wake:
		case <-ctx.Done():
			return nil, false, ctx.Err()
		}
		p.mu.Lock()
	}
}

func (p *Pool) release(c *Conn) {
	p.mu.Lock()
	if p.closed || c.closed {
		p.open--
		p.signalLocked()
		p.mu.Unlock()
		_ = c.Close()
		return
	}
	p.idle = append(p.idle, c)
	p.reapIdleLocked()
	p.signalLocked()
	p.mu.Unlock()
}

// reapIdleLocked closes connections nobody used for the idle timeout, so they stop counting
// against the account, and keeps a timer running while others wait to expire. p.mu must be held.
func (p *Pool) reapIdleLocked() {
	now := time.Now()
	kept := p.idle[:0]
	for _, c := range p.idle {
		if c.closed || now.Sub(c.lastUsed) >= p.idleTimeout {
			_ = c.Close()
			p.open--
			continue
		}
		kept = append(kept, c)
	}
	clear(p.idle[len(kept):])
	p.idle = kept
	if len(p.idle) == 0 || p.reaper != nil {
		return
	}
	p.reaper = time.AfterFunc(p.idleTimeout, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.reaper = nil
		if p.closed {
			return
		}
		p.reapIdleLocked()
		p.signalLocked()
	})
}

// discard closes a connection that failed. refused reports that the server ended it with a
// connection-limit reply.
func (p *Pool) discard(c *Conn, refused bool) {
	_ = c.Close()
	p.mu.Lock()
	p.open--
	if refused {
		p.learnLimitLocked()
	}
	p.signalLocked()
	p.mu.Unlock()
}

// Close shuts down all idle connections in the pool.
func (p *Pool) Close() {
	p.mu.Lock()
	p.closed = true
	conns := p.idle
	p.idle = nil
	p.open -= len(conns)
	if p.reaper != nil {
		p.reaper.Stop()
		p.reaper = nil
	}
	p.signalLocked()
	p.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}
