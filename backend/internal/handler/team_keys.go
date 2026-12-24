package handler

import (
	"context"
	"net/http"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *TeamHandler) keyActor(c *gin.Context) (uid, teamID, keyID int64, ok bool) {
	if uid, ok = teamActor(c); !ok {
		return
	}
	if teamID, ok = positivePathID(c, "id"); !ok {
		return
	}
	if c.Request.Method == http.MethodPut || c.Request.Method == http.MethodDelete {
		if keyID, ok = positivePathID(c, "key_id"); !ok {
			return
		}
	}
	ok = !response.ErrorFrom(c, h.keys.CheckTeamKeyAccess(c.Request.Context(), uid, c.Request.Method == http.MethodPost))
	return
}

func (h *TeamHandler) ListKeys(c *gin.Context) {
	uid, id, _, ok := h.keyActor(c)
	if !ok {
		return
	}
	keys, err := h.teams.ListTeamKeys(c.Request.Context(), uid, id)
	if response.ErrorFrom(c, err) {
		return
	}
	language := c.GetHeader("Accept-Language")
	items := make([]*dto.APIKey, 0, len(keys))
	for i := range keys {
		items = append(items, dto.APIKeyFromService(&keys[i]).Localized(language))
	}
	response.Success(c, gin.H{"items": items, "total": len(items), "page": 1, "page_size": len(items), "pages": 1})
}

// Keep the original decimal fields closer to the JSON root than the shared
// float fields. Validate their precision before building the domain request.
type teamKeyCreate struct {
	service.CreateAPIKeyRequest
	teamVerification
}

func (h *TeamHandler) CreateKey(c *gin.Context) {
	uid, id, _, ok := h.keyActor(c)
	if !ok {
		return
	}
	var req struct {
		teamKeyCreate
		service.TeamKeyLimits
	}
	if !decodeTeamSettings(c, &req) {
		return
	}
	var limits service.UpdateAPIKeyRequest
	if response.ErrorFrom(c, req.TeamKeyLimits.Apply(&limits)) {
		return
	}
	input := req.CreateAPIKeyRequest
	if limits.Quota != nil {
		input.Quota = *limits.Quota
	}
	if limits.RateLimit5h != nil {
		input.RateLimit5h = *limits.RateLimit5h
	}
	if limits.RateLimit1d != nil {
		input.RateLimit1d = *limits.RateLimit1d
	}
	if limits.RateLimit7d != nil {
		input.RateLimit7d = *limits.RateLimit7d
	}
	actor := h.verifyTeamActor(c, uid, req.teamVerification)
	if actor == nil {
		return
	}
	change, err := h.teams.CreateTeamKey(c.Request.Context(), actor, id, input)
	respondTeamKey(c, change, err)
}

func (h *TeamHandler) ClaimKey(c *gin.Context) {
	uid, team, _, ok := h.keyActor(c)
	if !ok {
		return
	}
	id, ok := positivePathID(c, "request_id")
	var req teamVerification
	if !ok || !decodeTeamSettings(c, &req) {
		return
	}
	actor := h.verifyTeamActor(c, uid, req)
	if actor == nil {
		return
	}
	change, err := h.teams.ClaimTeamKey(c.Request.Context(), actor, team, id)
	respondTeamKey(c, change, err)
}

func respondTeamKey(c *gin.Context, change *service.TeamKeyChange, err error) {
	if response.ErrorFrom(c, err) {
		return
	}
	response.Created(c, teamKeyChangeDTO(c, change))
}

func teamKeyChangeDTO(c *gin.Context, change *service.TeamKeyChange) *dto.APIKey {
	out := dto.APIKeyFromService(change.Key).Localized(c.GetHeader("Accept-Language"))
	out.Key = change.Issued
	return out
}

func (h *TeamHandler) UpdateKey(c *gin.Context) {
	uid, id, keyID, ok := h.keyActor(c)
	if !ok {
		return
	}
	var req struct {
		service.TeamKeyUpdate
		service.TeamKeyLimits
		teamVerification
	}
	if !decodeTeamSettings(c, &req) || response.ErrorFrom(c, req.TeamKeyLimits.Apply(&req.UpdateAPIKeyRequest)) {
		return
	}
	actor := &service.User{ID: uid}
	if req.Regenerate {
		actor = h.verifyTeamActor(c, uid, req.teamVerification)
		if actor == nil {
			return
		}
	}
	change, err := h.teams.UpdateTeamKey(c.Request.Context(), actor, id, keyID, req.TeamKeyUpdate)
	if response.ErrorFrom(c, err) {
		return
	}
	h.invalidateTeamKey(c, change)
	response.Success(c, teamKeyChangeDTO(c, change))
}

func (h *TeamHandler) DeleteKey(c *gin.Context) {
	uid, id, keyID, ok := h.keyActor(c)
	if !ok {
		return
	}
	change, err := h.teams.DeleteTeamKey(c.Request.Context(), uid, id, keyID)
	if response.ErrorFrom(c, err) {
		return
	}
	h.invalidateTeamKey(c, change)
	response.Success(c, gin.H{"deleted": true})
}

func (h *TeamHandler) invalidateTeamKey(c *gin.Context, change *service.TeamKeyChange) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 5*time.Second)
	defer cancel()
	h.keys.InvalidateTeamKey(ctx, change)
}
