package service

import (
	"encoding/json"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/util/textsanitize"
	"github.com/shopspring/decimal"
)

var (
	ErrTeamAccessConflict    = infraerrors.Conflict("TEAM_REQUEST_CONFLICT", "a request is already open or has changed")
	ErrTeamAccessUnavailable = infraerrors.Conflict("TEAM_REQUEST_UNAVAILABLE", "request is unavailable or expired")
)

type TeamAccessRequest struct {
	ID             int64           `json:"id"`
	TeamID         int64           `json:"team_id"`
	UserID         int64           `json:"user_id"`
	Username       string          `json:"username"`
	Kind           string          `json:"kind"`
	Reason         string          `json:"reason"`
	BaseQuota      decimal.Decimal `json:"base_quota"`
	QuotaPeriod    string          `json:"quota_period"`
	RequestedQuota decimal.Decimal `json:"requested_quota,omitempty"`
	KeyName        string          `json:"key_name,omitempty"`
	GroupID        *int64          `json:"group_id,omitempty"`
	Status         string          `json:"status"`
	ReviewerID     *int64          `json:"reviewer_id,omitempty"`
	ReviewNote     string          `json:"review_note,omitempty"`
	KeyID          *int64          `json:"key_id,omitempty"`
	CreatedAt      time.Time       `json:"created_at"`
	ExpiresAt      time.Time       `json:"expires_at"`
	ReviewedAt     *time.Time      `json:"reviewed_at,omitempty"`
	CanReview      bool            `json:"can_review"`
	CanClaim       bool            `json:"can_claim"`
	CanCancel      bool            `json:"can_cancel"`
}

type TeamAccessPage struct {
	Items         []TeamAccessRequest `json:"items"`
	Total         int64               `json:"total"`
	Page          int                 `json:"page"`
	PageSize      int                 `json:"page_size"`
	Pages         int64               `json:"pages"`
	PendingReview int64               `json:"pending_review"`
	ReadyToClaim  int64               `json:"ready_to_claim"`
	MyPending     int64               `json:"my_pending"`
}

type TeamAccessInput struct {
	Kind           string      `json:"kind"`
	Reason         string      `json:"reason"`
	RequestedQuota json.Number `json:"requested_quota"`
	KeyName        string      `json:"key_name"`
	GroupID        *int64      `json:"group_id"`
}

func (in *TeamAccessInput) Normalize() (decimal.Decimal, error) {
	in.Reason = textsanitize.PlainTextMax(in.Reason, 500)
	if in.Reason == "" {
		return decimal.Zero, ErrTeamInvalidInput
	}
	switch in.Kind {
	case "quota":
		n, ok := parseTeamAmount(in.RequestedQuota)
		if !ok || !n.IsPositive() || in.GroupID != nil || in.KeyName != "" {
			return decimal.Zero, ErrTeamInvalidAmount
		}
		return n, nil
	case "key":
		in.KeyName = textsanitize.PlainText(in.KeyName)
		if in.RequestedQuota != "" || !validTeamKeyName(in.KeyName) || in.GroupID == nil || *in.GroupID <= 0 {
			return decimal.Zero, ErrTeamInvalidInput
		}
		return decimal.Zero, nil
	default:
		return decimal.Zero, ErrTeamInvalidInput
	}
}
