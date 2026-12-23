package dbtest

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/kaecyra/gobbler/internal/config"
	"github.com/kaecyra/gobbler/internal/db"
)

// migrated is the bytes of a database with every migration applied, built once
// per test binary. Replaying the migrations takes about 200 ms, more with each
// one added, and it was most of what a typical store or page test spent; a copy
// takes about 2 ms.
var migrated = sync.OnceValues(buildMigrated)

func buildMigrated() (_ []byte, err error) {
	dir, err := os.MkdirTemp("", "gobbler-dbtest-")
	if err != nil {
		return nil, fmt.Errorf("make the template directory: %w", err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	ctx := context.Background()
	d, err := db.Open(ctx, config.Config{Server: config.Server{DataDir: dir}})
	if err != nil {
		return nil, fmt.Errorf("open the template: %w", err)
	}
	if err := db.Migrate(ctx, d, db.Migrations()); err != nil {
		return nil, errors.Join(fmt.Errorf("migrate the template: %w", err), d.Close())
	}
	// Closing the last connection checkpoints the write-ahead log into the
	// file. A log left behind would mean the bytes below miss some of it.
	if err := d.Close(); err != nil {
		return nil, fmt.Errorf("close the template: %w", err)
	}
	path := filepath.Join(dir, db.FileName)
	if _, err := os.Stat(path + "-wal"); err == nil {
		return nil, errors.New("the template still has a write-ahead log after closing")
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("look for the template's write-ahead log: %w", err)
	}
	return os.ReadFile(path)
}

// Open returns a new database with every migration applied, in a temporary
// directory of the test's own. It is closed when the test ends. A test of a
// migration itself calls db.Migrate instead, over MigrationsBelow.
func Open(t testing.TB) *sql.DB {
	t.Helper()
	return OpenConfig(t, config.Config{Server: config.Server{DataDir: t.TempDir()}})
}

// OpenConfig is Open in cfg's data directory, for a test that also uses the
// directory or the configuration. The directory must not hold a database yet.
func OpenConfig(t testing.TB, cfg config.Config) *sql.DB {
	t.Helper()
	b, err := migrated()
	if err != nil {
		t.Fatalf("build the migrated test database: %v", err)
	}
	if err := os.MkdirAll(cfg.Server.DataDir, 0o750); err != nil {
		t.Fatalf("create data directory: %v", err)
	}
	f, err := os.OpenFile(filepath.Join(cfg.Server.DataDir, db.FileName), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatalf("create the test database: %v", err)
	}
	_, werr := f.Write(b)
	if err := errors.Join(werr, f.Close()); err != nil {
		t.Fatalf("write the test database: %v", err)
	}
	d, err := db.Open(context.Background(), cfg)
	if err != nil {
		t.Fatalf("open the test database: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}
