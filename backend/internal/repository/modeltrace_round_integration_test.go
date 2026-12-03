//go:build integration

package repository_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestModelTraceRoundPostgresHTTPRouteChangeAndRecovery(t *testing.T) {
	db, client := repository.UpstreamChannelsTestDatabase(t)
	ctx := t.Context()
	var calls atomic.Int32
	var rejected atomic.Int32
	var supplierWrite atomic.Bool
	var updateError atomic.Pointer[error]
	var accountID int64
	numbers := strings.Repeat("17,83,247,", 100)
	encoded, err := json.Marshal(numbers)
	require.NoError(t, err)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer modeltrace-private-fixture" {
			rejected.Add(1)
			http.Error(w, "unexpected local fixture request", 400)
			return
		}
		if supplierWrite.CompareAndSwap(true, false) {
			_, err := db.ExecContext(r.Context(), `UPDATE accounts SET credentials=jsonb_set(credentials,'{api_key}','"modeltrace-private-replaced"') WHERE id=$1`, accountID)
			if err != nil {
				updateError.Store(&err)
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":"+string(encoded)+"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":4,\"output_tokens\":3,\"total_tokens\":7}}}\n\n")
	}))
	t.Cleanup(server.Close)
	accounts := repository.NewAccountRepository(client, db, nil)
	account := &service.Account{Name: "fingerprint-round", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Concurrency: 2,
		Credentials: map[string]any{"base_url": server.URL, "api_key": "modeltrace-private-fixture", "model_mapping": map[string]any{"public-model": "gpt-6-astra"}}}
	require.NoError(t, accounts.Create(ctx, account))
	accountID = account.ID
	cfg := &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{AllowInsecureHTTP: true, AllowPrivateHosts: true}}}
	budget := repository.NewMonitoringProbeBudgetRepository(db)
	policy := service.DefaultMonitoringProbeBudgetSettings()
	policy.Enabled = true
	policy.RecoveryReservePercent = 0
	_, err = budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	tests := service.NewAccountTestService(accounts, nil, nil, nil, nil, repository.NewHTTPUpstream(cfg), cfg, nil)
	tests.SetMonitoringBudget(service.NewMonitoringProbeBudgetService(budget))
	run := func() service.ModelTraceResult {
		t.Helper()
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/", nil).WithContext(ctx)
		require.NoError(t, tests.TestModelTraceAccountConnection(c, accountID, "public-model", ""))
		for _, secret := range []string{"modeltrace-private-fixture", "modeltrace-private-replaced", "fingerprint\""} {
			require.NotContains(t, rec.Body.String(), secret)
		}
		for _, line := range strings.Split(rec.Body.String(), "\n") {
			raw, ok := strings.CutPrefix(line, "data:")
			if !ok {
				continue
			}
			var event struct {
				Type string          `json:"type"`
				Data json.RawMessage `json:"data"`
			}
			if json.Unmarshal([]byte(raw), &event) == nil && event.Type == "modeltrace_complete" {
				var result service.ModelTraceResult
				require.NoError(t, json.Unmarshal(event.Data, &result))
				return result
			}
		}
		t.Fatal("completed fingerprint evidence was not returned")
		return service.ModelTraceResult{}
	}
	supplierWrite.Store(true)
	changed := run()
	require.Nil(t, updateError.Load())
	require.EqualValues(t, 1, calls.Load())
	require.Nil(t, changed.Analysis)
	require.Equal(t, "route_changed", changed.Assessment.Reason)
	require.Equal(t, "unknown", changed.Assessment.Identity)
	require.False(t, changed.Assessment.Dispatchable)
	firstBudget, err := budget.Summary(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 1, firstBudget.DayUsed)
	require.EqualValues(t, 7, firstBudget.DayTokens)
	require.Zero(t, firstBudget.ActiveRequests)
	_, err = db.ExecContext(ctx, `UPDATE accounts SET credentials=jsonb_set(credentials,'{api_key}','"modeltrace-private-fixture"') WHERE id=$1`, accountID)
	require.NoError(t, err)
	recovered := run()
	require.EqualValues(t, 4, calls.Load())
	require.Zero(t, rejected.Load(), "count all physical sends, including an invalid changed credential")
	require.Equal(t, "complete", recovered.Status)
	require.Equal(t, "configuration_consistent", recovered.Assessment.RouteContinuity)
	require.Equal(t, "unknown", recovered.Assessment.Identity)
	require.False(t, recovered.Assessment.Dispatchable)
	if fixture := os.Getenv("SUB2API_TEST_MODELTRACE_FIXTURE"); fixture != "" {
		data, err := json.Marshal(map[string]any{"changed": changed, "recovered": recovered})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(fixture, data, 0600))
	}
	summary, err := budget.Summary(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 4, summary.DayUsed)
	require.EqualValues(t, 28, summary.DayTokens)
	require.Zero(t, summary.ActiveRequests)
	var usage, memberships int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM usage_logs`).Scan(&usage))
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM account_groups`).Scan(&memberships))
	require.Zero(t, usage)
	require.Zero(t, memberships)
}
