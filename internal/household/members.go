package household

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/kaecyra/gobbler/internal/db"
	"github.com/kaecyra/gobbler/internal/household/householddb"
)

// Sentinel errors for the member actions.
var (
	// ErrLastMember is returned when the only member of a household tries to
	// leave it. They must delete the household instead (ADR-00018).
	ErrLastMember = errors.New("you are the last member; delete the household instead of leaving it")
	// ErrNotLastMember is returned when a member tries to delete a household
	// that has other members. Only the last member can.
	ErrNotLastMember = errors.New("only the last member can delete the household")
	// ErrConfirmation is returned when the name typed to confirm a deletion is
	// not the household's name.
	ErrConfirmation = errors.New("the name typed does not match the household's name")
)

// Invitation is an invitation as the pages show it.
type Invitation struct {
	// Code is the invitation's only identifier outside the database
	// (ADR-00028); links and forms name it.
	Code string
	Kind Kind
	// Email is the address the invitation is for.
	Email    string
	IssuedBy string
	// HouseholdID and HouseholdName are those of a join invitation's household;
	// both are zero for a household invitation. HouseholdName is filled only by
	// InvitationFor.
	HouseholdID   int64
	HouseholdName string
	CreatedAt     time.Time
	ExpiresAt     time.Time
	// EmailedAt is when the invitation's email last went out; zero when it
	// never has, including when mail was not configured (ADR-00055).
	EmailedAt time.Time
	// EmailError is why the latest send failed; empty after a success or when
	// none was attempted.
	EmailError string
}

func toInvitation(code, kind, email string, household sql.NullInt64, issuedBy, created, expires string, emailedAt, emailErr sql.NullString) (Invitation, error) {
	c, err := parseTime(created)
	if err != nil {
		return Invitation{}, err
	}
	e, err := parseTime(expires)
	if err != nil {
		return Invitation{}, err
	}
	inv := Invitation{Code: code, Kind: Kind(kind), Email: email, HouseholdID: household.Int64, IssuedBy: issuedBy, CreatedAt: c, ExpiresAt: e, EmailError: emailErr.String}
	if emailedAt.Valid {
		if inv.EmailedAt, err = parseTime(emailedAt.String); err != nil {
			return Invitation{}, err
		}
	}
	return inv, nil
}

// PendingForHousehold returns the join invitations into the household that can
// still be accepted, oldest first.
func (s *Store) PendingForHousehold(ctx context.Context, householdID int64) ([]Invitation, error) {
	rows, err := s.q.ListPendingJoinInvitations(ctx, householddb.ListPendingJoinInvitationsParams{
		HouseholdID: sql.NullInt64{Int64: householdID, Valid: true}, Now: s.stamp(),
	})
	if err != nil {
		return nil, fmt.Errorf("list invitations of household %d: %w", householdID, err)
	}
	out := make([]Invitation, 0, len(rows))
	for _, r := range rows {
		inv, err := toInvitation(r.Code, r.Kind, r.Email, r.HouseholdID, r.IssuedBy, r.CreatedAt, r.ExpiresAt, r.EmailedAt, r.EmailError)
		if err != nil {
			return nil, err
		}
		out = append(out, inv)
	}
	return out, nil
}

// PendingHouseholdInvitations returns the household invitations issuer has
// issued that can still be accepted, oldest first. They name no household and
// say nothing about any.
func (s *Store) PendingHouseholdInvitations(ctx context.Context, issuer string) ([]Invitation, error) {
	e, err := NormalizeEmail(issuer)
	if err != nil {
		return nil, err
	}
	rows, err := s.q.ListPendingHouseholdInvitations(ctx, householddb.ListPendingHouseholdInvitationsParams{
		IssuedBy: e, Now: s.stamp(),
	})
	if err != nil {
		return nil, fmt.Errorf("list household invitations of %s: %w", e, err)
	}
	out := make([]Invitation, 0, len(rows))
	for _, r := range rows {
		inv, err := toInvitation(r.Code, r.Kind, r.Email, r.HouseholdID, r.IssuedBy, r.CreatedAt, r.ExpiresAt, r.EmailedAt, r.EmailError)
		if err != nil {
			return nil, err
		}
		out = append(out, inv)
	}
	return out, nil
}

// InvitationFor returns the invitation named by code for the verified email
// it is addressed to. A missing invitation and one addressed to someone else
// are both ErrNotFound; one that can no longer be accepted is ErrUsed,
// ErrRevoked or ErrExpired, as Accept would say.
func (s *Store) InvitationFor(ctx context.Context, code, email string) (Invitation, error) {
	e, err := NormalizeEmail(email)
	if err != nil {
		return Invitation{}, err
	}
	r, err := s.q.GetInvitationFor(ctx, householddb.GetInvitationForParams{Code: code, Email: e})
	if errors.Is(err, sql.ErrNoRows) {
		return Invitation{}, fmt.Errorf("%w: invitation %s", ErrNotFound, code)
	}
	if err != nil {
		return Invitation{}, fmt.Errorf("load invitation %s: %w", code, err)
	}
	inv, err := toInvitation(r.Code, r.Kind, r.Email, r.HouseholdID, r.IssuedBy, r.CreatedAt, r.ExpiresAt, sql.NullString{}, sql.NullString{})
	if err != nil {
		return Invitation{}, err
	}
	inv.HouseholdName = r.HouseholdName
	switch {
	case r.AcceptedAt.Valid:
		return Invitation{}, fmt.Errorf("invitation %s: %w", code, ErrUsed)
	case r.RevokedAt.Valid:
		return Invitation{}, fmt.Errorf("invitation %s: %w", code, ErrRevoked)
	case !inv.ExpiresAt.After(s.now()):
		return Invitation{}, fmt.Errorf("invitation %s: %w", code, ErrExpired)
	}
	return inv, nil
}

// Remove takes target out of the household on behalf of by, who must be
// another member of it. A target that is not in the household, and a remover
// who is not, are both ErrNotFound, so the answer says nothing about other
// households; removing oneself is ErrInvalid (that is Leave). The target's
// invitations into the household are withdrawn and the leave hooks run
// (OnMemberLeave), all in one transaction.
func (s *Store) Remove(ctx context.Context, householdID int64, by, target string) error {
	remover, err := NormalizeEmail(by)
	if err != nil {
		return err
	}
	t, err := NormalizeEmail(target)
	if err != nil {
		return err
	}
	if remover == t {
		return fmt.Errorf("%w: use leave to remove yourself", ErrInvalid)
	}
	err = db.WithTx(ctx, s.db, s.q, func(q *householddb.Queries, tx *sql.Tx) error {
		n, err := q.RemoveMember(ctx, householddb.RemoveMemberParams{HouseholdID: householdID, Target: t, RemovedBy: remover})
		if err != nil {
			return fmt.Errorf("remove %s from household %d: %w", t, householdID, err)
		}
		if n == 0 {
			return fmt.Errorf("%w: %s is not in household %d", ErrNotFound, t, householdID)
		}
		if err := s.revokeIssued(ctx, q, t, householdID); err != nil {
			return err
		}
		return s.runLeaveHooks(ctx, tx, t)
	})
	return err
}

// revokeIssued withdraws the open join invitations issuer made into the
// household, for a member who is no longer in it.
func (s *Store) revokeIssued(ctx context.Context, q *householddb.Queries, issuer string, householdID int64) error {
	err := q.RevokeMemberInvitations(ctx, householddb.RevokeMemberInvitationsParams{
		Now: sql.NullString{String: s.stamp(), Valid: true}, IssuedBy: issuer, HouseholdID: sql.NullInt64{Int64: householdID, Valid: true},
	})
	if err != nil {
		return fmt.Errorf("revoke invitations of %s into household %d: %w", issuer, householdID, err)
	}
	return nil
}

// Leave takes the email out of its household, withdraws the invitations it
// issued into it and runs the leave hooks (OnMemberLeave). The household's
// last member is refused with ErrLastMember; someone in no household gets
// ErrNotFound.
func (s *Store) Leave(ctx context.Context, email string) error {
	e, err := NormalizeEmail(email)
	if err != nil {
		return err
	}
	left := true
	err = db.WithTx(ctx, s.db, s.q, func(q *householddb.Queries, tx *sql.Tx) error {
		hid, err := q.LeaveHousehold(ctx, e)
		if errors.Is(err, sql.ErrNoRows) {
			left = false
			return nil
		}
		if err != nil {
			return fmt.Errorf("leave household as %s: %w", e, err)
		}
		if err := s.revokeIssued(ctx, q, e, hid); err != nil {
			return err
		}
		return s.runLeaveHooks(ctx, tx, e)
	})
	if err != nil || left {
		return err
	}
	if _, err := lookup(ctx, s.q, e); err != nil {
		return err
	}
	return fmt.Errorf("%s: %w", e, ErrLastMember)
}

// Delete removes the household and, through the schema's cascades, everything
// it holds. by must be a member and the household's only one, and confirm must
// be the household's name (ADR-00018). The checks and the delete are one
// transaction, so a member joining meanwhile cannot lose a household they just
// entered.
func (s *Store) Delete(ctx context.Context, householdID int64, by, confirm string) error {
	return s.DeleteWithPictures(ctx, householdID, by, confirm, nil)
}

// PictureReaper finds and deletes a household's picture objects (ADR-00039,
// Storing). *picture.Reaper satisfies it; this package cannot import that one.
type PictureReaper interface {
	// CollectHousehold returns the object keys of every recipe picture and
	// draft candidate of the household, read in tx before the delete.
	CollectHousehold(ctx context.Context, tx *sql.Tx, householdID int64) ([]string, error)
	// Remove deletes the objects once the delete has committed. A failure to
	// delete one is its own to log; it never fails the household's deletion.
	Remove(ctx context.Context, keys []string)
}

// DeleteWithPictures is Delete that also deletes the household's picture
// objects from the media store. The keys are collected before the cascade, in
// the delete's transaction, and the objects removed after it commits
// (ADR-00039). r nil leaves the objects alone, which is what Delete does.
func (s *Store) DeleteWithPictures(ctx context.Context, householdID int64, by, confirm string, r PictureReaper) error {
	e, err := NormalizeEmail(by)
	if err != nil {
		return err
	}
	return s.deleteHousehold(ctx, householdID, confirm, r, func(q *householddb.Queries) (string, error) {
		mine, err := lookup(ctx, q, e)
		if errors.Is(err, ErrNotFound) || (err == nil && mine.ID != householdID) {
			return "", fmt.Errorf("%w: %s is not a member of household %d", ErrNotFound, e, householdID)
		}
		if err != nil {
			return "", err
		}
		members, err := q.CountMembers(ctx, householdID)
		if err != nil {
			return "", fmt.Errorf("count members of household %d: %w", householdID, err)
		}
		if members > 1 {
			return "", fmt.Errorf("household %d: %w", householdID, ErrNotLastMember)
		}
		return mine.Name, nil
	})
}

// OperatorDeleteWithPictures deletes the household for the operator
// (ADR-00062): the same deletion a member's DeleteWithPictures runs, with
// the same cascade and picture cleanup, but with no member or last-member
// check, since the operator need not belong to the household and its members
// may remain. confirm must still be the household's name. A household that
// does not exist is ErrNotFound.
//
// Like a member's delete it runs no leave hooks: the members' sessions, API
// keys and OAuth grants are not revoked by a hook here. Keys and grants are
// the household's and go with its cascade; a remaining session carries an
// email that now belongs to no household, which the membership middleware
// admits only to the non-member pages.
func (s *Store) OperatorDeleteWithPictures(ctx context.Context, householdID int64, confirm string, r PictureReaper) error {
	return s.deleteHousehold(ctx, householdID, confirm, r, func(q *householddb.Queries) (string, error) {
		row, err := q.GetHouseholdByID(ctx, householdID)
		if err != nil {
			return "", fmt.Errorf("read household %d: %w", householdID, err)
		}
		return row.Name, nil
	})
}

// deleteHousehold is the one household deletion. In a transaction it locks the
// household, asks check for its name (check refuses the caller, if it must),
// compares confirm with that name, collects the picture keys and deletes the
// row, from which everything the household holds cascades. The pictures are
// removed after the commit (ADR-00039); r nil leaves them alone.
func (s *Store) deleteHousehold(ctx context.Context, householdID int64, confirm string, r PictureReaper,
	check func(q *householddb.Queries) (string, error)) error {
	var keys []string
	err := db.WithTx(ctx, s.db, s.q, func(q *householddb.Queries, tx *sql.Tx) error {
		n, err := q.TouchHousehold(ctx, householdID)
		if err != nil {
			return fmt.Errorf("lock household %d: %w", householdID, err)
		}
		if n == 0 {
			return fmt.Errorf("%w: household %d", ErrNotFound, householdID)
		}
		name, err := check(q)
		if err != nil {
			return err
		}
		if strings.TrimSpace(confirm) != name {
			return fmt.Errorf("household %d: %w", householdID, ErrConfirmation)
		}
		if r != nil {
			if keys, err = r.CollectHousehold(ctx, tx, householdID); err != nil {
				return err
			}
		}
		if _, err := q.DeleteHousehold(ctx, householdID); err != nil {
			return fmt.Errorf("delete household %d: %w", householdID, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if r != nil {
		r.Remove(ctx, keys)
	}
	return nil
}

// InvalidReason returns the message of an error caused by input the store
// refused, such as a malformed email, and whether err is one. Those messages
// are written by the store for the person who typed the input; nothing else
// is safe to show.
func InvalidReason(err error) (string, bool) {
	if errors.Is(err, ErrInvalid) {
		return err.Error(), true
	}
	return "", false
}

// PendingJoinForSend returns the join invitation code into the household if it
// can still be accepted, with the household's name, for the service to email
// (ADR-00055). Any other invitation, including one into another household, is
// ErrNotFound.
//
// Its errors never hold the code: the caller has it, and the code is the
// credential that admits the invitee (ADR-00028), so an error that is logged
// must not carry it.
func (s *Store) PendingJoinForSend(ctx context.Context, householdID int64, code string) (Invitation, error) {
	r, err := s.q.GetPendingJoinForSend(ctx, householddb.GetPendingJoinForSendParams{
		Code: code, HouseholdID: sql.NullInt64{Int64: householdID, Valid: true}, Now: s.stamp(),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return Invitation{}, fmt.Errorf("%w: pending invitation", ErrNotFound)
	}
	if err != nil {
		return Invitation{}, fmt.Errorf("load pending invitation: %w", err)
	}
	inv, err := toInvitation(r.Code, r.Kind, r.Email, r.HouseholdID, r.IssuedBy, r.CreatedAt, r.ExpiresAt, r.EmailedAt, r.EmailError)
	if err != nil {
		return Invitation{}, err
	}
	inv.HouseholdName = r.HouseholdName
	return inv, nil
}

// PendingHouseholdForSend returns the household invitation code if issuer
// issued it and it can still be accepted. Any other is ErrNotFound.
func (s *Store) PendingHouseholdForSend(ctx context.Context, issuer, code string) (Invitation, error) {
	e, err := NormalizeEmail(issuer)
	if err != nil {
		return Invitation{}, err
	}
	r, err := s.q.GetPendingHouseholdForSend(ctx, householddb.GetPendingHouseholdForSendParams{Code: code, IssuedBy: e, Now: s.stamp()})
	if errors.Is(err, sql.ErrNoRows) {
		return Invitation{}, fmt.Errorf("%w: pending invitation", ErrNotFound)
	}
	if err != nil {
		return Invitation{}, fmt.Errorf("load pending invitation: %w", err)
	}
	return toInvitation(r.Code, r.Kind, r.Email, r.HouseholdID, r.IssuedBy, r.CreatedAt, r.ExpiresAt, r.EmailedAt, r.EmailError)
}

// MaxEmailErrorBytes bounds the send error kept on an invitation, so a
// provider's long reply cannot fill the row.
const MaxEmailErrorBytes = 500

// RecordEmail notes the outcome of sending the invitation's email: a nil sendErr
// stores the time it went out and clears the last error, any other keeps the
// time of the last success and stores the error's text (ADR-00055).
func (s *Store) RecordEmail(ctx context.Context, code string, sendErr error) error {
	var n int64
	err := db.WithTx(ctx, s.db, s.q, func(q *householddb.Queries, _ *sql.Tx) error {
		var err error
		if sendErr == nil {
			n, err = q.RecordEmailSent(ctx, householddb.RecordEmailSentParams{EmailedAt: sql.NullString{String: s.stamp(), Valid: true}, Code: code})
		} else {
			msg := strings.ToValidUTF8(sendErr.Error(), "")
			if len(msg) > MaxEmailErrorBytes {
				msg = strings.ToValidUTF8(msg[:MaxEmailErrorBytes], "")
			}
			n, err = q.RecordEmailFailed(ctx, householddb.RecordEmailFailedParams{EmailError: sql.NullString{String: msg, Valid: true}, Code: code})
		}
		return err
	})
	if err != nil {
		return fmt.Errorf("record email of invitation: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("%w: invitation", ErrNotFound)
	}
	return nil
}
