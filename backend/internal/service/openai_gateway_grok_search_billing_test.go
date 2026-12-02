//go:build unit

package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type hostedSearchHTTPUpstream struct {
	HTTPUpstream
	target *url.URL
	client *http.Client
}

func (u hostedSearchHTTPUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	if err := CheckHTTPUpstreamSendGuard(req.Context()); err != nil {
		return nil, err
	}
	local := req.Clone(req.Context())
	target := *u.target
	local.URL, local.Host = &target, ""
	return u.client.Do(local)
}

func TestHostedSearchForwardingAndUsageOnlyChargeActualServerCalls(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, variant := range []string{"json", "sse", "buffered", "chat", "messages", "chat_sparse", "messages_sparse", "json_anonymous", "sse_anonymous", "buffered_anonymous", "chat_anonymous", "messages_anonymous", "chat_sparse_anonymous", "messages_sparse_anonymous", "chat_stream", "messages_stream", "chat_stream_anonymous", "messages_stream_anonymous", "sse_indexed", "buffered_indexed", "chat_indexed", "messages_indexed", "chat_sparse_indexed", "messages_sparse_indexed", "chat_stream_indexed", "messages_stream_indexed"} {
		indexed := strings.HasSuffix(variant, "_indexed")
		entryPoint := strings.TrimSuffix(strings.TrimSuffix(variant, "_anonymous"), "_indexed")
		clientStream := strings.HasSuffix(entryPoint, "_stream")
		mode := strings.TrimSuffix(strings.TrimSuffix(entryPoint, "_sparse"), "_stream")
		anonymous := strings.HasSuffix(variant, "_anonymous")
		for _, hosted := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/hosted=%t", variant, hosted), func(t *testing.T) {
				output := `{"type":"function_call","id":"item_client_web","name":"web_search","call_id":"client-web","status":"completed","arguments":"{}"},{"type":"custom_tool_call","name":"x_search","call_id":"client-x","input":"query"},{"type":"tool_search_call","execution":"client","id":"discovery","status":"completed","arguments":{}}`
				if hosted {
					output += `,{"type":"web_search_call","id":"hosted-web","status":"completed"}`
					if indexed {
						output += `,{"type":"x_search_call","id":"hosted-x","status":"completed"}`
					} else {
						output += `,{"type":"web_search_call","id":"hosted-web","status":"completed"}`
					}
					if anonymous {
						output += `,{"type":"web_search_call"},{"type":"web_search_call"},{"type":"x_search_call"}`
					}
				}
				message := `{"type":"message","id":"msg_fixture","status":"completed","role":"assistant","content":[{"type":"output_text","text":"ok"}]}`
				output += `,{"type":"web_search_call","id":"client-execution","execution":"client","status":"completed"},` + message
				if strings.HasSuffix(entryPoint, "_sparse") {
					output = message
				}
				response := `{"id":"resp_hosted_count","object":"response","model":"grok-4.6","status":"completed","output":[` + output + `],"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}`
				var calls atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					if r.Method != http.MethodPost {
						http.Error(w, "wrong fixture method", http.StatusBadRequest)
						return
					}
					if mode == "json" {
						w.Header().Set("Content-Type", "application/json")
						_, _ = io.WriteString(w, response)
						return
					}
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, "data: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"web_search_call\",\"execution\":\"client\",\"id\":\"client-execution\",\"status\":\"completed\"}}\n\n")
					if hosted {
						if indexed {
							// The web completion learns an ID later; the x ID arrives
							// only in the terminal. Both positional events repeat.
							for i, kind := range []string{"web_search_call", "x_search_call"} {
								for range 2 {
									_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.output_item.done\",\"output_index\":%d,\"item\":{\"type\":\"%s\",\"status\":\"completed\"}}\n\n", i+3, kind)
								}
							}
							_, _ = io.WriteString(w, "data: {\"type\":\"response.output_item.done\",\"output_index\":3,\"item\":{\"type\":\"web_search_call\",\"id\":\"hosted-web\",\"call_id\":\"hosted-call\",\"status\":\"completed\"}}\n\n")
							_, _ = io.WriteString(w, "data: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"web_search_call\",\"call_id\":\"hosted-call\",\"status\":\"completed\"}}\n\n")
						} else {
							_, _ = io.WriteString(w, "data: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"web_search_call\",\"id\":\"hosted-web\",\"status\":\"completed\"}}\n\n")
						}
						if anonymous {
							for _, kind := range []string{"web_search_call", "web_search_call", "x_search_call"} {
								_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"%s\"}}\n\n", kind)
							}
						}
					}
					_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":%s}\n\n", response)
				}))
				t.Cleanup(server.Close)
				target, err := url.Parse(server.URL)
				require.NoError(t, err)
				logs := &openAIRecordUsageLogRepoStub{inserted: true}
				users := &openAIRecordUsageUserRepoStub{}
				svc := newOpenAIRecordUsageServiceForTest(logs, users, &openAIRecordUsageSubRepoStub{}, nil)
				t.Cleanup(svc.CloseOpenAIWSPool)
				account := grokChatBridgeTestAccount(9916)
				repo := &mockAccountRepoForPlatform{accountsByID: map[int64]*Account{account.ID: account}}
				svc.accountRepo, svc.grokTokenProvider = repo, NewGrokTokenProvider(repo, nil)
				svc.httpUpstream = hostedSearchHTTPUpstream{target: target, client: server.Client()}
				body := fmt.Sprintf(`{"model":"grok","input":"hi","stream":%t}`, mode == "sse")
				path := "/v1/responses"
				if mode == "chat" || mode == "messages" {
					path = "/v1/" + map[string]string{"chat": "chat/completions", "messages": "messages"}[mode]
					body = fmt.Sprintf(`{"model":"grok","messages":[{"role":"user","content":"hi"}],"max_tokens":256,"prompt_cache_key":"search-fixture","stream":%t}`, clientStream)
				}
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
				c.Set("api_key", &APIKey{ID: 18, AllowLongContext: true})
				var result *OpenAIForwardResult
				switch mode {
				case "chat":
					result, err = svc.forwardGrokChatCompletionsViaResponses(t.Context(), c, account, []byte(body), "search-fixture", "")
				case "messages":
					result, err = svc.ForwardAsAnthropic(t.Context(), c, account, []byte(body), "search-fixture", "")
				default:
					result, err = svc.forwardGrokResponses(t.Context(), c, account, []byte(body), "grok", mode == "sse", time.Now())
				}
				var failed *UpstreamFailoverError
				if errors.As(err, &failed) {
					t.Logf("local fixture forwarding failure: %s", failed.ResponseBody)
				}
				require.NoError(t, err)
				require.NotNil(t, result)
				wantCalls := 0
				if hosted {
					wantCalls = 1
					if anonymous {
						wantCalls = 4
					} else if indexed {
						wantCalls = 2
					}
				}
				require.Equal(t, wantCalls, result.SearchCount)
				require.EqualValues(t, 1, calls.Load(), "counting must not probe or retry the provider")
				price, inputPrice, outputPrice := 10.0, .000001, .000002
				group := &Group{ID: 17, Platform: PlatformGrok, RateMultiplier: .2, SearchPricePer1k: &price,
					ModelPricing: []ChannelModelPricing{{Platform: PlatformGrok, Models: []string{"grok", "grok-4.6"}, BillingMode: BillingModeToken, InputPrice: &inputPrice, OutputPrice: &outputPrice}}}
				key := &APIKey{ID: 18, GroupID: &group.ID, Group: group}
				svc.resolver = NewModelPricingResolver(nil, svc.billingService)
				require.NoError(t, svc.RecordUsage(t.Context(), &OpenAIRecordUsageInput{Result: result, APIKey: key, User: &User{ID: 19}, Account: account, OriginalModel: "grok"}))
				want := (float64(result.Usage.InputTokens)*inputPrice + float64(result.Usage.OutputTokens)*outputPrice + float64(wantCalls)*price/1000) * .2
				require.InDelta(t, want, users.lastAmount, 1e-12)
				require.InDelta(t, want, logs.lastLog.ActualCost, 1e-12)
				require.Equal(t, 1, logs.calls)
			})
		}
	}
}

func TestForwardGrokResponses_PropagatesSearchCountFromJSON(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := []byte(`{"model":"grok","input":"search something","tools":[{"type":"web_search"}],"stream":false}`)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))

	account := healthyGrokOAuthGatewayTestAccount(9901, "access-token")
	repo := &mockAccountRepoForPlatform{accountsByID: map[int64]*Account{account.ID: account}}
	upstreamBody := `{
		"id":"resp_search_bill",
		"object":"response",
		"model":"grok-4.5",
		"status":"completed",
		"output":[
			{"type":"web_search_call","id":"ws1","call_id":"c1","status":"completed"},
			{"type":"x_search_call","id":"xs1","call_id":"c2"},
			{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}
		],
		"usage":{"input_tokens":10,"output_tokens":5}
	}`
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader([]byte(upstreamBody))),
	}}
	svc := &OpenAIGatewayService{
		httpUpstream:      upstream,
		grokTokenProvider: NewGrokTokenProvider(repo, nil),
		accountRepo:       repo,
	}

	result, err := svc.forwardGrokResponses(context.Background(), c, account, body, "grok", false, time.Now())
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 2, result.SearchCount, "Grok Responses must surface search tool calls for surcharge billing")
	require.Equal(t, 10, result.Usage.InputTokens)
	require.Equal(t, 5, result.Usage.OutputTokens)
}

func TestForwardGrokResponses_PropagatesSearchCountFromSSE(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := []byte(`{"model":"grok","input":"search","tools":[{"type":"web_search"}],"stream":true}`)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))

	account := healthyGrokOAuthGatewayTestAccount(9902, "access-token")
	repo := &mockAccountRepoForPlatform{accountsByID: map[int64]*Account{account.ID: account}}
	// item.done + response.completed for same call_id must count once after wire-up.
	sse := "data: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"web_search_call\",\"id\":\"ws1\",\"call_id\":\"c1\"}}\n\n" +
		"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_s\",\"status\":\"completed\",\"output\":[{\"type\":\"web_search_call\",\"id\":\"ws1\",\"call_id\":\"c1\"}],\"usage\":{\"input_tokens\":3,\"output_tokens\":1}}}\n\n"
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(bytes.NewReader([]byte(sse))),
	}}
	svc := &OpenAIGatewayService{
		httpUpstream:      upstream,
		grokTokenProvider: NewGrokTokenProvider(repo, nil),
		accountRepo:       repo,
	}

	result, err := svc.forwardGrokResponses(context.Background(), c, account, body, "grok", true, time.Now())
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 1, result.SearchCount, "stream SearchCount must be wired and deduped")
}

func TestGetSchedulableAccount_AppliesGrokFreeSoftGate(t *testing.T) {
	// Sticky/non-list path must not return over-gate free OAuth accounts once cache is warm.
	// First sticky hit fail-opens and schedules async refresh; subsequent hits use the cache.
	cfg := &config.Config{}
	cfg.Gateway.Grok.FreeQuotaSoftGateEnabled = true
	cfg.Gateway.Grok.FreeQuotaTokenLimit = 500_000
	cfg.Gateway.Grok.FreeQuotaSoftGatePercent = 95
	cfg.Gateway.Grok.FreeQuotaWindowHours = 24
	cfg.Gateway.Grok.FreeQuotaStatsCacheSeconds = 60

	account := healthyGrokOAuthGatewayTestAccount(8801, "tok")
	account.Credentials["subscription_tier"] = "free"
	account.Status = StatusActive
	account.Schedulable = true

	repo := &mockAccountRepoForPlatform{
		accountsByID: map[int64]*Account{account.ID: account},
	}
	usageRepo := &grokFreeQuotaUsageRepoStub{stats: map[int64]*usagestats.AccountStats{
		account.ID: {Tokens: 480_000}, // above 95% of 500k
	}}
	// Clear shared gateway free-gate cache so this test is deterministic.
	gatewayGrokFreeQuotaGateCache.Range(func(key, _ any) bool {
		gatewayGrokFreeQuotaGateCache.Delete(key)
		return true
	})
	if root, ok := freeQuotaRefreshInFlight.Load(&gatewayGrokFreeQuotaGateCache); ok {
		if m, ok := root.(*sync.Map); ok {
			m.Delete(account.ID)
		}
	}
	svc := &GatewayService{
		cfg:          cfg,
		accountRepo:  repo,
		usageLogRepo: usageRepo,
	}

	// Miss: fail open + schedule refresh.
	got, err := svc.getSchedulableAccount(context.Background(), account.ID)
	require.NoError(t, err)
	require.NotNil(t, got, "first sticky hit fail-opens while free-gate stats refresh")

	require.Eventually(t, func() bool {
		got, err := svc.getSchedulableAccount(context.Background(), account.ID)
		return err == nil && got == nil
	}, 2*time.Second, 10*time.Millisecond, "over free soft-gate sticky hit must miss after cache warm")
}

func TestOpenAIGetSchedulableAccount_AppliesGrokFreeSoftGate(t *testing.T) {
	// Legacy OpenAI-compatible sticky (advanced scheduler off) must free-gate Grok.
	cfg := &config.Config{}
	cfg.Gateway.Grok.FreeQuotaSoftGateEnabled = true
	cfg.Gateway.Grok.FreeQuotaTokenLimit = 500_000
	cfg.Gateway.Grok.FreeQuotaSoftGatePercent = 95
	cfg.Gateway.Grok.FreeQuotaWindowHours = 24
	cfg.Gateway.Grok.FreeQuotaStatsCacheSeconds = 60

	account := healthyGrokOAuthGatewayTestAccount(8802, "tok")
	account.Credentials["subscription_tier"] = "free"
	account.Status = StatusActive
	account.Schedulable = true

	repo := &mockAccountRepoForPlatform{
		accountsByID: map[int64]*Account{account.ID: account},
	}
	usageRepo := &grokFreeQuotaUsageRepoStub{stats: map[int64]*usagestats.AccountStats{
		account.ID: {Tokens: 480_000},
	}}
	openaiGrokFreeQuotaGateCache.Range(func(key, _ any) bool {
		openaiGrokFreeQuotaGateCache.Delete(key)
		return true
	})
	if root, ok := freeQuotaRefreshInFlight.Load(&openaiGrokFreeQuotaGateCache); ok {
		if m, ok := root.(*sync.Map); ok {
			m.Delete(account.ID)
		}
	}
	svc := &OpenAIGatewayService{
		cfg:          cfg,
		accountRepo:  repo,
		usageLogRepo: usageRepo,
	}

	got, err := svc.getSchedulableAccount(context.Background(), account.ID)
	require.NoError(t, err)
	require.NotNil(t, got, "first sticky hit fail-opens while free-gate stats refresh")

	require.Eventually(t, func() bool {
		got, err := svc.getSchedulableAccount(context.Background(), account.ID)
		return err == nil && got == nil
	}, 2*time.Second, 10*time.Millisecond, "OpenAI legacy sticky must apply free soft-gate after cache warm")
}

func TestCountGrokNativeSearchCallsFromJSON_MessagesStyleBody(t *testing.T) {
	// Proves the same counter used by Anthropic-buffered Grok /v1/messages path.
	body := []byte(`{"id":"r1","output":[{"type":"web_search_call","id":"ws1"},{"type":"message","role":"assistant"}]}`)
	require.Equal(t, 1, countGrokNativeSearchCallsFromJSONBytes(body))
}
