package logring

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/vibarr/vibarr/internal/db"
)

// Config controls bounded disk log rotation and optional remote log shipping.
// Every numeric limit is strictly clamped server-side so logs can never grow unbounded.
type Config struct {
	MinLevel       string `json:"min_level"`      // debug | info | warn | error
	FileEnabled    bool   `json:"file_enabled"`   // write bounded rotating vibarr.log
	MaxFileMB      int    `json:"max_file_mb"`    // 1..50 MB per file (default 10)
	MaxBackups     int    `json:"max_backups"`    // 0..10 rotated backups (default 3)
	RetentionDays  int    `json:"retention_days"` // 1..30 days (default 7)
	SinkType       string `json:"sink_type"`      // none | syslog_udp | syslog_tcp | loki | seq | http_json
	SinkTarget     string `json:"sink_target"`    // host:port for syslog, or http(s)://... for loki/seq/http_json
	SinkToken      string `json:"sink_token,omitempty"`
	ClearSinkToken bool   `json:"clear_sink_token,omitempty"`
	HasSinkToken   bool   `json:"has_sink_token"`
}

// Status reports live disk footprint & remote shipper telemetry without ever triggering log recursion.
type Status struct {
	Config        Config `json:"config"`
	LogDir        string `json:"log_dir"`
	DiskBytes     int64  `json:"disk_bytes"`
	DiskFiles     int    `json:"disk_files"`
	RingCount     int    `json:"ring_count"`
	RingCapacity  int    `json:"ring_capacity"`
	ShipperSent   int64  `json:"shipper_sent"`
	ShipperFailed int64  `json:"shipper_failed"`
	ShipperDrop   int64  `json:"shipper_dropped"`
	LastShipError string `json:"last_ship_error,omitempty"`
}

// SinkTestResult is returned by POST /api/v1/system/logs/test-sink.
type SinkTestResult struct {
	OK        bool   `json:"ok"`
	Status    int    `json:"status,omitempty"`
	LatencyMS int64  `json:"latency_ms"`
	Detail    string `json:"detail"`
}

const (
	loggingNamespace = "logging"
	loggingKey       = "config"
	// The sink address and token are credentials: each lives in its own settings row, sealed by
	// the credential vault, and the config row never holds them.
	loggingTargetKey = "sink_target"
	loggingTokenKey  = "sink_token"
	sinkTargetAAD    = "logging.sink_target"
	sinkTokenAAD     = "logging.sink_token"
	sinkMask         = "••••••••"
	shipQueueCap     = 1024
)

// maskSinkTarget returns an HTTP sink address that is safe to show: every query value and every
// long path segment (where log services put ingest tokens) is replaced by a mask. Syslog host:port
// targets carry no credential and are returned unchanged.
func maskSinkTarget(target string) string {
	u, err := url.Parse(target)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return target
	}
	segs := strings.Split(u.EscapedPath(), "/")
	for i, seg := range segs {
		if len(seg) >= 16 {
			segs[i] = seg[:4] + sinkMask
		}
	}
	out := u.Scheme + "://" + u.Host + strings.Join(segs, "/")
	if u.RawQuery != "" {
		pairs := strings.Split(u.RawQuery, "&")
		for i, pair := range pairs {
			if name, _, found := strings.Cut(pair, "="); found {
				pairs[i] = name + "=" + sinkMask
			} else if pair != "" {
				pairs[i] = sinkMask
			}
		}
		out += "?" + strings.Join(pairs, "&")
	}
	return out
}

// resolveSinkTarget maps the masked address the API hands out back to the saved one. A target that
// still contains the mask after that was edited around a hidden credential and cannot be used.
func resolveSinkTarget(target, saved string) (string, error) {
	if saved != "" && target == maskSinkTarget(saved) {
		return saved, nil
	}
	if strings.Contains(target, sinkMask) {
		return "", errors.New("enter the full log server address again; the saved one is hidden and cannot be edited in place")
	}
	return target, nil
}

func DefaultConfig() Config {
	return Config{
		MinLevel:      "info",
		FileEnabled:   true,
		MaxFileMB:     10,
		MaxBackups:    3,
		RetentionDays: 7,
		SinkType:      "none",
	}
}

func ClampConfig(in Config) Config {
	switch strings.ToLower(strings.TrimSpace(in.MinLevel)) {
	case "debug", "info", "warn", "error":
		in.MinLevel = strings.ToLower(strings.TrimSpace(in.MinLevel))
	default:
		in.MinLevel = "info"
	}
	if in.MaxFileMB < 1 {
		in.MaxFileMB = 1
	}
	if in.MaxFileMB > 50 {
		in.MaxFileMB = 50
	}
	if in.MaxBackups < 0 {
		in.MaxBackups = 0
	}
	if in.MaxBackups > 10 {
		in.MaxBackups = 10
	}
	if in.RetentionDays < 1 {
		in.RetentionDays = 1
	}
	if in.RetentionDays > 30 {
		in.RetentionDays = 30
	}
	switch strings.ToLower(strings.TrimSpace(in.SinkType)) {
	case "syslog_udp", "syslog_tcp", "loki", "seq", "http_json":
		in.SinkType = strings.ToLower(strings.TrimSpace(in.SinkType))
	default:
		in.SinkType = "none"
	}
	in.SinkTarget = strings.TrimSpace(in.SinkTarget)
	in.SinkToken = strings.TrimSpace(in.SinkToken)
	return in
}

// ValidateSink checks target format and blocks unsafe URL schemes/userinfo or metadata addresses.
func ValidateSink(sinkType, target string) error {
	switch sinkType {
	case "", "none":
		return nil
	case "syslog_udp", "syslog_tcp":
		host, portStr, err := net.SplitHostPort(target)
		if err != nil || strings.TrimSpace(host) == "" {
			return errors.New("syslog target must be host:port (e.g. 192.168.1.10:514)")
		}
		p, perr := strconv.Atoi(portStr)
		if perr != nil || p < 1 || p > 65535 {
			return errors.New("syslog port must be between 1 and 65535")
		}
		return nil
	case "loki", "seq", "http_json":
		u, err := url.Parse(target)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return errors.New("HTTP/Loki/Seq sink target must be a valid http:// or https:// URL")
		}
		if u.User != nil {
			return errors.New("sink URL must not contain userinfo; use the Bearer Token field instead")
		}
		return nil
	default:
		return errors.New("unsupported sink_type")
	}
}

var (
	sinkNAT64Prefix      = netip.MustParsePrefix("64:ff9b::/96")
	sinkNAT64LocalPrefix = netip.MustParsePrefix("64:ff9b:1::/48")
	sink6to4Prefix       = netip.MustParsePrefix("2002::/16")
	sinkAWSIMDS6         = netip.MustParseAddr("fd00:ec2::254")
	sinkAzureWireServer  = netip.MustParseAddr("168.63.129.16")
	sinkAlibabaIMDS      = netip.MustParseAddr("100.100.100.200")
)

func isForbiddenSinkEmbeddedV4(v4 netip.Addr) bool {
	return v4.IsLinkLocalUnicast() || v4.IsLinkLocalMulticast() || v4.IsMulticast() || v4.IsUnspecified() || v4 == sinkAzureWireServer || v4 == sinkAlibabaIMDS
}

func checkSinkDialAddress(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	addr, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil {
		return fmt.Errorf("invalid dial IP")
	}
	addr = addr.Unmap()
	if addr.Zone() != "" {
		return fmt.Errorf("log sink blocked for scoped IPv6 address %s", addr.String())
	}
	if sinkNAT64LocalPrefix.Contains(addr) {
		return fmt.Errorf("log sink blocked for local-use NAT64 address %s", addr.String())
	}
	if sinkNAT64Prefix.Contains(addr) {
		b := addr.As16()
		embedded := netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})
		if isForbiddenSinkEmbeddedV4(embedded) {
			return fmt.Errorf("log sink blocked for NAT64 forbidden address %s (%s)", addr.String(), embedded.String())
		}
	}
	if sink6to4Prefix.Contains(addr) {
		b := addr.As16()
		embedded := netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]})
		if isForbiddenSinkEmbeddedV4(embedded) {
			return fmt.Errorf("log sink blocked for 6to4 forbidden address %s (%s)", addr.String(), embedded.String())
		}
	}
	if addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return fmt.Errorf("log sink blocked for forbidden link-local/metadata address %s", addr.String())
	}
	if addr == sinkAWSIMDS6 || addr == sinkAzureWireServer || addr == sinkAlibabaIMDS {
		return fmt.Errorf("log sink blocked for metadata address %s", addr.String())
	}
	return nil
}

func newHardenedSinkClient() *http.Client {
	dialer := &net.Dialer{
		Timeout:   5 * time.Second,
		KeepAlive: 15 * time.Second,
		Control: func(network, address string, c syscall.RawConn) error {
			return checkSinkDialAddress(address)
		},
	}
	return &http.Client{
		Timeout: 6 * time.Second,
		Transport: &http.Transport{
			Proxy:                 nil,
			DialContext:           dialer.DialContext,
			TLSHandshakeTimeout:   5 * time.Second,
			ResponseHeaderTimeout: 5 * time.Second,
			DisableKeepAlives:     true,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// Manager coordinates bounded rotating disk logs and non-blocking remote log shipping.
type Manager struct {
	dbm    *db.Manager
	ring   *Ring
	logDir string
	client *http.Client

	saveMu sync.Mutex
	cfgMu  sync.RWMutex
	cfg    Config

	fileMu      sync.Mutex
	file        *os.File
	curSize     int64
	needNewline bool
	renameFn    func(oldPath, newPath string) error

	shipCh  chan Entry
	sent    atomic.Int64
	failed  atomic.Int64
	dropped atomic.Int64
	errMu   sync.RWMutex
	lastErr string

	stopOnce sync.Once
	stopCh   chan struct{}
}

func NewManager(dbm *db.Manager, ring *Ring, configDir string) *Manager {
	if ring == nil {
		ring = Default()
	}
	logDir := filepath.Join(configDir, "logs")
	m := &Manager{
		dbm:    dbm,
		ring:   ring,
		logDir: logDir,
		client: newHardenedSinkClient(),
		cfg:    DefaultConfig(),
		shipCh: make(chan Entry, shipQueueCap),
		stopCh: make(chan struct{}),
	}
	if dbm != nil {
		m.loadFromDB(context.Background())
	}
	m.pruneOldFiles()
	ring.SetMirror(m.onEntry)
	go m.shipLoop()
	return m
}

func (m *Manager) loadFromDB(ctx context.Context) {
	var raw string
	err := m.dbm.Main.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = ? AND key = ?", loggingNamespace, loggingKey).Scan(&raw)
	if err != nil || raw == "" {
		return
	}
	var loaded Config
	if json.Unmarshal([]byte(raw), &loaded) != nil {
		return
	}
	loaded = ClampConfig(loaded)
	// A config row written before the credentials moved out still carries them in plain text.
	legacy := loaded.SinkTarget != "" || loaded.SinkToken != ""
	if !legacy {
		loaded.SinkTarget = m.loadSecret(ctx, loggingTargetKey, sinkTargetAAD)
		loaded.SinkToken = m.loadSecret(ctx, loggingTokenKey, sinkTokenAAD)
	}
	m.cfgMu.Lock()
	m.cfg = loaded
	m.cfgMu.Unlock()
	if m.ring != nil {
		m.ring.SetMinLevel(loaded.MinLevel)
	}
	if legacy {
		_ = m.persist(ctx, loaded)
	}
}

// loadSecret reads one sealed settings value; a value this install cannot open reads as empty.
func (m *Manager) loadSecret(ctx context.Context, key, aad string) string {
	var raw, sealed string
	if err := m.dbm.Main.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = ? AND key = ?", loggingNamespace, key).Scan(&raw); err != nil {
		return ""
	}
	if json.Unmarshal([]byte(raw), &sealed) != nil {
		return ""
	}
	return m.dbm.MustDecryptSecret(aad, sealed)
}

// persist writes the config row without its credentials and the two credentials sealed.
func (m *Manager) persist(ctx context.Context, cfg Config) error {
	target, token := cfg.SinkTarget, cfg.SinkToken
	cfg.SinkTarget, cfg.SinkToken = "", ""
	raw, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	sealedTarget, _ := json.Marshal(m.dbm.EncryptSecret(sinkTargetAAD, target))
	sealedToken, _ := json.Marshal(m.dbm.EncryptSecret(sinkTokenAAD, token))
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return m.dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		for key, val := range map[string]string{loggingKey: string(raw), loggingTargetKey: string(sealedTarget), loggingTokenKey: string(sealedToken)} {
			if _, e := tx.ExecContext(
				ctx,
				`INSERT INTO settings (namespace, key, value_json, updated_at) VALUES (?, ?, ?, ?)
				 ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
				loggingNamespace, key, val, now,
			); e != nil {
				return e
			}
		}
		return nil
	})
}

func (m *Manager) Close() {
	m.stopOnce.Do(func() {
		close(m.stopCh)
		m.ring.SetMirror(nil)
		m.fileMu.Lock()
		if m.file != nil {
			_ = m.file.Close()
			m.file = nil
		}
		m.fileMu.Unlock()
	})
}

func (m *Manager) GetConfig() Config {
	m.cfgMu.RLock()
	c := m.cfg
	m.cfgMu.RUnlock()
	c.HasSinkToken = c.SinkToken != ""
	c.SinkToken = "" // write-only secret
	c.SinkTarget = maskSinkTarget(c.SinkTarget)
	return c
}

func (m *Manager) SaveConfig(ctx context.Context, in Config) (Config, error) {
	m.saveMu.Lock()
	defer m.saveMu.Unlock()

	in = ClampConfig(in)
	m.cfgMu.RLock()
	prevToken := m.cfg.SinkToken
	prevTarget := m.cfg.SinkTarget
	m.cfgMu.RUnlock()
	target, err := resolveSinkTarget(in.SinkTarget, prevTarget)
	if err != nil {
		return Config{}, err
	}
	in.SinkTarget = target
	if err := ValidateSink(in.SinkType, in.SinkTarget); err != nil {
		return Config{}, err
	}

	if in.ClearSinkToken {
		in.SinkToken = ""
		in.ClearSinkToken = false
	} else if in.SinkToken == "" {
		// Preserve token only if target host didn't change
		if in.SinkTarget == prevTarget {
			in.SinkToken = prevToken
		}
	}
	if m.dbm != nil {
		if err := m.persist(ctx, in); err != nil {
			return Config{}, err
		}
	}
	m.cfgMu.Lock()
	m.cfg = in
	m.cfgMu.Unlock()
	if m.ring != nil {
		m.ring.SetMinLevel(in.MinLevel)
	}
	m.setLastError("")
	m.pruneOldFiles()
	return m.GetConfig(), nil
}

func (m *Manager) Status() Status {
	bytesUsed, filesCount := m.diskUsage()
	m.errMu.RLock()
	le := m.lastErr
	m.errMu.RUnlock()
	return Status{
		Config:        m.GetConfig(),
		LogDir:        m.logDir,
		DiskBytes:     bytesUsed,
		DiskFiles:     filesCount,
		RingCount:     m.ring.Count(),
		RingCapacity:  m.ring.Capacity(),
		ShipperSent:   m.sent.Load(),
		ShipperFailed: m.failed.Load(),
		ShipperDrop:   m.dropped.Load(),
		LastShipError: le,
	}
}

func (m *Manager) setLastError(msg string) {
	m.errMu.Lock()
	m.lastErr = msg
	m.errMu.Unlock()
}

func (m *Manager) onEntry(e Entry) {
	m.cfgMu.RLock()
	cfg := m.cfg
	m.cfgMu.RUnlock()

	if levelRank(e.Level) < levelRank(cfg.MinLevel) {
		return
	}
	if cfg.FileEnabled && m.logDir != "" {
		m.writeFileLine(e, cfg)
	}
	if cfg.SinkType != "none" && cfg.SinkTarget != "" {
		select {
		case m.shipCh <- e:
		default:
			m.dropped.Add(1)
		}
	}
}

func (m *Manager) logFilePath() string {
	return filepath.Join(m.logDir, "vibarr.log")
}

func (m *Manager) writeFileLine(e Entry, cfg Config) {
	line, err := json.Marshal(e)
	if err != nil {
		return
	}
	line = append(line, '\n')

	m.fileMu.Lock()
	defer m.fileMu.Unlock()

	if m.file == nil {
		if err := os.MkdirAll(m.logDir, 0o700); err != nil {
			return
		}
		f, err := os.OpenFile(m.logFilePath(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return
		}
		// A log folder and file from an earlier version were group-readable.
		_ = os.Chmod(m.logDir, 0o700)
		_ = f.Chmod(0o600)
		m.file = f
		if fi, err := f.Stat(); err == nil {
			m.curSize = fi.Size()
		}
	}

	maxBytes := int64(cfg.MaxFileMB) * 1024 * 1024
	if m.curSize+int64(len(line)) > maxBytes {
		m.rotateLocked(cfg)
	}
	if m.file != nil {
		payload := line
		if m.needNewline && m.curSize > 0 {
			payload = append([]byte{'\n'}, line...)
		}
		if n, err := m.file.Write(payload); err == nil {
			m.curSize += int64(n)
			m.needNewline = false
		} else {
			// Close the handle after a failed/partial write so the next entry reopens cleanly on a new line.
			m.needNewline = true
			_ = m.file.Close()
			m.file = nil
		}
	}
}

func (m *Manager) rotateLocked(cfg Config) {
	if m.file != nil {
		_ = m.file.Close()
		m.file = nil
	}
	rename := m.renameFn
	if rename == nil {
		rename = os.Rename
	}
	base := m.logFilePath()
	maxBytes := int64(cfg.MaxFileMB) * 1024 * 1024
	if maxBytes <= 0 {
		maxBytes = 1024 * 1024
	}
	const hardCapMultiplier = 4
	flags := os.O_CREATE | os.O_TRUNC | os.O_WRONLY
	if cfg.MaxBackups == 0 {
		if err := os.Remove(base); err != nil && !errors.Is(err, fs.ErrNotExist) {
			if fi, serr := os.Stat(base); serr == nil && fi.Size() < maxBytes*hardCapMultiplier {
				flags = os.O_CREATE | os.O_APPEND | os.O_WRONLY
			}
		}
	} else {
		// Stage the live log before touching existing backups so a failed rename (e.g. an open
		// handle on Windows) never deletes an older backup without replacing it.
		stage := base + ".rotating"
		_ = os.Remove(stage)
		stageErr := rename(base, stage)
		if stageErr != nil && !errors.Is(stageErr, fs.ErrNotExist) {
			if fi, serr := os.Stat(base); serr == nil && fi.Size() < maxBytes*hardCapMultiplier {
				flags = os.O_CREATE | os.O_APPEND | os.O_WRONLY
			}
		} else if stageErr == nil {
			_ = os.Remove(fmt.Sprintf("%s.%d", base, cfg.MaxBackups))
			for i := cfg.MaxBackups - 1; i >= 1; i-- {
				src := fmt.Sprintf("%s.%d", base, i)
				dst := fmt.Sprintf("%s.%d", base, i+1)
				_ = rename(src, dst)
			}
			if err := rename(stage, base+".1"); err != nil {
				// Destination .1 could not be replaced: put the staged live log back intact unless past hard cap.
				_ = rename(stage, base)
				if fi, serr := os.Stat(base); serr == nil && fi.Size() < maxBytes*hardCapMultiplier {
					flags = os.O_CREATE | os.O_APPEND | os.O_WRONLY
				}
			}
		}
	}
	f, err := os.OpenFile(base, flags, 0o600)
	if err == nil {
		m.file = f
		m.curSize = 0
	}
	go m.pruneOldFiles()
}

func (m *Manager) pruneOldFiles() {
	if m.logDir == "" {
		return
	}
	m.cfgMu.RLock()
	cfg := m.cfg
	m.cfgMu.RUnlock()

	entries, err := os.ReadDir(m.logDir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-time.Duration(cfg.RetentionDays) * 24 * time.Hour)
	for _, ent := range entries {
		name := ent.Name()
		if !strings.HasPrefix(name, "vibarr.log.") {
			continue
		}
		suf := strings.TrimPrefix(name, "vibarr.log.")
		if suf == "rotating" {
			continue
		}
		idx, err := strconv.Atoi(suf)
		if err != nil || idx > cfg.MaxBackups {
			_ = os.Remove(filepath.Join(m.logDir, name))
			continue
		}
		if fi, err := ent.Info(); err == nil && fi.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(m.logDir, name))
		}
	}
}

func (m *Manager) diskUsage() (int64, int) {
	if m.logDir == "" {
		return 0, 0
	}
	entries, err := os.ReadDir(m.logDir)
	if err != nil {
		return 0, 0
	}
	var total int64
	var count int
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasPrefix(ent.Name(), "vibarr.log") {
			continue
		}
		if fi, err := ent.Info(); err == nil {
			total += fi.Size()
			count++
		}
	}
	return total, count
}

// ClearLogs clears the in-memory ring, truncates the active log file under lock, and deletes rotated backups.
func (m *Manager) ClearLogs() {
	m.ring.Clear()
	m.fileMu.Lock()
	defer m.fileMu.Unlock()
	if m.file != nil {
		_ = m.file.Truncate(0)
		_, _ = m.file.Seek(0, 0)
		m.curSize = 0
	} else if m.logDir != "" {
		_ = os.Remove(m.logFilePath())
	}
	if m.logDir != "" {
		if entries, err := os.ReadDir(m.logDir); err == nil {
			for _, ent := range entries {
				if strings.HasPrefix(ent.Name(), "vibarr.log.") {
					_ = os.Remove(filepath.Join(m.logDir, ent.Name()))
				}
			}
		}
	}
}

func (m *Manager) shipLoop() {
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()
	batch := make([]Entry, 0, 32)
	// Exponential backoff while the sink is down: an unreachable log server costs at most one 5s attempt per
	// backoff window instead of one per second, and entries during the window are dropped (counted), never queued
	// without bound. Backoff resets on success or when the sink target/type changes.
	var (
		consecutiveFails int
		retryAt          time.Time
		backoffKey       string
	)
	flush := func() {
		if len(batch) == 0 {
			return
		}
		m.cfgMu.RLock()
		cfg := m.cfg
		m.cfgMu.RUnlock()
		if cfg.SinkType == "none" || cfg.SinkTarget == "" {
			batch = batch[:0]
			return
		}
		key := cfg.SinkType + "|" + cfg.SinkTarget
		if key != backoffKey {
			backoffKey, consecutiveFails, retryAt = key, 0, time.Time{}
		}
		if !retryAt.IsZero() && time.Now().Before(retryAt) {
			m.dropped.Add(int64(len(batch)))
			batch = batch[:0]
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := m.sendBatch(ctx, cfg.SinkType, cfg.SinkTarget, cfg.SinkToken, batch)
		cancel()
		if err != nil {
			m.failed.Add(int64(len(batch)))
			m.setLastError(sinkErrorText(err))
			consecutiveFails++
			retryAt = time.Now().Add(shipBackoff(consecutiveFails))
		} else {
			m.sent.Add(int64(len(batch)))
			m.setLastError("")
			consecutiveFails, retryAt = 0, time.Time{}
		}
		batch = batch[:0]
	}

	for {
		select {
		case <-m.stopCh:
			flush()
			return
		case e := <-m.shipCh:
			batch = append(batch, e)
			if len(batch) >= 32 {
				flush()
			}
		case <-ticker.C:
			flush()
		}
	}
}

// sinkErrorText describes a failed delivery without the sink address, which can carry a credential.
func sinkErrorText(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		err = ue.Err
	}
	return ScrubString(err.Error())
}

// shipBackoff returns the pause after n consecutive sink failures: 2s, 4s, 8s ... capped at 60s.
func shipBackoff(n int) time.Duration {
	if n <= 0 {
		return 0
	}
	if n > 6 {
		return 60 * time.Second
	}
	d := time.Duration(1<<uint(n)) * time.Second
	if d > 60*time.Second {
		d = 60 * time.Second
	}
	return d
}

// TestSink sends one synthetic test log line to the configured (or draft) remote log server.
func (m *Manager) TestSink(ctx context.Context, sinkType, target, token string) SinkTestResult {
	st := ClampConfig(Config{SinkType: sinkType, SinkTarget: target, SinkToken: token})
	if st.SinkType == "none" || st.SinkTarget == "" {
		return SinkTestResult{OK: false, Detail: "Choose a remote log server type and enter its target address first."}
	}
	m.cfgMu.RLock()
	savedTarget := m.cfg.SinkTarget
	m.cfgMu.RUnlock()
	resolved, err := resolveSinkTarget(st.SinkTarget, savedTarget)
	if err != nil {
		return SinkTestResult{OK: false, Detail: err.Error()}
	}
	st.SinkTarget = resolved
	if err := ValidateSink(st.SinkType, st.SinkTarget); err != nil {
		return SinkTestResult{OK: false, Detail: err.Error()}
	}
	if st.SinkToken == "" {
		m.cfgMu.RLock()
		if m.cfg.SinkTarget == st.SinkTarget {
			st.SinkToken = m.cfg.SinkToken
		}
		m.cfgMu.RUnlock()
	}
	sample := []Entry{{
		Seq:    0,
		TS:     time.Now().UTC().Format(time.RFC3339Nano),
		Level:  "info",
		Source: "vibarr",
		Msg:    "Vibarr remote log sink test — connection verified",
	}}
	start := time.Now()
	code, err := m.sendBatch(ctx, st.SinkType, st.SinkTarget, st.SinkToken, sample)
	ms := time.Since(start).Milliseconds()
	if err != nil {
		return SinkTestResult{OK: false, Status: code, LatencyMS: ms, Detail: sinkErrorText(err)}
	}
	if code > 0 {
		return SinkTestResult{OK: true, Status: code, LatencyMS: ms, Detail: fmt.Sprintf("Log server accepted test entry (HTTP %d · %d ms)", code, ms)}
	}
	return SinkTestResult{OK: true, LatencyMS: ms, Detail: fmt.Sprintf("Syslog test packet transmitted (%d ms)", ms)}
}

func (m *Manager) sendBatch(ctx context.Context, sinkType, target, token string, batch []Entry) (int, error) {
	switch sinkType {
	case "syslog_udp", "syslog_tcp":
		netProto := "udp"
		if sinkType == "syslog_tcp" {
			netProto = "tcp"
		}
		d := net.Dialer{
			Timeout: 4 * time.Second,
			Control: func(network, address string, c syscall.RawConn) error {
				return checkSinkDialAddress(address)
			},
		}
		conn, err := d.DialContext(ctx, netProto, target)
		if err != nil {
			return 0, fmt.Errorf("syslog dial failed: %w", err)
		}
		defer conn.Close()
		_ = conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
		for _, e := range batch {
			pri := 14 // user.info
			switch e.Level {
			case "error":
				pri = 11
			case "warn":
				pri = 12
			case "debug":
				pri = 15
			}
			// Strip CR/LF/NUL so a log message can never forge extra TCP/UDP syslog records.
			cleanMsg := strings.NewReplacer("\r", " ", "\n", " ", "\x00", "").Replace(ScrubString(e.Msg))
			line := fmt.Sprintf("<%d>1 %s vibarr vibarr - - - %s", pri, e.TS, cleanMsg)
			if netProto == "udp" && len(line) > 950 {
				line = truncateUTF8(line, 947) + "..."
			}
			if netProto == "tcp" {
				line += "\n"
			}
			if _, err := conn.Write([]byte(line)); err != nil {
				return 0, fmt.Errorf("syslog write failed: %w", err)
			}
		}
		return 0, nil

	case "loki":
		values := make([][]string, 0, len(batch))
		for _, e := range batch {
			t, err := time.Parse(time.RFC3339Nano, e.TS)
			if err != nil {
				t = time.Now().UTC()
			}
			rawLine, _ := json.Marshal(e)
			values = append(values, []string{strconv.FormatInt(t.UnixNano(), 10), string(rawLine)})
		}
		body, _ := json.Marshal(map[string]any{
			"streams": []map[string]any{
				{
					"stream": map[string]string{"app": "vibarr", "service_name": "vibarr"},
					"values": values,
				},
			},
		})
		return m.postSinkHTTP(ctx, target, token, body)

	case "seq":
		// Seq Compact Log Event Format (CLEF, newline-delimited JSON with X-Seq-ApiKey auth header).
		var buf bytes.Buffer
		for _, e := range batch {
			ev := map[string]any{
				"@t":  e.TS,
				"@m":  ScrubString(e.Msg),
				"@l":  seqLevel(e.Level),
				"app": "vibarr",
			}
			for k, v := range e.Attrs {
				ev[k] = ScrubAttr(k, v)
			}
			line, _ := json.Marshal(ev)
			buf.Write(line)
			buf.WriteByte('\n')
		}
		return m.postSinkHTTPWithHeaders(ctx, target, "application/vnd.serilog.clef", map[string]string{"X-Seq-ApiKey": token}, buf.Bytes())

	case "http_json":
		body, _ := json.Marshal(map[string]any{
			"app":     "vibarr",
			"entries": batch,
		})
		return m.postSinkHTTP(ctx, target, token, body)
	default:
		return 0, nil
	}
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	for maxBytes > 0 && !utf8.RuneStart(s[maxBytes]) {
		maxBytes--
	}
	return s[:maxBytes]
}

func seqLevel(lvl string) string {
	switch strings.ToLower(lvl) {
	case "error":
		return "Error"
	case "warn":
		return "Warning"
	case "debug":
		return "Debug"
	default:
		return "Information"
	}
}

func (m *Manager) postSinkHTTP(ctx context.Context, target, token string, body []byte) (int, error) {
	hdrs := map[string]string{}
	if token != "" {
		hdrs["Authorization"] = "Bearer " + token
	}
	return m.postSinkHTTPWithHeaders(ctx, target, "application/json", hdrs, body)
}

func (m *Manager) postSinkHTTPWithHeaders(ctx context.Context, target, contentType string, headers map[string]string, body []byte) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return 0, errors.New("invalid sink request")
	}
	req.Header.Set("Content-Type", contentType)
	for k, v := range headers {
		if v != "" {
			req.Header.Set(k, v)
		}
	}
	resp, err := m.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) && ue.Err != nil {
			return 0, ue.Err
		}
		return 0, err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return resp.StatusCode, fmt.Errorf("log sink refused redirect (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("log sink returned HTTP %d", resp.StatusCode)
	}
	return resp.StatusCode, nil
}
