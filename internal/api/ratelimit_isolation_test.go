package api

import "testing"

func TestLoginSuccessDoesNotClearIPFailuresForOtherAccounts(t *testing.T) {
	l := newLoginRateLimiter()
	const lanIP = "192.168.1.50"

	// Attacker on LAN makes ipMaxFailures-1 failed guesses against owner (direct LAN uses rateUser="").
	for i := 0; i < ipMaxFailures-1; i++ {
		if ok, _ := l.Acquire(lanIP, ""); !ok {
			t.Fatalf("attempt %d denied early", i)
		}
	}

	// Attacker then signs into their own account on the same LAN IP.
	// ForgiveAndResetUser must undo only this attempt and reset only "member", leaving prior IP failures intact.
	if ok, _ := l.Acquire(lanIP, ""); !ok {
		t.Fatal("member login attempt denied prematurely")
	}
	l.ForgiveAndResetUser(lanIP, "", "member")

	// Only 1 budget slot remains on lanIP; the next guess consumes it and the following one must be denied.
	if ok, _ := l.Acquire(lanIP, ""); !ok {
		t.Fatal("final remaining IP budget slot denied unexpectedly")
	}
	if ok, wait := l.Acquire(lanIP, ""); ok || wait < 1 {
		t.Fatalf("expected IP rate limit after member sign-in did not wipe prior guesses; got ok=%v wait=%d", ok, wait)
	}

	// RecordUserFailure + CheckUserLimit enforces per-username cap for step-2 wrong 2FA codes even on LAN.
	for i := 0; i < userMaxFailures; i++ {
		l.RecordUserFailure("2fa:owner")
	}
	if ok, wait := l.CheckUserLimit("2fa:owner"); ok || wait < 1 {
		t.Fatalf("expected dedicated 2fa bucket to block after %d failures; got ok=%v wait=%d", userMaxFailures, ok, wait)
	}
	// Successful owner login clears the owner's 2fa bucket without clearing IP failures for other users.
	l.ForgiveAndResetUser("203.0.113.9", "owner", "owner")
	if ok, _ := l.CheckUserLimit("2fa:owner"); !ok {
		t.Fatal("expected ForgiveAndResetUser(owner) to clear 2fa:owner bucket")
	}
}
