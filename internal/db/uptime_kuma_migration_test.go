package db_test

import (
	"context"
	"testing"

	"github.com/kaecyra/gobbler/internal/config"
	"github.com/kaecyra/gobbler/internal/db"
	"github.com/kaecyra/gobbler/internal/db/dbtest"
)

// Migration 00050 deletes the saved Uptime Kuma push URLs (ADR-00063) and
// nothing else in integration_settings.
func TestUptimeKumaMigrationDeletesOnlyThePushURLs(t *testing.T) {
	ctx := context.Background()
	d, err := db.Open(ctx, config.Config{Server: config.Server{DataDir: t.TempDir()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if err := db.Migrate(ctx, d, dbtest.MigrationsBelow("00050")); err != nil {
		t.Fatalf("migrate to before 00050: %v", err)
	}
	for _, r := range [][2]string{{"uptime_kuma", "sweeps"}, {"uptime_kuma", "backup"}, {"mail", "password"}, {"youtube", "api_key"}} {
		if _, err := d.Exec(`INSERT INTO integration_settings (integration, field, secret, value, updated_at) VALUES (?, ?, 1, x'00', '2026-12-08T00:00:00Z')`, r[0], r[1]); err != nil {
			t.Fatal(err)
		}
	}

	if err := db.Migrate(ctx, d, db.Migrations()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if n := count(t, d, `SELECT count(*) FROM integration_settings WHERE integration = 'uptime_kuma'`); n != 0 {
		t.Errorf("%d push URLs left, want none", n)
	}
	if n := count(t, d, `SELECT count(*) FROM integration_settings`); n != 2 {
		t.Errorf("%d other settings left, want the 2 that were not push URLs", n)
	}
}
