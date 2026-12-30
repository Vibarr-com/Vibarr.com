package auth

import (
	"errors"
	"fmt"
	"testing"
)

func TestPasskeySignInBeginFloodLeavesRoomForOthers(t *testing.T) {
	f := newPasskeyFixture(t)
	victim, err := f.svc.BeginPasskeyLogin("203.0.113.50", "victim-browser", testPasskeyRP)
	if err != nil {
		t.Fatalf("victim BeginPasskeyLogin: %v", err)
	}
	newest := map[string]string{}
	for round := 0; round < 2; round++ {
		for c := 0; c < maxPasskeyCeremonies/maxPasskeyCeremoniesPerClient; c++ {
			ip := fmt.Sprintf("198.51.100.%d", c)
			for i := 0; i < maxPasskeyCeremoniesPerClient; i++ {
				opts, err := f.svc.BeginPasskeyLogin(ip, "flood-"+ip, testPasskeyRP)
				if err != nil {
					t.Fatalf("flood call round %d %s/%d: %v", round, ip, i, err)
				}
				newest[ip] = opts.Ceremony
			}
		}
	}

	if _, err := f.svc.BeginPasskeyLogin("203.0.113.9", "real-browser", testPasskeyRP); err != nil {
		t.Fatalf("passkey sign-in from another address during the flood: %v", err)
	}
	if _, err := f.svc.BeginPasskeyRegistration(f.ctx, f.owner, f.session(f.owner), testPasskeyRP); err != nil {
		t.Fatalf("signed-in owner adding a passkey during the flood: %v", err)
	}

	st := &f.svc.passkeyCeremonies
	st.mu.Lock()
	held := len(st.entries)
	st.mu.Unlock()
	if held > maxPasskeyCeremonies+maxPasskeyRegistrations {
		t.Fatalf("store holds %d challenges, cap is %d", held, maxPasskeyCeremonies+maxPasskeyRegistrations)
	}
	if _, err := st.take(victim.Ceremony, passkeyPurposeLogin, passkeyBinding("victim-browser")); err != nil {
		t.Fatalf("a browser's only challenge was pushed out by the flood: %v", err)
	}
	for ip, id := range newest {
		if _, err := st.take(id, passkeyPurposeLogin, passkeyBinding("flood-"+ip)); err != nil {
			t.Fatalf("newest challenge of %s was pushed out: %v", ip, err)
		}
	}
}

func TestPasskeyRegistrationsHaveTheirOwnBoundedRoom(t *testing.T) {
	var st passkeyCeremonyStore
	for i := 0; i < maxPasskeyRegistrations; i++ {
		if _, _, err := st.issue(passkeyCeremony{purpose: passkeyPurposeRegister, binding: "b", client: fmt.Sprintf("user:u%d", i)}); err != nil {
			t.Fatalf("registration %d: %v", i, err)
		}
	}
	if _, _, err := st.issue(passkeyCeremony{purpose: passkeyPurposeRegister, binding: "b", client: "user:late"}); !errors.Is(err, ErrPasskeyBusy) {
		t.Fatalf("registration past the reserve: err = %v, want %v", err, ErrPasskeyBusy)
	}
	if _, _, err := st.issue(passkeyCeremony{purpose: passkeyPurposeLogin, binding: "b", client: "client:192.0.2.1"}); err != nil {
		t.Fatalf("sign-in while the registration reserve is full: %v", err)
	}
	if n := len(st.entries); n != maxPasskeyRegistrations+1 {
		t.Fatalf("store holds %d challenges, want %d", n, maxPasskeyRegistrations+1)
	}
}
