package backup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// SetAsideDamagedDatabase moves a database file that fails SQLite's quick_check (together with its
// -wal/-shm/-journal files) into backupsDir, so a restore can start from a clean file. A missing or
// healthy file is left alone and "" is returned. Nothing is deleted.
func SetAsideDamagedDatabase(dbPath, backupsDir string) (string, error) {
	if _, err := os.Stat(dbPath); errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if sqliteFileHealthy(dbPath) == nil {
		return "", nil
	}
	if err := os.MkdirAll(backupsDir, 0o700); err != nil {
		return "", err
	}
	dest := filepath.Join(backupsDir, fmt.Sprintf("damaged_%s_%s_%s", time.Now().UTC().Format("20060102_150405"), randomHex(3), filepath.Base(dbPath)))
	var movedSide []string
	rollbackSide := func() error {
		var errs []error
		for i := len(movedSide) - 1; i >= 0; i-- {
			sfx := movedSide[i]
			if rerr := moveFileReplacing(dest+sfx, dbPath+sfx); rerr != nil {
				errs = append(errs, fmt.Errorf("put back %s from %s: %w", dbPath+sfx, dest+sfx, rerr))
			}
		}
		return errors.Join(errs...)
	}
	for _, sfx := range []string{"-wal", "-shm", "-journal"} {
		if _, err := os.Stat(dbPath + sfx); err == nil {
			if err := moveFileReplacing(dbPath+sfx, dest+sfx); err != nil {
				if rbErr := rollbackSide(); rbErr != nil {
					return "", fmt.Errorf("set aside %s: %w (rollback failed: %v)", dbPath+sfx, err, rbErr)
				}
				return "", fmt.Errorf("set aside %s: %w", dbPath+sfx, err)
			}
			movedSide = append(movedSide, sfx)
		}
	}
	if err := moveFileReplacing(dbPath, dest); err != nil {
		if rbErr := rollbackSide(); rbErr != nil {
			return "", fmt.Errorf("set aside damaged database %s: %w (rollback of side files failed: %v)", dbPath, err, rbErr)
		}
		return "", fmt.Errorf("set aside damaged database %s: %w", dbPath, err)
	}
	if err := syncDirHook(filepath.Dir(dbPath)); err != nil {
		return dest, fmt.Errorf("sync directory after setting aside %s: %w", dbPath, err)
	}
	return dest, nil
}

// PutBackDatabase undoes SetAsideDamagedDatabase when the restore could not go ahead.
func PutBackDatabase(asidePath, dbPath string) error {
	if asidePath == "" {
		return nil
	}
	for _, sfx := range []string{"-wal", "-shm", "-journal"} {
		_ = os.Remove(dbPath + sfx)
	}
	if err := moveFileReplacing(asidePath, dbPath); err != nil {
		return err
	}
	var errs []error
	for _, sfx := range []string{"-wal", "-shm", "-journal"} {
		if _, err := os.Stat(asidePath + sfx); err == nil {
			if err := moveFileReplacing(asidePath+sfx, dbPath+sfx); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}
