package admin

import (
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *AccountHandler) poolAdmin(c *gin.Context) bool {
	c.Header("Cache-Control", "no-store")
	ctx := c.Request.Context()
	if _, observer := service.ObserverGroupIDs(ctx); observer || adminaccess.RestrictedFromContext(ctx) != nil {
		response.Forbidden(c, "Upstream pools require an unrestricted administrator")
		return false
	}
	if h.upstreamBillingProbe == nil || h.concurrencyService == nil {
		response.Error(c, http.StatusServiceUnavailable, "Upstream pools unavailable")
		return false
	}
	return true
}
func (h *AccountHandler) ListUpstreamPools(c *gin.Context) {
	if !h.poolAdmin(c) {
		return
	}
	ctx := c.Request.Context()
	ps, err := h.upstreamBillingProbe.Pools(ctx, 0)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	for i := range ps {
		if err = h.upstreamBillingProbe.PopulatePool(ctx, &ps[i], h.concurrencyService); err != nil {
			response.ErrorFrom(c, err)
			return
		}
	}
	// Channel ownership comes from the existing operations directory. Never
	// store a second, potentially stale channel assignment in a pool document.
	bindings := map[int64]service.UpstreamChannelBinding{}
	ids := []int64{}
	seen := map[int64]struct{}{}
	for _, p := range ps {
		for _, l := range p.Lines {
			if _, duplicate := seen[l.AccountID]; l.AccountID > 0 && !duplicate {
				seen[l.AccountID] = struct{}{}
				ids = append(ids, l.AccountID)
			}
		}
	}
	if len(ids) > 0 {
		if h.upstreamChannels == nil {
			response.Error(c, http.StatusServiceUnavailable, "Upstream channel bindings unavailable")
			return
		}
		repo, e := h.upstreamChannels.UpstreamChannelRepository()
		if e != nil {
			response.ErrorFrom(c, e)
			return
		}
		for len(ids) > 0 {
			n := min(len(ids), 100)
			current, e := repo.ReadUpstreamChannelBindings(ctx, ids[:n])
			if e != nil {
				response.ErrorFrom(c, e)
				return
			}
			for _, b := range current {
				bindings[b.AccountID] = b
			}
			ids = ids[n:]
		}
	}
	response.Success(c, gin.H{"items": ps, "bindings": bindings})
}
