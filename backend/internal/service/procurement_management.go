package service

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/tidwall/gjson"
)

var (
	ErrProcurementManagementInvalid     = infraerrors.BadRequest("PROCUREMENT_MANAGEMENT_INVALID", "invalid review authorization")
	ErrProcurementManagementConflict    = infraerrors.Conflict("PROCUREMENT_MANAGEMENT_CONFLICT", "review changed or expired; preview again")
	ErrProcurementManagementUnavailable = infraerrors.ServiceUnavailable("PROCUREMENT_MANAGEMENT_UNAVAILABLE", "product management could not be checked")
)

const ProcurementManagementPreviewTTL = 2 * time.Minute

type ProcurementManagementState struct {
	Version                int                                   `json:"version"`
	GroupID                int64                                 `json:"group_id"`
	Revision               int64                                 `json:"revision"`
	Mode                   string                                `json:"mode"`
	CurrentOwned           int                                   `json:"current_owned"`
	RetainedOwned          int                                   `json:"retained_owned"`
	ManualMemberships      int                                   `json:"manual_memberships"`
	Scopes                 []ProcurementMembershipScopeSelection `json:"scopes,omitempty"`
	ScopeState             string                                `json:"scope_state,omitempty"`
	LastRun                *domain.ProcurementMembershipRun      `json:"last_run,omitempty"`
	ApprovedSourceGroupIDs []int64                               `json:"approved_source_group_ids,omitempty"`
}

type ProcurementMembershipReview struct {
	AccountID   int64                         `json:"account_id"`
	AccountName string                        `json:"account_name"`
	Ownership   *domain.AccountGroupOwnership `json:"ownership"`
	Claimable   bool                          `json:"claimable"`
	Reasons     []string                      `json:"reasons"`
	Protections []string                      `json:"protections"`
}

// Scopes identify saved evidence to re-read; clients never submit conclusions.
type ProcurementMembershipScopeSelection struct {
	SourceMapping ProcurementSourceObservationSelection `json:"source_mapping"`
	Request       ProfitPreviewRequestScope             `json:"request"`
}

type ProcurementManagementPreviewCommand struct {
	Version         int                                   `json:"version,omitempty"`
	DiscoverSources bool                                  `json:"discover_sources,omitempty"`
	PrepareAuto     bool                                  `json:"prepare_auto,omitempty"`
	ReviewSaved     bool                                  `json:"review_saved,omitempty"`
	ReconcileSaved  bool                                  `json:"reconcile_saved,omitempty"`
	AccountIDs      []int64                               `json:"account_ids,omitempty"`
	Scopes          []ProcurementMembershipScopeSelection `json:"scopes,omitempty"`
}

// Internal options reuse the native price evaluator, not a caller verdict.
type ProcurementManagementEvidence struct {
	ObserveMembers     bool // membership only, without a Redis capacity read
	ObserveKeyCapacity func(context.Context, []Account) map[int64]UpstreamKeyCapacity
	ExpandedSources    bool
	DiscoverSources    bool
	PrepareAuto        bool
	ReviewSaved        bool
	ReconcileSaved     bool
	Scopes             []ProcurementMembershipScopeSelection
	Pricing            ProcurementComponentPriceEvaluator
}

type ProcurementManagementPreview struct {
	CurrentSupply          *ProcurementSupplyObservation         `json:"current_supply,omitempty"`
	Version                int                                   `json:"version"`
	State                  *ProcurementManagementState           `json:"state"`
	ObservedAt             time.Time                             `json:"observed_at"`
	ExpiresAt              time.Time                             `json:"expires_at"`
	Fingerprint            string                                `json:"fingerprint"`
	CanConfirm             bool                                  `json:"can_confirm"`
	Memberships            []ProcurementMembershipReview         `json:"memberships"`
	Review                 *ProcurementManagementReview          `json:"review"`
	Scopes                 []ProcurementMembershipScopeSelection `json:"scopes,omitempty"`
	ScopeReviews           []ProcurementScopeClassification      `json:"scope_reviews,omitempty"`
	Reconciliation         *ProcurementMembershipReconciliation  `json:"reconciliation,omitempty"`
	ReadCompletedAt        time.Time                             `json:"read_completed_at,omitzero"`
	ApprovedSourceGroupIDs []int64                               `json:"approved_source_group_ids,omitempty"`
}

type ProcurementMembershipMaintainer interface {
	ReconcileProcurementMemberships(context.Context, ProcurementComponentPriceEvaluator) error
}

func (s *ChannelService) ReconcileProcurementMemberships(ctx context.Context) error {
	if s != nil {
		if r, ok := s.repo.(ProcurementMembershipMaintainer); ok {
			return r.ReconcileProcurementMemberships(ctx, s.ProcurementComponentPrice)
		}
	}
	return ErrProcurementManagementUnavailable
}

// A diff of saved authority, never a qualification or a write command.
// A v4 preview confirms manual changes; v5/v6 separately authorize account or
// approved-source maintenance.
type ProcurementMembershipReconciliation struct {
	Version       int                           `json:"version"`
	Scope         string                        `json:"scope"`
	Qualification string                        `json:"qualification"`
	Dispatchable  bool                          `json:"dispatchable"`
	CanApply      bool                          `json:"can_apply"`
	Changes       []ProcurementMembershipChange `json:"changes"`
}

type ProcurementMembershipChange struct {
	AccountID            int64                             `json:"account_id"`
	Operation            string                            `json:"operation"`
	Reason               string                            `json:"reason"`
	GateState            string                            `json:"gate_state"`
	MembershipState      string                            `json:"membership_state"`
	Checks               []ProcurementMembershipScopeCheck `json:"checks"`
	RestorePriority      *int                              `json:"restore_priority,omitempty"`
	RestoreAllowedModels []string                          `json:"restore_allowed_models,omitempty"`
}

type ProcurementMembershipScopeCheck struct {
	ScopeIndex int                             `json:"scope_index"`
	State      string                          `json:"state"`
	Reason     string                          `json:"reason"`
	Review     *ProcurementScopeClassification `json:"review,omitempty"`
}

type ProcurementManagementCommand struct {
	DiscoverSources  bool                                  `json:"discover_sources,omitempty"`
	Version          int                                   `json:"version"`
	Mode             string                                `json:"mode"`
	ExpectedRevision int64                                 `json:"expected_revision"`
	AccountIDs       []int64                               `json:"account_ids,omitempty"`
	ObservedAt       time.Time                             `json:"observed_at,omitzero"`
	Fingerprint      string                                `json:"fingerprint,omitempty"`
	Scopes           []ProcurementMembershipScopeSelection `json:"scopes,omitempty"`
}

type ProcurementManagementRepository interface {
	ReadProcurementManagement(context.Context, int64) (*ProcurementManagementState, error)
	PreviewProcurementManagement(context.Context, int64, []int64, ...ProcurementManagementEvidence) (*ProcurementManagementPreview, error)
	SaveProcurementManagement(context.Context, int64, *ProcurementManagementCommand, ...ProcurementComponentPriceEvaluator) (*ProcurementManagementState, error)
}

func (s *ChannelService) ProcurementManagementRepository() (ProcurementManagementRepository, error) {
	if s != nil {
		if r, ok := s.repo.(ProcurementManagementRepository); ok {
			return r, nil
		}
	}
	return nil, ErrProcurementManagementUnavailable
}

func ValidProcurementManagementIDs(ids []int64) bool {
	if len(ids) == 0 || len(ids) > ProcurementProductImpactAccountLimit {
		return false
	}
	seen := map[int64]bool{}
	for _, id := range ids {
		if id < 1 || id > domain.MaxProcurementPolicyRevision || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

func ParseProcurementManagementPreview(raw []byte) (*ProcurementManagementPreviewCommand, error) {
	value := gjson.ParseBytes(raw)
	fields, valid := procurementUniqueObject(value)
	if len(raw) <= 65536 && gjson.ValidBytes(raw) && valid && procurementCatalogObject(value, "version", "prepare_auto", "discover_sources") && fields["version"].Type == gjson.Number && fields["version"].Raw == "2" && fields["prepare_auto"].Type == gjson.True && fields["discover_sources"].Type == gjson.True {
		return &ProcurementManagementPreviewCommand{Version: 2, PrepareAuto: true, DiscoverSources: true}, nil
	}
	if len(raw) <= 65536 && gjson.ValidBytes(raw) && valid && procurementCatalogObject(value, "prepare_auto", "discover_sources") && fields["prepare_auto"].Type == gjson.True && fields["discover_sources"].Type == gjson.True {
		return &ProcurementManagementPreviewCommand{PrepareAuto: true, DiscoverSources: true}, nil
	}
	if len(raw) <= 65536 && gjson.ValidBytes(raw) && valid && procurementCatalogObject(value, "prepare_auto") && fields["prepare_auto"].Type == gjson.True {
		return &ProcurementManagementPreviewCommand{PrepareAuto: true}, nil
	}
	if len(raw) <= 65536 && gjson.ValidBytes(raw) && valid && procurementCatalogObject(value, "review_saved") && fields["review_saved"].Type == gjson.True {
		return &ProcurementManagementPreviewCommand{ReviewSaved: true}, nil
	}
	if len(raw) <= 65536 && gjson.ValidBytes(raw) && valid && procurementCatalogObject(value, "reconcile_saved") && fields["reconcile_saved"].Type == gjson.True {
		return &ProcurementManagementPreviewCommand{ReconcileSaved: true}, nil
	}
	if len(raw) > 65536 || !gjson.ValidBytes(raw) || !valid || len(fields) < 1 || len(fields) > 2 || fields["account_ids"].Raw == "" {
		return nil, ErrProcurementManagementInvalid
	}
	names := []string{"account_ids"}
	if _, present := fields["scopes"]; present {
		names = append(names, "scopes")
	}
	if !procurementCatalogObject(value, names...) {
		return nil, ErrProcurementManagementInvalid
	}
	var command ProcurementManagementPreviewCommand
	if json.Unmarshal(raw, &command) != nil || !ValidProcurementManagementIDs(command.AccountIDs) {
		return nil, ErrProcurementManagementInvalid
	}
	if _, present := fields["scopes"]; present {
		scopes, err := parseProcurementManagementScopes(fields["scopes"], command.AccountIDs)
		if err != nil {
			return nil, err
		}
		command.Scopes = scopes
	}
	slices.Sort(command.AccountIDs)
	return &command, nil
}

func parseProcurementManagementScopes(value gjson.Result, ids []int64) ([]ProcurementMembershipScopeSelection, error) {
	if !value.IsArray() || len(value.Array()) == 0 || len(value.Array()) > 100 {
		return nil, ErrProcurementManagementInvalid
	}
	scopes := make([]ProcurementMembershipScopeSelection, 0, len(value.Array()))
	for _, item := range value.Array() {
		if !procurementCatalogObject(item, "source_mapping", "request") {
			return nil, ErrProcurementManagementInvalid
		}
		// Reuse the exact source/request parser used by C2.1; no second decoder.
		raw := `{"evaluate_candidate":true,"product_group_id":1,"source_mapping":` + item.Get("source_mapping").Raw + `,"requests":[` + item.Get("request").Raw + `]}`
		parsed, err := ParseProcurementPreviewCommand([]byte(raw))
		if err != nil {
			return nil, ErrProcurementManagementInvalid
		}
		scopes = append(scopes, ProcurementMembershipScopeSelection{SourceMapping: *parsed.SourceMapping, Request: parsed.Requests[0]})
	}
	if !validProcurementManagementScopes(ids, scopes) {
		return nil, ErrProcurementManagementInvalid
	}
	slices.SortFunc(scopes, func(a, b ProcurementMembershipScopeSelection) int {
		aa, _ := json.Marshal(a)
		bb, _ := json.Marshal(b)
		return strings.Compare(string(aa), string(bb))
	})
	return scopes, nil
}

func validProcurementManagementScopes(ids []int64, scopes []ProcurementMembershipScopeSelection) bool {
	if !ValidProcurementManagementIDs(ids) || len(scopes) == 0 || len(scopes) > 100 {
		return false
	}
	covered := make(map[int64]bool, len(ids))
	seen := make(map[string]bool, len(scopes))
	for _, scope := range scopes {
		id := scope.Request.AccountID
		if !scope.SourceMapping.Valid() || !slices.Contains(ids, id) {
			return false
		}
		productID := int64(1)
		raw, err := json.Marshal(ProcurementPreviewCommand{EvaluateCandidate: true, ProductGroupID: &productID, SourceMapping: &scope.SourceMapping, Requests: []ProfitPreviewRequestScope{scope.Request}})
		if err != nil {
			return false
		}
		if _, err := ParseProcurementPreviewCommand(raw); err != nil {
			return false
		}
		key, _ := json.Marshal(scope)
		if seen[string(key)] {
			return false
		}
		seen[string(key)] = true
		covered[id] = true
	}
	return len(covered) == len(ids)
}

// Parse saved scope content through the same bounded native command parser.
// Derive covered account IDs from the stored selection, not current bindings:
// an ordinary manual removal is not a permanent exclusion or lost authority.
func ParseProcurementManagementAuthorization(raw []byte) (*ProcurementManagementPreviewCommand, error) {
	var scopes []ProcurementMembershipScopeSelection
	if len(raw) > 65536 || json.Unmarshal(raw, &scopes) != nil || len(scopes) < 1 || len(scopes) > 100 {
		return nil, ErrProcurementManagementInvalid
	}
	ids := make([]int64, 0, len(scopes))
	for _, scope := range scopes {
		if scope.Request.PublicModel != scope.Request.Scope.Model || !billingApplicabilityScopeShapeKnown(scope.Request.Scope) {
			return nil, ErrProcurementManagementInvalid
		}
		ids = append(ids, scope.Request.AccountID)
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	selected, err := json.Marshal(ids)
	if err != nil {
		return nil, ErrProcurementManagementInvalid
	}
	return ParseProcurementManagementPreview([]byte(`{"account_ids":` + string(selected) + `,"scopes":` + string(raw) + `}`))
}

func ParseProcurementManagementCommand(raw []byte) (*ProcurementManagementCommand, error) {
	var cmd ProcurementManagementCommand
	if len(raw) > 65536 || !gjson.ValidBytes(raw) || gjson.GetBytes(raw, "expected_revision").Type != gjson.Number || json.Unmarshal(raw, &cmd) != nil || cmd.Validate() != nil {
		return nil, ErrProcurementManagementInvalid
	}
	names := []string{"version", "mode", "expected_revision"}
	switch cmd.Mode {
	case "review":
		names = append(names, "account_ids", "observed_at", "fingerprint")
		if cmd.Version == 2 {
			names = append(names, "scopes")
			scopes, err := parseProcurementManagementScopes(gjson.GetBytes(raw, "scopes"), cmd.AccountIDs)
			if err != nil {
				return nil, err
			}
			cmd.Scopes = scopes
		}
	case "reconcile", "auto":
		names = append(names, "observed_at", "fingerprint")
		if cmd.Version >= 5 {
			names = append(names, "discover_sources")
		}
	}
	if !procurementCatalogObject(gjson.ParseBytes(raw), names...) {
		return nil, ErrProcurementManagementInvalid
	}
	slices.Sort(cmd.AccountIDs)
	return &cmd, nil
}

func (c *ProcurementManagementCommand) Validate() error {
	if c == nil || (c.Version < 1 || c.Version > 6) || c.ExpectedRevision < 0 || c.ExpectedRevision >= domain.MaxProcurementPolicyRevision {
		return ErrProcurementManagementInvalid
	}
	if c.DiscoverSources != (c.Version >= 5) || c.Version >= 5 && (c.Mode != "auto" || c.ExpectedRevision < 1 || c.AccountIDs != nil || c.Scopes != nil) {
		return ErrProcurementManagementInvalid
	}
	if c.Version == 1 && c.Scopes != nil || c.Version == 2 && (c.Mode != "review" || !validProcurementManagementScopes(c.AccountIDs, c.Scopes)) || c.Version == 3 && (c.Mode != "reconcile" || c.ExpectedRevision < 1 || c.AccountIDs != nil || c.Scopes != nil) || c.Version == 4 && (c.Mode != "auto" || c.ExpectedRevision < 1 || c.AccountIDs != nil || c.Scopes != nil) {
		return ErrProcurementManagementInvalid
	}
	switch c.Mode {
	case "manual":
		if len(c.AccountIDs) != 0 || c.Fingerprint != "" || !c.ObservedAt.IsZero() {
			return ErrProcurementManagementInvalid
		}
	case "review":
		if !ValidProcurementManagementIDs(c.AccountIDs) || c.ObservedAt.IsZero() || len(c.Fingerprint) != 64 {
			return ErrProcurementManagementInvalid
		}
	case "reconcile":
		if c.Version != 3 || c.ObservedAt.IsZero() || len(c.Fingerprint) != 64 {
			return ErrProcurementManagementInvalid
		}
	case "auto":
		if (c.Version < 4 || c.Version > 6) || c.ObservedAt.IsZero() || len(c.Fingerprint) != 64 {
			return ErrProcurementManagementInvalid
		}
	default:
		return ErrProcurementManagementInvalid
	}
	for _, ch := range c.Fingerprint {
		if ('0' > ch || ch > '9') && ('a' > ch || ch > 'f') {
			return ErrProcurementManagementInvalid
		}
	}
	return nil
}
