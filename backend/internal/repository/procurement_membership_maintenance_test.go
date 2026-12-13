//go:build unit

package repository

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestProcurementMembershipMaintenanceRequiresTimeToRecordFailure(t *testing.T) {
	for _, tc := range []struct {
		name     string
		version  int
		budget   time.Duration
		eligible bool
	}{
		{name: "v5 waits for a full attempt and progress write", version: 5, budget: 46 * time.Second},
		{name: "legacy waits for a full attempt and progress write", version: 4, budget: 6 * time.Second},
		{name: "v5 starts when the runner can finish and record failure", version: 5, budget: 48 * time.Second, eligible: true},
		{name: "legacy starts when the runner can finish and record failure", version: 4, budget: 8 * time.Second, eligible: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer func() { _ = db.Close() }()

			authority := `{"version":` + strconv.Itoa(tc.version) + `,"revision":1,"mode":"auto","scopes":[{}],"approved_source_group_ids":[1]}`
			mock.ExpectQuery("SELECT id,procurement_management::text FROM groups").
				WillReturnRows(sqlmock.NewRows([]string{"id", "procurement_management"}).AddRow(1, authority))
			if tc.eligible {
				mock.ExpectBegin().WillReturnError(errors.New("fixture stops before product work"))
				mock.ExpectExec("UPDATE groups SET procurement_management=jsonb_set").
					WillReturnResult(sqlmock.NewResult(0, 1))
			}

			ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(tc.budget))
			defer cancel()
			repo := &channelRepository{db: db}
			err = repo.ReconcileProcurementMemberships(ctx, func(context.Context, service.ProcurementComponentPriceInput) *service.ProcurementComponentPricePreview {
				return nil
			})
			if tc.eligible {
				require.ErrorContains(t, err, "fixture stops before product work")
			} else {
				require.NoError(t, err, "an unstarted product stays due for the next complete runner window")
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestProcurementMembershipMaintenanceDoesNotRepeatCanceledQueueHead(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	repo := &channelRepository{db: db}
	authority := `{"version":4,"revision":1,"mode":"auto","scopes":[{}],"approved_source_group_ids":[1]}`

	mock.ExpectQuery("SELECT id,procurement_management::text FROM groups").
		WillReturnRows(sqlmock.NewRows([]string{"id", "procurement_management"}).AddRow(1, authority).AddRow(2, authority))
	// The first five-second product attempt times out inside a ten-second runner
	// window. It still has time to persist failure progress; the second product
	// must remain untouched because it cannot finish and record progress too.
	mock.ExpectBegin().WillDelayFor(6 * time.Second)
	mock.ExpectExec("UPDATE groups SET procurement_management=jsonb_set").
		WithArgs(int64(1), sqlmock.AnyArg(), authority).WillReturnResult(sqlmock.NewResult(0, 1))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	err = repo.ReconcileProcurementMemberships(ctx, func(context.Context, service.ProcurementComponentPriceInput) *service.ProcurementComponentPricePreview {
		return nil
	})
	cancel()
	require.Error(t, err, "the first product attempt should record its timeout")
	require.NotContains(t, err.Error(), "was not expected", "the second product must not start in a depleted runner window")
	require.NoError(t, mock.ExpectationsWereMet())

	// The next scan sorts by persisted last_run, so the untouched second product
	// reaches the front and gets a complete window before product one is retried.
	mock.ExpectQuery("SELECT id,procurement_management::text FROM groups").
		WillReturnRows(sqlmock.NewRows([]string{"id", "procurement_management"}).AddRow(2, authority).AddRow(1, authority))
	for _, id := range []int64{2, 1} {
		mock.ExpectBegin().WillReturnError(errors.New("fixture advances due product"))
		mock.ExpectExec("UPDATE groups SET procurement_management=jsonb_set").
			WithArgs(id, sqlmock.AnyArg(), authority).WillReturnResult(sqlmock.NewResult(0, 1))
	}
	ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
	err = repo.ReconcileProcurementMemberships(ctx, func(context.Context, service.ProcurementComponentPriceInput) *service.ProcurementComponentPricePreview {
		return nil
	})
	cancel()
	require.ErrorContains(t, err, "fixture advances due product")
	require.NotContains(t, strings.ToLower(err.Error()), "was not expected")
	require.NoError(t, mock.ExpectationsWereMet())
}
