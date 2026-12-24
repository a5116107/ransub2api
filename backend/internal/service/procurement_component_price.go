package service

import (
	"context"
	"math/big"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Preview inputs come from the original repeatable-read transaction. Terminal
// inputs come from the existing send guard. Calculation never reads SQL or
// writes policy; callers own the admission decision and evidence lifetime.
type ProcurementComponentPriceInput struct {
	Account        *Account
	Request        ProfitPreviewRequestScope
	Product        *Group
	Channel        *Channel
	ModelBilling   ModelBillingConfig
	ProductPreview *ProcurementProductPreview
	EvaluatedAt    time.Time
	PricingAt      time.Time // zero keeps administrative preview's single instant
	ReadStarted    time.Time
	// Nil keeps the administrative quote's named-tier scope. Terminal checks
	// additionally cover the native bill's possible response-tier settlements.
	settlementTiers []string
	// Only the terminal evaluator supplies the rewrite actually applied to this
	// request. Administrative previews have no key snapshot and cannot infer it
	// from either caller context or the key's current editable configuration.
	apiKeyMappedModel string
	// A WS turn can have an HTTP supplier declaration. Only the terminal
	// evaluator identifies this case; ordinary HTTP previews keep HTTP pricing.
	wsHTTPBridge bool
}

type ProcurementComponentPriceEvaluator func(context.Context, ProcurementComponentPriceInput) *ProcurementComponentPricePreview

// Use the original evaluator and native channel cache; no new pricing store,
// quote worker or supplier call belongs in the terminal guard.
func procurementTextCostEvaluator(channels *ChannelService, billingGroup *Group, downstream float64, pricingAt time.Time, margin, buffer float64) func(context.Context, *Account, *AvailabilityRequestScope) *ProcurementComponentPricePreview {
	if channels == nil || channels.pricingService == nil || billingGroup == nil || pricingAt.IsZero() {
		return nil
	}
	group := *billingGroup
	group.ModelPricing = slices.Clone(billingGroup.ModelPricing)
	for i := range group.ModelPricing {
		group.ModelPricing[i] = group.ModelPricing[i].Clone()
	}
	group.ProfitMinMargin, group.ProfitSafetyBuffer = margin, buffer
	return func(ctx context.Context, account *Account, scope *AvailabilityRequestScope) *ProcurementComponentPricePreview {
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		public, known := RequestedPublicModelFromContext(ctx)
		appliedKeyModel := APIKeyMappedModelFromContext(ctx)
		appliedMapping, captured := ctx.Value(gatewayChannelMappingKey{}).(ChannelMappingResult)
		nativeMessages := account != nil && account.Platform == PlatformAnthropic && scope != nil && scope.Protocol == "messages_http"
		nativeGemini := account != nil && account.Platform == PlatformGemini && scope != nil && scope.Protocol == "gemini_http"
		// Unmapped native Responses has no alias in the key/composite middleware.
		// Only use the authenticated product selection with its captured mapping;
		// the wire model alone (including a WS bridge) is not a selling price.
		nativeResponses := group.Platform == PlatformOpenAI && account != nil && account.Platform == PlatformOpenAI &&
			scope != nil && scope.Protocol == "responses_http" && captured && openAIClientTransportFromContext(ctx) == OpenAIClientTransportHTTP
		if (nativeMessages || nativeGemini || nativeResponses) && !known && appliedKeyModel == "" {
			if selection, valid := requestGatewaySelection(ctx, &group.ID, account.Platform); valid && selection.model == selection.publicModel {
				public, known = selection.publicModel, true
			}
		}
		// Different model-selection/response pricing contracts require their own
		// final billing descriptor. Do not infer it from a display alias.
		if !known {
			return nil
		}
		routeModel := public
		if appliedKeyModel != "" {
			routeModel = appliedKeyModel
		}
		lookup, err := channels.lookupGroupChannel(ctx, group.ID)
		if err != nil {
			return nil
		}
		// Mapping and sales card must come from the same immutable cache
		// revision, rather than two independent reads around a cache reload.
		var channel *Channel
		mapping := ChannelMappingResult{MappedModel: routeModel}
		if lookup != nil {
			channel = lookup.channel.Clone()
			mapping = resolveMapping(lookup, group.ID, routeModel)
		}
		if channel != nil && channel.BillingModelSource == BillingModelSourceResponse {
			return nil
		}
		if captured && appliedMapping != mapping || appliedKeyModel != "" && appliedKeyModel != public && !captured {
			return nil // Never replace an admitted request's billing source with a newer cache value.
		}
		if !procurementTextCostScopeSupported(&group, account, public, appliedKeyModel, scope, mapping) {
			return nil
		}
		mappedModels := procurementTextModelMapped(public, appliedKeyModel, scope.Model, mapping)
		// Candidate scope describes the incoming frame; the send guard replaces
		// it with the actual transport. Neither can stand in for the other.
		bridge := false
		if mappedModels {
			nativeHTTP, ingressKnown := ctx.Value(procurementPhysicalHTTPKey{}).(bool)
			wsIngress := !nativeHTTP
			if !ingressKnown {
				candidate, _ := ctx.Value(upstreamBillingCandidateKey{}).(upstreamBillingCandidate)
				wsIngress = candidate.scope != nil && candidate.scope.Protocol == "responses_ws_v2"
			}
			bridge = wsIngress && scope.Protocol != "responses_ws_v2"
			if bridge && (scope.Protocol != "responses_http" || scope.Capability != "text" || account.Platform != PlatformOpenAI ||
				account.ResolveOpenAIResponsesWebSocketV2Mode(OpenAIWSIngressModeOff) != OpenAIWSIngressModeHTTPBridge || account.IsOpenAIPassthroughEnabled()) {
				return nil // Dynamic conversions do not prove a fixed HTTP bridge contract.
			}
			if bridge || scope.Protocol == "responses_ws_v2" {
				billingKnown, _ := ctx.Value(openAIWSTurnBillingSourceCtxKey{}).(bool)
				if !captured || !billingKnown {
					return nil // HTTP or connection-only metadata cannot attest to a mapped WS turn.
				}
			}
		}
		started := time.Now()
		at := started
		until := at.Add(ProcurementPreviewTTL)
		projection := &ProcurementProductPreview{Version: 1, GroupID: group.ID, State: "constraints_passed", PriceBasis: "group_default", DefaultD: downstream, PriceValidUntil: &until}
		// Do not count optional model surcharges as guaranteed income. Their
		// original validator permits only multipliers >= 1; zero config here
		// means no surcharge, not a zero sales price.
		return channels.ProcurementComponentPrice(ctx, ProcurementComponentPriceInput{Account: account, Product: &group, Channel: channel,
			Request: ProfitPreviewRequestScope{AccountID: account.ID, PublicModel: public, Scope: *scope}, ProductPreview: projection,
			EvaluatedAt: at, PricingAt: pricingAt, ReadStarted: started,
			settlementTiers: procurementTextSettlementTiers(&group, account, *scope), apiKeyMappedModel: appliedKeyModel, wsHTTPBridge: bridge})
	}
}

func procurementTextModelMapped(public, key, wire string, mapping ChannelMappingResult) bool {
	return mapping.Mapped || public != wire || key != "" && key != public
}

// Administrative quotes and terminal admission share the same mapping rules.
// A price never replaces the turn and physical wire checks or grants membership.
func procurementTextCostScopeSupported(group *Group, account *Account, public, appliedKeyModel string, scope *AvailabilityRequestScope, mapping ChannelMappingResult) bool {
	if group == nil || account == nil || scope == nil || public == "" || account.Type != AccountTypeAPIKey ||
		group.Platform != account.Platform && group.Platform != PlatformComposite {
		return false
	}
	forwardModel := public
	if appliedKeyModel != "" && appliedKeyModel != public {
		nativeText := account.Platform == PlatformOpenAI && (scope.Protocol == "responses_http" || scope.Protocol == "chat_http" || scope.Protocol == "responses_ws_v2") ||
			account.Platform == PlatformAnthropic && scope.Protocol == "messages_http"
		if !nativeText || scope.Capability != "text" || account.ParentAccountID != nil || account.gatewayProtocolSource != nil {
			return false
		}
		forwardModel = appliedKeyModel
	}
	if mapping.Mapped {
		if mapping.ChannelID <= 0 || mapping.MappedModel == "" {
			return false
		}
		forwardModel = mapping.MappedModel
	}
	accountMapped := forwardModel != scope.Model
	ws := scope.Protocol == "responses_ws_v2"
	wsMapped := ws && procurementTextModelMapped(public, appliedKeyModel, scope.Model, mapping)
	if (accountMapped || wsMapped) &&
		(scope.Capability != "text" || account.ParentAccountID != nil || account.gatewayProtocolSource != nil) {
		return false
	}
	// ctx_pool applies account mapping after the channel. WS passthrough does
	// not, and the separate HTTP passthrough flag changes the shared resolver.
	// A missing account mode must not inherit a guessed server default.
	if ws && accountMapped && (account.ResolveOpenAIResponsesWebSocketV2Mode(OpenAIWSIngressModeOff) != OpenAIWSIngressModeCtxPool ||
		account.IsOpenAIPassthroughEnabled()) {
		return false
	}
	// Forward applies the channel mapping before the account mapping. A rule on
	// the shadowed public alias is irrelevant; any second change must match the
	// confirmed physical scope instead of borrowing the channel target's quote.
	if account.Platform == PlatformAnthropic && scope.Protocol == "messages_http" || account.Platform == PlatformGemini && scope.Protocol == "gemini_http" {
		return account.GetMappedModel(forwardModel) == scope.Model && account.ParentAccountID == nil && account.gatewayProtocolSource == nil &&
			(account.Platform != PlatformAnthropic || !account.IsAnthropicMimicClaudeCodeDeductTokensEnabled()) && billingApplicabilityScopeShapeKnown(*scope)
	}
	if account.Platform != PlatformOpenAI || !slices.Contains([]string{"responses_http", "chat_http", "responses_ws_v2"}, scope.Protocol) {
		return false
	}
	billed, wire := resolveOpenAIForwardMappedModels(account, forwardModel, false)
	return billed == scope.Model && wire == scope.Model
}

// Delayed billing may read a different response-tier/relay setting from
// candidate admission. Cover every native response-tier setting, not just its
// current rank: custom Fast/Flex prices may invert that rank. This private
// copy never changes account flags or customer billing. Required management
// previews and terminal admission consume this same conservative scope.
func procurementTextSettlementTiers(group *Group, account *Account, scope AvailabilityRequestScope) []string {
	if scope.Protocol == "gemini_http" {
		return []string{""}
	} // Native Gemini never sets a service-tier settlement.
	requested := scope.ServiceTier
	if scope.Protocol == "messages_http" {
		requested = optionalStringValue(anthropicSpeedServiceTier(account, scope.Speed, scope.Model))
	}
	if requested == "unspecified" {
		requested = ""
	}
	settlementAccount := *account
	settlementAccount.Extra = map[string]any{OpenAIResponseTierBillingEnabledKey: true}
	var tiers []string
	for _, observed := range []string{"", "default", "flex", "priority", "scale", OpenAIFastTierUltrafast} {
		tier := ResolveOpenAIServiceTierBilling(&settlementAccount, requested, observed).Billing
		if scope.Protocol == "messages_http" {
			// Native RecordUsage is downgrade-only, not OpenAI's optional
			// response-tier upgrade contract. Service tier and speed are distinct.
			tier = ResolveBillingServiceTier(requested, observed).Billing
		}
		if groupBillsOpenAIFastAtStandard(&APIKey{Group: group}, account, tier) {
			tier = ""
		}
		if !slices.Contains(tiers, tier) {
			tiers = append(tiers, tier)
		}
	}
	return tiers
}

type procurementPhysicalHTTPKey struct{}

func (gate *openAIProfitControlGate) requiresTextCost() bool {
	return gate != nil && gate.procurementPolicy != nil && gate.procurementPolicy.TextCost == "required"
}

func procurementTextCostVetoReason(ctx context.Context, gate *openAIProfitControlGate, account *Account) string {
	if !gate.requiresTextCost() {
		return ""
	}
	actual, physical := ctx.Value(procurementActualScopeKey{}).(func() *AvailabilityRequestScope)
	evaluate := func(scope *AvailabilityRequestScope) string {
		if gate.textCost == nil || gate.procurementPolicy.Validate() != nil {
			return "procurement_text_cost_unavailable"
		}
		out := gate.textCost(ctx, account, scope)
		if out == nil || out.Version != 2 || out.ValidUntil == nil || !out.ValidUntil.After(time.Now()) {
			return "procurement_text_cost_unavailable"
		}
		if out.State == "fail" {
			return "procurement_text_cost_failed"
		}
		if out.State != "pass" || out.Reason != "text_charge_envelope_covered" {
			return "procurement_text_cost_unavailable"
		}
		return ""
	}
	if !physical {
		if candidate, _ := ctx.Value(upstreamBillingCandidateKey{}).(upstreamBillingCandidate); candidate.wsMappedRouteChanged {
			return "procurement_text_cost_unavailable"
		}
		return upstreamCandidateScopeVetoReason(ctx, account, func(scope *AvailabilityRequestScope) string {
			if scope == nil {
				return ""
			} // Unknown conversion waits for the actual send; this grants no send permission.
			return evaluate(scope)
		})
	}
	http, _ := ctx.Value(procurementPhysicalHTTPKey{}).(bool)
	confirmed, known := ctx.Value(procurementQualityWireConfirmedKey{}).(func() bool)
	if actual == nil || !known || confirmed == nil || !confirmed() {
		return "procurement_text_cost_unavailable"
	}
	scope := actual()
	if !http {
		// Native WS and HTTP bridges both require the admitted turn's model
		// handoff, independently of their physical route/credential evidence.
		// A connection model or HTTP declaration alone grants no WS permission.
		admitted, _ := ctx.Value(openAIAdmittedTurnPricingCtxKey{}).(bool)
		billingKnown, _ := ctx.Value(openAIWSTurnBillingSourceCtxKey{}).(bool)
		if !admitted || !billingKnown || scope == nil || (scope.Protocol != "responses_ws_v2" && scope.Protocol != "responses_http") {
			return "procurement_text_cost_unavailable"
		}
	}
	return evaluate(scope)
}

type ProcurementComponentPricePreview struct {
	Version      int                           `json:"version"`
	State        string                        `json:"state"`
	Reason       string                        `json:"reason"`
	Currency     string                        `json:"currency"`
	Unit         string                        `json:"unit"`
	Basis        string                        `json:"basis"`
	BillingModel string                        `json:"billing_model"`
	EvaluatedAt  time.Time                     `json:"evaluated_at"`
	ValidUntil   *time.Time                    `json:"valid_until"`
	Components   []ProcurementComponentPrice   `json:"components"`
	Coverage     *ProcurementTextPriceCoverage `json:"coverage,omitempty"`
}

type ProcurementTextPriceCoverage struct {
	ContextBands int      `json:"context_bands"`
	CacheModes   []string `json:"cache_modes"`
}

type ProcurementTextPriceWitness struct {
	ContextTokens int    `json:"context_tokens"`
	CacheMode     string `json:"cache_mode"`
}

type ProcurementComponentPrice struct {
	Code     string                       `json:"code"`
	State    string                       `json:"state"`
	Purchase *string                      `json:"purchase"`
	Sale     *string                      `json:"sale"`
	Limit    *string                      `json:"limit"`
	Witness  *ProcurementTextPriceWitness `json:"witness,omitempty"`
}

// ProcurementComponentPrice uses native billing to compare base-context v1
// references or full-text v2 ceilings. The same read-only calculation serves
// explicit terminal text-cost checks; it never changes customer billing.
func (s *ChannelService) ProcurementComponentPrice(ctx context.Context, in ProcurementComponentPriceInput) *ProcurementComponentPricePreview {
	if in.PricingAt.IsZero() {
		in.PricingAt = in.EvaluatedAt
	}
	out := &ProcurementComponentPricePreview{Version: 1, State: "unknown", Reason: "price_unavailable", Currency: "USD",
		Unit: "per_1m_tokens", Basis: "group_default_base_context", EvaluatedAt: in.EvaluatedAt, Components: []ProcurementComponentPrice{}}
	unknown := func(reason string) *ProcurementComponentPricePreview { out.Reason = reason; return out }
	if in.ProductPreview != nil && in.ProductPreview.SaleUserID != nil {
		out.Basis = "user_group_base_context"
	}
	// A composite parent supplies the sale card, not membership or procurement
	// authority. Only the terminal's supported native descriptor and settlement
	// envelope can price it here; the existing administrative preview remains
	// scoped to concrete products. Keep the parent's ID/platform for native
	// provider-specific channel lookup instead of borrowing its member's card.
	compositeText := in.Product != nil && in.Product.Platform == PlatformComposite && in.Account != nil &&
		(in.Account.Platform == PlatformOpenAI || in.Account.Platform == PlatformAnthropic && in.Request.Scope.Protocol == "messages_http" || in.Account.Platform == PlatformGemini && in.Request.Scope.Protocol == "gemini_http") && len(in.settlementTiers) > 0
	if in.EvaluatedAt.IsZero() || in.ReadStarted.IsZero() || in.Product == nil || in.Account == nil || in.ProductPreview == nil ||
		in.Account.ID != in.Request.AccountID || in.ProductPreview.GroupID != in.Product.ID || in.ProductPreview.Version < 1 ||
		in.Product.Status != StatusActive || (!compositeText && (in.Product.Platform != in.Account.Platform || in.Product.Platform == PlatformComposite)) ||
		in.ProductPreview.State != "constraints_passed" || !billingApplicabilityScopeShapeKnown(in.Request.Scope) || ctx.Err() != nil {
		return unknown("scope_unconfirmed")
	}
	if in.ProductPreview.SaleUserID != nil && (*in.ProductPreview.SaleUserID <= 0 || in.ProductPreview.PriceBasis != "user_group") ||
		in.ProductPreview.SaleUserID == nil && in.ProductPreview.PriceBasis == "user_group" {
		return unknown("scope_unconfirmed")
	}
	channels := &ChannelService{}
	var list []Channel
	if in.Channel != nil {
		if !in.Channel.IsActive() || in.Channel.BillingModelSource != "" && in.Channel.BillingModelSource != BillingModelSourceRequested && in.Channel.BillingModelSource != BillingModelSourceChannelMapped && in.Channel.BillingModelSource != BillingModelSourceUpstream && in.Channel.BillingModelSource != BillingModelSourceResponse {
			return unknown("billing_configuration_invalid")
		}
		list = []Channel{*in.Channel.Clone()}
	}
	channels.cache.Store(populateChannelCache(list, map[int64]string{in.Product.ID: in.Product.Platform}))
	routeModel := in.Request.PublicModel
	if in.apiKeyMappedModel != "" {
		routeModel = in.apiKeyMappedModel
	}
	mapping := channels.ResolveChannelMapping(ctx, in.Product.ID, routeModel)
	strictText := in.Product.ProcurementPolicy != nil && in.Product.ProcurementPolicy.TextCost == "required"
	if (mapping.Mapped || in.apiKeyMappedModel != "" || strictText) &&
		!procurementTextCostScopeSupported(in.Product, in.Account, in.Request.PublicModel, in.apiKeyMappedModel, &in.Request.Scope, mapping) ||
		strictText && in.Channel != nil && in.Channel.BillingModelSource == BillingModelSourceResponse {
		return unknown("scope_unconfirmed")
	}
	if in.Request.Scope.Protocol == "gemini_http" && in.Account.Platform != PlatformGemini {
		return unknown("scope_unconfirmed") // Another provider's catalog cannot certify a native Google price.
	}
	if in.Request.Scope.Protocol == "messages_http" && in.Account.IsAnthropicMimicClaudeCodeDeductTokensEnabled() {
		return unknown("scope_unconfirmed") // Estimated token deductions do not preserve per-component revenue.
	}
	if in.Request.Scope.Protocol == "messages_http" && in.Request.Scope.Speed == "fast" && anthropicSpeedServiceTier(in.Account, "fast", in.Request.Scope.Model) == nil {
		return unknown("scope_unconfirmed") // Parsing speed does not certify the model supports native Fast billing.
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
	if reference.Version != 1 && reference.Version != 2 {
		return unknown("supplier_reference_invalid")
	}
	if (in.Request.Scope.Capability == "client_function" || in.Product.ProcurementPolicy != nil && in.Product.ProcurementPolicy.TextCost == "required") && reference.Version != 2 {
		return unknown("supplier_ceiling_required")
	}
	if in.Product.ProcurementPolicy != nil && in.Product.ProcurementPolicy.TextCost == "required" && len(in.settlementTiers) == 0 {
		in.settlementTiers = procurementTextSettlementTiers(in.Product, in.Account, in.Request.Scope)
	}
	if reference.Version == 2 {
		out.Version, out.Basis = 2, strings.TrimSuffix(out.Basis, "base_context")+"text_charge_envelope"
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
	if platform := channelLookupPlatform(ctx, in.Product.Platform); platform != in.Account.Platform && platform != PlatformComposite {
		return unknown("scope_unconfirmed")
	}
	ctx = WithResolvedTargetPlatform(ctx, in.Account.Platform)
	if channelLookupPlatform(ctx, in.Product.Platform) != in.Account.Platform {
		return unknown("scope_unconfirmed") // An invalid or conflicting forced platform is not a price scope.
	}
	if mapping.BillingModelSource == BillingModelSourceResponse {
		return unknown("response_billing_unconfirmed")
	}
	resolver := NewModelPricingResolver(channels, billing)
	// Reuse the actual billing model policy. In particular, an unchanged
	// channel alias is not an OpenAI price override, while native Messages and
	// Gemini preserve their own source/composite/fallback rules.
	model := in.Request.Scope.Model
	fields := mapping.ToUsageFields(in.Request.PublicModel, model)
	fields.APIKeyMappedModel = in.apiKeyMappedModel
	if in.Account.Platform == PlatformOpenAI {
		result := OpenAIForwardResult{Model: model, BillingModel: model, UpstreamModel: model}
		if in.Request.Scope.Protocol == "responses_ws_v2" || in.wsHTTPBridge {
			result.Model = in.Request.PublicModel
			fields, result.BillingModel = mapping.OpenAIWSTurnBilling(nil, in.Request.PublicModel, routeModel, model)
		}
		_, model, _ = openAIUsageBillingModels(&result, fields)
	} else {
		forwardModel := routeModel
		if mapping.Mapped {
			forwardModel = mapping.MappedModel
		}
		native := &GatewayService{billingService: billing, resolver: resolver}
		model = native.recordUsageBillingModel(ctx, &APIKey{GroupID: &in.Product.ID, Group: in.Product}, &ForwardResult{Model: forwardModel, UpstreamModel: model}, fields)
	}
	if model == "" || in.Account.HasManagedOpenAIConnections() || in.Account.AuthConnectionID != "" {
		return unknown("scope_unconfirmed")
	}
	out.BillingModel = model
	resolved := resolver.Resolve(ctx, PricingInput{Model: model, GroupID: &in.Product.ID, Group: in.Product})
	if resolved == nil || resolved.BasePricing == nil || resolved.Mode != "" && resolved.Mode != BillingModeToken {
		return unknown("token_billing_unconfirmed")
	}
	if resolved.Source != PricingSourceGroup && resolved.Source != PricingSourceChannel && frozen[strings.ToLower(model)] == nil {
		return unknown("catalog_not_exact")
	}
	original, _ := billing.getModelPricingAt(model, in.PricingAt)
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
	if in.Request.Scope.Protocol == "gemini_http" {
		saleTier = ""
	}
	if in.Request.Scope.Protocol == "messages_http" {
		saleTier = optionalStringValue(anthropicSpeedServiceTier(in.Account, in.Request.Scope.Speed, in.Request.Scope.Model))
	}
	// Match RecordUsage: Free Fast keeps Priority on the physical supplier
	// request, but charges this product at Standard. Never change the scope
	// used above to confirm the supplier's procurement declaration.
	if groupBillsOpenAIFastAtStandard(&APIKey{Group: in.Product}, in.Account, saleTier) {
		saleTier = ""
	}
	contexts := []int{1}
	if reference.Version == 2 {
		// Use billing's own breakpoints, including the account's additive
		// long-context switch. Output-only usage also reaches context zero.
		bounds := *resolved
		if enabled := openAILongContextBillingGate(in.Account); enabled != nil && *enabled {
			bounds.longContextPricingEnabled = true
		}
		if len(bounds.Intervals) > 64 {
			return unknown("sale_coverage_unconfirmed")
		}
		for _, interval := range bounds.Intervals {
			if interval.MinTokens < 0 || interval.MinTokens >= 1<<31-1 || interval.MaxTokens != nil && (*interval.MaxTokens <= interval.MinTokens || *interval.MaxTokens >= 1<<31-1) {
				return unknown("billing_configuration_invalid")
			}
		}
		if catalog := frozen[strings.ToLower(model)]; catalog != nil && bounds.longContextPricingEnabled {
			for _, name := range []string{"long_context_input_token_threshold", "long_context_input_cost_multiplier", "long_context_output_cost_multiplier"} {
				if valid, present := catalog.DeclaredTokenPrices[name]; present && !valid {
					return unknown("billing_configuration_invalid")
				}
			}
			if catalog.LongContextInputTokenThreshold < 0 || catalog.LongContextInputTokenThreshold >= 1<<31-1 {
				return unknown("billing_configuration_invalid")
			}
		}
		plan := billing.contextPricingBreakpoints(resolver, &bounds, model)
		segments := buildContextSegments(plan.bounds)
		contexts = []int{0}
		for _, segment := range segments {
			contexts = append(contexts, segment.min+1)
		}
		out.Coverage = &ProcurementTextPriceCoverage{ContextBands: len(segments), CacheModes: []string{"aggregate", "5m", "1h", "30m", "12h"}}
	}
	out.State, out.Reason = "pass", "base_components_covered"
	if reference.Version == 2 {
		out.Reason = "text_charge_envelope_covered"
	}
	for _, field := range procurementTextPriceComponents {
		row := ProcurementComponentPrice{Code: field.code, State: "unknown"}
		if reference.Version == 2 {
			row.Sale, row.Witness = field.saleEnvelope(ctx, billing, resolver, resolved, original, frozen[strings.ToLower(model)], in, model, saleTier, contexts, reference.Components[field.code], upstream, margin)
			if row.Sale != nil {
				row.Limit = procurementDecimalProduct(*row.Sale, strconv.FormatFloat(margin, 'f', -1, 64))
			}
		} else {
			cost, err := billing.CalculateTokenCostForRequest(TokenCostRequest{Ctx: ctx, Model: model, Group: in.Product,
				Tokens: field.tokens, RateMultiplier: in.ProductPreview.DefaultD, PricingAt: in.PricingAt, ServiceTier: saleTier,
				ReasoningEffort: in.Request.Scope.ReasoningEffort, Resolver: resolver, Resolved: resolved})
			contextTokens := field.tokens.InputTokens + field.tokens.CacheReadTokens + field.tokens.CacheCreationTokens
			if !resolved.longContextPricingEnabled {
				contextTokens = 1 // Native calculateTokenCost selects the first tier when disabled.
			}
			selected := resolver.GetIntervalPricing(resolved, contextTokens)
			selected = billing.applyModelSpecificPricingPolicyEx(model, selected, resolved.Source == PricingSourceLiteLLM, in.PricingAt)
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

// Samples only native, piecewise-linear text billing at its own context
// boundaries. No request text, outbound calls, display-price rounding or new
// price formula is involved. The returned minimum includes every cache mode.
func (f procurementTextPriceComponent) saleEnvelope(ctx context.Context, billing *BillingService, resolver *ModelPricingResolver, resolved *ResolvedPricing, original *ModelPricing, catalog *LiteLLMModelPricing, in ProcurementComponentPriceInput, model, tier string, contexts []int, supplier string, upstream, margin float64) (*string, *ProcurementTextPriceWitness) {
	charged := f
	if f.code == "input" && (in.Request.Scope.Protocol == "messages_http" || in.Request.Scope.Protocol == "gemini_http") && IsForceCacheBilling(ctx) {
		// Native RecordUsage moves ordinary input into the read bucket after a
		// forced-cache failover. Preserve supplier input cost; only the sale side
		// must follow that existing billing transformation.
		for _, component := range procurementTextPriceComponents {
			if component.code == "cache_read" {
				charged = component
				break
			}
		}
		if charged.code != "cache_read" {
			return nil, nil
		}
	}
	var minimum *big.Rat
	var witness *ProcurementTextPriceWitness
	complete := true
	modes := []string{"none"}
	if f.code == "cache_write" {
		modes = []string{"aggregate", "5m", "1h", "30m", "12h"}
	}
	tiers := in.settlementTiers
	if len(tiers) == 0 {
		tiers = []string{tier}
	}
	for _, tier := range tiers {
		for _, n := range contexts {
			if ctx.Err() != nil {
				return nil, nil
			}
			if n == 0 && f.code != "output" {
				continue
			}
			pricingContext := n
			if enabled := openAILongContextBillingGate(in.Account); !resolved.longContextPricingEnabled && (enabled == nil || !*enabled) {
				pricingContext = 1
			}
			selected := resolver.GetIntervalPricing(resolved, pricingContext)
			selected = billing.applyModelSpecificPricingPolicyEx(model, selected, resolved.Source == PricingSourceLiteLLM, in.PricingAt)
			for _, mode := range modes {
				tokens, count := UsageTokens{}, n
				switch charged.code {
				case "input":
					tokens.InputTokens = n
				case "output":
					tokens.InputTokens, tokens.OutputTokens, count = n, 1, 1
				case "cache_read":
					tokens.CacheReadTokens = n
				case "cache_write":
					tokens.CacheCreationTokens = n
					switch mode {
					case "5m":
						tokens.CacheCreation5mTokens = n
					case "1h":
						tokens.CacheCreation1hTokens = n
					case "30m":
						tokens.CacheCreation30mTokens = n
					case "12h":
						tokens.CacheCreation12hTokens = n
					}
				}
				if !charged.retentionDeclared(catalog, original, resolved, selected, model, tier, pricingContext, mode) {
					complete = false
					continue
				}
				cost, err := billing.CalculateCostUnified(CostInput{Ctx: ctx, Model: model, GroupID: &in.Product.ID, Group: in.Product, Tokens: tokens,
					RateMultiplier: in.ProductPreview.DefaultD, PricingAt: in.PricingAt, ServiceTier: tier, ReasoningEffort: in.Request.Scope.ReasoningEffort,
					Resolver: resolver, Resolved: resolved, LongContextBillingEnabled: openAILongContextBillingGate(in.Account)})
				if err != nil || cost == nil {
					complete = false
					continue
				}
				if f.code == "output" {
					cost.ActualCost = cost.OutputCost * in.ProductPreview.DefaultD // discard the context carrier's input charge
				}
				applyModelBillingMultiplier(cost, in.ModelBilling, model, &in.Product.ID)
				if !newAPIFinite(cost.ActualCost) || cost.ActualCost < 0 {
					complete = false
					continue
				}
				amount, _ := new(big.Rat).SetString(strconv.FormatFloat(cost.ActualCost, 'f', -1, 64))
				amount.Mul(amount, big.NewRat(1_000_000, int64(count)))
				if minimum == nil || amount.Cmp(minimum) < 0 {
					minimum, witness = amount, &ProcurementTextPriceWitness{ContextTokens: n, CacheMode: mode}
				}
			}
		}
	}
	if minimum == nil {
		return nil, nil
	}
	// Division by an integer context length can repeat. Truncate down at 400
	// fractional places, so conversion never raises the sales protection line.
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(400), nil)
	units := new(big.Int).Quo(new(big.Int).Mul(minimum.Num(), scale), minimum.Denom())
	value := new(big.Rat).SetFrac(units, scale).FloatString(400)
	value = strings.TrimRight(strings.TrimRight(value, "0"), ".")
	if !complete {
		purchase := procurementDecimalProduct(supplier, strconv.FormatFloat(upstream, 'f', -1, 64))
		limit := procurementDecimalProduct(value, strconv.FormatFloat(margin, 'f', -1, 64))
		if purchase == nil || limit == nil {
			return nil, nil
		}
		a, _ := new(big.Rat).SetString(*purchase)
		b, _ := new(big.Rat).SetString(*limit)
		if a.Cmp(b) <= 0 {
			return nil, nil
		} // keep a known failing witness, never an incomplete pass
	}
	return &value, witness
}

func (f procurementTextPriceComponent) retentionDeclared(catalog *LiteLLMModelPricing, original *ModelPricing, resolved *ResolvedPricing, selected *ModelPricing, model, tier string, contextTokens int, mode string) bool {
	if selected == nil {
		return false
	}
	if f.code != "cache_write" {
		return f.declared(catalog, original, resolved, selected, model, tier, contextTokens)
	}
	if mode == "12h" && selected.CacheCreation12hPricePerToken != nil {
		known := catalog != nil && catalog.DeclaredTokenPrices["input_cost_per_token"] && original != nil && original.CacheCreation12hPricePerToken != nil
		if p := resolved.channelPricing; p != nil {
			if p.CacheWritePrice != nil {
				known = false
			}
			if p.CacheWrite12hPrice != nil {
				known = true
			}
		}
		if p := FindMatchingInterval(resolved.Intervals, contextTokens); p != nil {
			if p.CacheWritePrice != nil {
				known = false
			}
			if p.CacheWrite12hPrice != nil {
				known = true
			}
		}
		if usePriorityServiceTierPricing(tier, selected) {
			known = known && f.declared(catalog, original, resolved, selected, model, tier, contextTokens) && f.declared(catalog, original, resolved, selected, model, "", contextTokens)
		}
		return known
	}
	if mode != "30m" && mode != "12h" && selected.SupportsCacheBreakdown && (selected.CacheCreation5mPrice > 0 || selected.CacheCreation1hPrice > 0) {
		if mode == "1h" {
			known := catalog != nil && catalog.DeclaredTokenPrices["cache_creation_input_token_cost_above_1hr"]
			if p := resolved.channelPricing; p != nil {
				if p.CacheWritePrice != nil || p.CacheWrite1hPrice != nil {
					known = true
				}
			}
			if p := FindMatchingInterval(resolved.Intervals, contextTokens); p != nil {
				if p.CacheWritePrice != nil || p.CacheWrite1hPrice != nil {
					known = true
				}
			}
			return known
		}
		return f.declared(catalog, original, resolved, selected, model, "", contextTokens)
	}
	return f.declared(catalog, original, resolved, selected, model, tier, contextTokens)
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
