package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/kaecyra/gobbler/internal/maintenance"
	"github.com/kaecyra/gobbler/internal/store"
)

// sweepsTaskName is the maintenance task of the proposal and picture sweeps.
const sweepsTaskName = "sweeps"

// proposalSweepEvery is how often finished proposals are cleared out and old
// pending ones expire. A proposal's lifetimes are counted in days
// (store.PendingLifetime, store.FinishedLifetime), so an hour is far finer than
// they need and cheap: the sweep reads only the proposals table.
const proposalSweepEvery = time.Hour

// sweepsTask sweeps the proposals table at start-up and then every
// proposalSweepEvery (ADR-00035), removing the picture candidates of the drafts
// it prunes (ADR-00039) and the pictures offered on edit pages that have
// expired (ADR-00051). A failed sweep is recorded and tried again at the next
// run: it is housekeeping, nothing a person is waiting on, and an expired
// proposal that lingers an hour longer harms no one. pictures nil leaves the
// picture objects and rows alone.
func sweepsTask(d *sql.DB, pictures pictureReaper) (maintenance.Task, error) {
	every, err := maintenance.Every(proposalSweepEvery)
	if err != nil {
		return maintenance.Task{}, err
	}
	s := pictureSweeper{proposals: store.New(d), db: d, pictures: pictures}
	return maintenance.Task{Name: sweepsTaskName, Label: "Draft and picture clean-up", Schedule: every, Run: s.run}, nil
}

// pictureReaper is what the sweep calls on the picture package's reaper
// (*picture.Reaper).
type pictureReaper interface {
	store.ObjectRemover
	// SweepFound deletes the offered pictures older than their lifetime at
	// now, and returns how many.
	SweepFound(ctx context.Context, d *sql.DB, now time.Time) (int, error)
}

// proposalPictureSweeper is the store's proposal sweep (*store.Store).
type proposalPictureSweeper interface {
	SweepWithPictures(ctx context.Context, r store.ObjectRemover) (store.SweepResult, error)
}

// pictureSweeper is the store's sweep that also removes the picture candidates
// of the drafts it prunes (ADR-00039), and then the expired pictures offered on
// edit pages (ADR-00051).
type pictureSweeper struct {
	proposals proposalPictureSweeper
	db        *sql.DB
	pictures  pictureReaper
}

// sweepResult is what one sweep changed.
type sweepResult struct {
	store.SweepResult
	// Pictures are the offered pictures deleted.
	Pictures int
}

func (p pictureSweeper) Sweep(ctx context.Context) (sweepResult, error) {
	if p.pictures == nil {
		res, err := p.proposals.SweepWithPictures(ctx, nil)
		return sweepResult{SweepResult: res}, err
	}
	// Both run whatever the other did: a failing proposal sweep must not keep
	// expired offered pictures, or the reverse.
	res, proposalErr := p.proposals.SweepWithPictures(ctx, p.pictures)
	n, foundErr := p.pictures.SweepFound(ctx, p.db, time.Now())
	return sweepResult{SweepResult: res, Pictures: n}, errors.Join(proposalErr, foundErr)
}

// run is the sweeps task: one sweep, reported as the proposals it expired and
// deleted and the offered pictures it removed.
func (p pictureSweeper) run(ctx context.Context) (maintenance.Result, error) {
	res, err := p.Sweep(ctx)
	if err != nil {
		return maintenance.Result{}, err
	}
	return maintenance.Result{
		Summary: fmt.Sprintf("Proposals: %d expired, %d deleted. Offered pictures: %d removed.", res.Expired, res.Deleted, res.Pictures),
		Counts:  map[string]int64{"expired": int64(res.Expired), "deleted": int64(res.Deleted), "pictures": int64(res.Pictures)},
	}, nil
}
