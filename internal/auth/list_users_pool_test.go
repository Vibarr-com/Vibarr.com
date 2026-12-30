package auth

import (
	"context"
	"testing"
	"time"
)

// The people list must not keep the write connection while it waits for a read connection.
func TestListUsersReadsTheGraceDaysBeforeTheList(t *testing.T) {
	f := newPasskeyFixture(t)
	busy := false
	f.svc.SetDefaultGraceDaysProvider(func(context.Context) int {
		busy = f.dbm.Main.Stats().InUse > 0
		return 5
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	users, err := f.svc.ListUsers(ctx)
	if err != nil || len(users) == 0 {
		t.Fatalf("ListUsers = %d users, %v", len(users), err)
	}
	if busy {
		t.Fatal("the grace days were read while the user list held the write connection")
	}
}
