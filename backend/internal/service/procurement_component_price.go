package service

import (
	"context"
	"math/big"
	"reflect"
	"strconv"
	"strings"
	"time"
)

// Inputs are loaded by the original repeatable-read preview transaction. This
// evaluator never reads another SQL snapshot, writes policy, or grants admission.
type ProcurementComponentPriceInput struct {
	Account        *Account
	Request        ProfitPreviewRequestScope
	Product        *Group
	Channel        *Channel
	ModelBilling   ModelBillingConfig
	ProductPreview *ProcurementProductPreview
	EvaluatedAt    time.Time
	ReadStarted    time.Time
}

type ProcurementComponentPriceEvaluator func(context.Context, ProcurementComponentPriceInput) *ProcurementComponentPricePreview

type ProcurementComponentPricePreview struct {
	Version      int                         `json:"version"`
	State        string                      `json:"state"`
	Reason       string                      `json:"reason"`
	Currency     string                      `json:"currency"`
	Unit         string                      `json:"unit"`
	Basis        string                      `json:"basis"`
	BillingModel string                      `json:"billing_model"`
	EvaluatedAt  time.Time                   `json:"evaluated_at"`
	ValidUntil   *time.Time                  `json:"valid_until"`
	Components   []ProcurementComponentPrice `json:"components"`
}

type ProcurementComponentPrice struct {
	Code     string  `json:"code"`
	State    string  `json:"state"`
	Purchase *string `json:"purchase"`
	Sale     *string `json:"sale"`
	Limit    *string `json:"limit"`
}

// ProcurementComponentPrice compares four base-context text components through
// the native billing resolver. Context/cache-duration/media coverage remains a
// separate contract; these figures never enter dispatch or customer billing.
func (s *ChannelService) ProcurementComponentPrice(ctx context.Context, in ProcurementComponentPriceInput) *ProcurementComponentPricePreview {
	out := &ProcurementComponentPricePreview{Version: 1, State: "unknown", Reason: "price_unavailable", Currency: "USD",
		Unit: "per_1m_tokens", Basis: "group_default_base_context", EvaluatedAt: in.EvaluatedAt, Components: []ProcurementComponentPrice{}}
	unknown := func(reason string) *ProcurementComponentPricePreview { out.Reason = reason; return out }
	if in.EvaluatedAt.IsZero() || in.ReadStarted.IsZero() || in.Product == nil || in.Account == nil || in.ProductPreview == nil ||
		in.Account.ID != in.Request.AccountID || in.ProductPreview.GroupID != in.Product.ID || in.ProductPreview.Version < 1 ||
		in.Product.Status != StatusActive || in.Product.Platform != in.Account.Platform || in.Product.Platform == PlatformComposite ||
		in.ProductPreview.State != "constraints_passed" || !billingApplicabilityScopeShapeKnown(in.Request.Scope) || ctx.Err() != nil {
		return unknown("scope_unconfirmed")
	}
	if validateModelBillingConfig(in.ModelBilling) != nil {
		return unknown("billing_configuration_invalid")
	}
	declaration, _, reason := upstreamBillingScopeDeclarationAt(in.Account, in.EvaluatedAt)
	if reason != "" || declaration == nil || declaration.verdict(&in.Request.Scope, in.EvaluatedAt) != "covered" {
		return unknown("supplier_scope_unconfirmed")
	}
	var reference *upstreamBillingPriceReference
	matched := false
	for _, entry := range declaration.Entries {
		if entry.Context != "all" || !entry.matchesScope(&in.Request.Scope) {
			continue
		}
		if matched && !reflect.DeepEqual(reference, entry.PriceReference) {
			return unknown("supplier_reference_conflict")
		}
		reference, matched = entry.PriceReference, true
	}
	if reference == nil {
		return unknown("supplier_reference_missing")
	}
	if reference.Version == 2 {
		return unknown("sale_coverage_unconfirmed")
	}
	if reference.Version != 1 {
		return unknown("supplier_reference_invalid")
	}
	until := in.EvaluatedAt.Add(ProcurementPreviewTTL)
	for _, deadline := range []*time.Time{in.ProductPreview.PriceValidUntil, &declaration.ExpiresAt} {
		if deadline == nil || !deadline.After(in.EvaluatedAt) {
			return unknown("price_expired")
		}
		if deadline.Before(until) {
			until = *deadline
		}
	}
	upstream, reason := profitControlAccountRateAt(in.Account, in.EvaluatedAt)
	if reason != "" || s == nil || s.pricingService == nil {
		return unknown("price_unavailable")
	}
	// Native reload replaces the immutable map. Retain that revision under its
	// read lock without copying the entire catalog once per candidate.
	s.pricingService.mu.RLock()
	frozen := s.pricingService.pricingData
	s.pricingService.mu.RUnlock()
	billing := NewBillingService(nil, &PricingService{pricingData: frozen})
	channels := &ChannelService{}
	var list []Channel
	if in.Channel != nil {
		if !in.Channel.IsActive() || in.Channel.BillingModelSource != "" && in.Channel.BillingModelSource != BillingModelSourceRequested && in.Channel.BillingModelSource != BillingModelSourceChannelMapped && in.Channel.BillingModelSource != BillingModelSourceUpstream && in.Channel.BillingModelSource != BillingModelSourceResponse {
			return unknown("billing_configuration_invalid")
		}
		list = []Channel{*in.Channel.Clone()}
	}
	channels.cache.Store(populateChannelCache(list, map[int64]string{in.Product.ID: in.Product.Platform}))
	ctx = WithResolvedTargetPlatform(ctx, in.Account.Platform)
	mapping := channels.ResolveChannelMapping(ctx, in.Product.ID, in.Request.PublicModel)
	model := in.Request.Scope.Model
	switch mapping.BillingModelSource {
	case BillingModelSourceRequested:
		model = in.Request.PublicModel
	case BillingModelSourceChannelMapped:
		model = mapping.MappedModel
	case BillingModelSourceResponse:
		return unknown("response_billing_unconfirmed")
	}
	if model == "" || in.Account.HasManagedOpenAIConnections() || in.Account.AuthConnectionID != "" {
		return unknown("scope_unconfirmed")
	}
	out.BillingModel = model
	resolver := NewModelPricingResolver(channels, billing)
	resolved := resolver.Resolve(ctx, PricingInput{Model: model, GroupID: &in.Product.ID, Group: in.Product})
	if resolved == nil || resolved.BasePricing == nil || resolved.Mode != "" && resolved.Mode != BillingModeToken {
		return unknown("token_billing_unconfirmed")
	}
	if resolved.Source != PricingSourceGroup && resolved.Source != PricingSourceChannel && frozen[strings.ToLower(model)] == nil {
		return unknown("catalog_not_exact")
	}
	original, _ := billing.getModelPricingAt(model, in.EvaluatedAt)
	if catalog := frozen[strings.ToLower(model)]; catalog != nil && (catalog.TokenPricingAbsent || catalog.Mode != "chat" || procurementCatalogProvider(in.Account.Platform) == "" || strings.ToLower(catalog.LiteLLMProvider) != procurementCatalogProvider(in.Account.Platform)) {
		return unknown("scope_unconfirmed")
	}
	if resolved.Source == PricingSourceLiteLLM && isDeepSeekModel(model) {
		// The native catalog billing policy changes at UTC hour/weekend bounds,
		// even without a configured channel or product peak schedule.
		if boundary := procurementPriceMinuteDeadline(in.EvaluatedAt, time.UTC); boundary.Before(until) {
			until = boundary
		}
	}
	if resolved.Source == PricingSourceChannel && resolved.channelPricing != nil && resolved.channelPricing.TimePricing != nil && len(resolved.channelPricing.TimePricing.Periods) > 0 {
		schedule := resolved.channelPricing.TimePricing
		if validateChannelTimePricing(schedule) != nil {
			return unknown("billing_configuration_invalid")
		}
		location, _ := loadChannelTimePricingLocation(schedule.Timezone)
		if boundary := procurementPriceMinuteDeadline(in.EvaluatedAt, location); boundary.Before(until) {
			until = boundary
		}
		periods, _ := parseChannelTimePeriods(schedule.Periods)
		local := in.EvaluatedAt.In(location)
		second := local.Hour()*3600 + local.Minute()*60 + local.Second()
		for _, period := range periods {
			for _, bound := range []int{period.start, period.end} {
				if bound > second {
					boundary := in.EvaluatedAt.Add(time.Duration(bound-second)*time.Second - time.Duration(local.Nanosecond()))
					if boundary.Before(until) {
						until = boundary
					}
				}
			}
		}
	}
	margin := 1 - (in.Product.ProfitMinMargin + in.Product.ProfitSafetyBuffer)
	if !newAPIFinite(margin) || margin <= 0 || margin > 1 || !newAPIFinite(in.ProductPreview.DefaultD) || in.ProductPreview.DefaultD < 0 {
		return unknown("billing_configuration_invalid")
	}
	saleTier := in.Request.Scope.ServiceTier
	// Match RecordUsage: Free Fast keeps Priority on the physical supplier
	// request, but charges this product at Standard. Never change the scope
	// used above to confirm the supplier's procurement declaration.
	if groupBillsOpenAIFastAtStandard(&APIKey{Group: in.Product}, in.Account, saleTier) {
		saleTier = ""
	}
	out.State, out.Reason = "pass", "base_components_covered"
	for _, field := range procurementTextPriceComponents {
		row := ProcurementComponentPrice{Code: field.code, State: "unknown"}
		cost, err := billing.CalculateTokenCostForRequest(TokenCostRequest{Ctx: ctx, Model: model, Group: in.Product,
			Tokens: field.tokens, RateMultiplier: in.ProductPreview.DefaultD, PricingAt: in.EvaluatedAt, ServiceTier: saleTier,
			ReasoningEffort: in.Request.Scope.ReasoningEffort, Resolver: resolver, Resolved: resolved})
		contextTokens := field.tokens.InputTokens + field.tokens.CacheReadTokens + field.tokens.CacheCreationTokens
		if !resolved.longContextPricingEnabled {
			contextTokens = 1 // Native calculateTokenCost selects the first tier when disabled.
		}
		selected := resolver.GetIntervalPricing(resolved, contextTokens)
		selected = billing.applyModelSpecificPricingPolicyEx(model, selected, resolved.Source == PricingSourceLiteLLM, in.EvaluatedAt)
		declared := field.declared(frozen[strings.ToLower(model)], original, resolved, selected, model, saleTier, contextTokens)
		if err == nil && cost != nil && newAPIFinite(cost.ActualCost) && cost.ActualCost >= 0 && declared {
			applyModelBillingMultiplier(cost, in.ModelBilling, model, &in.Product.ID)
			if newAPIFinite(cost.ActualCost) {
				row.Sale = procurementDecimalProduct(strconv.FormatFloat(cost.ActualCost, 'f', -1, 64), "1000000")
				if row.Sale != nil {
					row.Limit = procurementDecimalProduct(*row.Sale, strconv.FormatFloat(margin, 'f', -1, 64))
				}
			}
		}
		if price, ok := reference.Components[field.code]; ok {
			row.Purchase = procurementDecimalProduct(price, strconv.FormatFloat(upstream, 'f', -1, 64))
		}
		if row.Purchase != nil && row.Limit != nil {
			purchase, _ := new(big.Rat).SetString(*row.Purchase)
			limit, _ := new(big.Rat).SetString(*row.Limit)
			row.State = "pass"
			if purchase.Cmp(limit) > 0 {
				row.State = "fail"
			}
		}
		if row.State == "fail" {
			out.State, out.Reason = "fail", "component_exceeds_limit"
		} else if row.State == "unknown" && out.State == "pass" {
			out.State, out.Reason = "unknown", "components_unconfirmed"
		}
		out.Components = append(out.Components, row)
	}
	if elapsed := time.Since(in.ReadStarted); elapsed < 0 || !in.EvaluatedAt.Add(elapsed).Before(until) || ctx.Err() != nil {
		out.State, out.Reason, out.Components = "unknown", "price_expired", []ProcurementComponentPrice{}
		return out
	}
	out.ValidUntil = &until
	return out
}

// Both administrator price projections use the same four native text inputs.
// These descriptors carry provenance only; billing remains the sole calculator.
type procurementTextPriceComponent struct {
	code, catalogKey string
	tokens           UsageTokens
}

var procurementTextPriceComponents = [...]procurementTextPriceComponent{
	{"input", "input_cost_per_token", UsageTokens{InputTokens: 1}},
	{"output", "output_cost_per_token", UsageTokens{OutputTokens: 1}},
	{"cache_read", "cache_read_input_token_cost", UsageTokens{CacheReadTokens: 1}},
	{"cache_write", "cache_creation_input_token_cost", UsageTokens{CacheCreationTokens: 1}},
}

func (f procurementTextPriceComponent) nativePrices(p *ModelPricing) (float64, float64) {
	if p != nil {
		switch f.code {
		case "input":
			return p.InputPricePerToken, p.InputPricePerTokenPriority
		case "output":
			return p.OutputPricePerToken, p.OutputPricePerTokenPriority
		case "cache_read":
			return p.CacheReadPricePerToken, p.CacheReadPricePerTokenPriority
		case "cache_write":
			return p.CacheCreationPricePerToken, p.CacheCreationPricePerTokenPriority
		}
	}
	return 0, 0
}

func (f procurementTextPriceComponent) catalogPrices(p *LiteLLMModelPricing) (float64, float64) {
	if p != nil {
		switch f.code {
		case "input":
			return p.InputCostPerToken, p.InputCostPerTokenPriority
		case "output":
			return p.OutputCostPerToken, p.OutputCostPerTokenPriority
		case "cache_read":
			return p.CacheReadInputTokenCost, p.CacheReadInputTokenCostPriority
		case "cache_write":
			return p.CacheCreationInputTokenCost, p.CacheCreationInputTokenCostPriority
		}
	}
	return 0, 0
}

func (f procurementTextPriceComponent) declared(catalog *LiteLLMModelPricing, original *ModelPricing, resolved *ResolvedPricing, selected *ModelPricing, model, tier string, contextTokens int) bool {
	if selected == nil {
		return false
	}
	standard, priority := false, false
	fixedFastRatio := openAIModelFastPricingRatio(normalizeKnownOpenAICodexModel(model)) > 0
	if catalog != nil {
		standard, priority = catalog.DeclaredTokenPrices[f.catalogKey], catalog.DeclaredTokenPrices[f.catalogKey+"_priority"]
		rawStandard, rawPriority := f.catalogPrices(catalog)
		nativeStandard, nativePriority := f.nativePrices(original)
		// Native model policies can derive tier prices from Standard, and
		// implicit cache writes from input. Missing/ambiguous dependencies do
		// not acquire provenance just because the derived value is nonzero.
		if f.code == "cache_write" && original != nil && !original.CacheCreationPriceExplicit {
			if rawStandard <= 0 && nativeStandard > 0 {
				standard = standard && catalog.DeclaredTokenPrices["input_cost_per_token"]
			}
			if rawPriority <= 0 && nativePriority > 0 && !fixedFastRatio {
				priority = priority && catalog.DeclaredTokenPrices["input_cost_per_token_priority"] && catalog.DeclaredTokenPrices["input_cost_per_token"]
			}
		}
		if nativePriority > 0 && nativePriority != rawPriority {
			priority = priority && standard
		}
	}
	apply := func(before *ModelPricing, override *float64) {
		if override == nil {
			return
		}
		base, fast := f.nativePrices(before)
		// The native absolute override preserves the previous tier/base
		// ratio. Its new Standard price alone cannot certify that ratio.
		priority = standard && priority && base > 0 && fast > 0
		standard = true
	}
	if resolved != nil {
		if p := resolved.channelPricing; p != nil {
			apply(original, map[string]*float64{"input": p.InputPrice, "output": p.OutputPrice, "cache_read": p.CacheReadPrice, "cache_write": p.CacheWritePrice}[f.code])
		}
		if p := FindMatchingInterval(resolved.Intervals, contextTokens); p != nil {
			apply(resolved.BasePricing, map[string]*float64{"input": p.InputPrice, "output": p.OutputPrice, "cache_read": p.CacheReadPrice, "cache_write": p.CacheWritePrice}[f.code])
		}
	}
	selectedStandard, selectedPriority := f.nativePrices(selected)
	if usePriorityServiceTierPricing(tier, selected) && selectedPriority > 0 {
		// Native model policy can replace the inherited ratio altogether.
		// Reuse its exact model selector, not a second price/ratio table.
		if fixedFastRatio && selectedStandard > 0 {
			return standard
		}
		return priority
	}
	return standard
}

// Decimal inputs have finite decimal denominators; retain their exact product,
// including sub-cent values, without a floating epsilon or rounded zero.
func procurementDecimalProduct(left, right string) *string {
	parse := func(value string) (*big.Int, int, bool) {
		parts := strings.Split(value, ".")
		if len(parts) > 2 || strings.HasPrefix(value, "-") {
			return nil, 0, false
		}
		digits, scale := parts[0], 0
		if len(parts) == 2 {
			digits += parts[1]
			scale = len(parts[1])
		}
		integer, ok := new(big.Int).SetString(digits, 10)
		return integer, scale, ok
	}
	a, aScale, ok := parse(left)
	if !ok {
		return nil
	}
	b, bScale, ok := parse(right)
	if !ok {
		return nil
	}
	digits, scale := a.Mul(a, b).String(), aScale+bScale
	if scale > 0 {
		if len(digits) <= scale {
			digits = strings.Repeat("0", scale-len(digits)+1) + digits
		}
		digits = digits[:len(digits)-scale] + "." + digits[len(digits)-scale:]
		digits = strings.TrimRight(strings.TrimRight(digits, "0"), ".")
	}
	return &digits
}
