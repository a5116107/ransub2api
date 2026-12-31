//go:build integration

package repository

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHostedSearchHTTPPostgresKeepsClientFunctionsFreeAndSettlesOnce(t *testing.T) {
	db, client := newBillingAuditDatabase(t)
	ctx := t.Context()
	var hosted atomic.Bool
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer hosted-search-fixture" {
			http.Error(w, "invalid local fixture", http.StatusBadRequest)
			return
		}
		indexed := strings.HasSuffix(r.Header.Get("X-Fixture-Response"), "_indexed")
		output := `{"type":"function_call","id":"client-function","call_id":"local","name":"web_search","arguments":"{}"},{"type":"tool_search_call","execution":"client","id":"discovery","arguments":{}},{"type":"web_search_call","execution":"client","id":"client-execution","status":"completed"}`
		if hosted.Load() {
			output += `,{"type":"web_search_call","id":"paid","status":"completed"}`
			if indexed {
				output += `,{"type":"x_search_call","id":"paid-x","status":"completed"}`
			} else {
				output += `,{"type":"web_search_call","id":"paid","status":"completed"}`
			}
			if strings.HasSuffix(r.Header.Get("X-Fixture-Response"), "_anonymous") {
				output += `,{"type":"web_search_call"},{"type":"web_search_call"},{"type":"x_search_call"}`
			}
		}
		message := `{"type":"message","id":"msg_fixture","status":"completed","role":"assistant","content":[{"type":"output_text","text":"ok"}]}`
		output += `,` + message
		if strings.Contains(r.Header.Get("X-Fixture-Response"), "_sparse") {
			output = message
		}
		response := `{"id":"resp_fixture","object":"response","status":"completed","model":"grok-4.6","output":[` + output + `],"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}`
		if strings.TrimSuffix(r.Header.Get("X-Fixture-Response"), "_anonymous") == "json" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, response)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"web_search_call\",\"execution\":\"client\",\"id\":\"client-execution\",\"status\":\"completed\"}}\n\n")
		if hosted.Load() {
			if indexed {
				for i, kind := range []string{"web_search_call", "x_search_call"} {
					for range 2 {
						_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.output_item.done\",\"output_index\":%d,\"item\":{\"type\":\"%s\",\"status\":\"completed\"}}\n\n", i+3, kind)
					}
				}
				_, _ = io.WriteString(w, "data: {\"type\":\"response.output_item.done\",\"output_index\":3,\"item\":{\"type\":\"web_search_call\",\"id\":\"paid\",\"call_id\":\"paid-call\",\"status\":\"completed\"}}\n\n")
				_, _ = io.WriteString(w, "data: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"web_search_call\",\"call_id\":\"paid-call\",\"status\":\"completed\"}}\n\n")
			} else {
				_, _ = io.WriteString(w, "data: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"web_search_call\",\"id\":\"paid\",\"status\":\"completed\"}}\n\n")
			}
			if strings.HasSuffix(r.Header.Get("X-Fixture-Response"), "_anonymous") {
				for _, kind := range []string{"web_search_call", "web_search_call", "x_search_call"} {
					_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"%s\"}}\n\n", kind)
				}
			}
		}
		_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":%s}\n\n", response)
	}))
	t.Cleanup(server.Close)
	user := mustCreateUser(t, client, &service.User{Email: uuid.NewString() + "@test.invalid", PasswordHash: "fixture", Balance: 1})
	inputPrice, outputPrice, searchPrice := .000001, .000002, 10.0
	group := &service.Group{Name: "hosted-search", Platform: service.PlatformGrok, Status: service.StatusActive, SubscriptionType: service.SubscriptionTypeStandard, RateMultiplier: .2, SearchPricePer1k: &searchPrice,
		ModelPricing: []service.ChannelModelPricing{{Platform: service.PlatformGrok, Models: []string{"grok", "grok-4.6"}, BillingMode: service.BillingModeToken, InputPrice: &inputPrice, OutputPrice: &outputPrice}}}
	groups := NewGroupRepository(client, db)
	require.NoError(t, groups.Create(ctx, group))
	keyRepo := NewAPIKeyRepository(client, db)
	key := &service.APIKey{UserID: user.ID, GroupID: &group.ID, Key: uuid.NewString(), Name: "hosted-search", Status: service.StatusActive, Quota: 1, AllowLongContext: true}
	require.NoError(t, keyRepo.Create(ctx, key))
	key.Group = group
	accounts := NewAccountRepository(client, db, nil)
	account := mustCreateAccount(t, client, &service.Account{Name: "hosted-search", Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Concurrency: 1,
		Credentials: map[string]any{"api_key": "hosted-search-fixture", "base_url": server.URL}})
	chatAccount := mustCreateAccount(t, client, &service.Account{Name: "hosted-search-oauth", Platform: service.PlatformGrok, Type: service.AccountTypeOAuth, Status: service.StatusActive, Schedulable: true, Concurrency: 1,
		Credentials: map[string]any{"access_token": "hosted-search-fixture", "refresh_token": "hosted-search-refresh", "expires_at": time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339), "base_url": server.URL}})
	cfg := &config.Config{}
	cfg.Default.RateMultiplier, cfg.Runtime.Role = 1, config.RuntimeRoleGateway
	cfg.Security.URLAllowlist.AllowInsecureHTTP, cfg.Security.URLAllowlist.AllowPrivateHosts = true, true
	billing := service.NewBillingService(cfg, nil)
	channels := service.NewChannelService(NewChannelRepository(db), groups, nil, nil, nil)
	resolver := service.NewModelPricingResolver(channels, billing)
	keys := service.NewAPIKeyService(keyRepo, NewUserRepository(client, db), groups, nil, nil, nil, cfg)
	svc := service.NewOpenAIGatewayService(accounts, nil, NewUsageLogRepository(client, db), NewUsageBillingRepository(nil, db), NewUserRepository(client, db), nil, nil, nil,
		cfg, nil, nil, billing, nil, nil, NewHTTPUpstream(cfg), &service.DeferredService{}, nil, service.NewGrokTokenProvider(accounts, nil), resolver, channels, nil, nil, nil)
	t.Cleanup(svc.StopOpenAICodexTicketHarvester)
	t.Cleanup(svc.CloseOpenAIWSPool)
	expectedTotal := 0.0
	for _, variant := range []string{"json", "sse", "buffered", "chat", "messages", "chat_sparse", "messages_sparse", "json_anonymous", "sse_anonymous", "buffered_anonymous", "chat_anonymous", "messages_anonymous", "chat_sparse_anonymous", "messages_sparse_anonymous", "chat_stream", "messages_stream", "chat_stream_anonymous", "messages_stream_anonymous", "sse_indexed", "buffered_indexed", "chat_indexed", "messages_indexed", "chat_sparse_indexed", "messages_sparse_indexed", "chat_stream_indexed", "messages_stream_indexed"} {
		entryPoint := strings.TrimSuffix(strings.TrimSuffix(variant, "_anonymous"), "_indexed")
		clientStream := strings.HasSuffix(entryPoint, "_stream")
		mode := strings.TrimSuffix(strings.TrimSuffix(entryPoint, "_sparse"), "_stream")
		for _, paid := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/hosted=%t", variant, paid), func(t *testing.T) {
				hosted.Store(paid)
				accountID := account.ID
				if mode == "chat" {
					accountID = chatAccount.ID
				}
				// Billing notifications can outlive this subtest. Keep the request
				// snapshot immutable while configuring the next request separately.
				selected, err := accounts.GetByID(ctx, accountID)
				require.NoError(t, err)
				body := fmt.Sprintf(`{"model":"grok-4.6","input":"hi","stream":%t}`, mode == "sse")
				path := "/v1/responses"
				if mode == "chat" || mode == "messages" {
					path = "/v1/" + map[string]string{"chat": "chat/completions", "messages": "messages"}[mode]
					body = fmt.Sprintf(`{"model":"grok-4.6","messages":[{"role":"user","content":"hi"}],"max_tokens":256,"prompt_cache_key":"source-fixture","stream":%t}`, clientStream)
				}
				selected.Credentials["header_override_enabled"] = true
				selected.Credentials["header_overrides"] = map[string]any{"X-Fixture-Response": variant}
				require.NoError(t, accounts.Update(ctx, selected))
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
				c.Set("api_key", key)
				before := calls.Load()
				var result *service.OpenAIForwardResult
				switch mode {
				case "chat":
					result, err = svc.ForwardAsChatCompletions(ctx, c, selected, []byte(body), "source-fixture", "")
				case "messages":
					result, err = svc.ForwardAsAnthropic(ctx, c, selected, []byte(body), "source-fixture", "")
				default:
					result, err = svc.Forward(ctx, c, selected, []byte(body))
				}
				var failover *service.UpstreamFailoverError
				if errors.As(err, &failover) {
					t.Logf("local HTTP fixture failed after %d sends: %s", calls.Load()-before, failover.ResponseBody)
				}
				require.NoError(t, err)
				require.NotNil(t, result)
				require.EqualValues(t, 1, calls.Load()-before)
				wantCalls, want := 0, .000004
				if paid {
					wantCalls = 1
					if strings.HasSuffix(variant, "_anonymous") {
						wantCalls = 4
					} else if strings.HasSuffix(variant, "_indexed") {
						wantCalls = 2
					}
					want += float64(wantCalls) * .002
				}
				require.Equal(t, wantCalls, result.SearchCount)
				requestID := uuid.NewString()
				result.RequestID = requestID
				input := &service.OpenAIRecordUsageInput{Result: result, APIKey: key, User: user, Account: selected, APIKeyService: keys, OriginalModel: "grok-4.6"}
				for range 2 {
					require.NoError(t, svc.RecordUsage(ctx, input))
				}
				var count, dedup int
				var amount float64
				require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*),min(actual_cost) FROM usage_logs WHERE api_key_id=$1 AND request_id=$2`, key.ID, requestID).Scan(&count, &amount))
				require.Equal(t, 1, count)
				require.InDelta(t, want, amount, 1e-8)
				require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM usage_billing_dedup WHERE api_key_id=$1 AND request_id=$2`, key.ID, requestID).Scan(&dedup))
				require.Equal(t, 1, dedup)
				expectedTotal += want
			})
		}
	}
	var balance, quota float64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT balance FROM users WHERE id=$1`, user.ID).Scan(&balance))
	require.NoError(t, db.QueryRowContext(ctx, `SELECT quota_used FROM api_keys WHERE id=$1`, key.ID).Scan(&quota))
	require.InDelta(t, 1-expectedTotal, balance, 1e-8)
	require.InDelta(t, expectedTotal, quota, 1e-8)
}

func TestUsageBillingQuoteKeepsRawQuoteAndExactMoneyDelta(t *testing.T) {
	ctx := context.Background()
	db, client := newBillingAuditDatabase(t)
	user := mustCreateUser(t, client, &service.User{Email: uuid.NewString() + "@example.com", PasswordHash: "hash", Balance: 1})
	key := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, Key: "sk-mock-" + uuid.NewString(), Name: "quote", Quota: 1})
	account := mustCreateAccount(t, client, &service.Account{Name: "quote-" + uuid.NewString(), Type: service.AccountTypeAPIKey})
	raw := 0.000078125
	cmd := &service.UsageBillingCommand{RequestID: uuid.NewString(), UserID: user.ID, APIKeyID: key.ID, AccountID: account.ID,
		BalanceCost: raw, APIKeyQuotaCost: raw, QuotedActualCost: &raw}
	repo := NewUsageBillingRepository(nil, db)
	for i := 0; i < 2; i++ {
		_, err := repo.Apply(ctx, cmd)
		require.NoError(t, err)
	}
	var balance, quota, quote, charged string
	require.NoError(t, db.QueryRowContext(ctx, "SELECT balance::text FROM users WHERE id=$1", user.ID).Scan(&balance))
	require.NoError(t, db.QueryRowContext(ctx, "SELECT quota_used::text FROM api_keys WHERE id=$1", key.ID).Scan(&quota))
	require.NoError(t, db.QueryRowContext(ctx, "SELECT quoted_actual_cost::text,canonical_actual_cost::text FROM usage_billing_quotes WHERE request_id=$1 AND api_key_id=$2", cmd.RequestID, key.ID).Scan(&quote, &charged))
	require.Equal(t, "0.99992187", balance)
	require.Equal(t, "0.00007813", quota)
	require.Equal(t, "0.000078125", quote)
	require.Equal(t, "0.00007813", charged)

	insertUsage := func(request string) (id int64) {
		t.Helper()
		require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO usage_logs(user_id,api_key_id,account_id,request_id,model,actual_cost) VALUES($1,$2,$3,$4,'fixture',$5) RETURNING id`, user.ID, key.ID, account.ID, request, raw).Scan(&id))
		return
	}
	id := insertUsage(cmd.RequestID)
	// A positive Simple Mode/API-key quota quote is NOT a wallet debit.
	quotaOnly := &service.UsageBillingCommand{RequestID: uuid.NewString(), UserID: user.ID, APIKeyID: key.ID, AccountID: account.ID, APIKeyQuotaCost: raw, QuotedActualCost: &raw}
	_, err := repo.Apply(ctx, quotaOnly)
	require.NoError(t, err)
	ids := []int64{id, insertUsage(quotaOnly.RequestID), insertUsage("historic-unproven")}
	reader := &usageLogRepository{sql: db}
	debits, err := reader.ReadUsageSettledDebits(ctx, user.ID, ids)
	require.NoError(t, err)
	require.Equal(t, []service.UsageSettledDebit{{UsageID: id, UserID: user.ID, APIKeyID: key.ID, RequestID: cmd.RequestID, Amount: "0.00007813", Currency: "USD"}}, debits)
	other, err := reader.ReadUsageSettledDebits(ctx, user.ID+1, ids)
	require.NoError(t, err)
	require.Empty(t, other)
}

func TestUsageBillingRawQuoteBoundarySurvivesStorageWithoutDoubleRounding(t *testing.T) {
	for _, tc := range []struct {
		raw              float64
		quote, canonical string
	}{
		{0.00000000495, "0.00000000495", "0.00000000"},
		{0.00000000505, "0.00000000505", "0.00000001"},
	} {
		ctx := context.Background()
		db, client := newBillingAuditDatabase(t)
		user := mustCreateUser(t, client, &service.User{Email: uuid.NewString() + "@example.com", PasswordHash: "hash", Balance: 1})
		key := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, Key: "sk-mock-" + uuid.NewString(), Name: "quote-boundary", Quota: 1})
		cmd := &service.UsageBillingCommand{RequestID: uuid.NewString(), UserID: user.ID, APIKeyID: key.ID,
			BalanceCost: tc.raw, APIKeyQuotaCost: tc.raw, QuotedActualCost: &tc.raw}
		_, err := NewUsageBillingRepository(nil, db).Apply(ctx, cmd)
		require.NoError(t, err)
		var quote, canonical string
		var version int
		require.NoError(t, db.QueryRowContext(ctx, `SELECT quoted_actual_cost::text,canonical_actual_cost::text,quote_encoding_version
			FROM usage_billing_quotes WHERE request_id=$1 AND api_key_id=$2`, cmd.RequestID, key.ID).Scan(&quote, &canonical, &version))
		require.Equal(t, tc.quote, quote)
		require.Equal(t, tc.canonical, canonical)
		require.Equal(t, 1, version)
		var quota string
		require.NoError(t, db.QueryRowContext(ctx, "SELECT quota_used::text FROM api_keys WHERE id=$1", key.ID).Scan(&quota))
		require.Equal(t, tc.canonical, quota, "canonical receipt is the executed command, not a re-rounded stored quote")
	}
}

func TestUsageBillingKeepsAdmittedSaleThroughPostgresRateChange(t *testing.T) {
	testUsageBillingKeepsAdmittedSaleThroughPostgresRateChange(t, service.PlatformOpenAI, "catalog")
}

func TestUsageBillingCompositeKeepsParentSaleThroughPostgresRateChange(t *testing.T) {
	testUsageBillingKeepsAdmittedSaleThroughPostgresRateChange(t, service.PlatformComposite, "group")
}

func TestUsageBillingCompositeChannelKeepsParentSaleThroughPostgresRateChange(t *testing.T) {
	testUsageBillingKeepsAdmittedSaleThroughPostgresRateChange(t, service.PlatformComposite, "channel")
}

type saleSnapshotBillingRepo struct {
	*usageBillingRepository
	commands []service.UsageBillingCommand
}

// The live gateway settles in one transaction. Observe its commands rather
// than the separate recovery journal, which this repository no longer stages.
func (r *saleSnapshotBillingRepo) ApplyUsage(ctx context.Context, command *service.UsageBillingCommand, usage *service.UsageLog) (*service.UsageBillingRecovery, error) {
	r.commands = append(r.commands, *command)
	return r.usageBillingRepository.ApplyUsage(ctx, command, usage)
}

func testUsageBillingKeepsAdmittedSaleThroughPostgresRateChange(t *testing.T, platform, source string) {
	t.Helper()
	ctx := t.Context()
	db, client := newBillingAuditDatabase(t)
	user := mustCreateUser(t, client, &service.User{Email: uuid.NewString() + "@example.com", PasswordHash: "hash", Balance: 10})
	var groupID int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform,rate_multiplier,profit_control_enabled) VALUES('sale-snapshot',$1,0.8,true) RETURNING id`, platform).Scan(&groupID))
	memberID := groupID
	if platform == service.PlatformComposite {
		require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform,rate_multiplier,profit_control_enabled) VALUES('scheduled-member','openai',99,true) RETURNING id`).Scan(&memberID))
		if source == "group" {
			_, err := db.ExecContext(ctx, `UPDATE groups SET model_pricing='[{"models":["gpt-5.1"],"platform":"anthropic","input_price":0.0001,"output_price":0.0002},{"models":["gpt-5.1"],"platform":"openai","input_price":0.000001,"output_price":0.000002}]'::jsonb WHERE id=$1`, groupID)
			require.NoError(t, err)
		}
	}
	group, err := NewGroupRepository(client, db).GetByIDLite(ctx, groupID)
	require.NoError(t, err)
	key := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, GroupID: &groupID, Key: "fixture-" + uuid.NewString(), Name: "frozen-sale", Quota: 10})
	key.Group = group
	account := mustCreateAccount(t, client, &service.Account{Name: "sale-source", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey})
	rate, changed := .4, .7
	rates := NewUserGroupRateRepository(db)
	require.NoError(t, rates.SyncUserGroupRates(ctx, user.ID, map[int64]*float64{groupID: &rate}))
	cfg := &config.Config{}
	cfg.Default.RateMultiplier = 1
	cfg.Runtime.Role = config.RuntimeRoleGateway
	cfg.Gateway.UserGroupRateCacheTTLSeconds = 1
	keys := service.NewAPIKeyService(NewAPIKeyRepository(client, db), NewUserRepository(client, db), NewGroupRepository(client, db), nil, nil, nil, cfg)
	billing := service.NewBillingService(cfg, nil)
	channels := service.NewChannelService(NewChannelRepository(db), NewGroupRepository(client, db), nil, nil, nil)
	if source == "channel" {
		wrongInput, wrongOutput, ownInput, ownOutput := .0001, .0002, .000001, .000002
		channel := &service.Channel{Name: "provider-specific parent", Status: service.StatusActive, GroupIDs: []int64{groupID}, ModelPricing: []service.ChannelModelPricing{
			{Platform: service.PlatformAnthropic, Models: []string{"gpt-5.1"}, BillingMode: service.BillingModeToken, InputPrice: &wrongInput, OutputPrice: &wrongOutput},
			{Platform: service.PlatformOpenAI, Models: []string{"gpt-5.1"}, BillingMode: service.BillingModeToken, InputPrice: &ownInput, OutputPrice: &ownOutput},
		}}
		require.NoError(t, NewChannelRepository(db).Create(ctx, channel))
	}
	resolver := service.NewModelPricingResolver(channels, billing)
	snapshot := service.NewSchedulerSnapshotService(nil, nil, nil, NewGroupRepository(client, db), nil)
	money := &saleSnapshotBillingRepo{usageBillingRepository: assertions.Type[*usageBillingRepository](t, NewUsageBillingRepository(nil, db))}
	svc := service.NewOpenAIGatewayService(nil, nil, NewUsageLogRepository(client, db), money, NewUserRepository(client, db), nil, rates, nil, cfg, snapshot, nil, billing, nil, nil, nil, &service.DeferredService{}, nil, nil, resolver, channels, nil, nil, nil)
	t.Cleanup(svc.StopOpenAICodexTicketHarvester)
	parent := context.WithValue(ctx, ctxkey.Group, group)
	parent = context.WithValue(parent, ctxkey.UserID, user.ID)
	admitted, at := svc.WithOpenAIRequestPricingContext(parent, &memberID)
	require.Equal(t, rate, svc.ResolveUserGroupRateMultiplier(admitted, user.ID, groupID, group.RateMultiplier))
	require.NoError(t, rates.SyncUserGroupRates(ctx, user.ID, map[int64]*float64{groupID: &changed}))
	// Exercise an actual expired cache, rather than inventing a second price reader.
	time.Sleep(1100 * time.Millisecond)
	next, nextAt := svc.WithOpenAIRequestPricingContext(parent, &memberID)
	require.Equal(t, changed, svc.ResolveUserGroupRateMultiplier(next, user.ID, groupID, group.RateMultiplier))
	expectedTotal := 0.0
	for i, snapshot := range []struct {
		ctx  context.Context
		at   time.Time
		rate float64
	}{{admitted, at, rate}, {next, nextAt, changed}} {
		id := uuid.NewString()
		input := &service.OpenAIRecordUsageInput{Result: &service.OpenAIForwardResult{RequestID: id, Model: "gpt-5.1", Usage: service.OpenAIUsage{InputTokens: 1000, OutputTokens: 200}, Duration: time.Second}, APIKey: key, User: user, Account: account, PricingAt: snapshot.at, APIKeyService: keys}
		// Physical WS sends receive only their admitted turn's pricing overlay;
		// their detached workers must preserve the same primitive sale through
		// this handoff, even after the original cache/SQL rate has changed.
		send := service.WithOpenAIAdmittedTurnPricing(ctx, snapshot.ctx)
		require.Equal(t, snapshot.at, service.OpenAIPricingAtFromContext(send))
		worker := service.WithUsageUserGroupRate(context.Background(), send)
		for j := 0; j < 2; j++ {
			require.NoError(t, svc.RecordUsage(worker, input))
			require.NotEmpty(t, money.commands)
			require.Equal(t, service.PlatformOpenAI, money.commands[len(money.commands)-1].PlatformQuotaPlatform, "the parent is the sale, not a concrete quota platform")
			if j == 1 {
				require.Len(t, money.commands, 2*(i+1))
				first, repeated := money.commands[2*i], money.commands[2*i+1]
				first.PlatformUsageAt, repeated.PlatformUsageAt = time.Time{}, time.Time{}
				require.Equal(t, first, repeated, "repeat delivery must retain the exact billing command, excluding observation time")
			}
		}
		var amount, multiplier float64
		var count int
		var billedGroup int64
		require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*),min(actual_cost),min(rate_multiplier),min(group_id) FROM usage_logs WHERE request_id=$1 AND api_key_id=$2`, id, key.ID).Scan(&count, &amount, &multiplier, &billedGroup))
		require.Equal(t, 1, count, "retry must settle the original request only once")
		require.Equal(t, groupID, billedGroup, "the sale belongs to the parent, never the scheduled member")
		require.Equal(t, snapshot.rate, multiplier)
		expected, err := billing.CalculateCostUnified(service.CostInput{Ctx: service.WithResolvedTargetPlatform(worker, service.PlatformOpenAI), Model: "gpt-5.1", GroupID: &groupID, Group: group,
			Tokens: service.UsageTokens{InputTokens: 1000, OutputTokens: 200}, RateMultiplier: snapshot.rate, PricingAt: snapshot.at, Resolver: resolver})
		require.NoError(t, err)
		if platform == service.PlatformComposite {
			require.InDelta(t, .0014*snapshot.rate, expected.ActualCost, 1e-12, "use the persisted parent price card, not member/catalog fallback")
		}
		require.InDelta(t, service.QuantizeUsageBillingAmount(expected.ActualCost), amount, 1e-8)
		expectedTotal += amount
		require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM usage_billing_dedup WHERE request_id=$1 AND api_key_id=$2`, id, key.ID).Scan(&count))
		require.Equal(t, 1, count)
		t.Logf("request %d: admitted=%g, billed=%g, amount=%.8f, canonical rows=1", i+1, snapshot.rate, multiplier, amount)
	}
	var balance, quota float64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT balance FROM users WHERE id=$1`, user.ID).Scan(&balance))
	require.NoError(t, db.QueryRowContext(ctx, `SELECT quota_used FROM api_keys WHERE id=$1`, key.ID).Scan(&quota))
	require.InDelta(t, 10-expectedTotal, balance, 1e-8)
	require.InDelta(t, expectedTotal, quota, 1e-8)
}

type afterDirectUsageCommitRepo struct {
	*usageBillingRepository
	afterCommit func(*service.UsageBillingCommand) error
}

func (r *afterDirectUsageCommitRepo) ApplyUsage(ctx context.Context, cmd *service.UsageBillingCommand, usage *service.UsageLog) (*service.UsageBillingRecovery, error) {
	out, err := r.usageBillingRepository.ApplyUsage(ctx, cmd, usage)
	if err == nil && out != nil && out.Result.Applied {
		if err := r.afterCommit(cmd); err != nil {
			return nil, err
		}
	}
	return out, err
}

// Fault only the balance DEL; GET and subsequent commands remain healthy.
type directBalanceDELHook struct {
	userID       int64
	calls        int
	failFirst    error
	executeFirst bool
	beforeDEL    func()
}

func (*directBalanceDELHook) DialHook(next redis.DialHook) redis.DialHook { return next }
func (*directBalanceDELHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
func (h *directBalanceDELHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if cmd.Name() != "del" || len(cmd.Args()) != 3 || !strings.HasSuffix(fmt.Sprint(cmd.Args()[1]), billingBalanceKey(h.userID)) || !strings.HasSuffix(fmt.Sprint(cmd.Args()[2]), balanceRefillKey(h.userID)) {
			return next(ctx, cmd)
		}
		h.calls++
		if h.beforeDEL != nil {
			h.beforeDEL()
		}
		if h.calls != 1 || h.failFirst == nil {
			return next(ctx, cmd)
		}
		if h.executeFirst {
			if err := next(ctx, cmd); err != nil {
				return err
			}
		}
		return h.failFirst
	}
}

func TestUsageBillingDirectDoesNotDebitRefilledBalance(t *testing.T) {
	for _, tc := range []struct {
		name                                     string
		enabled, failDEL, executeDEL, lostCommit bool
	}{
		{name: "reservation_disabled"},
		{name: "reservation_enabled", enabled: true},
		{name: "delete_failed", failDEL: true},
		{name: "delete_reply_lost", failDEL: true, executeDEL: true},
		{name: "commit_reply_lost", lostCommit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			db, client := newBillingAuditDatabase(t)
			user := mustCreateUser(t, client, &service.User{Email: uuid.NewString() + "@test.invalid", PasswordHash: "fixture", Balance: 1})
			group := &service.Group{Name: "direct-refill", Platform: service.PlatformOpenAI, Status: service.StatusActive, SubscriptionType: service.SubscriptionTypeStandard, RateMultiplier: 1}
			price := .25
			group.ModelPricing = []service.ChannelModelPricing{{Platform: service.PlatformOpenAI, Models: []string{"gpt-5.1"}, BillingMode: service.BillingModeToken, InputPrice: &price}}
			groups := NewGroupRepository(client, db)
			require.NoError(t, groups.Create(ctx, group))
			key := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, GroupID: &group.ID, Key: uuid.NewString(), Name: "direct-refill"})
			key.Group = group
			account := mustCreateAccount(t, client, &service.Account{Name: "direct-refill", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey})
			cfg := &config.Config{}
			cfg.Default.RateMultiplier, cfg.Runtime.Role = 1, config.RuntimeRoleGateway
			cfg.Billing.InflightReservation.Enabled = tc.enabled
			cfg.Billing.InflightReservation.TTLSeconds = 60
			users := NewUserRepository(client, db)
			rdb := testRedis(t)
			cache := &billingCache{rdb: rdb}
			lost := errors.New("simulated lost settlement response")
			del := &directBalanceDELHook{userID: user.ID, executeFirst: tc.executeDEL}
			if tc.failDEL {
				del.failFirst = lost
			}
			rdb.AddHook(del)
			settling := service.NewBillingCacheService(cache, users, nil, nil, nil, nil, cfg, nil)
			t.Cleanup(settling.Stop)
			refilling := service.NewBillingCacheService(cache, users, nil, nil, nil, nil, cfg, nil)
			t.Cleanup(refilling.Stop)
			commits := 0
			repo := &afterDirectUsageCommitRepo{usageBillingRepository: assertions.Type[*usageBillingRepository](t, NewUsageBillingRepository(nil, db)), afterCommit: func(cmd *service.UsageBillingCommand) error {
				commits++
				require.Equal(t, .25, cmd.BalanceCost)
				// Simulate a second gateway loading after the SQL commit but before
				// the first gateway has finished its Redis side effects.
				balance, err := refilling.GetUserBalance(ctx, user.ID)
				require.NoError(t, err)
				require.Equal(t, .75, balance)
				refilling.Stop()
				balance, err = cache.GetUserBalance(ctx, user.ID)
				require.NoError(t, err)
				require.Equal(t, .75, balance)
				if tc.failDEL || tc.lostCommit {
					require.NoError(t, cache.SetUserBalance(ctx, user.ID, 1))
				}
				if tc.lostCommit {
					return lost
				}
				return nil
			}}
			billing := service.NewBillingService(cfg, nil)
			channels := service.NewChannelService(NewChannelRepository(db), groups, nil, nil, nil)
			lanes := service.NewUsageBillingLaneCombiner(repo)
			t.Cleanup(lanes.Stop)
			billingRepo := service.ProvideUsageBillingRepository(lanes)
			svc := service.NewOpenAIGatewayService(nil, nil, NewUsageLogRepository(client, db), billingRepo, users, nil, nil, nil, cfg, nil, nil, billing, nil, settling, nil, &service.DeferredService{}, nil, nil, service.NewModelPricingResolver(channels, billing), channels, nil, nil, nil)
			t.Cleanup(svc.StopOpenAICodexTicketHarvester)
			input := &service.OpenAIRecordUsageInput{Result: &service.OpenAIForwardResult{RequestID: uuid.NewString(), Model: "gpt-5.1", Usage: service.OpenAIUsage{InputTokens: 1}}, User: user, APIKey: key, Account: account}
			if tc.enabled {
				require.NoError(t, cache.SetUserBalance(ctx, user.ID, 1))
				first, err := settling.ReserveInflight(ctx, user, group, nil, .25)
				require.NoError(t, err)
				t.Cleanup(first.HandlerDone)
				other, err := settling.ReserveInflight(ctx, user, group, nil, .25)
				require.NoError(t, err)
				t.Cleanup(other.HandlerDone)
				taskDone := first.Acquire()
				t.Cleanup(taskDone)
				first.HandlerDone()
				require.EqualValues(t, 2, inflightCount(t, cache, user.ID))
				require.NoError(t, cache.InvalidateUserBalance(ctx, user.ID))
				del.calls = 0
				del.beforeDEL = func() { require.EqualValues(t, 2, inflightCount(t, cache, user.ID)) }
				require.NoError(t, svc.RecordUsage(ctx, input))
				taskDone()
				require.EqualValues(t, 1, inflightCount(t, cache, user.ID))
				del.beforeDEL = nil
			} else if tc.lostCommit {
				require.ErrorIs(t, svc.RecordUsage(ctx, input), lost)
				require.Zero(t, del.calls)
			} else {
				require.NoError(t, svc.RecordUsage(ctx, input), "confirmed SQL charge is not a failed bill")
			}
			if !tc.failDEL && !tc.lostCommit {
				var receipts int
				require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM billing_direct_balance_cache WHERE user_id=$1`, user.ID).Scan(&receipts))
				require.Zero(t, receipts, "successful synchronous DEL must acknowledge the direct cache receipt without worker help")
			}
			if (tc.failDEL && !tc.executeDEL) || tc.lostCommit {
				stale, err := cache.GetUserBalance(ctx, user.ID)
				require.NoError(t, err)
				require.Equal(t, 1.0, stale, "failed or absent DEL leaves stale cache until replay")
			} else {
				_, err := cache.GetUserBalance(ctx, user.ID)
				require.ErrorIs(t, err, redis.Nil)
			}
			require.NoError(t, svc.RecordUsage(ctx, input))
			require.Equal(t, 1, commits)
			wantInvalidations := 2
			if tc.lostCommit {
				wantInvalidations = 1
			}
			require.Equal(t, wantInvalidations, del.calls)
			if !tc.enabled && !tc.failDEL && !tc.lostCommit {
				t.Run("fingerprint_conflict_keeps_balance_cache", func(t *testing.T) {
					require.NoError(t, cache.SetUserBalance(ctx, user.ID, .75))
					changed := *input
					changedResult := *input.Result
					changedResult.Usage.InputTokens++
					changed.Result = &changedResult
					require.ErrorIs(t, svc.RecordUsage(ctx, &changed), service.ErrUsageBillingRequestConflict)
					require.Equal(t, wantInvalidations, del.calls)
					balance, err := cache.GetUserBalance(ctx, user.ID)
					require.NoError(t, err)
					require.Equal(t, .75, balance)
				})
			}
			var stored float64
			var usages int
			require.NoError(t, db.QueryRowContext(ctx, `SELECT balance FROM users WHERE id=$1`, user.ID).Scan(&stored))
			require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM usage_logs WHERE api_key_id=$1`, key.ID).Scan(&usages))
			require.Equal(t, .75, stored)
			require.Equal(t, 1, usages)
			settling.Stop()
			reading := service.NewBillingCacheService(cache, users, nil, nil, nil, nil, cfg, nil)
			t.Cleanup(reading.Stop)
			balance, err := reading.GetUserBalance(ctx, user.ID)
			require.NoError(t, err)
			require.Equal(t, .75, balance, "already-refilled committed balance must not be debited again")
		})
	}
}

func TestUsageBillingDirectRecoversWithoutReplay(t *testing.T) {
	db, client := newBillingAuditDatabase(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	user := mustCreateUser(t, client, &service.User{Email: uuid.NewString() + "@test.invalid", PasswordHash: "fixture", Balance: 1})
	const price = .25
	inputPrice := price
	group := &service.Group{Name: "direct-recovery", Platform: service.PlatformOpenAI, Status: service.StatusActive, SubscriptionType: service.SubscriptionTypeStandard, RateMultiplier: 1,
		ModelPricing: []service.ChannelModelPricing{{Platform: service.PlatformOpenAI, Models: []string{"gpt-5.1"}, BillingMode: service.BillingModeToken, InputPrice: &inputPrice}}}
	groups := NewGroupRepository(client, db)
	require.NoError(t, groups.Create(ctx, group))
	key := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, GroupID: &group.ID, Key: uuid.NewString(), Name: "direct-recovery", Quota: 1})
	key.Group = group
	account := mustCreateAccount(t, client, &service.Account{Name: "direct-recovery", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey})
	requestID := uuid.NewString()
	cfg := &config.Config{RunMode: config.RunModeStandard}
	cfg.Default.RateMultiplier, cfg.Runtime.Role = 1, config.RuntimeRoleGateway
	users := NewUserRepository(client, db)
	keyRepo := NewAPIKeyRepository(client, db)
	keys := service.NewAPIKeyService(keyRepo, users, groups, nil, nil, nil, cfg)
	clients, prefix := SharedConcurrencyRedisClients(t, 2)
	originalRedis, recoveryRedis := clients[0], clients[1]
	originalCache, recoveryCache := &billingCache{rdb: originalRedis}, &billingCache{rdb: recoveryRedis}
	balanceKey, refillKey := billingBalanceKey(user.ID), balanceRefillKey(user.ID)
	walletBalance := func() (balance float64) {
		t.Helper()
		require.NoError(t, db.QueryRowContext(ctx, `SELECT balance FROM users WHERE id=$1`, user.ID).Scan(&balance))
		return balance
	}
	require.Equal(t, 1.0, walletBalance())
	require.NoError(t, originalCache.SetUserBalance(ctx, user.ID, 1))
	permit, err := originalCache.StartBalanceRefill(ctx, user.ID)
	require.NoError(t, err)
	require.NotEmpty(t, permit)
	// Neither key may disappear by expiry while the worker is being tested.
	// PERSIST is not namespaced by prefixHook, so use the physical keys here.
	for _, k := range []string{balanceKey, refillKey} {
		persisted, err := originalRedis.Persist(ctx, prefix+k).Result()
		require.NoError(t, err)
		require.True(t, persisted)
	}

	func() {
		original := service.NewBillingCacheService(originalCache, users, nil, keyRepo, nil, nil, cfg, nil)
		defer original.Stop()
		billing := service.NewBillingService(cfg, nil)
		channels := service.NewChannelService(NewChannelRepository(db), groups, nil, nil, nil)
		lanes := service.NewUsageBillingLaneCombiner(NewUsageBillingRepository(client, db))
		defer lanes.Stop()
		gateway := service.NewOpenAIGatewayService(nil, nil, NewUsageLogRepository(client, db), service.ProvideUsageBillingRepository(lanes), users, nil, nil, nil, cfg, nil, nil, billing, nil, original, nil, &service.DeferredService{}, nil, nil, service.NewModelPricingResolver(channels, billing), channels, nil, nil, nil)
		defer gateway.CloseOpenAIWSPool()
		defer gateway.StopOpenAICodexTicketHarvester()
		del := &directBalanceDELHook{userID: user.ID, failFirst: errors.New("balance DEL blocked before Redis"), beforeDEL: func() {
			require.Equal(t, .75, walletBalance(), "SQL debit must already be visible at the first DEL")
		}}
		originalRedis.AddHook(del) // executeFirst is false: do not forward the first DEL.
		require.NoError(t, gateway.RecordUsage(ctx, &service.OpenAIRecordUsageInput{
			Result: &service.OpenAIForwardResult{RequestID: requestID, Model: "gpt-5.1", Usage: service.OpenAIUsage{InputTokens: 1}},
			User:   user, APIKey: key, Account: account, APIKeyService: keys,
		}), "a committed debit must not be reported as failed")
		require.Equal(t, 1, del.calls)
	}() // Stop the original gateway and drain its cache writers before starting recovery.

	// Inspect the same Redis keys from the other connection without a cache-aside
	// read (which could obtain a new permit or overwrite the evidence).
	stale, err := recoveryCache.GetUserBalance(ctx, user.ID)
	require.NoError(t, err)
	require.Equal(t, 1.0, stale)
	storedPermit, err := recoveryRedis.Get(ctx, refillKey).Result()
	require.NoError(t, err)
	require.Equal(t, permit, storedPermit)

	reader := service.NewBillingCacheService(recoveryCache, users, nil, keyRepo, nil, nil, cfg, nil)
	t.Cleanup(reader.Stop)
	lanes := service.NewUsageBillingLaneCombiner(NewUsageBillingRepository(client, db))
	t.Cleanup(lanes.Stop)
	worker := service.ProvideUsageRecordWorkerPool(cfg, service.ProvideUsageBillingRepository(lanes), reader, nil, nil)
	t.Cleanup(worker.Stop)
	// Neither RecordUsage nor a recovery helper is called again. Only this
	// worker can remove the two non-expiring keys in the private namespace.
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		remaining, err := recoveryRedis.Exists(ctx, balanceKey, refillKey).Result()
		require.NoError(c, err)
		require.Zero(c, remaining, "worker must clear both the stale balance and its refill permit")
	}, 12*time.Second, 50*time.Millisecond)
	// Check the durable cache-only receipt only after proving recovery in Redis.
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		var receipts int
		err := db.QueryRowContext(ctx, `SELECT count(*) FROM billing_direct_balance_cache WHERE user_id=$1`, user.ID).Scan(&receipts)
		require.NoError(c, err)
		require.Zero(c, receipts, "worker must acknowledge the cache-only receipt")
	}, 5*time.Second, 50*time.Millisecond)
	// A reader holding the old permit cannot put the stale balance back.
	require.NoError(t, recoveryCache.RefillUserBalance(ctx, user.ID, permit, 1))
	_, err = recoveryCache.GetUserBalance(ctx, user.ID)
	require.ErrorIs(t, err, redis.Nil)
	balance, err := reader.GetUserBalance(ctx, user.ID)
	require.NoError(t, err)
	require.Equal(t, .75, balance, "after the Redis miss, read the committed SQL balance")
	worker.Stop()
	reader.Stop()
	cached, err := recoveryCache.GetUserBalance(ctx, user.ID)
	require.NoError(t, err)
	require.Equal(t, .75, cached)

	var usageID int64
	var actualCost, quotaUsed float64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT id,actual_cost FROM usage_logs WHERE request_id=$1 AND api_key_id=$2 AND user_id=$3`, requestID, key.ID, user.ID).Scan(&usageID, &actualCost))
	require.Equal(t, price, actualCost)
	require.NoError(t, db.QueryRowContext(ctx, `SELECT quota_used FROM api_keys WHERE id=$1`, key.ID).Scan(&quotaUsed))
	require.Equal(t, price, quotaUsed, "API key quota was charged once")
	require.Equal(t, .75, walletBalance(), "recovery must not settle a second debit")
	var usages, claims, quotes, staged, queued, pending int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM usage_logs WHERE user_id=$1),
		(SELECT count(*) FROM usage_billing_dedup WHERE api_key_id=$2),
		(SELECT count(*) FROM usage_billing_quotes WHERE api_key_id=$2),
		(SELECT count(*) FROM usage_billing_events WHERE api_key_id=$2),
		(SELECT count(*) FROM billing_balance_settlements WHERE user_id=$1),
		(SELECT count(*) FROM billing_balance_pending WHERE user_id=$1)`, user.ID, key.ID).Scan(&usages, &claims, &quotes, &staged, &queued, &pending))
	require.Equal(t, []int{1, 1, 1, 0, 0, 0}, []int{usages, claims, quotes, staged, queued, pending}, "usage, dedup, quotes, staged, queued, pending")
	ledger := &usageLogRepository{sql: db}
	debits, err := ledger.ReadUsageSettledDebits(ctx, user.ID, []int64{usageID})
	require.NoError(t, err)
	require.Equal(t, []service.UsageSettledDebit{{UsageID: usageID, UserID: user.ID, APIKeyID: key.ID, RequestID: requestID, Amount: "0.25000000", Currency: "USD"}}, debits)
}
