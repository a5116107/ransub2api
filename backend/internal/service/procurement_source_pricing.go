package service

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"strings"
	"time"
)

// A local catalog estimate is not a supplier component-price contract or cash
// cost. It never participates in dispatch, margin checks or user billing.
type ProcurementSourceUnitQuote struct {
	Version             int                                  `json:"version"`
	Status              string                               `json:"status"`
	Currency            string                               `json:"currency"`
	Unit                string                               `json:"unit"`
	BaselineHash        string                               `json:"baseline_hash"`
	CatalogUpdatedAt    *time.Time                           `json:"catalog_updated_at"`
	ExpiresAt           *time.Time                           `json:"expires_at"`
	EffectiveGroupRate  *float64                             `json:"effective_group_rate"`
	Components          []ProcurementSourceUnitComponent     `json:"components"`
	Pending             []string                             `json:"pending"`
	ReferenceComparison *ProcurementPriceReferenceComparison `json:"reference_comparison,omitempty"`
}

type ProcurementPriceReferenceComparison struct {
	Version    int                                  `json:"version"`
	State      string                               `json:"state"`
	Components []ProcurementPriceReferenceComponent `json:"components"`
	Coverage   *upstreamBillingPriceCoverage        `json:"coverage,omitempty"`
}

type ProcurementPriceReferenceComponent struct {
	Code          string  `json:"code"`
	State         string  `json:"state"`
	SupplierPrice *string `json:"supplier_price"`
	CatalogPrice  *string `json:"catalog_price"`
}

type ProcurementSourceUnitComponent struct {
	Code   string   `json:"code"`
	Status string   `json:"status"`
	Amount *float64 `json:"amount"`
}

// AddProcurementSourcePricing enriches only the administrator's existing read
// model. Hold one catalog read lock per source so hot reload cannot mix model
// versions within a single result. No network/files, writes or mutable caches.
func (s *ChannelService) AddProcurementSourcePricing(row *ProcurementSourceMapping, readStarted time.Time) {
	if row == nil || row.Evidence == nil || row.Evidence.Models.Status != "declared" {
		return
	}
	if s != nil && s.pricingService != nil {
		s.pricingService.mu.RLock()
		defer s.pricingService.mu.RUnlock()
	}
	for i := range row.Evidence.Models.Entries {
		entry := &row.Evidence.Models.Entries[i]
		// Keep the database snapshot's clock domain. Counting the full monotonic
		// read duration is a conservative upper bound, including catalog-lock
		// waits, and never extends the evidence's original expiry.
		at := time.Time{}
		if !readStarted.IsZero() && !row.Evidence.AssessedAt.IsZero() {
			elapsed := time.Since(readStarted)
			if elapsed >= 0 {
				at = row.Evidence.AssessedAt.Add(elapsed)
			}
		}
		entry.UnitQuote = s.procurementSourceUnitQuote(row, entry, at)
	}
}

func (s *ChannelService) procurementSourceUnitQuote(row *ProcurementSourceMapping, entry *ProcurementSourceModelEntry, at time.Time) *ProcurementSourceUnitQuote {
	evidence := row.Evidence
	quote := &ProcurementSourceUnitQuote{Version: 1, Status: "scope_not_covered", Currency: "USD", Unit: "per_1m_tokens_base_context",
		Components: []ProcurementSourceUnitComponent{}, Pending: []string{"supplier_baseline_unverified", "supplier_components_unverified", "other_components_unreviewed"}}
	if entry.Conclusion != "covered" {
		return quote
	}
	if at.IsZero() || evidence.Models.ExpiresAt == nil || !at.Before(*evidence.Models.ExpiresAt) ||
		evidence.Selection.ExpiresAt == nil || !at.Before(*evidence.Selection.ExpiresAt) || at.Before(evidence.AssessedAt) ||
		(evidence.Selection.Status != "supplier_declared" && evidence.Selection.Status != "receipt_confirmed") {
		quote.Status = "evidence_expired"
		return quote
	}
	until := *evidence.Models.ExpiresAt
	if evidence.Selection.ExpiresAt.Before(until) {
		until = *evidence.Selection.ExpiresAt
	}
	quote.ExpiresAt = &until
	rate := evidence.Selection.EffectiveGroupRate
	if rate == nil || !newAPIFinite(*rate) || *rate < 0 {
		quote.Status = "rate_unavailable"
		return quote
	}
	quote.EffectiveGroupRate = rate
	comparison := &ProcurementPriceReferenceComparison{Version: 1, State: "not_declared", Components: []ProcurementPriceReferenceComponent{}}
	quote.ReferenceComparison = comparison
	reference := entry.PriceReference
	if reference != nil && reference.Version == 2 {
		comparison.Version = 2
		comparison.Coverage = reference.Coverage
	}
	pass, fail := "matched", "different"
	if comparison.Version == 2 {
		pass, fail = "within_ceiling", "exceeds_ceiling"
	}
	switch {
	case entry.priceReferenceConflict:
		comparison.State = "conflict"
	case reference == nil:
	case reference.Version != 1 && reference.Version != 2:
		comparison.State = "invalid"
	default:
		comparison.State = "not_compared"
	}
	if comparison.State == "not_compared" {
		for _, field := range procurementTextPriceComponents {
			component := ProcurementPriceReferenceComponent{Code: field.code, State: "not_declared"}
			if supplier, declared := reference.Components[field.code]; declared {
				component.SupplierPrice, component.State = &supplier, "catalog_unavailable"
			}
			comparison.Components = append(comparison.Components, component)
		}
	}
	if s == nil || s.pricingService == nil {
		quote.Status = "catalog_unavailable"
		return quote
	}
	// Exact upstream wire name only: no model-family, alias, date stripping or
	// built-in fallback. An identical lowercase key is not model authenticity.
	model := strings.ToLower(strings.TrimSpace(entry.Model))
	pricing := s.pricingService.pricingData[model]
	if pricing == nil {
		quote.Status = "model_not_exact"
		return quote
	}
	provider := procurementCatalogProvider(row.Platform)
	if provider == "" {
		quote.Status = "unsupported_scope"
		return quote
	}
	if strings.ToLower(pricing.LiteLLMProvider) != provider {
		quote.Status = "provider_mismatch"
		return quote
	}
	if pricing.TokenPricingAbsent || pricing.Mode != "chat" || entry.Context != "all" ||
		(entry.ServiceTier != "unspecified" && entry.ServiceTier != "default" && entry.ServiceTier != "priority" && entry.ServiceTier != "fast") {
		quote.Status = "unsupported_scope"
		return quote
	}
	native := (&BillingService{}).modelPricingFromCatalog(model, pricing, evidence.AssessedAt)
	raw, err := json.Marshal(struct {
		Version  string
		Model    string
		Catalog  *LiteLLMModelPricing
		Declared map[string]bool
		Native   *ModelPricing
	}{"token-unit-v1", model, pricing, pricing.DeclaredTokenPrices, native})
	if err != nil {
		quote.Status = "invalid_catalog"
		return quote
	}
	hash := sha256.Sum256(raw)
	quote.BaselineHash = hex.EncodeToString(hash[:])
	if !s.pricingService.lastUpdated.IsZero() {
		quote.CatalogUpdatedAt = probeTimePtr(s.pricingService.lastUpdated)
	}
	quote.Status = "estimated"
	if comparison.State == "not_compared" {
		comparison.State = pass
	}
	for i, field := range procurementTextPriceComponents {
		component := ProcurementSourceUnitComponent{Code: field.code, Status: "not_declared"}
		expected, priority := field.catalogPrices(pricing)
		key := field.catalogKey
		if entry.ServiceTier == "priority" || entry.ServiceTier == "fast" {
			key += "_priority"
			expected = priority
		}
		if pricing.DeclaredTokenPrices[key] && field.declared(pricing, native, nil, native, model, entry.ServiceTier, 0) {
			// Reuse the native one-token calculation; a million-token test
			// request would accidentally select a long-context session tier.
			cost := (&BillingService{}).computeTokenBreakdown(native, field.tokens, 1, entry.ServiceTier, false)
			scale := math.Max(math.Abs(cost.TotalCost), math.Abs(expected))
			if !newAPIFinite(cost.TotalCost) || cost.TotalCost < 0 || math.Abs(cost.TotalCost-expected) > scale*profitControlRateEpsilon {
				component.Status = "billing_policy_differs"
			} else if amount := cost.TotalCost * *rate * 1e6; newAPIFinite(amount) {
				component.Status, component.Amount = "estimated", &amount
			}
		}
		if component.Amount == nil {
			quote.Status = "partial"
		}
		quote.Components = append(quote.Components, component)
		if reference != nil && (comparison.State == pass || comparison.State == "partial" || comparison.State == fail) {
			result := &comparison.Components[i]
			supplier, declared := reference.Components[field.code]
			catalog, compared, valid := upstreamPriceReferenceCompareDecimal(supplier, expected)
			if component.Status == "estimated" {
				result.CatalogPrice = &catalog
			}
			if declared {
				result.SupplierPrice = &supplier
				result.State = "catalog_unavailable"
				if component.Status == "estimated" {
					result.State = fail
					if valid && (comparison.Version == 2 && compared <= 0 || comparison.Version == 1 && compared == 0) {
						result.State = pass
					}
				}
			}
			if result.State == fail {
				comparison.State = fail
			} else if result.State != pass && comparison.State == pass {
				comparison.State = "partial"
			}
		}
	}
	return quote
}

func procurementCatalogProvider(platform string) string {
	return map[string]string{PlatformOpenAI: "openai", PlatformAnthropic: "anthropic", PlatformGemini: "gemini", PlatformGrok: "xai",
		PlatformDeepseek: "deepseek", PlatformKimi: "moonshot", PlatformZhipu: "z_ai", PlatformMiniMax: "minimax", PlatformMistral: "mistral", PlatformQwen: "qwen"}[platform]
}
