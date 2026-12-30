package recovery

import (
	"context"
	"testing"
	"time"
)

func TestSweepSkipsDownloadsFailedByLocalFault(t *testing.T) {
	env := newRecoveryEnv(t)
	ctx := context.Background()
	now := time.Now().UTC()
	env.svc.now = func() time.Time { return now }

	if _, err := env.dbm.Main.ExecContext(ctx,
		"INSERT OR REPLACE INTO settings (namespace, key, value_json, updated_at) VALUES ('general', ?, 'true', ?)",
		AutoRetrySettingKey, now.Format(time.RFC3339Nano),
	); err != nil {
		t.Fatal(err)
	}

	dlID := insertDownload(ctx, env.dbm, env.movie.ID, env.movie.Slots[0].ID, "Dune.2021.1080p.WEB-DL-FIRST", "failed", now.Add(-10*time.Minute))
	if _, err := env.dbm.Main.ExecContext(ctx, "UPDATE downloads SET local_fault = 1 WHERE id = ?", dlID); err != nil {
		t.Fatalf("mark local_fault: %v", err)
	}

	rep := env.svc.Sweep(ctx)
	if !rep.Enabled || len(rep.Attempts) != 0 || env.hunt.searches != 0 {
		t.Fatalf("expected sweep to skip local_fault failure, got rep=%+v searches=%d", rep, env.hunt.searches)
	}
}
