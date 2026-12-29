package downloads

import (
	"context"
	"errors"
	"testing"
)

func TestPatchDownloadClientClearsSecretWhenHostChangesWithoutReplacement(t *testing.T) {
	ctx := context.Background()
	dbm := openEditTestDB(t)
	svc := NewService(dbm)

	created, err := svc.AddClient(ctx, AddClientInput{
		Name:     "Primary Usenet",
		Kind:     ClientKindVibarrUsenet,
		BaseURL:  "nntps://news.provider-one.example:563",
		Username: "acct1",
		Secret:   "super-secret-nntp-pass",
	})
	if err != nil {
		t.Fatalf("AddClient: %v", err)
	}

	// Same host (port/case change only) must preserve the saved secret.
	sameHostURL := "nntps://NEWS.PROVIDER-ONE.EXAMPLE:443"
	updated, err := svc.PatchClient(ctx, created.ID, PatchClientInput{BaseURL: &sameHostURL})
	if err != nil {
		t.Fatalf("PatchClient same host: %v", err)
	}
	if !updated.HasSecret {
		t.Fatalf("expected secret preserved on same-host port change")
	}
	creds, err := svc.getCreds(ctx, created.ID)
	if err != nil || creds.Secret != "super-secret-nntp-pass" {
		t.Fatalf("expected secret preserved, got %q (err=%v)", creds.Secret, err)
	}

	// Changing to a different host without supplying a replacement secret must clear the stored secret.
	attackerURL := "nntps://collector.attacker.example:563"
	updated, err = svc.PatchClient(ctx, created.ID, PatchClientInput{BaseURL: &attackerURL})
	if err != nil {
		t.Fatalf("PatchClient different host: %v", err)
	}
	if updated.HasSecret {
		t.Fatalf("expected HasSecret=false after host change without replacement secret")
	}
	creds, err = svc.getCreds(ctx, created.ID)
	if err != nil || creds.Secret != "" {
		t.Fatalf("expected secret cleared after host change, got %q (err=%v)", creds.Secret, err)
	}

	// Changing host WITH a replacement secret in the same patch must store the new secret.
	secondURL := "nntps://news.provider-two.example:563"
	newSecret := "brand-new-nntp-pass"
	updated, err = svc.PatchClient(ctx, created.ID, PatchClientInput{BaseURL: &secondURL, Secret: &newSecret})
	if err != nil {
		t.Fatalf("PatchClient different host with new secret: %v", err)
	}
	if !updated.HasSecret {
		t.Fatalf("expected HasSecret=true when replacement secret is supplied")
	}
	creds, err = svc.getCreds(ctx, created.ID)
	if err != nil || creds.Secret != newSecret {
		t.Fatalf("expected new secret %q, got %q (err=%v)", newSecret, creds.Secret, err)
	}

	// Even an unreadable vault blob must be cleared if the host changes without a replacement secret.
	orphan := foreignCiphertext(t, "download_clients.secret", "foreign-secret")
	if _, err := dbm.Main.ExecContext(ctx, "UPDATE download_clients SET secret = ? WHERE id = ?", orphan, created.ID); err != nil {
		t.Fatal(err)
	}
	thirdURL := "nntps://news.provider-three.example:563"
	if _, err := svc.PatchClient(ctx, created.ID, PatchClientInput{BaseURL: &thirdURL}); err != nil {
		t.Fatalf("PatchClient different host over foreign ciphertext: %v", err)
	}
	var rawStored string
	if err := dbm.Main.QueryRowContext(ctx, "SELECT secret FROM download_clients WHERE id = ?", created.ID).Scan(&rawStored); err != nil {
		t.Fatal(err)
	}
	if rawStored != "" {
		t.Fatalf("expected raw secret cleared on host change, got %q", rawStored)
	}
}

func TestPatchDownloadClientClearsSecretOnTLSDowngradeAndRefusesExternalKinds(t *testing.T) {
	ctx := context.Background()
	dbm := openEditTestDB(t)
	svc := NewService(dbm)

	// 1. TLS downgrade (nntps -> nntp on the same host) must clear saved password.
	usenet, err := svc.AddClient(ctx, AddClientInput{
		Name:     "TLS Usenet",
		Kind:     ClientKindVibarrUsenet,
		BaseURL:  "nntps://news.example.invalid:563",
		Username: "acct",
		Secret:   "nntp-tls-secret",
	})
	if err != nil {
		t.Fatalf("AddClient usenet: %v", err)
	}
	plainNNTP := "nntp://news.example.invalid:119"
	updated, err := svc.PatchClient(ctx, usenet.ID, PatchClientInput{BaseURL: &plainNNTP})
	if err != nil {
		t.Fatalf("PatchClient usenet downgrade: %v", err)
	}
	if updated.HasSecret {
		t.Fatal("expected Usenet secret cleared on nntps -> nntp downgrade")
	}
	if creds, gerr := svc.getCreds(ctx, usenet.ID); gerr != nil || creds.Secret != "" {
		t.Fatalf("expected cleared Usenet secret, got %q (err=%v)", creds.Secret, gerr)
	}

	// 2. A change to a downloader kind Vibarr does not support is refused and keeps the secret.
	fresh := "nntp-fresh-secret"
	if _, err := svc.PatchClient(ctx, usenet.ID, PatchClientInput{Secret: &fresh}); err != nil {
		t.Fatalf("re-seed secret: %v", err)
	}
	newKind := "sabnzbd"
	if _, err := svc.PatchClient(ctx, usenet.ID, PatchClientInput{Kind: &newKind}); !errors.Is(err, ErrUnsupportedClientKind) {
		t.Fatalf("expected ErrUnsupportedClientKind, got %v", err)
	}
	if creds, gerr := svc.getCreds(ctx, usenet.ID); gerr != nil || creds.Secret != fresh {
		t.Fatalf("a refused kind change touched the secret: %q (err=%v)", creds.Secret, gerr)
	}
}
