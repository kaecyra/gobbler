package main

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/kaecyra/gobbler/internal/store"
)

// fakeProposalSweep is the store's proposal sweep, answering res and err.
type fakeProposalSweep struct {
	res   store.SweepResult
	err   error
	calls int
}

func (f *fakeProposalSweep) SweepWithPictures(context.Context, store.ObjectRemover) (store.SweepResult, error) {
	f.calls++
	return f.res, f.err
}

// fakeFoundSweep is the picture reaper's sweep of offered pictures,
// answering n and err.
type fakeFoundSweep struct {
	n     int
	err   error
	calls int
}

func (f *fakeFoundSweep) Remove(context.Context, []string) {}

func (f *fakeFoundSweep) SweepFound(context.Context, *sql.DB, time.Time) (int, error) {
	f.calls++
	return f.n, f.err
}

// ADR-00051: the proposal sweep and the sweep of offered pictures each run
// whatever the other did, and a failure of either is returned, both when both
// fail.
func TestTheCombinedSweepRunsBothAndJoinsTheirErrors(t *testing.T) {
	proposalErr := errors.New("proposals table locked")
	foundErr := errors.New("media store down")
	for name, tc := range map[string]struct {
		proposalErr, foundErr error
	}{
		"both succeed":          {},
		"the proposals fail":    {proposalErr: proposalErr},
		"the found sweep fails": {foundErr: foundErr},
		"both fail":             {proposalErr: proposalErr, foundErr: foundErr},
	} {
		t.Run(name, func(t *testing.T) {
			proposals := &fakeProposalSweep{res: store.SweepResult{Expired: 2, Deleted: 1}, err: tc.proposalErr}
			found := &fakeFoundSweep{n: 3, err: tc.foundErr}
			res, err := pictureSweeper{proposals: proposals, pictures: found}.Sweep(context.Background())
			if proposals.calls != 1 || found.calls != 1 {
				t.Errorf("proposal sweep ran %d times, found sweep %d; want each once", proposals.calls, found.calls)
			}
			if res.SweepResult != proposals.res || res.Pictures != 3 {
				t.Errorf("result = %+v, want the proposal sweep's %+v and 3 pictures", res, proposals.res)
			}
			for _, want := range []error{tc.proposalErr, tc.foundErr} {
				if want != nil && !errors.Is(err, want) {
					t.Errorf("err = %v, want it to carry %v", err, want)
				}
			}
			if tc.proposalErr == nil && tc.foundErr == nil && err != nil {
				t.Errorf("err = %v, want none", err)
			}
		})
	}
}

// A failed sweep fails the task's run with the sweep's error; the runner
// records it and runs again at the next interval.
func TestTheSweepsTaskFailsWithTheSweepsError(t *testing.T) {
	boom := errors.New("proposals table locked")
	s := pictureSweeper{proposals: &fakeProposalSweep{err: boom}, pictures: &fakeFoundSweep{n: 1}}
	if _, err := s.run(context.Background()); !errors.Is(err, boom) {
		t.Fatalf("run = %v, want %v", err, boom)
	}
	s = pictureSweeper{proposals: &fakeProposalSweep{res: store.SweepResult{Expired: 2, Deleted: 1}}, pictures: &fakeFoundSweep{n: 4}}
	res, err := s.run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Summary != "Proposals: 2 expired, 1 deleted. Offered pictures: 4 removed." || res.Counts["expired"] != 2 || res.Counts["deleted"] != 1 || res.Counts["pictures"] != 4 {
		t.Errorf("result = %+v", res)
	}
}
