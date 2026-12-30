// Package testdb is the database that the tests of the tables share.
package testdb

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Open empties the tables and keeps the database to this test until it ends, as the packages' tests run beside each other. It gives
// the url of the role that the service has, on the schema as the backend's migration makes it (CI and the README say how), and the
// owner. Without a database the test is skipped, but not in CI.
func Open(t *testing.T) (url string, owner *pgxpool.Pool) {
	t.Helper()
	url, admin := os.Getenv("TEST_DATABASE_URL"), os.Getenv("TEST_ADMIN_URL")
	if url == "" || admin == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("TEST_DATABASE_URL and TEST_ADMIN_URL have to be set in CI")
		}
		t.Skip("TEST_DATABASE_URL and TEST_ADMIN_URL are not set")
	}
	ctx := context.Background()
	owner, err := pgxpool.New(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	held, err := owner.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = held.Exec(ctx, `SELECT pg_advisory_unlock_all()`)
		held.Release()
	})
	if _, err := held.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended('the tests of the metrics tables', 0))`); err != nil {
		t.Fatal(err)
	}
	if _, err := held.Exec(ctx, `TRUNCATE ops.metrics, ops.metric_points, ops.metric_days, ops.alerts`); err != nil {
		t.Fatal(err)
	}
	return url, owner
}
