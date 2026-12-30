package main

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vibarr/vibarr/internal/db"
)

func openDataRootTestDB(t *testing.T) *db.Manager {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbm.Close() })
	return dbm
}

func addTestOwner(t *testing.T, dbm *db.Manager) {
	t.Helper()
	if _, err := dbm.Main.Exec("INSERT INTO users (username, password_hash, role, created_at) VALUES ('owner', 'x', 'owner', '2026-01-01T00:00:00Z')"); err != nil {
		t.Fatal(err)
	}
}

func TestNewInstallWithChosenConfigFolderKeepsDataBesideIt(t *testing.T) {
	ctx := context.Background()
	dbm := openDataRootTestDB(t)
	beside, err := dataFolderBesideConfig(ctx, dbm, true, false)
	if err != nil || !beside {
		t.Fatalf("new install with a chosen config folder: beside=%v err=%v, want true", beside, err)
	}
	addTestOwner(t, dbm)
	if beside, err = dataFolderBesideConfig(ctx, dbm, true, false); err != nil || !beside {
		t.Fatalf("the choice must stick after setup: beside=%v err=%v", beside, err)
	}
	if beside, err = dataFolderBesideConfig(ctx, dbm, false, false); err != nil || !beside {
		t.Fatalf("the choice must stick when the folder is found another way: beside=%v err=%v", beside, err)
	}
}

func TestExistingInstallKeepsItsDataFolder(t *testing.T) {
	ctx := context.Background()
	dbm := openDataRootTestDB(t)
	addTestOwner(t, dbm)
	beside, err := dataFolderBesideConfig(ctx, dbm, true, false)
	if err != nil || beside {
		t.Fatalf("an install already in use must keep the home folder default: beside=%v err=%v", beside, err)
	}
}

func TestDefaultConfigFolderAndContainerKeepHomeOrDataVolume(t *testing.T) {
	ctx := context.Background()
	if beside, err := dataFolderBesideConfig(ctx, openDataRootTestDB(t), false, false); err != nil || beside {
		t.Fatalf("default config folder: beside=%v err=%v, want false", beside, err)
	}
	if beside, err := dataFolderBesideConfig(ctx, openDataRootTestDB(t), true, true); err != nil || beside {
		t.Fatalf("container data volume: beside=%v err=%v, want false", beside, err)
	}
}
