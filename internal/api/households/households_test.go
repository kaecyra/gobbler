package households_test

import (
	"context"
	"errors"
	"testing"

	"github.com/kaecyra/gobbler/internal/api/households"
	"github.com/kaecyra/gobbler/internal/config"
	"github.com/kaecyra/gobbler/internal/db"
	"github.com/kaecyra/gobbler/internal/settings"
)

const (
	annEmail  = "ann@example.com"
	annaEmail = "anna@example.com"
	joEmail   = "jo@example.com"
	rootEmail = "root@example.com"
	newEmail  = "new@example.com"
)

type fixture struct {
	svc      *households.Service
	store    *households.Store
	ann, jo  households.Caller
	root     households.Caller
	smiths   households.Household
	joneses  households.Household
	stranger households.Caller
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	ctx := context.Background()
	d, err := db.Open(ctx, config.Config{Server: config.Server{DataDir: t.TempDir()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if err := db.Migrate(ctx, d, db.Migrations()); err != nil {
		t.Fatal(err)
	}
	hs := households.NewStore(d)
	smiths, err := hs.Create(ctx, "Smiths", annEmail)
	if err != nil {
		t.Fatal(err)
	}
	joneses, err := hs.Create(ctx, "Joneses", joEmail)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := households.New(households.Deps{Households: hs, Operators: config.Operator{Emails: []string{rootEmail}}})
	if err != nil {
		t.Fatal(err)
	}
	return fixture{
		svc: svc, store: hs, smiths: smiths, joneses: joneses,
		ann:      households.Caller{Person: annEmail, Household: smiths},
		jo:       households.Caller{Person: joEmail, Household: joneses},
		root:     households.Caller{Person: rootEmail},
		stranger: households.Caller{Person: "nobody@example.com", Household: smiths},
	}
}

func TestNewRequiresTheStore(t *testing.T) {
	if _, err := households.New(households.Deps{}); err == nil {
		t.Fatal("New without a store = nil, want an error")
	}
}

// Every member operation, as a function of the Caller it is asked for.
func memberOps(f fixture) map[string]func(c households.Caller) error {
	ctx := context.Background()
	return map[string]func(c households.Caller) error{
		"Members": func(c households.Caller) error { _, err := f.svc.Members(ctx, c); return err },
		"Pending": func(c households.Caller) error { _, err := f.svc.Pending(ctx, c); return err },
		"Invite":  func(c households.Caller) error { _, err := f.svc.Invite(ctx, c, newEmail); return err },
		"Revoke":  func(c households.Caller) error { return f.svc.Revoke(ctx, c, "x") },
		"Resend":  func(c households.Caller) error { return f.svc.Resend(ctx, c, "x") },
		"Remove":  func(c households.Caller) error { return f.svc.Remove(ctx, c, joEmail) },
		"Leave":   func(c households.Caller) error { return f.svc.Leave(ctx, c) },
		"Delete":  func(c households.Caller) error { return f.svc.Delete(ctx, c, "Smiths") },
		"SetHouseStyle": func(c households.Caller) error {
			return f.svc.SetHouseStyle(ctx, c, "Weights in grams.")
		},
	}
}

func TestAMemberOperationRefusesACallerThatIsNoMember(t *testing.T) {
	f := newFixture(t)
	cases := map[string]households.Caller{
		"a person of another household":        f.stranger,
		"a person who names another household": {Person: joEmail, Household: f.smiths},
		"no person":                            {Household: f.smiths},
		"no household":                         {Person: annEmail},
		"a household key":                      {Household: f.smiths, HouseholdKey: true},
		"a household key that names a person":  {Person: annEmail, Household: f.smiths, HouseholdKey: true},
	}
	for opName, op := range memberOps(f) {
		for who, c := range cases {
			if err := op(c); !errors.Is(err, households.ErrNotMember) {
				t.Errorf("%s as %s = %v, want ErrNotMember", opName, who, err)
			}
		}
	}
	// Nothing was changed by the refused calls.
	ms, err := f.store.Members(context.Background(), f.smiths.ID)
	if err != nil || len(ms) != 1 {
		t.Fatalf("Smiths members after refusals = %v, %v, want just Ann", ms, err)
	}
	ms, err = f.store.Members(context.Background(), f.joneses.ID)
	if err != nil || len(ms) != 1 {
		t.Fatalf("Joneses members after refusals = %v, %v, want just Jo", ms, err)
	}
}

func TestAMemberInvitesAndRevokes(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	code, err := f.svc.Invite(ctx, f.ann, newEmail)
	if err != nil || code == "" {
		t.Fatalf("Invite = %q, %v", code, err)
	}
	pending, err := f.svc.Pending(ctx, f.ann)
	if err != nil || len(pending) != 1 || pending[0].Email != newEmail || pending[0].HouseholdID != f.smiths.ID {
		t.Fatalf("Pending = %+v, %v, want the invitation into the Smiths", pending, err)
	}
	if other, err := f.svc.Pending(ctx, f.jo); err != nil || len(other) != 0 {
		t.Fatalf("Joneses Pending = %+v, %v, want none", other, err)
	}
	if err := f.svc.Revoke(ctx, f.ann, code); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if pending, _ := f.svc.Pending(ctx, f.ann); len(pending) != 0 {
		t.Fatalf("Pending after Revoke = %+v, want none", pending)
	}
}

func TestInvitingAnInvalidAddressIsInvalid(t *testing.T) {
	f := newFixture(t)
	if _, err := f.svc.Invite(context.Background(), f.ann, "not an email"); !errors.Is(err, households.ErrInvalid) {
		t.Fatalf("Invite = %v, want ErrInvalid", err)
	}
}

func TestAMemberJoinsAndLeaves(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	code, err := f.svc.Invite(ctx, f.ann, newEmail)
	if err != nil {
		t.Fatal(err)
	}
	newcomer := households.Caller{Person: newEmail}
	inv, err := f.svc.InvitationFor(ctx, newcomer, code)
	if err != nil || inv.HouseholdName != "Smiths" || inv.Kind != households.KindJoin {
		t.Fatalf("InvitationFor = %+v, %v, want the Smiths' join invitation", inv, err)
	}
	h, err := f.svc.Accept(ctx, newcomer, code, "")
	if err != nil || h.ID != f.smiths.ID {
		t.Fatalf("Accept = %+v, %v, want the Smiths", h, err)
	}
	if ms, err := f.svc.Members(ctx, f.ann); err != nil || len(ms) != 2 {
		t.Fatalf("Members = %v, %v, want Ann and the newcomer", ms, err)
	}
	member := households.Caller{Person: newEmail, Household: h}
	if err := f.svc.Leave(ctx, member); err != nil {
		t.Fatalf("Leave: %v", err)
	}
	if err := f.svc.Leave(ctx, member); !errors.Is(err, households.ErrNotMember) {
		t.Fatalf("Leave after leaving = %v, want ErrNotMember", err)
	}
}

// ADR-00062: a suspended household's pending invitation cannot be accepted,
// stays pending, and can be accepted once the suspension is lifted. A
// household invitation, which belongs to no household, is not affected.
func TestASuspendedHouseholdsInvitationWaitsForTheSuspensionToLift(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	code, err := f.svc.Invite(ctx, f.ann, newEmail)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.Suspend(ctx, f.smiths.ID); err != nil {
		t.Fatal(err)
	}
	newcomer := households.Caller{Person: newEmail}
	if _, err := f.svc.Accept(ctx, newcomer, code, ""); !errors.Is(err, households.ErrSuspended) {
		t.Fatalf("Accept while suspended = %v, want ErrSuspended", err)
	}
	if _, err := f.store.ForEmail(ctx, newEmail); !errors.Is(err, households.ErrNotFound) {
		t.Fatalf("the refused invitee is a member: %v", err)
	}
	other, err := f.svc.OperatorInvite(ctx, f.root, annaEmail)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Accept(ctx, households.Caller{Person: annaEmail}, other, "Annas"); err != nil {
		t.Errorf("a household invitation while another household is suspended: %v", err)
	}

	if err := f.store.Unsuspend(ctx, f.smiths.ID); err != nil {
		t.Fatal(err)
	}
	if h, err := f.svc.Accept(ctx, newcomer, code, ""); err != nil || h.ID != f.smiths.ID {
		t.Fatalf("Accept after unsuspending = %+v, %v, want the Smiths", h, err)
	}
}

func TestOnlyTheAddresseeSeesAnInvitation(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	code, err := f.svc.Invite(ctx, f.ann, newEmail)
	if err != nil {
		t.Fatal(err)
	}
	other := households.Caller{Person: "else@example.com"}
	if _, err := f.svc.InvitationFor(ctx, other, code); !errors.Is(err, households.ErrNotFound) {
		t.Errorf("InvitationFor someone else = %v, want ErrNotFound", err)
	}
	if _, err := f.svc.Accept(ctx, other, code, ""); !errors.Is(err, households.ErrNotFound) {
		t.Errorf("Accept as someone else = %v, want ErrNotFound", err)
	}
}

func TestTheInvitationOperationsNeedAPerson(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	for who, c := range map[string]households.Caller{
		"no person":                           {},
		"a household key":                     {Household: f.smiths, HouseholdKey: true},
		"a household key that names a person": {Person: newEmail, Household: f.smiths, HouseholdKey: true},
	} {
		if _, err := f.svc.InvitationFor(ctx, c, "x"); !errors.Is(err, households.ErrNotMember) {
			t.Errorf("InvitationFor as %s = %v, want ErrNotMember", who, err)
		}
		if _, err := f.svc.Accept(ctx, c, "x", ""); !errors.Is(err, households.ErrNotMember) {
			t.Errorf("Accept as %s = %v, want ErrNotMember", who, err)
		}
	}
}

func TestAMemberRemovesAnotherAndDeletes(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	c2, err := f.svc.Invite(ctx, f.ann, annaEmail)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Accept(ctx, households.Caller{Person: annaEmail}, c2, ""); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Remove(ctx, f.ann, annaEmail); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if err := f.svc.Delete(ctx, f.ann, "wrong"); !errors.Is(err, households.ErrConfirmation) {
		t.Fatalf("Delete with the wrong name = %v, want ErrConfirmation", err)
	}
	if err := f.svc.Delete(ctx, f.ann, "Smiths"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := f.svc.Members(ctx, f.ann); !errors.Is(err, households.ErrNotMember) {
		t.Fatalf("Members after the household was deleted = %v, want ErrNotMember", err)
	}
}

func TestAnOperatorWhoIsNoMemberInvitesAndRevokes(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	code, err := f.svc.OperatorInvite(ctx, f.root, newEmail)
	if err != nil || code == "" {
		t.Fatalf("OperatorInvite = %q, %v", code, err)
	}
	pending, err := f.svc.OperatorPending(ctx, f.root)
	if err != nil || len(pending) != 1 || pending[0].Email != newEmail || pending[0].Kind != households.KindHousehold {
		t.Fatalf("OperatorPending = %+v, %v, want the household invitation", pending, err)
	}
	if err := f.svc.OperatorRevoke(ctx, f.root, code); err != nil {
		t.Fatalf("OperatorRevoke: %v", err)
	}
	if pending, _ := f.svc.OperatorPending(ctx, f.root); len(pending) != 0 {
		t.Fatalf("OperatorPending after revoke = %+v, want none", pending)
	}
}

func TestANonOperatorIsRefusedTheOperatorOperations(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	ops := map[string]func(c households.Caller) error{
		"OperatorPending": func(c households.Caller) error { _, err := f.svc.OperatorPending(ctx, c); return err },
		"OperatorInvite":  func(c households.Caller) error { _, err := f.svc.OperatorInvite(ctx, c, newEmail); return err },
		"OperatorRevoke":  func(c households.Caller) error { return f.svc.OperatorRevoke(ctx, c, "x") },
		"OperatorResend":  func(c households.Caller) error { return f.svc.OperatorResend(ctx, c, "x") },
	}
	for name, op := range ops {
		for who, c := range map[string]households.Caller{
			"a member":                               f.ann,
			"no person":                              {Household: f.smiths},
			"a household key":                        {Household: f.smiths, HouseholdKey: true},
			"a household key that names an operator": {Person: rootEmail, Household: f.smiths, HouseholdKey: true},
		} {
			if err := op(c); !errors.Is(err, households.ErrNotMember) {
				t.Errorf("%s as %s = %v, want ErrNotMember", name, who, err)
			}
		}
	}
}

func TestWithoutOperatorsNobodyIsOperator(t *testing.T) {
	f := newFixture(t)
	svc, err := households.New(households.Deps{Households: f.store})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OperatorInvite(context.Background(), f.root, newEmail); !errors.Is(err, households.ErrNotMember) {
		t.Fatalf("OperatorInvite without operators = %v, want ErrNotMember", err)
	}
}

func TestAnOperatorHasNoMemberRightsFromBeingOne(t *testing.T) {
	f := newFixture(t)
	if _, err := f.svc.Members(context.Background(), households.Caller{Person: rootEmail, Household: f.smiths}); !errors.Is(err, households.ErrNotMember) {
		t.Fatalf("Members as an operator who is no member = %v, want ErrNotMember", err)
	}
}

type fakeValues struct {
	v   string
	err error
}

func (f fakeValues) Value(context.Context, settings.Field) (string, error) { return f.v, f.err }

func signupService(t *testing.T, f fixture, v households.SettingValues) *households.Service {
	t.Helper()
	svc, err := households.New(households.Deps{Households: f.store, Settings: v})
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

// ADR-00060: a person in no household starts one while the operator allows it.
func TestSignupCreatesAHouseholdWhileTheSettingIsOn(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	svc := signupService(t, f, fakeValues{v: households.SignupOn})
	h, err := svc.Signup(ctx, households.Caller{Person: newEmail}, "  Newcomers ")
	if err != nil || h.Name != "Newcomers" {
		t.Fatalf("Signup = %+v, %v, want the Newcomers household", h, err)
	}
	got, err := f.store.ForEmail(ctx, newEmail)
	if err != nil || got.ID != h.ID {
		t.Fatalf("ForEmail = %+v, %v, want the new household", got, err)
	}
	if ms, err := f.store.Members(ctx, h.ID); err != nil || len(ms) != 1 || ms[0] != newEmail {
		t.Fatalf("Members = %v, %v, want only the caller", ms, err)
	}
}

func TestSignupOpenFollowsTheSetting(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	for name, c := range map[string]struct {
		v    households.SettingValues
		want bool
	}{
		"on":          {fakeValues{v: households.SignupOn}, true},
		"no settings": {nil, false},
		"never saved": {fakeValues{err: settings.ErrUnset}, false},
		"saved other": {fakeValues{v: "off"}, false},
	} {
		if got, err := signupService(t, f, c.v).SignupOpen(ctx); err != nil || got != c.want {
			t.Errorf("%s: SignupOpen = %v, %v, want %v", name, got, err, c.want)
		}
	}
	boom := errors.New("disk gone")
	if _, err := signupService(t, f, fakeValues{err: boom}).SignupOpen(ctx); !errors.Is(err, boom) {
		t.Errorf("SignupOpen with an unreadable setting = %v, want the read error", err)
	}
}

func TestSignupIsRefusedWhileTheSettingIsOff(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	for name, v := range map[string]households.SettingValues{
		"no settings": nil,
		"never saved": fakeValues{err: settings.ErrUnset},
		"saved other": fakeValues{v: "off"},
	} {
		_, err := signupService(t, f, v).Signup(ctx, households.Caller{Person: newEmail}, "Newcomers")
		if !errors.Is(err, households.ErrSignupClosed) {
			t.Errorf("%s: Signup = %v, want ErrSignupClosed", name, err)
		}
	}
	if _, err := f.store.ForEmail(ctx, newEmail); !errors.Is(err, households.ErrNotFound) {
		t.Errorf("a refused signup left a household behind: %v", err)
	}
}

func TestSignupFailsLoudWhenTheSettingCannotBeRead(t *testing.T) {
	f := newFixture(t)
	boom := errors.New("disk gone")
	_, err := signupService(t, f, fakeValues{err: boom}).Signup(context.Background(), households.Caller{Person: newEmail}, "X")
	if !errors.Is(err, boom) || errors.Is(err, households.ErrSignupClosed) {
		t.Fatalf("Signup = %v, want the read error, not a closed setting", err)
	}
}

func TestSignupRefusesAMemberAndAnonymousCaller(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	svc := signupService(t, f, fakeValues{v: households.SignupOn})
	if _, err := svc.Signup(ctx, households.Caller{Person: annEmail}, "Second"); !errors.Is(err, households.ErrAlreadyMember) {
		t.Errorf("a member: Signup = %v, want ErrAlreadyMember", err)
	}
	if h, err := f.store.ForEmail(ctx, annEmail); err != nil || h.ID != f.smiths.ID {
		t.Errorf("the member's household changed: %+v, %v", h, err)
	}
	if _, err := svc.Signup(ctx, households.Caller{}, "X"); !errors.Is(err, households.ErrNotMember) {
		t.Errorf("no person: Signup = %v, want ErrNotMember", err)
	}
	if _, err := svc.Signup(ctx, households.Caller{Person: newEmail, HouseholdKey: true}, "X"); !errors.Is(err, households.ErrNotMember) {
		t.Errorf("household key: Signup = %v, want ErrNotMember", err)
	}
	if _, err := svc.Signup(ctx, households.Caller{Person: newEmail}, "  "); !errors.Is(err, households.ErrInvalid) {
		t.Errorf("blank name: Signup = %v, want ErrInvalid", err)
	}
}

// ADR-00060: turning the setting off stops new households and leaves the ones
// already made, with their members, as they were.
func TestTurningSignupOffLeavesTheHouseholdsAlreadyMade(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	setting := &switchValues{v: households.SignupOn}
	svc := signupService(t, f, setting)
	h, err := svc.Signup(ctx, households.Caller{Person: newEmail}, "Newcomers")
	if err != nil {
		t.Fatal(err)
	}
	setting.v = ""
	got, err := f.store.ForEmail(ctx, newEmail)
	if err != nil || got.ID != h.ID || got.Name != "Newcomers" {
		t.Fatalf("ForEmail after turning it off = %+v, %v, want the Newcomers household", got, err)
	}
	if ms, err := f.store.Members(ctx, h.ID); err != nil || len(ms) != 1 || ms[0] != newEmail {
		t.Fatalf("Members after turning it off = %v, %v, want the first member", ms, err)
	}
	if _, err := svc.Signup(ctx, households.Caller{Person: "second@example.com"}, "Another"); !errors.Is(err, households.ErrSignupClosed) {
		t.Fatalf("Signup after turning it off = %v, want ErrSignupClosed", err)
	}
}

// switchValues is a setting the test can change between calls.
type switchValues struct{ v string }

func (s *switchValues) Value(context.Context, settings.Field) (string, error) { return s.v, nil }
