package main

import (
	"errors"
	"testing"
	"time"

	"github.com/kaecyra/gobbler/internal/db"
	"github.com/kaecyra/gobbler/internal/household"
	"github.com/kaecyra/gobbler/internal/media"
	"github.com/kaecyra/gobbler/internal/picture"
	"github.com/kaecyra/gobbler/internal/store"
)

// The sweeps task keeps its interval and runs at start-up, as the loop it
// replaced did.
func TestSweepsTaskRunsHourly(t *testing.T) {
	task, err := sweepsTask(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if task.Name != sweepsTaskName || task.Schedule.String() != "Every hour" {
		t.Fatalf("task = %s %q, want %s every hour", task.Name, task.Schedule, sweepsTaskName)
	}
}

// A run of the sweeps task expires a proposal that has been pending for a
// year, in the real table, and says so.
func TestSweepsTaskExpiresOldProposals(t *testing.T) {
	ctx := testContext(t)
	d, err := db.Open(ctx, serveConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if err := db.Migrate(ctx, d, db.Migrations()); err != nil {
		t.Fatal(err)
	}
	if _, err := household.New(d).Create(ctx, "Home", "ann@example.com"); err != nil {
		t.Fatal(err)
	}
	long := time.Now().Add(-store.PendingLifetime - time.Hour).UTC().Format(time.RFC3339Nano)
	_, err = d.ExecContext(ctx, `INSERT INTO proposals (household_id, token, kind, state, document, proposed_by, created_at, state_at)
		VALUES (1, 'old', 'draft', 'pending', '{}', 'ann@example.com', ?, ?)`, long, long)
	if err != nil {
		t.Fatal(err)
	}
	task, err := sweepsTask(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := task.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var state string
	if err := d.QueryRowContext(ctx, `SELECT state FROM proposals WHERE token = 'old'`).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "expired" {
		t.Fatalf("proposal is %s after the sweep, want expired", state)
	}
	if res.Counts["expired"] != 1 || res.Counts["deleted"] != 0 || res.Counts["pictures"] != 0 {
		t.Errorf("counts = %v, want one expired", res.Counts)
	}
	if res.Summary != "Proposals: 1 expired, 0 deleted. Offered pictures: 0 removed." {
		t.Errorf("summary = %q", res.Summary)
	}
}

// A run of the sweeps task deletes a picture offered on an edit page more than
// 14 days ago, row and object (ADR-00051), and counts it.
func TestSweepsTaskDeletesExpiredOfferedPictures(t *testing.T) {
	ctx := testContext(t)
	d, err := db.Open(ctx, serveConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if err := db.Migrate(ctx, d, db.Migrations()); err != nil {
		t.Fatal(err)
	}
	if _, err := household.New(d).Create(ctx, "Home", "ann@example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO recipes (id, household_id, name, created_at, created_by, updated_at, updated_by) VALUES (7, 1, 'Bread', 't', 'a', 't', 'a')`); err != nil {
		t.Fatal(err)
	}
	m := media.NewLocal(t.TempDir())
	const key = "recipes/7/found/AAAAAAAAAAAAAAAAAAAAAA.webp"
	if err := m.Put(ctx, key, []byte("webp"), "image/webp"); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-picture.FoundLifetime - time.Hour).UTC().Format("2006-01-02T15:04:05.000000000Z")
	if _, err := d.ExecContext(ctx, `INSERT INTO recipe_found_pictures (household_id, recipe_id, offer, kind, source_url, key, width, height, found_at)
		VALUES (1, 7, 'AAAAAAAAAAAAAAAAAAAAAA', 'found', 'https://example.com/a.png', ?, 10, 10, ?)`, key, old); err != nil {
		t.Fatal(err)
	}
	task, err := sweepsTask(d, picture.NewReaper(m, nil))
	if err != nil {
		t.Fatal(err)
	}
	res, err := task.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := d.QueryRowContext(ctx, `SELECT count(*) FROM recipe_found_pictures`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Get(ctx, key); n != 0 || !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("%d offered rows left after the sweep (object: %v), want the expired one gone with its object", n, err)
	}
	if res.Counts["pictures"] != 1 {
		t.Errorf("counts = %v, want one picture removed", res.Counts)
	}
}
