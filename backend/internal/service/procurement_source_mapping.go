package service

import (
	"context"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

var (
	ErrProcurementInventoryTooLarge        = infraerrors.New(422, "PROCUREMENT_INVENTORY_TOO_LARGE", "narrow the supplier search or platform")
	ErrProcurementSourceMappingInvalid     = infraerrors.BadRequest("INVALID_PROCUREMENT_SOURCE_MAPPING", "source mapping fields, platform, or local account/group relation are invalid")
	ErrProcurementSourceMappingConflict    = infraerrors.Conflict("PROCUREMENT_SOURCE_MAPPING_CONFLICT", "source mapping changed or conflicts with an existing route; reload before editing")
	ErrProcurementSourceMappingNotFound    = infraerrors.NotFound("PROCUREMENT_SOURCE_MAPPING_NOT_FOUND", "source mapping does not exist")
	ErrProcurementSourceMappingUnavailable = infraerrors.ServiceUnavailable("PROCUREMENT_SOURCE_MAPPING_UNAVAILABLE", "source mapping inventory is unavailable")
)

const (
	ProcurementSourceConclusionPending = "pending_verification"
	ProcurementSourceConclusionPaused  = "paused"
	ProcurementSourceConclusionBlocked = "blocked"
	ProcurementSourceConclusionStale   = "review_required"
)

// ProcurementSourceMapping is an administrator-only declaration and current
// identity summary. A current route fingerprint is not proof that business
// requests are pinned to the supplier's external group, so Dispatchable is
// deliberately false until a separate evidence-backed contract exists.
type ProcurementSourceMapping struct {
	ID                  int64     `json:"id"`
	SourceSiteID        int64     `json:"site_id"`
	SiteCode            string    `json:"site_code"`
	SiteName            string    `json:"site_name"`
	SiteRevision        int64     `json:"site_revision"`
	Platform            string    `json:"platform"`
	ExternalGroupID     string    `json:"external_group_id"`
	ExternalGroupName   string    `json:"external_group_name"`
	SourceGroupID       int64     `json:"source_group_id"`
	LocalGroupPlatform  string    `json:"local_group_platform"`
	LocalGroupID        int64     `json:"local_group_id"`
	LocalGroupName      string    `json:"local_group_name"`
	LocalGroupStatus    string    `json:"local_group_status"`
	LocalGroupDeleted   bool      `json:"local_group_deleted"`
	SourceGroupEnabled  bool      `json:"source_group_enabled"`
	SourceGroupRevision int64     `json:"source_group_revision"`
	AccountID           int64     `json:"account_id"`
	AccountName         string    `json:"account_name"`
	AccountPlatform     string    `json:"account_platform"`
	AccountStatus       string    `json:"account_status"`
	AccountDeleted      bool      `json:"account_deleted"`
	InLocalGroup        bool      `json:"in_local_group"`
	Enabled             bool      `json:"enabled"`
	Revision            int64     `json:"revision"`
	UpdatedAt           time.Time `json:"updated_at"`
	Conclusion          string    `json:"conclusion"`
	Reasons             []string  `json:"reasons"`
	RouteIdentity       string    `json:"route_identity"`
	SourceIdentity      string    `json:"source_identity"`
	FixedGroupSelection string    `json:"fixed_group_selection"`
	Dispatchable        bool      `json:"dispatchable"`

	Evidence *ProcurementSourceEvidence `json:"evidence"`
}

// In the site view Total counts matching sites. Items contains only the
// requested detail page for one site, never an implicit first selection.
type ProcurementSiteView struct {
	ProblemsOnly bool  `json:"problems_only"`
	SiteID       int64 `json:"site_id"`
	SitePage     int   `json:"site_page"`
}

type ProcurementSiteSummary struct {
	ID        int64    `json:"id"`
	Code      string   `json:"code"`
	Name      string   `json:"name"`
	Platforms []string `json:"platforms"`
	Groups    int      `json:"groups"`
	Rows      int      `json:"rows"`
	Problems  int      `json:"problems"`
	Pending   int      `json:"pending"`
	Paused    int      `json:"paused"`
}

type ProcurementSiteInventory struct {
	ProcurementSiteView
	Platform     string                   `json:"platform"`
	SiteCount    int                      `json:"site_count"`
	Rows         int                      `json:"rows"`
	ProblemSites int                      `json:"problem_sites"`
	Problems     int                      `json:"problems"`
	Sites        []ProcurementSiteSummary `json:"sites"`
}

type ProcurementSourceMappingPage struct {
	Inventory    *ProcurementSiteInventory  `json:"inventory,omitempty"`
	Version      int                        `json:"version"`
	ObservedAt   time.Time                  `json:"observed_at"`
	Items        []ProcurementSourceMapping `json:"items"`
	Total        int64                      `json:"total"`
	Page         int                        `json:"page"`
	PageSize     int                        `json:"page_size"`
	LocalGroupID int64                      `json:"local_group_id,omitempty"`
}

type ProcurementSourceGroupState struct {
	ID       int64 `json:"id"`
	Enabled  bool  `json:"enabled"`
	Revision int64 `json:"revision"`
}

type ProcurementSourceSiteState struct {
	ID       int64  `json:"id"`
	Code     string `json:"code"`
	Name     string `json:"name"`
	Revision int64  `json:"revision"`
}

// ProcurementRegistration describes only the change to a single local binding.
// VersionKey is a comparison value, never authorization or dispatch evidence.
type ProcurementRegistration struct {
	AccountName    string `json:"account_name"`
	LocalGroupName string `json:"local_group_name"`
	AccountID      int64  `json:"account_id"`
	LocalGroupID   int64  `json:"local_group_id"`
	Platform       string `json:"platform"`
	Action         string `json:"action"`
	Mixed          bool   `json:"mixed"`
	MappingID      int64  `json:"mapping_id,omitempty"`
	VersionKey     string `json:"version_key,omitempty"`
}

// ProcurementClaimAccount is an ordered selection receipt. Missing or deleted
// accounts are represented by their requested ID alone, never a substitute.
type ProcurementClaimAccount struct {
	AccountID        int64  `json:"account_id"`
	Name             string `json:"name,omitempty"`
	Platform         string `json:"platform,omitempty"`
	CatalogSupported *bool  `json:"catalog_supported,omitempty"`
	MappingID        int64  `json:"mapping_id,omitempty"`
	SiteCode         string `json:"site_code,omitempty"`
	SiteName         string `json:"site_name,omitempty"`
	ExternalGroupID  string `json:"external_group_id,omitempty"`
}

type ProcurementSourceMappingRepository interface {
	ListProcurementClaims(context.Context, []int64) ([]ProcurementClaimAccount, error)
	ReviewProcurementRegistration(context.Context, string, int64, int64) (*ProcurementRegistration, error)
	ListProcurementSourceMappings(context.Context, string, string, int, int, int64, ...ProcurementSiteView) (*ProcurementSourceMappingPage, error)
	GetProcurementSourceMapping(context.Context, int64) (*ProcurementSourceMapping, error)
	CreateProcurementSourceMapping(context.Context, domain.ProcurementSourceMappingCommand) (*ProcurementSourceMapping, error)
	RenameProcurementSourceSite(context.Context, int64, domain.ProcurementSupplierSiteRenameCommand) (*ProcurementSourceSiteState, error)
	DeleteProcurementSourceSite(context.Context, int64, int64, bool) error
	SetProcurementSourceMappingEnabled(context.Context, int64, int64, bool, bool) (*ProcurementSourceMapping, error)
	SetProcurementSourceGroupEnabled(context.Context, int64, int64, bool, bool) (*ProcurementSourceGroupState, error)
	DeleteProcurementSourceGroup(context.Context, int64, int64, bool) error
	DeleteProcurementSourceMapping(context.Context, int64, int64, bool) error
}

func (s *ChannelService) ProcurementSourceMappingRepository() (ProcurementSourceMappingRepository, error) {
	if s != nil {
		if repo, ok := s.repo.(ProcurementSourceMappingRepository); ok {
			return repo, nil
		}
	}
	return nil, ErrProcurementSourceMappingUnavailable
}
