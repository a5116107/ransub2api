package service

import (
	"encoding/json"
	"time"

	"github.com/shopspring/decimal"
)

type TeamActivity struct {
	ID         int64            `json:"id"`
	ActorID    int64            `json:"actor_id"`
	ActorName  string           `json:"actor_name"`
	TargetID   *int64           `json:"target_id,omitempty"`
	TargetName string           `json:"target_name,omitempty"`
	Action     string           `json:"action"`
	ObjectID   *int64           `json:"object_id,omitempty"`
	Details    TeamEventDetails `json:"details"`
	CreatedAt  time.Time        `json:"created_at"`
}

// Keep this allow-list narrow. Never serialize request bodies or secrets.
type TeamEventDetails struct {
	Role          string       `json:"role,omitempty"`
	Status        string       `json:"status,omitempty"`
	Period        string       `json:"period,omitempty"`
	Quota         *json.Number `json:"quota,omitempty"`
	PreviousQuota *json.Number `json:"previous_quota,omitempty"`
	GroupIDs      *[]int64     `json:"group_ids,omitempty"`
	Amount        *json.Number `json:"amount,omitempty"`
	Kind          string       `json:"kind,omitempty"`
	Changes       []string     `json:"changes,omitempty"`
}

type TeamAttentionMember struct {
	UserID   int64           `json:"user_id"`
	Username string          `json:"username"`
	Used     decimal.Decimal `json:"used"`
	Limit    decimal.Decimal `json:"limit"`
}

type TeamAttention struct {
	PendingInvitations int64                 `json:"pending_invitations"`
	NearLimit          []TeamAttentionMember `json:"near_limit"`
}
