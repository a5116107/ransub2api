//go:build integration

package repository_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestUpstreamCacheProbePostgresHTTPFinalRouteChange(t *testing.T) {
	fixtures := map[string]any{}
	for _, protocol := range []string{"responses", "chat"} {
		t.Run(protocol, func(t *testing.T) {
			db, client := repository.UpstreamChannelsTestDatabase(t)
			ctx := t.Context()
			var sends, rejected atomic.Int32
			var writeError atomic.Pointer[error]
			var accountID int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				call := sends.Add(1)
				path := "/v1/responses"
				if protocol == "chat" {
					path = "/v1/chat/completions"
				}
				if r.URL.Path != path || r.Header.Get("Authorization") != "Bearer cache-route-private-fixture" {
					rejected.Add(1)
					http.Error(w, "invalid local probe fixture", http.StatusBadRequest)
					return
				}
				if call == 3 {
					_, err := db.ExecContext(r.Context(), `UPDATE accounts SET credentials=jsonb_set(credentials,'{api_key}','"cache-route-private-replaced"') WHERE id=$1`, accountID)
					if err != nil {
						writeError.Store(&err)
					}
				}
				read := 1600
				if (call-1)%3 == 0 {
					read = 0
				}
				w.Header().Set("Content-Type", "text/event-stream")
				if protocol == "chat" {
					_, _ = fmt.Fprintf(w, "data: {\"model\":\"wire-model\",\"choices\":[{\"delta\":{\"content\":\"CACHE_OK\"},\"finish_reason\":null}]}\n\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":2000,\"prompt_tokens_details\":{\"cached_tokens\":%d},\"completion_tokens\":2,\"total_tokens\":2002}}\n\ndata: [DONE]\n\n", read)
				} else {
					_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"CACHE_OK\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"model\":\"wire-model\",\"status\":\"completed\",\"usage\":{\"input_tokens\":2000,\"input_tokens_details\":{\"cached_tokens\":%d},\"output_tokens\":2,\"total_tokens\":2002}}}\n\n", read)
				}
			}))
			t.Cleanup(server.Close)
			mode := "force_responses"
			if protocol == "chat" {
				mode = "force_chat_completions"
			}
			accounts := repository.NewAccountRepository(client, db, nil)
			account := &service.Account{Name: "cache-route-probe", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
				Status: service.StatusActive, Schedulable: true, Concurrency: 2, Extra: map[string]any{"openai_responses_mode": mode},
				Credentials: map[string]any{"base_url": server.URL, "api_key": "cache-route-private-fixture", "model_mapping": map[string]any{"public-model": "wire-model"}}}
			require.NoError(t, accounts.Create(ctx, account))
			accountID = account.ID
			cfg := &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{AllowInsecureHTTP: true, AllowPrivateHosts: true}}}
			budget := repository.NewMonitoringProbeBudgetRepository(db)
			policy := service.DefaultMonitoringProbeBudgetSettings()
			policy.Enabled, policy.RecoveryReservePercent = true, 0
			_, err := budget.SaveSettings(ctx, policy)
			require.NoError(t, err)
			tests := service.NewAccountTestService(accounts, nil, nil, nil, nil, repository.NewHTTPUpstream(cfg), cfg, nil)
			tests.SetMonitoringBudget(service.NewMonitoringProbeBudgetService(budget))
			input := service.UpstreamCacheProbeInput{Model: "public-model", PrefixBlocks: 16, IntervalsMS: []int{0, 0}, TimeoutSeconds: 10}
			changed, err := tests.RunUpstreamCacheProbe(ctx, accountID, input, nil)
			require.NoError(t, err)
			require.Nil(t, writeError.Load())
			require.EqualValues(t, 3, sends.Load())
			require.Equal(t, "stopped", changed.Status)
			require.Equal(t, "route_changed", changed.Reason)
			require.Equal(t, "changed", changed.RouteContinuity)
			require.Equal(t, "insufficient", changed.Verdict)
			require.Nil(t, changed.TokenHitRate)
			require.Equal(t, 1, changed.ObservedWarmRounds)
			require.EqualValues(t, 1600, *changed.Rounds[2].Cache.ReadTokens, "keep the actual reported usage when current attribution is withdrawn")
			_, err = db.ExecContext(ctx, `UPDATE accounts SET credentials=jsonb_set(credentials,'{api_key}','"cache-route-private-fixture"') WHERE id=$1`, accountID)
			require.NoError(t, err)
			recovered, err := tests.RunUpstreamCacheProbe(ctx, accountID, input, nil)
			require.NoError(t, err)
			require.Equal(t, "completed", recovered.Status)
			require.Equal(t, "hit_observed", recovered.Verdict)
			require.Equal(t, "same_configured_route", recovered.RouteContinuity)
			require.Equal(t, 2, recovered.ObservedWarmRounds)
			require.InDelta(t, .8, *recovered.TokenHitRate, 1e-12)
			require.EqualValues(t, 6, sends.Load())
			require.Zero(t, rejected.Load())
			summary, err := budget.Summary(ctx)
			require.NoError(t, err)
			require.EqualValues(t, 6, summary.DayUsed)
			require.EqualValues(t, 12012, summary.DayTokens)
			require.Zero(t, summary.ActiveRequests)
			var usage, memberships int
			require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM usage_logs`).Scan(&usage))
			require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM account_groups`).Scan(&memberships))
			require.Zero(t, usage)
			require.Zero(t, memberships)
			fixtures[protocol] = map[string]any{"changed": changed, "recovered": recovered}
			raw, err := json.Marshal(fixtures[protocol])
			require.NoError(t, err)
			for _, private := range []string{"cache-route-private", server.URL, "CACHE_OK", "Reference 1", "fingerprint"} {
				require.NotContains(t, string(raw), private)
			}
		})
	}
	if path := os.Getenv("SUB2API_TEST_CACHE_ROUTE_FIXTURE"); path != "" {
		raw, err := json.Marshal(fixtures)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path, raw, 0600))
	}
}
