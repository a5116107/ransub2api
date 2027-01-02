package repository

import (
	"context"
	"errors"
	"testing"
	"testing/fstest"

	"github.com/Wei-Shaw/sub2api/migrations"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
)

func TestCheckMigrationsNilDB(t *testing.T) {
	require.EqualError(t, CheckMigrations(context.Background(), nil), "nil sql db")
}

func TestCheckMigrationsFSCurrent(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	first := "CREATE TABLE first_table(id bigint);"
	second := "ALTER TABLE first_table ADD COLUMN name text;"
	expectReadOnlyMigrationCheck(mock)
	mock.ExpectQuery("SELECT filename, checksum FROM schema_migrations").
		WillReturnRows(sqlmock.NewRows([]string{"filename", "checksum"}).
			AddRow("001_first.sql", migrationChecksum(first)).
			AddRow("002_second.sql", migrationChecksum(second)))

	mock.ExpectRollback()
	err = checkMigrationsFS(context.Background(), db, fstest.MapFS{
		"001_first.sql":  &fstest.MapFile{Data: []byte(first)},
		"002_second.sql": &fstest.MapFile{Data: []byte(second)},
		"003_empty.sql":  &fstest.MapFile{Data: []byte(" \n\t")},
	})
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestCheckMigrationsFSPendingFailsClosed(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	first := "SELECT 1;"
	expectReadOnlyMigrationCheck(mock)
	mock.ExpectQuery("SELECT filename, checksum FROM schema_migrations").
		WillReturnRows(sqlmock.NewRows([]string{"filename", "checksum"}).
			AddRow("001_first.sql", migrationChecksum(first)))

	mock.ExpectRollback()
	err = checkMigrationsFS(context.Background(), db, fstest.MapFS{
		"001_first.sql":   &fstest.MapFile{Data: []byte(first)},
		"002_pending.sql": &fstest.MapFile{Data: []byte("SELECT 2;")},
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "1 pending migration")
	require.Contains(t, err.Error(), "002_pending.sql")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestCheckMigrationsFSChecksumMismatchFailsClosed(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	expectReadOnlyMigrationCheck(mock)
	mock.ExpectQuery("SELECT filename, checksum FROM schema_migrations").
		WillReturnRows(sqlmock.NewRows([]string{"filename", "checksum"}).
			AddRow("001_first.sql", "wrong"))

	mock.ExpectRollback()
	err = checkMigrationsFS(context.Background(), db, fstest.MapFS{
		"001_first.sql": &fstest.MapFile{Data: []byte("SELECT 1;")},
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "checksum mismatch")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestCheckMigrationsRetainsReleasedUserTrafficHistory(t *testing.T) {
	const (
		name = "398_drop_user_traffic.sql"
		// Recorded by the v2.25.5-ransub.18 migration file, not the upstream SQL.
		releasedChecksum = "22e0eb55188b695617398615ae31e30da9a91851aede93f860f7ba8cf26421ce"
	)
	released, err := migrations.FS.ReadFile(name)
	require.NoError(t, err)
	tests := []struct {
		name    string
		content []byte
		wantErr string
	}{
		{name: "released SQL", content: released},
		{name: "v2.32.3 upstream SQL", content: []byte("DROP TABLE IF EXISTS user_traffic_events, user_traffic_hourly;"), wantErr: "migration " + name + " checksum mismatch"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer func() { _ = db.Close() }()
			expectReadOnlyMigrationCheck(mock)
			mock.ExpectQuery("SELECT filename, checksum FROM schema_migrations").
				WillReturnRows(sqlmock.NewRows([]string{"filename", "checksum"}).AddRow(name, releasedChecksum))
			mock.ExpectRollback()

			err = checkMigrationsFS(t.Context(), db, fstest.MapFS{name: &fstest.MapFile{Data: tt.content}})
			if tt.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tt.wantErr)
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestCheckMigrationsFSHistoryReadFailure(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	expectReadOnlyMigrationCheck(mock)
	mock.ExpectQuery("SELECT filename, checksum FROM schema_migrations").
		WillReturnError(errors.New("relation does not exist"))

	mock.ExpectRollback()
	err = checkMigrationsFS(context.Background(), db, fstest.MapFS{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "run migrations before starting in validate mode")
	require.NoError(t, mock.ExpectationsWereMet())
}

func expectReadOnlyMigrationCheck(mock sqlmock.Sqlmock) {
	mock.ExpectBegin()
	mock.ExpectQuery("SELECT pg_try_advisory_xact_lock_shared").WithArgs(migrationsAdvisoryLockID).WillReturnRows(sqlmock.NewRows([]string{"locked"}).AddRow(true))
}

func TestCheckMigrationsFSRejectsUnknownHistory(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	expectReadOnlyMigrationCheck(mock)
	mock.ExpectQuery("SELECT filename, checksum FROM schema_migrations").WillReturnRows(sqlmock.NewRows([]string{"filename", "checksum"}).AddRow("999_future.sql", "unknown"))
	mock.ExpectRollback()
	require.ErrorContains(t, checkMigrationsFS(context.Background(), db, fstest.MapFS{}), "unknown applied migration(s): 999_future.sql")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestCheckMigrationsFSBusyLock(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	mock.ExpectBegin()
	mock.ExpectQuery("SELECT pg_try_advisory_xact_lock_shared").WithArgs(migrationsAdvisoryLockID).WillReturnRows(sqlmock.NewRows([]string{"locked"}).AddRow(false))
	mock.ExpectRollback()
	require.ErrorContains(t, checkMigrationsFS(context.Background(), db, fstest.MapFS{}), "migration is in progress")
	require.NoError(t, mock.ExpectationsWereMet())
}

// Every historical exception must stay bound to actual embedded bytes. Changed
// SQL needs the current row as well; a verified old name alone is insufficient.
func TestCheckMigrationsFSAllForkRenames(t *testing.T) {
	for name, rename := range renamedMigrations {
		t.Run(name, func(t *testing.T) {
			data, err := migrations.FS.ReadFile(name)
			require.NoError(t, err)
			for _, canonical := range []bool{false, true} {
				db, mock, err := sqlmock.New()
				require.NoError(t, err)
				expectReadOnlyMigrationCheck(mock)
				rows := sqlmock.NewRows([]string{"filename", "checksum"}).AddRow(rename.previousName, rename.checksum)
				if canonical {
					rows.AddRow(name, migrationChecksum(string(data)))
				}
				mock.ExpectQuery("SELECT filename, checksum FROM schema_migrations").WillReturnRows(rows)
				mock.ExpectRollback()
				err = checkMigrationsFS(context.Background(), db, fstest.MapFS{name: &fstest.MapFile{Data: data}})
				if rename.equivalent || canonical {
					require.NoError(t, err)
				} else {
					require.ErrorContains(t, err, "pending migration")
				}
				mock.ExpectClose()
				require.NoError(t, db.Close())
				require.NoError(t, mock.ExpectationsWereMet())
			}
		})
	}
}

func TestCheckMigrationsFSHistoricalChecksumAllowlist(t *testing.T) {
	const name = "061_add_usage_log_request_type.sql"
	data, err := migrations.FS.ReadFile(name)
	require.NoError(t, err)
	for checksum := range migrationChecksumCompatibilityRules[name].acceptedChecksums {
		t.Run(checksum, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer func() { _ = db.Close() }()
			expectReadOnlyMigrationCheck(mock)
			mock.ExpectQuery("SELECT filename, checksum FROM schema_migrations").WillReturnRows(sqlmock.NewRows([]string{"filename", "checksum"}).AddRow(name, checksum))
			mock.ExpectRollback()
			require.NoError(t, checkMigrationsFS(context.Background(), db, fstest.MapFS{name: &fstest.MapFile{Data: data}}))
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}
