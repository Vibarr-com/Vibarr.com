package api

import (
	"context"
	"encoding/base32"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/auth"
)

func homeNetworkLogin(h http.Handler, host int, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:9705/api/v1/auth/login", strings.NewReader(body))
	req.RemoteAddr = fmt.Sprintf("192.168.1.%d:40000", host)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// Codes guessed at the same moment from several devices share the same limit as codes guessed
// one after another.
func TestCodesGuessedAtOnceStayWithinTheCodeLimit(t *testing.T) {
	srv, h, _ := newCrossSiteServer(t)
	ctx := context.Background()
	var ownerID int64
	if err := srv.db.Main.QueryRowContext(ctx, "SELECT id FROM users WHERE username = 'owner'").Scan(&ownerID); err != nil {
		t.Fatal(err)
	}
	secret, _, err := srv.auth.SetupTOTP(ctx, ownerID, "owner")
	if err != nil {
		t.Fatal(err)
	}
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.auth.VerifyAndEnableTOTP(ctx, ownerID, auth.ComputeTOTP(key, time.Now().Unix()/30)); err != nil {
		t.Fatal(err)
	}

	const left, burst = 2, 8
	for i := 0; i < userMaxFailures-left; i++ {
		srv.loginRL.RecordUserFailure("2fa:owner")
	}
	codes := make([]int, burst)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			codes[i] = homeNetworkLogin(h, 20+i, `{"username":"owner","password":"ownerpass123","totp_code":"not-it"}`).Code
		}()
	}
	close(start)
	wg.Wait()
	checked := 0
	for _, c := range codes {
		if c == http.StatusUnauthorized {
			checked++
		}
	}
	if checked != left {
		t.Fatalf("%d of %d codes sent at once were checked with %d tries left: %v", checked, burst, left, codes)
	}
}

// Someone who does not know the password must not use up the account's code tries.
func TestWrongPasswordWithACodeLeavesTheCodeLimitAlone(t *testing.T) {
	srv, h, _ := newCrossSiteServer(t)
	for i := 0; i < userMaxFailures-1; i++ {
		srv.loginRL.RecordUserFailure("2fa:owner")
	}
	for i := 0; i < 3; i++ {
		if rec := homeNetworkLogin(h, 20+i, `{"username":"owner","password":"wrong-guess","totp_code":"000000"}`); rec.Code != http.StatusUnauthorized {
			t.Fatalf("wrong password with a code = %d, want 401: %s", rec.Code, rec.Body.String())
		}
	}
	if rec := homeNetworkLogin(h, 30, `{"username":"owner","password":"ownerpass123","totp_code":"000000"}`); rec.Code != http.StatusOK {
		t.Fatalf("owner sign-in after wrong passwords = %d, want 200: %s", rec.Code, rec.Body.String())
	}
}
