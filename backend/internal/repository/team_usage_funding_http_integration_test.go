//go:build integration

package repository_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const teamFundingMessagesJSON = `{"id":"msg_team_fixture","type":"message","role":"assistant","model":"claude-sonnet-4","content":[{"type":"text","text":"local ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1000,"output_tokens":200}}`

const teamFundingMessagesStream = `
event: message_start
data: {"type":"message_start","message":{"id":"msg_team_fixture","type":"message","role":"assistant","model":"claude-sonnet-4","content":[],"usage":{"input_tokens":1000}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"local ok"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":200}}

event: message_stop
data: {"type":"message_stop"}

`

const teamFundingOpenAIResponse = `{"id":"resp_team_fixture","object":"response","status":"completed","model":"gpt-5.2","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"local ok","annotations":[]}]}],"usage":{"input_tokens":1000,"output_tokens":200,"total_tokens":1200}}`
const teamFundingOpenAIResponseStream = "event: response.completed\ndata: " + `{"type":"response.completed","response":` + teamFundingOpenAIResponse + "}\n\n"
const teamFundingGeminiResponse = `{"candidates":[{"content":{"role":"model","parts":[{"text":"local ok"}]},"finishReason":"STOP","index":0}],"usageMetadata":{"promptTokenCount":1000,"candidatesTokenCount":200,"totalTokenCount":1200},"modelVersion":"gemini-4-hydrogen"}`
const teamFundingGeminiStream = "data: " + teamFundingGeminiResponse + "\n\n"

type teamFundingTestTransport struct{ *httptest.Server }

func (u teamFundingTestTransport) Do(r *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	if r.URL == nil || r.URL.Scheme != "http" || r.URL.Host != strings.TrimPrefix(u.URL, "http://") {
		return nil, errors.New("isolated fixture permits only its own upstream")
	}
	return u.Client().Do(r)
}
func (u teamFundingTestTransport) DoWithTLS(r *http.Request, proxy string, id int64, n int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(r, proxy, id, n)
}

func TestTeamUsageFundingHTTP(t *testing.T) {
	for _, tc := range []struct {
		name, platform, path, payload, upstreamBody string
		wantCost                                    float64
		faultTable                                  string
	}{
		{"messages", service.PlatformAnthropic, "/v1/messages",
			`{"model":"claude-sonnet-4","messages":[{"role":"user","content":"hello"}],"max_tokens":450}`,
			teamFundingMessagesJSON,
			.012, "usage_logs"},
		{"anthropic-chat", service.PlatformAnthropic, "/v1/chat/completions",
			`{"model":"claude-sonnet-4","messages":[{"role":"user","content":"hello"}],"max_tokens":450}`,
			teamFundingMessagesStream,
			.012, ""},
		{"anthropic-responses", service.PlatformAnthropic, "/v1/responses",
			`{"model":"claude-sonnet-4","input":"hello","max_output_tokens":450}`,
			teamFundingMessagesStream,
			.012, ""},
		{"openai-chat", service.PlatformOpenAI, "/v1/chat/completions",
			`{"model":"gpt-5.2","messages":[{"role":"user","content":"hello"}],"max_completion_tokens":450}`,
			`{"id":"chatcmpl_team_fixture","object":"chat.completion","model":"gpt-5.2","choices":[{"index":0,"message":{"role":"assistant","content":"local ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1000,"completion_tokens":200,"total_tokens":1200}}`,
			.0091, ""},
		{"responses", service.PlatformOpenAI, "/v1/responses",
			`{"model":"gpt-5.2","input":"hello","max_output_tokens":450}`,
			teamFundingOpenAIResponse,
			.0091, "usage_logs"},
		{"journal-unavailable", service.PlatformOpenAI, "/v1/responses",
			`{"model":"gpt-5.2","input":"hello","max_output_tokens":450}`,
			teamFundingOpenAIResponse,
			.0091, "usage_billing_events"},
		{"openai-messages", service.PlatformOpenAI, "/v1/messages",
			`{"model":"gpt-5.2","messages":[{"role":"user","content":"hello"}],"max_tokens":450}`,
			teamFundingOpenAIResponseStream,
			.0091, ""},
		{"gemini", service.PlatformGemini, "/v1beta/models/gemini-4-hydrogen:generateContent",
			`{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"maxOutputTokens":900}}`,
			teamFundingGeminiResponse,
			.006, ""},
		{"gemini-stream", service.PlatformGemini, "/v1beta/models/gemini-4-hydrogen:streamGenerateContent?alt=sse",
			`{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"maxOutputTokens":900}}`,
			teamFundingGeminiStream,
			.006, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := repository.NewTeamFundingHTTPFixture(t)
			db, client := f.DB, f.Client
			team, keyID, userID := f.TeamID, f.KeyID, f.UserID
			ledger := repository.NewUsageBillingRepository(client, db)
			groups := repository.NewGroupRepository(client, db)
			group := &service.Group{Name: "team-text", Platform: tc.platform, Status: service.StatusActive, SubscriptionType: service.SubscriptionTypeStandard, RateMultiplier: 1}
			group.AllowMessagesDispatch = tc.name == "openai-messages"
			require.NoError(t, groups.Create(ctx, group))
			exec := func(query string, values ...any) {
				t.Helper()
				_, err := db.ExecContext(ctx, query, values...)
				require.NoError(t, err)
			}
			exec("UPDATE api_keys SET group_id=$1 WHERE id=$2", group.ID, keyID)
			exec("UPDATE users SET balance=0,concurrency=8 WHERE id=$1", userID)
			exec("UPDATE teams SET balance=.02,daily_limit_usd=.02 WHERE id=$1", team)
			exec("INSERT INTO user_platform_quotas(user_id,platform,daily_limit_usd) VALUES($1,$2,0)", userID, tc.platform)

			var calls atomic.Int32
			var admit atomic.Bool
			arrived := make(chan struct{}, 8)
			release := make(chan struct{})
			var releaseOnce sync.Once
			pass := func() { releaseOnce.Do(func() { close(release) }) }
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				calls.Add(1)
				if !admit.Load() {
					http.Error(w, "unexpected send before admission", http.StatusBadRequest)
					return
				}
				arrived <- struct{}{}
				select {
				case <-release:
				case <-req.Context().Done():
					return
				}
				contentType := "application/json"
				switch tc.upstreamBody {
				case teamFundingMessagesStream, teamFundingOpenAIResponseStream, teamFundingGeminiStream:
					contentType = "text/event-stream"
				}
				w.Header().Set("Content-Type", contentType)
				w.Header().Set(service.ProviderUsageIDHeader, "upstream-team-fixture")
				_, _ = io.WriteString(w, tc.upstreamBody)
			}))
			defer upstream.Close()
			defer pass()
			accounts := repository.NewAccountRepository(client, db, nil)
			account := &service.Account{Name: "team-loopback", Platform: tc.platform, Type: service.AccountTypeAPIKey,
				Schedulable: true, Status: service.StatusActive, Concurrency: 4,
				Extra: map[string]any{"openai_responses_supported": tc.path != "/v1/chat/completions"}, Credentials: map[string]any{"api_key": "fixture", "base_url": upstream.URL}}
			require.NoError(t, accounts.Create(ctx, account))
			exec("INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)", account.ID, group.ID)
			fundsCache := repository.NewBillingCache(f.Redis)
			require.NoError(t, fundsCache.SetUserBalance(ctx, userID, 0))
			cfg := &config.Config{RunMode: config.RunModeStandard}
			cfg.Default.RateMultiplier = 1
			cfg.Security.URLAllowlist.AllowInsecureHTTP = true
			cfg.Gateway.Scheduling.DbFallbackEnabled = true
			cfg.APIKeyAuth.L2TTLSeconds = 30
			users, keys := repository.NewUserRepository(client, db), repository.NewAPIKeyRepository(client, db)
			limits := repository.NewUserPlatformQuotaServiceAdapter(repository.NewUserPlatformQuotaRepository(client))
			rates := repository.NewUserGroupRateRepository(db)
			baseRate := 2.0
			require.NoError(t, rates.SyncUserGroupRates(ctx, userID, map[int64]*float64{group.ID: &baseRate}))
			authCache := repository.NewAPIKeyCache(f.Redis)
			keySvc := service.NewAPIKeyService(keys, users, groups, nil, rates, authCache, cfg)
			stored, err := keys.GetByID(ctx, keyID)
			require.NoError(t, err)
			warmed, err := keySvc.GetByKey(ctx, stored.Key)
			require.NoError(t, err)
			require.Equal(t, &team, warmed.TeamID)
			require.Empty(t, warmed.FundingLeaseID)
			// New auth service has no local state and must preserve team ownership
			// even when the upstream PostgreSQL lookup is not available.
			fromRedis := service.NewAPIKeyService(nil, users, groups, nil, rates, authCache, cfg)
			warm, err := fromRedis.GetByKey(ctx, stored.Key)
			require.NoError(t, err)
			require.Equal(t, &team, warm.TeamID)
			require.Empty(t, warm.FundingLeaseID)
			require.Zero(t, warm.Quota)
			require.Zero(t, warm.RateLimit5h)
			// A change behind a warm credential cache must take effect for
			// both the reservation and the later ledger increment.
			exec("UPDATE api_keys SET quota=10,rate_limit_5h=10 WHERE id=$1", keyID)
			_, err = keySvc.Update(ctx, keyID, userID, service.UpdateAPIKeyRequest{})
			require.ErrorIs(t, err, service.ErrInsufficientPerms)
			require.ErrorIs(t, keySvc.Delete(ctx, keyID, userID), service.ErrInsufficientPerms)

			billingCache := service.NewBillingCacheService(fundsCache, users, nil, keys, nil, rates, cfg, limits)
			t.Cleanup(billingCache.Stop)
			snapshot := service.NewSchedulerSnapshotService(nil, nil, accounts, groups, cfg)
			usage := repository.NewUsageLogRepository(client, db)
			pricing := service.NewBillingService(cfg, nil)
			concurrency := service.NewConcurrencyService(repository.NewConcurrencyCache(f.Redis, 1, 60))
			sticky := repository.NewGatewayCache(f.Redis)
			deferred := &service.DeferredService{}
			transport := teamFundingTestTransport{upstream}
			router := gin.New()
			router.Use(middleware.ClientRequestID())
			if tc.platform == service.PlatformGemini {
				router.Use(middleware.APIKeyAuthWithSubscriptionGoogle(keySvc, nil, cfg))
			} else {
				router.Use(gin.HandlerFunc(middleware.NewAPIKeyAuthMiddleware(keySvc, nil, cfg)))
			}
			router.GET("/v1/responses", func(c *gin.Context) { c.Status(http.StatusTeapot) })
			if tc.platform == service.PlatformOpenAI {
				v := service.NewOpenAIGatewayService(accounts, nil, usage, ledger, users, nil, rates, sticky, cfg, snapshot, concurrency, pricing, nil, billingCache, transport, deferred, nil, nil, nil, nil, nil, nil, limits)
				t.Cleanup(v.StopOpenAICodexTicketHarvester)
				t.Cleanup(v.CloseOpenAIWSPool)
				h := handler.NewOpenAIGatewayHandler(v, concurrency, billingCache, keySvc, nil, nil, nil, nil, cfg)
				switch tc.path {
				case "/v1/chat/completions":
					router.POST(tc.path, h.ChatCompletions)
				case "/v1/messages":
					router.POST(tc.path, h.Messages)
				default:
					router.POST(tc.path, h.Responses)
				}
			} else {
				v := service.NewGatewayService(accounts, groups, usage, ledger, users, nil, rates, sticky, cfg, snapshot, concurrency,
					pricing, nil, billingCache, nil, transport, deferred, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, limits)
				var gemini *service.GeminiMessagesCompatService
				if tc.platform == service.PlatformGemini {
					gemini = service.NewGeminiMessagesCompatService(accounts, groups, sticky, snapshot, nil, nil, transport, nil, concurrency, cfg)
				}
				h := handler.NewGatewayHandler(v, nil, gemini, nil, nil, concurrency, billingCache, nil, keySvc, nil, nil, nil, nil, cfg, nil)
				switch {
				case tc.platform == service.PlatformGemini:
					router.POST("/v1beta/models/*modelAction", h.GeminiV1BetaModels)
				case tc.path == "/v1/chat/completions":
					router.POST(tc.path, h.ChatCompletions)
				case tc.path == "/v1/responses":
					router.POST(tc.path, h.Responses)
				default:
					router.POST(tc.path, h.Messages)
				}
			}
			do := func(requestCtx context.Context, method, path, payload, credential string) *httptest.ResponseRecorder {
				req := httptest.NewRequestWithContext(requestCtx, method, path, strings.NewReader(payload))
				req.Header.Set("Authorization", "Bearer "+credential)
				req.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				router.ServeHTTP(w, req)
				return w
			}
			reqLimit, stop := context.WithTimeout(ctx, 4*time.Second)
			out := do(reqLimit, http.MethodPost, tc.path, tc.payload, stored.Key)
			stop()
			require.Equal(t, http.StatusForbidden, out.Code, out.Body.String())
			require.Zero(t, calls.Load(), "default-off does not send via the team or personal wallet")
			require.Equal(t, http.StatusServiceUnavailable, do(ctx, http.MethodGet, "/v1/responses", "", stored.Key).Code, "HTTP text scope does not grant WS")
			require.NoError(t, repository.NewSettingRepository(client).Set(ctx, "teams_enabled", "true"))
			exec("UPDATE team_members SET status='suspended' WHERE team_id=$1", team)
			out = do(ctx, http.MethodPost, tc.path, tc.payload, stored.Key)
			require.Equal(t, http.StatusForbidden, out.Code, out.Body.String())
			require.Zero(t, calls.Load(), "membership changes must be checked behind warm auth")
			exec("UPDATE team_members SET status='active' WHERE team_id=$1", team)

			workspace := teamHTTPFixtureFor(t, f)
			owner := workspace.token(userID)
			path := fmt.Sprintf("/%d", team)
			workspace.call(owner, "PATCH", path, `{"status":"disabled"}`, 200)
			reqLimit, stop = context.WithTimeout(ctx, 4*time.Second)
			out = do(reqLimit, http.MethodPost, tc.path, tc.payload, stored.Key)
			stop()
			require.Equal(t, http.StatusForbidden, out.Code, out.Body.String())
			require.Zero(t, calls.Load(), "pause must stop requests behind a warm cache")
			workspace.call(owner, "PATCH", path, `{"status":"active"}`, 200)

			extra := &service.Group{Name: "team-extra", Platform: tc.platform, Status: service.StatusActive, SubscriptionType: service.SubscriptionTypeStandard, RateMultiplier: 1}
			require.NoError(t, groups.Create(ctx, extra))
			policy := func(id int64) {
				t.Helper()
				workspace.call(owner, "PATCH", fmt.Sprintf("%s/members/%d", path, userID), fmt.Sprintf(`{"quota_period":"monthly","allowed_group_ids":[%d]}`, id), 200)
			}
			policy(extra.ID)
			reqLimit, stop = context.WithTimeout(ctx, 4*time.Second)
			out = do(reqLimit, http.MethodPost, tc.path, tc.payload, stored.Key)
			stop()
			require.Equal(t, http.StatusForbidden, out.Code, out.Body.String())
			require.Zero(t, calls.Load(), "member policy must stop new reservations behind a warm cache")
			policy(group.ID)
			exec("INSERT INTO api_key_groups(api_key_id,group_id) VALUES($1,$2)", keyID, extra.ID)
			reqLimit, stop = context.WithTimeout(ctx, 4*time.Second)
			out = do(reqLimit, http.MethodPost, tc.path, tc.payload, stored.Key)
			stop()
			require.Zero(t, calls.Load(), "an additional binding must stop a previously cached single-group request")
			require.Equal(t, http.StatusForbidden, out.Code, out.Body.String())
			var unchanged bool
			require.NoError(t, db.QueryRowContext(ctx, `SELECT balance=.02 AND NOT EXISTS (
				SELECT 1 FROM team_request_leases WHERE team_id=$1) FROM teams WHERE id=$1`, team).Scan(&unchanged))
			require.True(t, unchanged)
			exec("DELETE FROM api_key_groups WHERE api_key_id=$1 AND group_id=$2", keyID, extra.ID)
			admit.Store(true)

			// Exercise a one-time issued credential through a real handler,
			// including a ledger write failure and settlement replay.
			if tc.name == "responses" {
				actor, err := users.GetByID(ctx, userID)
				require.NoError(t, err)
				change, err := repository.NewTeamRepository(db, f.Redis).CreateTeamKey(ctx, actor, team, service.CreateAPIKeyRequest{Name: "issued-text", GroupID: &group.ID, Quota: 10, RateLimit5h: 10})
				require.NoError(t, err)
				stored, keyID = change.Key, change.Key.ID
				stored.Key = change.Issued
			}

			if tc.name == "messages" {
				cancelled, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				done := make(chan *httptest.ResponseRecorder, 1)
				go func() { done <- do(cancelled, http.MethodPost, tc.path, tc.payload, stored.Key) }()
				select {
				case <-arrived:
				case <-done:
					t.Fatal("cancelled request did not reach fixture")
				case <-cancelled.Done():
					t.Fatal("timed out waiting for cancellation fixture")
				}
				cancel()
				select {
				case <-done:
				case <-time.After(5 * time.Second):
					t.Fatal("cancelled request retained handler")
				}
				var cancelledLeases, cancelledLogs int
				require.NoError(t, db.QueryRowContext(ctx, "SELECT (SELECT count(*) FROM team_request_leases),(SELECT count(*) FROM usage_logs)").
					Scan(&cancelledLeases, &cancelledLogs))
				require.Equal(t, []int{0, 0}, []int{cancelledLeases, cancelledLogs}, "cancelled text with no usage releases its lease")
				calls.Store(0)
			}

			exec(`UPDATE team_members SET quota_period='monthly',quota_limit=1,quota_used=1,quota_month_start=team_current_month()-interval '1 month' WHERE team_id=$1`, team)
			// Exercise both sides of the durable handoff, before staging and
			// after staging but before the canonical usage insert commits.
			if tc.faultTable != "" {
				exec(`CREATE FUNCTION team_http_usage_fault() RETURNS trigger LANGUAGE plpgsql AS $$
					BEGIN RAISE EXCEPTION 'isolated team fixture usage failure'; END; $$;
					CREATE TRIGGER team_http_usage_fault BEFORE INSERT ON ` + tc.faultTable + ` FOR EACH ROW EXECUTE FUNCTION team_http_usage_fault()`)
			}
			a, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- do(a, http.MethodPost, tc.path, tc.payload, stored.Key) }()
			select {
			case <-arrived:
			case w := <-done:
				t.Fatalf("first admitted request did not reach local upstream: HTTP %d %s", w.Code, w.Body.String())
			case <-a.Done():
				t.Fatal("timed out waiting for local upstream")
			}
			var lease string
			require.NoError(t, db.QueryRowContext(ctx, "SELECT id FROM team_request_leases WHERE api_key_id=$1", keyID).Scan(&lease))
			require.NotEmpty(t, lease)
			require.Equal(t, "no_event", repository.ReadTeamLeaseReport(t, db)[lease].Finding)
			b, cancelB := context.WithTimeout(ctx, 3*time.Second)
			out = do(b, http.MethodPost, tc.path, tc.payload, stored.Key)
			cancelB()
			require.Equal(t, http.StatusForbidden, out.Code, out.Body.String())
			require.Contains(t, out.Body.String(), "team balance")
			require.EqualValues(t, 1, calls.Load())
			// Tightening access stops new spend without cancelling the existing reservation.
			policy(extra.ID)
			var priorMonth bool
			require.NoError(t, db.QueryRowContext(ctx, `SELECT quota_month_start<team_current_month() AND quota_used=1 FROM team_members WHERE team_id=$1 AND user_id=$2`, team, userID).Scan(&priorMonth))
			require.True(t, priorMonth, "group edits must not roll the period before settlement")
			newRate := 9.0
			require.NoError(t, rates.SyncUserGroupRates(ctx, userID, map[int64]*float64{group.ID: &newRate}))
			pass()
			select {
			case out = <-done:
			case <-a.Done():
				t.Fatal("admitted request failed to finish")
			}
			require.Equal(t, 200, out.Code, out.Body.String())
			require.Contains(t, out.Body.String(), "local ok")
			eventID := out.Header().Get(service.ProviderUsageIDHeader)
			require.NotEmpty(t, eventID)
			if tc.faultTable == "usage_billing_events" {
				exec("DROP TRIGGER team_http_usage_fault ON usage_billing_events")
				// A successful upstream response without a durable event must
				// remain reserved. Neither wallet can be charged speculatively.
				var balance, personal, reserved float64
				var events, logs int
				require.NoError(t, db.QueryRowContext(ctx, `SELECT t.balance,u.balance,l.reserved_amount,
					(SELECT count(*) FROM usage_billing_events),(SELECT count(*) FROM usage_logs)
					FROM team_request_leases l JOIN teams t ON t.id=l.team_id JOIN users u ON u.id=l.user_id
					WHERE l.id=$1 AND l.api_key_id=$2`, lease, keyID).Scan(&balance, &personal, &reserved, &events, &logs))
				require.Equal(t, .02, balance)
				require.Zero(t, personal)
				require.Positive(t, reserved)
				require.Zero(t, events)
				require.Zero(t, logs)
				report := repository.ReadTeamLeaseReport(t, db)
				require.Len(t, report, 1)
				require.Equal(t, "no_event", report[lease].Finding)
				require.False(t, report[lease].Request.Valid)
				require.EqualValues(t, 1, calls.Load())
				t.Logf("upstream calls=1 events=%d logs=%d finding=%s reserved=%.8f", events, logs, report[lease].Finding, reserved)
				return
			}
			var version, pending, leases, logs int
			var state, eventLease string
			require.NoError(t, db.QueryRowContext(ctx, `SELECT schema_version,state,payload->'command'->>'funding_lease_id',
				(SELECT count(*) FROM team_request_leases),(SELECT count(*) FROM usage_logs),(SELECT count(*) FROM billing_balance_pending)
				FROM usage_billing_events WHERE request_id=$1 AND api_key_id=$2`, eventID, keyID).Scan(&version, &state, &eventLease, &leases, &logs, &pending))
			require.Equal(t, 2, version)
			require.Equal(t, lease, eventLease)
			if tc.faultTable == "usage_logs" {
				require.Equal(t, "pending", state)
				row := repository.ReadTeamLeaseReport(t, db)[lease]
				require.Equal(t, state, row.Finding)
				require.Equal(t, eventID, row.Request.String)
				require.Equal(t, []int{1, 0, 0}, []int{leases, logs, pending})
				exec("DROP TRIGGER team_http_usage_fault ON usage_logs")
			} else {
				require.Equal(t, "complete", state)
				require.Equal(t, []int{0, 1, 0}, []int{leases, logs, pending})
			}
			worker := repository.RequireFixtureType[service.DurableUsageBillingRepository](t, repository.NewUsageBillingRepository(client, db))
			event := service.UsageBillingEventKey{RequestID: eventID, APIKeyID: keyID}
			for i := 0; i < 2; i++ {
				got, err := worker.ApplyStagedUsageBilling(ctx, event)
				require.NoError(t, err)
				require.True(t, got.Settled)
				require.Equal(t, i == 0 && tc.faultTable == "usage_logs", got.Result.Applied)
			}

			var personal, balance, cost, member, keyQuota, keyWindow, teamDay float64
			var savedGroup, savedAccount, payer int64
			var upstreamID string
			require.NoError(t, db.QueryRowContext(ctx, `SELECT u.balance,t.balance,l.actual_cost,m.quota_used,k.quota_used,k.usage_5h,t.daily_usage_usd,
			  l.group_id,l.account_id,q.debited_team_id,COALESCE(l.upstream_request_id,'')
			  FROM usage_logs l JOIN usage_billing_quotes q USING (request_id,api_key_id)
			  JOIN api_keys k ON k.id=l.api_key_id JOIN users u ON u.id=k.user_id
			  JOIN teams t ON t.id=k.team_id JOIN team_members m ON m.team_id=t.id AND m.user_id=u.id
			  WHERE l.request_id=$1 AND l.api_key_id=$2`, eventID, keyID).Scan(&personal, &balance, &cost, &member, &keyQuota, &keyWindow, &teamDay, &savedGroup, &savedAccount, &payer, &upstreamID))
			require.Zero(t, personal)
			var currentMonth bool
			require.NoError(t, db.QueryRowContext(ctx, `SELECT quota_month_start=team_current_month() FROM team_members WHERE team_id=$1 AND user_id=$2`, team, userID).Scan(&currentMonth))
			require.True(t, currentMonth)
			require.Equal(t, service.QuantizeUsageBillingAmount(.02-tc.wantCost), balance)
			require.Equal(t, []float64{tc.wantCost, tc.wantCost, tc.wantCost, tc.wantCost, tc.wantCost}, []float64{cost, member, keyQuota, keyWindow, teamDay})
			require.Equal(t, []int64{group.ID, account.ID, team}, []int64{savedGroup, savedAccount, payer})
			require.Equal(t, "upstream-team-fixture", upstreamID)
			cached, err := fundsCache.GetUserBalance(ctx, userID)
			require.NoError(t, err)
			require.Zero(t, cached)
			require.Empty(t, repository.ReadTeamLeaseReport(t, db))
			require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM usage_logs").Scan(&logs))
			require.Equal(t, 1, logs)

			summary, err := repository.NewTeamRepository(db, f.Redis).GetTeamUsageSummary(ctx, userID, team, "", "")
			require.NoError(t, err)
			require.Len(t, summary.Members, 1)
			require.Equal(t, userID, summary.Members[0].UserID)
			require.EqualValues(t, 1, summary.Requests)
			require.Equal(t, summary.TeamUsageTotals, summary.Members[0].TeamUsageTotals)
			posted, err := summary.ActualCost.Float64()
			require.NoError(t, err)
			require.Equal(t, cost, posted)
			t.Logf("%s: one billable physical call, one %.8f team charge, recovery replay stable, no personal debit, zero leases", tc.name, cost)
			if tc.name == "responses" {
				personalKey := &service.APIKey{
					UserID: userID, Key: "sk-personal-only-fixture", GroupID: &group.ID, Name: "personal", Status: service.StatusActive,
				}
				require.NoError(t, keys.Create(ctx, personalKey))
				exec("UPDATE users SET balance=1 WHERE id=$1", userID)
				exec("UPDATE user_platform_quotas SET daily_limit_usd=100 WHERE user_id=$1 AND platform=$2", userID, tc.platform)
				require.NoError(t, fundsCache.SetUserBalance(ctx, userID, 1))
				require.NoError(t, rates.SyncUserGroupRates(ctx, userID, map[int64]*float64{group.ID: &baseRate}))
				// The gateway cached a rate only for the team reservation. A
				// normal request still follows the original direct settlement.
				w := do(ctx, http.MethodPost, tc.path, tc.payload, personalKey.Key)
				require.Equal(t, 200, w.Code, w.Body.String())
				var personalDebit float64
				require.NoError(t, db.QueryRowContext(ctx, `SELECT q.wallet_debit,u.balance
					FROM usage_billing_quotes q JOIN users u ON q.debited_user_id=u.id
					WHERE q.api_key_id=$1 AND q.request_id=$2 AND q.debited_team_id IS NULL`, personalKey.ID, w.Header().Get(service.ProviderUsageIDHeader)).
					Scan(&personalDebit, &personal))
				require.Equal(t, tc.wantCost, personalDebit)
				require.Equal(t, service.QuantizeUsageBillingAmount(1-tc.wantCost), personal)
			}
		})
	}
}
