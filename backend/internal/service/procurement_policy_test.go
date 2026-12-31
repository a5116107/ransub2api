//go:build unit

package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"
)

func TestProcurementWSSendsUseTheAdmittedTurnPrice(t *testing.T) {
	for _, mode := range []string{OpenAIWSIngressModePassthrough, OpenAIWSIngressModeCtxPool, OpenAIWSIngressModeHTTPBridge} {
		for _, direction := range []string{"lower", "higher", "disabled", "missing", "canceled"} {
			t.Run(mode+"/"+direction, func(t *testing.T) {
				var writes atomic.Int32
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					terminal := `{"type":"response.completed","response":{"id":"resp_price","status":"completed","usage":{"input_tokens":4,"output_tokens":2}}}`
					if mode == OpenAIWSIngressModeHTTPBridge {
						writes.Add(1)
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = fmt.Fprint(w, "data: "+terminal+"\n\ndata: [DONE]\n\n")
						return
					}
					conn, err := coderws.Accept(w, r, nil)
					if err != nil {
						return
					}
					defer func() { _ = conn.CloseNow() }()
					for {
						if _, _, err := conn.Read(r.Context()); err != nil {
							return
						}
						writes.Add(1)
						if err := conn.Write(r.Context(), coderws.MessageText, []byte(terminal)); err != nil {
							return
						}
					}
				}))
				defer upstream.Close()
				group := profitControlTestGroup(7, 0, 0)
				group.RateMultiplier = .9
				if direction != "lower" {
					group.RateMultiplier = .3
				}
				account := gatewayProfitTestAccount(914, PlatformOpenAI, .2, group.ID)
				account.Credentials = map[string]any{"api_key": "sk-test", "base_url": upstream.URL}
				account.Extra = map[string]any{"openai_passthrough": true, "openai_responses_supported": true, "openai_apikey_responses_websockets_v2_mode": mode}
				repo := &billingWSCandidateAccountRepo{}
				repo.account.Store(&account)
				svc := newOpenAIGatewayServiceWithSettings(t, nil)
				svc.cfg = passthroughLifecycleConfig()
				svc.cfg.Gateway.OpenAIWS.IngressInterTurnIdleTimeoutSeconds = 5
				svc.cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 5
				svc.cache, svc.toolCorrector = &stubGatewayCache{}, NewCodexToolCorrector()
				svc.httpUpstream = availabilityWSHTTPUpstream{client: upstream.Client()}
				svc.accountRepo, svc.requireLatestTurnAdmission = repo, true
				defer svc.getOpenAIWSConnPool().Close()
				ctx, _ := svc.WithOpenAIRequestPricingContext(profitControlTestCtx(group), &group.ID)
				live, cancelLive := context.WithCancel(ctx)
				defer cancelLive()
				var prices sync.Map
				prices.Store(1, ctx)
				settled := make(chan int, 3)
				var finalized [3]atomic.Int32
				hooks := &OpenAIWSIngressHooks{
					BeforeTurn: func(turn int) error {
						if turn == 1 {
							return nil
						}
						updated := *group
						updated.RateMultiplier = .3
						if direction != "lower" {
							updated.RateMultiplier = .9
						}
						if direction == "disabled" {
							updated.ProfitControlEnabled = false
						}
						fresh := context.WithValue(ctx, ctxkey.Group, &updated)
						priced, _ := svc.WithOpenAITurnPricingContext(fresh, &group.ID)
						if direction != "missing" {
							prices.Store(turn, priced)
						}
						// The account changes AFTER this turn was admitted, simulating
						// a concurrent rate update during the final lease/send boundary.
						next := account
						rate := .4
						next.RateMultiplier = &rate
						repo.account.Store(&next)
						if direction == "canceled" {
							cancelLive()
						}
						return nil
					},
					TurnPricingContext: func(turn int, live context.Context) (context.Context, error) {
						stored, ok := prices.Load(turn)
						if !ok {
							return live, denyOpenAITurn("turn_pricing_unavailable")
						}
						price := assertions.Type[context.Context](t, stored)
						return WithOpenAIAdmittedTurnPricing(live, price), nil
					},
					AfterTurn: func(turn int, _ *OpenAIForwardResult, _ error) {
						if turn > 0 && turn < len(finalized) {
							finalized[turn].Add(1)
						}
						settled <- turn
					},
				}
				body := `{"type":"response.create","model":"gpt-fixture","input":"fixture","store":true}`
				server, done := startPassthroughLifecycleServer(t, live, svc, &account, hooks)
				defer server.Close()
				client := dialPassthroughLifecycleClientWithPayload(t, server, body)
				defer func() { _ = client.CloseNow() }()
				_, err := readPassthroughLifecycleFrame(t, client, 3*time.Second)
				require.NoError(t, err)
				select {
				case <-settled:
				case <-time.After(3 * time.Second):
					t.Fatal("first turn did not settle")
				}
				if direction != "lower" {
					next := account
					rate := .4
					next.RateMultiplier = &rate
					repo.account.Store(&next)
				}
				writeCtx, cancel := context.WithTimeout(t.Context(), time.Second)
				err = client.Write(writeCtx, coderws.MessageText, []byte(body))
				cancel()
				require.NoError(t, err)
				_, err = readPassthroughLifecycleFrame(t, client, 3*time.Second)
				if direction == "lower" || direction == "missing" || direction == "canceled" {
					require.Error(t, err, "unpriced, canceled or unprofitable turns must not be sent")
					require.EqualValues(t, 1, writes.Load(), "no rejected turn may write a new upstream generation")
				} else {
					require.NoError(t, err, "the new turn must not reuse the earlier D=.3 gate")
					require.EqualValues(t, 2, writes.Load())
				}
				_ = client.CloseNow()
				select {
				case terminalErr := <-done:
					if direction == "missing" {
						require.ErrorContains(t, terminalErr, "turn_pricing_unavailable")
					}
				case <-time.After(3 * time.Second):
					t.Fatal("ingress did not close")
				}
				require.EqualValues(t, 1, finalized[1].Load(), "the completed turn must finalize exactly once")
				require.EqualValues(t, 1, finalized[2].Load(), "the second turn must finalize even when send admission fails")
			})
		}
	}
}

func TestProcurementWSTextCostsUseEachTurnAndPhysicalProtocol(t *testing.T) {
	for _, mode := range []string{OpenAIWSIngressModePassthrough, OpenAIWSIngressModeCtxPool, OpenAIWSIngressModeHTTPBridge} {
		scenarios := []string{
			"pass", "account-remap", "next-key", "mapped-key-expired", "mapped-key-cheap",
			"composite-account-remap", "composite-next-key", "composite-mapped-key-expired", "composite-mapped-key-cheap",
			"account-map", "account-wrong-protocol", "account-wrong-wire-key", "account-withdrawn", "account-requested", "account-channel", "account-requested-cheap",
			"account-channel-cheap", "account-requested-drop", "composite-account-requested", "composite-account-channel", "composite-account-requested-cheap",
			"composite-account-channel-cheap", "composite-account-requested-drop", "account-missing", "account-revoked", "composite-account-map",
			"composite-account-missing", "mapped-key", "mapped-key-channel", "mapped-channel", "mapped-channel-stale",
			"composite-mapped-key", "composite-mapped-key-channel", "composite-mapped-channel", "composite-mapped-channel-stale", "model-switch",
			"key-model-mismatch", "captured-response-billing", "configured-response", "configured-upstream", "late-ceiling", "wrong-protocol", "wrong-wire-key",
			"no-hook", "missing-model", "disable", "canceled", "stale",
			"wrong-group", "tools", "fast", "free-fast", "composite-pass",
			"composite-parent-cheap", "composite-member-cheap", "composite-next-cheap", "composite-next-expensive", "composite-free-fast",
			"composite-tools", "composite-wrong-protocol", "composite-wrong-wire-key", "composite-late-ceiling", "composite-model-switch",
			"composite-canceled", "composite-foreign-cheap", "composite-foreign-high-first", "composite-next-foreign", "functions-pass",
			"functions-history", "functions-scope-switch", "functions-late-ceiling", "functions-stale", "functions-tools",
			"functions-fast", "functions-free-fast", "functions-wrong-protocol", "functions-canceled", "composite-functions-pass",
			"composite-functions-free-fast", "composite-functions-late-ceiling",
		}
		if mode != OpenAIWSIngressModeHTTPBridge {
			scenarios = append(scenarios, "mapped-below-threshold", "mapped-size-bridge", "mapped-smart-bridge")
		} else {
			scenarios = append(scenarios, "mapped-fixed-bridge")
		}
		for _, scenario := range scenarios {
			t.Run(mode+"/"+scenario, func(t *testing.T) {
				composite := strings.HasPrefix(scenario, "composite-")
				scenario := strings.TrimPrefix(scenario, "composite-")
				functions := strings.HasPrefix(scenario, "functions-")
				scenario = strings.TrimPrefix(scenario, "functions-")
				mappedTurn := strings.HasPrefix(scenario, "mapped-")
				dynamicBridge := scenario == "mapped-size-bridge" || scenario == "mapped-smart-bridge"
				dispatchCheck := dynamicBridge || scenario == "mapped-below-threshold" || scenario == "mapped-fixed-bridge"
				accountMapping := strings.HasPrefix(scenario, "account-") && scenario != "account-remap"
				accountSale := strings.HasPrefix(scenario, "account-requested") || strings.HasPrefix(scenario, "account-channel")
				cheapSale := accountSale && strings.HasSuffix(scenario, "-cheap")
				var writes, httpWrites, successfulTurns atomic.Int32
				var bridgeErr error
				var sent, completed [2]atomic.Pointer[string]
				recordSend := func(reader io.Reader) {
					var request struct{ Model string }
					if err := json.NewDecoder(reader).Decode(&request); err != nil {
						t.Errorf("decode generation request: %v", err)
					}
					if n := writes.Add(1); int(n) <= len(sent) {
						sent[n-1].Store(&request.Model)
					}
				}
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					terminal := []byte(`{"type":"response.completed","response":{"id":"resp_cost","status":"completed","usage":{"input_tokens":4,"output_tokens":2}}}`)
					if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
						httpWrites.Add(1)
						recordSend(r.Body)
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", terminal)
						return
					}
					conn, err := coderws.Accept(w, r, nil)
					if err != nil {
						return
					}
					defer func() { _ = conn.CloseNow() }()
					for {
						_, payload, err := conn.Read(r.Context())
						if err != nil {
							return
						}
						recordSend(bytes.NewReader(payload))
						if err := conn.Write(r.Context(), coderws.MessageText, terminal); err != nil {
							return
						}
					}
				}))
				defer upstream.Close()
				channels, in := procurementTerminalTextFixture(t)
				billingGroup := in.Product
				cheap, expensive := .01e-6, 8e-6
				card := ChannelModelPricing{Models: []string{"gpt-fixture"}, Platform: PlatformOpenAI, InputPrice: &cheap}
				if composite {
					parent := *in.Product
					parent.ID, parent.Platform, parent.ProcurementPolicy = parent.ID+100, PlatformComposite, nil
					billingGroup = &parent
					in.Product.RateMultiplier = 99
					switch scenario {
					case "parent-cheap":
						parent.ModelPricing = []ChannelModelPricing{card}
					case "member-cheap":
						in.Product.ModelPricing = []ChannelModelPricing{card}
					case "foreign-cheap", "foreign-high-first":
						foreign := card.Clone()
						foreign.Platform = PlatformAnthropic
						parent.ModelPricing = []ChannelModelPricing{foreign}
						if scenario == "foreign-high-first" {
							foreign.InputPrice = testPtrFloat64(100e-6)
							parent.ModelPricing = []ChannelModelPricing{foreign, card}
						}
					}
					channels.cache.Store(populateChannelCache(nil, map[int64]string{parent.ID: PlatformComposite, in.Product.ID: PlatformOpenAI}))
				}
				groupPlatforms := map[int64]string{in.Product.ID: PlatformOpenAI, billingGroup.ID: billingGroup.Platform}
				routeModel := "gpt-fixture"
				channelMapping := ChannelMappingResult{}
				responsePriced := scenario == "configured-response"
				sourceCheck := responsePriced || scenario == "configured-upstream"
				if sourceCheck {
					// Same model, route and ceiling: only the actual channel billing source changes.
					source := BillingModelSourceUpstream
					if responsePriced {
						source = BillingModelSourceResponse
					}
					channel := Channel{ID: 22, Status: StatusActive, GroupIDs: []int64{billingGroup.ID}, BillingModelSource: source}
					channels.cache.Store(populateChannelCache([]Channel{channel}, groupPlatforms))
					channelMapping = channels.ResolveChannelMapping(WithResolvedTargetPlatform(t.Context(), PlatformOpenAI), billingGroup.ID, routeModel)
					require.Equal(t, ChannelMappingResult{ChannelID: channel.ID, MappedModel: routeModel, BillingModelSource: source}, channelMapping)
				}
				if mappedTurn {
					if scenario == "mapped-key" || scenario == "mapped-key-expired" || scenario == "mapped-key-cheap" {
						routeModel = "gpt-next"
					} else {
						if scenario == "mapped-key-channel" {
							routeModel = "key-alias"
						}
						channel := Channel{ID: 22, Status: StatusActive, GroupIDs: []int64{billingGroup.ID}, BillingModelSource: BillingModelSourceChannelMapped,
							ModelMapping: map[string]map[string]string{PlatformOpenAI: {routeModel: "gpt-next"}}}
						channels.cache.Store(populateChannelCache([]Channel{channel}, groupPlatforms))
					}
					channelMapping = channels.ResolveChannelMapping(WithResolvedTargetPlatform(t.Context(), PlatformOpenAI), billingGroup.ID, routeModel)
				}
				account := in.Account
				account.Credentials["base_url"], account.Credentials["api_key"] = upstream.URL, "sk-test"
				if scenario == "wrong-wire-key" || scenario == "account-wrong-wire-key" {
					account.Credentials["api_key"] = "not-the-wire-key"
				}
				account.Extra["openai_apikey_responses_websockets_v2_mode"] = mode
				account.Extra["openai_responses_supported"] = true
				account.Extra["openai_passthrough"] = !sourceCheck && !dispatchCheck && !accountMapping && (!mappedTurn || mode != OpenAIWSIngressModeHTTPBridge)
				if scenario == "account-remap" {
					account.Credentials["model_mapping"] = map[string]any{"gpt-fixture": "gpt-next"}
					account.Extra["openai_passthrough"] = mode == OpenAIWSIngressModePassthrough
				}
				if accountMapping {
					if accountSale {
						channel := Channel{ID: 22, Status: StatusActive, GroupIDs: []int64{billingGroup.ID}, BillingModelSource: BillingModelSourceRequested}
						if strings.HasPrefix(scenario, "account-channel") {
							channel.BillingModelSource = BillingModelSourceChannelMapped
							channel.ModelMapping = map[string]map[string]string{PlatformOpenAI: {routeModel: "channel-alias"}}
							channels.pricingService.pricingData["channel-alias"] = channels.pricingService.pricingData[routeModel]
							card.Models = []string{"channel-alias"}
						}
						if cheapSale {
							billingGroup.ModelPricing = []ChannelModelPricing{card}
						}
						channels.cache.Store(populateChannelCache([]Channel{channel}, groupPlatforms))
					}
					channelMapping = channels.ResolveChannelMapping(WithResolvedTargetPlatform(t.Context(), PlatformOpenAI), billingGroup.ID, routeModel)
					account.Credentials["model_mapping"] = map[string]any{channelMapping.MappedModel: "gpt-next"}
				}
				snapshot := decodeUpstreamBillingProbeSnapshot(account.Extra)
				entry := assertions.Type[map[string]any](t, assertions.Type[[]any](t, assertions.Type[map[string]any](t, snapshot.Data[upstreamBillingApplicabilityKey])["entries"])[0])
				protocol := "responses_ws_v2"
				if mode == OpenAIWSIngressModeHTTPBridge {
					protocol = "responses_http"
				}
				if scenario == "wrong-protocol" || scenario == "account-wrong-protocol" {
					if protocol == "responses_http" {
						protocol = "responses_ws_v2"
					} else {
						protocol = "responses_http"
					}
				}
				entry["protocol"] = protocol
				if functions {
					entry["capability"] = "client_function"
				}
				if scenario == "fast" || scenario == "free-fast" {
					entry["service_tier"] = "priority"
					billingGroup.FreeOpenAIFast = scenario == "free-fast"
				}
				nextEntry := maps.Clone(entry)
				nextEntry["model"] = "gpt-next"
				entries := []map[string]any{entry, nextEntry}
				if dispatchCheck {
					// Both protocols have a valid ceiling for the same mapped model.
					// A rejection must come from the actual route, not a missing price.
					httpEntry := maps.Clone(nextEntry)
					nextEntry["protocol"], httpEntry["protocol"] = "responses_ws_v2", "responses_http"
					entries = []map[string]any{nextEntry, httpEntry}
				} else if accountMapping {
					entries = entries[1:]
					if scenario == "account-missing" {
						entries = []map[string]any{entry}
					}
				}
				snapshot.Data[upstreamBillingApplicabilityKey] = billingApplicabilityFixture(*snapshot.ReceivedAt, entries...)
				if functions {
					assertions.Type[map[string]any](t, snapshot.Data[upstreamBillingApplicabilityKey])["schema_version"] = 4
				}
				account.Extra[UpstreamBillingProbeExtraKey] = snapshot
				channels.pricingService.pricingData["gpt-next"] = channels.pricingService.pricingData["gpt-fixture"]
				repo := &billingWSCandidateAccountRepo{}
				repo.account.Store(account)
				svc := newOpenAIGatewayServiceWithSettings(t, nil)
				svc.cfg, svc.channelService = passthroughLifecycleConfig(), channels
				svc.cfg.Gateway.OpenAIWS.IngressInterTurnIdleTimeoutSeconds = 5
				if dynamicBridge || scenario == "mapped-below-threshold" {
					ws := &svc.cfg.Gateway.OpenAIWS
					ws.HTTPBridgeEnabled, ws.HTTPBridgeThresholdBytes = true, 1<<20
					switch scenario {
					case "mapped-size-bridge":
						ws.HTTPBridgeThresholdBytes = 1
					case "mapped-smart-bridge":
						ws.SmartProtocol = config.GatewayOpenAIWSSmartProtocolConfig{Enabled: true, Mode: "http"}
					}
				}
				svc.cache, svc.toolCorrector = &stubGatewayCache{}, NewCodexToolCorrector()
				svc.httpUpstream, svc.accountRepo, svc.requireLatestTurnAdmission = availabilityWSHTTPUpstream{client: upstream.Client()}, repo, true
				if composite {
					svc.schedulerSnapshot = NewSchedulerSnapshotService(nil, nil, repo, profitControlGroupRepo{group: in.Product}, nil)
				}
				defer svc.getOpenAIWSConnPool().Close()
				parent := WithOpenAIWSTurnBillingModel(WithResolvedTargetPlatform(profitControlTestCtx(billingGroup), PlatformOpenAI), "gpt-fixture", routeModel, channelMapping)
				if sourceCheck {
					require.Equal(t, !responsePriced, parent.Value(openAIWSTurnBillingSourceCtxKey{}))
				}
				if scenario == "missing-model" {
					parent = context.WithValue(parent, ctxkey.RequestedPublicModel, "")
				}
				priced, _ := svc.WithOpenAIRequestPricingContext(parent, &in.Product.ID)
				gate := assertions.Type[*openAIProfitControlGate](t, priced.Value(openAIProfitControlGateCtxKey{}))
				gate.procurementGroup = func(context.Context) (*Group, error) { return in.Product, nil }
				var checkedHTTP atomic.Bool
				if dynamicBridge {
					evaluate := gate.textCost
					gate.textCost = func(ctx context.Context, a *Account, scope *AvailabilityRequestScope) *ProcurementComponentPricePreview {
						if ctx.Value(procurementActualScopeKey{}) != nil && scope != nil && scope.Protocol == "responses_http" && scope.Model == "gpt-next" {
							checkedHTTP.Store(true)
						}
						return evaluate(ctx, a, scope)
					}
				}
				live, cancel := context.WithCancel(priced)
				defer cancel()
				var prices sync.Map
				prices.Store(1, priced)
				var finalized [3]atomic.Int32
				settled := make(chan int, 3)
				hooks := &OpenAIWSIngressHooks{
					MapRequestModel: func(turn int, model string) (string, error) {
						if scenario == "next-key" && turn == 2 {
							return "gpt-next", nil
						}
						if mappedTurn || accountSale {
							if scenario == "mapped-channel-stale" && turn > 1 {
								changed := Channel{ID: 22, Status: StatusActive, GroupIDs: []int64{billingGroup.ID}, BillingModelSource: BillingModelSourceChannelMapped,
									ModelMapping: map[string]map[string]string{PlatformOpenAI: {routeModel: "gpt-unknown"}}}
								channels.cache.Store(populateChannelCache([]Channel{changed}, groupPlatforms))
							}
							return channels.ResolveChannelMapping(WithResolvedTargetPlatform(t.Context(), PlatformOpenAI), billingGroup.ID, routeModel).MappedModel, nil
						}
						return model, nil
					},
					BeforeTurn: func(turn int) error {
						if turn == 1 {
							return nil
						}
						group := *billingGroup
						switch scenario {
						case "mapped-key-cheap":
							card.Models = []string{"gpt-next"}
							group.ModelPricing = []ChannelModelPricing{card}
						case "next-cheap", "next-expensive", "account-requested-drop":
							if scenario == "next-expensive" {
								card.InputPrice = &expensive
							}
							group.ModelPricing = []ChannelModelPricing{card}
						case "next-foreign":
							foreign := card.Clone()
							foreign.Platform, foreign.InputPrice = PlatformAnthropic, testPtrFloat64(100e-6)
							group.ModelPricing = []ChannelModelPricing{foreign, card}
						}
						model, mapped := "gpt-fixture", routeModel
						if scenario == "model-switch" || scenario == "key-model-mismatch" {
							model, mapped = "gpt-next", "gpt-next"
						}
						if scenario == "key-model-mismatch" {
							mapped = "aliased-price"
						}
						if scenario == "disable" {
							group.ProfitControlEnabled = false
						}
						mapping := channelMapping
						if scenario == "next-key" {
							model, mapped = "public-next", "gpt-next"
							mapping = ChannelMappingResult{MappedModel: mapped}
						}
						if scenario == "mapped-channel-stale" {
							mapping = channels.ResolveChannelMapping(WithResolvedTargetPlatform(t.Context(), PlatformOpenAI), billingGroup.ID, routeModel)
						}
						if scenario == "captured-response-billing" {
							mapping.BillingModelSource = BillingModelSourceResponse
						}
						ctx := WithOpenAIWSTurnBillingModel(context.WithValue(parent, ctxkey.Group, &group), model, mapped, mapping)
						next, _ := svc.WithOpenAITurnPricingContext(ctx, &in.Product.ID)
						if gate, _ := next.Value(openAIProfitControlGateCtxKey{}).(*openAIProfitControlGate); gate != nil {
							gate.procurementGroup = func(context.Context) (*Group, error) { return in.Product, nil }
						}
						prices.Store(turn, next)
						if scenario == "account-revoked" {
							updated := *account
							updated.Credentials = maps.Clone(account.Credentials)
							delete(updated.Credentials, "model_mapping")
							repo.account.Store(&updated)
						}
						if scenario == "late-ceiling" || scenario == "stale" || scenario == "mapped-key-expired" || scenario == "wrong-group" || scenario == "disable" {
							updated := *account
							updated.Extra = maps.Clone(account.Extra)
							fresh := decodeUpstreamBillingProbeSnapshot(account.Extra)
							changed := maps.Clone(entry)
							if scenario == "late-ceiling" || scenario == "disable" {
								changed["price_reference"] = json.RawMessage(strings.Replace(terminalTextPriceCeilingFixture, `"1"`, `"4"`, 1))
							}
							fresh.Data = maps.Clone(fresh.Data)
							fresh.Data[upstreamBillingApplicabilityKey] = billingApplicabilityFixture(*fresh.ReceivedAt, changed)
							if functions {
								assertions.Type[map[string]any](t, fresh.Data[upstreamBillingApplicabilityKey])["schema_version"] = 4
							}
							if scenario == "mapped-key-expired" {
								fresh.Data[upstreamBillingApplicabilityKey] = billingApplicabilityFixture(*fresh.ReceivedAt, entry, nextEntry)
							}
							if scenario == "stale" || scenario == "mapped-key-expired" {
								fresh.FreshUntil = probeTimePtr(time.Now().Add(-time.Second))
							}
							if scenario == "wrong-group" {
								fresh.Data["selected_group_id"] = "43"
							}
							updated.Extra[UpstreamBillingProbeExtraKey] = fresh
							repo.account.Store(&updated)
						}
						if scenario == "canceled" {
							cancel()
						}
						return nil
					},
					TurnPricingContext: func(turn int, ctx context.Context) (context.Context, error) {
						price, exists := prices.Load(turn)
						if !exists {
							return ctx, denyOpenAITurn("turn_pricing_unavailable")
						}
						return WithOpenAIAdmittedTurnPricing(ctx, assertions.Type[context.Context](t, price)), nil
					},
					AfterTurn: func(turn int, result *OpenAIForwardResult, err error) {
						if dynamicBridge {
							bridgeErr = err // Captured before smart dispatch normalizes the client close.
						}
						if result != nil && err == nil {
							successfulTurns.Add(1)
						}
						if turn > 0 && turn < 3 {
							finalized[turn].Add(1)
							if err == nil && result != nil {
								wire := result.UpstreamModel
								if wire == "" {
									wire = result.Model
								}
								completed[turn-1].Store(&wire)
							}
						}
						settled <- turn
					},
				}
				if scenario == "no-hook" {
					hooks.TurnPricingContext = nil
				}
				body := `{"type":"response.create","model":"gpt-fixture","input":"fixture"}`
				if dispatchCheck {
					body = strings.TrimSuffix(body, "}") + `,"store":true}`
				}
				if functions {
					body = strings.TrimSuffix(body, "}") + `,"tools":[{"type":"function","name":"lookup"}]}`
				}
				if scenario == "fast" || scenario == "free-fast" {
					body = strings.TrimSuffix(body, "}") + `,"service_tier":"priority"}`
				}
				accountMode := mode == OpenAIWSIngressModeCtxPool || mode == OpenAIWSIngressModeHTTPBridge
				blockedMapping := scenario == "account-remap" && mode != OpenAIWSIngressModePassthrough
				if sourceCheck || scenario == "account-remap" || scenario == "pass" || scenario == "no-hook" || (scenario == "account-map" || scenario == "account-withdrawn" || accountSale && !cheapSale) && accountMode || mappedTurn {
					request := httptest.NewRequest(http.MethodGet, "wss://fixture.example/v1/responses", nil)
					forwardModel := "gpt-fixture"
					if mappedTurn || accountSale {
						forwardModel = channelMapping.MappedModel
					}
					candidate := svc.WithUpstreamBillingWSCandidateRequest(priced, request, []byte(body), forwardModel, nil)
					metadata, _ := candidate.Value(upstreamBillingCandidateKey{}).(upstreamBillingCandidate)
					require.NotNil(t, metadata.scope)
					require.True(t, metadata.policyKnown)
					// A pool size decision is ambiguous until normalization. Smart HTTP
					// and passthrough size decisions are already fixed at selection.
					if blockedMapping || responsePriced || dynamicBridge && (scenario == "mapped-smart-bridge" || mode == OpenAIWSIngressModePassthrough) {
						require.Equal(t, "procurement_text_cost_unavailable", procurementTextCostVetoReason(candidate, gate, account))
					} else {
						require.Empty(t, procurementTextCostVetoReason(candidate, gate, account))
					}
					if scenario == "account-withdrawn" {
						updated := *account
						updated.Extra = maps.Clone(account.Extra)
						fresh := decodeUpstreamBillingProbeSnapshot(account.Extra)
						fresh.Data = maps.Clone(fresh.Data)
						fresh.Data[upstreamBillingApplicabilityKey] = billingApplicabilityFixture(*fresh.ReceivedAt, entry)
						updated.Extra[UpstreamBillingProbeExtraKey] = fresh
						repo.account.Store(&updated)
					}
				}
				server, done := startPassthroughLifecycleServer(t, live, svc, account, hooks)
				defer server.Close()
				client := dialPassthroughLifecycleClientWithPayload(t, server, body)
				defer func() { _ = client.CloseNow() }()
				_, err := readPassthroughLifecycleFrame(t, client, 3*time.Second)
				firstRejected := blockedMapping || responsePriced || dynamicBridge || scenario == "parent-cheap" || scenario == "foreign-high-first" || scenario == "wrong-protocol" || scenario == "wrong-wire-key" || scenario == "no-hook" || scenario == "missing-model" ||
					accountMapping && (!accountMode || scenario == "account-withdrawn" || scenario == "account-wrong-protocol" || scenario == "account-wrong-wire-key" || scenario == "account-missing" || cheapSale)
				if firstRejected {
					require.Error(t, err)
					require.Zero(t, writes.Load(), "no protocol or turn proof means no generation")
				} else {
					require.NoError(t, err, "a qualified first text turn must pass its own physical cost check")
					select {
					case <-settled:
					case <-time.After(3 * time.Second):
						t.Fatal("first turn did not settle")
					}
					if scenario == "model-switch" || scenario == "key-model-mismatch" {
						body = strings.Replace(body, "gpt-fixture", "gpt-next", 1)
					}
					if scenario == "tools" {
						body = `{"type":"response.create","model":"gpt-fixture","input":"fixture","tools":[{"type":"web_search"}]}`
					}
					switch scenario {
					case "next-key":
						body = strings.Replace(body, "gpt-fixture", "public-next", 1)
					case "history":
						body = `{"type":"response.create","model":"gpt-fixture","input":[{"type":"function_call","call_id":"call_fixture","name":"lookup","arguments":"{}"},{"type":"function_call_output","call_id":"call_fixture","output":"result"}]}`
					case "scope-switch":
						body = `{"type":"response.create","model":"gpt-fixture","input":"fixture"}`
					}
					writeCtx, stop := context.WithTimeout(t.Context(), time.Second)
					err = client.Write(writeCtx, coderws.MessageText, []byte(body))
					stop()
					require.NoError(t, err)
					_, err = readPassthroughLifecycleFrame(t, client, 3*time.Second)
					if scenario == "next-key" && mode == OpenAIWSIngressModeHTTPBridge || scenario == "mapped-key-expired" || scenario == "mapped-key-cheap" ||
						scenario == "account-requested-drop" || scenario == "next-cheap" || scenario == "next-foreign" || scenario == "late-ceiling" || scenario == "key-model-mismatch" || scenario == "captured-response-billing" || scenario == "canceled" || scenario == "stale" || scenario == "wrong-group" || scenario == "tools" || scenario == "scope-switch" || scenario == "mapped-channel-stale" || scenario == "account-revoked" {
						require.Error(t, err)
						require.EqualValues(t, 1, writes.Load(), "a rejected second turn must not generate")
					} else {
						require.NoError(t, err)
						require.EqualValues(t, 2, writes.Load())
					}
				}
				_ = client.CloseNow()
				select {
				case terminalErr := <-done:
					if err == nil {
						require.NoError(t, terminalErr)
					} else {
						var denied *OpenAITurnAdmissionError
						if dynamicBridge || responsePriced {
							admissionErr := terminalErr
							if dynamicBridge {
								require.True(t, checkedHTTP.Load(), "must check the actual mapped HTTP request")
								admissionErr = bridgeErr
							}
							require.ErrorAs(t, admissionErr, &denied)
							require.Equal(t, "procurement_text_cost_unavailable", denied.Reason)
							if scenario == "mapped-smart-bridge" {
								var closeErr *OpenAIWSClientCloseError
								require.ErrorAs(t, terminalErr, &closeErr)
								require.Equal(t, coderws.StatusInternalError, closeErr.StatusCode())
							} else if dynamicBridge {
								require.ErrorIs(t, terminalErr, denied)
							}
							require.EqualValues(t, 1, finalized[1].Load())
							require.Zero(t, successfulTurns.Load())
						} else if scenario == "account-revoked" && !firstRejected {
							require.ErrorAs(t, terminalErr, &denied)
							require.Equal(t, "account_binding_changed", denied.Reason)
						} else if accountMode && (cheapSale || scenario == "account-requested-drop") {
							require.ErrorAs(t, terminalErr, &denied)
							require.Equal(t, "procurement_text_cost_failed", denied.Reason)
						} else if errors.As(terminalErr, &denied) {
							require.Contains(t, []string{"procurement_text_cost_unavailable", "procurement_text_cost_failed", "profit_upstream_rate_unavailable", "turn_pricing_unavailable"}, denied.Reason)
						} else {
							require.ErrorIs(t, terminalErr, context.Canceled)
						}
					}
				case <-time.After(3 * time.Second):
					t.Fatal("ingress did not close")
				}
				for i := range sent {
					if i >= int(writes.Load()) {
						require.Nil(t, completed[i].Load(), "a denied turn has no successful billing result")
						continue
					}
					want := "gpt-fixture"
					if accountMapping || mappedTurn || i == 1 && (scenario == "model-switch" || scenario == "next-key") {
						want = "gpt-next"
					}
					require.Equal(t, &want, sent[i].Load(), "wire model on turn %d", i+1)
					require.Equal(t, &want, completed[i].Load(), "usage model on turn %d", i+1)
				}
				if !firstRejected {
					if dispatchCheck || sourceCheck {
						require.EqualValues(t, 2, successfulTurns.Load())
						if mode == OpenAIWSIngressModeHTTPBridge {
							require.EqualValues(t, 2, httpWrites.Load())
						} else {
							require.Zero(t, httpWrites.Load())
						}
					}
					require.EqualValues(t, 1, finalized[1].Load())
					require.EqualValues(t, 1, finalized[2].Load())
				}
			})
		}
	}
}

func TestProcurementPolicyVersionedCommands(t *testing.T) {
	valid := json.RawMessage(`{"version":1,"revision":0,"min_rate":"0.02000000","max_rate":"0.03"}`)
	created, expected, err := PrepareProcurementPolicyUpdate(valid, nil)
	require.NoError(t, err)
	require.EqualValues(t, 0, *expected)
	require.EqualValues(t, 1, created.Revision)
	require.Equal(t, "0.02", *created.MinRate)
	kept, expected, err := PrepareProcurementPolicyUpdate(nil, created)
	require.NoError(t, err)
	require.Nil(t, expected)
	*kept.MinRate = "0"
	require.Equal(t, "0.02", *created.MinRate)
	_, _, err = PrepareProcurementPolicyUpdate(valid, created)
	require.ErrorIs(t, err, ErrProcurementPolicyConflict)
	for _, invalid := range []string{
		`null`, `{}`, `{"version":1,"revision":0}`, `{"version":1,"revision":null,"min_rate":null,"max_rate":null}`,
		`{"version":1,"revision":0,"min_rate":"0.04","max_rate":"0.03"}`,
		`{"version":1,"revision":0,"min_rate":0.02,"max_rate":"0.03"}`,
		`{"version":1,"revision":0,"min_rate":null,"max_rate":null,"version":1}`,
		`{"Version":1,"revision":0,"min_rate":null,"max_rate":null}`,
		`{"version":2,"revision":0,"min_rate":null,"max_rate":null}`,
	} {
		_, _, err := PrepareProcurementPolicyUpdate(json.RawMessage(invalid), nil)
		require.ErrorIs(t, err, ErrProcurementPolicyInvalid, invalid)
	}
	cleared, _, err := PrepareProcurementPolicyUpdate(json.RawMessage(`{"version":1,"revision":1,"min_rate":null,"max_rate":null}`), created)
	require.NoError(t, err)
	require.Nil(t, cleared.MinRate)
	require.Nil(t, cleared.MaxRate)
	require.EqualValues(t, 2, cleared.Revision)
}

func TestProcurementPolicyApprovedSourcesGateAndPreview(t *testing.T) {
	for _, tc := range []struct {
		name, ids, reason string
	}{
		{"original_pool", "null", ""},
		{"explicit_empty", "[]", "procurement_source"},
		{"approved", "[901]", ""},
		{"other_account", "[902]", "procurement_source"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			group := profitControlTestGroup(7, 0, 0)
			raw := `{"procurement_policy":{"version":2,"revision":1,"min_rate":null,"max_rate":null,"sources":{"account_ids":` + tc.ids + `}}}`
			require.NoError(t, json.Unmarshal([]byte(raw), group))
			account := profitControlTestAccountWithRate(upstreamCostTestOAuthAccount(901), 0.025)
			gate := (&OpenAIGatewayService{}).resolveOpenAIProfitControlGate(profitControlTestCtx(group), &group.ID)
			ctx := context.WithValue(t.Context(), openAIProfitControlGateCtxKey{}, gate)
			veto, reason := openAIProfitControlVetoReason(ctx, account)
			require.Equal(t, tc.reason, reason)
			require.Equal(t, tc.reason != "", veto)
			verdict := previewAccountProfitAdmission(account, true, 1, 1, time.Now(), &Group{ID: 0, ProcurementPolicy: group.ProcurementPolicy, ProcurementCatalog: nil})
			want := ProfitPreviewClassAdmitted
			if veto {
				want = "rejected_procurement_source"
			}
			require.Equal(t, want, verdict.Class)
		})
	}
}

func TestProcurementPolicyAllowedBucketsGate(t *testing.T) {
	for _, tc := range []struct {
		name    string
		codes   []string
		rate    float64
		catalog bool
		reason  string
	}{
		{"missing catalog", []string{"low"}, .025, false, "procurement_catalog_unavailable"},
		{"unrestricted", nil, .025, false, ""},
		{"explicit empty", []string{}, .025, true, "procurement_bucket"},
		{"inclusive lower", []string{"low"}, .02, true, ""},
		{"inside", []string{"low"}, .025, true, ""},
		{"exclusive upper", []string{"low"}, .03, true, "procurement_bucket"},
		{"below bucket", []string{"low"}, .019999999999999997, true, "procurement_bucket"},
		{"different bucket", []string{"next"}, .025, true, "procurement_bucket"},
		{"both buckets", []string{"low", "next"}, .04, true, ""},
		{"missing unrelated code", []string{"low", "removed"}, .025, true, "procurement_catalog_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			group := profitControlTestGroup(7, 0, 0)
			group.ProcurementPolicy = &ProcurementPolicy{Version: 3, Revision: 1, Sources: &domain.ProcurementSources{}, Buckets: &domain.ProcurementBuckets{Codes: tc.codes}}
			if tc.catalog {
				group.ProcurementCatalog = procurementBucketTestCatalog()
			}
			ctx, _ := (&OpenAIGatewayService{}).WithOpenAIRequestPricingContext(profitControlTestCtx(group), &group.ID)
			account := profitControlTestAccountWithRate(upstreamCostTestOAuthAccount(1), tc.rate)
			veto, reason := openAIProfitControlVetoReason(ctx, account)
			require.Equal(t, tc.reason, reason)
			require.Equal(t, tc.reason != "", veto)
			report := PreviewProfitAdmission([]ProfitPreviewGroupInput{{Group: group, Accounts: []*Account{account}}}, time.Now())[0]
			expected := ProfitPreviewClassAdmitted
			if tc.reason != "" {
				expected = "rejected_" + tc.reason
			}
			require.Equal(t, expected, report.Verdicts[0].Class)
			require.Equal(t, 1.0, group.RateMultiplier)
		})
	}
}

func TestProcurementPolicyBucketsCompleteCommandsAndDowngrade(t *testing.T) {
	raw := `{"version":3,"revision":0,"min_rate":null,"max_rate":null,"sources":{"account_ids":null},"buckets":{"codes":["next","low"]}}`
	created, expected, err := PrepareProcurementPolicyUpdate(json.RawMessage(raw), nil)
	require.NoError(t, err)
	require.Zero(t, *expected)
	require.Equal(t, []string{"low", "next"}, created.Buckets.Codes)
	kept, expected, err := PrepareProcurementPolicyUpdate(nil, created)
	require.NoError(t, err)
	require.Nil(t, expected)
	kept.Buckets.Codes[0] = "other"
	require.Equal(t, "low", created.Buckets.Codes[0])
	for _, invalid := range []string{
		strings.Replace(raw, `,"buckets":{"codes":["next","low"]}`, "", 1),
		strings.Replace(raw, `"sources":{"account_ids":null}`, `"sources":null`, 1),
		strings.Replace(raw, `"codes":["next","low"]`, `"codes":null,"codes":null`, 1),
		strings.Replace(raw, `"version":3`, `"version":2`, 1),
		strings.Replace(raw, `"buckets":`, `"buckets":null,"buckets":`, 1),
	} {
		_, _, err := PrepareProcurementPolicyUpdate(json.RawMessage(invalid), nil)
		require.ErrorIs(t, err, ErrProcurementPolicyInvalid, invalid)
	}
	for _, version := range []string{"1", "2"} {
		legacy := `{"version":` + version + `,"revision":1,"min_rate":null,"max_rate":null`
		if version == "2" {
			legacy += `,"sources":{"account_ids":null}`
		}
		legacy += `}`
		_, _, err = PrepareProcurementPolicyUpdate(json.RawMessage(legacy), created)
		require.ErrorIs(t, err, ErrProcurementPolicyInvalid)
		_, _, err = PrepareProcurementPolicyUpdate(json.RawMessage(strings.Replace(legacy, `"revision":1`, `"revision":0`, 1)), created)
		require.ErrorIs(t, err, ErrProcurementPolicyConflict)
	}
}

func TestProcurementPolicySourcesCompleteCommandsAndDowngrade(t *testing.T) {
	command := `{"version":2,"revision":0,"min_rate":null,"max_rate":null,"sources":{"account_ids":[902,901]}}`
	created, expected, err := PrepareProcurementPolicyUpdate(json.RawMessage(command), nil)
	require.NoError(t, err)
	require.Zero(t, *expected)
	require.Equal(t, []int64{901, 902}, created.Sources.AccountIDs)
	kept, expected, err := PrepareProcurementPolicyUpdate(nil, created)
	require.NoError(t, err)
	require.Nil(t, expected)
	kept.Sources.AccountIDs[0] = 1
	require.EqualValues(t, 901, created.Sources.AccountIDs[0])
	for _, sources := range []string{`null`, `{}`, `{"account_ids":[0]}`, `{"account_ids":[1,1]}`, `{"account_ids":[9007199254740992]}`, `{"account_ids":[1.1]}`, `{"account_ids":["1"]}`, `{"account_ids":false}`, `{"account_ids":null,"account_ids":null}`, `{"Account_ids":[1]}`, `{"account_ids":[1],"pass":true}`} {
		raw := `{"version":2,"revision":1,"min_rate":null,"max_rate":null,"sources":` + sources + `}`
		_, _, err = PrepareProcurementPolicyUpdate(json.RawMessage(raw), created)
		require.ErrorIs(t, err, ErrProcurementPolicyInvalid, raw)
	}
	_, _, err = PrepareProcurementPolicyUpdate(json.RawMessage(`{"version":1,"revision":1,"min_rate":null,"max_rate":null}`), created)
	require.ErrorIs(t, err, ErrProcurementPolicyInvalid, "legacy complete edits must not erase sources")
	_, _, err = PrepareProcurementPolicyUpdate(json.RawMessage(`{"version":1,"revision":0,"min_rate":null,"max_rate":null}`), created)
	require.ErrorIs(t, err, ErrProcurementPolicyConflict, "a stale range-only draft must reach explicit review instead of failing as a downgrade")
	_, _, err = PrepareProcurementPolicyUpdate(json.RawMessage(command), created)
	require.ErrorIs(t, err, ErrProcurementPolicyConflict)
	for _, ids := range []string{`null`, `[]`} {
		updated, _, err := PrepareProcurementPolicyUpdate(json.RawMessage(`{"version":2,"revision":1,"min_rate":null,"max_rate":null,"sources":{"account_ids":`+ids+`}}`), created)
		require.NoError(t, err)
		require.Equal(t, ids == "null", updated.Sources.AccountIDs == nil)
	}
}

func TestProcurementPolicyLatestTerminalBoundary(t *testing.T) {
	group := profitControlTestGroup(7, 0, 0)
	min, max := "0.02", "0.03"
	group.ProcurementPolicy = &ProcurementPolicy{Version: 1, Revision: 1, MinRate: &min, MaxRate: &max}
	gate := (&OpenAIGatewayService{}).resolveOpenAIProfitControlGate(profitControlTestCtx(group), &group.ID)
	gate.procurementGroup = func(context.Context) (*Group, error) { return group, nil }
	ctx := context.WithValue(t.Context(), openAIProfitControlGateCtxKey{}, gate)
	account := profitControlTestAccountWithRate(upstreamCostTestOAuthAccount(1), 0.025)
	veto, _ := openAIProfitControlLatestPolicyVetoReason(ctx, account)
	require.False(t, veto)
	group.ProcurementPolicy = group.ProcurementPolicy.WithRevision(2)
	newMax := "0.025"
	group.ProcurementPolicy.MaxRate = &newMax
	veto, reason := openAIProfitControlLatestPolicyVetoReason(ctx, account)
	require.True(t, veto)
	require.Equal(t, "procurement_range", reason)
	require.Equal(t, "0.03", *gate.procurementPolicy.MaxRate, "concurrent callbacks must not mutate the original gate")
	group.ProcurementPolicy = nil
	veto, _ = openAIProfitControlLatestPolicyVetoReason(ctx, account)
	require.False(t, veto, "authoritative removal is visible without a new account snapshot")
	gate.procurementGroup = func(context.Context) (*Group, error) { return nil, errors.New("fixture unavailable") }
	veto, reason = openAIProfitControlLatestPolicyVetoReason(ctx, account)
	require.True(t, veto)
	require.Equal(t, "procurement_policy_unavailable", reason)
	gate.procurementGroup = nil
	veto, reason = openAIProfitControlLatestPolicyVetoReason(ctx, account)
	require.True(t, veto)
	require.Equal(t, "procurement_policy_unavailable", reason, "an installed policy needs a terminal authority")
}

func TestProcurementPolicyOfflinePreviewMatchesGate(t *testing.T) {
	min, max := "0.02", "0.03"
	policy := &ProcurementPolicy{Version: 1, Revision: 1, MinRate: &min, MaxRate: &max}
	account := profitControlTestAccountWithRate(upstreamCostTestOAuthAccount(1), 0.03)
	verdict := previewAccountProfitAdmission(account, true, 1, 1, time.Now(), &Group{ID: 0, ProcurementPolicy: policy, ProcurementCatalog: nil})
	require.Equal(t, ProfitPreviewClassRejectedProcurement, verdict.Class)
	verdict = previewAccountProfitAdmission(account, false, 1, 1, time.Now(), &Group{ID: 0, ProcurementPolicy: policy, ProcurementCatalog: nil})
	require.Equal(t, ProfitPreviewClassAdmitted, verdict.Class, "disabled original gate preserves compatibility")
	policy.Version = 2
	verdict = previewAccountProfitAdmission(account, true, 1, 1, time.Now(), &Group{ID: 0, ProcurementPolicy: policy, ProcurementCatalog: nil})
	require.Equal(t, ProfitPreviewClassUnknownProcurement, verdict.Class)
}

func TestProcurementRangeExistingProfitGate(t *testing.T) {
	for _, tc := range []struct {
		name string
		rate float64
		veto bool
	}{
		{"below_lower", 0.01999999, true},
		{"inclusive_lower", 0.02, false},
		{"inside", 0.025, false},
		{"below_upper", 0.02999999, false},
		{"exclusive_upper", 0.03, true},
		{"above_upper", 0.04, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			group := profitControlTestGroup(7, 0, 0)
			require.NoError(t, json.Unmarshal([]byte(`{"procurement_policy":{"version":1,"revision":1,"min_rate":"0.02","max_rate":"0.03"}}`), group))
			gate := (&OpenAIGatewayService{}).resolveOpenAIProfitControlGate(profitControlTestCtx(group), &group.ID)
			require.NotNil(t, gate)
			ctx := context.WithValue(context.Background(), openAIProfitControlGateCtxKey{}, gate)
			account := profitControlTestAccountWithRate(upstreamCostTestOAuthAccount(1), tc.rate)
			veto, reason := openAIProfitControlVetoReason(ctx, account)
			require.Equal(t, tc.veto, veto)
			if tc.veto {
				require.Equal(t, "procurement_range", reason)
			} else {
				require.Empty(t, reason)
			}
			require.Equal(t, 1.0, group.RateMultiplier, "procurement never reprices downstream sales")
		})
	}
}

func TestProcurementPolicyBothSchedulersAndSticky(t *testing.T) {
	for _, engine := range []string{"true", "false"} {
		t.Run(engine, func(t *testing.T) {
			resetOpenAIAdvancedSchedulerSettingCacheForTest()
			defer resetOpenAIAdvancedSchedulerSettingCacheForTest()
			entry := billingApplicabilityEntry("responses_http", "priority", true)
			excluded, covered := billingCandidateAccount(t, 901, entry), billingCandidateAccount(t, 902, entry)
			for _, item := range []struct {
				a    *Account
				rate float64
			}{{excluded, 0.03}, {covered, 0.025}} {
				item.a.RateMultiplier = &item.rate
				at := time.Now().UTC().Add(-time.Second)
				_, err := prepareUpstreamBillingManualApplicability(t.Context(), item.a, billingManualCommand(t, item.a, at, entry), at)
				require.NoError(t, err)
			}
			cache := &stubGatewayCache{sessionBindings: map[string]int64{"procurement-sticky": excluded.ID}}
			concurrency := &upstreamCostTrackingConcurrencyCache{loadMap: map[int64]*AccountLoadInfo{
				excluded.ID: {AccountID: excluded.ID}, covered.ID: {AccountID: covered.ID},
			}}
			svc := &OpenAIGatewayService{cache: cache, accountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{*excluded, *covered}},
				rateLimitService: newOpenAIAdvancedSchedulerRateLimitService(engine), concurrencyService: NewConcurrencyService(concurrency)}
			group := profitControlTestGroup(7, 0, 0)
			min, max := "0.02", "0.03"
			group.ProcurementPolicy = &ProcurementPolicy{Version: 1, Revision: 1, MinRate: &min, MaxRate: &max}
			ctx := billingCandidateContext(t, svc, group, `{"model":"gpt-fixture","input":"fixture","service_tier":"priority"}`)
			for _, session := range []string{"", "procurement-sticky"} {
				selected, _, err := svc.SelectAccountWithScheduler(ctx, &group.ID, "", session, "gpt-fixture", nil, OpenAIUpstreamTransportAny, false)
				require.NoError(t, err)
				require.Equal(t, covered.ID, selected.Account.ID)
				if selected.ReleaseFunc != nil {
					selected.ReleaseFunc()
				}
			}
			require.Equal(t, excluded.ID, cache.sessionBindings["procurement-sticky"])
			require.Zero(t, cache.deletedSessions["procurement-sticky"])
			selected, _, err := svc.SelectAccountWithScheduler(ctx, &group.ID, "", "", "gpt-fixture", map[int64]struct{}{covered.ID: {}}, OpenAIUpstreamTransportAny, false)
			require.Nil(t, selected)
			require.ErrorIs(t, err, ErrNoAvailableAccounts, "retry cannot escape the procurement range")
			group.ProcurementPolicy = &ProcurementPolicy{Version: 2, Revision: 2, Sources: &domain.ProcurementSources{AccountIDs: []int64{covered.ID}}}
			ctx = billingCandidateContext(t, svc, group, `{"model":"gpt-fixture","input":"fixture","service_tier":"priority"}`)
			for _, session := range []string{"", "procurement-sticky"} {
				selected, _, err = svc.SelectAccountWithScheduler(ctx, &group.ID, "", session, "gpt-fixture", nil, OpenAIUpstreamTransportAny, false)
				require.NoError(t, err)
				require.Equal(t, covered.ID, selected.Account.ID)
				if selected.ReleaseFunc != nil {
					selected.ReleaseFunc()
				}
			}
			selected, _, err = svc.SelectAccountWithScheduler(ctx, &group.ID, "", "", "gpt-fixture", map[int64]struct{}{covered.ID: {}}, OpenAIUpstreamTransportAny, false)
			require.Nil(t, selected)
			require.ErrorIs(t, err, ErrNoAvailableAccounts, "a retry must not escape the approved source list")
			require.Equal(t, excluded.ID, cache.sessionBindings["procurement-sticky"], "source rejection does not erase the original binding")
			group.ProcurementPolicy = &ProcurementPolicy{Version: 3, Revision: 3, Sources: &domain.ProcurementSources{}, Buckets: &domain.ProcurementBuckets{Codes: []string{"low"}}}
			group.ProcurementCatalog = procurementBucketTestCatalog()
			ctx = billingCandidateContext(t, svc, group, `{"model":"gpt-fixture","input":"fixture","service_tier":"priority"}`)
			for _, session := range []string{"", "procurement-sticky"} {
				selected, _, err = svc.SelectAccountWithScheduler(ctx, &group.ID, "", session, "gpt-fixture", nil, OpenAIUpstreamTransportAny, false)
				require.NoError(t, err)
				require.Equal(t, covered.ID, selected.Account.ID)
				if selected.ReleaseFunc != nil {
					selected.ReleaseFunc()
				}
			}
			selected, _, err = svc.SelectAccountWithScheduler(ctx, &group.ID, "", "procurement-sticky", "gpt-fixture", map[int64]struct{}{covered.ID: {}}, OpenAIUpstreamTransportAny, false)
			require.Nil(t, selected)
			require.ErrorIs(t, err, ErrNoAvailableAccounts)
			require.Equal(t, excluded.ID, cache.sessionBindings["procurement-sticky"])
			require.Zero(t, cache.deletedSessions["procurement-sticky"])

			group.ProcurementPolicy = procurementSourceGroupTestPolicy()
			group.ProcurementSources = procurementSourceGroupTestSnapshot(group.ID, []int64{covered.ID})
			for _, members := range [][]int64{{covered.ID}, {}, {covered.ID}} {
				group.ProcurementSources.AccountIDs = members
				ctx = billingCandidateContext(t, svc, group, `{"model":"gpt-fixture","input":"fixture","service_tier":"priority"}`)
				for _, session := range []string{"", "procurement-sticky"} {
					selected, _, err := svc.SelectAccountWithScheduler(ctx, &group.ID, "", session, "gpt-fixture", nil, OpenAIUpstreamTransportAny, false)
					if len(members) == 0 {
						require.Nil(t, selected)
						require.ErrorIs(t, err, ErrNoAvailableAccounts)
					} else {
						require.NoError(t, err)
						require.Equal(t, covered.ID, selected.Account.ID)
						if selected.ReleaseFunc != nil {
							selected.ReleaseFunc()
						}
					}
				}
			}
			require.Equal(t, excluded.ID, cache.sessionBindings["procurement-sticky"])
			require.Zero(t, cache.deletedSessions["procurement-sticky"])

		})
	}
}

func TestProcurementPolicyPhysicalWSTurnRevisionAndRecovery(t *testing.T) {
	for _, constraint := range []string{"procurement_range", "procurement_source", "procurement_bucket", "procurement_catalog_unavailable", "procurement_quality_unavailable", "procurement_quality_failed", "procurement_availability_unavailable", "procurement_availability_failed", "source_group_removed", "source_group_unavailable"} {
		for _, mode := range []string{OpenAIWSIngressModePassthrough, OpenAIWSIngressModeCtxPool} {
			t.Run(mode+"/"+constraint, func(t *testing.T) {
				var frames atomic.Int32
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
					conn, err := coderws.Accept(w, request, nil)
					if err != nil {
						return
					}
					defer func() { _ = conn.CloseNow() }()
					for {
						if _, _, err := conn.Read(request.Context()); err != nil {
							return
						}
						frames.Add(1)
						if err := conn.Write(request.Context(), coderws.MessageText, []byte(`{"type":"response.completed","response":{"id":"resp_procurement","usage":{"input_tokens":4,"output_tokens":2}}}`)); err != nil {
							return
						}
					}
				}))
				defer upstream.Close()
				entry := billingApplicabilityEntry("responses_ws_v2", "unspecified", true)
				account := billingCandidateAccount(t, 914, entry)
				rate := 0.025
				account.RateMultiplier = &rate
				account.Credentials["base_url"] = upstream.URL
				account.Credentials["api_key"] = "sk-test"
				account.Extra["openai_apikey_responses_websockets_v2_mode"] = mode
				at := time.Now().UTC().Add(-time.Second)
				_, err := prepareUpstreamBillingManualApplicability(t.Context(), account, billingManualCommand(t, account, at, entry), at)
				require.NoError(t, err)
				repo := &billingWSCandidateAccountRepo{}
				repo.account.Store(account)
				svc := newOpenAIGatewayServiceWithSettings(t, nil)
				svc.cfg = passthroughLifecycleConfig()
				defer svc.getOpenAIWSConnPool().Close()
				svc.cache, svc.toolCorrector = &stubGatewayCache{}, NewCodexToolCorrector()
				svc.accountRepo, svc.requireLatestTurnAdmission = repo, true
				group := profitControlTestGroup(7, 0, 0)
				min, max := "0.02", "0.03"
				group.ProcurementPolicy = &ProcurementPolicy{Version: 1, Revision: 1, MinRate: &min, MaxRate: &max}
				var qualityStatus atomic.Value
				qualityStatus.Store("pass")
				if strings.HasPrefix(constraint, "procurement_quality_") {
					group.ProcurementPolicy = procurementAnswerPolicy()
				}
				if strings.HasPrefix(constraint, "procurement_availability_") {
					group.ProcurementPolicy = procurementCurrentAvailabilityPolicy()
				}
				var latest atomic.Pointer[Group]
				latest.Store(group)
				body := `{"type":"response.create","model":"gpt-fixture","input":"fixture","store":true,"stream":false}`
				if strings.HasPrefix(constraint, "procurement_availability_") {
					body = strings.Replace(body, `"stream":false`, `"stream":true`, 1)
				}
				ctx := billingWSCandidateContext(t, svc, group, body, "gpt-fixture", nil)
				gate := assertions.Type[*openAIProfitControlGate](t, ctx.Value(openAIProfitControlGateCtxKey{}))
				gate.procurementGroup = func(context.Context) (*Group, error) { return latest.Load(), nil }
				gate.qualityReader = procurementQualityTestReader(func(context.Context, *Account, AvailabilityRequestScope) (*QualityScopeEvidence, error) {
					now := time.Now()
					until := now.Add(time.Minute)
					return &QualityScopeEvidence{Version: 1, Status: assertions.Type[string](t, qualityStatus.Load()), Reason: "all_rules_passed", EvaluatedAt: now, ValidUntil: &until, RuleCount: 1, ConfirmedRules: 1, Samples: 1, ValidSamples: 1}, nil
				})
				gate.availabilityReader = procurementAvailabilityTestReader(func(context.Context, *Account) ([]*AvailabilityReport, error) {
					report := availabilityAdmissionPass(account.ID, "gpt-fixture")
					report.Models[0].Decision.Scope.Protocol, report.Models[0].Decision.Scope.Stream = "responses_ws_v2", true
					report.Models[0].Status, report.Models[0].Decision.Status = assertions.Type[string](t, qualityStatus.Load()), assertions.Type[string](t, qualityStatus.Load())
					return []*AvailabilityReport{report}, nil
				})
				settled := make(chan int, 3)
				hooks := &OpenAIWSIngressHooks{AfterTurn: func(turn int, _ *OpenAIForwardResult, _ error) { settled <- turn }}
				server, done := startPassthroughLifecycleServer(t, ctx, svc, account, hooks)
				defer server.Close()
				client := dialPassthroughLifecycleClientWithPayload(t, server, body)
				defer func() { _ = client.CloseNow() }()
				_, err = readPassthroughLifecycleFrame(t, client, 3*time.Second)
				require.NoError(t, err)
				select {
				case <-settled:
				case <-time.After(3 * time.Second):
					t.Fatal("first turn not settled")
				}
				replacement := *group
				replacement.ProcurementPolicy = group.ProcurementPolicy.WithRevision(2)
				newMax := "0.025"
				replacement.ProcurementPolicy.MaxRate = &newMax
				if strings.HasPrefix(constraint, "procurement_quality_") || strings.HasPrefix(constraint, "procurement_availability_") {
					replacement.ProcurementPolicy.MaxRate = nil
					if strings.HasSuffix(constraint, "_failed") {
						qualityStatus.Store("fail")
					} else {
						qualityStatus.Store("unknown")
					}
				}
				if constraint == "procurement_source" {
					replacement.ProcurementPolicy = &ProcurementPolicy{Version: 2, Revision: 2, Sources: &domain.ProcurementSources{AccountIDs: []int64{account.ID + 1}}}
				}

				if strings.HasPrefix(constraint, "procurement_bucket") || constraint == "procurement_catalog_unavailable" {
					replacement.ProcurementPolicy = &ProcurementPolicy{Version: 3, Revision: 2, Sources: &domain.ProcurementSources{}, Buckets: &domain.ProcurementBuckets{Codes: []string{"next"}}}
					if constraint == "procurement_bucket" {
						replacement.ProcurementCatalog = procurementBucketTestCatalog()
					}
				}
				expectedReason := constraint
				if strings.HasPrefix(constraint, "source_group_") {
					replacement.ProcurementPolicy = procurementSourceGroupTestPolicy()
					replacement.ProcurementSources = procurementSourceGroupTestSnapshot(group.ID, []int64{})
					expectedReason = "procurement_source"
					if constraint == "source_group_unavailable" {
						replacement.ProcurementSources = nil
						expectedReason = "procurement_policy_unavailable"
					}
				}
				latest.Store(&replacement)
				require.NoError(t, client.Write(t.Context(), coderws.MessageText, []byte(body)))
				select {
				case err := <-done:
					require.ErrorContains(t, err, expectedReason)
				case <-time.After(3 * time.Second):
					t.Fatal("changed procurement policy did not reject the next physical turn")
				}
				require.EqualValues(t, 1, frames.Load())
				qualityStatus.Store("pass")
				latest.Store(group)
				recoveryServer, recovered := startPassthroughLifecycleServer(t, ctx, svc, account, nil)
				defer recoveryServer.Close()
				recoveryClient := dialPassthroughLifecycleClientWithPayload(t, recoveryServer, body)
				_, err = readPassthroughLifecycleFrame(t, recoveryClient, 3*time.Second)
				require.NoError(t, err)
				require.EqualValues(t, 2, frames.Load())
				_ = recoveryClient.CloseNow()
				select {
				case err := <-recovered:
					require.NoError(t, err)
				case <-time.After(3 * time.Second):
					t.Fatal("recovered session did not close")
				}
				require.False(t, strings.Contains(group.Name, "reprice"))
			})
		}
	}
}

func TestProcurementPolicyHTTPWaitAndRetry(t *testing.T) {
	const payload = `{"model":"gpt-fixture","input":"fixture"}`
	for _, tc := range []struct {
		name, reason string
		reselect     bool
	}{
		{"revoked", "procurement_source", true},
		{"unavailable", "procurement_policy_unavailable", false},
		{"cancelled", "context canceled", false},
		{"after_send", "procurement_source", false},
		{"proxy_retry", "procurement_source", false},
		{"transport_wait", "procurement_source", false},
		{"meter_started", "procurement_source", false},
		{"changed_model", "procurement_quality_failed", false},
		{"approved_model", "", false},
		{"one_shot", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var received atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				received.Add(1)
				body, err := io.ReadAll(r.Body)
				if err != nil || string(body) != payload || r.URL.Path != "/v1/responses" {
					t.Errorf("unexpected request: %s %q %v", r.URL.Path, body, err)
				}
				w.WriteHeader(http.StatusOK)
			}))
			defer server.Close()
			group := gatewayProfitTestGroup(9, PlatformOpenAI)
			account := gatewayProfitTestAccount(901, PlatformOpenAI, .025, group.ID)
			var readErr error
			gate := &openAIProfitControlGate{groupID: group.ID, platform: group.Platform, threshold: .5,
				procurementGroup: func(context.Context) (*Group, error) { return group, readErr }}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ctx, scope := withPriorityAttemptScope(context.WithValue(ctx, openAIProfitControlGateCtxKey{}, gate), "gpt-fixture", "/v1/responses")
			defer scope.finish(nil)
			revoke := func() {
				group.ProcurementPolicy = &ProcurementPolicy{Version: 2, Revision: 1, Sources: &domain.ProcurementSources{AccountIDs: []int64{}}}
			}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, accountRepo: &turnAdmissionRepo{account: &account}}
			proxy := ""
			meter := &meterTestLedger{}
			var finish func(*OpenAIForwardResult, error) error
			body := payload
			switch tc.name {
			case "meter_started":
				svc.regionalMetering = testRegionalMeter(meter)
				body = `{"model":"mock-text","input":"hello","max_output_tokens":10}`
				c := newOpenAIRejectedFieldTestContext([]byte(body))
				c.Set("api_key", &APIKey{ID: 4, UserID: 5})
				var err error
				ctx, finish, err = svc.beginRegionalMeter(ctx, c, &account, []byte(body))
				require.NoError(t, err)
				gate.procurementGroup = func(context.Context) (*Group, error) {
					if meter.starts > 0 {
						revoke()
					}
					return group, nil
				}
			case "changed_model", "approved_model":
				account.Credentials = map[string]any{"api_key": "fixture", "base_url": server.URL}
				gate.qualityReader = procurementQualityTestReader(func(_ context.Context, _ *Account, scope AvailabilityRequestScope) (*QualityScopeEvidence, error) {
					now := time.Now()
					until := now.Add(time.Minute)
					status := "pass"
					if scope.Model != "gpt-fixture" {
						status = "fail"
					}
					return &QualityScopeEvidence{Version: 1, Status: status, Reason: "all_rules_passed", EvaluatedAt: now, ValidUntil: &until, RuleCount: 1, ConfirmedRules: 1, Samples: 1, ValidSamples: 1}, nil
				})
			case "proxy_retry":
				account.Proxy = proxyForTest(1, "primary.invalid", 8080)
				account.Proxy.FallbackMode = FallbackModeDirect
				proxy = account.Proxy.URL()
			case "revoked", "unavailable", "cancelled", "after_send", "one_shot":
				account.Type, account.Extra = AccountTypeOAuth, map[string]any{"base_rpm": 10}
				svc.rpmCache = &availabilityAdmissionRPMCache{openAIRPMTestCache: &openAIRPMTestCache{counts: map[int64]int{}}, onAcquire: func() {
					switch tc.name {
					case "unavailable":
						readErr = errors.New("policy read failed")
					case "cancelled":
						cancel()
					case "revoked":
						revoke()
					case "after_send":
						if received.Load() > 0 {
							revoke()
						}
					}
				}}
			}
			svc.httpUpstream = &runtimeFallbackUpstream{do: func(r *http.Request, egress string, _ int64, _ int) (*http.Response, error) {
				if egress != "" {
					require.NoError(t, r.Body.Close())
					httptrace.ContextClientTrace(r.Context()).GetConn("primary.invalid")
					revoke()
					return nil, syscall.ECONNREFUSED
				}
				switch tc.name {
				case "transport_wait":
					revoke()
				case "changed_model", "approved_model":
					group.ProcurementPolicy = procurementAnswerPolicy()
					if tc.name == "changed_model" {
						require.NoError(t, r.Body.Close())
						var err error
						r, err = http.NewRequestWithContext(r.Context(), r.Method, r.URL.String(), strings.NewReader(strings.Replace(payload, "gpt-fixture", "gpt-other", 1)))
						require.NoError(t, err)
						r.Header.Set("Authorization", "Bearer fixture")
					}
				}
				r, err := GuardHTTPUpstreamSend(r)
				if err != nil {
					return nil, err
				}
				return server.Client().Do(r)
			}}
			send := func() error {
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/responses", strings.NewReader(body))
				require.NoError(t, err)
				if account.Type == AccountTypeAPIKey {
					req.Header.Set("Authorization", "Bearer fixture")
				}
				if tc.name == "one_shot" {
					req.GetBody = nil
				}
				var tracked []*codexTicketHeaderOnlyBody
				if tc.name == "revoked" || tc.name == "proxy_retry" {
					req.GetBody = func() (io.ReadCloser, error) {
						b := &codexTicketHeaderOnlyBody{}
						tracked = append(tracked, b)
						return b, nil
					}
					require.NoError(t, req.Body.Close())
					req.Body, err = req.GetBody()
					require.NoError(t, err)
				}
				resp, err := svc.doOpenAIUpstream(req, proxy, &account)
				for _, b := range tracked {
					require.Equal(t, 1, b.closes, "each unsent or failed body must close once")
				}
				if tc.name == "proxy_retry" {
					require.Len(t, tracked, 2)
				}
				if resp != nil {
					require.NoError(t, resp.Body.Close())
				}
				return err
			}
			if tc.name == "after_send" {
				require.NoError(t, send())
				require.EqualValues(t, 1, received.Load())
			}
			before := received.Load()
			err := send()
			if tc.reason == "" {
				require.NoError(t, err)
				require.EqualValues(t, 1, received.Load())
			} else {
				require.Equal(t, before, received.Load(), "no additional upstream request after the wait")
				require.ErrorContains(t, err, tc.reason)
				require.Equal(t, tc.reselect, IsOpenAIInitialAdmissionRejection(err))
			}
			if tc.name == "meter_started" {
				require.ErrorContains(t, regionalMeterFinishForward(ctx, nil, err, finish), "automatic retry refused")
				require.Equal(t, 1, meter.reservations)
				require.Equal(t, 1, meter.starts)
				require.Zero(t, meter.canceled)
				require.Zero(t, meter.completed)
			}
			require.Equal(t, .5, gate.threshold)
		})
	}
}

func TestProcurementPolicyPhysicalHTTPRevisionAndRecovery(t *testing.T) {
	for _, engine := range []string{"openai", "native"} {
		platforms := strictTurnAdmissionPlatformsForTest()
		if engine == "native" {
			platforms = []string{PlatformOpenAI, PlatformAnthropic, PlatformGemini, PlatformGrok, PlatformAntigravity}
		}
		for _, platform := range platforms {
			t.Run(engine+"/"+platform, func(t *testing.T) {
				var requests atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"fixture":true}`))
				}))
				defer server.Close()
				group := gatewayProfitTestGroup(9, platform)
				min, max := "0.02", "0.03"
				group.ProcurementPolicy = &ProcurementPolicy{Version: 1, Revision: 1, MinRate: &min, MaxRate: &max}
				account := gatewayProfitTestAccount(901, platform, 0.025, group.ID)
				account.Credentials = map[string]any{"api_key": "procurement-fixture", "base_url": server.URL}
				latest := *group
				var readErr error
				gate := &openAIProfitControlGate{groupID: group.ID, platform: platform, threshold: 0.5,
					procurementPolicy: group.ProcurementPolicy.Clone(), procurementGroup: func(context.Context) (*Group, error) { return &latest, readErr }}
				ctx := context.WithValue(t.Context(), openAIProfitControlGateCtxKey{}, gate)
				upstream := availabilityWSHTTPUpstream{client: server.Client()}
				openai := &OpenAIGatewayService{cfg: &config.Config{}, accountRepo: &turnAdmissionRepo{account: &account}, httpUpstream: upstream}
				native := &GatewayService{cfg: &config.Config{}, accountRepo: gatewayProfitAccountRepo{account: &account}, httpUpstream: upstream}
				send := func(reason string) {
					t.Helper()
					before := requests.Load()
					request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/responses", strings.NewReader(`{"model":"gpt-fixture","input":"fixture"}`))
					require.NoError(t, err)
					var response *http.Response
					if engine == "openai" {
						response, err = openai.doOpenAIUpstream(request, "", &account)
					} else {
						response, err = native.doGatewayUpstream(request, "", &account)
					}
					if response != nil {
						require.NoError(t, response.Body.Close())
					}
					if reason == "" {
						require.NoError(t, err)
						require.Equal(t, before+1, requests.Load())
					} else {
						require.ErrorContains(t, err, reason)
						require.Equal(t, before, requests.Load(), "rejected policy must not reach the upstream")
					}
				}
				send("")
				latest.ProcurementPolicy = group.ProcurementPolicy.WithRevision(2)
				newMax := "0.025"
				latest.ProcurementPolicy.MaxRate = &newMax
				send("procurement_range")
				gate.procurementPolicy = nil
				send("procurement_range") // Newly activated policies also constrain an already prepared request.
				readErr = errors.New("fixture unavailable")
				send("procurement_policy_unavailable")
				readErr = nil
				latest.ID = 99
				send("procurement_policy_unavailable")
				latest.ID = group.ID
				latest.ProcurementPolicy.Version = 2
				send("procurement_policy_unavailable")
				latest.ProcurementPolicy = group.ProcurementPolicy.Clone()
				send("")
				latest.ProcurementPolicy = &ProcurementPolicy{Version: 2, Revision: 3, Sources: &domain.ProcurementSources{AccountIDs: []int64{}}}
				send("procurement_source")
				latest.ProcurementPolicy.Sources.AccountIDs = []int64{account.ID}
				send("")
				latest.ProcurementPolicy.Sources.AccountIDs = []int64{account.ID + 1}
				send("procurement_source")
				latest.ProcurementPolicy.Sources.AccountIDs = nil
				send("")

				latest.ProcurementPolicy = &ProcurementPolicy{Version: 3, Revision: 4, Sources: &domain.ProcurementSources{}, Buckets: &domain.ProcurementBuckets{Codes: []string{"low"}}}
				latest.ProcurementCatalog = procurementBucketTestCatalog()
				send("")
				higher := .04
				account.RateMultiplier = &higher
				send("procurement_bucket")
				lower := .025
				account.RateMultiplier = &lower
				send("")
				latest.ProcurementCatalog = procurementBucketTestCatalog().WithRevision(2)
				upper := "0.025"
				latest.ProcurementCatalog.Buckets[0].MaxRate = &upper
				send("procurement_bucket")
				latest.ProcurementCatalog = nil
				send("procurement_catalog_unavailable")
				latest.ProcurementCatalog = procurementBucketTestCatalog()
				send("")
				latest.ProcurementCatalog.Buckets = latest.ProcurementCatalog.Buckets[1:]
				send("procurement_catalog_unavailable")
				latest.ProcurementPolicy = procurementSourceGroupTestPolicy()
				latest.ProcurementSources = procurementSourceGroupTestSnapshot(group.ID, []int64{account.ID})
				send("")
				latest.ProcurementSources.AccountIDs = []int64{}
				send("procurement_source") // Same policy revision, new source membership.
				latest.ProcurementSources = nil
				send("procurement_policy_unavailable")
				latest.ProcurementSources = procurementSourceGroupTestSnapshot(group.ID, []int64{account.ID})
				send("")
				latest.ProcurementPolicy = nil
				send("")
				require.Equal(t, 0.5, gate.threshold, "fresh procurement never reprices an in-flight request")
				require.Equal(t, "0.03", *group.ProcurementPolicy.MaxRate)
			})
		}
	}
}

func TestProcurementPolicyPostSlotAndPreview(t *testing.T) {
	group := gatewayProfitTestGroup(9, PlatformOpenAI)
	min, max := "0.02", "0.03"
	group.ProcurementPolicy = &ProcurementPolicy{Version: 1, Revision: 1, MinRate: &min, MaxRate: &max}
	account := gatewayProfitTestAccount(901, PlatformOpenAI, 0.025, group.ID)
	gate := &openAIProfitControlGate{groupID: group.ID, platform: group.Platform, threshold: 0.5,
		procurementPolicy: group.ProcurementPolicy.Clone(), procurementGroup: func(context.Context) (*Group, error) { return group, nil }}
	ctx := context.WithValue(t.Context(), openAIProfitControlGateCtxKey{}, gate)
	group.ProcurementPolicy = group.ProcurementPolicy.WithRevision(2)
	newMin := "0.026"
	group.ProcurementPolicy.MinRate = &newMin
	_, vetoed, reason := profitControlVetoLatest(ctx, &account, nil)
	require.True(t, vetoed)
	require.Equal(t, "procurement_range", reason)
	reports := PreviewProfitAdmission([]ProfitPreviewGroupInput{{Group: group, Accounts: []*Account{&account}, Models: []string{"gpt-fixture"}}}, time.Now())
	require.Equal(t, ProfitPreviewClassRejectedProcurement, reports[0].Verdicts[0].Class)
	require.Zero(t, reports[0].RemainingByModel["gpt-fixture"])
	newMin = "0.02"
	_, vetoed, reason = profitControlVetoLatest(ctx, &account, nil)
	require.False(t, vetoed, reason)
	group.ProcurementPolicy = &ProcurementPolicy{Version: 2, Revision: 3, Sources: &domain.ProcurementSources{AccountIDs: []int64{}}}
	_, vetoed, reason = profitControlVetoLatest(ctx, &account, nil)
	require.True(t, vetoed)
	require.Equal(t, "procurement_source", reason)
	reports = PreviewProfitAdmission([]ProfitPreviewGroupInput{{Group: group, Accounts: []*Account{&account}}}, time.Now())
	require.Equal(t, ProfitPreviewClassRejectedSource, reports[0].Verdicts[0].Class)
	group.ProcurementPolicy.Sources.AccountIDs = []int64{account.ID}
	_, vetoed, reason = profitControlVetoLatest(ctx, &account, nil)
	require.False(t, vetoed, reason)
	group.ProcurementPolicy = &ProcurementPolicy{Version: 3, Revision: 4, Sources: &domain.ProcurementSources{}, Buckets: &domain.ProcurementBuckets{Codes: []string{"next"}}}
	group.ProcurementCatalog = procurementBucketTestCatalog()
	_, vetoed, reason = profitControlVetoLatest(ctx, &account, nil)
	require.True(t, vetoed)
	require.Equal(t, "procurement_bucket", reason)
	group.ProcurementPolicy.Buckets.Codes = []string{"low"}
	_, vetoed, reason = profitControlVetoLatest(ctx, &account, nil)
	require.False(t, vetoed, reason)
	group.ProcurementPolicy = procurementSourceGroupTestPolicy()
	group.ProcurementSources = procurementSourceGroupTestSnapshot(group.ID, []int64{account.ID})
	_, vetoed, reason = profitControlVetoLatest(ctx, &account, nil)
	require.False(t, vetoed, reason)
	group.ProcurementSources.AccountIDs = []int64{}
	_, vetoed, reason = profitControlVetoLatest(ctx, &account, nil)
	require.True(t, vetoed)
	require.Equal(t, "procurement_source", reason)
	group.ProcurementSources = nil
	_, vetoed, reason = profitControlVetoLatest(ctx, &account, nil)
	require.True(t, vetoed)
	require.Equal(t, "procurement_policy_unavailable", reason)
	group.ProcurementSources = procurementSourceGroupTestSnapshot(group.ID, []int64{account.ID})
	_, vetoed, reason = profitControlVetoLatest(ctx, &account, nil)
	require.False(t, vetoed, reason)
	require.Equal(t, .5, gate.threshold)
}

func TestProcurementPolicyObservationsRemainSeparate(t *testing.T) {
	observer := &openAIProfitControlObserver{}
	observer.recordVeto(9, PlatformOpenAI, 0.5, openAIProfitFilterReasonProcurementRange)
	observer.recordVeto(9, PlatformOpenAI, 0.5, openAIProfitFilterReasonProcurementUnavailable)
	observer.recordVeto(9, PlatformOpenAI, 0.5, openAIProfitFilterReasonProcurementSource)
	observer.recordVeto(9, PlatformOpenAI, .5, openAIProfitFilterReasonProcurementBucket)
	observer.recordVeto(9, PlatformOpenAI, .5, openAIProfitFilterReasonProcurementCatalog)
	observer.recordVeto(9, PlatformOpenAI, .5, "procurement_quality_failed")
	observer.recordVeto(9, PlatformOpenAI, .5, "procurement_quality_unavailable")
	observer.recordVeto(9, PlatformOpenAI, .5, "procurement_availability_failed")
	observer.recordVeto(9, PlatformOpenAI, .5, "procurement_availability_unavailable")
	stats := observer.stats(9, PlatformOpenAI)
	require.EqualValues(t, 1, stats.vetoQuality.Load())
	require.EqualValues(t, 1, stats.vetoQualityUnknown.Load())
	require.EqualValues(t, 1, stats.vetoAvailability.Load())
	require.EqualValues(t, 1, stats.vetoAvailabilityUnknown.Load())
	require.EqualValues(t, 1, stats.vetoBucket.Load())
	require.EqualValues(t, 1, stats.vetoCatalog.Load())
	require.EqualValues(t, 1, stats.vetoProcurement.Load())
	require.EqualValues(t, 1, stats.vetoPolicy.Load())
	require.EqualValues(t, 1, stats.vetoSource.Load())
	require.Zero(t, stats.vetoThreshold.Load(), "procurement rejection is not a margin failure")
	require.Zero(t, stats.vetoScope.Load(), "an interval is not model/fast applicability")
	require.Zero(t, stats.vetoUpstreamRate.Load(), "policy storage failure is not a supplier price observation")
}

func TestProcurementPolicySourceGroupsPreviewAndGate(t *testing.T) {
	group := profitControlTestGroup(7, 0, 0)
	group.ProcurementPolicy = procurementSourceGroupTestPolicy()
	account := profitControlTestAccountWithRate(upstreamCostTestOAuthAccount(901), .025)
	for _, tc := range []struct {
		name   string
		source *domain.ProcurementSourceSnapshot
		want   string
	}{
		{"unknown", nil, "procurement_policy_unavailable"}, {"approved", procurementSourceGroupTestSnapshot(7, []int64{901}), ""}, {"removed", procurementSourceGroupTestSnapshot(7, []int64{}), "procurement_source"}, {"wrong product", procurementSourceGroupTestSnapshot(8, []int64{901}), "procurement_policy_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			group.ProcurementSources = tc.source
			gate := (&OpenAIGatewayService{}).resolveOpenAIProfitControlGate(profitControlTestCtx(group), &group.ID)
			ctx := context.WithValue(t.Context(), openAIProfitControlGateCtxKey{}, gate)
			veto, reason := openAIProfitControlVetoReason(ctx, account)
			require.Equal(t, tc.want, reason)
			require.Equal(t, tc.want != "", veto)
			verdict := previewAccountProfitAdmission(account, true, 1, 1, time.Now(), group)
			want := ProfitPreviewClassAdmitted
			if tc.want == "procurement_source" {
				want = ProfitPreviewClassRejectedSource
			}
			if tc.want == "procurement_policy_unavailable" {
				want = ProfitPreviewClassUnknownProcurement
			}
			require.Equal(t, want, verdict.Class)
		})
	}
}

func procurementSourceGroupTestPolicy() *ProcurementPolicy {
	return &ProcurementPolicy{Version: 6, Revision: 5, Sources: &domain.ProcurementSources{}, Buckets: &domain.ProcurementBuckets{}, Quality: "not_required", Availability: "not_required", SourceGroupIDs: []int64{700}}
}
func procurementSourceGroupTestSnapshot(groupID int64, ids []int64) *domain.ProcurementSourceSnapshot {
	return &domain.ProcurementSourceSnapshot{Version: 1, ProductGroupID: groupID, PolicyRevision: 5, GroupIDs: []int64{700}, AccountIDs: ids}
}
