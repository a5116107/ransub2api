package service

import (
	"sort"
	"strings"
	"time"
)

// SupplyOverviewProduct describes a sales relationship, not a qualification
// or an available slot. Only internal account IDs and labels are returned; never credentials.
type SupplyOverviewProduct struct {
	ID                   int64                `json:"id"`
	Name                 string               `json:"name"`
	Platform             string               `json:"platform"`
	RateMultiplier       float64              `json:"rate_multiplier"`
	Downstream           string               `json:"downstream"` // key, subscription, none (configuration only)
	Management           string               `json:"management"`
	HasSavedScopes       bool                 `json:"has_saved_scopes"`
	BoundAccounts        int                  `json:"bound_accounts"`
	EnabledAccounts      int                  `json:"enabled_accounts"` // active and schedulable, not a health check
	ProfitControlEnabled bool                 `json:"profit_control_enabled"`
	Risks                *SupplyProductRisks  `json:"risks,omitempty"`
	Review               *SupplyProductReview `json:"review,omitempty"`
	Policy               *ProcurementPolicy   `json:"-"`
	ManagementRevision   int64                `json:"-"`
}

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
	Dispatchable bool                    `json:"dispatchable"`
	ObservedAt   time.Time               `json:"observed_at"`
	Products     []SupplyOverviewProduct `json:"products"`
	Counts       map[SupplyState]int     `json:"counts"`
	Lines        []SupplyOverviewLine    `json:"lines"`
	Failed       []int64                 `json:"failed_product_ids,omitempty"`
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
						(preview.State == nil || preview.State.GroupID == id && current.ManagementRevision == preview.State.Revision) &&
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
					if current := preview.CurrentSupply; current != nil && row.ValidUntil != nil && current.ExpiresAt.Before(*row.ValidUntil) && (row.State == SupplyStateSellable || row.State == SupplyStateObserving) {
						row.ValidUntil = &current.ExpiresAt
					}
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

// SupplyProductReview is only the current saved-scope read. A missing review
// does not imply a healthy product, even when an old host returned lines.
type SupplyProductReview struct {
	ExpiresAt time.Time                `json:"expires_at"`
	Scopes    int                      `json:"scopes"`
	Qualified int                      `json:"qualified"`
	Issues    []ProcurementSupplyIssue `json:"issues"`
}

// SupplyLastSource describes one usage row, not a delivery or the current route.
// External identifiers stay decimal strings, including IDs above JS safe integers.
type SupplyLastSource struct {
	ObservedAt      time.Time `json:"observed_at"`
	AccountID       int64     `json:"account_id"`
	Model           string    `json:"model"`
	Status          string    `json:"status"`
	ProviderID      string    `json:"provider_id,omitempty"`
	ProviderName    string    `json:"provider_name,omitempty"`
	SupplierGroupID string    `json:"supplier_group_id,omitempty"`
}

type SupplyProductRisks struct {
	LastSource    *SupplyLastSource     `json:"last_source"`
	ObservedAt    time.Time             `json:"observed_at"`
	UsageSince    time.Time             `json:"usage_since"`
	Partial       bool                  `json:"partial"`
	JudgeRules    int                   `json:"judge_rules"`
	ConflictRules int                   `json:"conflict_rules"`
	ReboundRules  int                   `json:"rebound_rules"`
	Models        []SupplyModelCoverage `json:"models"`
	Rates         []SupplyAccountRate   `json:"rates"`
	Price         *SupplyPriceCheck     `json:"price"`
}

type SupplyModelCoverage struct {
	Model     string `json:"model"`
	Requests  int64  `json:"requests"`
	Promised  bool   `json:"promised"`
	Supported int    `json:"supported"`
	Planned   int    `json:"planned"`
}

type SupplyAccountRate struct {
	AccountID int64    `json:"account_id"`
	Name      string   `json:"name"`
	Saved     *float64 `json:"saved"`
	Effective *float64 `json:"effective"`
	Quote     *float64 `json:"quote"`
}

type SupplyPriceCheck struct {
	Ceiling          float64 `json:"ceiling"`
	LowestCeiling    float64 `json:"lowest_ceiling"`
	Excluded         int     `json:"excluded"`
	ExcludedAtLowest int     `json:"excluded_at_lowest"`
}

// Complete the read-only overview with the same saved rates, peak handling,
// account restrictions and price vetoes as the detailed product preview.
func (r *SupplyProductRisks) Evaluate(input ProfitPreviewGroupInput, plans map[int64][]ScheduledTestPlan) {
	g := input.Group
	positions := make(map[string]int)
	for i, m := range r.Models {
		positions[m.Model] = i
	}
	if g.ModelAllowlistEnabled() {
		for _, name := range g.ModelAllowlist.Models {
			name = strings.TrimSpace(name)
			if name == "" || strings.Contains(name, "*") {
				r.Partial = true
				continue
			}
			index, found := positions[name]
			if !found {
				if len(r.Models) >= 100 {
					r.Partial = true
					continue
				}
				index = len(r.Models)
				positions[name] = index
				r.Models = append(r.Models, SupplyModelCoverage{Model: name})
			}
			r.Models[index].Promised = true
		}
	}
	input.AssumeEnabled = true
	input.Models = nil
	for _, m := range r.Models {
		if g.ModelAllowlist.Allows(m.Model) {
			input.Models = append(input.Models, m.Model)
		}
	}
	report := PreviewProfitAdmission([]ProfitPreviewGroupInput{input}, r.ObservedAt)[0]
	if report.EffectiveGate {
		r.Price = &SupplyPriceCheck{Ceiling: report.ThresholdDefault, LowestCeiling: report.ThresholdMinD}
	}
	byID := make(map[int64]*Account, len(input.Accounts))
	for _, a := range input.Accounts {
		byID[a.ID] = a
	}
	r.Rates = make([]SupplyAccountRate, 0, len(input.Accounts))
	for _, v := range report.Verdicts {
		account := byID[v.AccountID]
		rate := SupplyAccountRate{AccountID: v.AccountID, Name: account.Name, Saved: v.AccountRate, Effective: v.EffectiveRate}
		// A successful, current and group-matched quote is for comparison only.
		if snapshot := currentBillingQuote(account, r.ObservedAt); isUpstreamBillingProbeAccount(account) && snapshot != nil {
			if quote, ok := upstreamBillingRateAt(snapshot.Data, r.ObservedAt); ok {
				rate.Quote = &quote
			}
		}
		r.Rates = append(r.Rates, rate)
		if r.Price != nil {
			if v.Class != ProfitPreviewClassAdmitted {
				r.Price.Excluded++
			}
			if v.Class != ProfitPreviewClassAdmitted || v.RejectedUnderMinD {
				r.Price.ExcludedAtLowest++
			}
		}
		// This measures plan coverage, not successful, current or authentic answers.
		targets := make(map[string]bool)
		for _, plan := range plans[account.ID] {
			cfg := plan.PelicanConfig
			if !plan.Enabled || cfg == nil || cfg.Quality == nil || !isQualityAnswerQuestion(cfg.QuestionKind) {
				continue
			}
			for _, model := range qualityPlanModels(&plan) {
				if strings.TrimSpace(model) != "" {
					targets[AvailabilityModelForAccount(account, model)] = true
				}
			}
		}
		for _, model := range v.SupportedModels {
			entry := &r.Models[positions[model]]
			entry.Supported++
			if mapped := AvailabilityModelForAccount(account, model); mapped != "" && targets[mapped] {
				entry.Planned++
			}
		}
	}
}

// SupplyAccountImpact is a read-only comparison of account switches. It does
// not claim eligibility, capacity, model coverage or independent fallback.
type SupplyAccountImpact struct {
	// Single-account membership snapshot only. Omitted for a batch; an
	// explicit empty array means unassigned, not an older server.
	GroupIDs          *[]int64                   `json:"group_ids,omitempty"`
	AccountIDs        []int64                    `json:"account_ids"`
	ObservedAt        time.Time                  `json:"observed_at"`
	Switches          []SupplyAccountSwitch      `json:"switches"`
	Products          []SupplySwitchProduct      `json:"products"`
	Timers            []SupplyPendingTimer       `json:"timers"`
	Conflicts         []SupplyMembershipConflict `json:"conflicts"`
	HistoryIncomplete bool                       `json:"history_incomplete"`
}

type SupplyAccountSwitch struct {
	AccountID   int64    `json:"account_id"`
	Schedulable bool     `json:"schedulable"`
	Active      bool     `json:"active"`
	Holds       []string `json:"holds,omitempty"`
}

type SupplySwitchProduct struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Selected int    `json:"selected"`
	Enabled  int    `json:"enabled"`
	IfClosed int    `json:"if_closed"`
	IfOpened int    `json:"if_opened"`
}

type SupplyPendingTimer struct {
	AccountID  int64     `json:"account_id"`
	Action     string    `json:"action"`
	Recurrence string    `json:"recurrence"`
	ExecuteAt  time.Time `json:"execute_at"`
}

type SupplyMembershipConflict struct {
	AccountID int64      `json:"account_id"`
	PlanID    int64      `json:"plan_id"`
	GroupID   int64      `json:"group_id"`
	RemovedAt *time.Time `json:"removed_at"`
	JoinedAt  time.Time  `json:"joined_at"`
}
