// Package storetest runs a test against every store this repository can test with: the
// in-memory one always, and Postgres when ONEAGENT_TEST_DATABASE_URL is set.
package storetest

import (
	"context"
	"os"
	"testing"

	"github.com/AllenXu93/oneAgent/internal/memstore"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/coordinator"
	"github.com/AllenXu93/oneAgent/store/postgres"
)

// Postgres opens an empty test database, or skips the test when none is configured.
func Postgres(t *testing.T) (*postgres.Store, string) {
	t.Helper()
	url := os.Getenv("ONEAGENT_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("ONEAGENT_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	// Opening creates the tables that ResetForTest empties.
	db, err := postgres.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	if err = postgres.ResetForTest(ctx, url); err != nil {
		t.Fatal(err)
	}
	if db, err = postgres.Open(ctx, url); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db, url
}

// Each runs fn as a subtest for the memory store and for Postgres. The URL is empty for
// the memory store.
func Each(t *testing.T, fn func(t *testing.T, db store.Store, url string)) {
	t.Run("memory", func(t *testing.T) { fn(t, memstore.New(), "") })
	t.Run("postgres", func(t *testing.T) {
		db, url := Postgres(t)
		fn(t, db, url)
	})
}

// EachWithCoordinator also exercises SQLite for the shared session and command contracts.
func EachWithCoordinator(t *testing.T, fn func(t *testing.T, db store.Store, url string)) {
	t.Helper()
	Each(t, fn)
	t.Run("sqlite", func(t *testing.T) {
		db, err := coordinator.Open(context.Background(), t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(db.Close)
		fn(t, db, "")
	})
}
