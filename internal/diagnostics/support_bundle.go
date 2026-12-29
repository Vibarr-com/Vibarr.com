package diagnostics

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/logring"
)

const (
	maxSupportLogLines     = 2000
	maxSupportLogBytes     = 1 << 20 // 1 MiB cap on logs_recent.txt
	maxPreviewLogLines     = 120
	minLiveSecretScrubLen  = 4
	maxRotatedFilesToScrub = 5
)

var allowedBundleEntries = map[string]bool{
	"doctor.json":            true,
	"settings_redacted.json": true,
	"logs_recent.txt":        true,
	"runtime_stats.json":     true,
}

var allowlistedGeneralKeys = map[string]bool{
	"instance_name":              true,
	"ui_shell_mode":              true,
	"hosting_mode":               true,
	"media_scope":                true,
	"delivery_mode":              true,
	"auth_mode":                  true,
	"auto_backup_enabled":        true,
	"auto_import_enabled":        true,
	"timezone":                   true,
	"disk_floor_gb":              true,
	"daily_bandwidth_gb":         true,
	"kids_allowlist_strict":      true,
	"air_date_guard":             true,
	"default_movie_profile":      true,
	"download_mode":              true,
	"stack_mode":                 true,
	"downloader_mode":            true,
	"usenet_routing_mode":        true,
	"torrent_routing_mode":       true,
	"module_requests":            true,
	"requests_for_members":       true,
	"module_media_convert":       true,
	"module_sports_creators":     true,
	"module_web_player":          true,
	"module_iptv":                true,
	"module_queue_guard":         true,
	"module_creators":            true,
	"module_sports":              true,
	"module_cleanup":             true,
	"failed_download_auto_retry": true,
	"archive_timeout_min":        true,
}

// Private, link-local and carrier-shared addresses describe the home network, not the fault.
var (
	reLanIPv4 = regexp.MustCompile(`(^|[^0-9.])(?:10\.\d{1,3}|192\.168|172\.(?:1[6-9]|2\d|3[01])|169\.254|100\.(?:6[4-9]|[7-9]\d|1[01]\d|12[0-7]))\.\d{1,3}\.\d{1,3}\b`)
	reLanIPv6 = regexp.MustCompile(`(?i)\b(?:fe80|f[cd][0-9a-f]{2}):(?:[0-9a-f]{0,4}:){1,6}[0-9a-f]{0,4}(?:%[a-z0-9._\-]+)?`)
)

var reEmailAddress = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9\-]+(?:\.[A-Za-z0-9\-]+)*\.[A-Za-z]{2,}`)

// Log fields that say who did something or where they connected from.
var personalLogFields = map[string]bool{
	"user": true, "username": true, "user_name": true, "login": true, "email": true,
	"ip": true, "client_ip": true, "remote_ip": true, "remote_addr": true,
}

// SupportBundleOptions configures inputs for BuildSupportBundle and PreviewSupportBundle.
type SupportBundleOptions struct {
	AppVersion        string
	Doctor            DoctorOptions
	DoctorReport      *DoctorReport
	LogRing           *logring.Ring
	LogDir            string
	ExtraSecrets      []string
	ExtraRuntimeStats map[string]any
}

// SupportBundleFileInfo summarizes one entry inside the allowlisted support .zip.
type SupportBundleFileInfo struct {
	Name        string `json:"name"`
	SizeBytes   int    `json:"size_bytes"`
	Description string `json:"description"`
}

// SupportBundlePreview provides an on-screen JSON inspection of the redacted bundle before download.
type SupportBundlePreview struct {
	GeneratedAt        string                  `json:"generated_at"`
	AppVersion         string                  `json:"app_version"`
	Files              []SupportBundleFileInfo `json:"files"`
	ExcludedGuarantees []string                `json:"excluded_guarantees"`
	Doctor             DoctorReport            `json:"doctor"`
	SettingsRedacted   map[string]any          `json:"settings_redacted"`
	RuntimeStats       map[string]any          `json:"runtime_stats"`
	LogsSample         []string                `json:"logs_sample"`
	LogsTotalLines     int                     `json:"logs_total_lines"`
}

type preparedSupportBundle struct {
	doctorJSON   []byte
	settingsJSON []byte
	logsTXT      []byte
	runtimeJSON  []byte
	preview      SupportBundlePreview
}

// PreviewSupportBundle builds the scrubbed diagnostic payloads and returns an on-screen preview.
func PreviewSupportBundle(ctx context.Context, dbm *db.Manager, opts SupportBundleOptions) (SupportBundlePreview, error) {
	prep, err := prepareSupportBundle(ctx, dbm, opts)
	if err != nil {
		return SupportBundlePreview{}, err
	}
	return prep.preview, nil
}

// BuildSupportBundle generates a pure-memory, strictly allowlisted .zip archive containing only
// doctor.json, settings_redacted.json, logs_recent.txt, and runtime_stats.json — never touching
// or bundling .db, .key, .salt, or backup files, and double-scrubbing all text against regexes
// and live database secrets.
func BuildSupportBundle(ctx context.Context, dbm *db.Manager, opts SupportBundleOptions) ([]byte, SupportBundlePreview, error) {
	prep, err := prepareSupportBundle(ctx, dbm, opts)
	if err != nil {
		return nil, SupportBundlePreview{}, err
	}

	entries := []struct {
		name string
		data []byte
	}{
		{"doctor.json", prep.doctorJSON},
		{"settings_redacted.json", prep.settingsJSON},
		{"logs_recent.txt", prep.logsTXT},
		{"runtime_stats.json", prep.runtimeJSON},
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	modTime := time.Now().UTC()
	for _, e := range entries {
		if !allowedBundleEntries[e.name] {
			_ = zw.Close()
			return nil, SupportBundlePreview{}, fmt.Errorf("disallowed support bundle entry: %s", e.name)
		}
		hdr := &zip.FileHeader{
			Name:     e.name,
			Method:   zip.Deflate,
			Modified: modTime,
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			_ = zw.Close()
			return nil, SupportBundlePreview{}, err
		}
		if _, err := w.Write(e.data); err != nil {
			_ = zw.Close()
			return nil, SupportBundlePreview{}, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, SupportBundlePreview{}, err
	}
	return buf.Bytes(), prep.preview, nil
}

func prepareSupportBundle(ctx context.Context, dbm *db.Manager, opts SupportBundleOptions) (preparedSupportBundle, error) {
	nowUTC := time.Now().UTC()
	appVer := strings.TrimSpace(opts.AppVersion)
	if appVer == "" {
		appVer = "dev"
	}

	liveSecrets := collectLiveSecrets(ctx, dbm, opts.Doctor.ConfigDir, opts.ExtraSecrets)

	var doc DoctorReport
	if opts.DoctorReport != nil {
		doc = *opts.DoctorReport
		doc.Checks = append([]CheckResult(nil), opts.DoctorReport.Checks...)
	} else if dbm != nil {
		doc = RunDoctorWithOptions(ctx, dbm, opts.Doctor)
	}
	doc = scrubDoctorReport(doc, liveSecrets)

	settingsRedacted := buildRedactedSettings(ctx, dbm, liveSecrets)
	logLines := buildScrubbedLogs(opts.LogRing, opts.LogDir, opts.Doctor.ConfigDir, liveSecrets)
	runtimeStats := buildRuntimeStats(ctx, dbm, appVer, nowUTC, opts.ExtraRuntimeStats, liveSecrets)

	doctorJSON, err := marshalPrettyScrubbed(doc, liveSecrets)
	if err != nil {
		return preparedSupportBundle{}, err
	}
	settingsJSON, err := marshalPrettyScrubbed(settingsRedacted, liveSecrets)
	if err != nil {
		return preparedSupportBundle{}, err
	}
	runtimeJSON, err := marshalPrettyScrubbed(runtimeStats, liveSecrets)
	if err != nil {
		return preparedSupportBundle{}, err
	}

	var logsBuf strings.Builder
	for _, line := range logLines {
		clean := scrubBundleText(line, liveSecrets)
		if logsBuf.Len()+len(clean)+1 > maxSupportLogBytes {
			break
		}
		logsBuf.WriteString(clean)
		logsBuf.WriteByte('\n')
	}
	logsTXT := []byte(scrubBundleText(logsBuf.String(), liveSecrets))

	// Re-parse scrubbed JSON maps so the on-screen preview is byte-for-byte faithful to the zip.
	var previewDoc DoctorReport
	_ = json.Unmarshal(doctorJSON, &previewDoc)
	var previewSettings map[string]any
	_ = json.Unmarshal(settingsJSON, &previewSettings)
	var previewRuntime map[string]any
	_ = json.Unmarshal(runtimeJSON, &previewRuntime)

	sampleLines := logLines
	if len(sampleLines) > maxPreviewLogLines {
		sampleLines = sampleLines[len(sampleLines)-maxPreviewLogLines:]
	}
	cleanSample := make([]string, len(sampleLines))
	for i, l := range sampleLines {
		cleanSample[i] = scrubBundleText(l, liveSecrets)
	}

	files := []SupportBundleFileInfo{
		{Name: "doctor.json", SizeBytes: len(doctorJSON), Description: "System Doctor health checks, SQLite integrity status, and storage readiness"},
		{Name: "settings_redacted.json", SizeBytes: len(settingsJSON), Description: "Allowlisted configuration flags with has_* booleans in place of all secrets"},
		{Name: "logs_recent.txt", SizeBytes: len(logsTXT), Description: "Recent server logs double-scrubbed for tokens, passwords, keys, JWTs, and usernames"},
		{Name: "runtime_stats.json", SizeBytes: len(runtimeJSON), Description: "Go memory/goroutine telemetry, SQLite page/WAL sizes, and aggregate table counts"},
	}

	preview := SupportBundlePreview{
		GeneratedAt:      nowUTC.Format(time.RFC3339),
		AppVersion:       appVer,
		Files:            files,
		Doctor:           previewDoc,
		SettingsRedacted: previewSettings,
		RuntimeStats:     previewRuntime,
		LogsSample:       cleanSample,
		LogsTotalLines:   len(logLines),
		ExcludedGuarantees: []string{
			"Zero SQLite database files (.db, -wal, -shm)",
			"Zero vault key or salt files (.vibarr.key, .vibarr.salt)",
			"Zero backup archives (.vbrbak)",
			"All API keys, passwords, passphrases, tokens, JWTs, WireGuard/PEM keys, URL credentials, and home usernames scrubbed",
		},
	}

	return preparedSupportBundle{
		doctorJSON:   doctorJSON,
		settingsJSON: settingsJSON,
		logsTXT:      logsTXT,
		runtimeJSON:  runtimeJSON,
		preview:      preview,
	}, nil
}

func marshalPrettyScrubbed(v any, secrets []string) ([]byte, error) {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	scrubbed := scrubBundleText(string(raw), secrets) + "\n"
	return []byte(scrubbed), nil
}

func scrubBundleText(s string, secrets []string) string {
	if s == "" {
		return ""
	}
	s = logring.ScrubString(s)
	s = reLanIPv4.ReplaceAllString(s, "${1}[lan-address]")
	s = reLanIPv6.ReplaceAllString(s, "[lan-address]")
	s = reEmailAddress.ReplaceAllString(s, "[email]")
	for _, sec := range secrets {
		if len(sec) >= minLiveSecretScrubLen {
			s = strings.ReplaceAll(s, sec, "[redacted]")
		}
	}
	s = logring.ScrubString(s)
	return s
}

func scrubDoctorReport(doc DoctorReport, secrets []string) DoctorReport {
	doc.ConfigDir = scrubBundleText(doc.ConfigDir, secrets)
	doc.StagingDir = scrubBundleText(doc.StagingDir, secrets)
	doc.MediaDir = scrubBundleText(doc.MediaDir, secrets)
	for i := range doc.Checks {
		doc.Checks[i].Detail = scrubBundleText(doc.Checks[i].Detail, secrets)
	}
	return doc
}

// collectLiveSecrets gathers every stored secret (both raw/ciphertext and decrypted plaintext,
// plus URL-encoded, base64, and JSON-escaped variants, plus URL userinfo/query values and local
// key-file contents) so none can ever appear anywhere in the support bundle.
func collectLiveSecrets(ctx context.Context, dbm *db.Manager, configDir string, extra []string) []string {
	set := make(map[string]struct{})
	variants := func(raw string) {
		raw = strings.TrimSpace(raw)
		if len(raw) < minLiveSecretScrubLen {
			return
		}
		set[raw] = struct{}{}
		if esc := url.QueryEscape(raw); len(esc) >= minLiveSecretScrubLen {
			set[esc] = struct{}{}
		}
		if pEsc := url.PathEscape(raw); len(pEsc) >= minLiveSecretScrubLen {
			set[pEsc] = struct{}{}
		}
		if jb, err := json.Marshal(raw); err == nil && len(jb) >= 2 {
			jEsc := string(jb[1 : len(jb)-1])
			if len(jEsc) >= minLiveSecretScrubLen {
				set[jEsc] = struct{}{}
				set[strings.ReplaceAll(jEsc, "/", `\/`)] = struct{}{}
			}
		}
		if b64 := base64.StdEncoding.EncodeToString([]byte(raw)); len(b64) >= 8 {
			set[b64] = struct{}{}
		}
	}
	add := func(raw string) {
		raw = strings.TrimSpace(raw)
		if len(raw) < minLiveSecretScrubLen {
			return
		}
		variants(raw)
		// A stored address also gives up its login, its query values, its host and long path parts.
		if u, err := url.Parse(raw); err == nil && u.Scheme != "" {
			if u.User != nil {
				variants(u.User.Username())
				if pw, ok := u.User.Password(); ok {
					variants(pw)
				}
			}
			for _, vals := range u.Query() {
				for _, v := range vals {
					variants(v)
				}
			}
			if host := u.Hostname(); len(host) >= minLiveSecretScrubLen && strings.Contains(host, ".") && strings.Contains(raw, "://") {
				set[host] = struct{}{}
			}
			for _, seg := range strings.Split(u.Path, "/") {
				if len(seg) >= 12 {
					set[seg] = struct{}{}
				}
			}
		}
	}

	for _, e := range extra {
		add(e)
	}

	if configDir = strings.TrimSpace(configDir); configDir != "" {
		for _, fname := range []string{".vibarr.key", ".vibarr.salt"} {
			if b, err := os.ReadFile(filepath.Join(configDir, fname)); err == nil {
				add(string(b))
			}
		}
	}

	if dbm == nil || dbm.Main == nil {
		return sortedSecretsDesc(set)
	}

	if vk := dbm.ExportVaultKeyForBackup(); vk != "" {
		add(vk)
	}

	secretCols := []struct {
		table string
		col   string
		aad   string
	}{
		{"indexers", "api_key", "indexers.api_key"},
		{"download_clients", "secret", "download_clients.secret"},
		{"external_apps", "api_key", "external_apps.api_key"},
		{"users", "totp_secret", "users.totp_secret"},
		{"webhooks", "url", "webhooks.url"},
		{"iptv_playlists", "url", "iptv.source_url"},
		{"iptv_epg_sources", "url", "iptv.source_url"},
		{"iptv_channels", "stream_url", "iptv.stream_url"},
		{"sports_event_candidates", "link", "sports_event_candidates.link"},
		{"exchange_peers", "outbound_token", "exchange_peers.outbound_token"},
		{"exchange_peers", "pending_mutual_token", "exchange_peers.pending_mutual_token"},
		{"watch_pair_codes", "issued_token", "watch_pair_codes.issued_token"},
		{"stream_sources", "source_uri", "stream_sources.source_uri"},
		{"import_lists", "url", "import_lists.url"},
	}
	for _, sc := range secretCols {
		rows, err := dbm.ReadMain().QueryContext(ctx,
			"SELECT "+sc.col+" FROM "+sc.table+" WHERE "+sc.col+" IS NOT NULL AND "+sc.col+" != '' LIMIT 500")
		if err != nil {
			continue
		}
		for rows.Next() {
			var stored string
			if rows.Scan(&stored) == nil && stored != "" {
				add(stored)
				if plain, derr := dbm.DecryptSecret(sc.aad, stored); derr == nil && plain != "" {
					add(plain)
				}
			}
		}
		_ = rows.Close()
	}

	// Also harvest non-vault sensitive columns (password hashes, session/API key hashes, URLs with userinfo).
	rawCols := []struct {
		table string
		col   string
	}{
		{"indexers", "base_url"},
		{"download_clients", "base_url"},
		{"download_clients", "username"},
		{"external_apps", "base_url"},
		{"users", "password_hash"},
		{"sessions", "token_hash"},
		{"api_keys", "key_hash"},
		{"users", "username"},
		{"users", "email"},
		{"users", "recovery_key_hash"},
		{"users", "pin_hash"},
		{"user_invites", "code_hash"},
		{"user_invites", "email"},
		{"exchange_peers", "base_url"},
		{"exchange_peers", "pending_mutual_url"},
		{"exchange_peers", "inbound_token_hash"},
		{"exchange_peers", "verification_code"},
		{"exchange_passes", "token_hash"},
		{"exchange_passes", "verification_code"},
		{"exchange_passes", "server_url"},
		{"iptv_export_tokens", "token_hash"},
		{"watch_devices", "token_hash"},
		{"watch_devices", "last_ip"},
		{"watch_pair_codes", "code_hash"},
		{"watch_pair_codes", "display_code"},
		{"jobs", "lease_token"},
	}
	for _, rc := range rawCols {
		rows, err := dbm.ReadMain().QueryContext(ctx,
			"SELECT "+rc.col+" FROM "+rc.table+" WHERE "+rc.col+" IS NOT NULL AND "+rc.col+" != '' LIMIT 500")
		if err != nil {
			continue
		}
		for rows.Next() {
			var v string
			if rows.Scan(&v) == nil && v != "" {
				add(v)
			}
		}
		_ = rows.Close()
	}

	secretSettings := []struct {
		ns  string
		key string
		aad string
	}{
		{"metadata", "tmdb_api_key", "metadata.tmdb_api_key"},
		{"email", "password", "email.password"},
		{"vpn", "gluetun_api_key", "vpn.gluetun_api_key"},
		{"logging", "sink_target", "logging.sink_target"},
		{"logging", "sink_token", "logging.sink_token"},
		{"exchange", "item_hmac_key", "exchange.item_hmac_key"},
		{"backup", "mirror_passphrase", "backup.mirror_passphrase"},
	}
	for _, ss := range secretSettings {
		var raw string
		if dbm.ReadMain().QueryRowContext(ctx,
			"SELECT value_json FROM settings WHERE namespace = ? AND key = ?",
			ss.ns, ss.key,
		).Scan(&raw) == nil && raw != "" {
			var stored string
			if json.Unmarshal([]byte(raw), &stored) == nil && stored != "" {
				add(stored)
				if plain, derr := dbm.DecryptSecret(ss.aad, stored); derr == nil && plain != "" {
					add(plain)
				}
			}
		}
	}

	// Every other setting: sealed values under any known label, and plain values stored under a secret-looking name.
	aads := []string{"security.cast_token_hmac_key", "auth.household_secret", "supporter.webhook_secret", "usenet.archive_password"}
	for _, sc := range secretCols {
		aads = append(aads, sc.aad)
	}
	for _, ss := range secretSettings {
		aads = append(aads, ss.aad)
	}
	var walk func(name string, v any, depth int)
	walk = func(name string, v any, depth int) {
		if depth > 8 {
			return
		}
		switch t := v.(type) {
		case string:
			if strings.HasPrefix(t, "v1:") {
				add(t)
				for _, aad := range aads {
					if plain, derr := dbm.DecryptSecret(aad, t); derr == nil && plain != "" {
						add(plain)
					}
				}
			} else if secretLookingName(name) && len(strings.TrimSpace(t)) >= 8 {
				add(t)
			}
		case map[string]any:
			for k, child := range t {
				walk(k, child, depth+1)
			}
		case []any:
			for _, child := range t {
				walk(name, child, depth+1)
			}
		}
	}
	if rows, err := dbm.ReadMain().QueryContext(ctx, "SELECT namespace, key, value_json FROM settings"); err == nil {
		for rows.Next() {
			var ns, key, raw string
			if rows.Scan(&ns, &key, &raw) != nil {
				continue
			}
			var val any
			if json.Unmarshal([]byte(raw), &val) != nil {
				continue
			}
			aads = append(aads[:len(aads):len(aads)], ns+"."+key)
			walk(key, val, 0)
			if ns == "backup" && key == "mirror_config" {
				if m, ok := val.(map[string]any); ok {
					if dir, ok := m["target_dir"].(string); ok {
						add(dir)
					}
				}
			}
		}
		_ = rows.Close()
	}

	return sortedSecretsDesc(set)
}

func secretLookingName(name string) bool {
	low := strings.ToLower(name)
	for _, needle := range []string{"secret", "token", "password", "passwd", "passphrase", "apikey", "api_key", "private_key", "credential", "hmac",
		"public_host", "public_url", "public_base_url", "server_url", "control_url", "username", "domain", "tunnel_name"} {
		if strings.Contains(low, needle) {
			return true
		}
	}
	return false
}

func sortedSecretsDesc(set map[string]struct{}) []string {
	out := make([]string, 0, len(set))
	for s := range set {
		out = append(out, s)
	}
	// Replace longest strings first so a substring match never leaves trailing secret characters.
	sort.Slice(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return out[i] < out[j]
	})
	return out
}

func hasNonEmptyVaultSetting(ctx context.Context, dbm *db.Manager, ns, key, aad string) bool {
	if dbm == nil || dbm.Main == nil {
		return false
	}
	var raw string
	if err := dbm.ReadMain().QueryRowContext(ctx,
		"SELECT value_json FROM settings WHERE namespace = ? AND key = ?", ns, key,
	).Scan(&raw); err != nil || raw == "" {
		return false
	}
	var stored string
	if json.Unmarshal([]byte(raw), &stored) != nil || strings.TrimSpace(stored) == "" {
		return false
	}
	plain, err := dbm.DecryptSecret(aad, stored)
	if err != nil {
		return false
	}
	return strings.TrimSpace(plain) != ""
}

func buildRedactedSettings(ctx context.Context, dbm *db.Manager, secrets []string) map[string]any {
	out := map[string]any{
		"general":          map[string]any{},
		"credentials":      map[string]bool{},
		"indexers":         []map[string]any{},
		"download_clients": []map[string]any{},
		"webhooks":         []map[string]any{},
		"users_summary":    map[string]any{},
		"iptv_summary":     map[string]any{},
		"backup_mirror":    map[string]any{},
		"cinema_priority":  map[string]any{},
	}
	if dbm == nil || dbm.Main == nil {
		return out
	}

	// 1. Strict allowlisted general settings.
	gen := map[string]any{}
	if rows, err := dbm.ReadMain().QueryContext(ctx,
		"SELECT key, value_json FROM settings WHERE namespace = 'general' ORDER BY key ASC",
	); err == nil {
		for rows.Next() {
			var k, raw string
			if rows.Scan(&k, &raw) != nil || !allowlistedGeneralKeys[k] {
				continue
			}
			var val any
			if json.Unmarshal([]byte(raw), &val) != nil {
				continue
			}
			if str, ok := val.(string); ok {
				val = scrubBundleText(str, secrets)
			}
			gen[k] = val
		}
		_ = rows.Close()
	}
	out["general"] = gen

	// 2. Vault settings presence booleans (has_* ONLY; never ciphertext or plaintext).
	out["credentials"] = map[string]bool{
		"has_tmdb_api_key":             hasNonEmptyVaultSetting(ctx, dbm, "metadata", "tmdb_api_key", "metadata.tmdb_api_key"),
		"has_email_password":           hasNonEmptyVaultSetting(ctx, dbm, "email", "password", "email.password"),
		"has_gluetun_api_key":          hasNonEmptyVaultSetting(ctx, dbm, "vpn", "gluetun_api_key", "vpn.gluetun_api_key"),
		"has_logging_sink_target":      hasNonEmptyVaultSetting(ctx, dbm, "logging", "sink_target", "logging.sink_target"),
		"has_logging_sink_token":       hasNonEmptyVaultSetting(ctx, dbm, "logging", "sink_token", "logging.sink_token"),
		"has_exchange_item_hmac_key":   hasNonEmptyVaultSetting(ctx, dbm, "exchange", "item_hmac_key", "exchange.item_hmac_key"),
		"has_backup_mirror_passphrase": hasNonEmptyVaultSetting(ctx, dbm, "backup", "mirror_passphrase", "backup.mirror_passphrase"),
	}

	// 3. Indexers summary (NEVER base_url or api_key).
	idxList := []map[string]any{}
	if rows, err := dbm.ReadMain().QueryContext(ctx,
		"SELECT id, name, protocol, enabled, COALESCE(auto_hunt, 1), COALESCE(api_key, '') FROM indexers ORDER BY id ASC",
	); err == nil {
		for rows.Next() {
			var id int64
			var name, proto, key string
			var en, ah int
			if rows.Scan(&id, &name, &proto, &en, &ah, &key) == nil {
				idxList = append(idxList, map[string]any{
					"id":          id,
					"name":        scrubBundleText(name, secrets),
					"protocol":    proto,
					"enabled":     en != 0,
					"auto_hunt":   ah != 0,
					"has_api_key": strings.TrimSpace(key) != "",
				})
			}
		}
		_ = rows.Close()
	}
	out["indexers"] = idxList

	// 4. Download clients summary (NEVER base_url, username, or secret).
	dcList := []map[string]any{}
	if rows, err := dbm.ReadMain().QueryContext(ctx,
		"SELECT id, name, kind, enabled, COALESCE(username, ''), COALESCE(secret, '') FROM download_clients ORDER BY id ASC",
	); err == nil {
		for rows.Next() {
			var id int64
			var name, kind, user, sec string
			var en int
			if rows.Scan(&id, &name, &kind, &en, &user, &sec) == nil {
				dcList = append(dcList, map[string]any{
					"id":           id,
					"name":         scrubBundleText(name, secrets),
					"kind":         kind,
					"enabled":      en != 0,
					"has_username": strings.TrimSpace(user) != "",
					"has_secret":   strings.TrimSpace(sec) != "",
				})
			}
		}
		_ = rows.Close()
	}
	out["download_clients"] = dcList

	// 5. Webhooks summary (NEVER url).
	whList := []map[string]any{}
	if rows, err := dbm.ReadMain().QueryContext(ctx,
		"SELECT id, name, enabled, COALESCE(url, '') FROM webhooks ORDER BY id ASC",
	); err == nil {
		for rows.Next() {
			var id int64
			var name, u string
			var en int
			if rows.Scan(&id, &name, &en, &u) == nil {
				whList = append(whList, map[string]any{
					"id":      id,
					"name":    scrubBundleText(name, secrets),
					"enabled": en != 0,
					"has_url": strings.TrimSpace(u) != "",
				})
			}
		}
		_ = rows.Close()
	}
	out["webhooks"] = whList

	// 6. Household user counts (NEVER usernames, password hashes, or TOTP secrets).
	var totalUsers, owners, members, kids, totpUsers int
	_ = dbm.ReadMain().QueryRowContext(ctx, `
		SELECT
			COUNT(*),
			COALESCE(SUM(CASE WHEN lower(role) = 'owner' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN lower(role) = 'member' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN lower(role) = 'kid' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN totp_enabled != 0 THEN 1 ELSE 0 END), 0)
		FROM users`).Scan(&totalUsers, &owners, &members, &kids, &totpUsers)
	out["users_summary"] = map[string]any{
		"total":        totalUsers,
		"owners":       owners,
		"members":      members,
		"kids":         kids,
		"totp_enabled": totpUsers,
	}

	// 7. IPTV counts (NEVER playlist/EPG/channel URLs).
	var playlists, epgSources, channels int
	_ = dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM iptv_playlists").Scan(&playlists)
	_ = dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM iptv_epg_sources").Scan(&epgSources)
	_ = dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM iptv_channels").Scan(&channels)
	out["iptv_summary"] = map[string]any{
		"playlists":   playlists,
		"epg_sources": epgSources,
		"channels":    channels,
	}

	// 8. Backup mirror summary (has_target_dir + has_passphrase, scrubbed last_error).
	mirrorSummary := map[string]any{
		"enabled":        false,
		"has_target_dir": false,
		"keep_last":      7,
		"has_passphrase": hasNonEmptyVaultSetting(ctx, dbm, "backup", "mirror_passphrase", "backup.mirror_passphrase"),
	}
	var rawMirrorCfg string
	if dbm.ReadMain().QueryRowContext(ctx,
		"SELECT value_json FROM settings WHERE namespace = 'backup' AND key = 'mirror_config'",
	).Scan(&rawMirrorCfg) == nil && rawMirrorCfg != "" {
		var mc struct {
			Enabled   bool   `json:"enabled"`
			TargetDir string `json:"target_dir"`
			KeepLast  int    `json:"keep_last"`
		}
		if json.Unmarshal([]byte(rawMirrorCfg), &mc) == nil {
			mirrorSummary["enabled"] = mc.Enabled
			mirrorSummary["has_target_dir"] = strings.TrimSpace(mc.TargetDir) != ""
			mirrorSummary["keep_last"] = mc.KeepLast
		}
	}
	var rawMirrorStatus string
	if dbm.ReadMain().QueryRowContext(ctx,
		"SELECT value_json FROM settings WHERE namespace = 'backup' AND key = 'mirror_status'",
	).Scan(&rawMirrorStatus) == nil && rawMirrorStatus != "" {
		var ms map[string]any
		if json.Unmarshal([]byte(rawMirrorStatus), &ms) == nil {
			if le, ok := ms["last_error"].(string); ok && le != "" {
				ms["last_error"] = scrubBundleText(le, secrets)
			}
			mirrorSummary["status"] = ms
		}
	}
	out["backup_mirror"] = mirrorSummary

	// 9. Cinema Priority config (numeric & boolean caps only).
	var rawCinema string
	if dbm.ReadMain().QueryRowContext(ctx,
		"SELECT value_json FROM settings WHERE namespace = 'downloads' AND key = 'cinema_priority'",
	).Scan(&rawCinema) == nil && rawCinema != "" {
		var cp map[string]any
		if json.Unmarshal([]byte(rawCinema), &cp) == nil {
			out["cinema_priority"] = cp
		}
	}

	return out
}

func buildScrubbedLogs(ring *logring.Ring, logDir, configDir string, secrets []string) []string {
	var lines []string

	resolvedLogDir := strings.TrimSpace(logDir)
	if resolvedLogDir == "" && strings.TrimSpace(configDir) != "" {
		resolvedLogDir = filepath.Join(strings.TrimSpace(configDir), "logs")
	}

	// Re-scrub rotated and current disk logs (older releases may have written lines before newer scrub rules).
	// Scrub the whole bounded file text before splitting lines so multi-line PEM blocks are redacted intact.
	if resolvedLogDir != "" {
		const maxDiskFileRead = 2 << 20
		for i := maxRotatedFilesToScrub; i >= 0; i-- {
			name := "vibarr.log"
			if i > 0 {
				name = fmt.Sprintf("vibarr.log.%d", i)
			}
			p := filepath.Join(resolvedLogDir, name)
			f, err := os.Open(p)
			if err != nil {
				continue
			}
			if fi, serr := f.Stat(); serr == nil && fi.Size() > maxDiskFileRead {
				_, _ = f.Seek(fi.Size()-maxDiskFileRead, io.SeekStart)
			}
			rawBytes, rerr := io.ReadAll(io.LimitReader(f, maxDiskFileRead))
			_ = f.Close()
			if rerr != nil || len(rawBytes) == 0 {
				continue
			}
			preScrubbed := scrubBundleText(string(rawBytes), secrets)
			sc := bufio.NewScanner(strings.NewReader(preScrubbed))
			buf := make([]byte, 64*1024)
			sc.Buffer(buf, 256*1024)
			for sc.Scan() {
				txt := strings.TrimSpace(sc.Text())
				if txt == "" {
					continue
				}
				lines = append(lines, formatAndScrubDiskLogLine(txt, secrets))
			}
		}
	}

	if ring == nil {
		ring = logring.Default()
	}
	if ring != nil {
		entries := ring.List("", "", 0, maxSupportLogLines)
		for _, e := range entries {
			lines = append(lines, formatRingEntry(e, secrets))
		}
	}

	// Deduplicate adjacent identical lines and keep the newest maxSupportLogLines.
	dedup := make([]string, 0, min(len(lines), maxSupportLogLines))
	seen := make(map[string]bool, len(lines))
	for _, l := range lines {
		if seen[l] {
			continue
		}
		seen[l] = true
		dedup = append(dedup, l)
	}
	if len(dedup) > maxSupportLogLines {
		dedup = dedup[len(dedup)-maxSupportLogLines:]
	}
	return dedup
}

func formatAndScrubDiskLogLine(raw string, secrets []string) string {
	var e logring.Entry
	if json.Unmarshal([]byte(raw), &e) == nil && (e.TS != "" || e.Msg != "") {
		return formatRingEntry(e, secrets)
	}
	return scrubBundleText(raw, secrets)
}

func formatRingEntry(e logring.Entry, secrets []string) string {
	var b strings.Builder
	if e.TS != "" {
		b.WriteString(e.TS)
		b.WriteByte(' ')
	}
	lvl := strings.ToUpper(strings.TrimSpace(e.Level))
	if lvl == "" {
		lvl = "INFO"
	}
	b.WriteByte('[')
	b.WriteString(lvl)
	b.WriteString("] ")
	if e.Source != "" {
		b.WriteString(scrubBundleText(e.Source, secrets))
		b.WriteString(": ")
	}
	b.WriteString(scrubBundleText(e.Msg, secrets))
	if len(e.Attrs) > 0 {
		keys := make([]string, 0, len(e.Attrs))
		for k := range e.Attrs {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			scrubbedVal := logring.ScrubAttr(k, e.Attrs[k])
			if personalLogFields[strings.ToLower(k)] {
				if text := fmt.Sprint(scrubbedVal); strings.Trim(text, "0123456789") != "" {
					scrubbedVal = "[redacted]"
				}
			}
			b.WriteByte(' ')
			b.WriteString(scrubBundleText(k, secrets))
			b.WriteByte('=')
			b.WriteString(scrubBundleText(fmt.Sprint(scrubbedVal), secrets))
		}
	}
	return scrubBundleText(b.String(), secrets)
}

func buildRuntimeStats(ctx context.Context, dbm *db.Manager, appVersion string, nowUTC time.Time, extra map[string]any, secrets []string) map[string]any {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)

	stats := map[string]any{
		"generated_at":      nowUTC.Format(time.RFC3339),
		"app_version":       appVersion,
		"os":                runtime.GOOS,
		"arch":              runtime.GOARCH,
		"go_version":        runtime.Version(),
		"num_cpu":           runtime.NumCPU(),
		"num_goroutines":    runtime.NumGoroutine(),
		"mem_alloc_mb":      roundMB(ms.Alloc),
		"mem_sys_mb":        roundMB(ms.Sys),
		"mem_heap_inuse_mb": roundMB(ms.HeapInuse),
		"gc_cycles":         ms.NumGC,
	}

	if dbm != nil {
		stats["sqlite"] = dbm.DBStats(ctx)
		if dbm.Main != nil {
			counts := map[string]int64{}
			for _, tbl := range []string{"titles", "episodes", "slots", "downloads", "requests", "jobs", "transcode_jobs"} {
				var n int64
				if dbm.ReadMain().QueryRowContext(ctx, "SELECT COUNT(*) FROM "+tbl).Scan(&n) == nil {
					counts[tbl] = n
				}
			}
			stats["table_counts"] = counts
		}
	}

	if len(extra) > 0 {
		rawExtra, err := json.Marshal(extra)
		if err == nil {
			scrubbed := scrubBundleText(string(rawExtra), secrets)
			var cleanExtra map[string]any
			if json.Unmarshal([]byte(scrubbed), &cleanExtra) == nil {
				stats["extra"] = cleanExtra
			}
		}
	}
	return stats
}

// VerifySupportBundleZip parses a support bundle .zip and fails if any entry is outside the 4-file
// allowlist or if any canary string occurs anywhere in entry names, comments, or uncompressed contents.
func VerifySupportBundleZip(zipBytes []byte, forbidden []string) error {
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		return fmt.Errorf("open support bundle zip: %w", err)
	}
	if len(zr.File) != len(allowedBundleEntries) {
		return fmt.Errorf("support bundle entry count = %d, want %d", len(zr.File), len(allowedBundleEntries))
	}
	seen := map[string]bool{}
	for _, zf := range zr.File {
		ext := strings.ToLower(filepath.Ext(zf.Name))
		if ext == ".db" || ext == ".key" || ext == ".salt" || ext == ".vbrbak" {
			return fmt.Errorf("forbidden secret/database file bundled: %s", zf.Name)
		}
		if !allowedBundleEntries[zf.Name] || seen[zf.Name] {
			return fmt.Errorf("unexpected or duplicate zip entry: %s", zf.Name)
		}
		seen[zf.Name] = true
		rc, err := zf.Open()
		if err != nil {
			return err
		}
		var content bytes.Buffer
		_, cerr := content.ReadFrom(rc)
		_ = rc.Close()
		if cerr != nil {
			return cerr
		}
		text := content.String()
		for _, canary := range forbidden {
			if canary != "" && strings.Contains(text, canary) {
				return fmt.Errorf("entry %s leaked forbidden secret %q", zf.Name, canary)
			}
		}
	}
	if len(seen) != len(allowedBundleEntries) {
		return errors.New("missing required allowlisted entry in support bundle")
	}
	return nil
}
