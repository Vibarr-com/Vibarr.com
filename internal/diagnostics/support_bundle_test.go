package diagnostics_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/diagnostics"
	"github.com/vibarr/vibarr/internal/logring"
)

func TestSupportBundleCanaryZeroSecretLeak(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "Users", "canaryowner", "config")
	backupsDir := filepath.Join(configDir, "backups")
	logsDir := filepath.Join(configDir, "logs")
	stagingDir := filepath.Join(root, "home", "canaryadmin", "staging")
	mediaDir := filepath.Join(root, "home", "canaryadmin", "media")
	for _, d := range []string{configDir, backupsDir, logsDir, stagingDir, mediaDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	// Place sensitive files in configDir & backupsDir that MUST NEVER enter the zip.
	fakeSalt := "deadbeefcafebabe0123456789abcdef"
	if err := os.WriteFile(filepath.Join(configDir, ".vibarr.salt"), []byte(fakeSalt+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(backupsDir, "vibarr_auto_20260701.vbrbak"), []byte("VBRBAK01SECRETBACKUP"), 0o600); err != nil {
		t.Fatal(err)
	}

	dbm, err := db.Open(filepath.Join(configDir, "vibarr.db"), filepath.Join(configDir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	keyFileBytes, err := os.ReadFile(filepath.Join(configDir, ".vibarr.key"))
	if err != nil {
		t.Fatalf("read generated .vibarr.key: %v", err)
	}
	vaultKeyHex := strings.TrimSpace(string(keyFileBytes))

	// Define distinct canary secrets across every source in the system.
	canaries := map[string]string{
		"tmdb_key":          "CANARY_TMDB_KEY_9911223344",
		"smtp_pass":         "CANARY_SMTP_PASS_55667788",
		"gluetun_key":       "CANARY_GLUETUN_KEY_AABBCCDD",
		"sink_token":        "CANARY_LOKI_BEARER_EEFF0011",
		"sink_url_tok":      "CANARY_INGEST_PATH_TOKEN_12345678",
		"exchange_hmac":     "CANARY_EXCHANGE_HMAC_77889900",
		"mirror_pass":       "CANARY_MIRROR_PASSPHRASE_445566",
		"indexer_key":       "CANARY_INDEXER_APIKEY_314159",
		"indexer_host_tok":  "CANARY_IDX_USERINFO_TOK_271828",
		"nntp_pass":         "CANARY_NNTP_SECRET_161803",
		"nntp_user":         "CANARY_NNTP_USER_141421",
		"user_pass_hash":    "$2a$12$CANARYBCRYPTHASH998877665544332211",
		"user_totp":         "JBSWY3DPEHPK3PXP_CANARYTOTP",
		"session_hash":      "CANARY_SESSION_HASH_ABCDEF987654",
		"apikey_hash":       "CANARY_APIKEY_HASH_112233445566",
		"webhook_tok":       "CANARY_WEBHOOK_DISCORD_TOKEN_99001122",
		"iptv_pass":         "CANARY_IPTV_XTREAM_PASS_774411",
		"iptv_stream_tok":   "CANARY_IPTV_STREAM_CRED_885522",
		"peer_token":        "CANARY_PEER_OUTBOUND_TOK_663300",
		"jwt":               "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiJDQU5BUllfSldUX1BBWUxPQUQiLCJyb2xlIjoib3duZXIifQ.CANARY_JWT_SIGNATURE_XYZ987",
		"wg_priv":           "cGFzc3dvcmRDQU5BUllXSVJFR1VBUkRQUklWQVRFMTI=",
		"wg_psk":            "YWFhYWFhYWFhQ0FOQVJZV0lSRUdVQVJEUFNLMjM0NTU=",
		"aws_akid":          "AKIA" + "CANARYAWSKEY1234",
		"url_token_only":    "CANARY_GIT_PAT_TOKEN_ONLY_USERINFO",
		"pem_body":          "MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC_CANARY_PEM_BODY",
		"mac_home_user":     "/" + "Users/canarymacuser/",
		"linux_home_user":   "/home/canarylinuxuser/",
		"extra_setup_token": "CANARY_RUNTIME_SETUP_TOKEN_90909090",
		"vault_key_hex":     vaultKeyHex,
		"vault_dek_b64":     dbm.ExportVaultKeyForBackup(),
		"vault_salt_hex":    fakeSalt,
	}

	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339)

	// Plant vault settings and table secrets in SQLite.
	err = dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		putSetting := func(ns, key, aad, plain string) error {
			val := plain
			if aad != "" {
				val = dbm.EncryptSecret(aad, plain)
			}
			jb, _ := json.Marshal(val)
			_, e := tx.ExecContext(ctx,
				"INSERT INTO settings (namespace, key, value_json, updated_at) VALUES (?, ?, ?, ?)",
				ns, key, string(jb), now,
			)
			return e
		}
		if err := putSetting("metadata", "tmdb_api_key", "metadata.tmdb_api_key", canaries["tmdb_key"]); err != nil {
			return err
		}
		if err := putSetting("email", "password", "email.password", canaries["smtp_pass"]); err != nil {
			return err
		}
		if err := putSetting("vpn", "gluetun_api_key", "vpn.gluetun_api_key", canaries["gluetun_key"]); err != nil {
			return err
		}
		if err := putSetting("logging", "sink_target", "logging.sink_target", "https://logs.example.org/ingest/"+canaries["sink_url_tok"]); err != nil {
			return err
		}
		if err := putSetting("logging", "sink_token", "logging.sink_token", canaries["sink_token"]); err != nil {
			return err
		}
		if err := putSetting("exchange", "item_hmac_key", "exchange.item_hmac_key", canaries["exchange_hmac"]); err != nil {
			return err
		}
		if err := putSetting("backup", "mirror_passphrase", "backup.mirror_passphrase", canaries["mirror_pass"]); err != nil {
			return err
		}
		if err := putSetting("general", "instance_name", "", "Home Theater ("+canaries["mac_home_user"]+"media)"); err != nil {
			return err
		}

		if _, err := tx.ExecContext(ctx,
			"INSERT INTO indexers (name, protocol, base_url, api_key, enabled, created_at, updated_at) VALUES ('Idx1', 'newznab', ?, ?, 1, ?, ?)",
			"https://"+canaries["indexer_host_tok"]+"@idx.example.org/api",
			dbm.EncryptSecret("indexers.api_key", canaries["indexer_key"]),
			now, now,
		); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO download_clients (name, kind, base_url, username, secret, category, enabled, created_at, updated_at) VALUES ('Usenet1', 'vibarr_usenet', 'nntps://news.example.org:563', ?, ?, 'movies', 1, ?, ?)",
			canaries["nntp_user"],
			dbm.EncryptSecret("download_clients.secret", canaries["nntp_pass"]),
			now, now,
		); err != nil {
			return err
		}
		var uid int64
		if err := tx.QueryRowContext(ctx,
			"INSERT INTO users (username, password_hash, role, totp_enabled, totp_secret, created_at) VALUES ('owner', ?, 'owner', 1, ?, ?) RETURNING id",
			canaries["user_pass_hash"],
			dbm.EncryptSecret("users.totp_secret", canaries["user_totp"]),
			now,
		).Scan(&uid); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO sessions (token_hash, user_id, expires_at, created_at) VALUES (?, ?, ?, ?)",
			canaries["session_hash"], uid, now, now,
		); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO api_keys (name, prefix, key_hash, user_id, scopes, created_at) VALUES ('ci', 'vbr_1234', ?, ?, 'admin', ?)",
			canaries["apikey_hash"], uid, now,
		); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO webhooks (name, kind, url, events_csv, enabled, created_at, updated_at) VALUES ('Hook1', 'discord', ?, '*', 1, ?, ?)",
			dbm.EncryptSecret("webhooks.url", "https://discord.com/api/webhooks/123456/"+canaries["webhook_tok"]),
			now, now,
		); err != nil {
			return err
		}
		var plID int64
		if err := tx.QueryRowContext(ctx,
			"INSERT INTO iptv_playlists (name, url, enabled, created_at, updated_at) VALUES ('TV1', ?, 1, ?, ?) RETURNING id",
			dbm.EncryptSecret("iptv.source_url", "http://tv.example.org/get.php?username=u1&password="+canaries["iptv_pass"]),
			now, now,
		).Scan(&plID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO iptv_channels (playlist_id, name, stream_url, enabled, updated_at) VALUES (?, 'Ch1', ?, 1, ?)",
			plID,
			dbm.EncryptSecret("iptv.stream_url", "http://tv.example.org/live/u1/"+canaries["iptv_stream_tok"]+"/101.ts"),
			now,
		); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO exchange_peers (peer_uuid, name, base_url, outbound_token, inbound_token_hash, created_at, updated_at) VALUES ('peer-uuid-1', 'Peer1', 'https://peer.example.org', ?, 'h', ?, ?)",
			dbm.EncryptSecret("exchange_peers.outbound_token", canaries["peer_token"]),
			now, now,
		); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed database canaries: %v", err)
	}

	// Write a pre-existing un-scrubbed rotated log file (vibarr.log.1) containing raw secrets, JWT,
	// PEM block, WireGuard keys, AWS key, token-only URL userinfo, and macOS/Linux home folders.
	rawRotatedLog := strings.Join([]string{
		"2026-07-01T00:00:01Z auth header jwt=" + canaries["jwt"],
		"2026-07-01T00:00:02Z wg config: PrivateKey = " + canaries["wg_priv"] + " PresharedKey = " + canaries["wg_psk"],
		"2026-07-01T00:00:03Z s3 upload key=" + canaries["aws_akid"],
		"2026-07-01T00:00:04Z feed fetch https://" + canaries["url_token_only"] + "@feeds.example.org/list.xml failed",
		"2026-07-01T00:00:05Z key dump -----BEGIN RSA " + "PRIVATE KEY-----\n" + canaries["pem_body"] + "\n-----END RSA " + "PRIVATE KEY-----",
		"2026-07-01T00:00:06Z path check " + canaries["mac_home_user"] + "Movies and " + canaries["linux_home_user"] + "Downloads",
		"2026-07-01T00:00:07Z raw db secret leak " + canaries["mirror_pass"] + " and " + canaries["tmdb_key"],
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(logsDir, "vibarr.log.1"), []byte(rawRotatedLog), 0o600); err != nil {
		t.Fatal(err)
	}

	// Also push entries into the live in-memory logring.Ring.
	ring := logring.New(64)
	ring.Append(
		"error",
		"api",
		"upstream token "+canaries["jwt"]+" at "+canaries["mac_home_user"]+"config and https://"+canaries["url_token_only"]+"@api.example.org",
		map[string]any{
			"PrivateKey": canaries["wg_priv"],
			"aws":        canaries["aws_akid"],
			"raw_pass":   canaries["nntp_pass"],
		},
	)

	opts := diagnostics.SupportBundleOptions{
		AppVersion: "1.2.3-test",
		Doctor: diagnostics.DoctorOptions{
			ConfigDir:  configDir,
			StagingDir: stagingDir,
			MediaDir:   mediaDir,
			ExtraChecks: []diagnostics.CheckResult{
				{
					Name:   "Mirror Mount",
					Status: "error",
					Detail: "failed opening " + canaries["mac_home_user"] + "mount with key " + canaries["mirror_pass"],
				},
			},
		},
		LogRing:      ring,
		LogDir:       logsDir,
		ExtraSecrets: []string{canaries["extra_setup_token"]},
		ExtraRuntimeStats: map[string]any{
			"note": "checked /home/canarylinuxuser/runtime and token " + canaries["extra_setup_token"],
		},
	}

	zipBytes, preview, err := diagnostics.BuildSupportBundle(ctx, dbm, opts)
	if err != nil {
		t.Fatalf("BuildSupportBundle: %v", err)
	}

	// Assemble every forbidden string (including URL-escaped forms and key filenames).
	var forbidden []string
	for name, val := range canaries {
		if val == "" {
			t.Fatalf("empty canary %s", name)
		}
		forbidden = append(forbidden, val)
		if esc := url.QueryEscape(val); esc != val {
			forbidden = append(forbidden, esc)
		}
	}
	forbidden = append(forbidden, "VBRBAK01SECRETBACKUP", "canaryowner", "canaryadmin", "canarymacuser", "canarylinuxuser")

	if err := diagnostics.VerifySupportBundleZip(zipBytes, forbidden); err != nil {
		t.Fatalf("VerifySupportBundleZip failed: %v", err)
	}

	// Also assert zero occurrences anywhere in the JSON-serialized on-screen preview!
	previewRaw, err := json.Marshal(preview)
	if err != nil {
		t.Fatal(err)
	}
	previewStr := string(previewRaw)
	for _, secret := range forbidden {
		if strings.Contains(previewStr, secret) {
			t.Fatalf("on-screen preview JSON leaked canary %q", secret)
		}
	}

	// Verify has_* booleans are populated accurately in settings_redacted.
	creds, ok := preview.SettingsRedacted["credentials"].(map[string]any)
	if !ok {
		t.Fatalf("missing credentials map in settings_redacted: %+v", preview.SettingsRedacted)
	}
	for _, flag := range []string{
		"has_tmdb_api_key",
		"has_email_password",
		"has_gluetun_api_key",
		"has_logging_sink_target",
		"has_logging_sink_token",
		"has_exchange_item_hmac_key",
		"has_backup_mirror_passphrase",
	} {
		if creds[flag] != true {
			t.Fatalf("expected credentials[%s] == true, got %v", flag, creds[flag])
		}
	}
}

func TestScrubStringNewPatternsAndIdempotence(t *testing.T) {
	cases := []struct {
		name   string
		input  string
		canary string
	}{
		{"bare jwt", "auth failed: eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NSJ9.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c", "SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c"},
		{"pem private key", "loaded -----BEGIN " + "PRIVATE KEY-----\nMIIBVgIBADANBgkqhkiG9w0BAQEFAASCAT8=\n-----END " + "PRIVATE KEY----- ok", "MIIBVgIBADANBgkqhkiG9w0BAQEFAASCAT8="},
		{"wireguard private key", "PrivateKey = yAnz5TF+lXXJte14tji3zlMNq+hd2rYUIgJBgB3fBmk=", "yAnz5TF+lXXJte14tji3zlMNq+hd2rYUIgJBgB3fBmk="},
		{"wireguard preshared key", "PresharedKey = IIW7179L3+d8a/1fP8x2vN9k3zL7mR4qT6wY8uI0oP2=", "IIW7179L3+d8a/1fP8x2vN9k3zL7mR4qT6wY8uI0oP2="},
		{"aws access key", "credential AKIA" + "IOSFODNN7CANARY1 rejected", "AKIA" + "IOSFODNN7CANARY1"},
		{"url token userinfo https", "GET https://ghp_secretTokenValue99@api.example.com/repos 401", "ghp_secretTokenValue99"},
		{"url token userinfo http", "GET http://feedSecretToken88@feeds.example.com/rss 403", "feedSecretToken88"},
		{"macos home path", "open /" + "Users/jdoe/Movies/Film.mkv: permission denied", "/" + "Users/jdoe/"},
		{"linux home path", "open /home/sysop/.config/vibarr/vibarr.db: locked", "/home/sysop/"},
	}
	for _, tc := range cases {
		once := logring.ScrubString(tc.input)
		if strings.Contains(once, tc.canary) {
			t.Fatalf("%s: ScrubString leaked %q in %q", tc.name, tc.canary, once)
		}
		twice := logring.ScrubString(once)
		if twice != once {
			t.Fatalf("%s: ScrubString not idempotent:\n once:  %s\n twice: %s", tc.name, once, twice)
		}
	}
}
