package diagnostics_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/diagnostics"
	"github.com/vibarr/vibarr/internal/logring"
)

// insertFilled inserts one row, giving every other required column a plain filler value.
func insertFilled(ctx context.Context, tx *sql.Tx, table string, vals map[string]any) error {
	rows, err := tx.QueryContext(ctx, `SELECT name, type, "notnull", dflt_value IS NOT NULL, pk FROM pragma_table_info(?)`, table)
	if err != nil {
		return err
	}
	var cols []string
	var args []any
	for rows.Next() {
		var name, typ string
		var notNull, hasDefault, pk int
		if err := rows.Scan(&name, &typ, &notNull, &hasDefault, &pk); err != nil {
			_ = rows.Close()
			return err
		}
		if v, ok := vals[name]; ok {
			cols = append(cols, name)
			args = append(args, v)
			continue
		}
		if notNull == 0 || hasDefault != 0 || pk != 0 {
			continue
		}
		cols = append(cols, name)
		if strings.Contains(strings.ToUpper(typ), "INT") {
			args = append(args, 1)
		} else {
			args = append(args, "filler")
		}
	}
	_ = rows.Close()
	if len(cols) == 0 {
		return fmt.Errorf("table %s has no columns", table)
	}
	q := "INSERT INTO " + table + " (" + strings.Join(cols, ", ") + ") VALUES (?" + strings.Repeat(", ?", len(cols)-1) + ")"
	if _, err := tx.ExecContext(ctx, q, args...); err != nil {
		return fmt.Errorf("%s: %w", table, err)
	}
	return nil
}

func TestSupportBundleMasksEveryStoredSecretSeenInLogs(t *testing.T) {
	configDir := t.TempDir()
	dbm, err := db.Open(filepath.Join(configDir, "vibarr.db"), filepath.Join(configDir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339)
	markers := map[string]string{}
	mark := func(name string) string {
		m := "MRK" + strings.ToUpper(name) + "7731"
		markers[name] = m
		return m
	}

	markAs := func(name, format string) string {
		markers[name] = fmt.Sprintf(format, mark(name))
		return markers[name]
	}

	type row struct {
		table string
		vals  map[string]any
	}
	tableRows := []row{
		{"users", map[string]any{"username": mark("username"), "email": markAs("usermail", "%s@example.org"), "role": "member",
			"recovery_key_hash": mark("recoveryhash"), "pin_hash": mark("pinhash"), "password_hash": mark("pwhash")}},
		{"import_lists", map[string]any{"name": "Shared list", "url": dbm.EncryptSecret("import_lists.url", "https://lists.example.org/feed/"+mark("importlist"))}},
		{"import_lists", map[string]any{"name": "Plain list", "url": "https://lists.example.org/plain/" + mark("importplain")}},
		{"exchange_peers", map[string]any{"peer_uuid": "peer-1", "base_url": "https://" + markAs("peerhost", "%s.example.org"),
			"pending_mutual_url": "https://" + markAs("mutualhost", "%s.example.org") + "/link", "inbound_token_hash": mark("inboundhash")}},
		{"exchange_passes", map[string]any{"token_hash": mark("passhash"), "verification_code": mark("passcode"), "server_url": "https://" + markAs("passhost", "%s.example.org") + ":8443"}},
		{"iptv_export_tokens", map[string]any{"token_hash": mark("exporthash")}},
		{"user_invites", map[string]any{"code_hash": mark("invitehash"), "email": markAs("invitemail", "%s@example.org")}},
		{"watch_devices", map[string]any{"user_id": 1, "token_hash": mark("devicehash"), "last_ip": "203.0.113.77"}},
		{"watch_pair_codes", map[string]any{"code_hash": mark("pairhash"), "display_code": mark("paircode")}},
		{"iptv_playlists", map[string]any{"name": "Provider", "url": dbm.EncryptSecret("iptv.source_url", "http://tv.example.org/get.php?username="+mark("tvlogin")+"&password="+mark("tvpass"))}},
	}
	markers["device_ip"] = "203.0.113.77"

	settings := map[string]any{
		"security.cast_token_hmac_key": dbm.EncryptSecret("security.cast_token_hmac_key", mark("casthmac")),
		"auth.household_secret":        dbm.EncryptSecret("auth.household_secret", mark("household")),
		"supporter.config":             map[string]any{"enabled": true, "webhook_secret_sealed": dbm.EncryptSecret("supporter.webhook_secret", mark("supporterhook"))},
		"native_torrent.config":        map[string]any{"proxy": map[string]any{"proxy_password": mark("proxypass")}},
		"backup.mirror_config":         map[string]any{"enabled": true, "target_dir": markAs("mirrortarget", "/mnt/%s/copies"), "keep_last": 3},
		"updates.state":                map[string]any{"install_token": mark("updatestate")},
	}

	err = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		for _, r := range tableRows {
			if err := insertFilled(ctx, tx, r.table, r.vals); err != nil {
				return err
			}
		}
		for nsKey, val := range settings {
			ns, key, _ := strings.Cut(nsKey, ".")
			jb, _ := json.Marshal(val)
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES (?, ?, ?, ?)", ns, key, string(jb), now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("plant markers: %v", err)
	}

	// Every marker shows up in a log line with no hint word beside it.
	ring := logring.New(256)
	for name, m := range markers {
		ring.Append("warn", "worker", "retry "+name+" after failure near "+m+" (attempt 2)", nil)
	}

	zipBytes, preview, err := diagnostics.BuildSupportBundle(ctx, dbm, diagnostics.SupportBundleOptions{
		AppVersion: "test",
		Doctor:     diagnostics.DoctorOptions{ConfigDir: configDir},
		LogRing:    ring,
		LogDir:     filepath.Join(configDir, "logs"),
	})
	if err != nil {
		t.Fatalf("BuildSupportBundle: %v", err)
	}
	previewJSON, _ := json.Marshal(preview)
	for name, m := range markers {
		if err := diagnostics.VerifySupportBundleZip(zipBytes, []string{m}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if strings.Contains(string(previewJSON), m) {
			t.Errorf("%s: preview shows %q", name, m)
		}
	}
}
