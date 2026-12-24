package handler

import (
	"encoding/json"
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *UserHandler) GetMyAgentGroupRates(c *gin.Context) {
	id, ok := collaborationActor(c, service.ErrAgentRequired)
	if !ok {
		return
	}
	items, err := h.affiliateService.GetMyAgentGroupRates(c.Request.Context(), id)
	if !response.ErrorFrom(c, err) {
		response.Success(c, items)
	}
}

func (h *UserHandler) UpdateMyAgentSellMultiplier(c *gin.Context) {
	id, ok := collaborationActor(c, service.ErrAgentRequired)
	if !ok {
		return
	}
	group, ok := positivePathID(c, "group_id")
	if !ok {
		return
	}
	var n json.Number
	if !httputil.DecodeFields(c, map[string]any{"sell_multiplier": &n}) {
		response.BadRequest(c, "Expected sell_multiplier")
		return
	}
	if !response.ErrorFrom(c, h.affiliateService.SetMyAgentSellMultiplier(c.Request.Context(), id, group, n)) {
		response.Success(c, gin.H{"group_id": group, "sell_multiplier": n})
	}
}

func (h *UserHandler) GetMyAgentSettlements(c *gin.Context) {
	id, ok := collaborationActor(c, service.ErrAgentRequired)
	if !ok {
		return
	}
	limit, err := strconv.Atoi(c.DefaultQuery("limit", "100"))
	if err != nil {
		response.BadRequest(c, "Invalid limit")
		return
	}
	f, err := service.ParseAgentLedgerFilter(c.Query("before_id"), c.Query("user_id"), c.Query("group_id"), c.Query("start_at"), c.Query("end_at"))
	if response.ErrorFrom(c, err) {
		return
	}
	items, err := h.affiliateService.GetMyAgentSettlements(c.Request.Context(), id, limit, f)
	if !response.ErrorFrom(c, err) {
		response.Success(c, items)
	}
}

func (h *UserHandler) GetMyAgentTotals(c *gin.Context) {
	id, ok := collaborationActor(c, service.ErrAgentRequired)
	if !ok {
		return
	}
	data, err := h.affiliateService.GetMyAgentTotals(c.Request.Context(), id)
	if !response.ErrorFrom(c, err) {
		response.Success(c, data)
	}
}
