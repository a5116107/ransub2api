package admin

import (
	"context"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// SupplyOverview is read-only; errors never expose configuration or SQL.
func (h *ChannelHandler) SupplyOverview(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
	defer cancel()
	out, err := h.channelService.SupplyOverview(ctx, h.keyCapacityReader)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, out)
}

// SupplyAccountImpact never infers an all-accounts selection or splits a batch:
// two accounts can be the last two members of the same product.
func (h *ChannelHandler) SupplyAccountImpact(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	q, err := url.ParseQuery(c.Request.URL.RawQuery)
	ids, ok := supplySelectionIDs(q)
	if err != nil || !ok {
		response.BadRequest(c, "invalid account selection")
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 6*time.Second)
	defer cancel()
	out, err := h.channelService.SupplyAccountImpact(ctx, ids)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, out)
}

func supplySelectionIDs(q url.Values) ([]int64, bool) {
	if len(q["timezone"]) > 1 {
		return nil, false
	}
	delete(q, "timezone") // added to GETs by the admin client
	if len(q) != 1 || len(q["ids"]) != 1 {
		return nil, false
	}
	parts := strings.SplitN(q.Get("ids"), ",", service.SupplyImpactLimit+1)
	ids := make([]int64, len(parts))
	for i, part := range parts {
		id, err := strconv.ParseInt(part, 10, 64)
		if err != nil || strconv.FormatInt(id, 10) != part {
			return nil, false
		}
		ids[i] = id
	}
	return ids, true
}
