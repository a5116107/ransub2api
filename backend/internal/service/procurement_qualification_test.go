//go:build unit

package service

import (
	"encoding/json"
	"fmt"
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

func TestProcurementQualificationRejectsTextBehaviorWithFunctionCache(t *testing.T) {
	command, product, account, row, at := procurementQualificationFixture(t)
	row.AssessQualification(command, product, account, at)
	require.Equal(t, "qualified", row.Qualification)

	// Even a stale all-green summary is not authority for a different capability.
	row.Scope.Version, row.Scope.Capability = 5, "client_function"
	command.Requests[0].Scope = row.Scope
	row.Product.Cache.Evidence.Scope = row.Scope
	require.True(t, billingApplicabilityScopeShapeKnown(row.Scope))
	require.True(t, procurementTextCostScopeSupported(product, account, row.PublicModel, "", &row.Scope, ChannelMappingResult{}))
	require.Equal(t, "text", row.Quality.ModelBehavior.Scope.Capability)
	row.Product.AssessEvidence(product.ProcurementPolicy, row.Quality, row.Availability, row.Product.Cache.Evidence, at)
	require.Equal(t, "pass", row.Product.EvaluatedGates.State)
	require.Equal(t, 9, row.Product.EvaluatedGates.PassedGates)
	row.AssessQualification(command, product, account, at)
	require.Equal(t, "pending", row.Qualification)
	e := row.QualificationEvidence
	require.NotNil(t, e)
	require.Equal(t, "scope_unconfirmed", e.Reason)
	require.Nil(t, e.ValidUntil)
	require.Equal(t, "unknown", e.ModelIdentity)
	require.False(t, e.Dispatchable)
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

func TestProcurementQualificationAccountMappedPriceIsNotAdmission(t *testing.T) {
	command, product, account, row, at := procurementQualificationFixture(t)
	row.PublicModel = "alias-public"
	command.Requests[0].PublicModel = row.PublicModel
	account.Credentials["model_mapping"] = map[string]any{row.PublicModel: row.Scope.Model}
	row.AssessQualification(command, product, account, at)
	require.Equal(t, "pending", row.Qualification)
	require.NotNil(t, row.QualificationEvidence)
	require.Equal(t, "scope_unconfirmed", row.QualificationEvidence.Reason)
	require.Equal(t, procurementQualificationGateKeys, row.QualificationEvidence.UnmetGates)
	require.False(t, row.QualificationEvidence.Dispatchable)
	require.Nil(t, row.QualificationEvidence.ValidUntil)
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

func procurementSupplyFixture(t *testing.T) (*ProcurementManagementPreview, *Group, []Account, map[int64]UpstreamKeyCapacity) {
	t.Helper()
	command, product, account, row, at := procurementQualificationFixture(t)
	row.AssessQualification(command, product, account, at)
	require.Equal(t, "qualified", row.Qualification)
	selection := ProcurementMembershipScopeSelection{SourceMapping: *command.SourceMapping, Request: command.Requests[0]}
	out := &ProcurementManagementPreview{Version: 3, State: &ProcurementManagementState{Version: 3, GroupID: product.ID, Revision: 5, Mode: "auto", ScopeState: "saved"},
		ObservedAt: at, ReadCompletedAt: at.Add(time.Millisecond), ExpiresAt: *row.QualificationEvidence.ValidUntil, Scopes: []ProcurementMembershipScopeSelection{selection},
		Reconciliation: &ProcurementMembershipReconciliation{Version: 1, Scope: "saved_auto_authority", Changes: []ProcurementMembershipChange{{AccountID: account.ID, MembershipState: "current_revision", Operation: "retain", GateState: "pass",
			Checks: []ProcurementMembershipScopeCheck{{ScopeIndex: 0, State: "pass", Review: &row}}}}}}
	return out, product, []Account{*account}, map[int64]UpstreamKeyCapacity{account.ID: capacityFixture(4, 1)}
}

func TestProcurementCurrentSupplySeparatesQualificationMembershipAndCapacity(t *testing.T) {
	for _, scenario := range []string{"qualified", "manual", "other_revision", "missing", "unknown-owner", "full", "no-capacity", "bad-capacity", "blocked", "pending", "no-review"} {
		t.Run(scenario, func(t *testing.T) {
			out, product, accounts, capacity := procurementSupplyFixture(t)
			change := &out.Reconciliation.Changes[0]
			review := change.Checks[0].Review
			want := "qualified_member"
			switch scenario {
			case "manual", "other_revision":
				change.MembershipState, change.Operation = scenario, "protected"
			case "missing":
				change.MembershipState, change.Operation = "missing", "restore"
				accounts, want = nil, "awaiting_membership"
			case "unknown-owner":
				change.MembershipState, want = "unknown", "unconfirmed"
			case "full":
				capacity[accounts[0].ID] = capacityFixture(4, 4)
			case "no-capacity":
				capacity = nil
			case "bad-capacity":
				value := capacity[accounts[0].ID]
				value.Remaining = new(int64(4))
				capacity[accounts[0].ID] = value
			case "blocked":
				review.Qualification, review.QualificationEvidence.State, want = "blocked", "blocked", "evidence_failed"
			case "pending":
				review.Qualification, review.QualificationEvidence.State, review.QualificationEvidence.ValidUntil, want = "pending", "pending", nil, "evidence_pending"
			case "no-review":
				change.Checks[0].Review, want = nil, "evidence_pending"
			}
			before, err := json.Marshal(out)
			require.NoError(t, err)
			out.ObserveCurrentSupply(product, accounts, capacity)
			observation := out.CurrentSupply
			require.NotNil(t, observation)
			require.Equal(t, "observed", observation.State)
			require.Equal(t, "session_affinity_native_allocation", observation.SelectionPolicy)
			require.False(t, observation.Dispatchable)
			require.Len(t, observation.Scopes, 1)
			got := observation.Scopes[0]
			require.Equal(t, want, got.State)
			wantLines := &ProcurementSupplyLines{}
			if want == "qualified_member" {
				wantLines.QualifiedMembers, wantLines.DistinctLines = 1, 1
			}
			require.Equal(t, wantLines, observation.Lines, "qualification counts never multiply by capacity or depend on writer ownership")
			if scenario == "full" {
				require.Equal(t, "full", got.UpstreamKeyCapacity.State, "a full Key never rewrites the qualification verdict")
			}
			if scenario == "no-capacity" || scenario == "bad-capacity" || scenario == "missing" {
				require.Nil(t, got.UpstreamKeyCapacity)
			}
			if got.UpstreamKeyCapacity != nil {
				*got.UpstreamKeyCapacity.Remaining = 100
				require.NotEqualValues(t, 100, *capacity[got.AccountID].Remaining)
			}
			out.CurrentSupply = nil
			after, err := json.Marshal(out)
			require.NoError(t, err)
			require.Equal(t, string(before), string(after), "observing never changes membership actions, proofs or a confirmation token")
		})
	}
}

func TestProcurementCurrentSupplyRejectsExpiredAndDifferentScope(t *testing.T) {
	for _, scenario := range []string{"expired", "backwards-clock", "future-evidence", "expired-evidence", "policy", "product", "account", "public-model", "protocol", "effort", "mapping", "dispatchable", "pool-preview", "duplicate-check", "missing-check", "duplicate-account", "missing-member"} {
		t.Run(scenario, func(t *testing.T) {
			out, product, accounts, capacity := procurementSupplyFixture(t)
			e := out.Reconciliation.Changes[0].Checks[0].Review.QualificationEvidence
			switch scenario {
			case "expired":
				out.ReadCompletedAt = out.ExpiresAt
			case "backwards-clock":
				out.ReadCompletedAt = out.ObservedAt.Add(-time.Second)
			case "future-evidence":
				e.EvaluatedAt = out.ReadCompletedAt.Add(time.Second)
			case "expired-evidence":
				e.ValidUntil = &out.ReadCompletedAt
			case "policy":
				e.PolicyRevision++
			case "product":
				e.GroupID++
			case "account":
				e.AccountID++
			case "public-model":
				out.Scopes[0].Request.PublicModel = "other-model"
			case "protocol":
				out.Scopes[0].Request.Scope.Protocol = "responses_ws"
			case "effort":
				out.Scopes[0].Request.Scope.ReasoningEffort = "high"
			case "mapping":
				out.Scopes[0].SourceMapping.Revision++
			case "dispatchable":
				e.Dispatchable = true
			case "pool-preview":
				e.ReviewedPoolID = 9
			case "duplicate-check":
				change := &out.Reconciliation.Changes[0]
				change.Checks = append(change.Checks, change.Checks[0])
			case "missing-check":
				out.Reconciliation.Changes[0].Checks = nil
			case "duplicate-account":
				accounts = append(accounts, accounts[0])
			case "missing-member":
				accounts = nil
			}
			out.ObserveCurrentSupply(product, accounts, capacity)
			require.NotNil(t, out.CurrentSupply)
			for _, scope := range out.CurrentSupply.Scopes {
				require.NotEqual(t, "qualified_member", scope.State)
			}
			if out.CurrentSupply.State == "observed" {
				require.Equal(t, &ProcurementSupplyLines{}, out.CurrentSupply.Lines)
			} else {
				require.Nil(t, out.CurrentSupply.Lines, "expired or invalid reads must not retain old counts")
			}
			if scenario == "expired" {
				require.Equal(t, "expired", out.CurrentSupply.State)
			}
		})
	}
}

func TestProcurementCurrentSupplyLinesDeduplicateConfiguredRoutes(t *testing.T) {
	for _, scenario := range []string{"same-config", "different-key", "same-key-different-group"} {
		t.Run(scenario, func(t *testing.T) {
			out, product, accounts, capacity := procurementSupplyFixture(t)
			accounts[0].Credentials = map[string]any{"api_key": "fixture-route-secret-A", "base_url": "https://route.invalid"}
			other := accounts[0]
			other.ID++
			switch scenario {
			case "different-key":
				other.Credentials = map[string]any{"api_key": "fixture-route-secret-B", "base_url": "https://route.invalid"}
			case "same-key-different-group":
				other.Credentials = map[string]any{"api_key": "fixture-route-secret-A", "base_url": "https://route.invalid",
					"header_overrides": map[string]any{"X-Sub2API-Group-ID": "99"}}
			}
			accounts = append(accounts, other)
			cloneReview := func() *ProcurementScopeClassification {
				raw, err := json.Marshal(out.Reconciliation.Changes[0].Checks[0].Review)
				require.NoError(t, err)
				var clone ProcurementScopeClassification
				require.NoError(t, json.Unmarshal(raw, &clone))
				return &clone
			}
			// A second approved model on the same account is not another line.
			secondModel := out.Scopes[0]
			secondModel.Request.PublicModel, secondModel.Request.Scope.Model = "second-model", "second-model"
			secondReview := cloneReview()
			secondReview.PublicModel, secondReview.Scope = secondModel.Request.PublicModel, secondModel.Request.Scope
			secondReview.QualificationEvidence.PublicModel, secondReview.QualificationEvidence.Scope = secondReview.PublicModel, secondReview.Scope
			out.Scopes = append(out.Scopes, secondModel)
			out.Reconciliation.Changes[0].Checks = append(out.Reconciliation.Changes[0].Checks, ProcurementMembershipScopeCheck{ScopeIndex: 1, State: "pass", Review: secondReview})
			// A duplicate account may have independent membership, but an identical
			// static Key/route is still one configuration, not another backup.
			secondAccount := out.Scopes[0]
			secondAccount.Request.AccountID = other.ID
			otherReview := cloneReview()
			otherReview.AccountID, otherReview.QualificationEvidence.AccountID = other.ID, other.ID
			out.Scopes = append(out.Scopes, secondAccount)
			out.Reconciliation.Changes = append(out.Reconciliation.Changes, ProcurementMembershipChange{AccountID: other.ID, MembershipState: "manual", Operation: "protected", GateState: "pass",
				Checks: []ProcurementMembershipScopeCheck{{ScopeIndex: 2, State: "pass", Review: otherReview}}})
			before, err := json.Marshal(out)
			require.NoError(t, err)
			out.ObserveCurrentSupply(product, accounts, capacity)
			wantDistinct := 1
			if scenario != "same-config" {
				wantDistinct = 2
			}
			require.Equal(t, &ProcurementSupplyLines{QualifiedMembers: 2, DistinctLines: wantDistinct}, out.CurrentSupply.Lines)
			require.False(t, out.CurrentSupply.Dispatchable)
			raw, err := json.Marshal(out.CurrentSupply)
			require.NoError(t, err)
			for _, private := range []string{"fixture-route-secret-A", "fixture-route-secret-B", "https://route.invalid", fmt.Sprintf("%x", AccountRouteFingerprint(&accounts[0]))} {
				require.NotContains(t, string(raw), private, "only counts, never route identities, enter the response")
			}
			out.CurrentSupply = nil
			after, err := json.Marshal(out)
			require.NoError(t, err)
			require.Equal(t, string(before), string(after), "line observation never changes writer actions or qualification evidence")
		})
	}
}

func TestProcurementCurrentSupplyIssuesGroupOnlyCurrentScope(t *testing.T) {
	for _, scenario := range []string{"gates", "full", "missing", "unknown-capacity", "wrong-scope", "expired-evidence", "model-access", "missing-review", "expired", "clear"} {
		t.Run(scenario, func(t *testing.T) {
			out, product, accounts, capacity := procurementSupplyFixture(t)
			change := &out.Reconciliation.Changes[0]
			original := change.Checks[0].Review
			selection := out.Scopes[0]
			selection.Request.PublicModel, selection.Request.Scope.Model = "second-model", "second-model"
			out.Scopes = append(out.Scopes, selection)
			raw, err := json.Marshal(original)
			require.NoError(t, err)
			var second ProcurementScopeClassification
			require.NoError(t, json.Unmarshal(raw, &second))
			second.PublicModel, second.Scope = selection.Request.PublicModel, selection.Request.Scope
			second.QualificationEvidence.PublicModel, second.QualificationEvidence.Scope = second.PublicModel, second.Scope
			change.Checks = append(change.Checks, ProcurementMembershipScopeCheck{ScopeIndex: 1, State: "pass", Review: &second})
			want := `[]`
			switch scenario {
			case "gates":
				for _, check := range change.Checks {
					r := check.Review
					r.Qualification, r.QualificationEvidence.State = "blocked", "blocked"
					r.QualificationEvidence.UnmetGates = []string{"cache", "availability"}
					for i := range r.Product.EvaluatedGates.Gates {
						g := &r.Product.EvaluatedGates.Gates[i]
						if g.Key == "cache" {
							g.State = "fail"
						}
						if g.Key == "availability" {
							g.State, g.ValidUntil = "unknown", nil
						}
					}
				}
				want = `[{"kind":"cache","state":"failed","scope_indices":[0,1]},{"kind":"availability","state":"pending","scope_indices":[0,1]}]`
			case "full":
				capacity[accounts[0].ID] = capacityFixture(4, 4)
				want = `[{"kind":"key_capacity_full","state":"attention","scope_indices":[0,1]}]`
			case "missing":
				change.MembershipState, accounts = "missing", nil
				want = `[{"kind":"membership_missing","state":"attention","scope_indices":[0,1]}]`
			case "unknown-capacity":
				capacity = nil
				want = `[{"kind":"key_capacity_unknown","state":"pending","scope_indices":[0,1]}]`
			case "wrong-scope":
				original.QualificationEvidence.Scope.Protocol = "responses_ws_v2"
				original.QualificationEvidence.UnmetGates = []string{"cache"}
				want = `[{"kind":"scope_unconfirmed","state":"pending","scope_indices":[0]}]`
			case "expired-evidence":
				original.QualificationEvidence.ValidUntil = &out.ReadCompletedAt
				want = `[{"kind":"evidence_expired","state":"pending","scope_indices":[0]}]`
			case "model-access":
				original.Qualification, original.QualificationEvidence.State = "blocked", "blocked"
				original.QualificationEvidence.Reason, original.QualificationEvidence.UnmetGates = "model_not_allowed", []string{"model_access"}
				want = `[{"kind":"model_access","state":"failed","scope_indices":[0]}]`
			case "missing-review":
				change.Checks[0].Review = nil
				want = `[{"kind":"evidence_unavailable","state":"pending","scope_indices":[0]}]`
			case "expired":
				out.ReadCompletedAt = out.ExpiresAt
				want = `null`
			}
			before, err := json.Marshal(out)
			require.NoError(t, err)
			out.ObserveCurrentSupply(product, accounts, capacity)
			raw, err = json.Marshal(out.CurrentSupply)
			require.NoError(t, err)
			var fields map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(raw, &fields))
			require.Contains(t, fields, "issues", "old backends must remain distinguishable from a current empty result")
			require.JSONEq(t, want, string(fields["issues"]))
			out.CurrentSupply = nil
			after, err := json.Marshal(out)
			require.NoError(t, err)
			require.Equal(t, string(before), string(after), "issues never change the original writer or confirmation")
		})
	}
}
