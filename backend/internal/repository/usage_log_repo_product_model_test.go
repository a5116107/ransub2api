package repository

import (
	"context"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/stretchr/testify/require"
)

func TestUsageLogRepositoryGetUserProductModelUsageUsesUserScopedDownstreamDimensions(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &usageLogRepository{sql: db}
	start := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	filters := usagestats.UsageLogFilters{UserID: 42, APIKeyID: 7, GroupID: 11, Model: "public-model", ModelFilterSource: usagestats.ModelSourceRequested}
	modelExpr := `COALESCE\(NULLIF\(TRIM\(ul\.requested_model\), ''\), ul\.model\)`

	countPattern := `(?s)SELECT COUNT\(\*\) FROM \(\s*SELECT ul\.api_key_id, ul\.group_id, ` + modelExpr + ` AS model, NULLIF\(BTRIM\(ul\.service_tier\), ''\) AS service_tier\s*FROM usage_logs ul WHERE ul\.user_id = \$1 AND ul\.created_at >= \$2 AND ul\.created_at < \$3 AND ul\.api_key_id = \$4 AND ul\.group_id = \$5 AND ` + modelExpr + ` = \$6\s*GROUP BY ul\.api_key_id, ul\.group_id, ` + modelExpr + `, NULLIF\(BTRIM\(ul\.service_tier\), ''\)\s*\) usage_buckets`
	mock.ExpectQuery(countPattern).WithArgs(int64(42), start, end, int64(7), int64(11), "public-model").WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(2))

	dataPattern := `(?s)SELECT ul\.api_key_id, NULLIF\(k\.name, ''\), ul\.group_id, NULLIF\(g\.name, ''\),.*FROM usage_logs ul\s*LEFT JOIN api_keys k ON k\.id = ul\.api_key_id\s*LEFT JOIN groups g ON g\.id = ul\.group_id\s*WHERE ul\.user_id = \$1 AND ul\.created_at >= \$2 AND ul\.created_at < \$3 AND ul\.api_key_id = \$4 AND ul\.group_id = \$5 AND ` + modelExpr + ` = \$6.*GROUP BY ul\.api_key_id, k\.name, ul\.group_id, g\.name,.*LIMIT \$7 OFFSET \$8`
	mock.ExpectQuery(dataPattern).WithArgs(int64(42), start, end, int64(7), int64(11), "public-model", 5, 5).WillReturnRows(
		sqlmock.NewRows([]string{"api_key_id", "api_key_name", "product_id", "product_name", "model", "service_tier", "requests", "input_tokens", "output_tokens", "cache_creation_tokens", "cache_read_tokens", "total_tokens", "user_cost"}).
			AddRow(int64(7), "my key", int64(11), "my product", "public-model", "fast", int64(2), int64(10), int64(5), int64(0), int64(15), int64(30), 0.08).
			AddRow(int64(7), "my key", int64(11), nil, "legacy-model", nil, int64(1), int64(0), int64(0), int64(0), int64(0), int64(0), 0),
	)

	items, total, err := repo.GetUserProductModelUsage(context.Background(), filters, start, end, 5, 5)
	require.NoError(t, err)
	require.Equal(t, int64(2), total)
	require.Len(t, items, 2)
	require.Equal(t, int64(7), items[0].APIKeyID)
	require.Equal(t, "my key", *items[0].APIKeyName)
	require.Equal(t, int64(11), *items[0].ProductID)
	require.Equal(t, "my product", *items[0].ProductName)
	require.Equal(t, "public-model", items[0].Model)
	require.Equal(t, "fast", *items[0].ServiceTier)
	require.Equal(t, int64(30), items[0].TotalTokens)
	require.Equal(t, 0.08, items[0].UserCost)
	require.Equal(t, "legacy-model", items[1].Model)
	require.NotNil(t, items[1].ProductID)
	require.Equal(t, int64(11), *items[1].ProductID)
	require.Nil(t, items[1].ProductName)
	require.Nil(t, items[1].ServiceTier)
	require.Zero(t, items[1].UserCost, "zero-cost usage must not be inferred as failure")
	require.NoError(t, mock.ExpectationsWereMet())
}
