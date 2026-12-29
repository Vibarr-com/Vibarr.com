package auth_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/vibarr/vibarr/internal/auth"
	"github.com/vibarr/vibarr/internal/db"
)

// Two browser tabs (or a double click) can submit the first-run account form at the same moment.
// Exactly one owner may come out of it; every other attempt must get ErrSetupAlreadyDone.
func TestCreateOwnerConcurrentSubmitsMakeOneOwner(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "vibarr.db"), filepath.Join(dir, "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbm.Close()
	svc := auth.NewService(dbm, 168)
	ctx := context.Background()

	const n = 8
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = svc.CreateOwner(ctx, fmt.Sprintf("owner%d", i), "OwnerPass123!")
		}(i)
	}
	wg.Wait()

	created := 0
	for _, err := range errs {
		switch {
		case err == nil:
			created++
		case !errors.Is(err, auth.ErrSetupAlreadyDone):
			t.Fatalf("unexpected error: %v", err)
		}
	}
	var users int
	if err := dbm.Main.QueryRowContext(ctx, "SELECT COUNT(*) FROM users").Scan(&users); err != nil {
		t.Fatal(err)
	}
	if created != 1 || users != 1 {
		t.Fatalf("want exactly one owner, created=%d users=%d", created, users)
	}
}
