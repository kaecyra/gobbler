package household

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/mail"
	"strings"
	"time"

	"github.com/kaecyra/gobbler/internal/db"
	"github.com/kaecyra/gobbler/internal/household/householddb"
)

// Sentinel errors returned (wrapped) by the Store.
var (
	// ErrNotFound is returned when no household has the member, or when an
	// invitation does not exist or is not addressed to the caller. The two
	// invitation cases are one error so a stranger cannot probe for codes.
	ErrNotFound = errors.New("not found")
	// ErrInvalid is returned for input the store refuses, such as a blank
	// household name or a malformed email.
	ErrInvalid = errors.New("invalid input")
	// ErrAlreadyMember is returned when the email already belongs to a
	// household. The person must leave it first (ADR-00018).
	ErrAlreadyMember = errors.New("already a member of a household; leave the current household first")
	// ErrExpired is returned when an invitation is past its expiry.
	ErrExpired = errors.New("invitation has expired")
	// ErrUsed is returned when an invitation has already been accepted.
	ErrUsed = errors.New("invitation has already been used")
	// ErrRevoked is returned when the issuer revoked the invitation.
	ErrRevoked = errors.New("invitation was revoked")
	// ErrSuspended is returned when a join invitation's household is
	// suspended. The invitation stays pending and can be accepted once the
	// suspension is lifted (ADR-00062).
	ErrSuspended = errors.New("this invitation's household is suspended")
)

// DefaultInvitationTTL is how long an invitation can be accepted when the
// issuer names no other.
const DefaultInvitationTTL = 7 * 24 * time.Hour

// Fixed width, so text comparison in SQL orders timestamps correctly.
const timeLayout = "2006-01-02T15:04:05.000000000Z"

// Household is a tenant. It is what members' pages, MCP and the API see, so it
// never carries the operator's note (ADR-00062).
type Household struct {
	ID        int64
	Name      string
	CreatedAt time.Time
}

// Kind says what accepting an invitation does.
type Kind string

// The invitation kinds (ADR-00018).
const (
	// KindJoin adds the invitee to an existing household.
	KindJoin Kind = "join"
	// KindHousehold creates a household with the invitee as its first member.
	KindHousehold Kind = "household"
)

// Invite describes an invitation to issue.
type Invite struct {
	Kind Kind
	// Email is the address the invitation is for; only a request verified as
	// this email can accept it.
	Email string
	// HouseholdID is the household a join invitation adds to; it must be zero
	// for a household invitation.
	HouseholdID int64
	// IssuedBy is the verified email of the issuer, who alone can revoke it.
	// For a join invitation it must be a member of HouseholdID. That a
	// household invitation's issuer is an operator is the caller's check:
	// operators live in configuration, not here.
	IssuedBy string
	// TTL is how long the invitation stays acceptable; zero means
	// DefaultInvitationTTL.
	TTL time.Duration
}

// Store reads and writes households, members and invitations. It is safe for
// concurrent use.
type Store struct {
	db  *sql.DB
	q   *householddb.Queries
	now func() time.Time
	// rand is where invitation codes are drawn from.
	rand io.Reader
	// leaveHooks run whenever a member stops being one (OnMemberLeave).
	leaveHooks []LeaveHook
}

// New returns a Store over d, which must already be migrated.
func New(d *sql.DB) *Store {
	return &Store{db: d, q: householddb.New(d), now: time.Now, rand: rand.Reader}
}

// LeaveHook acts on an email that has just stopped being a member: removed by
// another member, or left. It runs inside the transaction that took the
// member out and must use tx for every statement, so a failure anywhere
// leaves the member in the household. The email is in its normalised form.
type LeaveHook func(ctx context.Context, tx *sql.Tx, email string) error

// OnMemberLeave registers a hook that Remove and Leave call for the person
// who is no longer a member. Ending that person's sign-in sessions is one
// (ADR-00030): removing a member ends their sessions at once. Register at
// start-up, before the store is shared between goroutines.
func (s *Store) OnMemberLeave(h LeaveHook) {
	s.leaveHooks = append(s.leaveHooks, h)
}

// runLeaveHooks runs the leave hooks for email inside tx.
func (s *Store) runLeaveHooks(ctx context.Context, tx *sql.Tx, email string) error {
	for _, h := range s.leaveHooks {
		if err := h(ctx, tx, email); err != nil {
			return fmt.Errorf("after %s left: %w", email, err)
		}
	}
	return nil
}

// NormalizeEmail trims and lower-cases an email and checks it is a bare
// address, the form every table stores.
func NormalizeEmail(email string) (string, error) {
	e := strings.ToLower(strings.TrimSpace(email))
	a, err := mail.ParseAddress(e)
	if err != nil || a.Address != e || a.Name != "" {
		return "", fmt.Errorf("%w: %q is not an email address", ErrInvalid, email)
	}
	return e, nil
}

func (s *Store) stamp() string { return s.now().UTC().Format(timeLayout) }

func parseTime(v string) (time.Time, error) {
	t, err := time.Parse(timeLayout, v)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse stored time %q: %w", v, err)
	}
	return t, nil
}

// toHousehold builds a Household from the columns a lookup reads. The house
// style is not one of them: only HouseStyle reads it, not every request's
// membership check. Nor are the columns of ADR-00062: the operator's note is
// never a member's to read, and the suspension is IsSuspended's, so the
// membership lookup reads only the columns of 00007, which tests that stop the
// schema part-way still run it on.
func toHousehold(id int64, name, createdAt string) (Household, error) {
	created, err := parseTime(createdAt)
	if err != nil {
		return Household{}, err
	}
	return Household{ID: id, Name: name, CreatedAt: created}, nil
}

// ForEmail returns the household the email is a member of, or ErrNotFound. A
// request's household comes from here and from nowhere else (ADR-00018).
func (s *Store) ForEmail(ctx context.Context, email string) (Household, error) {
	e, err := NormalizeEmail(email)
	if err != nil {
		return Household{}, err
	}
	return lookup(ctx, s.q, e)
}

// lookup is ForEmail for an already normalised email, on any queries handle.
func lookup(ctx context.Context, q *householddb.Queries, email string) (Household, error) {
	row, err := q.GetHouseholdByMemberEmail(ctx, email)
	if errors.Is(err, sql.ErrNoRows) {
		return Household{}, fmt.Errorf("%w: no household for %s", ErrNotFound, email)
	}
	if err != nil {
		return Household{}, fmt.Errorf("find household of %s: %w", email, err)
	}
	return toHousehold(row.ID, row.Name, row.CreatedAt)
}

// Members returns the emails of the household's members, oldest first.
func (s *Store) Members(ctx context.Context, householdID int64) ([]string, error) {
	emails, err := s.q.ListMemberEmails(ctx, householdID)
	if err != nil {
		return nil, fmt.Errorf("list members of household %d: %w", householdID, err)
	}
	return emails, nil
}

// Create starts a household with first as its only member. A person who
// already belongs to a household gets ErrAlreadyMember and nothing is created.
// Reaching a household through an invitation is Accept; a person who starts
// one from a shared recipe page (ADR-00060) is created here too, by the
// service that checks the operator's sign-up setting first. Accept's
// household invitation runs the same create.
func (s *Store) Create(ctx context.Context, name, first string) (Household, error) {
	var h Household
	err := db.WithTx(ctx, s.db, s.q, func(q *householddb.Queries, _ *sql.Tx) (err error) {
		h, err = s.create(ctx, q, name, first)
		return err
	})
	return h, err
}

// householdName is the rule every household name meets, whoever sets it:
// trimmed, and not empty.
func householdName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", fmt.Errorf("%w: a household needs a name", ErrInvalid)
	}
	return name, nil
}

func (s *Store) create(ctx context.Context, q *householddb.Queries, name, first string) (Household, error) {
	name, err := householdName(name)
	if err != nil {
		return Household{}, err
	}
	e, err := NormalizeEmail(first)
	if err != nil {
		return Household{}, err
	}
	stamp := s.stamp()
	id, err := q.InsertHousehold(ctx, householddb.InsertHouseholdParams{Name: name, CreatedAt: stamp})
	if err != nil {
		return Household{}, fmt.Errorf("insert household: %w", err)
	}
	if err := s.addMember(ctx, q, id, e, stamp); err != nil {
		return Household{}, err
	}
	created, err := parseTime(stamp)
	if err != nil {
		return Household{}, err
	}
	return Household{ID: id, Name: name, CreatedAt: created}, nil
}

// addMember relies on the schema's UNIQUE (email) for one household per
// person, so a concurrent pair of joins cannot both succeed.
func (s *Store) addMember(ctx context.Context, q *householddb.Queries, householdID int64, email, stamp string) error {
	err := q.InsertMember(ctx, householddb.InsertMemberParams{HouseholdID: householdID, Email: email, JoinedAt: stamp})
	return db.WrapWrite("add member "+email, err, ErrAlreadyMember, db.ConstraintUnique)
}

// Invite issues an invitation and returns its code, the only name the
// invitation has outside the database (ADR-00028).
func (s *Store) Invite(ctx context.Context, in Invite) (string, error) {
	e, err := NormalizeEmail(in.Email)
	if err != nil {
		return "", err
	}
	issuer, err := NormalizeEmail(in.IssuedBy)
	if err != nil {
		return "", err
	}
	ttl := in.TTL
	switch {
	case ttl < 0:
		return "", fmt.Errorf("%w: invitation lifetime %s is negative", ErrInvalid, ttl)
	case ttl == 0:
		ttl = DefaultInvitationTTL
	}
	now := s.now().UTC()
	created, expires := now.Format(timeLayout), now.Add(ttl).Format(timeLayout)
	switch in.Kind {
	case KindJoin:
		if in.HouseholdID == 0 {
			return "", fmt.Errorf("%w: a join invitation names a household", ErrInvalid)
		}
		// Membership is checked by the INSERT itself, so the issuer cannot be
		// removed between the check and the write. Only a member can invite
		// into a household; say so without revealing whether it exists.
		code, err := s.issue(ctx, func(q *householddb.Queries, code string) (string, error) {
			return q.InsertJoinInvitation(ctx, householddb.InsertJoinInvitationParams{
				Code: code, Email: e, HouseholdID: sql.NullInt64{Int64: in.HouseholdID, Valid: true}, IssuedBy: issuer,
				CreatedAt: created, ExpiresAt: expires,
			})
		})
		if errors.Is(err, sql.ErrNoRows) {
			return "", fmt.Errorf("%w: %s is not a member of household %d", ErrNotFound, issuer, in.HouseholdID)
		}
		return code, err
	case KindHousehold:
		if in.HouseholdID != 0 {
			return "", fmt.Errorf("%w: a household invitation names no household", ErrInvalid)
		}
	default:
		return "", fmt.Errorf("%w: unknown invitation kind %q", ErrInvalid, in.Kind)
	}
	return s.issue(ctx, func(q *householddb.Queries, code string) (string, error) {
		return q.InsertInvitation(ctx, householddb.InsertInvitationParams{
			Code: code, Kind: string(in.Kind), Email: e, IssuedBy: issuer, CreatedAt: created, ExpiresAt: expires,
		})
	})
}

// issue runs insert with a freshly drawn code and returns the code it
// stored. A code already taken is redrawn, never reported (ADR-00028). The
// code is the only UNIQUE column of invitations besides the key the database
// assigns, so a UNIQUE violation here is a code collision.
func (s *Store) issue(ctx context.Context, insert func(q *householddb.Queries, code string) (string, error)) (string, error) {
	for range codeDraws {
		code, err := newCode(s.rand)
		if err != nil {
			return "", err
		}
		var got string
		err = db.WithTx(ctx, s.db, s.q, func(q *householddb.Queries, _ *sql.Tx) error {
			var err error
			got, err = insert(q, code)
			return db.WrapWrite("insert invitation", err, errCodeTaken, db.ConstraintUnique)
		})
		if errors.Is(err, errCodeTaken) {
			continue
		}
		return got, err
	}
	return "", fmt.Errorf("insert invitation: %d codes in a row were already in use", codeDraws)
}

// Accept uses the invitation named by code on behalf of the verified email,
// and returns the household the person now belongs to. householdName names
// the new household of a household invitation and is ignored for a join
// invitation.
//
// The invitation is claimed in one conditional UPDATE, so of two concurrent
// accepts exactly one succeeds. When the person already belongs to a household
// the claim is rolled back with the rest, leaving the invitation usable after
// they leave. The claim also refuses a join invitation whose household is
// suspended, with ErrSuspended, in the same statement, so a suspension that
// commits before it always wins (ADR-00062); the invitation stays pending.
func (s *Store) Accept(ctx context.Context, code, email, householdName string) (Household, error) {
	e, err := NormalizeEmail(email)
	if err != nil {
		return Household{}, err
	}
	var h Household
	err = db.WithTx(ctx, s.db, s.q, func(q *householddb.Queries, _ *sql.Tx) error {
		now := s.stamp()
		claim, err := q.ClaimInvitation(ctx, householddb.ClaimInvitationParams{
			Now: sql.NullString{String: now, Valid: true}, Code: code, Email: e,
		})
		if errors.Is(err, sql.ErrNoRows) {
			return s.whyNotAcceptable(ctx, q, code, e, now)
		}
		if err != nil {
			return fmt.Errorf("claim invitation %s: %w", code, err)
		}
		if _, err := lookup(ctx, q, e); err == nil {
			return fmt.Errorf("accept invitation %s: %w", code, ErrAlreadyMember)
		} else if !errors.Is(err, ErrNotFound) {
			return err
		}
		if Kind(claim.Kind) == KindHousehold {
			h, err = s.create(ctx, q, householdName, e)
			return err
		}
		row, err := q.GetHouseholdByID(ctx, claim.HouseholdID.Int64)
		if err != nil {
			return fmt.Errorf("load household %d of invitation %s: %w", claim.HouseholdID.Int64, code, err)
		}
		if h, err = toHousehold(row.ID, row.Name, row.CreatedAt); err != nil {
			return err
		}
		return s.addMember(ctx, q, h.ID, e, s.stamp())
	})
	return h, err
}

// whyNotAcceptable explains a claim made at now that matched nothing. An
// invitation that is missing or addressed to someone else is ErrNotFound
// either way.
func (s *Store) whyNotAcceptable(ctx context.Context, q *householddb.Queries, code, email, now string) error {
	inv, err := q.GetInvitation(ctx, code)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && inv.Email != email) {
		return fmt.Errorf("%w: invitation %s", ErrNotFound, code)
	}
	if err != nil {
		return fmt.Errorf("load invitation %s: %w", code, err)
	}
	switch {
	case inv.AcceptedAt.Valid:
		return fmt.Errorf("invitation %s: %w", code, ErrUsed)
	case inv.RevokedAt.Valid:
		return fmt.Errorf("invitation %s: %w", code, ErrRevoked)
	}
	// The same comparison the claim made, at the claim's own time, so an
	// invitation that expired is never reported as waiting on a suspension.
	if inv.ExpiresAt <= now || !inv.HouseholdID.Valid {
		return fmt.Errorf("invitation %s: %w", code, ErrExpired)
	}
	// Live, unused and unrevoked, so the claim's last condition refused it:
	// the household is suspended.
	return fmt.Errorf("invitation %s into household %d: %w", code, inv.HouseholdID.Int64, ErrSuspended)
}

// Revoke withdraws the invitation named by code before it is accepted. Only
// the person who issued it can; anyone else, and an invitation already used or
// revoked, gets ErrNotFound.
func (s *Store) Revoke(ctx context.Context, code, issuedBy string) error {
	issuer, err := NormalizeEmail(issuedBy)
	if err != nil {
		return err
	}
	var n int64
	err = db.WithTx(ctx, s.db, s.q, func(q *householddb.Queries, _ *sql.Tx) error {
		var err error
		n, err = q.RevokeInvitation(ctx, householddb.RevokeInvitationParams{
			Now: sql.NullString{String: s.stamp(), Valid: true}, Code: code, IssuedBy: issuer,
		})
		return err
	})
	if err != nil {
		return fmt.Errorf("revoke invitation %s: %w", code, err)
	}
	if n == 0 {
		return fmt.Errorf("%w: invitation %s", ErrNotFound, code)
	}
	return nil
}
