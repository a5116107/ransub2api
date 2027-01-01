package admin

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"time"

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

func (h *AccountHandler) UpdateUpstreamPoolSettings(c *gin.Context) {
	if !h.poolAdmin(c) {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	var in service.PoolSettings
	if err != nil || id <= 0 || decoder.Decode(&in) != nil || decoder.Decode(new(any)) != io.EOF {
		response.BadRequest(c, "Invalid pool settings")
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 8*time.Second)
	defer cancel()
	out, err := h.upstreamBillingProbe.UpdatePoolSettings(ctx, h.concurrencyService, id, in)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, out)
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
	ids, err := h.upstreamBillingProbe.PopulatePools(ctx, ps, h.concurrencyService)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	// Channel ownership comes from the existing operations directory. Never
	// store a second, potentially stale channel assignment in a pool document.
	bindings := map[int64]service.UpstreamChannelBinding{}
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
	result := gin.H{"items": ps, "bindings": bindings}
	if h.upstreamBillingProbe.CanEditPoolSettings(h.concurrencyService) {
		result["can_edit_settings"] = true
	}
	response.Success(c, result)
}
