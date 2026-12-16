package service

import (
	"context"
	"encoding/json"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/util/textsanitize"
	"github.com/shopspring/decimal"
)

var (
	ErrTeamsDisabled    = infraerrors.Forbidden("TEAMS_DISABLED", "Teams feature is currently disabled")
	ErrTeamForbidden    = infraerrors.Forbidden("TEAM_FORBIDDEN", "Insufficient team permissions")
	ErrTeamNotFound     = infraerrors.NotFound("TEAM_NOT_FOUND", "Team not found")
	ErrTeamLimitReached = infraerrors.Forbidden("TEAM_LIMIT_REACHED", "Maximum number of owned teams reached")
	ErrTeamMemberBusy   = infraerrors.Conflict("TEAM_MEMBER_BUSY", "Member has unsettled usage. Retry after settlement")
	ErrTeamInvalidInput = infraerrors.BadRequest("TEAM_INVALID_INPUT", "Invalid team settings")
)

const TeamDefaultMaxOwnedTeams = 10

// TeamDetail is scoped to the caller. Ordinary members have no wallet fields.
type TeamDetail struct {
	ID                     int64        `json:"id"`
	Name                   string       `json:"name"`
	Description            string       `json:"description"`
	OwnerUserID            int64        `json:"owner_user_id"`
	Status                 string       `json:"status"`
	MaxMembers             int          `json:"max_members"`
	MaxAPIKeys             int          `json:"max_api_keys"`
	AllowMemberKeyCreation bool         `json:"allow_member_key_creation"`
	MemberCount            int64        `json:"member_count"`
	MyRole                 string       `json:"my_role"`
	MyStatus               string       `json:"my_status"`
	MyQuotaLimit           float64      `json:"my_quota_limit"`
	MyQuotaUsed            float64      `json:"my_quota_used"`
	Balance                *float64     `json:"balance,omitempty"`
	FrozenBalance          *float64     `json:"frozen_balance,omitempty"`
	DailyLimitUSD          *json.Number `json:"daily_limit_usd,omitempty"`
	DailyUsageUSD          *float64     `json:"daily_usage_usd,omitempty"`
	DailyWindowStart       *time.Time   `json:"daily_window_start,omitempty"`
	MonthlyLimitUSD        *json.Number `json:"monthly_limit_usd,omitempty"`
	MonthlyUsageUSD        *float64     `json:"monthly_usage_usd,omitempty"`
	MonthlyWindowStart     *time.Time   `json:"monthly_window_start,omitempty"`
	CreatedAt              time.Time    `json:"created_at"`
	UpdatedAt              time.Time    `json:"updated_at"`
}

type TeamSettings struct {
	Name                   *string      `json:"name"`
	Description            *string      `json:"description"`
	MaxMembers             *int         `json:"max_members"`
	MaxAPIKeys             *int         `json:"max_api_keys"`
	AllowMemberKeyCreation *bool        `json:"allow_member_key_creation"`
	DailyLimitUSD          *json.Number `json:"daily_limit_usd"`
	ClearDailyLimit        bool         `json:"clear_daily_limit"`
	MonthlyLimitUSD        *json.Number `json:"monthly_limit_usd"`
	ClearMonthlyLimit      bool         `json:"clear_monthly_limit"`
	Status                 *string      `json:"status"`
}

// Do not let a small positive limit round to zero (unlimited) in NUMERIC(20,8).
func validTeamLimit(n *json.Number, clear bool) bool {
	if n == nil {
		return true
	}
	if clear || len(*n) > 48 {
		return false
	}
	d, err := decimal.NewFromString(n.String())
	return err == nil && d.Exponent() >= -8 && d.Exponent() <= 9 && !d.IsNegative() && d.LessThanOrEqual(decimal.NewFromInt(1_000_000_000))
}

func (s *TeamSettings) Validate(create bool) error {
	if create && (s.Name == nil || s.Status != nil || s.ClearDailyLimit || s.ClearMonthlyLimit) {
		return ErrTeamInvalidInput
	}
	if *s == (TeamSettings{}) || (s.Status != nil && *s.Status != "active" && *s.Status != "disabled") {
		return ErrTeamInvalidInput
	}
	if s.Name != nil {
		*s.Name = textsanitize.PlainTextMax(*s.Name, 100)
		if *s.Name == "" {
			return ErrTeamInvalidInput
		}
	}
	if s.Description != nil {
		*s.Description = textsanitize.PlainTextMax(*s.Description, 1000)
	}
	for _, v := range []*int{s.MaxMembers, s.MaxAPIKeys} {
		if v != nil && (*v < 1 || *v > 10000) {
			return ErrTeamInvalidInput
		}
	}
	if !validTeamLimit(s.DailyLimitUSD, s.ClearDailyLimit) || !validTeamLimit(s.MonthlyLimitUSD, s.ClearMonthlyLimit) {
		return ErrTeamInvalidInput
	}
	return nil
}

type TeamMember struct {
	ID         int64        `json:"id"`
	TeamID     int64        `json:"team_id"`
	UserID     int64        `json:"user_id"`
	Email      string       `json:"email,omitempty"`
	Username   string       `json:"username"`
	Role       string       `json:"role"`
	Status     string       `json:"status"`
	QuotaLimit *json.Number `json:"quota_limit,omitempty"`
	QuotaUsed  *json.Number `json:"quota_used,omitempty"`
	InvitedBy  *int64       `json:"invited_by,omitempty"`
	JoinedAt   time.Time    `json:"joined_at"`
	CreatedAt  time.Time    `json:"created_at"`
	UpdatedAt  time.Time    `json:"updated_at"`
}

type TeamMemberUpdate struct {
	ResetQuota bool         `json:"-"`
	Status     *string      `json:"status"`
	Role       *string      `json:"role"`
	Limit      *json.Number `json:"quota_limit"`
}

func (q TeamMemberUpdate) Valid() bool {
	if q.ResetQuota {
		return q.Limit == nil && q.Role == nil && q.Status == nil
	}
	return (q.Limit != nil || q.Role != nil || q.Status != nil) && validTeamLimit(q.Limit, false) &&
		(q.Status == nil || *q.Status == "active" || *q.Status == "suspended") &&
		(q.Role == nil || *q.Role == "admin" || *q.Role == "member")
}

type DirectTeamInvitation struct {
	InviteType     string `json:"invite_type"`
	InviteeUserID  int64  `json:"invitee_user_id"`
	Role           string `json:"role"`
	ExpiresInHours *int   `json:"expires_in_hours"`
	MaxUses        *int   `json:"max_uses"`
}

type TeamInvitation struct {
	ID            int64      `json:"id"`
	TeamID        int64      `json:"team_id"`
	TeamName      string     `json:"team_name"`
	InviterUserID int64      `json:"inviter_user_id"`
	InviterName   string     `json:"inviter_name"`
	InviteeUserID int64      `json:"invitee_user_id"`
	InviteType    string     `json:"invite_type"`
	Role          string     `json:"role"`
	MaxUses       int        `json:"max_uses"`
	UsedCount     int        `json:"used_count"`
	Status        string     `json:"status"`
	ExpiresAt     time.Time  `json:"expires_at"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	AcceptedBy    *int64     `json:"accepted_by,omitempty"`
	AcceptedAt    *time.Time `json:"accepted_at,omitempty"`
}

var (
	ErrTeamInvitationInvalid  = infraerrors.BadRequest("TEAM_INVITATION_INVALID", "Team invitation is invalid, expired or exhausted")
	ErrTeamMemberLimitReached = infraerrors.Conflict("TEAM_MEMBER_LIMIT_REACHED", "Team member limit reached")
	ErrTeamInviteConflict     = infraerrors.Conflict("TEAM_INVITATION_CONFLICT", "Team member or pending invitation already exists")
)

type TeamRepository interface {
	RemoveMember(ctx context.Context, userID, teamID, targetID int64) error
	CreateInvitation(ctx context.Context, userID, teamID int64, req DirectTeamInvitation) (*TeamInvitation, error)
	ListInvitations(ctx context.Context, userID, teamID int64, page, size int) ([]TeamInvitation, int64, error)
	AcceptInvitation(ctx context.Context, userID, inviteID int64) (*TeamMember, error)
	CloseInvitation(ctx context.Context, userID, teamID, inviteID int64) error
	ListMembers(ctx context.Context, userID, teamID int64) ([]TeamMember, error)
	UpdateMember(ctx context.Context, userID, teamID, targetID int64, q TeamMemberUpdate) (*TeamMember, error)
	ListMyTeams(ctx context.Context, userID int64) ([]TeamDetail, error)
	GetTeamDetail(ctx context.Context, userID, teamID int64) (*TeamDetail, error)
	CreateTeam(ctx context.Context, userID int64, settings TeamSettings) (*TeamDetail, error)
	UpdateTeam(ctx context.Context, userID, teamID int64, settings TeamSettings) (*TeamDetail, error)
}
