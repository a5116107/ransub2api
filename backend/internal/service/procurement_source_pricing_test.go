package service

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func procurementSourcePricingFixture(t *testing.T, raw string) (*ChannelService, *ProcurementSourceMapping) {
	t.Helper()
	pricing := NewPricingService(&config.Config{}, nil)
	data, err := pricing.parsePricingData([]byte(raw))
	require.NoError(t, err)
	pricing.pricingData, pricing.lastUpdated = data, time.Now().UTC().Add(-time.Minute)
	channel := NewChannelService(nil, nil, nil, pricing, nil)
	row, a, binding, now := procurementEvidenceFixture(t)
	row.Evidence = BuildProcurementSourceEvidence(&row, a, binding, now)
	return channel, &row
}

func TestProcurementSourcePricingUsesExactCatalogAndNativeUnitCalculation(t *testing.T) {
	s, row := procurementSourcePricingFixture(t, `{"gpt-fixture":{"litellm_provider":"openai","mode":"chat","input_cost_per_token":0.000002,"output_cost_per_token":0.00001,"cache_read_input_token_cost":0.0000002,"cache_creation_input_token_cost":0.0000025}}`)
	s.AddProcurementSourcePricing(row, time.Now())
	quote := row.Evidence.Models.Entries[0].UnitQuote
	require.NotNil(t, quote)
	require.Equal(t, "estimated", quote.Status)
	require.Equal(t, "USD", quote.Currency)
	require.Equal(t, "per_1m_tokens_base_context", quote.Unit)
	require.Len(t, quote.BaselineHash, 64)
	require.NotNil(t, quote.CatalogUpdatedAt)
	require.Equal(t, .5, *quote.EffectiveGroupRate)
	require.Len(t, quote.Components, 4)
	require.InDelta(t, 1, *quote.Components[0].Amount, 1e-12)
	require.InDelta(t, 5, *quote.Components[1].Amount, 1e-12)
	require.InDelta(t, .1, *quote.Components[2].Amount, 1e-12)
	require.InDelta(t, 1.25, *quote.Components[3].Amount, 1e-12)
	require.Contains(t, quote.Pending, "supplier_components_unverified")
	require.Equal(t, "scope_not_covered", row.Evidence.Models.Entries[1].UnitQuote.Status)
}

func TestProcurementSourcePricingKeepsSupplierContractWithoutLocalCatalog(t *testing.T) {
	for _, local := range []string{"missing-service", "missing-model", "other-provider", "unsupported-tier", "invalid-catalog"} {
		for _, contract := range []string{"ceiling", "reference", "zero", "partial", "absent", "invalid", "conflict"} {
			t.Run(local+"/"+contract, func(t *testing.T) {
				s, row := procurementSourcePricingFixture(t, `{"gpt-fixture":{"litellm_provider":"openai","mode":"chat","input_cost_per_token":0.000002,"output_cost_per_token":0.00001}}`)
				entry := &row.Evidence.Models.Entries[0]
				entry.PriceReference = decodeUpstreamBillingPriceReference(gjson.Parse(priceCeilingFixture))
				want := "not_compared"
				switch contract {
				case "reference", "partial":
					entry.PriceReference = decodeUpstreamBillingPriceReference(gjson.Parse(priceReferenceFixture))
					if contract == "partial" {
						delete(entry.PriceReference.Components, "cache_write")
					}
				case "zero":
					entry.PriceReference.Components["input"] = "0"
				case "absent":
					entry.PriceReference, want = nil, "not_declared"
				case "invalid":
					entry.PriceReference, want = &upstreamBillingPriceReference{}, "invalid"
				case "conflict":
					entry.priceReferenceConflict, want = true, "conflict"
				}
				before := mustJSONForEvidence(t, row.Evidence)
				status := "catalog_unavailable"
				switch local {
				case "missing-service":
					s.pricingService = nil
				case "missing-model":
					delete(s.pricingService.pricingData, entry.Model)
					status = "model_not_exact"
				case "other-provider":
					s.pricingService.pricingData[entry.Model].LiteLLMProvider = "anthropic"
					status = "provider_mismatch"
				case "unsupported-tier":
					entry.ServiceTier, status = "future", "unsupported_scope"
					before = mustJSONForEvidence(t, row.Evidence)
				case "invalid-catalog":
					s.pricingService.pricingData[entry.Model].InputCostPerToken = math.NaN()
					status = "invalid_catalog"
				}
				s.AddProcurementSourcePricing(row, time.Now())
				q := entry.UnitQuote
				require.Equal(t, status, q.Status)
				require.Empty(t, q.Components, "no local price may be fabricated")
				require.NotNil(t, q.ReferenceComparison, "supplier declarations must remain visible independently of local catalog availability")
				require.Equal(t, want, q.ReferenceComparison.State)
				if want == "not_compared" {
					require.Len(t, q.ReferenceComparison.Components, 4)
					for _, component := range q.ReferenceComparison.Components {
						require.Nil(t, component.CatalogPrice)
						if component.Code == "cache_write" && contract == "partial" {
							require.Nil(t, component.SupplierPrice)
							require.Equal(t, "not_declared", component.State)
						} else {
							require.NotNil(t, component.SupplierPrice)
							require.Equal(t, "catalog_unavailable", component.State)
						}
					}
					if contract == "zero" {
						require.Equal(t, "0", *q.ReferenceComparison.Components[0].SupplierPrice)
					}
				} else {
					require.Empty(t, q.ReferenceComparison.Components)
				}
				for i := range row.Evidence.Models.Entries {
					row.Evidence.Models.Entries[i].UnitQuote = nil
				}
				require.Equal(t, before, mustJSONForEvidence(t, row.Evidence))
				require.False(t, row.Dispatchable)
			})
		}
	}
}

func TestProcurementSourcePricingDeclarationSurvivesCatalogFailureAndRecovery(t *testing.T) {
	s, row := procurementSourcePricingFixture(t, `{"gpt-fixture":{"litellm_provider":"openai","mode":"chat","input_cost_per_token":0.000002,"output_cost_per_token":0.00001,"cache_read_input_token_cost":0,"cache_creation_input_token_cost":0.0000025}}`)
	entry := &row.Evidence.Models.Entries[0]
	entry.PriceReference = decodeUpstreamBillingPriceReference(gjson.Parse(priceCeilingFixture))
	catalog := s.pricingService
	declaration := mustJSONForEvidence(t, entry.PriceReference)
	deadline := *row.Evidence.Selection.ExpiresAt
	if row.Evidence.Models.ExpiresAt.Before(deadline) {
		deadline = *row.Evidence.Models.ExpiresAt
	}
	for _, available := range []bool{true, false, true, false} {
		s.pricingService = nil
		if available {
			s.pricingService = catalog
		}
		s.AddProcurementSourcePricing(row, time.Now())
		quote := entry.UnitQuote
		require.Equal(t, deadline, *quote.ExpiresAt, "catalog recovery must not renew the supplier declaration")
		require.Equal(t, declaration, mustJSONForEvidence(t, entry.PriceReference))
		require.False(t, row.Dispatchable, "a received declaration never grants dispatch")
		if available {
			require.Equal(t, "estimated", quote.Status)
			require.Equal(t, "within_ceiling", quote.ReferenceComparison.State)
			require.Len(t, quote.Components, 4)
		} else {
			require.Equal(t, "catalog_unavailable", quote.Status)
			require.Equal(t, "not_compared", quote.ReferenceComparison.State)
			require.Empty(t, quote.Components)
			for _, component := range quote.ReferenceComparison.Components {
				require.Nil(t, component.CatalogPrice, "never retain a local amount from an earlier successful read")
			}
		}
	}
	row.Evidence.Selection.ExpiresAt = probeTimePtr(row.Evidence.AssessedAt)
	s.pricingService = catalog
	s.AddProcurementSourcePricing(row, time.Now())
	require.Equal(t, "evidence_expired", entry.UnitQuote.Status)
	require.Nil(t, entry.UnitQuote.ReferenceComparison, "catalog recovery never revives expired evidence")
}

func TestProcurementSourcePricingComparesCeilingWithoutCallingItAnExactBaseline(t *testing.T) {
	for _, mode := range []string{"within", "equal", "exceeds", "precision", "catalog-missing", "conflict"} {
		t.Run(mode, func(t *testing.T) {
			s, row := procurementSourcePricingFixture(t, `{"gpt-fixture":{"litellm_provider":"openai","mode":"chat","input_cost_per_token":0.000002,"output_cost_per_token":0.00001,"cache_read_input_token_cost":0,"cache_creation_input_token_cost":0.0000025}}`)
			entry := &row.Evidence.Models.Entries[0]
			raw, want := priceCeilingFixture, "within_ceiling"
			switch mode {
			case "within":
				raw = strings.Replace(raw, `"2.000"`, `"3"`, 1)
			case "exceeds", "precision":
				raw = strings.Replace(raw, `"10"`, `"9.999999999999"`, 1)
				want = "exceeds_ceiling"
			case "catalog-missing":
				delete(s.pricingService.pricingData["gpt-fixture"].DeclaredTokenPrices, "cache_read_input_token_cost")
				want = "partial"
			case "conflict":
				entry.priceReferenceConflict, want = true, "conflict"
			}
			entry.PriceReference = decodeUpstreamBillingPriceReference(gjson.Parse(raw))
			before := mustJSONForEvidence(t, entry.PriceReference)
			s.AddProcurementSourcePricing(row, time.Now())
			q := entry.UnitQuote
			require.Equal(t, 2, q.ReferenceComparison.Version)
			require.Equal(t, want, q.ReferenceComparison.State)
			require.False(t, row.Dispatchable)
			require.Equal(t, before, mustJSONForEvidence(t, entry.PriceReference))
			require.Contains(t, q.Pending, "other_components_unreviewed", "a supplier ceiling is not a sale-price or model qualification")
			if mode != "conflict" {
				require.Len(t, q.ReferenceComparison.Components, 4)
				require.Equal(t, "0", *q.ReferenceComparison.Components[2].SupplierPrice)
				require.NotEqual(t, "matched", q.ReferenceComparison.State, "an upper bound is not an exact baseline")
			}
		})
	}
}

func TestProcurementSourcePricingComparesSupplierReferenceWithoutAdmission(t *testing.T) {
	for _, mode := range []string{"matched", "different", "precise", "missing", "zero", "invalid", "none", "priority", "conflict", "expiry", "catalog"} {
		t.Run(mode, func(t *testing.T) {
			s, row := procurementSourcePricingFixture(t, `{"gpt-fixture":{"litellm_provider":"openai","mode":"chat","input_cost_per_token":0.000002,"output_cost_per_token":0.00001,"cache_read_input_token_cost":0,"cache_creation_input_token_cost":0.0000025,"input_cost_per_token_priority":0.000004,"output_cost_per_token_priority":0.00002,"cache_read_input_token_cost_priority":0,"cache_creation_input_token_cost_priority":0.000005}}`)
			entry := &row.Evidence.Models.Entries[0]
			entry.PriceReference = decodeUpstreamBillingPriceReference(gjson.Parse(priceReferenceFixture))
			want := "matched"
			switch mode {
			case "different":
				entry.PriceReference.Components["output"], want = "11", "different"
			case "precise":
				entry.PriceReference.Components["output"], want = "10.000000000001", "different"
			case "missing":
				delete(entry.PriceReference.Components, "cache_write")
				want = "partial"
			case "zero":
				entry.PriceReference.Components["input"], want = "0", "different"
			case "invalid":
				entry.PriceReference, want = &upstreamBillingPriceReference{}, "invalid"
			case "none":
				entry.PriceReference, want = nil, "not_declared"
			case "priority":
				entry.ServiceTier, want = "priority", "different"
			case "conflict":
				entry.priceReferenceConflict, want = true, "conflict"
			case "expiry":
				entry.Context = "all"
				row.Evidence.Selection.ExpiresAt = probeTimePtr(row.Evidence.AssessedAt)
			case "catalog":
				delete(s.pricingService.pricingData["gpt-fixture"].DeclaredTokenPrices, "cache_creation_input_token_cost")
				want = "partial"
			}
			before := mustJSONForEvidence(t, entry.PriceReference)
			s.AddProcurementSourcePricing(row, time.Now())
			quote := entry.UnitQuote
			require.NotNil(t, quote)
			if mode == "expiry" {
				require.Equal(t, "evidence_expired", quote.Status)
				require.Nil(t, quote.ReferenceComparison)
				return
			}
			require.NotNil(t, quote.ReferenceComparison)
			require.Equal(t, want, quote.ReferenceComparison.State)
			require.Equal(t, before, mustJSONForEvidence(t, entry.PriceReference))
			require.Contains(t, quote.Pending, "supplier_baseline_unverified", "matching declarations are not independent verification")
			require.False(t, row.Dispatchable)
			if mode == "invalid" || mode == "none" || mode == "conflict" {
				require.Empty(t, quote.ReferenceComparison.Components)
				return
			}
			require.Len(t, quote.ReferenceComparison.Components, 4)
			if mode == "matched" {
				require.Equal(t, "0", *quote.ReferenceComparison.Components[2].SupplierPrice)
				require.Equal(t, "0", *quote.ReferenceComparison.Components[2].CatalogPrice)
			}
			if mode == "missing" {
				require.Nil(t, quote.ReferenceComparison.Components[3].SupplierPrice)
			}
			if mode == "catalog" {
				require.Nil(t, quote.ReferenceComparison.Components[3].CatalogPrice)
			}
		})
	}
}

func TestProcurementSourcePricingKeepsDatabaseClockAndReadElapsedBound(t *testing.T) {
	for _, offset := range []time.Duration{-2 * time.Second, 2 * time.Second} {
		t.Run(offset.String(), func(t *testing.T) {
			s, row := procurementSourcePricingFixture(t, `{"gpt-fixture":{"litellm_provider":"openai","mode":"chat","input_cost_per_token":0.000002,"output_cost_per_token":0.00001}}`)
			row.Evidence.AssessedAt = time.Now().UTC().Add(offset)
			until := row.Evidence.AssessedAt.Add(time.Second)
			row.Evidence.Models.ExpiresAt = &until
			s.AddProcurementSourcePricing(row, time.Now())
			require.Equal(t, "partial", row.Evidence.Models.Entries[0].UnitQuote.Status, "host/database skew does not expire a current database snapshot")
			require.Equal(t, until, *row.Evidence.Models.Entries[0].UnitQuote.ExpiresAt)
			s.AddProcurementSourcePricing(row, time.Now().Add(-2*time.Second))
			require.Equal(t, "evidence_expired", row.Evidence.Models.Entries[0].UnitQuote.Status, "the complete read duration conservatively counts against the original deadline")
			require.Empty(t, row.Evidence.Models.Entries[0].UnitQuote.Components)
		})
	}
}

func TestProcurementSourcePricingRejectsMissingOrFutureReadClock(t *testing.T) {
	for _, start := range []time.Time{{}, time.Now().Add(time.Hour)} {
		s, row := procurementSourcePricingFixture(t, `{"gpt-fixture":{"litellm_provider":"openai","mode":"chat","input_cost_per_token":0.000002}}`)
		s.AddProcurementSourcePricing(row, start)
		require.Equal(t, "evidence_expired", row.Evidence.Models.Entries[0].UnitQuote.Status)
		require.Empty(t, row.Evidence.Models.Entries[0].UnitQuote.Components)
	}
}

func TestProcurementSourcePricingUsesTheEarliestSelectionAndModelDeadline(t *testing.T) {
	for _, first := range []string{"selection", "model"} {
		t.Run(first, func(t *testing.T) {
			s, row := procurementSourcePricingFixture(t, `{"gpt-fixture":{"litellm_provider":"openai","mode":"chat","input_cost_per_token":0.000002,"output_cost_per_token":0.00001}}`)
			at := row.Evidence.AssessedAt
			short, long := at.Add(time.Second), at.Add(time.Minute)
			row.Evidence.Selection.ExpiresAt, row.Evidence.Models.ExpiresAt = &short, &long
			if first == "model" {
				row.Evidence.Selection.ExpiresAt, row.Evidence.Models.ExpiresAt = &long, &short
			}
			s.AddProcurementSourcePricing(row, time.Now())
			quote := row.Evidence.Models.Entries[0].UnitQuote
			require.Equal(t, "partial", quote.Status)
			require.True(t, quote.ExpiresAt.Equal(short))
			s.AddProcurementSourcePricing(row, time.Now().Add(-2*time.Second))
			require.Equal(t, "evidence_expired", row.Evidence.Models.Entries[0].UnitQuote.Status)
			require.Empty(t, row.Evidence.Models.Entries[0].UnitQuote.Components)
		})
	}
}

func TestProcurementSourcePricingMissingZeroAndPriorityAreNotSubstituted(t *testing.T) {
	s, row := procurementSourcePricingFixture(t, `{"gpt-fixture":{"litellm_provider":"openai","mode":"chat","input_cost_per_token":0,"output_cost_per_token":0.00001,"input_cost_per_token_priority":0.000004,"output_cost_per_token_priority":0.00002,"cache_read_input_token_cost":null,"cache_creation_input_token_cost":-1}}`)
	row.Evidence.Models.Entries[1].Conclusion = "covered"
	s.AddProcurementSourcePricing(row, time.Now())
	normal := row.Evidence.Models.Entries[0].UnitQuote
	require.Equal(t, "partial", normal.Status)
	require.NotNil(t, normal.Components[0].Amount)
	require.Zero(t, *normal.Components[0].Amount)
	require.Nil(t, normal.Components[2].Amount)
	require.Nil(t, normal.Components[3].Amount)
	fast := row.Evidence.Models.Entries[1].UnitQuote
	require.InDelta(t, 2, *fast.Components[0].Amount, 1e-12)
	require.InDelta(t, 10, *fast.Components[1].Amount, 1e-12)
	require.Nil(t, fast.Components[2].Amount, "priority must not borrow an undeclared cache price")
}

func TestProcurementSourcePricingNeverUsesFamilyFallbackOrOtherVendor(t *testing.T) {
	s, row := procurementSourcePricingFixture(t, `{"gpt-fixture":{"litellm_provider":"anthropic","mode":"chat","input_cost_per_token":0.000002,"output_cost_per_token":0.00001}}`)
	s.AddProcurementSourcePricing(row, time.Now())
	require.Equal(t, "provider_mismatch", row.Evidence.Models.Entries[0].UnitQuote.Status)
	row.Evidence.Models.Entries[0].Model = "gpt-fixture-unknown"
	s.AddProcurementSourcePricing(row, time.Now())
	require.Equal(t, "model_not_exact", row.Evidence.Models.Entries[0].UnitQuote.Status)
	require.Empty(t, row.Evidence.Models.Entries[0].UnitQuote.Components)
}

func TestProcurementSourcePricingIsVersionedAndDoesNotMutateTheCatalog(t *testing.T) {
	s, row := procurementSourcePricingFixture(t, `{"gpt-fixture":{"litellm_provider":"openai","mode":"chat","input_cost_per_token":0.000002,"output_cost_per_token":0.00001,"cache_read_input_token_cost":0,"cache_creation_input_token_cost":0,"long_context_input_token_threshold":1,"long_context_input_cost_multiplier":10}}`)
	before, err := json.Marshal(s.pricingService.pricingData)
	require.NoError(t, err)
	s.AddProcurementSourcePricing(row, time.Now())
	quote := row.Evidence.Models.Entries[0].UnitQuote
	require.Equal(t, "estimated", quote.Status)
	require.InDelta(t, 1, *quote.Components[0].Amount, 1e-12, "per-million is a unit, not a million-token long-context request")
	after, err := json.Marshal(s.pricingService.pricingData)
	require.NoError(t, err)
	require.Equal(t, before, after)
	hash := quote.BaselineHash
	s.AddProcurementSourcePricing(row, time.Now())
	require.Equal(t, hash, row.Evidence.Models.Entries[0].UnitQuote.BaselineHash)
	s.pricingService.pricingData["gpt-fixture"].InputCostPerToken = .000003
	s.AddProcurementSourcePricing(row, time.Now())
	require.NotEqual(t, hash, row.Evidence.Models.Entries[0].UnitQuote.BaselineHash)
	require.InDelta(t, 1.5, *row.Evidence.Models.Entries[0].UnitQuote.Components[0].Amount, 1e-12)
}

func TestProcurementSourcePricingRechecksEvidenceAndNeverUsesCOrSavedRate(t *testing.T) {
	s, row := procurementSourcePricingFixture(t, `{"gpt-fixture":{"litellm_provider":"openai","mode":"chat","input_cost_per_token":0.000002,"output_cost_per_token":0.00001}}`)
	rate := 0.0
	row.Evidence.Selection.EffectiveGroupRate = &rate
	s.AddProcurementSourcePricing(row, time.Now())
	require.Zero(t, *row.Evidence.Models.Entries[0].UnitQuote.Components[0].Amount)
	row.Evidence.Models.ExpiresAt = probeTimePtr(time.Now().Add(-time.Second))
	s.AddProcurementSourcePricing(row, time.Now())
	require.Equal(t, "evidence_expired", row.Evidence.Models.Entries[0].UnitQuote.Status)
	require.Empty(t, row.Evidence.Models.Entries[0].UnitQuote.Components)
	row.Evidence.Models.ExpiresAt = probeTimePtr(time.Now().Add(time.Hour))
	row.Evidence.Selection.EffectiveGroupRate = nil
	s.AddProcurementSourcePricing(row, time.Now())
	require.Equal(t, "rate_unavailable", row.Evidence.Models.Entries[0].UnitQuote.Status)
}

func TestProcurementSourcePricingDeclarationPresenceIsNotZeroOrLooseJSON(t *testing.T) {
	for _, fields := range []string{
		`"cache_read_input_token_cost":null`,
		`"cache_read_input_token_cost":-1`,
		`"Cache_Read_Input_Token_Cost":0.0000002`,
		`"cache_read_input_token_cost":0.0000002,"Cache_Read_Input_Token_Cost":0`,
		`"cache_read_input_token_cost":0,"cache_read_input_token_cost":0.0000002`,
	} {
		t.Run(fields, func(t *testing.T) {
			s, row := procurementSourcePricingFixture(t, fmt.Sprintf(`{"gpt-fixture":{"litellm_provider":"openai","mode":"chat","input_cost_per_token":0.000002,"output_cost_per_token":0.00001,%s}}`, fields))
			s.AddProcurementSourcePricing(row, time.Now())
			require.Nil(t, row.Evidence.Models.Entries[0].UnitQuote.Components[2].Amount)
		})
	}
}

func TestProcurementSourcePricingNativePolicyMismatchNeverInventsAFreeFastTier(t *testing.T) {
	s, row := procurementSourcePricingFixture(t, `{"gpt-fixture":{"litellm_provider":"openai","mode":"chat","input_cost_per_token":0.000002,"output_cost_per_token":0.00001,"input_cost_per_token_priority":0,"output_cost_per_token_priority":0}}`)
	row.Evidence.Models.Entries[1].Conclusion = "covered"
	s.AddProcurementSourcePricing(row, time.Now())
	fast := row.Evidence.Models.Entries[1].UnitQuote
	require.Equal(t, "partial", fast.Status)
	require.Equal(t, "billing_policy_differs", fast.Components[0].Status)
	require.Nil(t, fast.Components[0].Amount)
}

func TestProcurementSourcePricingConcurrentCatalogReloadIsOneCoherentBaseline(t *testing.T) {
	s, row := procurementSourcePricingFixture(t, `{"gpt-fixture":{"litellm_provider":"openai","mode":"chat","input_cost_per_token":0.000002,"output_cost_per_token":0.00001,"cache_read_input_token_cost":0,"cache_creation_input_token_cost":0}}`)
	// Reproduce the original hot-reload contract: replace the map under the
	// same lock, never mutate a returned catalog entry in place.
	one := s.pricingService.pricingData
	two, err := s.pricingService.parsePricingData([]byte(`{"gpt-fixture":{"litellm_provider":"openai","mode":"chat","input_cost_per_token":0.000004,"output_cost_per_token":0.00002,"cache_read_input_token_cost":0,"cache_creation_input_token_cost":0}}`))
	require.NoError(t, err)
	var wait sync.WaitGroup
	wait.Add(1)
	go func() {
		defer wait.Done()
		for i := range 100 {
			s.pricingService.mu.Lock()
			if i%2 == 0 {
				s.pricingService.pricingData = two
			} else {
				s.pricingService.pricingData = one
			}
			s.pricingService.mu.Unlock()
		}
	}()
	for range 100 {
		s.AddProcurementSourcePricing(row, time.Now())
		quote := row.Evidence.Models.Entries[0].UnitQuote
		require.InDelta(t, *quote.Components[0].Amount*5, *quote.Components[1].Amount, 1e-12)
	}
	wait.Wait()
}
