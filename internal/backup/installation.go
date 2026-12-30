package backup

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

const (
	installationNamespace = "system"
	installationKey       = "installation_id"
)

var uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func newUUIDv4() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

func readInstallationID(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) string {
	var raw string
	if err := q.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE namespace = ? AND key = ?", installationNamespace, installationKey).Scan(&raw); err != nil {
		return ""
	}
	var id string
	if json.Unmarshal([]byte(raw), &id) != nil || !uuidRe.MatchString(id) {
		return ""
	}
	return id
}

// EnsureInstallationID returns this installation's stable random identity, creating it once.
func EnsureInstallationID(ctx context.Context, dbm *db.Manager) (string, error) {
	if dbm == nil || dbm.Main == nil {
		return "", errors.New("database is not open")
	}
	if id := readInstallationID(ctx, dbm.Main); id != "" {
		return id, nil
	}
	var id string
	err := dbm.WriteMain(ctx, func(tx *sql.Tx) error {
		if id = readInstallationID(ctx, tx); id != "" {
			return nil
		}
		fresh, err := newUUIDv4()
		if err != nil {
			return err
		}
		raw, _ := json.Marshal(fresh)
		if _, err := tx.ExecContext(ctx, `INSERT INTO settings (namespace, key, value_json, updated_at) VALUES (?, ?, ?, ?)
			ON CONFLICT(namespace, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
			installationNamespace, installationKey, string(raw), time.Now().UTC().Format(time.RFC3339)); err != nil {
			return err
		}
		id = fresh
		return nil
	})
	if err != nil {
		return "", err
	}
	return id, nil
}
