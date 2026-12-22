package service

import (
	"context"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
)

// SupplyObservingWindow marks all-passed evidence that expires soon.
const SupplyObservingWindow = 10 * time.Minute

type supplyProductReader interface {
	SupplyObservationTime(context.Context) (time.Time, error)
	ListSupplyProducts(context.Context) ([]SupplyOverviewProduct, error)
}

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
	reader, ok := s.groupRepo.(supplyProductReader)
	if !ok || ctx.Err() != nil {
		return nil, ErrProcurementManagementUnavailable
	}
	products, err := reader.ListSupplyProducts(ctx)
	if err != nil {
		return nil, ErrProcurementManagementUnavailable
	}
	// The product roster includes manual sales. Only saved scopes belong in
	// the review lines and five-state counts; manual is not a failed preview.
	reviewCtx, stop := context.WithTimeout(ctx, 12*time.Second)
	defer stop()
	var groups []Group
	previews := make(map[int64]*ProcurementManagementPreview)
	for _, product := range products {
		if !product.HasSavedScopes {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, ErrProcurementManagementUnavailable
		}
		groups = append(groups, Group{ID: product.ID, Platform: product.Platform, ProcurementPolicy: product.Policy})
		// A slow review must not erase the other products or block the entire read.
		if reviewCtx.Err() != nil {
			continue
		}
		one, cancel := context.WithTimeout(reviewCtx, 3*time.Second)
		preview, err := repo.PreviewProcurementManagement(one, product.ID, nil, ProcurementManagementEvidence{
			ReviewSaved: true, Pricing: s.ProcurementComponentPrice,
			ObserveKeyCapacity: func(ctx context.Context, accounts []Account) map[int64]UpstreamKeyCapacity {
				return ObserveAccountUpstreamKeyCapacity(ctx, capacity, accounts)
			},
		})
		completed := err == nil && one.Err() == nil
		cancel()
		if completed && preview != nil && preview.State != nil && preview.State.GroupID == product.ID &&
			preview.State.Mode == product.Management && preview.State.Revision == product.ManagementRevision {
			previews[product.ID] = preview
		}
	}
	if ctx.Err() != nil {
		return nil, ErrProcurementManagementUnavailable
	}
	// Use the same clock as the reviews, including when the app and DB clocks
	// drift. A failed clock read must not extend an earlier qualification.
	clockCtx, cancel := context.WithTimeout(ctx, time.Second)
	at, err := reader.SupplyObservationTime(clockCtx)
	clockFailed := err != nil || at.IsZero() || clockCtx.Err() != nil
	cancel()
	if ctx.Err() != nil {
		return nil, ErrProcurementManagementUnavailable
	}
	if clockFailed {
		at, previews = time.Now(), nil
	}
	out := BuildSupplyOverview(groups, previews, at, SupplyObservingWindow)
	for i := range products {
		p := &products[i]
		p.Review = nil
		preview := previews[p.ID]
		if preview == nil || p.Policy == nil {
			continue
		}
		c := preview.CurrentSupply
		if c == nil || c.Version != 1 || c.State != "observed" || c.Dispatchable || c.GroupID != p.ID || c.ManagementRevision != p.ManagementRevision || c.PolicyRevision != p.Policy.Revision || c.ReadCompletedAt.IsZero() || c.ReadCompletedAt.After(out.ObservedAt) || !c.ExpiresAt.After(out.ObservedAt) || len(c.Scopes) == 0 || len(c.Scopes) != len(preview.Scopes) || c.Issues == nil {
			continue
		}
		review := &SupplyProductReview{Scopes: len(c.Scopes), ExpiresAt: c.ExpiresAt, Issues: c.Issues}
		for index, scope := range c.Scopes {
			if scope.ScopeIndex != index || scope.AccountID != preview.Scopes[index].Request.AccountID {
				review = nil
				break
			}
			if scope.State == "qualified_member" {
				review.Qualified++
			}
		}
		p.Review = review
	}
	out.Products = products
	return out, nil
}

const SupplyImpactLimit = 100

func ValidSupplySelection(ids []int64) bool {
	if len(ids) == 0 || len(ids) > SupplyImpactLimit {
		return false
	}
	seen := make(map[int64]bool, len(ids))
	for _, id := range ids {
		if id <= 0 || id > domain.MaxProcurementPolicyRevision || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

type supplyAccountImpactReader interface {
	ReadSupplyAccountImpact(context.Context, []int64) (*SupplyAccountImpact, error)
}

func (s *ChannelService) SupplyAccountImpact(ctx context.Context, ids []int64) (*SupplyAccountImpact, error) {
	if _, scoped := ObserverGroupIDs(ctx); scoped || adminaccess.RestrictedFromContext(ctx) != nil {
		return nil, ErrObserverScope
	}
	if !ValidSupplySelection(ids) {
		return nil, ErrProcurementCatalogInvalid
	}
	if s == nil {
		return nil, ErrProcurementManagementUnavailable
	}
	reader, ok := s.groupRepo.(supplyAccountImpactReader)
	if !ok || ctx.Err() != nil {
		return nil, ErrProcurementManagementUnavailable
	}
	out, err := reader.ReadSupplyAccountImpact(ctx, ids)
	if errors.Is(err, ErrAccountNotFound) {
		return nil, ErrAccountNotFound
	}
	if err != nil || out == nil || ctx.Err() != nil {
		return nil, ErrProcurementManagementUnavailable
	}
	return out, nil
}
