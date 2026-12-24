package handler

import (
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func teamPathActor(c *gin.Context) (int64, int64, bool) {
	uid, ok := teamActor(c)
	if !ok {
		return 0, 0, false
	}
	id, ok := positivePathID(c, "id")
	return uid, id, ok
}

func (h *TeamHandler) ListAccess(c *gin.Context) {
	uid, team, ok := teamPathActor(c)
	if !ok {
		return
	}
	page, size := response.ParsePagination(c)
	res, err := h.teams.ListAccess(c.Request.Context(), uid, team, page, size)
	if !response.ErrorFrom(c, err) {
		response.Success(c, res)
	}
}

func (h *TeamHandler) CreateAccess(c *gin.Context) {
	uid, team, ok := teamPathActor(c)
	var in service.TeamAccessInput
	if !ok || !decodeTeamSettings(c, &in) {
		return
	}
	id, err := h.teams.CreateAccess(c.Request.Context(), uid, team, in)
	if !response.ErrorFrom(c, err) {
		response.Created(c, gin.H{"id": id})
	}
}

func (h *TeamHandler) DecideAccess(c *gin.Context) {
	uid, team, ok := teamPathActor(c)
	if !ok {
		return
	}
	id, ok := positivePathID(c, "request_id")
	var req struct {
		Action string `json:"action"`
		Note   string `json:"note"`
	}
	if !ok || !decodeTeamSettings(c, &req) {
		return
	}
	err := h.teams.DecideAccess(c.Request.Context(), uid, team, id, req.Action, req.Note)
	if !response.ErrorFrom(c, err) {
		response.Success(c, gin.H{"id": id})
	}
}

func (h *TeamHandler) ListActivity(c *gin.Context) {
	uid, team, ok := teamPathActor(c)
	if !ok {
		return
	}
	page, size := response.ParsePagination(c)
	items, total, err := h.teams.ReadTeamActivity(c.Request.Context(), uid, team, page, size)
	if !response.ErrorFrom(c, err) {
		response.Paginated(c, items, total, page, size)
	}
}

func (h *TeamHandler) Attention(c *gin.Context) {
	uid, team, ok := teamPathActor(c)
	if !ok {
		return
	}
	res, err := h.teams.ReadTeamAttention(c.Request.Context(), uid, team)
	if !response.ErrorFrom(c, err) {
		response.Success(c, res)
	}
}
