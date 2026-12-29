package exchange

import (
	"context"
	"testing"
)

func TestListPassesKeepsAnOldPassThatStillWorks(t *testing.T) {
	ctx := context.Background()
	svc, _ := openTestExchangeService(t)
	in := CreatePassInput{ServerName: "Alice", ServerURL: "https://alice.example.com", ExpiresHours: 168}
	old, err := svc.CreatePass(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	for range 30 {
		p, err := svc.CreatePass(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.RevokePass(ctx, p.Pass.ID); err != nil {
			t.Fatal(err)
		}
	}
	passes, err := svc.ListPasses(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range passes {
		if p.ID == old.Pass.ID && p.Active {
			return
		}
	}
	t.Fatalf("a pass that still works is missing from the %d listed", len(passes))
}
