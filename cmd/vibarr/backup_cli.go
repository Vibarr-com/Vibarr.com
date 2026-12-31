package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/vibarr/vibarr/internal/backup"
	"github.com/vibarr/vibarr/internal/config"
	"github.com/vibarr/vibarr/internal/db"
)

// runBackupCLI provides offline disaster-recovery commands ("vibarr backup verify|restore") so an
// administrator can verify or restore a .vbrbak archive even when the web server cannot boot.
func runBackupCLI(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "Usage: vibarr backup <verify|restore> --file <archive.vbrbak> [--config-dir <dir>] [--passphrase-env VIBARR_BACKUP_PASSPHRASE]")
		return 2
	}
	sub := strings.ToLower(strings.TrimSpace(args[0]))
	fs := flag.NewFlagSet("backup "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	filePath := fs.String("file", "", "Path to .vbrbak encrypted archive")
	configDirFlag := fs.String("config-dir", "", "Config/DB directory (overrides VIBARR_CONFIG_DIR)")
	passEnv := fs.String("passphrase-env", "VIBARR_BACKUP_PASSPHRASE", "Environment variable holding the archive passphrase")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if strings.TrimSpace(*filePath) == "" {
		fmt.Fprintln(stderr, "error: --file is required")
		return 2
	}
	pass := os.Getenv(*passEnv)
	if strings.TrimSpace(pass) == "" {
		fmt.Fprintf(stderr, "error: passphrase environment variable %s is empty\n", *passEnv)
		return 2
	}

	f, err := os.Open(*filePath)
	if err != nil {
		fmt.Fprintf(stderr, "error: open archive: %v\n", err)
		return 1
	}
	defer f.Close()

	ctx := context.Background()
	switch sub {
	case "verify":
		tmpDir, err := os.MkdirTemp("", "vibarr-vfy-*")
		if err != nil {
			fmt.Fprintf(stderr, "error: create temp dir: %v\n", err)
			return 1
		}
		defer os.RemoveAll(tmpDir)
		rep, err := backup.VerifyArchive(ctx, f, tmpDir, pass)
		if err != nil {
			fmt.Fprintf(stderr, "verify failed (%s): %v\n", backup.ErrorCode(err), err)
			return 1
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
		return 0

	case "restore":
		cfg, err := config.Load("", 0, *configDirFlag)
		if err != nil {
			fmt.Fprintf(stderr, "error: config: %v\n", err)
			return 1
		}
		release, err := db.LockConfigDir(cfg.ConfigDir)
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		defer release()
		if rec, err := backup.ReconcileInterruptedRestore(cfg.ConfigDir); err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		} else if rec.Found {
			fmt.Fprintf(stderr, "finished an interrupted restore first (%s): %s\n", rec.Action, rec.Detail)
		}
		dbm, setAside, undo, err := openForOfflineRestore(cfg, stderr)
		if err != nil {
			fmt.Fprintf(stderr, "error: open database in %s: %v\n", filepath.Clean(cfg.ConfigDir), err)
			return 1
		}
		for _, p := range setAside {
			fmt.Fprintf(stderr, "damaged database file set aside as %s\n", p)
		}

		res, err := backup.Restore(ctx, dbm, f, backup.RestoreOptions{
			BackupsDir: cfg.BackupsDir(),
			ConfigDir:  cfg.ConfigDir,
			MainDBPath: cfg.MainDBPath(),
			Passphrase: pass,
		})
		_ = dbm.Close()
		if err != nil {
			// Put damaged files back so normal startup recovery still sees them, unless a journal
			// still has to finish this restore.
			if !backup.JournalPresent(cfg.ConfigDir) {
				undo()
			}
			fmt.Fprintf(stderr, "restore failed (%s): %v\n", backup.ErrorCode(err), err)
			return 1
		}
		restoreConfigDirOwnership(cfg.ConfigDir, stderr)
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(res)
		return 0

	default:
		fmt.Fprintf(stderr, "unknown backup subcommand %q (expected verify or restore)\n", sub)
		return 2
	}
}

// openForOfflineRestore opens the config folder's databases. When they cannot be opened because a
// database file is damaged, the damaged file is set aside and a clean one is created, so an archive
// can still be restored over a database that no longer opens. undo puts set-aside files back.
func openForOfflineRestore(cfg *config.Config, stderr io.Writer) (dbm *db.Manager, setAside []string, undo func(), err error) {
	undo = func() {}
	dbm, err = db.OpenWithBackupsDir(cfg.MainDBPath(), cfg.ActivityDBPath(), cfg.BackupsDir())
	if err == nil {
		return dbm, nil, undo, nil
	}
	if errors.Is(err, db.ErrDatabaseNewer) || !db.LooksCorruptDB(err) {
		return nil, nil, undo, err
	}
	type moved struct{ aside, orig string }
	var done []moved
	putBack := func() {
		for _, m := range done {
			if perr := backup.PutBackDatabase(m.aside, m.orig); perr != nil {
				fmt.Fprintf(stderr, "warning: could not put %s back: %v\n", m.aside, perr)
			}
		}
	}
	for _, p := range []string{cfg.MainDBPath(), cfg.ActivityDBPath()} {
		aside, serr := backup.SetAsideDamagedDatabase(p, cfg.BackupsDir())
		if serr != nil {
			putBack()
			return nil, nil, undo, fmt.Errorf("%v (and setting the damaged file aside failed: %w)", err, serr)
		}
		if aside != "" {
			done = append(done, moved{aside, p})
			setAside = append(setAside, aside)
		}
	}
	if len(done) == 0 {
		return nil, nil, undo, err
	}
	dbm, err2 := db.OpenWithBackupsDir(cfg.MainDBPath(), cfg.ActivityDBPath(), cfg.BackupsDir())
	if err2 != nil {
		putBack()
		return nil, nil, undo, err2
	}
	return dbm, setAside, putBack, nil
}
