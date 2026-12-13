package service

import (
	"context"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
)

// SupplyObservingWindow marks all-passed evidence that expires soon.
const SupplyObservingWindow = 10 * time.Minute

// SupplyOverview reads saved memberships through the existing read-only
// management preview; it never saves, reconciles or prepares automation.
func (s *ChannelService) SupplyOverview(ctx context.Context, capacity UpstreamKeyCapacityReader) (*SupplyOverview, error) {
	if _, scoped := ObserverGroupIDs(ctx); scoped || adminaccess.RestrictedFromContext(ctx) != nil {
		return nil, ErrObserverScope
	}
	if s == nil || s.groupRepo == nil {
		return nil, ErrProcurementManagementUnavailable
	}
	repo, err := s.ProcurementManagementRepository()
	if err != nil {
		return nil, err
	}
	groups, err := s.groupRepo.ListActive(ctx)
	if err != nil {
		return nil, ErrProcurementManagementUnavailable
	}
	// Ordinary supplier groups have no product policy and no saved review.
	// Do not report those as failed sales products or evaluate them on every read.
	products := make([]Group, 0, len(groups))
	for i := range groups {
		if groups[i].ProcurementPolicy != nil || groups[i].ProfitControlEnabled {
			products = append(products, groups[i])
		}
	}
	groups = products
	previews := make(map[int64]*ProcurementManagementPreview, len(groups))
	for i := range groups {
		if err := ctx.Err(); err != nil {
			return nil, ErrProcurementManagementUnavailable
		}
		preview, err := repo.PreviewProcurementManagement(ctx, groups[i].ID, nil, ProcurementManagementEvidence{
			ReviewSaved: true, Pricing: s.ProcurementComponentPrice,
			ObserveKeyCapacity: func(ctx context.Context, accounts []Account) map[int64]UpstreamKeyCapacity {
				return ObserveAccountUpstreamKeyCapacity(ctx, capacity, accounts)
			},
		})
		if err == nil && preview != nil {
			previews[groups[i].ID] = preview
		}
	}
	if ctx.Err() != nil {
		return nil, ErrProcurementManagementUnavailable
	}
	// A preview may have expired while later products were being read.
	return BuildSupplyOverview(groups, previews, time.Now(), SupplyObservingWindow), nil
}
