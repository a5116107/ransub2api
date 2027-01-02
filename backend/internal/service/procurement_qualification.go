package service

import (
	"slices"
	"strings"
	"time"
)

// Evidence eligibility is compiled from the existing same-snapshot gates.
// It is not membership, a capacity lease, model identity or send permission.
type ProcurementQualificationPreview struct {
	ReviewedPoolID  int64                                  `json:"reviewed_pool_id,string,omitempty"`
	Version         int                                    `json:"version"`
	State           string                                 `json:"state"`
	Reason          string                                 `json:"reason"`
	AccountID       int64                                  `json:"account_id"`
	GroupID         int64                                  `json:"group_id"`
	PolicyRevision  int64                                  `json:"policy_revision"`
	CatalogRevision *int64                                 `json:"catalog_revision,omitempty"`
	PublicModel     string                                 `json:"public_model"`
	SourceMapping   *ProcurementSourceObservationSelection `json:"source_mapping,omitempty"`
	Scope           AvailabilityRequestScope               `json:"scope"`
	EvaluatedAt     time.Time                              `json:"evaluated_at"`
	ValidUntil      *time.Time                             `json:"valid_until"`
	UnmetGates      []string                               `json:"unmet_gates"`
	ModelIdentity   string                                 `json:"model_identity"`
	Dispatchable    bool                                   `json:"dispatchable"`
}

var procurementQualificationGateKeys = []string{"price", "account_controls", "answer_quality", "availability", "component_price", "model_behavior", "source_registration", "source_group", "cache"}

// A deliberately complete profile is required. Partial/legacy configurations
// keep their original review contract; this projection never enables a gate.
func ProcurementQualificationConfigured(policy *ProcurementPolicy) bool {
	return policy != nil && policy.Version >= 10 && policy.Validate() == nil && policy.TextCost == "required" &&
		policy.Quality == "current_answer" && policy.ModelBehavior == "answer_fingerprint" && policy.Availability == "current_state" &&
		procurementCacheRequired(policy) && len(policy.SourceGroupIDs) > 0
}

// Called only after the original repository has loaded all evidence at its
// authority clock. No caller-provided verdict, second query or saved green is
// used; drafts and customer-specific simulations do not become pool authority.
func (r *ProcurementScopeClassification) AssessQualification(command *ProcurementPreviewCommand, product *Group, account *Account, at time.Time) {
	r.Qualification, r.QualificationEvidence = "not_evaluated", nil
	if command == nil || product == nil || !product.ProfitControlEnabled || !ProcurementQualificationConfigured(product.ProcurementPolicy) ||
		command.PolicyDraft != nil || command.ProfitDraft != nil || command.SaleUserID != nil {
		return
	}
	e := &ProcurementQualificationPreview{Version: 1, State: "pending", Reason: "evidence_unavailable", AccountID: r.AccountID,
		GroupID: product.ID, PolicyRevision: product.ProcurementPolicy.Revision, PublicModel: r.PublicModel, Scope: r.Scope, EvaluatedAt: at,
		UnmetGates: []string{}, ModelIdentity: "unknown"}
	e.Scope.ConnectionScope = ""
	r.QualificationEvidence = e
	defer func() { r.Qualification = e.State }()
	p := r.Product
	if p != nil && p.AccountControls != nil {
		e.ReviewedPoolID = p.AccountControls.reviewedPoolID
	}
	if p != nil && p.CatalogRevision != nil {
		revision := *p.CatalogRevision
		e.CatalogRevision = &revision
	}
	if command.SourceMapping != nil && command.SourceMapping.Valid() {
		selection := *command.SourceMapping
		e.SourceMapping = &selection
	}
	// This read model has no same-snapshot mapping witness for all nine gates.
	// A verified account/channel mapped price alone cannot promote its scope.
	if at.IsZero() || p == nil || command.ProductGroupID == nil || *command.ProductGroupID != product.ID ||
		p.GroupID != product.ID || p.PolicyRevision != e.PolicyRevision || p.PriceBasis != "group_default" ||
		p.SaleUserID != nil || account == nil || account.ID != r.AccountID || r.PublicModel != r.Scope.Model || !billingApplicabilityScopeShapeKnown(r.Scope) ||
		!procurementTextCostScopeSupported(product, account, r.PublicModel, "", &r.Scope, ChannelMappingResult{}) {
		e.Reason, e.UnmetGates = "scope_unconfirmed", slices.Clone(procurementQualificationGateKeys)
		return
	}
	block := func(reason string) {
		e.State, e.Reason = "blocked", reason
		until := at.Add(ProcurementPreviewTTL)
		if p.EvaluatedGates != nil && p.EvaluatedGates.ValidUntil != nil && p.EvaluatedGates.ValidUntil.After(at) && p.EvaluatedGates.ValidUntil.Before(until) {
			until = *p.EvaluatedGates.ValidUntil
		}
		e.ValidUntil = &until
	}
	// These are the original group/account model restrictions used by review
	// and selection, not new mutable flags on the account.
	if !product.ModelAllowlist.Allows(r.PublicModel) || !account.IsModelAllowedInGroup(&product.ID, r.PublicModel) || !account.IsModelSupported(r.PublicModel) {
		block("model_not_allowed")
		e.UnmetGates = []string{"model_access"}
		return
	}
	gates := p.EvaluatedGates
	if gates == nil || !gates.EvaluatedAt.Equal(at) {
		e.UnmetGates = slices.Clone(procurementQualificationGateKeys)
		return
	}
	// Use the actual explanations in the original order, preserving failure
	// precedence. Missing gates stay unknown instead of being counted as pass.
	failed := false
	var deadline *time.Time
	for _, key := range procurementQualificationGateKeys {
		index := slices.IndexFunc(gates.Gates, func(g ProcurementEvaluatedGatePreview) bool { return g.Key == key })
		if index < 0 {
			e.UnmetGates = append(e.UnmetGates, key)
			continue
		}
		gate := gates.Gates[index]
		if gate.State != "pass" || gate.ValidUntil == nil || !gate.ValidUntil.After(at) {
			e.UnmetGates = append(e.UnmetGates, key)
			failed = failed || gate.State == "fail" && gate.ValidUntil != nil && gate.ValidUntil.After(at)
		}
		if gate.ValidUntil != nil && (deadline == nil || gate.ValidUntil.Before(*deadline)) {
			until := *gate.ValidUntil
			deadline = &until
		}
	}
	if failed {
		block("evidence_failed")
		return
	}
	if len(e.UnmetGates) > 0 {
		return
	}
	if e.SourceMapping == nil || r.SourceObservation == nil || p.SourceObservation == nil ||
		*r.SourceObservation != *p.SourceObservation || r.SourceObservation.ProcurementSourceObservationSelection != *command.SourceMapping ||
		r.Quality == nil || r.Quality.ModelBehavior == nil || r.Quality.ModelBehavior.AccountID != r.AccountID ||
		r.Quality.ModelBehavior.Scope == nil || *r.Quality.ModelBehavior.Scope != r.Scope || p.Cache == nil || p.Cache.Evidence == nil ||
		p.Cache.Evidence.AccountID != r.AccountID || p.Cache.Evidence.Scope != r.Scope {
		e.Reason, e.UnmetGates = "scope_unconfirmed", slices.Clone(procurementQualificationGateKeys)
		return
	}
	// Strict cost coverage cannot be supplied by a v1 base-context annotation.
	if p.ComponentPrice == nil || p.ComponentPrice.Version != 2 || p.ComponentPrice.Reason != "text_charge_envelope_covered" ||
		p.ComponentPrice.BillingModel != r.Scope.Model || gates.Version != 12 || gates.State != "pass" || gates.RequiredGates != len(procurementQualificationGateKeys) ||
		len(gates.Gates) != gates.RequiredGates || gates.PassedGates != gates.RequiredGates || gates.ValidUntil == nil || deadline == nil ||
		!gates.ValidUntil.Equal(*deadline) || !deadline.After(at) || deadline.After(at.Add(ProcurementPreviewTTL)) {
		e.Reason, e.UnmetGates = "scope_unconfirmed", []string{"component_price"}
		return
	}
	e.State, e.Reason = "qualified", "all_supply_evidence_passed"
	until := *gates.ValidUntil
	e.ValidUntil = &until
}

// Current supply describes saved scope evidence and actual membership, not a
// global primary, a slot reservation or permission to send. Session ownership
// and new-session allocation remain with the native scheduler.
type ProcurementSupplyObservation struct {
	Version            int                      `json:"version"`
	State              string                   `json:"state"`
	Source             string                   `json:"source"`
	SelectionPolicy    string                   `json:"selection_policy"`
	GroupID            int64                    `json:"group_id"`
	ManagementRevision int64                    `json:"management_revision"`
	PolicyRevision     int64                    `json:"policy_revision"`
	ObservedAt         time.Time                `json:"observed_at"`
	ReadCompletedAt    time.Time                `json:"read_completed_at"`
	ExpiresAt          time.Time                `json:"expires_at"`
	Dispatchable       bool                     `json:"dispatchable"`
	Scopes             []ProcurementSupplyScope `json:"scopes"`
	Issues             []ProcurementSupplyIssue `json:"issues"`
	Lines              *ProcurementSupplyLines  `json:"lines,omitempty"`
}

// Counts only. Route identity derives from credentials and proxy settings, so
// the fingerprint stays an in-memory key and is never serialized or logged.
// Distinct configurations do not prove independent providers, cache domains,
// per-model backups or free capacity.
type ProcurementSupplyLines struct {
	QualifiedMembers int `json:"qualified_members"`
	DistinctLines    int `json:"distinct_lines"`
	UnknownIdentity  int `json:"unknown_identity"`
}

// Reasons are grouped only inside this product's already validated snapshot.
// Scope references are not independent accounts, Key pools or capacity units.
type ProcurementSupplyIssue struct {
	Kind         string `json:"kind"`
	State        string `json:"state"`
	ScopeIndices []int  `json:"scope_indices"`
}

type ProcurementSupplyScope struct {
	// Comparable only inside this product's read. A shared dependency is
	// evidence of concentration, not proof of independent alternatives.
	registeredSiteID    int64
	keyPool             int
	AccountID           int64                `json:"account_id"`
	ScopeIndex          int                  `json:"scope_index"`
	State               string               `json:"state"`
	Reason              string               `json:"reason"`
	MembershipState     string               `json:"membership_state"`
	UpstreamKeyCapacity *UpstreamKeyCapacity `json:"upstream_key_capacity,omitempty"`
}

// Called inside the original SQL snapshot after its final authority clock read.
// Key occupancy has its own Redis observation time and is never merged into the
// evidence verdict or the member-maintenance/confirmation concurrency token.
func (r *ProcurementManagementPreview) ObserveCurrentSupply(product *Group, accounts []Account, capacity map[int64]UpstreamKeyCapacity) {
	if r == nil {
		return
	}
	r.CurrentSupply = nil
	if product == nil || product.ProcurementPolicy == nil || r.State == nil || r.State.GroupID != product.ID ||
		r.Version != 3 || r.State.Version < 2 || r.State.ScopeState != "saved" || r.Reconciliation == nil ||
		len(r.Scopes) > 1000 || len(accounts) > 1000 {
		return
	}
	out := &ProcurementSupplyObservation{Version: 1, State: "unavailable", Source: "saved_product_scope", SelectionPolicy: "session_affinity_native_allocation",
		GroupID: product.ID, ManagementRevision: r.State.Revision, PolicyRevision: product.ProcurementPolicy.Revision,
		ObservedAt: r.ObservedAt, ReadCompletedAt: r.ReadCompletedAt, ExpiresAt: r.ExpiresAt, Scopes: []ProcurementSupplyScope{}}
	r.CurrentSupply = out
	if r.ObservedAt.IsZero() || r.ReadCompletedAt.IsZero() || r.ReadCompletedAt.Before(r.ObservedAt) {
		return
	}
	if !r.ExpiresAt.After(r.ReadCompletedAt) {
		out.State = "expired"
		return
	}
	members := make(map[int64]*Account, len(accounts))
	for i := range accounts {
		a := &accounts[i]
		if a.ID <= 0 || members[a.ID] != nil {
			return
		}
		members[a.ID] = a
	}
	seen := make(map[int]bool, len(r.Scopes))
	checks := make(map[int]ProcurementMembershipScopeCheck, len(r.Scopes))
	rows := make([]ProcurementSupplyScope, 0, len(r.Scopes))
	for _, change := range r.Reconciliation.Changes {
		for _, check := range change.Checks {
			if check.ScopeIndex < 0 || check.ScopeIndex >= len(r.Scopes) || seen[check.ScopeIndex] {
				return
			}
			selection := r.Scopes[check.ScopeIndex]
			if selection.Request.AccountID != change.AccountID {
				return
			}
			seen[check.ScopeIndex] = true
			checks[check.ScopeIndex] = check
			row := ProcurementSupplyScope{AccountID: change.AccountID, ScopeIndex: check.ScopeIndex,
				MembershipState: change.MembershipState, State: "evidence_pending", Reason: "evidence_unavailable"}
			if value, ok := capacity[change.AccountID]; ok && members[change.AccountID] != nil && validUpstreamKeyCapacity(value) {
				owned := cloneUpstreamKeyCapacity(value)
				row.UpstreamKeyCapacity = &owned
			}
			review := check.Review
			if review != nil && review.QualificationEvidence != nil {
				e := review.QualificationEvidence
				scope := review.Scope
				scope.ConnectionScope = ""
				if e.Version != 1 || e.Dispatchable || e.ReviewedPoolID != 0 || e.AccountID != change.AccountID || e.GroupID != product.ID ||
					e.PolicyRevision != product.ProcurementPolicy.Revision || e.PublicModel != selection.Request.PublicModel ||
					e.Scope != scope || scope != selection.Request.Scope || e.SourceMapping == nil || *e.SourceMapping != selection.SourceMapping ||
					e.EvaluatedAt.IsZero() || e.EvaluatedAt.After(r.ReadCompletedAt) || review.AccountID != change.AccountID ||
					review.PublicModel != selection.Request.PublicModel || review.Qualification != e.State {
					row.State, row.Reason = "unconfirmed", "scope_unconfirmed"
				} else if e.ValidUntil != nil && e.ValidUntil.After(r.ReadCompletedAt) {
					switch e.State {
					case "blocked":
						row.State, row.Reason = "evidence_failed", "evidence_failed"
					case "qualified":
						switch change.MembershipState {
						case "missing":
							row.State, row.Reason = "awaiting_membership", "membership_missing"
						case "current_revision", "manual", "other_revision":
							if members[change.AccountID] != nil {
								row.State, row.Reason = "qualified_member", "qualified_and_in_product"
							}
						default:
							row.State, row.Reason = "unconfirmed", "ownership_unknown"
						}
					}
				} else if e.ValidUntil != nil {
					row.Reason = "evidence_expired"
				}
			}
			if row.State == "qualified_member" {
				// A known local alias is useful even without an occupancy read.
				row.keyPool = capacity[change.AccountID].Pool
				if review.Product != nil {
					approval := review.Product.SourceApproval
					if approval != nil && approval.Version == 1 && approval.State == "pass" && approval.MappingID == selection.SourceMapping.ID {
						row.registeredSiteID = approval.registeredSiteID
					}
				}
			}
			rows = append(rows, row)
		}
	}
	if len(seen) != len(r.Scopes) {
		return
	}
	slices.SortFunc(rows, func(a, b ProcurementSupplyScope) int { return a.ScopeIndex - b.ScopeIndex })
	out.State, out.Scopes = "observed", rows
	out.Issues = []ProcurementSupplyIssue{}
	lines, routes, counted := &ProcurementSupplyLines{}, make(map[[32]byte]struct{}), make(map[int64]bool)
	for _, row := range rows {
		if row.State != "qualified_member" || counted[row.AccountID] {
			continue
		}
		counted[row.AccountID] = true
		lines.QualifiedMembers++
		if fp := AccountRouteFingerprint(members[row.AccountID]); fp == ([32]byte{}) {
			lines.UnknownIdentity++
		} else {
			routes[fp] = struct{}{}
		}
	}
	lines.DistinctLines = len(routes)
	out.Lines = lines
	groups := make(map[string]int)
	add := func(kind, state string, index int) {
		key := state + ":" + kind
		if existing, ok := groups[key]; ok {
			indices := &out.Issues[existing].ScopeIndices
			if len(*indices) == 0 || (*indices)[len(*indices)-1] != index {
				*indices = append(*indices, index)
			}
			return
		}
		groups[key] = len(out.Issues)
		out.Issues = append(out.Issues, ProcurementSupplyIssue{Kind: kind, State: state, ScopeIndices: []int{index}})
	}
	for _, row := range rows {
		switch row.State {
		case "qualified_member":
			if row.UpstreamKeyCapacity == nil || row.UpstreamKeyCapacity.State == "unknown" {
				add("key_capacity_unknown", "pending", row.ScopeIndex)
			} else if row.UpstreamKeyCapacity.State == "full" {
				add("key_capacity_full", "attention", row.ScopeIndex)
			}
		case "awaiting_membership":
			add("membership_missing", "attention", row.ScopeIndex)
		case "unconfirmed":
			add("scope_unconfirmed", "pending", row.ScopeIndex)
		default:
			if row.Reason == "evidence_expired" {
				add("evidence_expired", "pending", row.ScopeIndex)
				continue
			}
			review, explained := checks[row.ScopeIndex].Review, false
			if review != nil && review.QualificationEvidence != nil {
				for _, key := range review.QualificationEvidence.UnmetGates {
					if !slices.Contains(procurementQualificationGateKeys, key) && key != "model_access" {
						continue
					}
					state := "pending"
					if row.State == "evidence_failed" {
						if key == "model_access" && review.QualificationEvidence.Reason == "model_not_allowed" {
							state = "failed"
						} else if p := review.Product; p != nil && p.EvaluatedGates != nil && p.EvaluatedGates.EvaluatedAt.Equal(review.QualificationEvidence.EvaluatedAt) {
							for _, gate := range p.EvaluatedGates.Gates {
								if gate.Key == key && gate.State == "fail" && gate.ValidUntil != nil && gate.ValidUntil.After(out.ReadCompletedAt) {
									state = "failed"
								}
							}
						}
					}
					add(key, state, row.ScopeIndex)
					explained = true
				}
			}
			if !explained {
				add("evidence_unavailable", "pending", row.ScopeIndex)
			}
		}
	}
	severity := map[string]int{"failed": 0, "attention": 1, "pending": 2}
	slices.SortFunc(out.Issues, func(a, b ProcurementSupplyIssue) int {
		if delta := severity[a.State] - severity[b.State]; delta != 0 {
			return delta
		}
		return strings.Compare(a.Kind, b.Kind)
	})
}
