package auth_test

import (
	"context"
	"database/sql"
	"sync"
	"testing"
	"time"
)

// The API key list tells the owner when each key was last used, so a forgotten or stolen key stands out.
func TestAPIKeyUseIsRecorded(t *testing.T) {
	svc, _, _ := newRevokeTestService(t)
	ctx := context.Background()
	owner, err := svc.CreateOwner(ctx, "owner", "OriginalPass123!")
	if err != nil {
		t.Fatal(err)
	}
	_, key, err := svc.CreateAPIKey(ctx, owner.ID, "agent", []string{"read"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.CreateAPIKey(ctx, owner.ID, "unused", []string{"read"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.VerifyAPIKey(ctx, key); err != nil {
		t.Fatal(err)
	}
	keys, err := svc.ListAPIKeys(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range keys {
		switch k.Name {
		case "agent":
			if k.LastUsedAt == "" {
				t.Error("a key that was just used shows no last use")
			}
		case "unused":
			if k.LastUsedAt != "" {
				t.Errorf("a key that was never used shows a last use: %q", k.LastUsedAt)
			}
		}
	}
}

// Signing in with an API key never waits for another write to the database (a long import, a
// restore): the last-use stamp is skipped then and written on a later request.
func TestAPIKeyCheckDoesNotWaitForOtherWrites(t *testing.T) {
	svc, _, dbm := newRevokeTestService(t)
	ctx := context.Background()
	owner, err := svc.CreateOwner(ctx, "owner", "OriginalPass123!")
	if err != nil {
		t.Fatal(err)
	}
	_, key, err := svc.CreateAPIKey(ctx, owner.ID, "agent", []string{"read"})
	if err != nil {
		t.Fatal(err)
	}
	holding, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	go func() {
		_ = dbm.WriteMain(ctx, func(*sql.Tx) error {
			close(holding)
			<-release
			return nil
		})
	}()
	<-holding
	time.AfterFunc(3*time.Second, letGo)
	start := time.Now()
	_, verr := svc.VerifyAPIKey(ctx, key)
	took := time.Since(start)
	letGo()
	if verr != nil {
		t.Fatal(verr)
	}
	if took > time.Second {
		t.Fatalf("API key check waited %s for another write", took.Round(time.Millisecond))
	}
}
