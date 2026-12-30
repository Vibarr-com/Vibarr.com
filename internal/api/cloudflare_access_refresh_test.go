package api

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestAccessSlowKeyDownloadDoesNotHoldUpCachedKeys(t *testing.T) {
	keyA, keyB, _ := accessTestKeys(t)
	certs := newFakeAccessCerts(t)
	certs.setKey("kid-a", &keyA.PublicKey)
	v, clock := newTestAccessVerifier(t, certs)
	ctx := context.Background()
	if _, err := v.verify(ctx, signAccessToken(t, keyA, "kid-a", accessClaimsAt(clock.now(), "a@example.com"))); err != nil {
		t.Fatal(err)
	}
	clock.advance(accessKeySoftTTL + time.Minute)
	known := signAccessToken(t, keyA, "kid-a", accessClaimsAt(clock.now(), "a@example.com"))
	unknown := signAccessToken(t, keyB, "kid-unknown", accessClaimsAt(clock.now(), "a@example.com"))

	// Stall the key endpoint so the refresh stays in flight.
	certs.mu.Lock()
	var release sync.Once
	unstall := func() { release.Do(certs.mu.Unlock) }
	defer unstall()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = v.verify(ctx, known)
	}()
	deadline := time.Now().Add(3 * time.Second)
	for certs.hits.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatal("refresh never reached the key endpoint")
		}
		time.Sleep(5 * time.Millisecond)
	}
	unknownErrs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := v.verify(ctx, unknown)
			unknownErrs <- err
		}()
	}

	answered := make(chan error, 1)
	go func() {
		_, err := v.verify(ctx, known)
		answered <- err
	}()
	select {
	case err := <-answered:
		if err != nil {
			t.Fatalf("cached key refused during a refresh: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a token with a cached key waited for the slow key download")
	}

	unstall()
	wg.Wait()
	close(unknownErrs)
	for err := range unknownErrs {
		wantAccessCode(t, err, "unknown_key")
	}
	if got := certs.hits.Load(); got != 2 {
		t.Fatalf("concurrent verifications caused %d downloads in total, want 2 (one refresh)", got)
	}
}
