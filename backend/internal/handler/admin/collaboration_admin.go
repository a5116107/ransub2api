package admin

import (
	"encoding/json"
	"io"
	"net/http"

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
	if !decodeCollaborationFields(c, map[string]any{
		service.SettingKeyTeamsEnabled:    &settings.TeamsEnabled,
		service.SettingKeySubsitesEnabled: &settings.SubsitesEnabled,
	}) {
		response.BadRequest(c, "Expected teams_enabled and subsites_enabled as booleans")
		return
	}
	if err := h.settingService.SaveCollaborationSettings(c.Request.Context(), settings); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, settings)
}

// Full replacements require each field exactly once. Missing and null values
// must not silently disable a switch or turn a rate into zero.
func decodeCollaborationFields(c *gin.Context, fields map[string]any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return false
	}
	for dec.More() {
		tok, err := dec.Token()
		key, ok := tok.(string)
		if err != nil || !ok || fields[key] == nil {
			return false
		}
		var raw json.RawMessage
		if dec.Decode(&raw) != nil || string(raw) == "null" {
			return false
		}
		if _, number := fields[key].(*json.Number); number && raw[0] == '"' {
			return false
		}
		if json.Unmarshal(raw, fields[key]) != nil {
			return false
		}
		delete(fields, key)
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') || len(fields) != 0 {
		return false
	}
	_, err := dec.Token()
	return err == io.EOF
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
	if !decodeCollaborationFields(c, map[string]any{"status": &status}) {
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
	if !decodeCollaborationFields(c, map[string]any{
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
	if !decodeCollaborationFields(c, map[string]any{"operation_id": &period.OperationID, "start": &period.Start, "end": &period.End}) {
		response.BadRequest(c, "Expected operation_id, start and end")
		return
	}
	batch, err := h.sites.Settle(c.Request.Context(), id, actor.UserID, period)
	if !response.ErrorFrom(c, err) {
		response.Success(c, batch)
	}
}
