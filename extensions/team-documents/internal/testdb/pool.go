// Package testdb isolates each test in a private schema on a local PostgreSQL server.
package testdb

import (
	"context"
	"crypto/rand"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func Pool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	base := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if base == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL must point to local PostgreSQL")
	}
	config, err := pgxpool.ParseConfig(base)
	if err != nil {
		t.Fatal("invalid local test database configuration")
	}
	isLocal := func(host string) bool { return filepath.IsAbs(host) || net.ParseIP(host).IsLoopback() }
	if !isLocal(config.ConnConfig.Host) {
		t.Fatal("store tests require a loopback address or local Unix socket")
	}
	for _, fallback := range config.ConnConfig.Fallbacks {
		if !isLocal(fallback.Host) {
			t.Fatal("store tests require every database fallback to be local")
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	admin, err := pgx.ConnectConfig(ctx, config.ConnConfig.Copy())
	if err != nil {
		t.Fatal("could not connect to local test PostgreSQL")
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	schema := "teamdocs_test_" + strings.ToLower(rand.Text())
	quoted := pgx.Identifier{schema}.Sanitize()
	_, err = admin.Exec(ctx, `CREATE SCHEMA `+quoted)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := admin.Exec(ctx, `DROP SCHEMA `+quoted+` CASCADE`); err != nil {
			t.Errorf("drop the test-owned schema: %v", err)
		}
	})
	config.ConnConfig.RuntimeParams["search_path"] = quoted
	config.ConnConfig.RuntimeParams["application_name"] = schema
	config.MaxConns = 8
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal("could not create isolated test pool")
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(ctx); err != nil {
		t.Fatal("could not connect the isolated test pool")
	}
	return pool
}
