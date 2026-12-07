package households_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/kaecyra/gobbler/internal/api/households"
	"github.com/kaecyra/gobbler/internal/config"
)

// adminFixture is the service's fixture with the operator's administration
// over the same store, and a log the tests read.
type adminFixture struct {
	fixture
	admin *households.Admin
	log   *bytes.Buffer
}

func newAdminFixture(t *testing.T) adminFixture {
	t.Helper()
	f := newFixture(t)
	var buf bytes.Buffer
	svc, err := households.New(households.Deps{
		Households: f.store, Operators: config.Operator{Emails: []string{rootEmail}},
		Logger: slog.New(slog.NewJSONHandler(&buf, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	admin, err := svc.Admin(f.store, nil)
	if err != nil {
		t.Fatal(err)
	}
	return adminFixture{fixture: f, admin: admin, log: &buf}
}

func TestAdminRequiresTheStore(t *testing.T) {
	f := newFixture(t)
	if _, err := f.svc.Admin(nil, nil); err == nil {
		t.Fatal("Admin without a store = nil, want an error")
	}
}

// Every administration operation, as a function of the Caller.
func adminOps(f adminFixture) map[string]func(c households.Caller) error {
	ctx := context.Background()
	id := f.smiths.ID
	return map[string]func(c households.Caller) error{
		"List":      func(c households.Caller) error { _, err := f.admin.List(ctx, c); return err },
		"Get":       func(c households.Caller) error { _, err := f.admin.Get(ctx, c, id); return err },
		"Rename":    func(c households.Caller) error { return f.admin.Rename(ctx, c, id, "Taken") },
		"SetNote":   func(c households.Caller) error { return f.admin.SetNote(ctx, c, id, "n") },
		"Suspend":   func(c households.Caller) error { return f.admin.Suspend(ctx, c, id) },
		"Unsuspend": func(c households.Caller) error { return f.admin.Unsuspend(ctx, c, id) },
		"Delete":    func(c households.Caller) error { return f.admin.Delete(ctx, c, id, "Smiths") },
	}
}

func TestANonOperatorIsRefusedTheAdministration(t *testing.T) {
	f := newAdminFixture(t)
	key := households.Caller{Person: rootEmail, HouseholdKey: true}
	for name, op := range adminOps(f) {
		for who, c := range map[string]households.Caller{"member": f.ann, "nobody": {}, "household key": key} {
			if err := op(c); !errors.Is(err, households.ErrNotMember) {
				t.Errorf("%s by %s = %v, want ErrNotMember", name, who, err)
			}
		}
	}
	list, err := f.admin.List(context.Background(), f.root)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range list {
		if l.ID == f.smiths.ID && (l.Name != "Smiths" || l.Suspended() || l.OperatorNote != "") {
			t.Errorf("a refused operation changed the household: %+v", l)
		}
	}
	if f.log.Len() != 0 {
		t.Errorf("a refused operation was logged as done:\n%s", f.log)
	}
}

func listing(t *testing.T, f adminFixture, id int64) households.Listing {
	t.Helper()
	list, err := f.admin.List(context.Background(), f.root)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range list {
		if l.ID == id {
			return l
		}
	}
	t.Fatalf("household %d is not listed", id)
	return households.Listing{}
}

// Each action is done, shows on the list and is logged with the operator, the
// household and the action, and the note's text is not.
func TestEachAdministrationActionRoundTripsAndIsLogged(t *testing.T) {
	ctx := context.Background()
	f := newAdminFixture(t)
	const secret = "owes for the disk"

	if err := f.admin.Rename(ctx, f.root, f.smiths.ID, "Smith Family"); err != nil {
		t.Fatal(err)
	}
	if err := f.admin.SetNote(ctx, f.root, f.smiths.ID, secret); err != nil {
		t.Fatal(err)
	}
	if err := f.admin.Suspend(ctx, f.root, f.smiths.ID); err != nil {
		t.Fatal(err)
	}
	l := listing(t, f, f.smiths.ID)
	if l.Name != "Smith Family" || l.OperatorNote != secret || !l.Suspended() {
		t.Fatalf("after rename, note and suspend: %+v", l)
	}
	if err := f.admin.Unsuspend(ctx, f.root, f.smiths.ID); err != nil {
		t.Fatal(err)
	}
	if listing(t, f, f.smiths.ID).Suspended() {
		t.Error("still suspended after unsuspend")
	}
	if err := f.admin.Rename(ctx, f.root, f.smiths.ID, "  "); !errors.Is(err, households.ErrInvalid) {
		t.Errorf("rename to blank = %v, want ErrInvalid", err)
	}
	if got, err := f.admin.Get(ctx, f.root, f.smiths.ID); err != nil || got.Name != "Smith Family" || got.OperatorNote != secret {
		t.Errorf("Get = %+v, %v; want the renamed household with its note", got, err)
	}
	if _, err := f.admin.Get(ctx, f.root, 9999); !errors.Is(err, households.ErrNotFound) {
		t.Errorf("get a household that does not exist = %v, want ErrNotFound", err)
	}
	if err := f.admin.Suspend(ctx, f.root, 9999); !errors.Is(err, households.ErrNotFound) {
		t.Errorf("suspend a household that does not exist = %v, want ErrNotFound", err)
	}

	var actions []string
	for _, line := range strings.Split(strings.TrimSpace(f.log.String()), "\n") {
		var rec struct {
			Operator    string `json:"operator"`
			HouseholdID int64  `json:"household_id"`
			Action      string `json:"action"`
		}
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		if rec.Operator != rootEmail || rec.HouseholdID != f.smiths.ID {
			t.Errorf("log line %s does not name the operator and the household", line)
		}
		actions = append(actions, rec.Action)
	}
	if got := strings.Join(actions, ","); got != "rename,set_note,suspend,unsuspend" {
		t.Errorf("logged actions = %s, want each successful action once", got)
	}
	if strings.Contains(f.log.String(), secret) {
		t.Errorf("the note's text was logged:\n%s", f.log)
	}
}

// pictureReaper records what the delete asks of it.
type pictureReaper struct{ collected []int64 }

func (r *pictureReaper) CollectHousehold(_ context.Context, _ *sql.Tx, id int64) ([]string, error) {
	r.collected = append(r.collected, id)
	return nil, nil
}

func (r *pictureReaper) Remove(context.Context, []string) {}

// The operator deletes a household that still has several members, only by
// typing its name, and the household's pictures go with it.
func TestTheOperatorDeletesAHouseholdByItsName(t *testing.T) {
	ctx := context.Background()
	f := newAdminFixture(t)
	reaper := &pictureReaper{}
	admin, err := f.svc.Admin(f.store, reaper)
	if err != nil {
		t.Fatal(err)
	}
	code, err := f.svc.Invite(ctx, f.ann, annaEmail)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Accept(ctx, households.Caller{Person: annaEmail}, code, ""); err != nil {
		t.Fatal(err)
	}
	for _, typed := range []string{"", "smiths", "Joneses"} {
		if err := admin.Delete(ctx, f.root, f.smiths.ID, typed); !errors.Is(err, households.ErrConfirmation) {
			t.Errorf("delete typing %q = %v, want ErrConfirmation", typed, err)
		}
	}
	if _, err := f.store.ForEmail(ctx, annEmail); err != nil {
		t.Fatalf("a refused delete removed the household: %v", err)
	}
	if err := admin.Delete(ctx, f.root, f.smiths.ID, "Smiths"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	for _, e := range []string{annEmail, annaEmail} {
		if _, err := f.store.ForEmail(ctx, e); !errors.Is(err, households.ErrNotFound) {
			t.Errorf("%s still belongs to a household: %v", e, err)
		}
	}
	if len(reaper.collected) != 1 || reaper.collected[0] != f.smiths.ID {
		t.Errorf("pictures collected for %v, want the deleted household", reaper.collected)
	}
	if _, err := f.store.ForEmail(ctx, joEmail); err != nil {
		t.Errorf("another household was touched: %v", err)
	}
	if err := admin.Delete(ctx, f.root, f.smiths.ID, "Smiths"); !errors.Is(err, households.ErrNotFound) {
		t.Errorf("deleting it again = %v, want ErrNotFound", err)
	}
}
