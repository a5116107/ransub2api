//go:build integration

package repository_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestProfitOperationsHTTPPostgresWithoutModelChannelBinding(t *testing.T) {
	db := repository.ChannelOperationsTestDatabase()
	var account, user, key int64
	now := time.Now().UTC().Truncate(time.Second)
	require.NoError(t, db.QueryRow(`INSERT INTO accounts(name,platform,type,credentials,extra) VALUES('HTTP profit fixture','openai','apikey','{"base_url":"https://http.example:8443/tenant/v1/","api_key":"fixture-do-not-return"}','{"cost_multiplier":0.25}') RETURNING id`).Scan(&account))
	require.NoError(t, db.QueryRow(`INSERT INTO users(email,password_hash) VALUES($1,'fixture-hash') RETURNING id`, fmt.Sprintf("http-profit-%d@test.invalid", now.UnixNano())).Scan(&user))
	require.NoError(t, db.QueryRow(`INSERT INTO api_keys(user_id,key,name) VALUES($1,$2,'HTTP fixture') RETURNING id`, user, fmt.Sprintf("http-profit-fixture-%d", account)).Scan(&key))
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM usage_logs WHERE account_id=$1`, account)
		_, _ = db.Exec(`DELETE FROM users WHERE id=$1`, user)
		_, _ = db.Exec(`DELETE FROM accounts WHERE id=$1`, account)
	})
	_, err := db.Exec(`INSERT INTO usage_logs(user_id,api_key_id,account_id,request_id,model,total_cost,actual_cost,account_stats_cost,account_rate_multiplier,created_at) VALUES($1,$2,$3,'http-profit-request','cache-model',10,4,8,999,$4)`, user, key, account, now.Add(-time.Hour))
	require.NoError(t, err)
	var before string
	require.NoError(t, db.QueryRow(`SELECT row_to_json(u)::text FROM usage_logs u WHERE account_id=$1`, account).Scan(&before))
	h := admin.NewChannelHandler(service.NewChannelService(repository.NewChannelRepository(db), nil, nil, nil, nil), nil, nil)
	r := gin.New()
	r.GET("/profit-operations/snapshot", h.ProfitOperations)
	for _, path := range []string{"profit"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", fmt.Sprintf("/%s-operations/snapshot?account_id=%d&from=%s&until=%s", path, account, now.Add(-24*time.Hour).Format(time.RFC3339), now.Format(time.RFC3339)), nil))
		require.Equal(t, 200, w.Code, w.Body.String())
		require.NotContains(t, w.Body.String(), "fixture-do-not-return")
		require.NotContains(t, w.Body.String(), `"credentials"`)
		var body struct {
			Data struct {
				Attribution string
				Usage       struct {
					Summary struct {
						Requests int
						Profit   float64 `json:"estimated_profit"`
					}
					Rows []struct{ Key string }
				}
			}
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		require.Equal(t, 1, body.Data.Usage.Summary.Requests)
		require.Equal(t, 1.5, body.Data.Usage.Summary.Profit, "standard model charge base, not account statistics override")
		require.Len(t, body.Data.Usage.Rows, 1)
		require.Equal(t, "https://http.example:8443/tenant/v1", body.Data.Usage.Rows[0].Key)
		require.Contains(t, body.Data.Attribution, "estimate")
	}
	var after string
	require.NoError(t, db.QueryRowContext(context.Background(), `SELECT row_to_json(u)::text FROM usage_logs u WHERE account_id=$1`, account).Scan(&after))
	require.Equal(t, before, after, "both endpoints are read-only")
}

// Exercise the existing contract, not a proposed retry policy. Count complete POSTs
// independently of the gateway and compare the customer's debit with the estimate
// attributed to the final account. A timeout is not proof of a supplier charge.
func TestProfitOperationsHTTPSubmittedRetries(t *testing.T) {
	db, client := repository.UpstreamChannelsTestDatabase(t)
	caches, _ := repository.SharedConcurrencyRedisClients(t, 1)
	rdb := caches[0]
	cfg := &config.Config{RunMode: config.RunModeStandard}
	cfg.Default.RateMultiplier, cfg.Runtime.Role = 1, config.RuntimeRoleGateway
	cfg.Security.URLAllowlist.AllowPrivateHosts, cfg.Security.URLAllowlist.AllowInsecureHTTP = true, true
	cfg.Gateway.MaxAccountSwitches = 2
	cfg.Gateway.OpenAIResponseHeaderTimeout = 1
	cfg.Gateway.OpenAIUploadTimeoutSeconds, cfg.Gateway.OpenAIPreOutputBudgetSeconds = 10, 10
	users := repository.NewUserRepository(client, db)
	groups := repository.NewGroupRepository(client, db)
	accounts := repository.NewAccountRepository(client, db, nil)
	keys := repository.NewAPIKeyRepository(client, db)
	logs := repository.NewUsageLogRepository(client, db)
	channels := service.NewChannelService(repository.NewChannelRepository(db), groups, nil, nil, nil)
	prices := service.NewBillingService(cfg, nil)
	concurrency := service.NewConcurrencyService(repository.NewConcurrencyCache(rdb, 15, 60))
	billing := service.NewBillingCacheService(repository.NewBillingCache(rdb), users, nil, keys, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	gateway := service.ProvideOpenAIGatewayService(service.OpenAIGatewayDependencies{
		Accounts: accounts, Config: cfg, Users: users, Cache: repository.NewGatewayCache(rdb), Concurrency: concurrency,
		Upstream: repository.NewHTTPUpstream(cfg), Deferred: &service.DeferredService{}, Channels: channels,
		Billing: prices, BillingCache: billing, Pricing: service.NewModelPricingResolver(channels, prices),
		UsageLogs: logs, UsageBilling: repository.NewUsageBillingRepository(client, db),
	})
	t.Cleanup(gateway.StopOpenAICodexTicketHarvester)
	t.Cleanup(gateway.StopAsyncVideoKeyReleaseRecovery)
	t.Cleanup(gateway.StopBPS403Recovery)
	t.Cleanup(gateway.StopBPSWarmPool)
	t.Cleanup(gateway.CloseOpenAIWSPool)
	t.Cleanup(func() { require.NoError(t, gateway.CloseExcelBPSImages()) })
	keyService := service.NewAPIKeyService(keys, users, groups, nil, nil, nil, cfg)
	customer := handler.NewUsageHandler(service.NewUsageService(logs, users, client, nil), keyService, nil, nil)
	ingress := handler.NewOpenAIGatewayHandler(gateway, concurrency, billing, keyService, nil, nil, nil, nil, cfg)
	router := gin.New()
	router.POST("/v1/responses", gin.HandlerFunc(middleware.NewAPIKeyAuthMiddleware(keyService, nil, cfg)), ingress.Responses)
	router.GET("/profit-operations/snapshot", admin.NewChannelHandler(channels, nil, nil).ProfitOperations)

	for _, tc := range []struct {
		name                 string
		timeouts             int
		refusal              bool
		reported             string
		byResponse           bool
		wantPosts, wantUnits int
		wantBase             float64
	}{
		{"baseline", 0, false, "gpt-5.1", false, 1, 1, .002},
		{"one_timeout", 1, false, "gpt-5.1", false, 2, 2, .002},
		{"two_timeouts", 2, false, "gpt-5.1", false, 3, 3, .002},
		{"refusal", 0, true, "gpt-5.1", false, 2, 1, .002},
		{"timeout_then_refusal", 1, true, "gpt-5.1", false, 3, 2, .002},
		{"all_timeout", 3, false, "gpt-5.1", false, 3, 0, 0},
		{"response_off", 0, false, "fixture-half", false, 1, 1, .002},
		{"response_half", 0, false, "fixture-half", true, 1, 1, .001},
		{"response_half_retry", 1, false, "fixture-half", true, 2, 2, .001},
		{"response_expensive", 0, false, "fixture-double", true, 1, 1, .002},
		{"response_zero", 0, false, "fixture-zero", true, 1, 1, .002},
		{"response_missing", 0, false, "fixture-unlisted", true, 1, 1, .002},
	} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", tc.name, stream), func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
				defer cancel()
				user, err := client.User.Create().SetEmail(uuid.NewString() + "@test.invalid").SetPasswordHash("fixture").SetRole(service.RoleUser).SetStatus(service.StatusActive).SetBalance(1).SetConcurrency(8).Save(ctx)
				require.NoError(t, err)
				rate := 1.0
				card := func(model string, in, out float64) service.ChannelModelPricing {
					return service.ChannelModelPricing{Platform: service.PlatformOpenAI, Models: []string{model}, BillingMode: service.BillingModeToken, InputPrice: &in, OutputPrice: &out}
				}
				group := &service.Group{Name: fmt.Sprintf("retry-%d", user.ID), Platform: service.PlatformOpenAI, Status: service.StatusActive,
					SubscriptionType: service.SubscriptionTypeStandard, RateMultiplier: .2,
					ModelPricing: []service.ChannelModelPricing{card("gpt-5.1", .00001, .00002)}}
				require.NoError(t, groups.Create(ctx, group))
				if tc.reported != "gpt-5.1" {
					source := service.BillingModelSourceRequested
					if tc.byResponse {
						source = service.BillingModelSourceResponse
					}
					_, err = channels.Create(ctx, &service.CreateChannelInput{Name: group.Name, GroupIDs: []int64{group.ID}, BillingModelSource: source, ApplyPricingToAccountStats: true,
						ModelPricing: []service.ChannelModelPricing{card("fixture-half", .000005, .00001), card("fixture-double", .00002, .00004), card("fixture-zero", 0, 0)}})
					require.NoError(t, err)
				}
				key := &service.APIKey{UserID: user.ID, GroupID: &group.ID, Key: uuid.NewString(), Name: group.Name, Status: service.StatusActive, Quota: 1, AllowLongContext: true}
				require.NoError(t, keys.Create(ctx, key))

				var mu sync.Mutex
				var received []int
				var accountIDs [3]int64
				for index := range accountIDs {
					upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						raw, err := io.ReadAll(r.Body)
						if err != nil || r.Method != http.MethodPost || r.URL.Path != "/v1/responses" || !gjson.ValidBytes(raw) || gjson.GetBytes(raw, "input").String() != "synthetic" || gjson.GetBytes(raw, "model").String() != "gpt-5.1" {
							t.Error("expected a complete Responses POST")
							w.WriteHeader(http.StatusBadRequest)
							return
						}
						mu.Lock()
						received = append(received, index)
						n := len(received)
						mu.Unlock()
						if n <= tc.timeouts {
							// Hold headers until this attempt (not its caller) is canceled.
							select {
							case <-r.Context().Done():
							case <-time.After(6 * time.Second):
								t.Error("timed-out request not canceled")
							}
							return
						}
						w.Header().Set("Content-Type", "application/json")
						if tc.refusal && n == tc.timeouts+1 {
							w.WriteHeader(http.StatusTooManyRequests)
							_, _ = io.WriteString(w, `{"error":{"type":"rate_limit_error","message":"synthetic refusal"}}`)
							return
						}
						w.Header().Set("X-Request-Id", uuid.NewString())
						body := `{"id":"resp_synthetic","object":"response","model":"` + tc.reported + `","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"OK"}]}],"usage":{"input_tokens":100,"output_tokens":50,"total_tokens":150}}`
						if stream {
							w.Header().Set("Content-Type", "text/event-stream")
							body = "data: " + `{"type":"response.output_text.delta","delta":"OK"}` + "\n\ndata: " + `{"type":"response.completed","response":` + body + "}\n\n"
						}
						_, _ = io.WriteString(w, body)
					}))
					t.Cleanup(upstream.Close)
					account := &service.Account{Name: fmt.Sprintf("%s-%d", group.Name, index), Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive,
						Schedulable: true, Concurrency: 2, Priority: index + 1, RateMultiplier: &rate,
						Credentials: map[string]any{"base_url": upstream.URL, "api_key": uuid.NewString()}, Extra: map[string]any{service.AccountCostMultiplierExtraKey: .05}}
					require.NoError(t, accounts.Create(ctx, account))
					require.NoError(t, accounts.BindGroups(ctx, account.ID, []int64{group.ID}))
					accountIDs[index] = account.ID
				}
				req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/responses", strings.NewReader(fmt.Sprintf(`{"model":"gpt-5.1","input":"synthetic","stream":%t}`, stream)))
				req.Header.Set("Authorization", "Bearer "+key.Key)
				req.Header.Set("Content-Type", "application/json")
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				require.NoError(t, ctx.Err())
				mu.Lock()
				attempts := append([]int(nil), received...)
				mu.Unlock()
				require.Len(t, attempts, tc.wantPosts, "ingress status=%d", rec.Code)
				seen := map[int]bool{}
				for _, index := range attempts {
					require.False(t, seen[index], "failover must use a different account")
					seen[index] = true
				}
				var wantRows int
				if tc.wantUnits == 0 {
					require.Equal(t, http.StatusBadGateway, rec.Code)
				} else {
					wantRows = 1
					require.Equal(t, http.StatusOK, rec.Code)
					if stream {
						require.Equal(t, 1, strings.Count(rec.Body.String(), `"response.completed"`))
					} else {
						require.Equal(t, "completed", gjson.GetBytes(rec.Body.Bytes(), "status").String())
					}
				}

				// Inspect persisted money independently of both the HTTP report and the usage log.
				var usageRows, quotes, dedup int
				var debit, quota string
				require.NoError(t, db.QueryRowContext(ctx, `SELECT (1-u.balance)::numeric(20,8)::text,k.quota_used::text,
                    (SELECT count(*) FROM usage_logs WHERE api_key_id=k.id),
                    (SELECT count(*) FROM usage_billing_quotes WHERE api_key_id=k.id),
                    (SELECT count(*) FROM usage_billing_dedup WHERE api_key_id=k.id)
                    FROM api_keys k JOIN users u ON u.id=k.user_id WHERE k.id=$1`, key.ID).Scan(&debit, &quota, &usageRows, &quotes, &dedup))
				require.Equal(t, []int{wantRows, wantRows, wantRows}, []int{usageRows, quotes, dedup})
				standard := tc.wantBase * float64(tc.wantUnits)
				income, estimate := .2*standard, .05*standard
				require.Equal(t, fmt.Sprintf("%.8f", income), debit)
				require.Equal(t, debit, quota)
				if wantRows == 1 {
					var usageID, finalID int64
					var requestID, wallet, charged, reported string
					var mismatch bool
					var input, output int
					var inputCost, outputCost, total, actual, quote float64
					require.NoError(t, db.QueryRowContext(ctx, `SELECT l.id,l.account_id,l.request_id,l.upstream_response_model,l.upstream_model_mismatch,l.input_tokens,l.output_tokens,l.input_cost,l.output_cost,l.total_cost,l.actual_cost,
                        q.quoted_actual_cost,q.canonical_actual_cost::text,q.wallet_debit::text
                        FROM usage_logs l JOIN usage_billing_quotes q USING(api_key_id,request_id)
                        JOIN usage_billing_dedup d USING(api_key_id,request_id)
                        WHERE l.api_key_id=$1 AND l.user_id=$2 AND q.debited_user_id=$2 AND l.group_id=$3`, key.ID, user.ID, group.ID).
						Scan(&usageID, &finalID, &requestID, &reported, &mismatch, &input, &output, &inputCost, &outputCost, &total, &actual, &quote, &charged, &wallet))
					require.Equal(t, accountIDs[attempts[len(attempts)-1]], finalID)
					require.Equal(t, tc.reported, reported)
					require.Equal(t, tc.reported != "gpt-5.1", mismatch)
					require.Equal(t, []int{100, 50}, []int{input, output})
					require.InDeltaSlice(t, []float64{tc.wantBase / 2, tc.wantBase / 2, standard, income, income}, []float64{inputCost, outputCost, total, actual, quote}, 1e-10)
					require.Equal(t, debit, charged)
					require.Equal(t, debit, wallet)
					// Exercise the normal receipt handler with an already-authenticated
					// subject; do not expose it as an API-key-authenticated route.
					receipts := func(subject int64) []service.UsageSettledDebit {
						t.Helper()
						w := httptest.NewRecorder()
						c, _ := gin.CreateTestContext(w)
						c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/usage/settled-debits", strings.NewReader(fmt.Sprintf(`{"usage_ids":[%d]}`, usageID)))
						c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: subject})
						customer.SettledDebits(c)
						require.Equal(t, http.StatusOK, w.Code)
						require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
						var items []service.UsageSettledDebit
						require.NoError(t, json.Unmarshal([]byte(gjson.GetBytes(w.Body.Bytes(), "data.items").Raw), &items))
						return items
					}
					require.Equal(t, []service.UsageSettledDebit{{UsageID: usageID, APIKeyID: key.ID, UserID: user.ID, RequestID: requestID, Amount: debit, Currency: "USD"}}, receipts(user.ID))
					require.Empty(t, receipts(user.ID+1))
					var source string
					var cost float64
					require.NoError(t, db.QueryRowContext(ctx, `SELECT procurement_source,procurement_amount FROM account_profit_events WHERE group_id=$1 AND account_id=$2`, group.ID, finalID).Scan(&source, &cost))
					require.Equal(t, "snapshot", source)
					require.InDelta(t, estimate, cost, 1e-10)
				}
				now := time.Now().UTC()
				path := fmt.Sprintf("/profit-operations/snapshot?basis=account_usage&refresh_report=1&group_id=%d&from=%s&until=%s", group.ID, now.Add(-time.Minute).Format(time.RFC3339), now.Add(time.Second).Format(time.RFC3339))
				report := httptest.NewRecorder()
				router.ServeHTTP(report, httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil))
				require.Equal(t, http.StatusOK, report.Code)
				usage := gjson.GetBytes(report.Body.Bytes(), "data.usage")
				require.Equal(t, "account_usage", usage.Get("basis").String())
				for field, want := range map[string]float64{"requests": float64(wantRows), "standard_charge": standard, "request_income": income, "upstream_cost": estimate, "gross_profit": income - estimate, "covered_estimated_cost": estimate, "covered_reconciled_cost": 0} {
					v := usage.Get("summary." + field)
					require.Equal(t, gjson.Number, v.Type, field)
					require.InDelta(t, want, v.Float(), 1e-10, field)
				}
				t.Logf("posts=%d rows=%d debit=%s quota=%s estimated=%.8f reconciled=%.8f", len(attempts), usageRows, debit, quota, usage.Get("summary.upstream_cost").Float(), usage.Get("summary.covered_reconciled_cost").Float())
			})
		}
	}
}
