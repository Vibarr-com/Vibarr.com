package indexers

import (
	"context"
	"testing"
)

func TestPatchIndexerClearsAPIKeyWhenHostChangesWithoutReplacement(t *testing.T) {
	ctx := context.Background()
	dbm := openEditTestDB(t)
	svc := NewService(dbm, nil)

	created, err := svc.Add(ctx, AddIndexerInput{
		Name:     "Primary Indexer",
		Protocol: "newznab",
		BaseURL:  "https://api.indexer-one.example",
		APIKey:   "super-secret-indexer-key",
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}

	// Same host (case/path change only) must preserve the saved API key.
	sameHostURL := "https://API.INDEXER-ONE.EXAMPLE/api"
	updated, err := svc.Patch(ctx, created.ID, PatchIndexerInput{BaseURL: &sameHostURL})
	if err != nil {
		t.Fatalf("Patch same host: %v", err)
	}
	if !updated.HasAPIKey {
		t.Fatalf("expected API key preserved on same-host path update")
	}
	_, keyAfterSame, err := svc.getWithKey(ctx, created.ID)
	if err != nil || keyAfterSame != "super-secret-indexer-key" {
		t.Fatalf("expected saved key preserved, got %q (err=%v)", keyAfterSame, err)
	}

	// Changing to a different host without supplying a replacement key must clear the stored API key.
	attackerURL := "https://collector.attacker.example"
	updated, err = svc.Patch(ctx, created.ID, PatchIndexerInput{BaseURL: &attackerURL})
	if err != nil {
		t.Fatalf("Patch different host: %v", err)
	}
	if updated.HasAPIKey {
		t.Fatalf("expected HasAPIKey=false after host change without replacement key")
	}
	_, keyAfterSwap, err := svc.getWithKey(ctx, created.ID)
	if err != nil || keyAfterSwap != "" {
		t.Fatalf("expected API key cleared after host change, got %q (err=%v)", keyAfterSwap, err)
	}

	// Changing host WITH a replacement key in the same patch must store the new key.
	secondURL := "https://api.indexer-two.example"
	newKey := "brand-new-indexer-key"
	updated, err = svc.Patch(ctx, created.ID, PatchIndexerInput{BaseURL: &secondURL, APIKey: &newKey})
	if err != nil {
		t.Fatalf("Patch different host with new key: %v", err)
	}
	if !updated.HasAPIKey {
		t.Fatalf("expected HasAPIKey=true when replacement key is supplied")
	}
	_, keyAfterReplace, err := svc.getWithKey(ctx, created.ID)
	if err != nil || keyAfterReplace != newKey {
		t.Fatalf("expected new key %q, got %q (err=%v)", newKey, keyAfterReplace, err)
	}

	// Even an unreadable vault blob must be cleared if the host changes without a new key.
	orphan := foreignCiphertext(t, "indexers.api_key", "foreign-key")
	if _, err := dbm.Main.ExecContext(ctx, "UPDATE indexers SET api_key = ? WHERE id = ?", orphan, created.ID); err != nil {
		t.Fatal(err)
	}
	thirdURL := "https://api.indexer-three.example"
	if _, err := svc.Patch(ctx, created.ID, PatchIndexerInput{BaseURL: &thirdURL}); err != nil {
		t.Fatalf("Patch different host over foreign ciphertext: %v", err)
	}
	var rawStored string
	if err := dbm.Main.QueryRowContext(ctx, "SELECT api_key FROM indexers WHERE id = ?", created.ID).Scan(&rawStored); err != nil {
		t.Fatal(err)
	}
	if rawStored != "" {
		t.Fatalf("expected raw api_key cleared on host change, got %q", rawStored)
	}
}

func TestPatchIndexerClearsAPIKeyOnTLSDowngradeOrPortChange(t *testing.T) {
	ctx := context.Background()
	dbm := openEditTestDB(t)
	svc := NewService(dbm, nil)

	created, err := svc.Add(ctx, AddIndexerInput{
		Name:     "TLS Indexer",
		Protocol: "newznab",
		BaseURL:  "https://idx.example.invalid:9696/1",
		APIKey:   "indexer-tls-key",
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}

	// Changing port on the same host must clear saved API key.
	otherPort := "https://idx.example.invalid:9999/1"
	updated, err := svc.Patch(ctx, created.ID, PatchIndexerInput{BaseURL: &otherPort})
	if err != nil {
		t.Fatalf("Patch port change: %v", err)
	}
	if updated.HasAPIKey {
		t.Fatal("expected indexer API key cleared on port change")
	}
	if _, key, gerr := svc.getWithKey(ctx, created.ID); gerr != nil || key != "" {
		t.Fatalf("expected cleared key after port change, got %q (err=%v)", key, gerr)
	}

	// Re-seed key over HTTPS, then downgrade to HTTP on the same host — must clear key.
	rekey := "indexer-rekey-secret"
	httpsDefault := "https://idx.example.invalid"
	if _, err := svc.Patch(ctx, created.ID, PatchIndexerInput{BaseURL: &httpsDefault, APIKey: &rekey}); err != nil {
		t.Fatalf("Patch re-seed: %v", err)
	}
	httpDowngrade := "http://idx.example.invalid"
	updated, err = svc.Patch(ctx, created.ID, PatchIndexerInput{BaseURL: &httpDowngrade})
	if err != nil {
		t.Fatalf("Patch https -> http downgrade: %v", err)
	}
	if updated.HasAPIKey {
		t.Fatal("expected indexer API key cleared on https -> http downgrade")
	}

	// Upgrading default-port http -> https on the same host must preserve saved key.
	httpKey := "indexer-upgrade-key"
	if _, err := svc.Patch(ctx, created.ID, PatchIndexerInput{APIKey: &httpKey}); err != nil {
		t.Fatalf("Patch seed http key: %v", err)
	}
	httpsUpgrade := "https://idx.example.invalid"
	updated, err = svc.Patch(ctx, created.ID, PatchIndexerInput{BaseURL: &httpsUpgrade})
	if err != nil {
		t.Fatalf("Patch http -> https upgrade: %v", err)
	}
	if !updated.HasAPIKey {
		t.Fatal("expected indexer API key preserved on http -> https upgrade")
	}
}
