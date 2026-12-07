package household

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kaecyra/gobbler/internal/household/householddb"
)

// join adds email to h through a join invitation issued by inviter, an hour
// after the fixture's clock, which it then advances to.
func (f *fixture) join(h Household, inviter, email string) {
	f.t.Helper()
	f.now = f.now.Add(time.Hour)
	code := f.invite(Invite{Kind: KindJoin, Email: email, HouseholdID: h.ID, IssuedBy: inviter})
	if _, err := f.s.Accept(context.Background(), code, email, ""); err != nil {
		f.t.Fatalf("Accept as %s: %v", email, err)
	}
}

func (f *fixture) exec(q string, args ...any) {
	f.t.Helper()
	if _, err := f.s.db.ExecContext(context.Background(), q, args...); err != nil {
		f.t.Fatalf("%s: %v", q, err)
	}
}

func (f *fixture) listing(id int64) Listing {
	f.t.Helper()
	all, err := f.s.ListForOperator(context.Background())
	if err != nil {
		f.t.Fatalf("ListForOperator: %v", err)
	}
	for _, l := range all {
		if l.ID == id {
			return l
		}
	}
	f.t.Fatalf("household %d is not in the operator's list", id)
	return Listing{}
}

func TestListForOperatorFounderIsEarliestRemainingMember(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	h := f.create("Alpha", "ann@example.com")
	f.join(h, "ann@example.com", "bob@example.com")
	f.join(h, "bob@example.com", "cy@example.com")
	f.exec(`INSERT INTO profiles (email, address, display_name, created_at, updated_at) VALUES ('bob@example.com', 'bbbbbbbbbbbbbbbbbbbbbb', 'Bob B', 'x', 'x')`)

	steps := []struct {
		leave     string
		wantEmail string
		wantName  string
	}{
		{"", "ann@example.com", ""},
		{"ann@example.com", "bob@example.com", "Bob B"},
		{"bob@example.com", "cy@example.com", ""},
	}
	for _, st := range steps {
		if st.leave != "" {
			if err := f.s.Leave(ctx, st.leave); err != nil {
				t.Fatalf("Leave(%s): %v", st.leave, err)
			}
		}
		l := f.listing(h.ID)
		if l.FounderEmail != st.wantEmail || l.FounderDisplayName != st.wantName {
			t.Errorf("after %q left: founder = %q %q, want %q %q", st.leave, l.FounderEmail, l.FounderDisplayName, st.wantEmail, st.wantName)
		}
	}
}

func TestListForOperatorFounderTieGoesToTheLowerMemberID(t *testing.T) {
	f := newFixture(t)
	h := f.create("Alpha", "ann@example.com")
	f.join(h, "ann@example.com", "bob@example.com")
	// Bob's row has the higher id; give Ann the later time and both the same,
	// in turn.
	f.exec(`UPDATE household_members SET joined_at = '2026-01-01T00:00:00.000000000Z' WHERE email = 'bob@example.com'`)
	f.exec(`UPDATE household_members SET joined_at = '2026-01-02T00:00:00.000000000Z' WHERE email = 'ann@example.com'`)
	if got := f.listing(h.ID).FounderEmail; got != "bob@example.com" {
		t.Errorf("earlier joined_at: founder = %q, want bob@example.com", got)
	}
	f.exec(`UPDATE household_members SET joined_at = '2026-01-01T00:00:00.000000000Z'`)
	if got := f.listing(h.ID).FounderEmail; got != "ann@example.com" {
		t.Errorf("equal joined_at: founder = %q, want ann@example.com, the lower member id", got)
	}
}

func TestListForOperatorCounts(t *testing.T) {
	f := newFixture(t)
	a := f.create("Alpha", "ann@example.com")
	f.join(a, "ann@example.com", "bob@example.com")
	b := f.create("Beta", "bea@example.com")
	for _, r := range []struct {
		h    Household
		name string
	}{{a, "Stew"}, {a, "Soup"}, {b, "Bread"}} {
		f.exec(`INSERT INTO recipes (household_id, name, created_at, created_by, updated_at, updated_by) VALUES (?, ?, 'x', 'x', 'x', 'x')`, r.h.ID, r.name)
	}
	for _, tc := range []struct {
		h                Household
		members, recipes int64
	}{{a, 2, 2}, {b, 1, 1}} {
		l := f.listing(tc.h.ID)
		if l.Name != tc.h.Name || !l.CreatedAt.Equal(tc.h.CreatedAt) || l.Members != tc.members || l.Recipes != tc.recipes {
			t.Errorf("%s: got %q created %v members %d recipes %d, want %q %v %d %d",
				tc.h.Name, l.Name, l.CreatedAt, l.Members, l.Recipes, tc.h.Name, tc.h.CreatedAt, tc.members, tc.recipes)
		}
	}
}

func TestListForOperatorLLMCostWindows(t *testing.T) {
	f := newFixture(t)
	a := f.create("Alpha", "ann@example.com")
	b := f.create("Beta", "bea@example.com")
	call := func(h Household, age time.Duration, cost sql.NullInt64) {
		at := f.now.Add(-age).UTC().Format(llmCallTimeLayout)
		f.exec(`INSERT INTO llm_calls (called_at, task, provider, model, household_id, input_tokens, output_tokens, latency_ms, outcome, cost_micros)
			VALUES (?, 'text', 'p', 'm', ?, 1, 1, 1, 'ok', ?)`, at, h.ID, cost)
	}
	priced := func(n int64) sql.NullInt64 { return sql.NullInt64{Int64: n, Valid: true} }
	call(a, time.Hour, priced(100))
	call(a, 29*24*time.Hour, priced(20))
	call(a, 2*time.Hour, sql.NullInt64{})
	call(a, 31*24*time.Hour, priced(5))
	call(a, 40*24*time.Hour, sql.NullInt64{})
	call(b, 400*24*time.Hour, priced(7))
	// A call for no household counts for none.
	f.exec(`INSERT INTO llm_calls (called_at, task, provider, model, input_tokens, output_tokens, latency_ms, outcome, cost_micros)
		VALUES (?, 'text', 'p', 'm', 1, 1, 1, 'ok', 1000)`, f.now.UTC().Format(llmCallTimeLayout))

	for _, tc := range []struct {
		h                Household
		recent, lifetime LLMCost
	}{
		{a, LLMCost{Micros: 120, Unpriced: 1, Calls: 3}, LLMCost{Micros: 125, Unpriced: 2, Calls: 5}},
		{b, LLMCost{}, LLMCost{Micros: 7, Calls: 1}},
	} {
		l := f.listing(tc.h.ID)
		if l.RecentCost != tc.recent || l.LifetimeCost != tc.lifetime {
			t.Errorf("%s: recent %+v lifetime %+v, want %+v %+v", tc.h.Name, l.RecentCost, l.LifetimeCost, tc.recent, tc.lifetime)
		}
	}
}

func TestListForOperatorLastSeenIsTheLatestMember(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	h := f.create("Alpha", "ann@example.com")
	f.join(h, "ann@example.com", "bob@example.com")
	if l := f.listing(h.ID); !l.LastSeen.IsZero() {
		t.Fatalf("LastSeen before any request = %v, want zero", l.LastSeen)
	}
	t1 := f.now.Add(time.Hour)
	t2 := t1.Add(3 * time.Hour)
	if err := f.s.RecordSeen(ctx, "bob@example.com", t2, time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := f.s.RecordSeen(ctx, "Ann@Example.com", t1, time.Hour); err != nil {
		t.Fatal(err)
	}
	if got := f.listing(h.ID).LastSeen; !got.Equal(t2) {
		t.Errorf("LastSeen = %v, want %v", got, t2)
	}
}

func TestRecordSeenWritesAtMostOncePerInterval(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	h := f.create("Alpha", "ann@example.com")
	start := f.now
	for _, tc := range []struct {
		at   time.Time
		want time.Time
	}{
		{start, start},
		{start.Add(59 * time.Minute), start},
		{start.Add(time.Hour), start.Add(time.Hour)},
		{start.Add(90 * time.Minute), start.Add(time.Hour)},
	} {
		if err := f.s.RecordSeen(ctx, "ann@example.com", tc.at, time.Hour); err != nil {
			t.Fatal(err)
		}
		if got := f.listing(h.ID).LastSeen; !got.Equal(tc.want) {
			t.Errorf("seen at %v: last_seen_at = %v, want %v", tc.at, got, tc.want)
		}
	}
	if err := f.s.RecordSeen(ctx, "nobody@example.com", start, time.Hour); err != nil {
		t.Errorf("RecordSeen of a non-member = %v, want nil: it changes nothing", err)
	}
}

func TestOperatorActionsRoundTrip(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	h := f.create("Alpha", "ann@example.com")

	if err := f.s.Rename(ctx, h.ID, "  Alpha Two "); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetOperatorNote(ctx, h.ID, "called them\r\nfine"); err != nil {
		t.Fatal(err)
	}
	l := f.listing(h.ID)
	if l.Name != "Alpha Two" || l.OperatorNote != "called them\nfine" || l.Suspended() {
		t.Errorf("after rename and note: %q %q suspended=%v", l.Name, l.OperatorNote, l.Suspended())
	}

	suspendedAt := f.now
	if err := f.s.Suspend(ctx, h.ID); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(time.Hour)
	if err := f.s.Suspend(ctx, h.ID); err != nil {
		t.Fatal(err)
	}
	if l := f.listing(h.ID); !l.SuspendedAt.Equal(suspendedAt) {
		t.Errorf("SuspendedAt = %v, want %v, the first suspension", l.SuspendedAt, suspendedAt)
	}
	if got, err := f.s.IsSuspended(ctx, h.ID); err != nil || !got {
		t.Errorf("IsSuspended = %v, %v, want true", got, err)
	}

	if err := f.s.Unsuspend(ctx, h.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := f.s.IsSuspended(ctx, h.ID); err != nil || got {
		t.Errorf("IsSuspended after Unsuspend = %v, %v, want false", got, err)
	}
	if l := f.listing(h.ID); l.Suspended() || l.Name != "Alpha Two" || l.OperatorNote != "called them\nfine" {
		t.Errorf("after Unsuspend: %+v", l)
	}
}

func TestOperatorActionsRefuse(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	h := f.create("Alpha", "ann@example.com")
	const missing = 9999
	for name, tc := range map[string]struct {
		err  error
		want error
	}{
		"rename blank":         {f.s.Rename(ctx, h.ID, "   "), ErrInvalid},
		"rename missing":       {f.s.Rename(ctx, missing, "X"), ErrNotFound},
		"suspend missing":      {f.s.Suspend(ctx, missing), ErrNotFound},
		"unsuspend missing":    {f.s.Unsuspend(ctx, missing), ErrNotFound},
		"note missing":         {f.s.SetOperatorNote(ctx, missing, "x"), ErrNotFound},
		"is suspended missing": {func() error { _, err := f.s.IsSuspended(ctx, missing); return err }(), ErrNotFound},
	} {
		if !errors.Is(tc.err, tc.want) {
			t.Errorf("%s: err = %v, want %v", name, tc.err, tc.want)
		}
	}
	if got := f.listing(h.ID).Name; got != "Alpha" {
		t.Errorf("name after refused rename = %q, want Alpha", got)
	}
}

// The operator's note must not reach a member: the household type members are
// shown, and the rows of every member-facing household read, have no field
// that could carry it (ADR-00062).
func TestOperatorNoteIsAbsentFromMemberFacingTypes(t *testing.T) {
	for _, typ := range []reflect.Type{
		reflect.TypeFor[Household](),
		reflect.TypeFor[householddb.GetHouseholdByMemberEmailRow](),
		reflect.TypeFor[householddb.GetHouseholdByIDRow](),
		reflect.TypeFor[householddb.GetInvitationForRow](),
		reflect.TypeFor[householddb.GetPendingJoinForSendRow](),
	} {
		for i := range typ.NumField() {
			if name := typ.Field(i).Name; strings.Contains(strings.ToLower(name), "note") {
				t.Errorf("%s has field %s", typ, name)
			}
		}
	}
}

// One household's row read alone is the same row the whole list holds for it,
// and a household that does not exist is ErrNotFound.
func TestOperatorListingIsTheListsRow(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	a := f.create("Alpha", "ann@example.com")
	b := f.create("Beta", "bea@example.com")
	f.join(b, "bea@example.com", "cy@example.com")
	if err := f.s.SetOperatorNote(ctx, b.ID, "call in May"); err != nil {
		t.Fatal(err)
	}
	for _, h := range []Household{a, b} {
		got, err := f.s.OperatorListing(ctx, h.ID)
		if err != nil {
			t.Fatalf("OperatorListing(%d): %v", h.ID, err)
		}
		if want := f.listing(h.ID); !reflect.DeepEqual(got, want) {
			t.Errorf("OperatorListing(%d) = %+v, want the list's row %+v", h.ID, got, want)
		}
	}
	if _, err := f.s.OperatorListing(ctx, 9999); !errors.Is(err, ErrNotFound) {
		t.Errorf("OperatorListing of a household that does not exist = %v, want ErrNotFound", err)
	}
}
