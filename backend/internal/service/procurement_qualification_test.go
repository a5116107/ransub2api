//go:build unit

package service

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/stretchr/testify/require"
)

func procurementQualificationFixture(t *testing.T) (*ProcurementPreviewCommand, *Group, *Account, ProcurementScopeClassification, time.Time) {
	t.Helper()
	channels, in := procurementTerminalTextFixture(t)
	at := time.Now()
	in.EvaluatedAt, in.ReadStarted = at, at
	in.ProductPreview.PriceValidUntil = probeTimePtr(at.Add(ProcurementPreviewTTL))
	in.Request.Scope.Stream = true
	policy := procurementCachePolicy()
	policy.TextCost, policy.Quality, policy.ModelBehavior, policy.Availability, policy.SourceGroupIDs = "required", "current_answer", "answer_fingerprint", "current_state", []int64{11}
	in.Product.ProcurementPolicy = policy
	in.Product.ProcurementSources = &domain.ProcurementSourceSnapshot{Version: 1, ProductGroupID: in.Product.ID, PolicyRevision: policy.Revision, GroupIDs: []int64{11}, AccountIDs: []int64{in.Account.ID}}
	r := ClassifyProcurementScope(&domain.ProcurementCatalog{Version: 1, Buckets: []domain.ProcurementBucket{}}, in.Account, in.Request, at, in.Product, true)
	selection := &ProcurementSourceObservationSelection{ID: 2, Revision: 3, GroupRevision: 4, SiteRevision: 5}
	r.SourceObservation = &ProcurementSourceObservation{Version: 1, ProcurementSourceObservationSelection: *selection, State: "matching", Reason: "source_scope_matching", Selection: "receipt_confirmed", ValidUntil: probeTimePtr(at.Add(time.Minute))}
	p := r.Product
	p.Version, p.SourceObservation = 3, r.SourceObservation
	p.SourceApproval = &ProcurementSourceGroupApprovalPreview{Version: 1, MappingID: selection.ID, LocalGroupID: 11, State: "pass"}
	in.ProductPreview = p
	p.ComponentPrice = channels.ProcurementComponentPrice(t.Context(), in)
	require.Equal(t, "pass", p.ComponentPrice.State)
	until := at.Add(15 * time.Second)
	r.Quality = &QualityScopeEvidence{Version: 1, Status: "pass", Reason: "all_rules_passed", ModelIdentity: "unknown", EvaluatedAt: at, ValidUntil: &until, RuleCount: 1, ConfirmedRules: 1, Samples: 1, ValidSamples: 1,
		Rules: []QualityScopeRuleEvidence{{PlanID: 3, Status: "pass", Reason: "all_samples_passed", Samples: 1, ValidSamples: 1, ValidUntil: &until}}}
	scope := r.Scope
	r.Quality.ModelBehavior = &ModelBehaviorScopeEvidence{Version: 1, AccountID: r.AccountID, Scope: &scope, Status: "pass", Reason: "answer_fingerprint_passed", AnswerState: "pass", FingerprintState: "consistent", FingerprintPlanID: 4, FingerprintResultID: 41, ModelIdentity: "unknown", EvaluatedAt: at, ValidUntil: &until}
	r.Availability = &AvailabilityScopeEvidence{Version: 1, Status: "pass", Reason: "all_rules_passed", EvaluatedAt: at, ValidUntil: &until, RuleCount: 1, ConfirmedRules: 1}
	rate := .9
	cache := &ProcurementCacheScopeEvidence{Version: 1, AccountID: r.AccountID, Scope: scope, State: "current", Reason: "observation_current", Source: "synthetic_upstream_reported_usage", EvaluatedAt: at, ValidUntil: &until, PlanID: 5, ResultID: 51, WarmRounds: 2, TokenHitRate: &rate, RequestHitRate: &rate}
	p.AssessEvidence(policy, r.Quality, r.Availability, cache, at)
	require.Equal(t, "pass", p.EvaluatedGates.State)
	command := &ProcurementPreviewCommand{Requests: []ProfitPreviewRequestScope{in.Request}, ProductGroupID: &in.Product.ID, SourceMapping: selection, EvaluateCandidate: true}
	return command, in.Product, in.Account, r, at
}

func TestProcurementQualificationCompleteEvidence(t *testing.T) {
	command, product, account, row, at := procurementQualificationFixture(t)
	row.AssessQualification(command, product, account, at)
	require.Equal(t, "qualified", row.Qualification)
	e := row.QualificationEvidence
	require.NotNil(t, e)
	require.Equal(t, row.Scope, e.Scope)
	require.Equal(t, "unknown", e.ModelIdentity)
	require.Equal(t, row.PublicModel, e.PublicModel)
	require.Equal(t, command.SourceMapping, e.SourceMapping)
	require.False(t, e.Dispatchable)
	require.Empty(t, e.UnmetGates)
	require.Equal(t, at.Add(15*time.Second), *e.ValidUntil)
	*e.ValidUntil = at.Add(time.Hour)
	require.Equal(t, at.Add(15*time.Second), *row.Product.EvaluatedGates.ValidUntil)
	for _, key := range procurementQualificationGateKeys {
		command, product, account, current, now := procurementQualificationFixture(t)
		for _, g := range current.Product.EvaluatedGates.Gates {
			if g.Key == key {
				*g.ValidUntil = now.Add(time.Second)
			}
		}
		current.Product.EvaluatedGates.ValidUntil = probeTimePtr(now.Add(time.Second))
		current.AssessQualification(command, product, account, now)
		require.Equal(t, "qualified", current.Qualification, key)
		require.Equal(t, now.Add(time.Second), *current.QualificationEvidence.ValidUntil, key)
	}
}

func TestProcurementQualificationNeverBorrowsPartialOrOtherScope(t *testing.T) {
	for _, scenario := range []string{"legacy", "profit-disabled", "no-cost", "no-behavior", "no-cache", "no-availability", "no-sources", "draft", "profit-draft", "user-price", "missing-source", "invalid-source", "wrong-product", "wrong-policy", "wrong-account", "wrong-scope", "wrong-cache", "wrong-behavior", "future-clock", "missing-gates", "duplicate-gate", "bad-deadline", "long-deadline", "missing-component", "old-cost", "paused", "availability-failed", "cache-unknown", "expired", "price-expired", "source-not-approved", "model-disabled"} {
		t.Run(scenario, func(t *testing.T) {
			command, product, account, row, at := procurementQualificationFixture(t)
			want := "pending"
			switch scenario {
			case "legacy":
				product.ProcurementPolicy.Version, product.ProcurementPolicy.Cache, want = 9, nil, "not_evaluated"
			case "profit-disabled":
				product.ProfitControlEnabled, want = false, "not_evaluated"
			case "no-cost":
				product.ProcurementPolicy.TextCost, want = "not_required", "not_evaluated"
			case "no-behavior":
				product.ProcurementPolicy.ModelBehavior, want = "not_required", "not_evaluated"
			case "no-cache":
				product.ProcurementPolicy.Cache = &domain.ProcurementCacheRequirement{Mode: "not_required"}
				want = "not_evaluated"
			case "no-availability":
				product.ProcurementPolicy.Availability, want = "not_required", "not_evaluated"
			case "no-sources":
				product.ProcurementPolicy.SourceGroupIDs, want = nil, "not_evaluated"
			case "draft":
				command.PolicyDraft, want = product.ProcurementPolicy.Clone(), "not_evaluated"
			case "profit-draft":
				command.ProfitDraft, want = &ProcurementProfitDraft{}, "not_evaluated"
			case "user-price":
				id := int64(9)
				command.SaleUserID, want = &id, "not_evaluated"
			case "missing-source":
				command.SourceMapping = nil
			case "invalid-source":
				command.SourceMapping.Revision = 0
			case "wrong-product":
				id := product.ID + 1
				command.ProductGroupID = &id
			case "wrong-policy":
				row.Product.PolicyRevision++
			case "wrong-account":
				account.ID++
			case "wrong-scope":
				row.Scope.Stream = false
			case "wrong-cache":
				row.Product.Cache.Evidence.Scope.Model = "another-model"
			case "wrong-behavior":
				row.Quality.ModelBehavior.AccountID++
			case "future-clock":
				at = at.Add(-time.Second)
			case "missing-gates":
				row.Product.EvaluatedGates.Gates = nil
			case "duplicate-gate":
				row.Product.EvaluatedGates.Gates = append(row.Product.EvaluatedGates.Gates, row.Product.EvaluatedGates.Gates[0])
			case "bad-deadline":
				row.Product.EvaluatedGates.ValidUntil = probeTimePtr(at.Add(20 * time.Second))
			case "long-deadline":
				for i := range row.Product.EvaluatedGates.Gates {
					row.Product.EvaluatedGates.Gates[i].ValidUntil = probeTimePtr(at.Add(time.Hour))
				}
				row.Product.EvaluatedGates.ValidUntil = probeTimePtr(at.Add(time.Hour))
			case "model-disabled":
				product.ModelAllowlist.Enabled = true
				product.ModelAllowlist.Models = []string{"another-model"}
				want = "blocked"
			case "missing-component":
				row.Product.ComponentPrice = nil
			case "old-cost":
				row.Product.ComponentPrice.Version = 1
			default:
				key, state := "account_controls", "fail"
				if scenario == "availability-failed" {
					key = "availability"
				}
				if scenario == "cache-unknown" {
					key, state = "cache", "unknown"
				}
				if scenario == "expired" {
					key, state = "model_behavior", "pass"
				}
				if scenario == "price-expired" {
					key, state = "price", "pass"
				}
				if scenario == "source-not-approved" {
					key = "source_group"
				}
				for i := range row.Product.EvaluatedGates.Gates {
					g := &row.Product.EvaluatedGates.Gates[i]
					if g.Key == key {
						g.State = state
						if state == "unknown" {
							g.ValidUntil = nil
						}
						if scenario == "expired" || scenario == "price-expired" {
							g.ValidUntil = &at
						}
					}
				}
				if state == "fail" {
					want = "blocked"
				}
			}
			row.AssessQualification(command, product, account, at)
			require.Equal(t, want, row.Qualification)
			if want == "not_evaluated" {
				require.Nil(t, row.QualificationEvidence)
				return
			}
			require.NotEmpty(t, row.QualificationEvidence.UnmetGates)
			if want == "blocked" {
				require.NotNil(t, row.QualificationEvidence.ValidUntil)
				require.True(t, row.QualificationEvidence.ValidUntil.After(at))
			} else {
				require.Nil(t, row.QualificationEvidence.ValidUntil)
			}
			require.False(t, row.QualificationEvidence.Dispatchable)
		})
	}
}

func TestProcurementQualificationRecoversWithoutChangingAuthority(t *testing.T) {
	command, product, account, row, at := procurementQualificationFixture(t)
	before, err := json.Marshal(account)
	require.NoError(t, err)
	row.AssessQualification(command, product, account, at)
	require.Equal(t, "qualified", row.Qualification)
	row.Product.EvaluatedGates.Gates[1].State = "fail"
	row.AssessQualification(command, product, account, at)
	require.Equal(t, "blocked", row.Qualification)
	row.Product.EvaluatedGates.Gates[1].State = "pass"
	row.AssessQualification(command, product, account, at)
	require.Equal(t, "qualified", row.Qualification)
	after, err := json.Marshal(account)
	require.NoError(t, err)
	require.Equal(t, string(before), string(after))
}

func TestProcurementQualificationFailurePrecedesUnknownAndExpires(t *testing.T) {
	command, product, account, row, at := procurementQualificationFixture(t)
	for i := range row.Product.EvaluatedGates.Gates {
		gate := &row.Product.EvaluatedGates.Gates[i]
		if gate.Key == "cache" {
			gate.State, gate.ValidUntil = "unknown", nil
		}
		if gate.Key == "availability" {
			gate.State, gate.ValidUntil = "fail", probeTimePtr(at.Add(time.Second))
		}
	}
	row.Product.EvaluatedGates.ValidUntil = probeTimePtr(at.Add(time.Second))
	row.AssessQualification(command, product, account, at)
	require.Equal(t, "blocked", row.Qualification)
	require.Equal(t, []string{"availability", "cache"}, row.QualificationEvidence.UnmetGates)
	require.Equal(t, at.Add(time.Second), *row.QualificationEvidence.ValidUntil)
	row.AssessQualification(command, product, account, at.Add(time.Second))
	require.Equal(t, "pending", row.Qualification)
	require.Nil(t, row.QualificationEvidence.ValidUntil)
}
