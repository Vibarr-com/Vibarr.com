package auth

import "testing"

// Two children may be invited with one parent's address; the second invite must still work.
func TestSingleUseInviteWithATakenEmailStillWorks(t *testing.T) {
	f := newPasskeyFixture(t)
	join := func(username, typed string) (HouseholdUser, error) {
		t.Helper()
		inv, err := f.svc.CreateInvite(f.ctx, f.owner.ID, CreateInviteInput{Role: "member", Email: "family@example.com", MaxUses: 1, ExpiresHours: 24})
		if err != nil {
			t.Fatalf("CreateInvite: %v", err)
		}
		return f.svc.AcceptInvite(f.ctx, AcceptInviteInput{Code: inv.Code, Username: username, Password: "JoinerPassword!1", Email: typed})
	}
	for _, c := range []struct{ username, typed, want string }{
		{"first", "", "family@example.com"},
		{"second", "", ""},
		{"third", "Family@example.com", ""},
		{"fourth", "free@example.com", "free@example.com"},
	} {
		u, err := join(c.username, c.typed)
		if err != nil {
			t.Errorf("%s typing %q could not join: %v", c.username, c.typed, err)
			continue
		}
		if u.Email != c.want {
			t.Errorf("%s got the address %q, want %q", c.username, u.Email, c.want)
		}
	}
	if _, err := join("fifth", "free@example.com"); err == nil {
		t.Error("a typed address that belongs to someone else was accepted")
	}
}
