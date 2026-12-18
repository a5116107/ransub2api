package service

import (
	"context"
	"encoding/json"
	"net/mail"
	"strings"
	"time"
	"unicode"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/util/textsanitize"
	"github.com/shopspring/decimal"
)

var (
	ErrTeamsDisabled                = infraerrors.Forbidden("TEAMS_DISABLED", "Teams feature is currently disabled")
	ErrTeamForbidden                = infraerrors.Forbidden("TEAM_FORBIDDEN", "Insufficient team permissions")
	ErrTeamNotFound                 = infraerrors.NotFound("TEAM_NOT_FOUND", "Team not found")
	ErrTeamLimitReached             = infraerrors.Forbidden("TEAM_LIMIT_REACHED", "Maximum number of owned teams reached")
	ErrTeamTransferBusy             = infraerrors.Conflict("TEAM_TRANSFER_BUSY", "Clear team balances and settle outstanding usage before transferring ownership")
	ErrTeamInvalidAmount            = infraerrors.BadRequest("TEAM_INVALID_AMOUNT", "Invalid amount")
	ErrTeamDisabled                 = infraerrors.Forbidden("TEAM_DISABLED", "Team is disabled")
	ErrTeamUserInsufficientFunds    = infraerrors.BadRequest("USER_INSUFFICIENT_BALANCE", "Insufficient available personal balance")
	ErrTeamInsufficientBalance      = infraerrors.BadRequest("TEAM_INSUFFICIENT_BALANCE", "Insufficient withdrawable team balance")
	ErrTeamUnsettledPersonalBilling = infraerrors.Conflict("TEAM_UNSETTLED_PERSONAL_BILLING", "Settle outstanding personal usage before depositing")
	ErrTeamFrozenBalanceNonZero     = infraerrors.Conflict("TEAM_FROZEN_BALANCE_NON_ZERO", "Release frozen funds before dissolving the team")
	ErrTeamNegativeBalance          = infraerrors.Conflict("TEAM_NEGATIVE_BALANCE", "Settle team debt before dissolving the team")
	ErrTeamNonOwnerBalanceRemaining = infraerrors.Conflict("TEAM_NON_OWNER_BALANCE_REMAINING", "The team balance exceeds the owner's withdrawable funds")
	ErrTeamWalletBusy               = infraerrors.Conflict("TEAM_WALLET_BUSY", "Wallet in use. Retry after settlement")
	ErrTeamRefIDConflict            = infraerrors.Conflict("TEAM_REF_ID_CONFLICT", "Reference ID already used with different parameters")
	ErrTeamMemberBusy               = infraerrors.Conflict("TEAM_MEMBER_BUSY", "Member has unsettled usage. Retry after settlement")
	ErrTeamInvalidInput             = infraerrors.BadRequest("TEAM_INVALID_INPUT", "Invalid team settings")
)

const TeamDefaultMaxOwnedTeams = 10

// TeamDetail is scoped to the caller. Ordinary members have no wallet fields.
type TeamDetail struct {
	ID                     int64        `json:"id"`
	Name                   string       `json:"name"`
	Description            string       `json:"description"`
	OwnerUserID            int64        `json:"owner_user_id"`
	Status                 string       `json:"status"`
	PausedByOwner          bool         `json:"paused_by_owner"`
	MaxMembers             int          `json:"max_members"`
	MaxAPIKeys             int          `json:"max_api_keys"`
	AllowMemberKeyCreation bool         `json:"allow_member_key_creation"`
	MemberCount            int64        `json:"member_count"`
	MyRole                 string       `json:"my_role"`
	MyStatus               string       `json:"my_status"`
	MyQuotaPeriod          string       `json:"my_quota_period"`
	MyAllowedGroupIDs      []int64      `json:"my_allowed_group_ids"`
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
	_, ok := parseTeamAmount(*n)
	return !clear && ok
}

const TeamMaxMonetaryAmount = 1_000_000_000

func parseTeamAmount(n json.Number) (decimal.Decimal, bool) {
	if len(n) > 48 {
		return decimal.Zero, false
	}
	d, err := decimal.NewFromString(n.String())
	return d, err == nil && d.Exponent() >= -8 && d.Exponent() <= 9 && !d.IsNegative() && d.LessThanOrEqual(decimal.NewFromInt(TeamMaxMonetaryAmount))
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
	ID              int64        `json:"id"`
	TeamID          int64        `json:"team_id"`
	UserID          int64        `json:"user_id"`
	Email           string       `json:"email,omitempty"`
	Username        string       `json:"username"`
	Role            string       `json:"role"`
	Status          string       `json:"status"`
	QuotaLimit      *json.Number `json:"quota_limit,omitempty"`
	QuotaUsed       *json.Number `json:"quota_used,omitempty"`
	QuotaPeriod     string       `json:"quota_period,omitempty"`
	AllowedGroupIDs []int64      `json:"allowed_group_ids,omitzero"`
	InvitedBy       *int64       `json:"invited_by,omitempty"`
	JoinedAt        time.Time    `json:"joined_at"`
	CreatedAt       time.Time    `json:"created_at"`
	UpdatedAt       time.Time    `json:"updated_at"`
}

// A nil group list preserves an existing policy. An explicit [] restores
// the user's normal group eligibility without granting any new access.
type TeamMemberPolicy struct {
	Limit           *json.Number `json:"quota_limit"`
	QuotaPeriod     *string      `json:"quota_period"`
	AllowedGroupIDs []int64      `json:"allowed_group_ids"`
}

func (p TeamMemberPolicy) valid() bool {
	if !validTeamLimit(p.Limit, false) || (p.QuotaPeriod != nil && *p.QuotaPeriod != "lifetime" && *p.QuotaPeriod != "monthly") || len(p.AllowedGroupIDs) > 100 {
		return false
	}
	seen := make(map[int64]bool, len(p.AllowedGroupIDs))
	for _, id := range p.AllowedGroupIDs {
		if id <= 0 || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

type TeamMemberUpdate struct {
	TeamMemberPolicy
	ResetQuota bool    `json:"-"`
	Status     *string `json:"status"`
	Role       *string `json:"role"`
}

func (q TeamMemberUpdate) Valid() bool {
	changed := q.Limit != nil || q.QuotaPeriod != nil || q.AllowedGroupIDs != nil || q.Role != nil || q.Status != nil
	if q.ResetQuota {
		return !changed
	}
	return changed && q.TeamMemberPolicy.valid() &&
		(q.Status == nil || *q.Status == "active" || *q.Status == "suspended") &&
		(q.Role == nil || *q.Role == "admin" || *q.Role == "member")
}

type CreateTeamInvitationRequest struct {
	SendEmail bool `json:"send_email"`
	TeamMemberPolicy
	InviteType     string `json:"invite_type"`
	InviteeUserID  *int64 `json:"invitee_user_id"`
	InviteeEmail   string `json:"invitee_email"`
	Role           string `json:"role"`
	ExpiresInHours *int   `json:"expires_in_hours"`
	MaxUses        *int   `json:"max_uses"`
}

func (q *CreateTeamInvitationRequest) Validate(uid int64) error {
	q.InviteType = strings.ToLower(strings.TrimSpace(q.InviteType))
	q.Role = strings.ToLower(strings.TrimSpace(q.Role))
	if q.Role == "" {
		q.Role = "member"
	}
	if !q.TeamMemberPolicy.valid() || (q.Role != "admin" && q.Role != "member") {
		return ErrTeamInvalidInput
	}
	if q.ExpiresInHours == nil {
		hours := 168
		q.ExpiresInHours = &hours
	}
	if q.MaxUses == nil {
		uses := 1
		q.MaxUses = &uses
	}
	if *q.ExpiresInHours < 1 || *q.ExpiresInHours > 720 || *q.MaxUses < 1 || *q.MaxUses > 1000 {
		return ErrTeamInvalidInput
	}
	hasTarget := q.InviteeUserID != nil || q.InviteeEmail != ""
	if q.InviteType == "" {
		if hasTarget {
			q.InviteType = "direct"
		} else {
			q.InviteType = "link"
		}
	}
	if q.InviteType == "link" && !hasTarget {
		return nil
	}
	if q.InviteType != "direct" || !hasTarget || *q.MaxUses != 1 {
		return ErrTeamInvalidInput
	}
	if q.InviteeUserID != nil {
		if *q.InviteeUserID <= 0 || *q.InviteeUserID == uid || q.InviteeEmail != "" {
			return ErrTeamInvalidInput
		}
		return nil
	}
	if strings.IndexFunc(q.InviteeEmail, unicode.IsControl) >= 0 {
		return ErrTeamInvalidInput
	}
	addr := strings.TrimSpace(q.InviteeEmail)
	if len(addr) > 254 || strings.ContainsAny(addr, " <>") || strings.Count(addr, "@") != 1 || textsanitize.PlainTextMax(addr, 254) != addr {
		return ErrTeamInvalidInput
	}
	parsed, err := mail.ParseAddress(addr)
	_, domain, _ := strings.Cut(addr, "@")
	if err != nil || parsed.Address != addr || !strings.Contains(domain, ".") || strings.Trim(domain, ".") != domain || strings.Contains(domain, "..") {
		return ErrTeamInvalidInput
	}
	q.InviteeEmail = addr
	return nil
}

type TeamInvitationCreated struct {
	Invitation *TeamInvitation `json:"invitation"`
	Token      string          `json:"token,omitempty"`
}

type TeamInvitationClaim struct {
	ID    int64  `json:"-"`
	Token string `json:"token"`
}

type TeamInvitationPreview struct {
	TeamID          int64     `json:"team_id"`
	TeamName        string    `json:"team_name"`
	TeamDescription string    `json:"team_description"`
	TeamStatus      string    `json:"team_status"`
	Role            string    `json:"role"`
	InviteType      string    `json:"invite_type"`
	InviterName     string    `json:"inviter_name"`
	ExpiresAt       time.Time `json:"expires_at"`
	Valid           bool      `json:"valid"`
	InvalidReason   string    `json:"invalid_reason,omitempty"`
	AlreadyMember   bool      `json:"already_member,omitempty"`
}

type TeamInvitation struct {
	DeliveryStatus  string      `json:"delivery_status"`
	QuotaLimit      json.Number `json:"quota_limit"`
	QuotaPeriod     string      `json:"quota_period"`
	AllowedGroupIDs []int64     `json:"allowed_group_ids"`
	ID              int64       `json:"id"`
	TeamID          int64       `json:"team_id"`
	TeamName        string      `json:"team_name"`
	InviterUserID   int64       `json:"inviter_user_id"`
	InviterName     string      `json:"inviter_name"`
	InviteeUserID   *int64      `json:"invitee_user_id,omitempty"`
	InviteeEmail    string      `json:"invitee_email,omitempty"`
	InviteType      string      `json:"invite_type"`
	Role            string      `json:"role"`
	MaxUses         int         `json:"max_uses"`
	UsedCount       int         `json:"used_count"`
	Status          string      `json:"status"`
	ExpiresAt       time.Time   `json:"expires_at"`
	CreatedAt       time.Time   `json:"created_at"`
	UpdatedAt       time.Time   `json:"updated_at"`
	AcceptedBy      *int64      `json:"accepted_by,omitempty"`
	AcceptedAt      *time.Time  `json:"accepted_at,omitempty"`
}

var (
	ErrTeamInvitationInvalid  = infraerrors.BadRequest("TEAM_INVITATION_INVALID", "Team invitation is invalid, expired or exhausted")
	ErrTeamMemberLimitReached = infraerrors.Conflict("TEAM_MEMBER_LIMIT_REACHED", "Team member limit reached")
	ErrTeamInviteConflict     = infraerrors.Conflict("TEAM_INVITATION_CONFLICT", "Team member or pending invitation already exists")
)

type TeamWalletLedgerEntry struct {
	ID               int64        `json:"id"`
	TeamID           int64        `json:"team_id"`
	ActorUserID      int64        `json:"actor_user_id"`
	ActorUsername    string       `json:"actor_username,omitempty"`
	ActorEmail       string       `json:"actor_email,omitempty"`
	Action           string       `json:"action"`
	Amount           json.Number  `json:"amount"`
	TeamBalanceAfter json.Number  `json:"team_balance_after"`
	UserBalanceAfter *json.Number `json:"user_balance_after,omitempty"`
	RefID            string       `json:"ref_id"`
	Note             string       `json:"note"`
	CreatedAt        time.Time    `json:"created_at"`
}

// TeamDepositPreview exposes only the current contributor's personal funds.
// WaitingLimit is an upper bound. Settlement can reduce it before a transfer.
type TeamDepositPreview struct {
	Balance        json.Number `json:"balance"`
	Frozen         json.Number `json:"frozen_balance"`
	Pending        json.Number `json:"pending_debits"`
	Reserved       json.Number `json:"reserved_amount"`
	Available      json.Number `json:"available"`
	WaitingLimit   json.Number `json:"waiting_limit,omitempty"`
	Active         int64       `json:"active_requests"`
	Waiting        int64       `json:"waiting_requests"`
	Review         int64       `json:"review_requests"`
	FrozenMismatch bool        `json:"frozen_mismatch"`
}

type TeamWalletTransfer struct {
	Amount            json.Number `json:"amount"`
	RefID             string      `json:"ref_id"`
	Note              string      `json:"note"`
	Withdraw          bool        `json:"-"`
	WaitForSettlement bool        `json:"wait_for_settlement,omitempty"`
}

// Normalize preserves the client's idempotency key. Silent truncation or
// sanitization could make two different transfers share one reference.
func (q *TeamWalletTransfer) Normalize() (decimal.Decimal, error) {
	if q.Withdraw && q.WaitForSettlement {
		return decimal.Zero, ErrTeamInvalidInput
	}
	amount, ok := parseTeamAmount(q.Amount)
	if !ok || !amount.IsPositive() {
		return decimal.Zero, ErrTeamInvalidAmount
	}
	if q.RefID == "" {
		suffix, err := randomHexString(12)
		if err != nil {
			return decimal.Zero, err
		}
		prefix := "dep:"
		if q.Withdraw {
			prefix = "wd:"
		}
		q.RefID = prefix + suffix
	} else if textsanitize.PlainTextMax(q.RefID, 128) != q.RefID {
		return decimal.Zero, ErrTeamInvalidInput
	}
	q.Note = textsanitize.PlainTextMax(q.Note, 500)
	return amount, nil
}

type TeamDissolveResult struct {
	TeamID            int64       `json:"team_id"`
	OwnerUserID       int64       `json:"owner_user_id,omitempty"`
	RefundedAmount    json.Number `json:"refunded_amount"`
	OwnerBalance      json.Number `json:"owner_balance"`
	InvalidateUserIDs []int64     `json:"-"`
}

type TeamWalletTransferResult struct {
	Ledger           TeamWalletLedgerEntry `json:"ledger"`
	TeamBalance      json.Number           `json:"team_balance"`
	UserBalance      json.Number           `json:"user_balance"`
	IdempotentReplay bool                  `json:"idempotent_replay,omitempty"`
}

type TeamUsageTotals struct {
	Requests     int64       `json:"requests"`
	InputTokens  int64       `json:"input_tokens"`
	OutputTokens int64       `json:"output_tokens"`
	CacheTokens  int64       `json:"cache_tokens"`
	TotalCost    json.Number `json:"total_cost"`
	ActualCost   json.Number `json:"actual_cost"`
}

type TeamMemberUsageItem struct {
	UserID   int64  `json:"user_id"`
	Username string `json:"username"`
	Email    string `json:"email,omitempty"`
	Role     string `json:"role"`
	Status   string `json:"status"`
	TeamUsageTotals
}

type TeamUsageSummary struct {
	TeamID    int64  `json:"team_id"`
	StartDate string `json:"start_date"`
	EndDate   string `json:"end_date"`
	TeamUsageTotals
	Members []TeamMemberUsageItem `json:"members"`
}

type TeamRepository interface {
	ListAccess(ctx context.Context, userID, teamID int64, page, size int) (*TeamAccessPage, error)
	CreateAccess(ctx context.Context, userID, teamID int64, in TeamAccessInput) (int64, error)
	DecideAccess(ctx context.Context, userID, teamID, requestID int64, action, note string) error
	ClaimTeamKey(ctx context.Context, actor *User, teamID, requestID int64) (*TeamKeyChange, error)
	ReadTeamActivity(ctx context.Context, userID, teamID int64, page, size int) ([]TeamActivity, int64, error)
	ReadTeamAttention(ctx context.Context, userID, teamID int64) (*TeamAttention, error)
	TeamInvitationDeliveryStore
	ListTeamKeys(ctx context.Context, userID, teamID int64) ([]APIKey, error)
	CreateTeamKey(ctx context.Context, actor *User, teamID int64, req CreateAPIKeyRequest) (*TeamKeyChange, error)
	UpdateTeamKey(ctx context.Context, actor *User, teamID, keyID int64, req TeamKeyUpdate) (*TeamKeyChange, error)
	DeleteTeamKey(ctx context.Context, userID, teamID, keyID int64) (*TeamKeyChange, error)
	DissolveTeam(ctx context.Context, actor *User, teamID int64) (*TeamDissolveResult, error)
	GetTeamUsageSummary(ctx context.Context, userID, teamID int64, start, end string) (*TeamUsageSummary, error)
	PreviewTeamDeposit(ctx context.Context, userID, teamID int64) (*TeamDepositPreview, error)
	TransferWallet(ctx context.Context, actor *User, teamID int64, transfer TeamWalletTransfer) (*TeamWalletTransferResult, error)
	ListWalletLedger(ctx context.Context, userID, teamID int64, page, size int) ([]TeamWalletLedgerEntry, int64, error)
	TransferOwnership(ctx context.Context, actor *User, teamID, targetID int64) (*TeamDetail, error)
	RemoveMember(ctx context.Context, userID, teamID, targetID int64) error
	CreateInvitation(ctx context.Context, userID, teamID int64, req CreateTeamInvitationRequest) (*TeamInvitationCreated, error)
	ListInvitations(ctx context.Context, userID, teamID int64, page, size int) ([]TeamInvitation, int64, error)
	PreviewInvitation(ctx context.Context, viewerID int64, token string) (*TeamInvitationPreview, error)
	AcceptInvitation(ctx context.Context, userID int64, claim TeamInvitationClaim) (*TeamMember, error)
	CloseInvitation(ctx context.Context, userID, teamID, inviteID int64) error
	ListMembers(ctx context.Context, userID, teamID int64) ([]TeamMember, error)
	UpdateMember(ctx context.Context, userID, teamID, targetID int64, q TeamMemberUpdate) (*TeamMember, error)
	ListMyTeams(ctx context.Context, userID int64) ([]TeamDetail, error)
	GetTeamDetail(ctx context.Context, userID, teamID int64) (*TeamDetail, error)
	CreateTeam(ctx context.Context, userID int64, settings TeamSettings) (*TeamDetail, error)
	UpdateTeam(ctx context.Context, userID, teamID int64, settings TeamSettings) (*TeamDetail, error)
}
