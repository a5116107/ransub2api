package service

import (
	"slices"
	"time"
)

// Evidence eligibility is compiled from the existing same-snapshot gates.
// It is not membership, a capacity lease, model identity or send permission.
type ProcurementQualificationPreview struct {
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
func procurementQualificationConfigured(policy *ProcurementPolicy) bool {
	return policy != nil && policy.Version >= 10 && policy.Validate() == nil && policy.TextCost == "required" &&
		policy.Quality == "current_answer" && policy.ModelBehavior == "answer_fingerprint" && policy.Availability == "current_state" &&
		procurementCacheRequired(policy) && len(policy.SourceGroupIDs) > 0
}

// Called only after the original repository has loaded all evidence at its
// authority clock. No caller-provided verdict, second query or saved green is
// used; drafts and customer-specific simulations do not become pool authority.
func (r *ProcurementScopeClassification) AssessQualification(command *ProcurementPreviewCommand, product *Group, account *Account, at time.Time) {
	r.Qualification, r.QualificationEvidence = "not_evaluated", nil
	if command == nil || product == nil || !product.ProfitControlEnabled || !procurementQualificationConfigured(product.ProcurementPolicy) ||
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
	if p != nil && p.CatalogRevision != nil {
		revision := *p.CatalogRevision
		e.CatalogRevision = &revision
	}
	if command.SourceMapping != nil && command.SourceMapping.Valid() {
		selection := *command.SourceMapping
		e.SourceMapping = &selection
	}
	if at.IsZero() || p == nil || command.ProductGroupID == nil || *command.ProductGroupID != product.ID ||
		p.GroupID != product.ID || p.PolicyRevision != e.PolicyRevision || p.PriceBasis != "group_default" ||
		p.SaleUserID != nil || account == nil || account.ID != r.AccountID || !billingApplicabilityScopeShapeKnown(r.Scope) ||
		!procurementTextCostScopeSupported(product, account, r.PublicModel, &r.Scope) {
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
