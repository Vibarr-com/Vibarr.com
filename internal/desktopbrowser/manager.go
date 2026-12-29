package desktopbrowser

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vibarr/vibarr/internal/procutil"
)

var cdpListenRe = regexp.MustCompile(`DevTools listening on (ws://127\.0\.0\.1:\d+/[^\s]+)`)

// Manager owns the optional on-demand Chromium install and active interactive browser session.
type Manager struct {
	baseDir string

	mu         sync.Mutex
	installSt  InstallStatus
	installing bool

	sessMu       sync.Mutex
	active       *browserProc
	idleTimer    *time.Timer
	idleTimerGen uint64
	shutdownCh   chan struct{}
	closed       bool
	starting     chan struct{}
	startCancel  context.CancelFunc
	startGen     uint64
	listenPort   atomic.Int32
	noSandbox    atomic.Bool
}

// downloadQuietLimit is how long the browser download may go without receiving any data.
const downloadQuietLimit = 60 * time.Second

// authRecheckEvery limits how often a busy browser window repeats the sign-in check.
const authRecheckEvery = time.Second

var errNoUsableSandbox = errors.New("browser sandbox is blocked on this host")

var errSelfTarget = errors.New("cannot open Vibarr inside the desktop browser window")

// SetListenPort tells the browser which local port this server answers on, so pages cannot reach it
// when the owner's address shows a different port (reverse proxy, tunnel, container port mapping).
func (m *Manager) SetListenPort(port int) {
	if port > 0 && port < 65536 {
		m.listenPort.Store(int32(port))
	}
}

// noteListenPort learns the port from the connection the request arrived on.
func (m *Manager) noteListenPort(r *http.Request) {
	la, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok || la == nil {
		return
	}
	if _, p, err := net.SplitHostPort(la.String()); err == nil {
		if n, err := strconv.Atoi(p); err == nil {
			m.SetListenPort(n)
		}
	}
}

type cdpReply struct {
	result json.RawMessage
	err    error
}

// cdpLink carries browser commands and events, one JSON message at a time.
type cdpLink interface {
	ReadText() ([]byte, error)
	WriteText([]byte) error
	Close() error
}

// cdpPipe is a link only this process and the browser it started can reach. Messages end in a zero byte.
type cdpPipe struct {
	r   *os.File
	br  *bufio.Reader
	wmu sync.Mutex
	w   *os.File
}

// newCDPPipe returns our side of the link and the two files the browser inherits as descriptors 3 and 4.
func newCDPPipe() (*cdpPipe, []*os.File, error) {
	childIn, w, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	r, childOut, err := os.Pipe()
	if err != nil {
		_ = childIn.Close()
		_ = w.Close()
		return nil, nil, err
	}
	return &cdpPipe{r: r, br: bufio.NewReaderSize(r, 64<<10), w: w}, []*os.File{childIn, childOut}, nil
}

func (c *cdpPipe) ReadText() ([]byte, error) {
	var msg []byte
	for {
		part, err := c.br.ReadSlice(0)
		if len(msg)+len(part) > maxWSMessageBytes {
			return nil, errors.New("browser message too large")
		}
		msg = append(msg, part...)
		if err == nil {
			return msg[:len(msg)-1], nil
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return nil, err
		}
	}
}

func (c *cdpPipe) WriteText(payload []byte) error {
	msg := make([]byte, 0, len(payload)+1)
	msg = append(append(msg, payload...), 0)
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_ = c.w.SetWriteDeadline(time.Now().Add(15 * time.Second))
	_, err := c.w.Write(msg)
	if err != nil {
		// Half a message would garble every later one.
		_ = c.Close()
	}
	return err
}

func (c *cdpPipe) Close() error {
	return errors.Join(c.w.Close(), c.r.Close())
}

type browserProc struct {
	cmd      *exec.Cmd
	cancel   context.CancelFunc
	debugURL string
	cdp      cdpLink
	// overPipe: the link reaches the whole browser, and commands for the page carry pageSession.
	overPipe    bool
	pageSession atomic.Value
	nextID      atomic.Int64
	cdpMu       sync.Mutex
	pending     map[int64]chan cdpReply

	clientMu sync.Mutex
	client   *WSConn

	width       atomic.Int32
	height      atomic.Int32
	homeURL     string
	done        chan struct{}
	closeOnce   sync.Once
	lastFrameAt atomic.Int64
	paused      atomic.Bool
	guard       atomic.Pointer[selfScope]
	mainFrame   atomic.Value
}

const (
	// screencastMinInterval paces CDP screencast frame acks (~15 FPS cap) so software SwiftShader
	// stays responsive without pegging multi-core CPUs on animated pages or video ads.
	screencastMinInterval = 66 * time.Millisecond
	screencastEveryNth    = 2
	screencastQuality     = 72
)

func screencastAckDelay(lastUnixNano int64, now time.Time) time.Duration {
	if lastUnixNano <= 0 {
		return 0
	}
	elapsed := now.Sub(time.Unix(0, lastUnixNano))
	if elapsed >= screencastMinInterval {
		return 0
	}
	return screencastMinInterval - elapsed
}

// NewManager creates a Desktop Browser manager rooted at <configDir>/browser.
func NewManager(configDir string) *Manager {
	base := ""
	if strings.TrimSpace(configDir) != "" {
		base = filepath.Join(configDir, "browser")
	}
	return &Manager{
		baseDir:    base,
		shutdownCh: make(chan struct{}),
	}
}

// Status returns current installation and running session state.
func (m *Manager) Status() InstallStatus {
	m.mu.Lock()
	st := m.installSt
	busy := m.installing
	m.mu.Unlock()

	st.Supported = cftPlatform() != ""
	if busy {
		return st
	}
	bin, src := FindBrowserBinary(m.baseDir)
	st.BinaryPath = bin
	st.Source = src
	if bin != "" {
		st.State = "ready"
		st.Percent = 100
		if st.Detail == "" {
			if src == "managed" {
				st.Detail = "Built-in Chromium installed"
			} else {
				st.Detail = "System Chromium detected"
			}
		}
	} else if st.State != "error" {
		st.State = "idle"
		st.Percent = 0
	}
	return st
}

// Running reports whether a live Chromium process is currently active.
func (m *Manager) Running() bool {
	m.sessMu.Lock()
	defer m.sessMu.Unlock()
	return m.active != nil
}

// Installing reports whether a Chromium download/extract job is currently in progress.
func (m *Manager) Installing() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.installing
}

// StartInstall kicks off an async on-demand portable Chromium install into <configDir>/browser/runtime.
func (m *Manager) StartInstall() (InstallStatus, error) {
	if m.baseDir == "" {
		return m.Status(), errors.New("browser storage directory is not configured")
	}
	plat := cftPlatform()
	if plat == "" {
		return m.Status(), errors.New("portable browser auto-install is supported on Linux amd64, macOS, and Windows")
	}
	m.mu.Lock()
	if m.installing {
		st := m.installSt
		m.mu.Unlock()
		return st, nil
	}
	if bin, src := FindBrowserBinary(m.baseDir); bin != "" {
		m.installSt = InstallStatus{State: "ready", Percent: 100, BinaryPath: bin, Source: src, Supported: true, Detail: "Built-in Chromium ready"}
		st := m.installSt
		m.mu.Unlock()
		return st, nil
	}
	m.installing = true
	m.installSt = InstallStatus{State: "downloading", Percent: 2, Detail: "Fetching official Chromium release info…", Supported: true}
	st := m.installSt
	m.mu.Unlock()

	go m.runInstall(plat)
	return st, nil
}

func (m *Manager) setInstallStatus(st InstallStatus) {
	m.mu.Lock()
	st.Supported = cftPlatform() != ""
	m.installSt = st
	m.mu.Unlock()
}

func (m *Manager) runInstall(platform string) {
	defer func() {
		m.mu.Lock()
		m.installing = false
		m.mu.Unlock()
	}()

	ver, dlURL, err := fetchDownloadURL(context.Background(), platform)
	if err != nil {
		m.setInstallStatus(InstallStatus{State: "error", Detail: "Could not reach Chromium catalog: " + err.Error()})
		return
	}
	m.setInstallStatus(InstallStatus{State: "downloading", Percent: 5, Version: ver, Detail: fmt.Sprintf("Downloading Chromium %s…", ver)})

	if err := os.MkdirAll(m.baseDir, 0o700); err != nil {
		m.setInstallStatus(InstallStatus{State: "error", Detail: "Could not create browser directory: " + err.Error()})
		return
	}
	zipPath := filepath.Join(m.baseDir, "chromium-download.zip.tmp")
	defer os.Remove(zipPath)

	if err := m.downloadArchive(dlURL, zipPath, ver, downloadQuietLimit); err != nil {
		m.setInstallStatus(InstallStatus{State: "error", Detail: err.Error()})
		return
	}

	m.setInstallStatus(InstallStatus{State: "extracting", Percent: 85, Version: ver, Detail: fmt.Sprintf("Extracting Chromium %s…", ver)})
	stageDir := filepath.Join(m.baseDir, "runtime.staging")
	_ = os.RemoveAll(stageDir)
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		m.setInstallStatus(InstallStatus{State: "error", Detail: err.Error()})
		return
	}
	if err := extractZipSafe(zipPath, stageDir); err != nil {
		_ = os.RemoveAll(stageDir)
		m.setInstallStatus(InstallStatus{State: "error", Detail: "Extract failed: " + err.Error()})
		return
	}
	rtDir := filepath.Join(m.baseDir, "runtime")
	_ = os.RemoveAll(rtDir)
	if err := os.Rename(stageDir, rtDir); err != nil {
		_ = os.RemoveAll(stageDir)
		m.setInstallStatus(InstallStatus{State: "error", Detail: err.Error()})
		return
	}
	bin, src := FindBrowserBinary(m.baseDir)
	if bin == "" {
		m.setInstallStatus(InstallStatus{State: "error", Detail: "Chromium binary was not found after extraction"})
		return
	}
	_ = os.Chmod(bin, 0o755)
	m.setInstallStatus(InstallStatus{
		State:      "ready",
		Percent:    100,
		Version:    ver,
		BinaryPath: bin,
		Source:     src,
		Detail:     fmt.Sprintf("Chromium %s installed and ready!", ver),
	})
}

// downloadArchive saves the Chromium archive to zipPath and reports progress as it goes. A slow line
// may take as long as it needs; the download stops only when nothing arrives for quietLimit.
func (m *Manager) downloadArchive(dlURL, zipPath, ver string, quietLimit time.Duration) error {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	quiet := time.AfterFunc(quietLimit, func() {
		cancel(fmt.Errorf("no data arrived for %g seconds", quietLimit.Seconds()))
	})
	defer quiet.Stop()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, dlURL, nil)
	if err != nil {
		return err
	}
	dlClient := &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			if !isOfficialDownloadURL(req.URL.String()) {
				return errors.New("blocked download redirect to non-official host")
			}
			return nil
		},
	}
	resp, err := dlClient.Do(req)
	if err != nil {
		if cause := context.Cause(ctx); cause != nil {
			err = cause
		}
		return fmt.Errorf("Download failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Download HTTP %d", resp.StatusCode)
	}

	f, err := os.OpenFile(zipPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	total := resp.ContentLength
	var written int64
	buf := make([]byte, 64<<10)
	lastPct := 5
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			quiet.Reset(quietLimit)
			written += int64(n)
			if written > maxDownloadBytes {
				return errors.New("Download exceeded safety limit")
			}
			if _, werr := f.Write(buf[:n]); werr != nil {
				return werr
			}
			if total > 0 {
				pct := 5 + int((written*75)/total)
				if pct > lastPct+1 {
					lastPct = pct
					m.setInstallStatus(InstallStatus{
						State:   "downloading",
						Percent: pct,
						Version: ver,
						Detail:  fmt.Sprintf("Downloading Chromium %s (%d MB / %d MB)…", ver, written>>20, total>>20),
					})
				}
			}
		}
		if rerr == io.EOF {
			return nil
		}
		if rerr != nil {
			if cause := context.Cause(ctx); cause != nil {
				rerr = cause
			}
			return fmt.Errorf("Download interrupted: %w", rerr)
		}
	}
}

// Uninstall stops any running session and deletes the managed runtime (and optionally profile data).
func (m *Manager) Uninstall(removeProfile bool) error {
	m.mu.Lock()
	if m.installing {
		m.mu.Unlock()
		return errors.New("cannot uninstall while browser installation is in progress")
	}
	m.mu.Unlock()
	m.StopSession()
	if m.baseDir == "" {
		return nil
	}
	_ = os.RemoveAll(filepath.Join(m.baseDir, "runtime"))
	if removeProfile {
		_ = os.RemoveAll(filepath.Join(m.baseDir, "profile"))
	}
	m.setInstallStatus(InstallStatus{State: "idle", Percent: 0})
	return nil
}

// StopSession terminates any active headless Chromium process immediately.
func (m *Manager) StopSession() {
	m.sessMu.Lock()
	m.startGen++
	if m.idleTimer != nil {
		m.idleTimer.Stop()
		m.idleTimer = nil
	}
	sc := m.startCancel
	m.startCancel = nil
	p := m.active
	m.active = nil
	m.sessMu.Unlock()
	if sc != nil {
		sc()
	}
	if p != nil {
		p.close()
	}
}

// stopIfActive stops target only if it is still the active session and has no connected client,
// preventing an already-firing idle timer from killing a newer browser session.
func (m *Manager) stopIfActive(target *browserProc) {
	m.stopIfActiveGen(target, 0)
}

func (m *Manager) stopIfActiveGen(target *browserProc, gen uint64) {
	m.sessMu.Lock()
	if m.active != target || (gen != 0 && m.idleTimerGen != gen) {
		m.sessMu.Unlock()
		return
	}
	target.clientMu.Lock()
	hasClient := target.client != nil
	target.clientMu.Unlock()
	if hasClient {
		m.sessMu.Unlock()
		return
	}
	if m.idleTimer != nil {
		m.idleTimer.Stop()
		m.idleTimer = nil
	}
	m.active = nil
	m.sessMu.Unlock()
	target.close()
}

// Shutdown stops any running browser session cleanly when Vibarr shuts down.
func (m *Manager) Shutdown() {
	m.sessMu.Lock()
	m.closed = true
	m.sessMu.Unlock()
	m.StopSession()
}

// preferHTTPWithoutScheme reports whether a bare host[:port] typed without a scheme should default
// to http:// (IP addresses, localhost, LAN suffixes, or explicit non-443 ports) instead of https://.
func preferHTTPWithoutScheme(raw string) bool {
	hostPort := raw
	if slash := strings.IndexAny(hostPort, "/?#"); slash >= 0 {
		hostPort = hostPort[:slash]
	}
	host := hostPort
	port := ""
	if h, p, err := net.SplitHostPort(hostPort); err == nil {
		host = h
		port = p
	}
	host = strings.ToLower(strings.Trim(strings.TrimSuffix(host, "."), "[]"))
	if port == "443" {
		return false
	}
	if port != "" {
		return true
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return true
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".lan") ||
		strings.HasSuffix(host, ".home") || strings.HasSuffix(host, ".home.arpa") ||
		strings.HasSuffix(host, ".internal") {
		return true
	}
	return false
}

// SanitizeNavigateURL permits ONLY http/https URLs and rejects Vibarr's own origin to prevent self-loops.
func SanitizeNavigateURL(raw, vibarrHost string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 2048 || strings.ContainsAny(s, "\r\n\x00") {
		return "", errors.New("invalid URL")
	}
	low := strings.ToLower(s)
	for _, blocked := range []string{"javascript:", "data:", "file:", "chrome:", "chrome-extension:", "about:", "vbscript:", "blob:"} {
		if strings.HasPrefix(low, blocked) {
			return "", errors.New("only http:// and https:// URLs are allowed")
		}
	}
	// If user typed a search phrase (contains space, or no dot & no port & not localhost), search via DuckDuckGo.
	if !strings.Contains(s, "://") {
		first := s
		if slash := strings.IndexAny(first, "/?#"); slash >= 0 {
			first = first[:slash]
		}
		_, _, hasPort := func() (string, string, bool) {
			h, p, err := net.SplitHostPort(first)
			return h, p, err == nil && h != "" && p != ""
		}()
		if strings.ContainsAny(s, " \t") || (!strings.Contains(first, ".") && !hasPort && !strings.EqualFold(first, "localhost")) {
			return "https://duckduckgo.com/?q=" + url.QueryEscape(s), nil
		}
		if preferHTTPWithoutScheme(s) {
			s = "http://" + s
		} else {
			s = "https://" + s
		}
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", errors.New("only http:// and https:// URLs are allowed")
	}
	if (selfScope{host: vibarrHost}).matches(context.Background(), u) {
		return "", errSelfTarget
	}
	return u.String(), nil
}

// parseLooseIPv4 parses Chromium-accepted shortened, decimal, octal, and hex IPv4 forms
// (such as 127.1, 2130706433, 0x7f000001) so loopback self-targeting cannot bypass the guard.
func parseLooseIPv4(host string) (net.IP, bool) {
	if host == "" {
		return nil, false
	}
	parts := strings.Split(host, ".")
	if len(parts) < 1 || len(parts) > 4 {
		return nil, false
	}
	vals := make([]uint64, len(parts))
	for i, p := range parts {
		if p == "" {
			return nil, false
		}
		v, err := strconv.ParseUint(p, 0, 64)
		if err != nil {
			return nil, false
		}
		vals[i] = v
	}
	var ip uint32
	switch len(vals) {
	case 1:
		if vals[0] > 0xffffffff {
			return nil, false
		}
		ip = uint32(vals[0])
	case 2:
		if vals[0] > 0xff || vals[1] > 0xffffff {
			return nil, false
		}
		ip = uint32(vals[0]<<24) | uint32(vals[1])
	case 3:
		if vals[0] > 0xff || vals[1] > 0xff || vals[2] > 0xffff {
			return nil, false
		}
		ip = uint32(vals[0]<<24) | uint32(vals[1]<<16) | uint32(vals[2])
	case 4:
		if vals[0] > 0xff || vals[1] > 0xff || vals[2] > 0xff || vals[3] > 0xff {
			return nil, false
		}
		ip = uint32(vals[0]<<24) | uint32(vals[1]<<16) | uint32(vals[2]<<8) | uint32(vals[3])
	}
	return net.IPv4(byte(ip>>24), byte(ip>>16), byte(ip>>8), byte(ip)), true
}

func browserChildEnv(profileDir string) []string {
	env := []string{
		"HOME=" + profileDir,
		"XDG_CONFIG_HOME=" + filepath.Join(profileDir, ".config"),
		"XDG_CACHE_HOME=" + filepath.Join(profileDir, ".cache"),
	}
	for _, k := range []string{"PATH", "LANG", "LC_ALL", "TZ", "TMPDIR", "DISPLAY", "DBUS_SESSION_BUS_ADDRESS"} {
		if v := os.Getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// debugOverPipe keeps browser control off the network, where any local account could take it over.
// Windows needs its own way to hand over the pipe, so it still uses a local port.
const debugOverPipe = runtime.GOOS != "windows"

// browserStartLimit is how long a slow machine gets to bring the browser up.
const browserStartLimit = 12 * time.Second

// browserLaunchArgs is the command line for the built-in browser. The two
// password-store switches keep it away from the operating system's keychain
// or wallet: it runs with its own home folder, where none exists.
func browserLaunchArgs(profileDir string, width, height int) []string {
	args := []string{
		"--headless=new",
	}
	if needsNoSandbox() {
		args = append(args, "--no-sandbox")
	}
	args = append(args,
		"--disable-dev-shm-usage",
		"--use-mock-keychain",
		"--password-store=basic",
		"--use-gl=angle",
		"--use-angle=swiftshader",
		"--enable-webgl",
		"--enable-unsafe-swiftshader",
		"--renderer-process-limit=4",
		"--lang=en-US",
		"--accept-lang=en-US,en",
		"--mute-audio",
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-infobars",
		"--disable-features=HttpsUpgrades,HttpsFirstBalancedModeAutoEnable",
	)
	if debugOverPipe {
		args = append(args, "--remote-debugging-pipe")
	} else {
		args = append(args, "--remote-debugging-address=127.0.0.1", "--remote-debugging-port=0")
	}
	args = append(args,
		"--user-data-dir="+profileDir,
		fmt.Sprintf("--window-size=%d,%d", width, height),
		"about:blank",
	)
	return args
}

// ensureSession returns the running browser or starts one. Some Linux hosts block the sandbox in ways
// that only show once Chromium exits, so that one failure is retried without it.
func (m *Manager) ensureSession(homeURL, selfHost string, width, height int) (*browserProc, error) {
	bp, err := m.startSession(homeURL, selfHost, width, height)
	if errors.Is(err, errNoUsableSandbox) {
		slog.Warn("this host blocks the browser sandbox; starting the built-in browser without it")
		bp, err = m.startSession(homeURL, selfHost, width, height)
	}
	return bp, err
}

func (m *Manager) startSession(homeURL, selfHost string, width, height int) (*browserProc, error) {
	var (
		myGen   uint64
		ctx     context.Context
		cancel  context.CancelFunc
		startCh chan struct{}
	)
	for {
		m.sessMu.Lock()
		if m.closed {
			m.sessMu.Unlock()
			return nil, errors.New("server is shutting down")
		}
		if m.idleTimer != nil {
			m.idleTimer.Stop()
			m.idleTimer = nil
			m.idleTimerGen++
		}
		if m.active != nil {
			select {
			case <-m.active.done:
				m.active = nil
			default:
				bp := m.active
				m.sessMu.Unlock()
				return bp, nil
			}
		}
		if m.starting != nil {
			waitCh := m.starting
			m.sessMu.Unlock()
			<-waitCh
			continue
		}
		myGen = m.startGen
		ctx, cancel = context.WithCancel(context.Background())
		startCh = make(chan struct{})
		m.starting = startCh
		m.startCancel = cancel
		m.sessMu.Unlock()
		break
	}
	clearStarting := func() {
		m.sessMu.Lock()
		if m.starting == startCh {
			m.starting = nil
			m.startCancel = nil
			close(startCh)
		}
		m.sessMu.Unlock()
	}
	defer clearStarting()

	bin, _ := FindBrowserBinary(m.baseDir)
	if bin == "" {
		cancel()
		return nil, errors.New("built-in browser is not installed yet")
	}
	if width < 480 || width > 3840 {
		width = 1024
	}
	if height < 320 || height > 2160 {
		height = 640
	}
	if homeURL == "" {
		homeURL = "https://duckduckgo.com"
	}

	profileDir := filepath.Join(m.baseDir, "profile")
	if m.baseDir == "" {
		profileDir = filepath.Join(os.TempDir(), "vibarr-browser-profile")
	}
	_ = os.MkdirAll(profileDir, 0o700)
	// Clear stale Chromium singleton locks left behind across crashes / Docker container rebuilds,
	// while refusing to clobber a profile that still has a live Chromium listening on SingletonSocket.
	if err := cleanStaleProfileLocks(profileDir); err != nil {
		cancel()
		return nil, err
	}

	args := browserLaunchArgs(profileDir, width, height)
	withoutSandbox := m.noSandbox.Load()
	if withoutSandbox {
		args = append([]string{"--no-sandbox"}, args...)
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = browserChildEnv(profileDir)
	procutil.Configure(cmd)
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		cancel()
		return nil, err
	}
	cmd.Stderr = stderrW
	bp := &browserProc{
		cmd:     cmd,
		cancel:  cancel,
		pending: map[int64]chan cdpReply{},
		homeURL: homeURL,
		done:    make(chan struct{}),
	}
	bp.width.Store(int32(width))
	bp.height.Store(int32(height))
	scope := &selfScope{host: selfHost, listenPort: int(m.listenPort.Load()), lookup: cachedLookup(lookupHostIPs)}
	var childEnds []*os.File
	if debugOverPipe {
		link, ends, perr := newCDPPipe()
		if perr != nil {
			_ = stderrR.Close()
			_ = stderrW.Close()
			cancel()
			return nil, perr
		}
		bp.cdp, bp.overPipe, childEnds = link, true, ends
		cmd.ExtraFiles = childEnds
		bp.guard.Store(scope)
	}
	// Run Start and Wait on one OS-locked thread so Linux Pdeathsig stays bound for the full
	// browser lifetime and kills Chromium if Vibarr exits abruptly.
	startErrCh := make(chan error, 1)
	waitDone := make(chan struct{})
	var onExitMu sync.Mutex
	var onExit func()
	go func() {
		release := procutil.TieToParentLifetime(cmd)
		defer release()
		serr := cmd.Start()
		for _, f := range childEnds {
			_ = f.Close()
		}
		if serr != nil {
			_ = stderrW.Close()
			startErrCh <- serr
			close(waitDone)
			return
		}
		_ = stderrW.Close()
		startErrCh <- nil
		_ = cmd.Wait()
		close(waitDone)
		onExitMu.Lock()
		fn := onExit
		onExitMu.Unlock()
		if fn != nil {
			fn()
		}
	}()
	if err := <-startErrCh; err != nil {
		_ = stderrR.Close()
		bp.close()
		return nil, fmt.Errorf("could not launch Chromium: %w", err)
	}

	wsCh := make(chan string, 1)
	errLineCh := make(chan string, 1)
	var sandboxBlocked atomic.Bool
	go func() {
		defer stderrR.Close()
		defer close(wsCh)
		br := bufio.NewReaderSize(stderrR, 16*1024)
		lastErr := ""
		var lineBuf strings.Builder
		for {
			part, isPrefix, rerr := br.ReadLine()
			if len(part) > 0 && lineBuf.Len() < 4096 {
				rem := 4096 - lineBuf.Len()
				if len(part) > rem {
					part = part[:rem]
				}
				lineBuf.Write(part)
			}
			if !isPrefix && lineBuf.Len() > 0 {
				line := lineBuf.String()
				lineBuf.Reset()
				if m := cdpListenRe.FindStringSubmatch(line); len(m) == 2 {
					select {
					case wsCh <- m[1]:
					default:
					}
				} else if strings.Contains(line, "ERROR:") || strings.Contains(line, "FATAL:") {
					lastErr = line
					if strings.Contains(line, "No usable sandbox") || strings.Contains(line, "SUID sandbox helper binary was found, but is not configured correctly") {
						sandboxBlocked.Store(true)
					}
				}
			}
			if rerr != nil {
				break
			}
		}
		if lastErr != "" {
			select {
			case errLineCh <- lastErr:
			default:
			}
		}
	}()

	// startFailed waits for the browser to go and works out why it never became ready.
	startFailed := func() error {
		bp.close()
		<-waitDone
		giveUp := time.After(2 * time.Second)
		for open := true; open; {
			select {
			case _, open = <-wsCh:
			case <-giveUp:
				open = false
			}
		}
		select {
		case e := <-errLineCh:
			slog.Warn("desktop browser failed to start", "stderr", e)
		default:
		}
		m.sessMu.Lock()
		stopped := m.closed || m.startGen != myGen
		m.sessMu.Unlock()
		if stopped {
			return errors.New("browser startup cancelled")
		}
		if sandboxBlocked.Load() && !withoutSandbox {
			m.noSandbox.Store(true)
			return errNoUsableSandbox
		}
		return errors.New("browser exited before ready")
	}
	startTimedOut := func() error {
		bp.close()
		<-waitDone
		slog.Warn("desktop browser did not start in time")
		return errors.New("browser did not start in time")
	}
	startLimit := time.After(browserStartLimit)

	if bp.overPipe {
		go bp.readCDPLoop()
		attached := make(chan error, 1)
		go func() { attached <- bp.attachPage() }()
		select {
		case aerr := <-attached:
			if aerr != nil {
				return nil, startFailed()
			}
		case <-ctx.Done():
			return nil, startFailed()
		case <-startLimit:
			return nil, startTimedOut()
		}
	} else {
		select {
		case bp.debugURL = <-wsCh:
			if bp.debugURL == "" {
				return nil, startFailed()
			}
		case <-ctx.Done():
			return nil, startFailed()
		case <-startLimit:
			return nil, startTimedOut()
		}
		// Discover the page target WebSocket URL via local CDP /json/list.
		pageWS, derr := discoverPageTarget(ctx, bp.debugURL)
		if derr != nil {
			cancel()
			<-waitDone
			return nil, derr
		}
		conn, derr := DialLocalWS(pageWS, 6*time.Second)
		if derr != nil {
			cancel()
			<-waitDone
			return nil, derr
		}
		bp.cdp = conn
		if du, perr := url.Parse(bp.debugURL); perr == nil {
			scope.cdpPort = du.Port()
		}
		bp.guard.Store(scope)
		go bp.readCDPLoop()
	}
	exitedPID := 0
	if cmd.Process != nil {
		exitedPID = cmd.Process.Pid
	}
	exitCleanup := func() {
		bp.close()
		cleanProfileLocksForPID(profileDir, exitedPID)
	}
	onExitMu.Lock()
	alreadyExited := false
	select {
	case <-waitDone:
		alreadyExited = true
	default:
		onExit = exitCleanup
	}
	onExitMu.Unlock()
	if alreadyExited {
		exitCleanup()
	}

	_, _ = bp.cdpCall("Page.enable", nil)
	_, _ = bp.cdpCall("Network.enable", nil)
	if _, ferr := bp.cdpCall("Fetch.enable", pauseAllRequests); ferr != nil {
		bp.close()
		return nil, fmt.Errorf("failed to guard browser requests: %w", ferr)
	}
	if _, aerr := bp.cdpCall("Target.setAutoAttach", attachChildTargets); aerr != nil {
		bp.close()
		return nil, fmt.Errorf("failed to guard browser frames: %w", aerr)
	}
	if _, derr := bp.cdpCall("Browser.setDownloadBehavior", map[string]any{"behavior": "deny"}); derr != nil {
		if _, perr := bp.cdpCall("Page.setDownloadBehavior", map[string]any{"behavior": "deny"}); perr != nil {
			bp.close()
			return nil, fmt.Errorf("failed to disable browser downloads: %w", derr)
		}
	}
	// Strip the "HeadlessChrome" token and align Client Hints (Sec-CH-UA) with the installed Chromium version
	// so modern HTTPS sites render standard desktop layouts consistently.
	desktopUA := "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/136.0.0.0 Safari/537.36"
	fullVer := "136.0.0.0"
	majorVer := "136"
	if rawVer, verr := bp.cdpCall("Browser.getVersion", nil); verr == nil {
		var v struct {
			Product   string `json:"product"`
			UserAgent string `json:"userAgent"`
		}
		if json.Unmarshal(rawVer, &v) == nil {
			if v.UserAgent != "" {
				desktopUA = strings.ReplaceAll(v.UserAgent, "HeadlessChrome/", "Chrome/")
			}
			if _, ver, ok := strings.Cut(v.Product, "/"); ok && ver != "" {
				fullVer = ver
				if maj, _, ok := strings.Cut(ver, "."); ok && maj != "" {
					majorVer = maj
				}
			}
		}
	}
	_, _ = bp.cdpCall("Emulation.setUserAgentOverride", map[string]any{
		"userAgent":      desktopUA,
		"acceptLanguage": "en-US,en;q=0.9",
		"platform":       "Linux x86_64",
		"userAgentMetadata": map[string]any{
			"brands": []map[string]string{
				{"brand": "Chromium", "version": majorVer},
				{"brand": "Google Chrome", "version": majorVer},
				{"brand": "Not_A Brand", "version": "99"},
			},
			"fullVersionList": []map[string]string{
				{"brand": "Chromium", "version": fullVer},
				{"brand": "Google Chrome", "version": fullVer},
				{"brand": "Not_A Brand", "version": "99.0.0.0"},
			},
			"fullVersion":     fullVer,
			"platform":        "Linux",
			"platformVersion": "6.8.0",
			"architecture":    "x86",
			"bitness":         "64",
			"model":           "",
			"mobile":          false,
		},
	})
	_, _ = bp.cdpCall("Emulation.setFocusEmulationEnabled", map[string]any{"enabled": true})
	// Route target="_blank" and window.open links into the current viewport so clicking links never appears dead.
	_, _ = bp.cdpCall("Page.addScriptToEvaluateOnNewDocument", map[string]any{
		"source": `(() => {
			const origOpen = window.open;
			window.open = function(url) {
				if (typeof url === 'string' && /^https?:\/\//i.test(url)) {
					window.location.assign(url);
					return window;
				}
				return origOpen ? origOpen.apply(this, arguments) : null;
			};
			document.addEventListener('click', (e) => {
				const a = e.target && e.target.closest ? e.target.closest('a[target="_blank"]') : null;
				if (a && a.href && /^https?:\/\//i.test(a.href)) {
					e.preventDefault();
					window.location.assign(a.href);
				}
			}, true);
		})();`,
	})
	_, _ = bp.cdpCall("Emulation.setDeviceMetricsOverride", map[string]any{
		"width": width, "height": height, "deviceScaleFactor": 1, "mobile": false,
	})
	_, _ = bp.cdpCall("Page.startScreencast", map[string]any{
		"format": "jpeg", "quality": screencastQuality, "maxWidth": width, "maxHeight": height, "everyNthFrame": screencastEveryNth,
	})
	_, _ = bp.cdpCall("Page.navigate", map[string]any{"url": homeURL})

	m.sessMu.Lock()
	if m.closed || m.startGen != myGen {
		m.sessMu.Unlock()
		bp.close()
		return nil, errors.New("browser session stopped during startup")
	}
	m.active = bp
	if m.starting == startCh {
		m.starting = nil
		m.startCancel = nil
		close(startCh)
	}
	m.sessMu.Unlock()
	return bp, nil
}

// attachPage waits for the browser's first page and opens a session on it.
func (p *browserProc) attachPage() error {
	for {
		// The first answer only comes once the browser is up, so it gets the whole start limit.
		raw, err := p.cdpCallWithin(browserStartLimit, "Target.getTargets", nil)
		if err != nil {
			return err
		}
		var list struct {
			TargetInfos []struct {
				TargetID string `json:"targetId"`
				Type     string `json:"type"`
			} `json:"targetInfos"`
		}
		if err := json.Unmarshal(raw, &list); err != nil {
			return err
		}
		for _, t := range list.TargetInfos {
			if t.Type != "page" {
				continue
			}
			raw, err := p.cdpCall("Target.attachToTarget", map[string]any{"targetId": t.TargetID, "flatten": true})
			if err != nil {
				return err
			}
			var at struct {
				SessionID string `json:"sessionId"`
			}
			if err := json.Unmarshal(raw, &at); err != nil {
				return err
			}
			if at.SessionID == "" {
				return errors.New("could not attach to browser page target")
			}
			p.pageSession.Store(at.SessionID)
			return nil
		}
		select {
		case <-p.done:
			return errors.New("browser closed")
		case <-time.After(150 * time.Millisecond):
		}
	}
}

// pageSessionID names the page on a link to the whole browser; "" when the link is the page's own.
func (p *browserProc) pageSessionID() string {
	id, _ := p.pageSession.Load().(string)
	return id
}

func discoverPageTarget(ctx context.Context, browserWS string) (string, error) {
	u, err := url.Parse(browserWS)
	if err != nil {
		return "", err
	}
	listURL := "http://" + u.Host + "/json/list"
	client := &http.Client{
		Timeout: 4 * time.Second,
		Transport: &http.Transport{
			Proxy:             nil,
			DisableKeepAlives: true,
		},
	}
	for i := 0; i < 15; i++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		req, rerr := http.NewRequestWithContext(ctx, http.MethodGet, listURL, nil)
		if rerr != nil {
			return "", rerr
		}
		resp, err := client.Do(req)
		if err == nil {
			var targets []struct {
				Type                 string `json:"type"`
				WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&targets)
			_ = resp.Body.Close()
			for _, t := range targets {
				if t.Type == "page" && strings.HasPrefix(t.WebSocketDebuggerURL, "ws://127.0.0.1:") {
					return t.WebSocketDebuggerURL, nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
	return "", errors.New("could not attach to browser page target")
}

func (p *browserProc) close() {
	p.closeOnce.Do(func() {
		close(p.done)
		// Stop the browser first: on some systems closing the link waits for a read in progress.
		if p.cancel != nil {
			p.cancel()
		}
		if p.cdp != nil {
			_ = p.cdp.Close()
		}
		p.clientMu.Lock()
		if p.client != nil {
			_ = p.client.Close()
			p.client = nil
		}
		p.clientMu.Unlock()
	})
}

func (p *browserProc) cdpCall(method string, params any) (json.RawMessage, error) {
	return p.cdpCallWithin(6*time.Second, method, params)
}

func (p *browserProc) cdpCallWithin(limit time.Duration, method string, params any) (json.RawMessage, error) {
	id := p.nextID.Add(1)
	ch := make(chan cdpReply, 1)
	p.cdpMu.Lock()
	p.pending[id] = ch
	p.cdpMu.Unlock()

	msg := map[string]any{"id": id, "method": method}
	if sid := p.pageSessionID(); sid != "" {
		msg["sessionId"] = sid
	}
	if params != nil {
		msg["params"] = params
	}
	raw, _ := json.Marshal(msg)
	if err := p.cdp.WriteText(raw); err != nil {
		p.cdpMu.Lock()
		delete(p.pending, id)
		p.cdpMu.Unlock()
		return nil, err
	}
	select {
	case rep := <-ch:
		return rep.result, rep.err
	case <-p.done:
		return nil, errors.New("browser closed")
	case <-time.After(limit):
		p.cdpMu.Lock()
		delete(p.pending, id)
		p.cdpMu.Unlock()
		return nil, errors.New("browser command timeout")
	}
}

func (p *browserProc) sendToClient(v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		return
	}
	p.clientMu.Lock()
	cl := p.client
	p.clientMu.Unlock()
	if cl != nil {
		_ = cl.WriteText(raw)
	}
}

func (p *browserProc) pushMeta() {
	raw, err := p.cdpCall("Page.getNavigationHistory", nil)
	if err != nil {
		return
	}
	var hist struct {
		CurrentIndex int `json:"currentIndex"`
		Entries      []struct {
			ID    int    `json:"id"`
			URL   string `json:"url"`
			Title string `json:"title"`
		} `json:"entries"`
	}
	if json.Unmarshal(raw, &hist) != nil || hist.CurrentIndex < 0 || hist.CurrentIndex >= len(hist.Entries) {
		return
	}
	cur := hist.Entries[hist.CurrentIndex]
	p.sendToClient(map[string]any{
		"type":       "meta",
		"url":        cur.URL,
		"title":      cur.Title,
		"canBack":    hist.CurrentIndex > 0,
		"canForward": hist.CurrentIndex < len(hist.Entries)-1,
	})
}

func (p *browserProc) readCDPLoop() {
	defer p.close()
	for {
		raw, err := p.cdp.ReadText()
		if err != nil {
			return
		}
		var env struct {
			ID        int64           `json:"id"`
			Method    string          `json:"method"`
			SessionID string          `json:"sessionId"`
			Params    json.RawMessage `json:"params"`
			Result    json.RawMessage `json:"result"`
			Error     *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &env) != nil {
			continue
		}
		if env.ID > 0 {
			p.cdpMu.Lock()
			ch := p.pending[env.ID]
			delete(p.pending, env.ID)
			p.cdpMu.Unlock()
			if ch != nil {
				rep := cdpReply{result: env.Result}
				if env.Error != nil {
					rep.err = fmt.Errorf("cdp error %d: %s", env.Error.Code, env.Error.Message)
				}
				ch <- rep
			}
			continue
		}
		switch env.Method {
		case "Page.screencastFrame":
			var f struct {
				Data      string `json:"data"`
				SessionID int64  `json:"sessionId"`
				Metadata  struct {
					DeviceWidth  float64 `json:"deviceWidth"`
					DeviceHeight float64 `json:"deviceHeight"`
				} `json:"metadata"`
			}
			if json.Unmarshal(env.Params, &f) == nil {
				// Pace acks to ~15 FPS so software SwiftShader never pegs CPU on continuous animations,
				// and stop acking while paused or detached.
				if p.paused.Load() {
					continue
				}
				p.clientMu.Lock()
				hasClient := p.client != nil
				p.clientMu.Unlock()
				if !hasClient {
					continue
				}
				now := time.Now()
				delay := screencastAckDelay(p.lastFrameAt.Swap(now.UnixNano()), now)
				go func(sid int64, wait time.Duration) {
					if wait > 0 {
						t := time.NewTimer(wait)
						defer t.Stop()
						select {
						case <-t.C:
						case <-p.done:
							return
						}
					}
					if p.paused.Load() {
						return
					}
					_, _ = p.cdpCall("Page.screencastFrameAck", map[string]any{"sessionId": sid})
				}(f.SessionID, delay)
				p.sendToClient(map[string]any{
					"type":   "frame",
					"data":   f.Data,
					"width":  int(f.Metadata.DeviceWidth),
					"height": int(f.Metadata.DeviceHeight),
				})
			}
		case "Fetch.requestPaused":
			var ev struct {
				RequestID    string `json:"requestId"`
				FrameID      string `json:"frameId"`
				ResourceType string `json:"resourceType"`
				Request      struct {
					URL string `json:"url"`
				} `json:"request"`
			}
			if json.Unmarshal(env.Params, &ev) == nil && ev.RequestID != "" {
				go p.answerPausedRequest(env.SessionID, ev.RequestID, ev.Request.URL, ev.ResourceType, ev.FrameID)
			}
		case "Target.attachedToTarget":
			var at struct {
				SessionID string `json:"sessionId"`
			}
			// On a pipe, an event with no session of its own is attachPage opening the page.
			if p.overPipe && env.SessionID == "" {
				continue
			}
			if json.Unmarshal(env.Params, &at) == nil && at.SessionID != "" {
				go p.guardChildTarget(at.SessionID)
			}
		case "Target.detachedFromTarget":
			var gone struct {
				SessionID string `json:"sessionId"`
			}
			if json.Unmarshal(env.Params, &gone) == nil && gone.SessionID != "" && gone.SessionID == p.pageSessionID() {
				return
			}
		case "Page.frameNavigated", "Page.loadEventFired", "Page.navigatedWithinDocument":
			if env.Method == "Page.frameNavigated" {
				var nav struct {
					Frame struct {
						ID       string `json:"id"`
						ParentID string `json:"parentId"`
					} `json:"frame"`
				}
				if json.Unmarshal(env.Params, &nav) == nil && nav.Frame.ID != "" && nav.Frame.ParentID == "" {
					p.mainFrame.Store(nav.Frame.ID)
				}
			}
			go p.pushMeta()
		case "Page.javascriptDialogOpening":
			var dlg struct {
				Type string `json:"type"`
			}
			_ = json.Unmarshal(env.Params, &dlg)
			// Declining "beforeunload" would keep the owner on the page for good.
			go p.cdpSend(p.pageSessionID(), "Page.handleJavaScriptDialog", map[string]any{"accept": dlg.Type == "beforeunload"})
		}
	}
}

// profileInUse reports whether another Chromium instance is actively listening on profileDir's
// SingletonSocket, without relying on PIDs (which can be reused across container restarts).
func profileInUse(profileDir string) bool {
	if strings.TrimSpace(profileDir) == "" {
		return false
	}
	sockPath := filepath.Join(profileDir, "SingletonSocket")
	if resolved, err := filepath.EvalSymlinks(sockPath); err == nil {
		sockPath = resolved
	}
	conn, err := net.DialTimeout("unix", sockPath, 150*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// cleanStaleProfileLocks removes Chromium POSIX singleton lock symlinks left behind after a crash
// or Docker container hostname/PID restart so the persistent browser profile always relaunches cleanly,
// unless a live Chromium is still actively listening on SingletonSocket.
func cleanStaleProfileLocks(profileDir string) error {
	if strings.TrimSpace(profileDir) == "" {
		return nil
	}
	if profileInUse(profileDir) {
		return errors.New("browser profile is already in use by another Chromium process")
	}
	for _, name := range []string{"SingletonLock", "SingletonCookie", "SingletonSocket"} {
		_ = os.Remove(filepath.Join(profileDir, name))
	}
	return nil
}

// cleanProfileLocksForPID removes Chromium singleton locks on exit only if SingletonLock belongs
// to exitedPID (or is absent), so a late-exiting previous browser never removes a newer session's lock.
func cleanProfileLocksForPID(profileDir string, exitedPID int) {
	if strings.TrimSpace(profileDir) == "" {
		return
	}
	if exitedPID > 0 {
		lockPath := filepath.Join(profileDir, "SingletonLock")
		if target, err := os.Readlink(lockPath); err == nil {
			if idx := strings.LastIndex(target, "-"); idx > 0 {
				lockHost := target[:idx]
				if pid, perr := strconv.Atoi(target[idx+1:]); perr == nil && pid > 0 {
					if myHost, herr := os.Hostname(); herr == nil && lockHost == myHost && pid != exitedPID {
						return
					}
				}
			}
		}
	}
	cleanStaleProfileLocks(profileDir)
}

// ServeWSWithAuth upgrades the owner's browser UI connection and periodically re-checks
// stillAuthorized (when non-nil) so revoked sessions or locked desktops drop the socket promptly.
func (m *Manager) ServeWSWithAuth(w http.ResponseWriter, r *http.Request, homeURL string, stillAuthorized func() bool) {
	ws, err := UpgradeWS(w, r)
	if err != nil {
		slog.Warn("desktop browser websocket upgrade failed", "err", err)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	defer ws.Close()

	if stillAuthorized != nil {
		authDone := make(chan struct{})
		defer close(authDone)
		go func() {
			ticker := time.NewTicker(15 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-authDone:
					return
				case <-ticker.C:
					if !stillAuthorized() {
						_ = ws.Close()
						return
					}
				}
			}
		}()
	}

	m.noteListenPort(r)
	bp, err := m.ensureSession(homeURL, r.Host, 1024, 640)
	if err != nil {
		slog.Warn("desktop browser session start failed", "err", err)
		msg, _ := json.Marshal(map[string]any{"type": "error", "detail": err.Error()})
		_ = ws.WriteText(msg)
		return
	}

	// A session started under another address keeps guarding the one in use now.
	if sc := bp.guard.Load(); sc != nil && (sc.host != r.Host || sc.listenPort != int(m.listenPort.Load())) {
		next := *sc
		next.host = r.Host
		next.listenPort = int(m.listenPort.Load())
		bp.guard.Store(&next)
	}

	// Attach this UI client (detaching any stale previous tab cleanly).
	bp.clientMu.Lock()
	if bp.client != nil {
		_ = bp.client.Close()
	}
	bp.client = ws
	bp.clientMu.Unlock()

	// Push current page metadata + kick one fresh screencast frame right away.
	bp.paused.Store(false)
	go func() {
		bp.pushMeta()
		_, _ = bp.cdpCall("Page.stopScreencast", nil)
		_, _ = bp.cdpCall("Page.startScreencast", map[string]any{
			"format": "jpeg", "quality": screencastQuality, "maxWidth": int(bp.width.Load()), "maxHeight": int(bp.height.Load()), "everyNthFrame": screencastEveryNth,
		})
	}()

	defer func() {
		bp.clientMu.Lock()
		if bp.client == ws {
			bp.client = nil
		}
		hasClient := bp.client != nil
		bp.clientMu.Unlock()
		if !hasClient {
			bp.paused.Store(true)
			go func() { _, _ = bp.cdpCall("Page.stopScreencast", nil) }()
		}
		// Arm idle shutdown so Chromium uses 0 MB RAM shortly after closing the Browser window.
		m.sessMu.Lock()
		if m.active == bp {
			if m.idleTimer != nil {
				m.idleTimer.Stop()
			}
			m.idleTimerGen++
			gen := m.idleTimerGen
			m.idleTimer = time.AfterFunc(25*time.Second, func() {
				m.stopIfActiveGen(bp, gen)
			})
		}
		m.sessMu.Unlock()
	}()

	vibarrHost := r.Host
	var lastAuthCheck time.Time
	for {
		raw, err := ws.ReadText()
		if err != nil {
			return
		}
		if stillAuthorized != nil && time.Since(lastAuthCheck) >= authRecheckEvery {
			if !stillAuthorized() {
				return
			}
			lastAuthCheck = time.Now()
		}
		var cmd struct {
			Type       string  `json:"type"`
			URL        string  `json:"url"`
			Width      int     `json:"width"`
			Height     int     `json:"height"`
			Action     string  `json:"action"`
			X          float64 `json:"x"`
			Y          float64 `json:"y"`
			Button     string  `json:"button"`
			Buttons    int     `json:"buttons"`
			ClickCount int     `json:"clickCount"`
			DeltaX     float64 `json:"deltaX"`
			DeltaY     float64 `json:"deltaY"`
			Key        string  `json:"key"`
			Code       string  `json:"code"`
			Text       string  `json:"text"`
			KeyCode    int     `json:"keyCode"`
			Modifiers  int     `json:"modifiers"`
		}
		if json.Unmarshal(raw, &cmd) != nil {
			continue
		}
		switch cmd.Type {
		case "navigate":
			safe, uerr := SanitizeNavigateURL(cmd.URL, vibarrHost)
			if uerr != nil {
				bp.sendToClient(map[string]any{"type": "notice", "detail": uerr.Error()})
				continue
			}
			_, _ = bp.cdpCall("Page.navigate", map[string]any{"url": safe})
		case "back", "forward":
			rawH, herr := bp.cdpCall("Page.getNavigationHistory", nil)
			if herr != nil {
				continue
			}
			var hist struct {
				CurrentIndex int `json:"currentIndex"`
				Entries      []struct {
					ID int `json:"id"`
				} `json:"entries"`
			}
			if json.Unmarshal(rawH, &hist) == nil {
				target := hist.CurrentIndex - 1
				if cmd.Type == "forward" {
					target = hist.CurrentIndex + 1
				}
				if target >= 0 && target < len(hist.Entries) {
					_, _ = bp.cdpCall("Page.navigateToHistoryEntry", map[string]any{"entryId": hist.Entries[target].ID})
				}
			}
		case "reload":
			_, _ = bp.cdpCall("Page.reload", nil)
		case "pause":
			bp.paused.Store(true)
			_, _ = bp.cdpCall("Page.stopScreencast", nil)
		case "resume":
			bp.paused.Store(false)
			_, _ = bp.cdpCall("Page.stopScreencast", nil)
			_, _ = bp.cdpCall("Page.startScreencast", map[string]any{
				"format": "jpeg", "quality": screencastQuality, "maxWidth": int(bp.width.Load()), "maxHeight": int(bp.height.Load()), "everyNthFrame": screencastEveryNth,
			})
		case "resize":
			w := max(480, min(3840, cmd.Width))
			h := max(320, min(2160, cmd.Height))
			if int32(w) != bp.width.Load() || int32(h) != bp.height.Load() {
				bp.width.Store(int32(w))
				bp.height.Store(int32(h))
				_, _ = bp.cdpCall("Emulation.setDeviceMetricsOverride", map[string]any{
					"width": w, "height": h, "deviceScaleFactor": 1, "mobile": false,
				})
				if !bp.paused.Load() {
					_, _ = bp.cdpCall("Page.stopScreencast", nil)
					_, _ = bp.cdpCall("Page.startScreencast", map[string]any{
						"format": "jpeg", "quality": screencastQuality, "maxWidth": w, "maxHeight": h, "everyNthFrame": screencastEveryNth,
					})
				}
			}
		// Input is sent without waiting: a busy page answers late or never, and must not hold up the toolbar.
		case "mouse":
			ev := map[string]any{
				"x": cmd.X, "y": cmd.Y, "modifiers": cmd.Modifiers,
			}
			switch cmd.Action {
			case "move":
				ev["type"] = "mouseMoved"
				if held := heldButton(cmd.Buttons); held != "" {
					ev["button"] = held
					ev["buttons"] = cmd.Buttons & 7
				}
			case "down":
				ev["type"] = "mousePressed"
				ev["button"] = nonEmpty(cmd.Button, "left")
				ev["clickCount"] = max(1, cmd.ClickCount)
			case "up":
				ev["type"] = "mouseReleased"
				ev["button"] = nonEmpty(cmd.Button, "left")
				ev["clickCount"] = max(1, cmd.ClickCount)
			case "wheel":
				ev["type"] = "mouseWheel"
				ev["deltaX"] = cmd.DeltaX
				ev["deltaY"] = cmd.DeltaY
			default:
				continue
			}
			bp.cdpSend(bp.pageSessionID(), "Input.dispatchMouseEvent", ev)
		case "key":
			ev := map[string]any{
				"key":                   cmd.Key,
				"code":                  cmd.Code,
				"windowsVirtualKeyCode": cmd.KeyCode,
				"nativeVirtualKeyCode":  cmd.KeyCode,
				"modifiers":             cmd.Modifiers,
			}
			switch cmd.Action {
			case "down":
				ev["type"] = "rawKeyDown"
				if len(cmd.Text) > 0 {
					ev["type"] = "keyDown"
					ev["text"] = cmd.Text
					ev["unmodifiedText"] = cmd.Text
				}
			case "up":
				ev["type"] = "keyUp"
			case "char":
				ev["type"] = "char"
				ev["text"] = cmd.Text
			default:
				continue
			}
			bp.cdpSend(bp.pageSessionID(), "Input.dispatchKeyEvent", ev)
		case "paste":
			if len(cmd.Text) > 0 && len(cmd.Text) <= 65536 {
				bp.cdpSend(bp.pageSessionID(), "Input.insertText", map[string]any{"text": cmd.Text})
			}
		default:
			slog.Debug("unknown browser ws command", "type", cmd.Type)
		}
	}
}

// heldButton names the button a mouse move is dragging with, from the browser's "buttons" bits.
func heldButton(buttons int) string {
	switch {
	case buttons&1 != 0:
		return "left"
	case buttons&2 != 0:
		return "right"
	case buttons&4 != 0:
		return "middle"
	}
	return ""
}

func nonEmpty(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}
