package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Store is the remote object store a snapshot is uploaded to. It is sized to
// what Runner calls; S3Store is the implementation.
type Store interface {
	// Put uploads the file at path under key.
	Put(ctx context.Context, key, path string) error
	// List returns the keys that start with prefix.
	List(ctx context.Context, prefix string) ([]string, error)
	// Delete removes key.
	Delete(ctx context.Context, key string) error
}

// KeyPrefix normalises a configured S3 prefix: no leading slash and a single
// trailing one, or empty for the bucket root.
func KeyPrefix(p string) string {
	p = strings.Trim(p, "/")
	if p == "" {
		return ""
	}
	return p + "/"
}

// Where snapshots go, as reported in Status.Destination.
const (
	DestinationLocalOnly = "local only"
	DestinationRemote    = "local and remote"
)

// Status is the backup's state as the Deployment page, the operator overview
// and the health check show it, read from the backup task's runs (Statuses).
type Status struct {
	// LastSuccess is when the last successful run started; zero if there has
	// been none.
	LastSuccess time.Time
	// LastError is the error of the latest run when it failed; empty when it
	// succeeded or there has been none.
	LastError string
	// Destination is DestinationLocalOnly when no remote store is configured.
	Destination string
}

// Result describes one run.
type Result struct {
	Path     string
	Size     int64 // snapshot size in bytes; zero if no snapshot was taken
	Uploaded bool
	// LocalKept and RemoteKept are the snapshots left after retention, here
	// and in the store; RemoteKept is zero when nothing was uploaded.
	LocalKept, RemoteKept int
}

// Runner is the backup job: snapshot, upload, retention. `gobbler serve` runs
// it as a task of the maintenance runner (Task), which runs one task at a
// time.
type Runner struct {
	DB  *sql.DB
	Dir string
	// Store is nil for local-only backups.
	Store Store
	// Prefix is the remote key prefix as returned by KeyPrefix.
	Prefix     string
	LocalKeep  int
	RemoteKeep int
	// Now defaults to time.Now.
	Now func() time.Time
}

// Run takes one snapshot, uploads it when a Store is set, then applies
// retention. Local retention runs whether or not the upload worked; remote
// retention runs only after a successful upload, so a broken endpoint can
// never shrink the remote history. A run that took a snapshot reports it in
// the Result even when a later step failed.
func (r *Runner) Run(ctx context.Context) (Result, error) {
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	var res Result
	snap, err := Snapshot(ctx, r.DB, r.Dir, now())
	if err != nil {
		return res, fmt.Errorf("take snapshot: %w", err)
	}
	res.Path = snap
	fi, err := os.Stat(snap)
	if err != nil {
		return res, fmt.Errorf("stat snapshot: %w", err)
	}
	res.Size = fi.Size()

	var errs []error
	if r.Store != nil {
		uploaded, kept, err := r.upload(ctx, snap)
		res.Uploaded, res.RemoteKept = uploaded, kept
		if err != nil {
			errs = append(errs, err)
		}
	}
	kept, err := r.pruneLocal()
	res.LocalKept = kept
	if err != nil {
		errs = append(errs, err)
	}
	return res, errors.Join(errs...)
}

// upload puts snap in the store, then applies remote retention. uploaded
// reports whether the snapshot reached the store, even if retention failed
// afterwards; kept is how many snapshots the store holds after retention.
func (r *Runner) upload(ctx context.Context, snap string) (uploaded bool, kept int, err error) {
	key := r.Prefix + filepath.Base(snap)
	if err := r.Store.Put(ctx, key, snap); err != nil {
		return false, 0, fmt.Errorf("upload %q: %w", key, err)
	}
	keys, err := r.Store.List(ctx, r.Prefix)
	if err != nil {
		return true, 0, fmt.Errorf("list remote snapshots under %q: %w", r.Prefix, err)
	}
	byName := make(map[string]string, len(keys))
	names := make([]string, 0, len(keys))
	for _, k := range keys {
		name := strings.TrimPrefix(k, r.Prefix)
		byName[name] = k
		names = append(names, name)
	}
	var errs []error
	kept = countSnapshots(names)
	for _, name := range Expired(names, r.RemoteKeep) {
		if err := r.Store.Delete(ctx, byName[name]); err != nil {
			errs = append(errs, fmt.Errorf("delete remote snapshot %q: %w", byName[name], err))
			continue
		}
		kept--
	}
	return true, kept, errors.Join(errs...)
}

// pruneLocal applies local retention and returns how many snapshots are left.
func (r *Runner) pruneLocal() (int, error) {
	entries, err := readNames(r.Dir)
	if err != nil {
		return 0, fmt.Errorf("list local snapshots: %w", err)
	}
	var errs []error
	kept := countSnapshots(entries)
	for _, name := range Expired(entries, r.LocalKeep) {
		if err := removeIfExists(filepath.Join(r.Dir, name)); err != nil {
			errs = append(errs, fmt.Errorf("delete local snapshot: %w", err))
			continue
		}
		kept--
	}
	return kept, errors.Join(errs...)
}

// countSnapshots is how many of names are snapshot names.
func countSnapshots(names []string) int {
	n := 0
	for _, name := range names {
		if IsSnapshotName(name) {
			n++
		}
	}
	return n
}
