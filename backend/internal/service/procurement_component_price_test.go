package service

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func procurementComponentPriceFixture(t *testing.T) (*ChannelService, ProcurementComponentPriceInput) {
	t.Helper()
	s, _ := procurementSourcePricingFixture(t, `{"gpt-fixture":{"litellm_provider":"openai","mode":"chat","input_cost_per_token":0.000002,"output_cost_per_token":0.00001,"cache_read_input_token_cost":0,"cache_creation_input_token_cost":0.0000025,"input_cost_per_token_priority":0.000004,"output_cost_per_token_priority":0.00002,"cache_read_input_token_cost_priority":0,"cache_creation_input_token_cost_priority":0.000005}}`)
	_, account, _, at := procurementEvidenceFixture(t)
	rate := .25
	account.RateMultiplier = &rate
	account.Extra[UpstreamBillingRateSyncEnabledExtraKey] = true
	account.Extra[UpstreamBillingProbeEnabledExtraKey] = true
	snapshot := decodeUpstreamBillingProbeSnapshot(account.Extra)
	// Use the original fixed-group confirmation path, rather than synthesizing
	// a second price or binding contract for this evaluator.
	account.Credentials = map[string]any{"api_key": "fixture-key", "base_url": "https://fixture.example/v1", "header_override_enabled": true, "header_overrides": map[string]any{"X-Sub2API-Group-ID": "42"}}
	snapshot.Data = map[string]any{"object": "sub2api.key_billing", "schema_version": 1, "billing_scope": "token", "selected_group_id": "42", "resolved_rate_multiplier": rate, "peak_rate_enabled": false, "observed_at": snapshot.ReceivedAt.Format(time.RFC3339Nano)}
	entry := billingApplicabilityEntry("responses_http", "unspecified", true)
	entry["price_reference"] = json.RawMessage(priceReferenceFixture)
	snapshot.Data[upstreamBillingApplicabilityKey] = billingApplicabilityFixture(*snapshot.ReceivedAt, entry)
	account.Extra[UpstreamBillingProbeExtraKey] = snapshot
	group := &Group{ID: 7, Platform: PlatformOpenAI, Status: StatusActive, RateMultiplier: .5, ProfitControlEnabled: true, ProfitMinMargin: .1, ProfitSafetyBuffer: .1}
	return s, ProcurementComponentPriceInput{Account: account, Product: group,
		Request:        ProfitPreviewRequestScope{AccountID: account.ID, PublicModel: "gpt-fixture", Scope: AvailabilityRequestScope{Version: 2, Model: "gpt-fixture", Protocol: "responses_http", ServiceTier: "unspecified", ReasoningEffort: "unspecified", Capability: "text"}},
		ProductPreview: &ProcurementProductPreview{Version: 1, GroupID: group.ID, State: "constraints_passed", DefaultD: .5, PriceValidUntil: probeTimePtr(at.Add(20 * time.Second))}, EvaluatedAt: at, ReadStarted: time.Now()}
}

func TestProcurementComponentPriceUsesNativeBillingAndExactLimits(t *testing.T) {
	for _, mode := range []string{"catalog", "group", "channel", "zero", "missing", "over", "precision", "equal", "priority", "effort", "surcharge", "time", "provider", "expired", "invalid", "conflict", "response", "per-request", "catalog-missing", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			s, in := procurementComponentPriceFixture(t)
			price := 4e-6
			config := ChannelModelPricing{Models: []string{"gpt-fixture"}, Platform: PlatformOpenAI, InputPrice: &price}
			snapshot := decodeUpstreamBillingProbeSnapshot(in.Account.Extra)
			entry := snapshot.Data[upstreamBillingApplicabilityKey].(map[string]any)["entries"].([]any)[0].(map[string]any)
			ctx := t.Context()
			want := "pass"
			switch mode {
			case "group":
				in.Product.ModelPricing = []ChannelModelPricing{config}
			case "channel":
				in.Channel = &Channel{ID: 2, Status: StatusActive, GroupIDs: []int64{7}, ModelPricing: []ChannelModelPricing{config}}
			case "zero":
				entry["price_reference"] = json.RawMessage(strings.Replace(priceReferenceFixture, `"2.000"`, `"0"`, 1))
				price = 0
				in.Product.ModelPricing = []ChannelModelPricing{config}
			case "missing":
				entry["price_reference"] = json.RawMessage(strings.Replace(priceReferenceFixture, `,"cache_write":"2.5"`, "", 1))
				want = "unknown"
			case "over", "precision":
				entry["price_reference"] = json.RawMessage(strings.Replace(priceReferenceFixture, `"2.000"`, `"3.200000000001"`, 1))
				want = "fail"
			case "equal":
				entry["price_reference"] = json.RawMessage(strings.Replace(priceReferenceFixture, `"2.000"`, `"3.2"`, 1))
			case "provider":
				s.pricingService.pricingData["gpt-fixture"].LiteLLMProvider = "anthropic"
				want = "unknown"
			case "priority":
				entry["service_tier"] = "priority"
				in.Request.Scope.ServiceTier = "priority"
			case "effort":
				entry["reasoning_effort"] = "high"
				in.Request.Scope.ReasoningEffort = "high"
				config.ReasoningEffortMultipliers = map[string]float64{"high": 2}
				in.Product.ModelPricing = []ChannelModelPricing{config}
			case "surcharge":
				in.ModelBilling = ModelBillingConfig{Enabled: true, Rules: []ModelBillingRule{{Model: "gpt-fixture", Multiplier: 2, GroupIDs: []int64{7}}}}
			case "time":
				in.EvaluatedAt = in.EvaluatedAt.Truncate(time.Minute).Add(10 * time.Second)
				in.ProductPreview.PriceValidUntil = probeTimePtr(in.EvaluatedAt.Add(30 * time.Second))
				start := in.EvaluatedAt.Add(-10 * time.Second).Format("15:04:05")
				end := in.EvaluatedAt.Add(10 * time.Second).Format("15:04:05")
				config.TimePricing = &ChannelTimePricing{Timezone: "UTC", Periods: []ChannelTimePricingPeriod{{StartTime: start, EndTime: end, Multiplier: 2}}}
				in.Channel = &Channel{ID: 2, Status: StatusActive, GroupIDs: []int64{7}, ModelPricing: []ChannelModelPricing{config}}
			case "expired":
				in.ReadStarted = time.Now().Add(-time.Minute)
				want = "unknown"
			case "invalid":
				entry["price_reference"] = nil
				want = "unknown"
			case "conflict":
				other := billingApplicabilityEntry("responses_http", "unspecified", true)
				snapshot.Data[upstreamBillingApplicabilityKey].(map[string]any)["entries"] = []map[string]any{entry, other}
				want = "unknown"
			case "response":
				in.Channel = &Channel{ID: 2, Status: StatusActive, GroupIDs: []int64{7}, BillingModelSource: BillingModelSourceResponse}
				want = "unknown"
			case "per-request":
				config.BillingMode = BillingModePerRequest
				in.Product.ModelPricing = []ChannelModelPricing{config}
				want = "unknown"
			case "catalog-missing":
				delete(s.pricingService.pricingData["gpt-fixture"].DeclaredTokenPrices, "cache_read_input_token_cost")
				want = "unknown"
			case "cancel":
				var cancel func()
				ctx, cancel = context.WithCancel(ctx)
				cancel()
				want = "unknown"
			}
			in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
			before, err := json.Marshal(in.Account)
			require.NoError(t, err)
			result := s.ProcurementComponentPrice(ctx, in)
			require.Equal(t, want, result.State, "%+v", result)
			after, err := json.Marshal(in.Account)
			require.NoError(t, err)
			require.Equal(t, before, after)
			if len(result.Components) == 0 {
				require.Nil(t, result.ValidUntil)
				return
			}
			require.Len(t, result.Components, 4)
			require.NotNil(t, result.ValidUntil)
			if mode == "catalog" {
				require.Equal(t, "0.5", *result.Components[0].Purchase)
				require.Equal(t, "1", *result.Components[0].Sale)
				require.Equal(t, "0.8", *result.Components[0].Limit)
			}
			if mode == "group" || mode == "channel" || mode == "priority" || mode == "surcharge" {
				require.Equal(t, "2", *result.Components[0].Sale)
			}
			if mode == "effort" {
				require.Equal(t, "4", *result.Components[0].Sale)
			}
			if mode == "time" {
				require.Equal(t, "4", *result.Components[0].Sale)
				require.Equal(t, in.EvaluatedAt.Add(10*time.Second), *result.ValidUntil)
			}
			if mode == "zero" {
				require.Equal(t, "0", *result.Components[0].Sale)
				require.Equal(t, "0", *result.Components[0].Purchase)
			}
			if mode == "missing" {
				require.Nil(t, result.Components[3].Purchase)
			}
			if mode == "catalog-missing" {
				require.Nil(t, result.Components[2].Sale)
			}
		})
	}
}

func TestProcurementComponentDecimalProductPreservesSmallValues(t *testing.T) {
	for _, tc := range []struct{ a, b, want string }{{"0", "100", "0"}, {"2.5", "0.25", "0.625"}, {"0.000000000001", "0.000000000001", "0.000000000000000000000001"}} {
		require.Equal(t, tc.want, *procurementDecimalProduct(tc.a, tc.b))
	}
	require.Nil(t, procurementDecimalProduct("-1", "2"))
	require.Equal(t, "2", decodeUpstreamBillingPriceReference(gjson.Parse(priceReferenceFixture)).Components["input"])
}

func TestProcurementComponentSummaryIncludesRejectionUnknownAndExpiry(t *testing.T) {
	for _, state := range []string{"pass", "fail", "unknown", "expired"} {
		t.Run(state, func(t *testing.T) {
			s, in := procurementComponentPriceFixture(t)
			result := s.ProcurementComponentPrice(t.Context(), in)
			result.State = state
			result.Reason = map[string]string{"pass": "base_components_covered", "fail": "component_exceeds_limit", "unknown": "components_unconfirmed"}[state]
			if state == "expired" {
				result.ValidUntil = probeTimePtr(in.EvaluatedAt)
			}
			product := in.ProductPreview
			product.ComponentPrice = result
			product.AccountControls = &ProcurementAccountControlsPreview{Version: 1, State: "pass", Reason: "account_controls_passed", EvaluatedAt: in.EvaluatedAt, ValidUntil: in.ProductPreview.PriceValidUntil}
			product.AssessEvidence(nil, nil, nil, in.EvaluatedAt)
			gates := product.EvaluatedGates
			require.Equal(t, 5, gates.Version)
			require.Len(t, gates.Gates, 3)
			want := state
			if state == "expired" {
				want = "unknown"
			}
			require.Equal(t, want, gates.State)
			require.Equal(t, "component_price", gates.Gates[2].Key)
			if want != "pass" {
				require.Equal(t, "component_price_"+map[string]string{"fail": "failed", "unknown": "unavailable"}[want], gates.Reason)
			}
			product.AccountControls.State, product.AccountControls.Reason = "fail", "scheduling_disabled"
			product.AssessEvidence(nil, nil, nil, in.EvaluatedAt)
			require.Equal(t, "fail", product.EvaluatedGates.State)
			require.Equal(t, "account_controls_failed", product.EvaluatedGates.Reason, "the first known failure still wins")
		})
	}
}

func TestProcurementComponentCatalogReloadCannotMixRows(t *testing.T) {
	s, in := procurementComponentPriceFixture(t)
	one := s.pricingService.pricingData
	two, err := s.pricingService.parsePricingData([]byte(`{"gpt-fixture":{"litellm_provider":"openai","mode":"chat","input_cost_per_token":0.000004,"output_cost_per_token":0.00002,"cache_read_input_token_cost":0,"cache_creation_input_token_cost":0.000005}}`))
	require.NoError(t, err)
	var wait sync.WaitGroup
	wait.Add(1)
	go func() {
		defer wait.Done()
		for i := 0; i < 100; i++ {
			s.pricingService.mu.Lock()
			if i%2 == 0 {
				s.pricingService.pricingData = one
			} else {
				s.pricingService.pricingData = two
			}
			s.pricingService.mu.Unlock()
		}
	}()
	for i := 0; i < 100; i++ {
		result := s.ProcurementComponentPrice(t.Context(), in)
		require.Equal(t, "pass", result.State)
		input, err := strconv.ParseFloat(*result.Components[0].Sale, 64)
		require.NoError(t, err)
		output, err := strconv.ParseFloat(*result.Components[1].Sale, 64)
		require.NoError(t, err)
		require.Equal(t, input*5, output)
	}
	wait.Wait()
}

func TestProcurementComponentNativeModelPeakDeadline(t *testing.T) {
	for _, peak := range []bool{false, true} {
		s, in := procurementComponentPriceFixture(t)
		at := time.Date(2026, time.November, 30, 0, 59, 50, 0, time.UTC)
		if peak {
			at = at.Add(10 * time.Second)
		}
		in.EvaluatedAt = at
		in.Product.Platform, in.Account.Platform = PlatformDeepseek, PlatformDeepseek
		in.Request.PublicModel, in.Request.Scope.Model = "deepseek-v4-pro", "deepseek-v4-pro"
		in.ProductPreview.PriceValidUntil = probeTimePtr(at.Add(ProcurementPreviewTTL))
		catalog := s.pricingService.pricingData["gpt-fixture"]
		catalog.LiteLLMProvider = "deepseek"
		s.pricingService.pricingData = map[string]*LiteLLMModelPricing{"deepseek-v4-pro": catalog}
		snapshot := decodeUpstreamBillingProbeSnapshot(in.Account.Extra)
		observed, until := at.Add(-time.Minute), at.Add(time.Hour)
		snapshot.LastAttemptAt, snapshot.ReceivedAt, snapshot.FreshUntil = observed, &observed, &until
		snapshot.Data["observed_at"] = observed.Format(time.RFC3339Nano)
		entry := billingApplicabilityEntry("responses_http", "unspecified", true)
		entry["model"] = "deepseek-v4-pro"
		entry["price_reference"] = json.RawMessage(strings.Replace(priceReferenceFixture, `"output":"10"`, `"output":"0.1"`, 1))
		snapshot.Data[upstreamBillingApplicabilityKey] = billingApplicabilityFixture(observed, entry)
		in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
		result := s.ProcurementComponentPrice(t.Context(), in)
		if peak {
			require.Equal(t, "pass", result.State)
			require.Equal(t, "0.66", *result.Components[0].Sale)
			require.Equal(t, at.Add(ProcurementPreviewTTL), *result.ValidUntil)
		} else {
			require.Equal(t, "fail", result.State)
			require.Equal(t, "0.33", *result.Components[0].Sale)
			require.Equal(t, at.Add(10*time.Second), *result.ValidUntil)
		}
	}
}
