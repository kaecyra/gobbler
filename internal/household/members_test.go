package household

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"
)

func TestRemoveMember(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	a := f.create("Alpha", "ann@example.com")
	b := f.create("Beta", "bob@example.com")
	code := f.invite(Invite{Kind: KindJoin, Email: "cy@example.com", HouseholdID: a.ID, IssuedBy: "ann@example.com"})
	if _, err := f.s.Accept(ctx, code, "cy@example.com", ""); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name         string
		household    int64
		by, target   string
		want         error
		stillMembers []string
	}{
		{"by a member of another household", a.ID, "bob@example.com", "cy@example.com", ErrNotFound, []string{"ann@example.com", "cy@example.com"}},
		{"by someone in no household", a.ID, "stranger@example.com", "cy@example.com", ErrNotFound, []string{"ann@example.com", "cy@example.com"}},
		{"a member of another household", a.ID, "ann@example.com", "bob@example.com", ErrNotFound, []string{"ann@example.com", "cy@example.com"}},
		{"oneself", a.ID, "ann@example.com", "ann@example.com", ErrInvalid, []string{"ann@example.com", "cy@example.com"}},
		{"a fellow member", a.ID, "ann@example.com", "Cy@Example.com", nil, []string{"ann@example.com"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := f.s.Remove(ctx, c.household, c.by, c.target)
			if c.want == nil && err != nil || c.want != nil && !errors.Is(err, c.want) {
				t.Fatalf("Remove = %v, want %v", err, c.want)
			}
			got, _ := f.s.Members(ctx, a.ID)
			if len(got) != len(c.stillMembers) {
				t.Fatalf("members of Alpha = %v, want %v", got, c.stillMembers)
			}
		})
	}
	if got, _ := f.s.Members(ctx, b.ID); len(got) != 1 {
		t.Errorf("Beta lost a member: %v", got)
	}
	if _, err := f.s.ForEmail(ctx, "cy@example.com"); !errors.Is(err, ErrNotFound) {
		t.Errorf("removed member still belongs to a household: %v", err)
	}
}

func TestLeave(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	h := f.create("Alpha", "ann@example.com")
	code := f.invite(Invite{Kind: KindJoin, Email: "cy@example.com", HouseholdID: h.ID, IssuedBy: "ann@example.com"})
	if _, err := f.s.Accept(ctx, code, "cy@example.com", ""); err != nil {
		t.Fatal(err)
	}

	if err := f.s.Leave(ctx, "cy@example.com"); err != nil {
		t.Fatalf("Leave(cy): %v", err)
	}
	if _, err := f.s.ForEmail(ctx, "cy@example.com"); !errors.Is(err, ErrNotFound) {
		t.Errorf("cy still belongs to a household: %v", err)
	}
	if err := f.s.Leave(ctx, "ann@example.com"); !errors.Is(err, ErrLastMember) {
		t.Fatalf("the last member leaving = %v, want ErrLastMember", err)
	}
	if got, err := f.s.ForEmail(ctx, "ann@example.com"); err != nil || got.ID != h.ID {
		t.Errorf("the refused last member lost the household: %+v, %v", got, err)
	}
	if err := f.s.Leave(ctx, "nobody@example.com"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Leave by a non-member = %v, want ErrNotFound", err)
	}
	// Having left, a person can take another household.
	other := f.create("Beta", "bob@example.com")
	code = f.invite(Invite{Kind: KindJoin, Email: "cy@example.com", HouseholdID: other.ID, IssuedBy: "bob@example.com"})
	if got, err := f.s.Accept(ctx, code, "cy@example.com", ""); err != nil || got.ID != other.ID {
		t.Errorf("accept after leaving = %+v, %v", got, err)
	}
}

// The leave hooks run for exactly the person who stopped being a member, in
// the transaction that took them out, so a failing hook keeps them in.
func TestLeaveHooks(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	h := f.create("Alpha", "ann@example.com")
	for _, e := range []string{"cy@example.com", "di@example.com"} {
		code := f.invite(Invite{Kind: KindJoin, Email: e, HouseholdID: h.ID, IssuedBy: "ann@example.com"})
		if _, err := f.s.Accept(ctx, code, e, ""); err != nil {
			t.Fatal(err)
		}
	}
	var left []string
	fail := false
	f.s.OnMemberLeave(func(_ context.Context, tx *sql.Tx, email string) error {
		if tx == nil {
			t.Error("hook called outside a transaction")
		}
		if fail {
			return errors.New("hook failed")
		}
		left = append(left, email)
		return nil
	})

	// Refused attempts run no hook.
	if err := f.s.Remove(ctx, h.ID, "ann@example.com", "nobody@example.com"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if err := f.s.Leave(ctx, "nobody@example.com"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Fatalf("hooks ran for refused attempts: %v", left)
	}

	fail = true
	if err := f.s.Remove(ctx, h.ID, "ann@example.com", "cy@example.com"); err == nil {
		t.Fatal("a failing hook must fail the removal")
	}
	if err := f.s.Leave(ctx, "di@example.com"); err == nil {
		t.Fatal("a failing hook must fail leaving")
	}
	if got, _ := f.s.Members(ctx, h.ID); len(got) != 3 {
		t.Fatalf("a failed hook did not roll back: members %v", got)
	}

	fail = false
	if err := f.s.Remove(ctx, h.ID, "ann@example.com", "Cy@Example.com"); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Leave(ctx, "DI@example.com"); err != nil {
		t.Fatal(err)
	}
	if len(left) != 2 || left[0] != "cy@example.com" || left[1] != "di@example.com" {
		t.Errorf("hooks ran for %v, want the normalised emails of the removed and the leaver", left)
	}
}

func TestDeleteRequiresLastMemberAndTypedName(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	h := f.create("Alpha Kitchen", "ann@example.com")
	code := f.invite(Invite{Kind: KindJoin, Email: "cy@example.com", HouseholdID: h.ID, IssuedBy: "ann@example.com"})
	if _, err := f.s.Accept(ctx, code, "cy@example.com", ""); err != nil {
		t.Fatal(err)
	}
	f.create("Beta", "bob@example.com")

	if err := f.s.Delete(ctx, h.ID, "ann@example.com", "Alpha Kitchen"); !errors.Is(err, ErrNotLastMember) {
		t.Fatalf("delete with two members = %v, want ErrNotLastMember", err)
	}
	if err := f.s.Remove(ctx, h.ID, "ann@example.com", "cy@example.com"); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Delete(ctx, h.ID, "bob@example.com", "Alpha Kitchen"); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete by a member of another household = %v, want ErrNotFound", err)
	}
	for _, typed := range []string{"", "alpha kitchen", "Alpha"} {
		if err := f.s.Delete(ctx, h.ID, "ann@example.com", typed); !errors.Is(err, ErrConfirmation) {
			t.Errorf("delete typing %q = %v, want ErrConfirmation", typed, err)
		}
	}
	if _, err := f.s.ForEmail(ctx, "ann@example.com"); err != nil {
		t.Fatalf("a refused delete removed the household: %v", err)
	}
	if err := f.s.Delete(ctx, h.ID, "ann@example.com", " Alpha Kitchen "); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := f.s.ForEmail(ctx, "ann@example.com"); !errors.Is(err, ErrNotFound) {
		t.Errorf("household still reachable after delete: %v", err)
	}
	if _, err := f.s.ForEmail(ctx, "bob@example.com"); err != nil {
		t.Errorf("delete reached another household: %v", err)
	}
}

func TestPendingInvitations(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	a := f.create("Alpha", "ann@example.com")
	b := f.create("Beta", "bob@example.com")
	keep := f.invite(Invite{Kind: KindJoin, Email: "cy@example.com", HouseholdID: a.ID, IssuedBy: "ann@example.com"})
	revoked := f.invite(Invite{Kind: KindJoin, Email: "dee@example.com", HouseholdID: a.ID, IssuedBy: "ann@example.com"})
	used := f.invite(Invite{Kind: KindJoin, Email: "eve@example.com", HouseholdID: a.ID, IssuedBy: "ann@example.com"})
	f.invite(Invite{Kind: KindJoin, Email: "fay@example.com", HouseholdID: a.ID, IssuedBy: "ann@example.com", TTL: time.Minute})
	f.invite(Invite{Kind: KindJoin, Email: "gus@example.com", HouseholdID: b.ID, IssuedBy: "bob@example.com"})
	f.invite(Invite{Kind: KindHousehold, Email: "hal@example.com", IssuedBy: "op@example.com"})
	if err := f.s.Revoke(ctx, revoked, "ann@example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Accept(ctx, used, "eve@example.com", ""); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(time.Hour)

	got, err := f.s.PendingForHousehold(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Code != keep || got[0].Email != "cy@example.com" || got[0].IssuedBy != "ann@example.com" || got[0].Kind != KindJoin {
		t.Fatalf("pending for Alpha = %+v, want only invitation %s", got, keep)
	}
}

func TestPendingHouseholdInvitationsAreTheIssuers(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	mine := f.invite(Invite{Kind: KindHousehold, Email: "cy@example.com", IssuedBy: "op@example.com"})
	f.invite(Invite{Kind: KindHousehold, Email: "dee@example.com", IssuedBy: "op2@example.com"})
	h := f.create("Alpha", "ann@example.com")
	f.invite(Invite{Kind: KindJoin, Email: "eve@example.com", HouseholdID: h.ID, IssuedBy: "ann@example.com"})

	got, err := f.s.PendingHouseholdInvitations(ctx, "OP@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Code != mine || got[0].HouseholdID != 0 || got[0].Kind != KindHousehold {
		t.Fatalf("pending = %+v, want only invitation %s", got, mine)
	}
}

func TestInvitationFor(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	h := f.create("Alpha", "ann@example.com")
	code := f.invite(Invite{Kind: KindJoin, Email: "cy@example.com", HouseholdID: h.ID, IssuedBy: "ann@example.com"})

	got, err := f.s.InvitationFor(ctx, code, "Cy@example.com")
	if err != nil || got.HouseholdName != "Alpha" || got.IssuedBy != "ann@example.com" || got.Kind != KindJoin {
		t.Fatalf("InvitationFor = %+v, %v", got, err)
	}
	if _, err := f.s.InvitationFor(ctx, code, "dee@example.com"); !errors.Is(err, ErrNotFound) {
		t.Errorf("someone else's invitation = %v, want ErrNotFound", err)
	}
	if _, err := f.s.InvitationFor(ctx, "Zz000000", "cy@example.com"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing invitation = %v, want ErrNotFound", err)
	}
	if err := f.s.Revoke(ctx, code, "ann@example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.InvitationFor(ctx, code, "cy@example.com"); !errors.Is(err, ErrRevoked) {
		t.Errorf("revoked invitation = %v, want ErrRevoked", err)
	}
	exp := f.invite(Invite{Kind: KindHousehold, Email: "cy@example.com", IssuedBy: "op@example.com"})
	f.now = f.now.Add(DefaultInvitationTTL)
	if _, err := f.s.InvitationFor(ctx, exp, "cy@example.com"); !errors.Is(err, ErrExpired) {
		t.Errorf("expired invitation = %v, want ErrExpired", err)
	}
}

// A member's open invitations die with their membership: only the issuer can
// revoke one, and a member who has gone cannot.
func TestDepartedMembersInvitationsAreRevoked(t *testing.T) {
	ctx := context.Background()
	for _, how := range []string{"removed", "leaves"} {
		t.Run(how, func(t *testing.T) {
			f := newFixture(t)
			h := f.create("Alpha", "ann@example.com")
			join := f.invite(Invite{Kind: KindJoin, Email: "bea@example.com", HouseholdID: h.ID, IssuedBy: "ann@example.com"})
			if _, err := f.s.Accept(ctx, join, "bea@example.com", ""); err != nil {
				t.Fatal(err)
			}
			byBea := f.invite(Invite{Kind: KindJoin, Email: "cy@example.com", HouseholdID: h.ID, IssuedBy: "bea@example.com"})
			byAnn := f.invite(Invite{Kind: KindJoin, Email: "dee@example.com", HouseholdID: h.ID, IssuedBy: "ann@example.com"})

			var err error
			if how == "removed" {
				err = f.s.Remove(ctx, h.ID, "ann@example.com", "bea@example.com")
			} else {
				err = f.s.Leave(ctx, "bea@example.com")
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.s.Accept(ctx, byBea, "cy@example.com", ""); !errors.Is(err, ErrRevoked) {
				t.Errorf("accepting the departed member's invitation = %v, want ErrRevoked", err)
			}
			if _, err := f.s.Accept(ctx, byAnn, "dee@example.com", ""); err != nil {
				t.Errorf("accepting a remaining member's invitation = %v, want success", err)
			}
		})
	}
}

func TestRefusedLeaveKeepsTheLastMembersInvitations(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	h := f.create("Alpha", "ann@example.com")
	code := f.invite(Invite{Kind: KindJoin, Email: "cy@example.com", HouseholdID: h.ID, IssuedBy: "ann@example.com"})
	if err := f.s.Leave(ctx, "ann@example.com"); !errors.Is(err, ErrLastMember) {
		t.Fatalf("Leave = %v, want ErrLastMember", err)
	}
	if _, err := f.s.Accept(ctx, code, "cy@example.com", ""); err != nil {
		t.Errorf("the refused leaver's invitation was revoked: %v", err)
	}
}

func TestInvalidReasonCarriesTheStoresMessage(t *testing.T) {
	_, err := NormalizeEmail("nope")
	if got, ok := InvalidReason(err); !ok || got != err.Error() {
		t.Errorf("InvalidReason = %q, %v", got, ok)
	}
	if _, ok := InvalidReason(ErrNotFound); ok {
		t.Error("a not-found error was offered as input to correct")
	}
}

// Inviting needs the issuer to be a member when the row is written, not only
// when it was looked up: a departed member's invite writes nothing.
func TestDepartedIssuerWritesNoInvitation(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	h := f.create("Alpha", "ann@example.com")
	code := f.invite(Invite{Kind: KindJoin, Email: "bea@example.com", HouseholdID: h.ID, IssuedBy: "ann@example.com"})
	if _, err := f.s.Accept(ctx, code, "bea@example.com", ""); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Remove(ctx, h.ID, "ann@example.com", "bea@example.com"); err != nil {
		t.Fatal(err)
	}
	var before int
	if err := f.s.db.QueryRow(`SELECT count(*) FROM invitations`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	_, err := f.s.Invite(ctx, Invite{Kind: KindJoin, Email: "cy@example.com", HouseholdID: h.ID, IssuedBy: "bea@example.com"})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("Invite by a removed member = %v, want ErrNotFound", err)
	}
	var after int
	if err := f.s.db.QueryRow(`SELECT count(*) FROM invitations`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Errorf("invitations: %d before, %d after the refused invite", before, after)
	}
}

// fakeReaper records what DeleteWithPictures asks of it, and whether the
// household row was still there when it collected.
type fakeReaper struct {
	collected []int64
	stillHere bool
	removed   []string
}

func (r *fakeReaper) CollectHousehold(ctx context.Context, tx *sql.Tx, id int64) ([]string, error) {
	r.collected = append(r.collected, id)
	err := tx.QueryRowContext(ctx, `SELECT count(*) > 0 FROM households WHERE id = ?`, id).Scan(&r.stillHere)
	return []string{"recipes/1/a.webp"}, err
}

func (r *fakeReaper) Remove(_ context.Context, keys []string) { r.removed = append(r.removed, keys...) }

func TestDeleteWithPicturesCollectsBeforeTheCascadeAndRemovesAfter(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	h := f.create("Alpha Kitchen", "ann@example.com")
	r := &fakeReaper{}

	if err := f.s.DeleteWithPictures(ctx, h.ID, "ann@example.com", "wrong", r); !errors.Is(err, ErrConfirmation) {
		t.Fatalf("refused delete = %v, want ErrConfirmation", err)
	}
	if len(r.removed) != 0 {
		t.Fatalf("a refused delete removed objects: %v", r.removed)
	}
	if err := f.s.DeleteWithPictures(ctx, h.ID, "ann@example.com", "Alpha Kitchen", r); err != nil {
		t.Fatal(err)
	}
	if !r.stillHere {
		t.Error("keys were collected after the household was gone; the cascade would already have taken them")
	}
	if len(r.removed) != 1 || r.removed[0] != "recipes/1/a.webp" {
		t.Errorf("removed = %v, want the collected key", r.removed)
	}
}

// The operator's delete needs no membership and no last member, only the
// household's name; it collects the pictures before the cascade as a member's
// delete does.
func TestOperatorDeleteWithPictures(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	h := f.create("Alpha Kitchen", "ann@example.com")
	code := f.invite(Invite{Kind: KindJoin, Email: "cy@example.com", HouseholdID: h.ID, IssuedBy: "ann@example.com"})
	if _, err := f.s.Accept(ctx, code, "cy@example.com", ""); err != nil {
		t.Fatal(err)
	}
	beta := f.create("Beta", "bob@example.com")
	r := &fakeReaper{}

	if err := f.s.OperatorDeleteWithPictures(ctx, 9999, "Alpha Kitchen", r); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete a household that does not exist = %v, want ErrNotFound", err)
	}
	for _, typed := range []string{"", "alpha kitchen", "Beta"} {
		if err := f.s.OperatorDeleteWithPictures(ctx, h.ID, typed, r); !errors.Is(err, ErrConfirmation) {
			t.Errorf("delete typing %q = %v, want ErrConfirmation", typed, err)
		}
	}
	if len(r.collected) != 0 || len(r.removed) != 0 {
		t.Fatalf("a refused delete touched pictures: collected %v, removed %v", r.collected, r.removed)
	}
	if err := f.s.OperatorDeleteWithPictures(ctx, h.ID, "Alpha Kitchen", r); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if !r.stillHere || len(r.removed) != 1 {
		t.Errorf("pictures: collected while the household was there = %v, removed %v", r.stillHere, r.removed)
	}
	for _, e := range []string{"ann@example.com", "cy@example.com"} {
		if _, err := f.s.ForEmail(ctx, e); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s still belongs to a household: %v", e, err)
		}
	}
	if got, _ := f.s.Members(ctx, beta.ID); len(got) != 1 {
		t.Errorf("Beta lost a member: %v", got)
	}
}
