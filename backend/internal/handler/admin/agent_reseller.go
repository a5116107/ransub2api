package admin

import (
	"encoding/json"

	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *AffiliateHandler) ListAgents(c *gin.Context) {
	items, err := h.affiliateService.AdminAgentProfiles(c.Request.Context(), c.Query("search"))
	if !response.ErrorFrom(c, err) {
		response.Success(c, items)
	}
}

func (h *AffiliateHandler) SetAgentEnabled(c *gin.Context) {
	id, ok := parsePositiveIDParam(c, "user_id")
	if !ok {
		return
	}
	var enabled bool
	if !httputil.DecodeFields(c, map[string]any{"enabled": &enabled}) {
		response.BadRequest(c, "Expected enabled as a boolean")
		return
	}
	if !response.ErrorFrom(c, h.affiliateService.AdminSetAgentEnabled(c.Request.Context(), id, enabled)) {
		response.Success(c, gin.H{"user_id": id, "is_agent": enabled})
	}
}

func (h *AffiliateHandler) ListAgentGroupRates(c *gin.Context) {
	id, ok := parsePositiveIDParam(c, "user_id")
	if !ok {
		return
	}
	items, err := h.affiliateService.AdminListAgentGroupRates(c.Request.Context(), id)
	if !response.ErrorFrom(c, err) {
		response.Success(c, items)
	}
}

func (h *AffiliateHandler) SetAgentPurchaseMultiplier(c *gin.Context) {
	id, ok := parsePositiveIDParam(c, "user_id")
	if !ok {
		return
	}
	group, ok := parsePositiveIDParam(c, "group_id")
	if !ok {
		return
	}
	var n json.Number
	if !httputil.DecodeFields(c, map[string]any{"purchase_multiplier": &n}) {
		response.BadRequest(c, "Expected purchase_multiplier")
		return
	}
	if !response.ErrorFrom(c, h.affiliateService.AdminSetAgentPurchaseMultiplier(c.Request.Context(), id, group, n)) {
		response.Success(c, gin.H{"agent_user_id": id, "group_id": group, "purchase_multiplier": n})
	}
}

func (h *AffiliateHandler) SetAgentGroupEnabled(c *gin.Context) {
	id, ok := parsePositiveIDParam(c, "user_id")
	if !ok {
		return
	}
	group, ok := parsePositiveIDParam(c, "group_id")
	if !ok {
		return
	}
	var enabled bool
	if !httputil.DecodeFields(c, map[string]any{"enabled": &enabled}) {
		response.BadRequest(c, "Expected enabled as a boolean")
		return
	}
	if !response.ErrorFrom(c, h.affiliateService.AdminSetAgentGroupEnabled(c.Request.Context(), id, group, enabled)) {
		response.Success(c, gin.H{"agent_user_id": id, "group_id": group, "enabled": enabled})
	}
}

func (h *AffiliateHandler) AgentLedger(c *gin.Context) {
	id, ok := parsePositiveIDParam(c, "user_id")
	if !ok {
		return
	}
	f, err := service.ParseAgentLedgerFilter(c.Query("before_id"), c.Query("user_id"), c.Query("group_id"), c.Query("start_at"), c.Query("end_at"))
	if response.ErrorFrom(c, err) {
		return
	}
	items, err := h.affiliateService.AdminAgentLedger(c.Request.Context(), id, f)
	if !response.ErrorFrom(c, err) {
		response.Success(c, items)
	}
}

func (h *AffiliateHandler) AgentTotals(c *gin.Context) {
	id, ok := parsePositiveIDParam(c, "user_id")
	if !ok {
		return
	}
	data, err := h.affiliateService.AdminAgentTotals(c.Request.Context(), id)
	if !response.ErrorFrom(c, err) {
		response.Success(c, data)
	}
}

func (h *AffiliateHandler) SettleAgent(c *gin.Context) {
	id, ok := parsePositiveIDParam(c, "user_id")
	if !ok {
		return
	}
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		response.Unauthorized(c, "Admin session required")
		return
	}
	var p service.SettlementPeriod
	if !httputil.DecodeFields(c, map[string]any{"operation_id": &p.OperationID, "period_start": &p.Start, "period_end": &p.End}) {
		response.BadRequest(c, "Expected operation_id, period_start and period_end")
		return
	}
	data, err := h.affiliateService.AdminSettleAgent(c.Request.Context(), id, subject.UserID, p)
	if !response.ErrorFrom(c, err) {
		response.Success(c, data)
	}
}

func (h *AffiliateHandler) ReverseAgentUsage(c *gin.Context) {
	id, ok := parsePositiveIDParam(c, "user_id")
	if !ok {
		return
	}
	entry, ok := parsePositiveIDParam(c, "entry_id")
	if !ok {
		return
	}
	var op string
	if !httputil.DecodeFields(c, map[string]any{"operation_id": &op}) {
		response.BadRequest(c, "Expected operation_id")
		return
	}
	if !response.ErrorFrom(c, h.affiliateService.AdminReverseAgentUsage(c.Request.Context(), id, entry, op)) {
		response.Success(c, gin.H{"agent_user_id": id, "entry_id": entry, "reversed": true})
	}
}
