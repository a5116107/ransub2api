package admin

import (
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *SettingHandler) GetCollaborationSettings(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	settings, err := h.settingService.GetCollaborationSettings(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, settings)
}

func (h *SettingHandler) SaveCollaborationSettings(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	var settings service.CollaborationSettings
	if !httputil.DecodeFields(c, map[string]any{
		service.SettingKeyTeamsEnabled:                    &settings.TeamsEnabled,
		service.SettingKeySubsitesEnabled:                 &settings.SubsitesEnabled,
		service.SettingKeySubsitePlatformDomainSuffixes:   &settings.PlatformDomainSuffixes,
		service.SettingKeySubsitePlatformReservedPrefixes: &settings.PlatformReservedPrefixes,
		service.SettingKeySubsitePlatformPrefixMinLength:  &settings.PlatformPrefixMinLength,
	}, service.SettingKeySubsitePlatformDomainSuffixes, service.SettingKeySubsitePlatformReservedPrefixes, service.SettingKeySubsitePlatformPrefixMinLength) {
		response.BadRequest(c, "Expected teams_enabled and subsites_enabled as booleans")
		return
	}
	if err := h.settingService.SaveCollaborationSettings(c.Request.Context(), settings); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	h.GetCollaborationSettings(c)
}

type SubsiteHandler struct{ sites service.SubsiteRepository }

func NewSubsiteHandler(sites service.SubsiteRepository) *SubsiteHandler {
	return &SubsiteHandler{sites: sites}
}

func (h *SubsiteHandler) List(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	items, err := h.sites.List(c.Request.Context())
	if !response.ErrorFrom(c, err) {
		response.Success(c, items)
	}
}

func (h *SubsiteHandler) SetStatus(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	id, ok := parsePositiveIDParam(c, "id")
	if !ok {
		return
	}
	var status string
	if !httputil.DecodeFields(c, map[string]any{"status": &status}) {
		response.BadRequest(c, "Expected a site status")
		return
	}
	if !response.ErrorFrom(c, h.sites.SetStatus(c.Request.Context(), id, status)) {
		response.Success(c, gin.H{"updated": true})
	}
}

func (h *SubsiteHandler) Groups(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	id, ok := parsePositiveIDParam(c, "id")
	if !ok {
		return
	}
	items, err := h.sites.Groups(c.Request.Context(), id)
	if !response.ErrorFrom(c, err) {
		response.Success(c, items)
	}
}

func (h *SubsiteHandler) SetGroup(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	id, ok := parsePositiveIDParam(c, "id")
	if !ok {
		return
	}
	var g service.SubsiteGroup
	if !httputil.DecodeFields(c, map[string]any{
		"group_id": &g.GroupID, "enabled": &g.Enabled, "display_name": &g.DisplayName,
		"purchase_multiplier": &g.PurchaseMultiplier, "sell_multiplier": &g.SellMultiplier,
	}) {
		response.BadRequest(c, "Expected group_id, enabled, display_name and both numeric multipliers")
		return
	}
	if !response.ErrorFrom(c, h.sites.SetGroup(c.Request.Context(), id, g)) {
		response.Success(c, gin.H{"updated": true})
	}
}

func (h *SubsiteHandler) Settle(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	id, ok := parsePositiveIDParam(c, "id")
	if !ok {
		return
	}
	actor, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok || actor.UserID <= 0 {
		response.Unauthorized(c, "User not authenticated")
		return
	}
	var period service.SettlementPeriod
	if !httputil.DecodeFields(c, map[string]any{"operation_id": &period.OperationID, "start": &period.Start, "end": &period.End}) {
		response.BadRequest(c, "Expected operation_id, start and end")
		return
	}
	batch, err := h.sites.Settle(c.Request.Context(), id, actor.UserID, period)
	if !response.ErrorFrom(c, err) {
		response.Success(c, batch)
	}
}
