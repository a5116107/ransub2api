//go:build integration

package main

import (
	"context"
	"database/sql"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

func TestMigrationCLIPostgresWithoutBusinessDependencies(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	pg, err := tcpostgres.Run(ctx, "postgres:18-alpine", tcpostgres.WithDatabase("migration_cli"), tcpostgres.WithUsername("fixture"), tcpostgres.WithPassword("fixture-password"), tcpostgres.BasicWaitStrategies())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, pg.Terminate(context.Background())) })
	dsn, err := pg.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)
	u, err := url.Parse(dsn)
	require.NoError(t, err)
	env := []string{"DATABASE_HOST=" + u.Hostname(), "DATABASE_PORT=" + u.Port(), "DATABASE_USER=fixture", "DATABASE_PASSWORD=fixture-password", "DATABASE_DBNAME=migration_cli", "DATABASE_SSLMODE=disable"}
	// The helper enables AUTO_SETUP, provides invalid Redis/JWT config and sets
	// migration_mode=validate. Explicit apply must override the startup policy.
	code, output := runMigrationCLIWithEnv(t, env, "-check-migrations")
	require.Equal(t, 1, code, output)
	require.Contains(t, output, "schema_migrations")
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	port, err := strconv.Atoi(u.Port())
	require.NoError(t, err)
	_, _, err = repository.InitEnt(&config.Config{Timezone: "UTC", Database: config.DatabaseConfig{
		MigrationMode: config.DatabaseMigrationModeValidate, Host: u.Hostname(), Port: port,
		User: "fixture", Password: "fixture-password", DBName: "migration_cli", SSLMode: "disable",
		MaxOpenConns: 2, MaxIdleConns: 1, ConnMaxLifetimeMinutes: 30, ConnMaxIdleTimeMinutes: 5,
	}})
	require.ErrorContains(t, err, "schema_migrations", "validate startup must reject pending schema before seeding")
	var tables int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM pg_tables WHERE schemaname='public'").Scan(&tables))
	require.Zero(t, tables, "neither CLI check nor validate startup may create tables")
	var history string
	for index, command := range []string{"-migrate-only", "-check-migrations", "-migrate-only"} {
		code, output = runMigrationCLIWithEnv(t, env, command)
		require.Equal(t, 0, code, output)
		require.Contains(t, output, "Database migrations")
		var current string
		require.NoError(t, db.QueryRowContext(ctx, "SELECT json_agg(s ORDER BY filename)::text FROM schema_migrations s").Scan(&current))
		if index == 0 {
			history = current
		} else {
			require.Equal(t, history, current, "check and replay must preserve the exact migration journal")
		}
	}
	var users, secrets, applied int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM schema_migrations").Scan(&applied))
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM users").Scan(&users))
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM security_secrets").Scan(&secrets))
	require.Zero(t, users, "migration command must not bootstrap an administrator")
	require.Zero(t, secrets, "migration command must not bootstrap JWT secrets")
	t.Logf("applied=%d; check/replay journal unchanged; users=%d; secrets=%d", applied, users, secrets)
}
