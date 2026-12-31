package updatecheck

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/netguard"
)

const (
	PrimaryManifestURL      = "https://vibarr.com/version.json"
	FallbackManifestURL     = "https://github.com/Vibarr-com/Vibarr.com/releases/latest/download/version.json"
	DefaultReleaseURL       = "https://vibarr.com/download/"
	DefaultReleaseNotesURL  = "https://github.com/Vibarr-com/Vibarr.com/releases/latest"
	ZeroTelemetryUserAgent  = "Vibarr"
	RequestTimeout          = 8 * time.Second
	MaxManifestBytes        = 16 << 10 // 16 KiB
	InitialCheckDelay       = 45 * time.Second
	PeriodicCheckInterval   = 12 * time.Hour
	PeriodicCheckMaxJitter  = 20 * time.Minute
	MinManualCheckInterval  = 30 * time.Second
	CheckForUpdatesSettings = "check_for_updates"
)

var (
	ErrManifestTooLarge = errors.New("version manifest exceeds 16 KiB limit")
	ErrInvalidManifest  = errors.New("invalid version manifest")
	ErrRateLimited      = errors.New("update check was run moments ago; wait before checking again")
)

// RateLimitError indicates a manual update check was requested inside the 30-second cooldown.
type RateLimitError struct {
	RetryAfter time.Duration
}

func (e *RateLimitError) Error() string {
	sec := int(e.RetryAfter.Round(time.Second) / time.Second)
	if sec < 1 {
		sec = 1
	}
	return fmt.Sprintf("update check rate-limited; try again in %d seconds", sec)
}

func (e *RateLimitError) Unwrap() error { return ErrRateLimited }

// Manifest matches the public version.json document served by vibarr.com and GitHub Releases.
type Manifest struct {
	LatestVersion         string `json:"latest_version"`
	MinRecommendedVersion string `json:"min_recommended_version"`
	SecurityUpdate        bool   `json:"security_update"`
	PublishedAt           string `json:"published_at"`
	ReleaseURL            string `json:"release_url"`
	ReleaseNotesURL       string `json:"release_notes_url"`
	Summary               string `json:"summary"`
}

// Status is the cached update check snapshot exposed to the owner UI.
type Status struct {
	CurrentVersion        string `json:"current_version"`
	LatestVersion         string `json:"latest_version"`
	MinRecommendedVersion string `json:"min_recommended_version,omitempty"`
	UpdateAvailable       bool   `json:"update_available"`
	SecurityUrgent        bool   `json:"security_urgent"`
	InstallMethod         string `json:"install_method"`
	UpgradeCommand        string `json:"upgrade_command"`
	UpgradeInstructions   string `json:"upgrade_instructions"`
	ReleaseURL            string `json:"release_url"`
	ReleaseNotesURL       string `json:"release_notes_url"`
	PublishedAt           string `json:"published_at,omitempty"`
	Summary               string `json:"summary"`
	CheckedAt             string `json:"checked_at"`
	Enabled               bool   `json:"enabled"`
	Source                string `json:"source,omitempty"`
	LastError             string `json:"last_error,omitempty"`
}

// Semver holds a parsed Semantic Version 2.0.0 identifier.
type Semver struct {
	Major      int
	Minor      int
	Patch      int
	Prerelease []string
}

func (v Semver) String() string {
	base := fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch)
	if len(v.Prerelease) > 0 {
		return base + "-" + strings.Join(v.Prerelease, ".")
	}
	return base
}

// ParseSemver strictly parses a SemVer 2.0.0 string (allowing one optional leading 'v' or 'V').
func ParseSemver(raw string) (Semver, error) {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "v") || strings.HasPrefix(s, "V") {
		s = s[1:]
	}
	if s == "" || len(s) > 64 {
		return Semver{}, fmt.Errorf("%w: empty or overly long version", ErrInvalidManifest)
	}
	if plus := strings.IndexByte(s, '+'); plus >= 0 {
		build := s[plus+1:]
		if build == "" || !validDotIdentifiers(build, false) {
			return Semver{}, fmt.Errorf("%w: invalid build metadata", ErrInvalidManifest)
		}
		s = s[:plus]
	}
	var prerelease []string
	if dash := strings.IndexByte(s, '-'); dash >= 0 {
		pre := s[dash+1:]
		if pre == "" || !validDotIdentifiers(pre, true) {
			return Semver{}, fmt.Errorf("%w: invalid prerelease identifier", ErrInvalidManifest)
		}
		prerelease = strings.Split(pre, ".")
		s = s[:dash]
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return Semver{}, fmt.Errorf("%w: expected MAJOR.MINOR.PATCH", ErrInvalidManifest)
	}
	nums := [3]int{}
	for i, part := range parts {
		n, err := parseStrictNonNegInt(part)
		if err != nil {
			return Semver{}, fmt.Errorf("%w: %v", ErrInvalidManifest, err)
		}
		nums[i] = n
	}
	return Semver{
		Major:      nums[0],
		Minor:      nums[1],
		Patch:      nums[2],
		Prerelease: prerelease,
	}, nil
}

func parseStrictNonNegInt(s string) (int, error) {
	if s == "" || len(s) > 9 {
		return 0, errors.New("invalid numeric version segment")
	}
	if len(s) > 1 && s[0] == '0' {
		return 0, errors.New("leading zero in numeric version segment")
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, errors.New("non-digit in numeric version segment")
		}
	}
	return strconv.Atoi(s)
}

func validDotIdentifiers(s string, forbidNumericLeadingZero bool) bool {
	parts := strings.Split(s, ".")
	for _, p := range parts {
		if p == "" {
			return false
		}
		allDigits := true
		for i := 0; i < len(p); i++ {
			c := p[i]
			switch {
			case c >= '0' && c <= '9':
			case (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '-':
				allDigits = false
			default:
				return false
			}
		}
		if forbidNumericLeadingZero && allDigits && len(p) > 1 && p[0] == '0' {
			return false
		}
	}
	return true
}

// CompareSemver compares two semantic versions according to SemVer 2.0.0:
// returns -1 if current < latest, 0 if current == latest (or either is unparseable), and +1 if current > latest.
func CompareSemver(current, latest string) int {
	a, errA := ParseSemver(current)
	b, errB := ParseSemver(latest)
	if errA != nil || errB != nil {
		return 0
	}
	if a.Major != b.Major {
		if a.Major < b.Major {
			return -1
		}
		return 1
	}
	if a.Minor != b.Minor {
		if a.Minor < b.Minor {
			return -1
		}
		return 1
	}
	if a.Patch != b.Patch {
		if a.Patch < b.Patch {
			return -1
		}
		return 1
	}
	if len(a.Prerelease) == 0 && len(b.Prerelease) == 0 {
		return 0
	}
	if len(a.Prerelease) == 0 {
		return 1 // normal release > prerelease
	}
	if len(b.Prerelease) == 0 {
		return -1
	}
	n := len(a.Prerelease)
	if len(b.Prerelease) < n {
		n = len(b.Prerelease)
	}
	for i := 0; i < n; i++ {
		pa, pb := a.Prerelease[i], b.Prerelease[i]
		if pa == pb {
			continue
		}
		na, errNA := parseStrictNonNegInt(pa)
		nb, errNB := parseStrictNonNegInt(pb)
		switch {
		case errNA == nil && errNB == nil:
			if na < nb {
				return -1
			}
			return 1
		case errNA == nil && errNB != nil:
			return -1 // numeric identifiers have lower precedence than alphanumeric
		case errNA != nil && errNB == nil:
			return 1
		default:
			if pa < pb {
				return -1
			}
			return 1
		}
	}
	if len(a.Prerelease) < len(b.Prerelease) {
		return -1
	}
	if len(a.Prerelease) > len(b.Prerelease) {
		return 1
	}
	return 0
}

type installEnv struct {
	goos       string
	goarch     string
	configDir  string
	fileExists func(path string) bool
}

// DetectInstallMethod inspects the runtime OS and container/service markers to identify how Vibarr runs.
func DetectInstallMethod() string {
	return detectInstallMethod(installEnv{
		goos:      runtime.GOOS,
		goarch:    runtime.GOARCH,
		configDir: strings.TrimSpace(os.Getenv("VIBARR_CONFIG_DIR")),
		fileExists: func(path string) bool {
			_, err := os.Stat(path)
			return err == nil
		},
	})
}

func detectInstallMethod(env installEnv) string {
	exists := env.fileExists
	if exists == nil {
		exists = func(string) bool { return false }
	}
	cfgDir := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(env.configDir), "\\", "/"), "/")
	if cfgDir == "/config" || exists("/.dockerenv") || exists("/run/.containerenv") {
		return "docker"
	}
	switch env.goos {
	case "darwin":
		return "macos"
	case "windows":
		return "windows"
	case "linux":
		hasSystemd := exists("/etc/systemd/system/vibarr.service") ||
			exists("/lib/systemd/system/vibarr.service") ||
			exists("/usr/lib/systemd/system/vibarr.service")
		if exists("/var/lib/dpkg/info/vibarr.list") {
			return "deb"
		}
		if exists("/etc/sysconfig/vibarr") || exists("/var/lib/vibarr/.rpm-install") {
			return "rpm"
		}
		if hasSystemd {
			return "systemd"
		}
		return "binary"
	default:
		return "binary"
	}
}

// UpgradeGuideFor returns a copy-ready command and plain-language instructions tailored to installMethod.
// The command is empty when only the download page can help, for example before the first check.
func UpgradeGuideFor(installMethod, goarch, latestVersion string) (command, instructions string) {
	ver := "latest"
	if parsed, err := ParseSemver(latestVersion); err == nil {
		ver = parsed.String()
	}
	switch installMethod {
	case "docker":
		return "docker compose pull vibarr && docker compose up -d vibarr",
			"Pull the latest ghcr.io/vibarr-com/vibarr.com:latest image and recreate your container. Your /config and /data volumes stay intact."
	case "macos":
		archSlug := "macos-intel"
		if goarch == "arm64" {
			archSlug = "macos-apple-silicon"
		}
		if ver != "latest" {
			file := fmt.Sprintf("vibarr-%s-%s.tar.gz", ver, archSlug)
			folder := fmt.Sprintf("vibarr-%s-%s", ver, archSlug)
			base := "https://github.com/Vibarr-com/Vibarr.com/releases/download/v" + ver
			cmd := fmt.Sprintf("curl -fsSLO %s/%s && curl -fsSLO %s/SHA256SUMS.txt && grep -F ' %s' SHA256SUMS.txt > %s.sha256 && shasum -a 256 -c %s.sha256 && tar -xzf %s && { xattr -d com.apple.quarantine ./%s/vibarr 2>/dev/null || :; }",
				base, file, base, file, file, file, file, folder)
			return cmd, "Download the macOS release archive, verify its SHA256 checksum, unpack it, clear the quarantine attribute if prompted, replace your existing vibarr binary, and restart Vibarr."
		}
		return "",
			"Download the latest macOS archive from vibarr.com/download/, replace your vibarr binary, and restart."
	case "windows":
		archSlug := "windows-x64"
		if goarch == "arm64" {
			archSlug = "windows-arm64"
		}
		if ver != "latest" {
			file := fmt.Sprintf("vibarr-%s-%s.zip", ver, archSlug)
			base := "https://github.com/Vibarr-com/Vibarr.com/releases/download/v" + ver
			cmd := fmt.Sprintf("Invoke-WebRequest -Uri \"%s/%s\" -OutFile \"%s\"; Invoke-WebRequest -Uri \"%s/SHA256SUMS.txt\" -OutFile \"SHA256SUMS.txt\"; $expected = (Select-String -Path \"SHA256SUMS.txt\" -SimpleMatch \" %s\").Line.Split()[0]; if ((Get-FileHash \"%s\" -Algorithm SHA256).Hash -ne $expected) { throw \"SHA256 mismatch\" }; Expand-Archive -Force \"%s\" -DestinationPath \".\\vibarr-update\"",
				base, file, file, base, file, file, file)
			return cmd, "Download the Windows release archive in PowerShell, verify its SHA256 checksum, extract it, stop Vibarr, copy the new vibarr.exe into place, and start Vibarr again."
		}
		return "",
			"Download the latest Windows archive from vibarr.com/download/, replace vibarr.exe, and restart."
	case "deb":
		if ver != "latest" {
			return packageUpgradeCommand(ver, linuxArchSlug(goarch)+".deb", "sudo dpkg -i"),
				"Download the .deb package from the release page, check it against the published checksums, and install it. The package restarts Vibarr by itself."
		}
		return "",
			"Download the latest .deb package from vibarr.com/download/ and install it with dpkg -i. The package restarts Vibarr by itself."
	case "rpm":
		if ver != "latest" {
			return packageUpgradeCommand(ver, linuxArchSlug(goarch)+".rpm", "sudo rpm -U"),
				"Download the .rpm package from the release page, check it against the published checksums, and install it. The package restarts Vibarr by itself."
		}
		return "",
			"Download the latest .rpm package from vibarr.com/download/ and install it with rpm -U. The package restarts Vibarr by itself."
	case "systemd":
		archSlug := linuxArchSlug(goarch)
		if ver != "latest" {
			folder := "vibarr-" + ver + "-" + archSlug
			cmd := fmt.Sprintf("%s && tar -xzf %s.tar.gz && sudo systemctl stop vibarr && sudo install -m 0755 %s/vibarr /usr/bin/vibarr && sudo systemctl start vibarr",
				checkedDownloadCommand(ver, folder+".tar.gz"), folder, folder)
			return cmd, "Download the verified Linux release archive, stop vibarr.service, install the updated binary, and start vibarr.service."
		}
		return "sudo systemctl stop vibarr && sudo install -m 0755 ./vibarr /usr/bin/vibarr && sudo systemctl start vibarr",
			"Download the latest Linux release archive, stop vibarr.service, replace /usr/bin/vibarr, and start vibarr.service."
	default:
		archSlug := linuxArchSlug(goarch)
		if ver != "latest" {
			file := "vibarr-" + ver + "-" + archSlug + ".tar.gz"
			cmd := checkedDownloadCommand(ver, file) + " && tar -xzf " + file
			return cmd, "Download and unpack the release archive, replace your existing vibarr binary, and restart Vibarr."
		}
		return "curl -fsSL https://vibarr.com/version.json",
			"Download the latest release archive for your platform from vibarr.com/download/, replace your vibarr binary, and restart."
	}
}

// packageUpgradeCommand downloads one release package, checks it and only then installs it.
// There is no apt or dnf repository, so the package managers cannot find a new version themselves.
func packageUpgradeCommand(ver, suffix, install string) string {
	file := "vibarr-" + ver + "-" + suffix
	return checkedDownloadCommand(ver, file) + " && " + install + " ./" + file
}

// checkedDownloadCommand fetches one Linux release file and fails unless it matches the published checksum.
func checkedDownloadCommand(ver, file string) string {
	base := "https://github.com/Vibarr-com/Vibarr.com/releases/download/v" + ver
	return fmt.Sprintf("curl -fsSLO %s/%s && curl -fsSLO %s/SHA256SUMS.txt && grep -F ' %s' SHA256SUMS.txt > %s.sha256 && sha256sum -c %s.sha256",
		base, file, base, file, file, file)
}

func linuxArchSlug(goarch string) string {
	switch goarch {
	case "arm64":
		return "linux-arm64"
	case "arm":
		return "linux-armv7"
	default:
		return "linux-x64"
	}
}

// EnabledFromDB reads general.check_for_updates from SQLite, defaulting to true when unset
// and to false when the stored choice cannot be read.
func EnabledFromDB(dbm *db.Manager) func(context.Context) bool {
	return func(ctx context.Context) bool {
		if dbm == nil || dbm.Main == nil {
			return true
		}
		var raw string
		err := dbm.ReadMain().QueryRowContext(ctx,
			"SELECT value_json FROM settings WHERE namespace = 'general' AND key = ?",
			CheckForUpdatesSettings,
		).Scan(&raw)
		if err != nil {
			// Only a missing row means the default; an unreadable choice must not cause an outside request.
			return errors.Is(err, sql.ErrNoRows)
		}
		var enabled bool
		if err := json.Unmarshal([]byte(raw), &enabled); err != nil {
			return false
		}
		return enabled
	}
}

// Options configures a zero-telemetry Checker.
type Options struct {
	CurrentVersion        string
	PrimaryURL            string
	FallbackURL           string
	InstallMethod         string
	Arch                  string
	HTTPClient            *http.Client
	EnabledFunc           func(ctx context.Context) bool
	InitialDelay          time.Duration
	CheckInterval         time.Duration
	MaxJitter             time.Duration
	MinManualInterval     time.Duration
	Now                   func() time.Time
	AllowLoopbackForTests bool
}

// Checker polls version.json with zero telemetry and caches the latest release status in memory.
type Checker struct {
	currentVersion string
	primaryURL     string
	fallbackURL    string
	installMethod  string
	arch           string
	client         *http.Client
	enabledFn      func(ctx context.Context) bool
	initialDelay   time.Duration
	checkInterval  time.Duration
	maxJitter      time.Duration
	minManual      time.Duration
	nowFn          func() time.Time
	allowLoopback  bool

	fetchMu      sync.Mutex
	mu           sync.RWMutex
	lastManualAt time.Time
	cached       Status
}

// NewChecker constructs a centralized zero-telemetry version checker.
func NewChecker(opts Options) *Checker {
	cur := strings.TrimSpace(opts.CurrentVersion)
	if parsed, err := ParseSemver(cur); err == nil {
		cur = parsed.String()
	}
	primary := strings.TrimSpace(opts.PrimaryURL)
	if primary == "" {
		primary = PrimaryManifestURL
	}
	fallback := strings.TrimSpace(opts.FallbackURL)
	if fallback == "" {
		fallback = FallbackManifestURL
	}
	method := strings.TrimSpace(opts.InstallMethod)
	if method == "" {
		method = DetectInstallMethod()
	}
	arch := strings.TrimSpace(opts.Arch)
	if arch == "" {
		arch = runtime.GOARCH
	}
	client := opts.HTTPClient
	if client == nil {
		client = netguard.NewPublicHTTPClient(RequestTimeout, 3)
	}
	// Guarantee zero cookie telemetry even if a custom client was supplied.
	if client.Jar != nil {
		cloned := *client
		cloned.Jar = nil
		client = &cloned
	}
	enabledFn := opts.EnabledFunc
	if enabledFn == nil {
		enabledFn = func(context.Context) bool { return true }
	}
	initDelay := opts.InitialDelay
	if initDelay <= 0 {
		initDelay = InitialCheckDelay
	}
	interval := opts.CheckInterval
	if interval <= 0 {
		interval = PeriodicCheckInterval
	}
	jitter := opts.MaxJitter
	if jitter < 0 {
		jitter = 0
	} else if opts.MaxJitter == 0 && opts.CheckInterval == 0 {
		jitter = PeriodicCheckMaxJitter
	}
	minManual := opts.MinManualInterval
	if minManual <= 0 {
		minManual = MinManualCheckInterval
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	cmd, instr := UpgradeGuideFor(method, arch, "")
	return &Checker{
		currentVersion: cur,
		primaryURL:     primary,
		fallbackURL:    fallback,
		installMethod:  method,
		arch:           arch,
		client:         client,
		enabledFn:      enabledFn,
		initialDelay:   initDelay,
		checkInterval:  interval,
		maxJitter:      jitter,
		minManual:      minManual,
		nowFn:          nowFn,
		allowLoopback:  opts.AllowLoopbackForTests,
		cached: Status{
			CurrentVersion:      cur,
			InstallMethod:       method,
			UpgradeCommand:      cmd,
			UpgradeInstructions: instr,
			ReleaseURL:          DefaultReleaseURL,
			ReleaseNotesURL:     DefaultReleaseNotesURL,
			Enabled:             true,
		},
	}
}

// Enabled reports whether automatic background update checks are enabled.
func (c *Checker) Enabled(ctx context.Context) bool {
	if c == nil || c.enabledFn == nil {
		return true
	}
	return c.enabledFn(ctx)
}

// Status returns the latest cached update status without performing network I/O.
func (c *Checker) Status(ctx context.Context) Status {
	c.mu.RLock()
	st := c.cached
	c.mu.RUnlock()
	st.Enabled = c.Enabled(ctx)
	return st
}

// Start runs the periodic background update loop (45s initial delay, then every 12h + jitter)
// and checks only while general.check_for_updates is true.
func (c *Checker) Start(ctx context.Context) {
	initialWait := c.initialDelay + randomJitter(minDuration(c.maxJitter, 10*time.Second))
	timer := time.NewTimer(initialWait)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			if c.Enabled(ctx) {
				_, _ = c.runCheck(ctx, false)
			}
			timer.Reset(c.checkInterval + randomJitter(c.maxJitter))
		}
	}
}

// CheckNow runs an immediate version check, rate-limited to once per 30 seconds.
func (c *Checker) CheckNow(ctx context.Context) (Status, error) {
	return c.runCheck(ctx, true)
}

func (c *Checker) runCheck(ctx context.Context, enforceManualRateLimit bool) (Status, error) {
	c.fetchMu.Lock()
	defer c.fetchMu.Unlock()

	now := c.nowFn().UTC()
	if enforceManualRateLimit && !c.lastManualAt.IsZero() {
		elapsed := now.Sub(c.lastManualAt)
		if elapsed < c.minManual {
			st := c.Status(ctx)
			return st, &RateLimitError{RetryAfter: c.minManual - elapsed}
		}
	}
	if enforceManualRateLimit {
		c.lastManualAt = now
	}

	reqCtx, cancel := context.WithTimeout(ctx, RequestTimeout*2+time.Second)
	defer cancel()

	manifest, source, err := c.fetchWithFallback(reqCtx)
	checkedAt := c.nowFn().UTC().Format(time.RFC3339)

	c.mu.Lock()
	defer c.mu.Unlock()

	if err != nil {
		c.cached.CheckedAt = checkedAt
		c.cached.LastError = sanitizeUpdateError(err)
		st := c.cached
		st.Enabled = c.Enabled(ctx)
		return st, err
	}

	updateAvail := CompareSemver(c.currentVersion, manifest.LatestVersion) < 0
	guideVersion := manifest.LatestVersion
	// A stable install is never pointed at a pre-release build.
	if !isPrerelease(c.currentVersion) && isPrerelease(manifest.LatestVersion) {
		updateAvail = false
		guideVersion = ""
	}
	// Nor is a newer install handed a command that would put an older version back.
	if CompareSemver(c.currentVersion, manifest.LatestVersion) > 0 {
		guideVersion = ""
	}
	securityUrgent := updateAvail && (manifest.SecurityUpdate ||
		(manifest.MinRecommendedVersion != "" && CompareSemver(c.currentVersion, manifest.MinRecommendedVersion) < 0))
	cmd, instr := UpgradeGuideFor(c.installMethod, c.arch, guideVersion)

	c.cached = Status{
		CurrentVersion:        c.currentVersion,
		LatestVersion:         manifest.LatestVersion,
		MinRecommendedVersion: manifest.MinRecommendedVersion,
		UpdateAvailable:       updateAvail,
		SecurityUrgent:        securityUrgent,
		InstallMethod:         c.installMethod,
		UpgradeCommand:        cmd,
		UpgradeInstructions:   instr,
		ReleaseURL:            manifest.ReleaseURL,
		ReleaseNotesURL:       manifest.ReleaseNotesURL,
		PublishedAt:           manifest.PublishedAt,
		Summary:               manifest.Summary,
		CheckedAt:             checkedAt,
		Enabled:               c.Enabled(ctx),
		Source:                source,
		LastError:             "",
	}
	return c.cached, nil
}

func isPrerelease(version string) bool {
	v, err := ParseSemver(version)
	return err == nil && len(v.Prerelease) > 0
}

func (c *Checker) fetchWithFallback(ctx context.Context) (Manifest, string, error) {
	m, errPrimary := c.fetchEndpoint(ctx, c.primaryURL)
	if errPrimary == nil {
		return m, "primary", nil
	}
	if c.fallbackURL == "" || c.fallbackURL == c.primaryURL {
		return Manifest{}, "", errPrimary
	}
	m, errFallback := c.fetchEndpoint(ctx, c.fallbackURL)
	if errFallback == nil {
		return m, "fallback", nil
	}
	return Manifest{}, "", fmt.Errorf("primary update manifest failed (%v); fallback failed (%v)", errPrimary, errFallback)
}

func (c *Checker) fetchEndpoint(ctx context.Context, endpoint string) (Manifest, error) {
	parsedURL, err := netguard.ValidatePublicURL(endpoint, 512, c.allowLoopback)
	if err != nil {
		return Manifest{}, err
	}
	// Strip any accidental query parameters or fragments to guarantee zero telemetry on the URL.
	parsedURL.RawQuery = ""
	parsedURL.Fragment = ""

	epCtx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(epCtx, http.MethodGet, parsedURL.String(), nil)
	if err != nil {
		return Manifest{}, err
	}
	// Set an exact minimal header map: plain GET, Accept, and constant User-Agent "Vibarr".
	req.Header = http.Header{
		"Accept":     []string{"application/json"},
		"User-Agent": []string{ZeroTelemetryUserAgent},
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return Manifest{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
		return Manifest{}, fmt.Errorf("unexpected HTTP status %d", resp.StatusCode)
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxManifestBytes+1))
	if err != nil {
		return Manifest{}, err
	}
	if len(raw) > MaxManifestBytes {
		return Manifest{}, ErrManifestTooLarge
	}
	return ParseAndValidateManifest(raw)
}

// ParseAndValidateManifest decodes and validates a raw version.json payload.
func ParseAndValidateManifest(raw []byte) (Manifest, error) {
	trimmed := bytes.TrimSpace(raw)
	trimmed = bytes.TrimPrefix(trimmed, []byte("\xef\xbb\xbf"))
	if len(trimmed) == 0 {
		return Manifest{}, fmt.Errorf("%w: empty payload", ErrInvalidManifest)
	}
	if len(trimmed) > MaxManifestBytes {
		return Manifest{}, ErrManifestTooLarge
	}

	var m Manifest
	if err := json.Unmarshal(trimmed, &m); err != nil {
		return Manifest{}, fmt.Errorf("%w: invalid JSON", ErrInvalidManifest)
	}
	latest, err := ParseSemver(m.LatestVersion)
	if err != nil {
		return Manifest{}, fmt.Errorf("%w: latest_version: %v", ErrInvalidManifest, err)
	}
	m.LatestVersion = latest.String()

	if strings.TrimSpace(m.MinRecommendedVersion) != "" {
		minRec, err := ParseSemver(m.MinRecommendedVersion)
		if err != nil {
			return Manifest{}, fmt.Errorf("%w: min_recommended_version: %v", ErrInvalidManifest, err)
		}
		m.MinRecommendedVersion = minRec.String()
	} else {
		m.MinRecommendedVersion = ""
	}

	m.ReleaseURL = sanitizePublicHTTPSLink(m.ReleaseURL, DefaultReleaseURL)
	m.ReleaseNotesURL = sanitizePublicHTTPSLink(m.ReleaseNotesURL, DefaultReleaseNotesURL)
	m.Summary = sanitizePlainText(m.Summary, 500)
	m.PublishedAt = sanitizePublishedAt(m.PublishedAt)
	return m, nil
}

func sanitizePublicHTTPSLink(raw, fallback string) string {
	u, err := netguard.ValidatePublicHTTPSURL(raw, 512)
	if err != nil || !isProjectLink(u) {
		return fallback
	}
	return u.String()
}

// isProjectLink reports whether u points at the project website or the project's release pages.
func isProjectLink(u *url.URL) bool {
	if u.Port() != "" && u.Port() != "443" {
		return false
	}
	if strings.Contains(u.Path, "\\") {
		return false
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	switch strings.ToLower(u.Hostname()) {
	case "vibarr.com", "www.vibarr.com":
		return true
	case "github.com":
		return strings.HasPrefix(strings.ToLower(u.Path), "/vibarr-com/")
	default:
		return false
	}
}

func sanitizePlainText(s string, maxRunes int) string {
	var b strings.Builder
	count := 0
	for _, r := range strings.TrimSpace(s) {
		if r == '\n' || r == '\r' || r == '\t' || unicode.In(r, unicode.Zl, unicode.Zp) {
			r = ' '
		}
		// Control and invisible formatting characters can reorder or hide what is shown.
		if unicode.In(r, unicode.Cc, unicode.Cf) {
			continue
		}
		b.WriteRune(r)
		count++
		if count >= maxRunes {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

func sanitizePublishedAt(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 40 || !utf8.ValidString(s) {
		return ""
	}
	if _, err := time.Parse(time.RFC3339, s); err == nil {
		return s
	}
	if _, err := time.Parse("2006-01-02", s); err == nil {
		return s
	}
	return ""
}

func sanitizeUpdateError(err error) string {
	if err == nil {
		return ""
	}
	msg := sanitizePlainText(err.Error(), 240)
	if msg == "" {
		return "could not reach update manifest"
	}
	return filepath.ToSlash(msg)
}

func minDuration(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}

func randomJitter(max time.Duration) time.Duration {
	if max <= 0 {
		return 0
	}
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 0
	}
	n := binary.LittleEndian.Uint64(b[:])
	return time.Duration(n % uint64(max))
}
