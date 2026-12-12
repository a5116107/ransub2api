//go:build unit

package repository

import (
	"context"
	"errors"
	"strconv"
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
