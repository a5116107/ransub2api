package service

import (
	"sort"
	"time"
)

// SupplyOverviewRow is one reviewed scope of one product, reduced to the
// operator-facing state. Read-only; derived from management previews.
type SupplyOverviewRow struct {
	ProductID     int64       `json:"product_id"`
	AccountID     int64       `json:"account_id"`
	PublicModel   string      `json:"public_model"`
	State         SupplyState `json:"state"`
	EffectiveRate *string     `json:"effective_rate"`
	Reason        string      `json:"reason,omitempty"`
	ValidUntil    *time.Time  `json:"valid_until"`
}

type SupplyOverviewLine struct {
	Platform   string              `json:"platform"`
	MinRate    *string             `json:"min_rate"`
	MaxRate    *string             `json:"max_rate"`
	Unbounded  bool                `json:"unbounded"`
	Invalid    bool                `json:"invalid"`
	ProductIDs []int64             `json:"product_ids"`
	NoSources  bool                `json:"no_sources"`
	Rows       []SupplyOverviewRow `json:"rows"`
}

type SupplyOverview struct {
	Dispatchable bool                 `json:"dispatchable"`
	ObservedAt   time.Time            `json:"observed_at"`
	Counts       map[SupplyState]int  `json:"counts"`
	Lines        []SupplyOverviewLine `json:"lines"`
	Failed       []int64              `json:"failed_product_ids,omitempty"`
}

// BuildSupplyOverview groups preview scopes by derived line. A product
// without a preview is reported in Failed, never silently dropped.
func BuildSupplyOverview(groups []Group, previews map[int64]*ProcurementManagementPreview, at time.Time, window time.Duration) *SupplyOverview {
	out := &SupplyOverview{ObservedAt: at, Lines: []SupplyOverviewLine{}, Counts: map[SupplyState]int{
		SupplyStatePending: 0, SupplyStateVerifying: 0, SupplyStateSellable: 0,
		SupplyStateObserving: 0, SupplyStateDisabled: 0,
	}}
	policies := make(map[int64]*ProcurementPolicy, len(groups))
	for i := range groups {
		policies[groups[i].ID] = groups[i].ProcurementPolicy
	}
	for _, line := range DeriveSupplyLines(groups) {
		view := SupplyOverviewLine{Platform: line.Platform, MinRate: line.MinRate, MaxRate: line.MaxRate, Unbounded: line.Unbounded, Invalid: line.Invalid, ProductIDs: line.ProductIDs, NoSources: line.NoSources, Rows: []SupplyOverviewRow{}}
		for _, id := range line.ProductIDs {
			preview := previews[id]
			if preview == nil {
				out.Failed = append(out.Failed, id)
				continue
			}
			want := ProcurementEvaluatedGatesVersion(policies[id])
			reviews := preview.ScopeReviews
			if preview.Version == 3 {
				reviews = make([]ProcurementScopeClassification, len(preview.Scopes))
				for index, selection := range preview.Scopes {
					reviews[index].ProfitPreviewRequestScope = selection.Request
				}
				if preview.Reconciliation != nil {
					for _, change := range preview.Reconciliation.Changes {
						for _, check := range change.Checks {
							if check.ScopeIndex < 0 || check.ScopeIndex >= len(reviews) || check.Review == nil {
								continue
							}
							selection := preview.Scopes[check.ScopeIndex].Request
							if check.Review.AccountID == selection.AccountID && check.Review.PublicModel == selection.PublicModel && check.Review.Scope == selection.Scope {
								reviews[check.ScopeIndex] = *check.Review
							}
						}
					}
				}
			}
			for index, scope := range reviews {
				var gates *ProcurementEvaluatedGatesPreview
				if scope.Product != nil {
					gates = scope.Product.EvaluatedGates
				}
				row := SupplyOverviewRow{ProductID: id, AccountID: scope.AccountID, PublicModel: scope.PublicModel, State: DeriveSupplyState(gates, want, at, window), EffectiveRate: scope.EffectiveRate, Reason: scope.Reason}
				// Reuse the authoritative membership/qualification observation.
				// Passing price/quality gates alone does not put an account in a product.
				if row.State == SupplyStateSellable || row.State == SupplyStateObserving {
					current := preview.CurrentSupply
					qualified := false
					if current != nil && current.Version == 1 && current.State == "observed" && !current.Dispatchable &&
						current.GroupID == id && policies[id] != nil && current.PolicyRevision == policies[id].Revision &&
						!current.ReadCompletedAt.IsZero() && !current.ReadCompletedAt.After(at) && current.ExpiresAt.After(at) {
						for _, member := range current.Scopes {
							if member.ScopeIndex == index && member.AccountID == scope.AccountID && member.State == "qualified_member" {
								qualified = true
								break
							}
						}
					}
					if !qualified {
						row.State, row.Reason = SupplyStateVerifying, "qualified_membership_unconfirmed"
					}
				}
				if gates != nil && (gates.ValidUntil == nil || !gates.ValidUntil.After(at)) && row.State == SupplyStateVerifying {
					row.Reason = "evidence_expired_or_unavailable"
				}
				if gates != nil {
					row.ValidUntil = gates.ValidUntil
					if row.Reason == "" {
						row.Reason = gates.Reason
					}
				}
				out.Counts[row.State]++
				view.Rows = append(view.Rows, row)
			}
		}
		out.Lines = append(out.Lines, view)
	}
	sort.Slice(out.Failed, func(i, j int) bool { return out.Failed[i] < out.Failed[j] })
	return out
}
