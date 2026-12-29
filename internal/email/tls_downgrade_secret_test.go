package email

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func TestUpdateConfigClearsSMTPPasswordOnTLSDowngrade(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	svc := NewService(dbm, nil)
	host := "127.0.0.1"
	port := 587
	tlsMode := TLSModeStartTLS
	user := "mailer"
	pass := "smtp-tls-secret"
	from := "vibarr@example.com"
	if _, err := svc.SaveConfig(ctx, ConfigPatch{
		Host:        &host,
		Port:        &port,
		TLSMode:     &tlsMode,
		Username:    &user,
		Password:    &pass,
		FromAddress: &from,
	}); err != nil {
		t.Fatalf("seed smtp config: %v", err)
	}

	// Downgrading STARTTLS -> plain without supplying a replacement password must clear the stored password.
	plain := TLSModePlain
	view, err := svc.SaveConfig(ctx, ConfigPatch{TLSMode: &plain})
	if err != nil {
		t.Fatalf("SaveConfig tls downgrade: %v", err)
	}
	if view.HasPassword {
		t.Fatal("expected SMTP password cleared on STARTTLS -> plain downgrade")
	}
	if cfg := svc.loadStored(ctx); cfg.Password != "" {
		t.Fatalf("expected stored SMTP password cleared, got %q", cfg.Password)
	}
}
