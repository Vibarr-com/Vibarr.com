package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// Version is set at build time via -ldflags or read from version.txt during dev.
var Version = "0.0.457"

// FeatureLocks captures startup/Docker environment flags that permanently disable specific
// capabilities at runtime without allowing in-app re-enabling.
type FeatureLocks struct {
	DisableDesktop     bool `json:"disable_desktop"`
	DisablePinnedApps  bool `json:"disable_pinned_apps"`
	DisableCloudDrives bool `json:"disable_cloud_drives"`
	DisableMCP         bool `json:"disable_mcp"`
	DisableIPTV        bool `json:"disable_iptv"`
	DisableExchange    bool `json:"disable_exchange"`
}

type Config struct {
	Host            string
	Port            int
	BaseURL         string
	ConfigDir       string
	ConfigDirChosen bool // set by --config-dir or VIBARR_CONFIG_DIR
	CookieSecure    bool
	SessionTTLHours int
	DevReset        bool
	Features        FeatureLocks
}

func envBoolTrue(key string) bool {
	on, _ := envSwitch(key)
	return on
}

// envSwitch reads an on/off variable. A value it cannot read is an error, so a typing mistake
// never leaves a lock off without anyone noticing.
func envSwitch(key string) (bool, error) {
	v := strings.TrimSpace(os.Getenv(key))
	switch strings.ToLower(v) {
	case "1", "true", "yes", "on":
		return true, nil
	case "", "0", "false", "no", "off":
		return false, nil
	}
	return false, fmt.Errorf("%s=%q is not understood: use 1 to turn it on, or remove the variable", key, v)
}

func Load(hostFlag string, portFlag int, configDirFlag string) (*Config, error) {
	devEnv := strings.TrimSpace(os.Getenv("VIBARR_DEV_RESET"))
	cfg := &Config{
		Host:            envOr("VIBARR_HOST", "0.0.0.0"),
		Port:            9705,
		BaseURL:         strings.TrimRight(os.Getenv("VIBARR_BASE_URL"), "/"),
		CookieSecure:    false,
		SessionTTLHours: 168,
		DevReset:        devEnv == "1" || strings.EqualFold(devEnv, "true"),
		Features: FeatureLocks{
			DisableDesktop:     envBoolTrue("VIBARR_DISABLE_DESKTOP"),
			DisablePinnedApps:  envBoolTrue("VIBARR_DISABLE_PINNED_APPS"),
			DisableCloudDrives: envBoolTrue("VIBARR_DISABLE_CLOUD_DRIVES"),
			DisableMCP:         envBoolTrue("VIBARR_DISABLE_MCP"),
			DisableIPTV:        envBoolTrue("VIBARR_DISABLE_IPTV"),
			DisableExchange:    envBoolTrue("VIBARR_DISABLE_EXCHANGE"),
		},
	}
	for _, key := range []string{
		"VIBARR_DISABLE_DESKTOP", "VIBARR_DISABLE_PINNED_APPS", "VIBARR_DISABLE_CLOUD_DRIVES",
		"VIBARR_DISABLE_MCP", "VIBARR_DISABLE_IPTV", "VIBARR_DISABLE_EXCHANGE",
	} {
		if _, err := envSwitch(key); err != nil {
			return nil, err
		}
	}
	if v := strings.TrimSpace(os.Getenv("VIBARR_COOKIE_SECURE")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return nil, fmt.Errorf("VIBARR_COOKIE_SECURE=%q is not a valid boolean (use true/false or 1/0)", v)
		}
		cfg.CookieSecure = b
	}
	if v := strings.TrimSpace(os.Getenv("VIBARR_SESSION_TTL_HOURS")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 8760 {
			return nil, fmt.Errorf("VIBARR_SESSION_TTL_HOURS=%q must be a whole number of hours from 1 to 8760", v)
		}
		cfg.SessionTTLHours = n
	}
	if hostFlag != "" {
		cfg.Host = hostFlag
	}
	if v := strings.TrimSpace(os.Getenv("VIBARR_PORT")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 65535 {
			return nil, fmt.Errorf("VIBARR_PORT=%q is not a port number from 1 to 65535", v)
		}
		cfg.Port = n
	}
	if portFlag != 0 {
		if portFlag < 1 || portFlag > 65535 {
			return nil, fmt.Errorf("--port %d is not a port number from 1 to 65535", portFlag)
		}
		cfg.Port = portFlag
	}

	dir, err := ResolveConfigDir(configDirFlag)
	if err != nil {
		return nil, err
	}
	cfg.ConfigDir = dir
	cfg.ConfigDirChosen = strings.TrimSpace(configDirFlag) != "" || strings.TrimSpace(os.Getenv("VIBARR_CONFIG_DIR")) != ""
	return cfg, nil
}

func ResolveConfigDir(explicit string) (string, error) {
	var dir string
	explicit = strings.TrimSpace(explicit)
	fromEnv := strings.TrimSpace(os.Getenv("VIBARR_CONFIG_DIR"))
	osDefault := osDefaultConfigDir(runtime.GOOS)
	switch {
	case explicit != "":
		dir = explicit
	case fromEnv != "":
		dir = fromEnv
	case hasContainerConfigDir(runtime.GOOS, osDefault, isWritableDir, holdsInstall):
		dir = containerConfigDir
	default:
		dir = osDefault
	}

	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	// Owner-only when Vibarr creates it: the databases, vault key, backups and logs live here.
	// A directory that already exists keeps the mode its owner chose.
	info, statErr := os.Stat(abs)
	if statErr == nil && !info.IsDir() {
		return "", fmt.Errorf("the config folder %s is a file, not a folder: move that file away, or choose another folder with --config-dir or VIBARR_CONFIG_DIR", abs)
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		reason := err
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			reason = pathErr.Err
		}
		return "", fmt.Errorf("the config folder %s cannot be created (%v): create it yourself and let Vibarr write to it, or choose another folder with --config-dir or VIBARR_CONFIG_DIR", abs, reason)
	}
	if os.IsNotExist(statErr) {
		if err := restrictNewDir(abs); err != nil {
			return "", fmt.Errorf("make config directory %s owner-only: %w", abs, err)
		}
	}
	return abs, nil
}

// restrictNewDir is applied to a config directory Vibarr has just created. Windows ignores
// file modes, so there it sets an owner-only access list instead.
var restrictNewDir = restrictToOwner

func (c *Config) MainDBPath() string     { return filepath.Join(c.ConfigDir, "vibarr.db") }
func (c *Config) ActivityDBPath() string { return filepath.Join(c.ConfigDir, "activity.db") }
func (c *Config) BackupsDir() string {
	p := filepath.Join(c.ConfigDir, "backups")
	_ = os.MkdirAll(p, 0o700)
	_ = os.Chmod(p, 0o700)
	return p
}

// containerConfigDir is the config volume of the container image.
const containerConfigDir = "/config"

func osDefaultConfigDir(goos string) string {
	switch goos {
	case "darwin":
		home, _ := os.UserHomeDir()
		return filepath.Join(home, "Library", "Application Support", "Vibarr")
	case "windows":
		progData := os.Getenv("ProgramData")
		if progData == "" {
			progData, _ = os.UserHomeDir()
		}
		return filepath.Join(progData, "Vibarr")
	default:
		xdg := os.Getenv("XDG_CONFIG_HOME")
		if xdg == "" {
			home, _ := os.UserHomeDir()
			xdg = filepath.Join(home, ".config")
		}
		return filepath.Join(xdg, "vibarr")
	}
}

// hasContainerConfigDir reports whether the container config volume is used. On Windows "/config"
// means a folder on whichever drive Vibarr was started from, so it counts only when an install
// already lives there. On Unix, an existing install in osDefaultDir is not shadowed by an empty
// writable /config folder.
func hasContainerConfigDir(goos, osDefaultDir string, writable, holdsInstall func(string) bool) bool {
	if holdsInstall(containerConfigDir) {
		return true
	}
	if goos == "windows" {
		return false
	}
	if osDefaultDir != "" && holdsInstall(osDefaultDir) {
		return false
	}
	return writable(containerConfigDir)
}

func holdsInstall(dir string) bool {
	info, err := os.Stat(filepath.Join(dir, "vibarr.db"))
	return err == nil && info.Mode().IsRegular()
}

func isWritableDir(path string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return false
	}
	f, err := os.CreateTemp(path, ".vibarr_write_probe-*")
	if err != nil {
		return false
	}
	probePath := f.Name()
	_ = f.Close()
	_ = os.Remove(probePath)
	return true
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}
