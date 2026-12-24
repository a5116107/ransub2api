package handler

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

type TeamHandler struct {
	mail     *service.EmailQueueService
	settings *service.SettingService
	teams    service.TeamRepository
	keys     *service.APIKeyService
	users    *service.UserService
	totp     *service.TotpService
}

func NewTeamHandler(teams service.TeamRepository, users *service.UserService, totp *service.TotpService, keys *service.APIKeyService, mail *service.EmailQueueService, settings *service.SettingService) *TeamHandler {
	return &TeamHandler{teams: teams, users: users, totp: totp, keys: keys, mail: mail, settings: settings}
}

func (h *TeamHandler) ListMyTeams(c *gin.Context) {
	userID, ok := teamActor(c)
	if !ok {
		return
	}
	items, err := h.teams.ListMyTeams(c.Request.Context(), userID)
	if !response.ErrorFrom(c, err) {
		response.Success(c, gin.H{"items": items})
	}
}

func teamActor(c *gin.Context) (int64, bool) {
	return collaborationActor(c, service.ErrTeamForbidden)
}

func (h *TeamHandler) GetTeamDetail(c *gin.Context) {
	uid, ok := teamActor(c)
	if !ok {
		return
	}
	id, ok := positivePathID(c, "id")
	if !ok {
		return
	}
	d, err := h.teams.GetTeamDetail(c.Request.Context(), uid, id)
	if !response.ErrorFrom(c, err) {
		response.Success(c, d)
	}
}

func (h *TeamHandler) SaveTeam(c *gin.Context) {
	uid, ok := teamActor(c)
	if !ok {
		return
	}
	var id int64
	if c.Request.Method == http.MethodPatch {
		id, ok = positivePathID(c, "id")
		if !ok {
			return
		}
	}
	var s service.TeamSettings
	if !decodeTeamSettings(c, &s) {
		return
	}
	var d *service.TeamDetail
	var err error
	if id == 0 {
		d, err = h.teams.CreateTeam(c.Request.Context(), uid, s)
	} else {
		d, err = h.teams.UpdateTeam(c.Request.Context(), uid, id, s)
	}
	if !response.ErrorFrom(c, err) {
		response.Success(c, d)
	}
}

func decodeTeamSettings(c *gin.Context, dst any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10))
	dec.DisallowUnknownFields()
	if dec.Decode(dst) != nil || dec.Decode(new(any)) != io.EOF {
		response.ErrorFrom(c, service.ErrTeamInvalidInput)
		return false
	}
	return true
}

func (h *TeamHandler) ListMembers(c *gin.Context) {
	uid, ok := teamActor(c)
	if !ok {
		return
	}
	id, ok := positivePathID(c, "id")
	if !ok {
		return
	}
	items, err := h.teams.ListMembers(c.Request.Context(), uid, id)
	if !response.ErrorFrom(c, err) {
		response.Success(c, gin.H{"items": items})
	}
}

func (h *TeamHandler) UpdateMember(c *gin.Context) {
	uid, ok := teamActor(c)
	if !ok {
		return
	}
	id, ok := positivePathID(c, "id")
	if !ok {
		return
	}
	target, ok := positivePathID(c, "user_id")
	if !ok {
		return
	}
	q := service.TeamMemberUpdate{ResetQuota: c.Request.Method == http.MethodPost}
	if !q.ResetQuota && !decodeTeamSettings(c, &q) {
		return
	}
	m, err := h.teams.UpdateMember(c.Request.Context(), uid, id, target, q)
	if !response.ErrorFrom(c, err) {
		response.Success(c, m)
	}
}

func (h *TeamHandler) RemoveMember(c *gin.Context) {
	uid, ok := teamActor(c)
	if !ok {
		return
	}
	id, ok := positivePathID(c, "id")
	if !ok {
		return
	}
	target, message := uid, "Left team successfully"
	if c.Request.Method == http.MethodDelete {
		target, ok = positivePathID(c, "user_id")
		if !ok {
			return
		}
		if target == uid {
			response.ErrorFrom(c, service.ErrTeamForbidden)
			return
		}
		message = "Member removed"
	}
	if !response.ErrorFrom(c, h.teams.RemoveMember(c.Request.Context(), uid, id, target)) {
		response.Success(c, gin.H{"message": message})
	}
}

func (h *TeamHandler) Usage(membersOnly bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		uid, ok := teamActor(c)
		if !ok {
			return
		}
		teamID, ok := positivePathID(c, "id")
		if !ok {
			return
		}
		summary, err := h.teams.GetTeamUsageSummary(c.Request.Context(), uid, teamID, c.Query("start_date"), c.Query("end_date"))
		if response.ErrorFrom(c, err) {
			return
		}
		if membersOnly {
			response.Success(c, gin.H{"items": summary.Members})
			return
		}
		response.Success(c, summary)
	}
}

func (h *TeamHandler) DepositPreview(c *gin.Context) {
	uid, ok := teamActor(c)
	if !ok {
		return
	}
	id, ok := positivePathID(c, "id")
	if !ok {
		return
	}
	preview, err := h.teams.PreviewTeamDeposit(c.Request.Context(), uid, id)
	if !response.ErrorFrom(c, err) {
		response.Success(c, preview)
	}
}

func (h *TeamHandler) ListWalletLedger(c *gin.Context) {
	uid, ok := teamActor(c)
	if !ok {
		return
	}
	id, ok := positivePathID(c, "id")
	if !ok {
		return
	}
	page, size := response.ParsePagination(c)
	items, total, err := h.teams.ListWalletLedger(c.Request.Context(), uid, id, page, size)
	if !response.ErrorFrom(c, err) {
		response.Paginated(c, items, total, page, size)
	}
}

type teamVerification struct {
	Password     string `json:"password"`
	Verification struct {
		Method   string `json:"method"`
		Password string `json:"password"`
		Code     string `json:"code"`
	} `json:"verification"`
}

func (h *TeamHandler) verifyTeamActor(c *gin.Context, uid int64, req teamVerification) *service.User {
	ctx := c.Request.Context()
	user, err := h.users.GetByID(ctx, uid)
	if response.ErrorFrom(c, err) {
		return nil
	}
	if req.Verification.Password != "" {
		req.Password = req.Verification.Password
	}
	if req.Password == "" || !user.CheckPassword(req.Password) {
		response.Unauthorized(c, "Password verification required")
		return nil
	}
	if user.TotpEnabled {
		if h.totp == nil {
			response.ErrorFrom(c, service.ErrServiceUnavailable)
			return nil
		}
		granted := false
		if sid := c.GetString(middleware.ContextKeySessionID); sid != "" {
			granted, err = h.totp.HasStepUpGrant(ctx, uid, sid)
			if response.ErrorFrom(c, err) {
				return nil
			}
		}
		if !granted {
			if req.Verification.Code == "" {
				response.Forbidden(c, "Two-factor verification required")
				return nil
			}
			if response.ErrorFrom(c, h.totp.VerifyCode(ctx, uid, req.Verification.Code)) {
				return nil
			}
		}
	}
	return user
}

// A disconnected client must not cancel post-commit cache invalidation.
func (h *TeamHandler) invalidateTeamUsers(c *gin.Context, ids ...int64) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 5*time.Second)
	defer cancel()
	for _, id := range ids {
		h.users.InvalidateUserAuthCache(ctx, id)
	}
}

func (h *TeamHandler) DissolveTeam(c *gin.Context) {
	uid, ok := teamActor(c)
	if !ok {
		return
	}
	id, ok := positivePathID(c, "id")
	if !ok {
		return
	}
	var req teamVerification
	if !decodeTeamSettings(c, &req) {
		return
	}
	actor := h.verifyTeamActor(c, uid, req)
	if actor == nil {
		return
	}
	result, err := h.teams.DissolveTeam(c.Request.Context(), actor, id)
	if !response.ErrorFrom(c, err) {
		h.invalidateTeamUsers(c, result.InvalidateUserIDs...)
		response.Success(c, result)
	}
}

func (h *TeamHandler) TransferOwnership(c *gin.Context) {
	uid, ok := teamActor(c)
	if !ok {
		return
	}
	id, ok := positivePathID(c, "id")
	if !ok {
		return
	}
	var req struct {
		TargetUserID int64 `json:"target_user_id"`
		teamVerification
	}
	if !decodeTeamSettings(c, &req) {
		return
	}
	if req.TargetUserID <= 0 || req.TargetUserID == uid {
		response.ErrorFrom(c, service.ErrTeamInvalidInput)
		return
	}
	user := h.verifyTeamActor(c, uid, req.teamVerification)
	if user == nil {
		return
	}
	d, err := h.teams.TransferOwnership(c.Request.Context(), user, id, req.TargetUserID)
	if !response.ErrorFrom(c, err) {
		response.Success(c, d)
	}
}

func (h *TeamHandler) WalletTransfer(withdraw bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		uid, ok := teamActor(c)
		if !ok {
			return
		}
		id, ok := positivePathID(c, "id")
		if !ok {
			return
		}
		var req struct {
			service.TeamWalletTransfer
			teamVerification
		}
		if !decodeTeamSettings(c, &req) {
			return
		}
		user := h.verifyTeamActor(c, uid, req.teamVerification)
		if user == nil {
			return
		}
		req.Withdraw = withdraw
		result, err := h.teams.TransferWallet(c.Request.Context(), user, id, req.TeamWalletTransfer)
		if !response.ErrorFrom(c, err) {
			h.invalidateTeamUsers(c, uid)
			response.Success(c, result)
		}
	}
}

func (h *TeamHandler) CreateInvitation(c *gin.Context) {
	uid, ok := teamActor(c)
	if !ok {
		return
	}
	id, ok := positivePathID(c, "id")
	if !ok {
		return
	}
	var req *service.CreateTeamInvitationRequest
	if !decodeTeamSettings(c, &req) {
		return
	}
	if req == nil {
		response.ErrorFrom(c, service.ErrTeamInvalidInput)
		return
	}
	inv, err := h.teams.CreateInvitation(c.Request.Context(), uid, id, *req)
	if !response.ErrorFrom(c, err) {
		h.mail.EnqueueTeamInvitation(c.Request.Context(), h.teams, h.settings, inv)
		response.Success(c, inv)
	}
}

func (h *TeamHandler) ListInvitations(c *gin.Context) {
	uid, ok := teamActor(c)
	if !ok {
		return
	}
	var id int64
	page, size := response.ParsePagination(c)
	if c.Param("id") != "" {
		id, ok = positivePathID(c, "id")
		if !ok {
			return
		}
	}
	items, total, err := h.teams.ListInvitations(c.Request.Context(), uid, id, page, size)
	if response.ErrorFrom(c, err) {
		return
	}
	if id == 0 {
		response.Success(c, gin.H{"items": items})
		return
	}
	response.Paginated(c, items, total, page, size)
}

func (h *TeamHandler) PreviewInvitation(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	c.Header("Referrer-Policy", "no-referrer")
	var uid int64
	if _, authenticated := middleware.GetAuthSubjectFromContext(c); authenticated {
		var ok bool
		if uid, ok = teamActor(c); !ok {
			return
		}
	}
	p, err := h.teams.PreviewInvitation(c.Request.Context(), uid, c.Query("token"))
	if !response.ErrorFrom(c, err) {
		response.Success(c, p)
	}
}

func (h *TeamHandler) AcceptInvitation(c *gin.Context) {
	uid, ok := teamActor(c)
	if !ok {
		return
	}
	var claim service.TeamInvitationClaim
	if c.Param("invite_id") != "" {
		if claim.ID, ok = positivePathID(c, "invite_id"); !ok {
			return
		}
	} else if !decodeTeamSettings(c, &claim) {
		return
	}
	m, err := h.teams.AcceptInvitation(c.Request.Context(), uid, claim)
	if !response.ErrorFrom(c, err) {
		response.Success(c, m)
	}
}

func (h *TeamHandler) CloseInvitation(c *gin.Context) {
	uid, ok := teamActor(c)
	if !ok {
		return
	}
	id, ok := positivePathID(c, "invite_id")
	if !ok {
		return
	}
	var teamID int64
	message := "Invitation declined"
	if c.Request.Method == http.MethodDelete {
		teamID, ok = positivePathID(c, "id")
		if !ok {
			return
		}
		message = "Invitation revoked"
	}
	if !response.ErrorFrom(c, h.teams.CloseInvitation(c.Request.Context(), uid, teamID, id)) {
		response.Success(c, gin.H{"message": message})
	}
}
