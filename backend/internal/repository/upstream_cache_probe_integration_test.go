//go:build integration

package repository_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestUpstreamCacheProbePostgresHTTPFinalRouteChange(t *testing.T) {
	fixtures := map[string]any{}
	for _, protocol := range []string{"responses", "chat", "messages", "messages-bearer", "gemini", "responses-group", "chat-group", "messages-group", "messages-bearer-group"} {
		t.Run(protocol, func(t *testing.T) {
			transport := strings.TrimSuffix(protocol, "-group")
			pinnedGroup := transport != protocol
			messages := strings.HasPrefix(transport, "messages")
			db, client := repository.UpstreamChannelsTestDatabase(t)
			ctx := t.Context()
			var sends, rejected atomic.Int32
			var writeError atomic.Pointer[error]
			var accountID int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				call := sends.Add(1)
				path := "/v1/responses"
				if transport == "chat" {
					path = "/v1/chat/completions"
				}
				validAuth := r.Header.Get("Authorization") == "Bearer cache-route-private-fixture" && r.Header.Get("X-Api-Key") == ""
				if messages {
					path = "/v1/messages"
					if transport == "messages" {
						validAuth = r.Header.Get("X-Api-Key") == "cache-route-private-fixture" && r.Header.Get("Authorization") == ""
					}
				}
				if transport == "gemini" {
					path = "/v1beta/models/gemini-2.5-flash:streamGenerateContent"
					validAuth = r.Header.Get("X-Goog-Api-Key") == "cache-route-private-fixture" && r.Header.Get("Authorization") == "" && r.Header.Get("X-Api-Key") == "" && r.URL.RawQuery == "alt=sse"
				}
				if pinnedGroup && r.Header.Get(service.APIKeyGroupHeader) != "2" {
					validAuth = false
				}
				if r.URL.Path != path || !validAuth {
					rejected.Add(1)
					http.Error(w, "invalid local probe fixture", http.StatusBadRequest)
					return
				}
				if call == 3 {
					var err error
					if pinnedGroup {
						_, err = db.ExecContext(r.Context(), `UPDATE accounts SET credentials=jsonb_set(credentials,'{header_overrides,X-Sub2API-Group-ID}','"3"') WHERE id=$1`, accountID)
					} else {
						_, err = db.ExecContext(r.Context(), `UPDATE accounts SET credentials=jsonb_set(credentials,'{api_key}','"cache-route-private-replaced"') WHERE id=$1`, accountID)
					}
					if err != nil {
						writeError.Store(&err)
					}
				}
				read := 1600
				if (call-1)%3 == 0 {
					read = 0
				}
				w.Header().Set("Content-Type", "text/event-stream")
				if messages {
					input, write := 400, 0
					if read == 0 {
						input, write = 0, 2000
					}
					_, _ = fmt.Fprintf(w, "data: {\"type\":\"message_start\",\"message\":{\"role\":\"assistant\",\"model\":\"claude-sonnet-4-6\",\"usage\":{\"input_tokens\":%d,\"cache_read_input_tokens\":%d,\"cache_creation_input_tokens\":%d,\"output_tokens\":0}}}\n\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"CACHE_OK\"}}\n\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\ndata: {\"type\":\"message_stop\"}\n\n", input, read, write)
				} else if transport == "gemini" {
					_, _ = fmt.Fprintf(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"CACHE_OK\"}]},\"finishReason\":\"STOP\"}]}\n\ndata: {\"usageMetadata\":{\"promptTokenCount\":2000,\"cachedContentTokenCount\":%d,\"candidatesTokenCount\":2,\"totalTokenCount\":2002}}\n\n", read)
				} else if transport == "chat" {
					_, _ = fmt.Fprintf(w, "data: {\"model\":\"wire-model\",\"choices\":[{\"delta\":{\"content\":\"CACHE_OK\"},\"finish_reason\":null}]}\n\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":2000,\"prompt_tokens_details\":{\"cached_tokens\":%d},\"completion_tokens\":2,\"total_tokens\":2002}}\n\ndata: [DONE]\n\n", read)
				} else {
					_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"CACHE_OK\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"model\":\"wire-model\",\"status\":\"completed\",\"usage\":{\"input_tokens\":2000,\"input_tokens_details\":{\"cached_tokens\":%d},\"output_tokens\":2,\"total_tokens\":2002}}}\n\n", read)
				}
			}))
			t.Cleanup(server.Close)
			mode := "force_responses"
			if transport == "chat" {
				mode = "force_chat_completions"
			}
			accounts := repository.NewAccountRepository(client, db, nil)
			account := &service.Account{Name: "cache-route-probe", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
				Status: service.StatusActive, Schedulable: true, Concurrency: 2, Extra: map[string]any{"openai_responses_mode": mode},
				Credentials: map[string]any{"base_url": server.URL, "api_key": "cache-route-private-fixture", "model_mapping": map[string]any{"public-model": "wire-model"}}}
			if messages {
				account.Platform = service.PlatformAnthropic
				account.Credentials["model_mapping"] = map[string]any{"public-model": "claude-sonnet-4-6"}
				account.Extra = map[string]any{}
				if transport == "messages-bearer" {
					account.Extra["anthropic_apikey_auth_scheme"] = service.AnthropicAPIKeyAuthSchemeAuthorizationBearer
				}
			}
			if transport == "gemini" {
				account.Platform = service.PlatformGemini
				account.Credentials["model_mapping"] = map[string]any{"public-model": "gemini-2.5-flash"}
				account.Extra = map[string]any{}
			}
			if pinnedGroup {
				account.Credentials["header_override_enabled"] = true
				account.Credentials["header_overrides"] = map[string]any{service.APIKeyGroupHeader: "2"}
			}
			require.NoError(t, accounts.Create(ctx, account))
			accountID = account.ID
			var accountBefore string
			require.NoError(t, db.QueryRowContext(ctx, `SELECT to_jsonb(a)::text FROM accounts a WHERE id=$1`, accountID).Scan(&accountBefore))
			cfg := &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{AllowInsecureHTTP: true, AllowPrivateHosts: true}}}
			budget := repository.NewMonitoringProbeBudgetRepository(db)
			policy := service.DefaultMonitoringProbeBudgetSettings()
			policy.Enabled, policy.RecoveryReservePercent = true, 0
			_, err := budget.SaveSettings(ctx, policy)
			require.NoError(t, err)
			tests := service.NewAccountTestService(accounts, nil, nil, nil, nil, repository.NewHTTPUpstream(cfg), cfg, nil)
			tests.SetMonitoringBudget(service.NewMonitoringProbeBudgetService(budget))
			input := service.UpstreamCacheProbeInput{Model: "public-model", PrefixBlocks: 16, IntervalsMS: []int{0, 0}, TimeoutSeconds: 10}
			if messages {
				input.ServiceTier = "standard_only"
			}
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
			if pinnedGroup {
				_, err = db.ExecContext(ctx, `UPDATE accounts SET credentials=jsonb_set(credentials,'{header_overrides,X-Sub2API-Group-ID}','"2"') WHERE id=$1`, accountID)
			} else {
				_, err = db.ExecContext(ctx, `UPDATE accounts SET credentials=jsonb_set(credentials,'{api_key}','"cache-route-private-fixture"') WHERE id=$1`, accountID)
			}
			require.NoError(t, err)
			recovered, err := tests.RunUpstreamCacheProbe(ctx, accountID, input, nil)
			require.NoError(t, err)
			require.Equal(t, "completed", recovered.Status)
			require.Equal(t, "hit_observed", recovered.Verdict)
			require.Equal(t, "same_configured_route", recovered.RouteContinuity)
			require.Equal(t, 2, recovered.ObservedWarmRounds)
			require.InDelta(t, .8, *recovered.TokenHitRate, 1e-12)
			if messages {
				require.Equal(t, "messages_http", recovered.Rounds[0].Scope.Protocol)
				require.Equal(t, "disabled", recovered.Rounds[0].Scope.ThinkingMode)
				require.Equal(t, "canonical_messages_cumulative_usage", recovered.Rounds[0].Cache.Source)
				require.EqualValues(t, 2000, *recovered.Rounds[0].Cache.WriteTokens)
				require.EqualValues(t, 2000, *recovered.Rounds[1].Cache.InputTokens)
			}
			if transport == "gemini" {
				require.Equal(t, "gemini_http", recovered.Rounds[0].Scope.Protocol)
				require.Empty(t, recovered.Rounds[0].Scope.ThinkingMode, "unspecified native thinking is not reported as disabled")
				require.Equal(t, "canonical_gemini_usage_metadata", recovered.Rounds[0].Cache.Source)
				require.Nil(t, recovered.Rounds[0].Cache.WriteTokens)
				require.EqualValues(t, 2000, *recovered.Rounds[1].Cache.InputTokens)
			}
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
			var accountAfter string
			require.NoError(t, db.QueryRowContext(ctx, `SELECT to_jsonb(a)::text FROM accounts a WHERE id=$1`, accountID).Scan(&accountAfter))
			var changedFields string
			require.NoError(t, db.QueryRowContext(ctx, `SELECT COALESCE(jsonb_agg(b.key ORDER BY b.key),'[]'::jsonb)::text
 FROM jsonb_each($1::jsonb) b JOIN jsonb_each($2::jsonb) a USING(key) WHERE a.value IS DISTINCT FROM b.value`, accountBefore, accountAfter).Scan(&changedFields))
			require.Equal(t, `["ai_ops_revision"]`, changedFields, "only the two explicit fixture route edits advance the native configuration fence")
			var expectedAccount bool
			require.NoError(t, db.QueryRowContext(ctx, `SELECT $2::jsonb = jsonb_set($1::jsonb,'{ai_ops_revision}',
 to_jsonb(($1::jsonb->>'ai_ops_revision')::bigint+2))`, accountBefore, accountAfter).Scan(&expectedAccount))
			require.True(t, expectedAccount, "compare the complete account row, including exactly two native revision increments, without disclosing values")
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
