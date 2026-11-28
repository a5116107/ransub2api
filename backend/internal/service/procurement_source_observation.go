package service

import (
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
)

type ProcurementSourceObservationSelection struct {
	ID            int64 `json:"id"`
	Revision      int64 `json:"revision"`
	GroupRevision int64 `json:"group_revision"`
	SiteRevision  int64 `json:"site_revision"`
}

func (s *ProcurementSourceObservationSelection) Valid() bool {
	return s != nil && s.ID > 0 && s.ID <= domain.MaxProcurementPolicyRevision &&
		s.Revision > 0 && s.Revision <= domain.MaxProcurementPolicyRevision &&
		s.GroupRevision > 0 && s.GroupRevision <= domain.MaxProcurementPolicyRevision &&
		s.SiteRevision > 0 && s.SiteRevision <= domain.MaxProcurementPolicyRevision
}

// This is a link to current saved monitoring evidence, not business-routing,
// price, model identity or automatic-product admission certification.
type ProcurementSourceObservation struct {
	Version int `json:"version"`
	ProcurementSourceObservationSelection
	State        string     `json:"state"`
	Selection    string     `json:"selection"`
	ValidUntil   *time.Time `json:"valid_until"`
	Dispatchable bool       `json:"dispatchable"`
}

func AssessProcurementSourceObservation(row *ProcurementSourceMapping, expected ProcurementSourceObservationSelection, request ProfitPreviewRequestScope, at time.Time) *ProcurementSourceObservation {
	out := &ProcurementSourceObservation{Version: 1, ProcurementSourceObservationSelection: expected, State: "source_unavailable", Selection: "unavailable"}
	if row == nil {
		return out
	}
	out.ProcurementSourceObservationSelection = ProcurementSourceObservationSelection{ID: row.ID, Revision: row.Revision, GroupRevision: row.SourceGroupRevision, SiteRevision: row.SiteRevision}
	if !expected.Valid() || out.ProcurementSourceObservationSelection != expected {
		out.State = "mapping_changed"
		return out
	}
	e := row.Evidence
	if row.RouteIdentity != "current" || !row.Enabled || !row.SourceGroupEnabled || row.AccountDeleted || row.LocalGroupDeleted ||
		!row.InLocalGroup || row.AccountStatus != StatusActive || row.LocalGroupStatus != StatusActive ||
		row.Platform != row.AccountPlatform || row.Platform != row.LocalGroupPlatform || e == nil || e.Version != 1 {
		return out
	}
	out.Selection = e.Selection.Status
	if (e.Selection.Status != "supplier_declared" && e.Selection.Status != "receipt_confirmed") || e.Selection.GroupID != row.ExternalGroupID ||
		e.Models.Status != "declared" || at.Before(e.AssessedAt) || e.Selection.ExpiresAt == nil || e.Models.ExpiresAt == nil ||
		!at.Before(*e.Selection.ExpiresAt) || !at.Before(*e.Models.ExpiresAt) {
		return out
	}
	out.State = "scope_unconfirmed"
	if request.AccountID != row.AccountID || request.PublicModel != request.Scope.Model || !billingApplicabilityScopeShapeKnown(request.Scope) {
		return out
	}
	// Stream is explicitly selected by the caller, then checked independently
	// by the native monitoring assessors. The price declaration does not imply
	// either stream mode was observed, nor does an excluded price block reading.
	for _, entry := range e.Models.Entries {
		if entry.Context != "all" || entry.Model != request.Scope.Model || entry.Protocol != request.Scope.Protocol ||
			entry.ServiceTier != request.Scope.ServiceTier || entry.ReasoningEffort != request.Scope.ReasoningEffort ||
			entry.ReasoningSummary != request.Scope.ReasoningSummary || entry.TextVerbosity != request.Scope.TextVerbosity ||
			entry.IncludeEncryptedContent != request.Scope.IncludeEncryptedContent {
			continue
		}
		out.State = "matching"
		until := *e.Selection.ExpiresAt
		if e.Models.ExpiresAt.Before(until) {
			until = *e.Models.ExpiresAt
		}
		out.ValidUntil = &until
		break
	}
	return out
}
