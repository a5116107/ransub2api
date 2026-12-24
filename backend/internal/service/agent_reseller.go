package service

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/shopspring/decimal"
)

var (
	ErrAgentSettlementConflict = infraerrors.Conflict("AGENT_SETTLEMENT_CONFLICT", "Operation ID already used for a different settlement")
	ErrAgentNoPending          = infraerrors.BadRequest("AGENT_NO_PENDING_ENTRIES", "No pending entries in the selected period")
	ErrAgentTooLarge           = infraerrors.BadRequest("AGENT_SETTLEMENT_TOO_LARGE", "Narrow the period to at most 50000 entries")

	ErrAgentRequired         = infraerrors.Forbidden("AGENT_REQUIRED", "Active main-site agent required")
	ErrAgentDisabled         = infraerrors.Forbidden("AGENT_DISABLED", "Agent sales are disabled")
	ErrAgentRate             = infraerrors.BadRequest("AGENT_RATE_INVALID", "Expected a multiplier between 0 and 100 with at most six decimal places")
	ErrAgentPriceConflict    = infraerrors.Conflict("AGENT_PRICE_CONFLICT", "Agent or group unavailable, or sale below purchase price")
	ErrAgentReversalConflict = infraerrors.Conflict("AGENT_REVERSAL_CONFLICT", "Entry unavailable or already reversed")
)

func agentMultiplier(n json.Number) (decimal.Decimal, bool) {
	if len(n) > 48 {
		return decimal.Zero, false
	}
	d, err := decimal.NewFromString(n.String())
	return d, err == nil && d.Exponent() >= -6 && d.Exponent() <= 2 && !d.IsNegative() && d.LessThanOrEqual(decimal.NewFromInt(100))
}

type AgentLedgerTotals struct {
	Commission json.Number `json:"commission"`
	Pending    json.Number `json:"pending"`
	Settled    json.Number `json:"settled"`
}

type AgentUsageSettlement struct {
	OriginalID         *int64      `json:"original_id,omitempty"`
	SettlementBatchID  *int64      `json:"settlement_batch_id,omitempty"`
	UserEmail          string      `json:"user_email,omitempty"`
	GroupName          string      `json:"group_name,omitempty"`
	ID                 int64       `json:"id"`
	RequestID          string      `json:"request_id"`
	UserID             int64       `json:"user_id"`
	GroupID            int64       `json:"group_id"`
	ActualCost         json.Number `json:"actual_cost"`
	PurchaseMultiplier json.Number `json:"purchase_multiplier"`
	SellMultiplier     json.Number `json:"sell_multiplier"`
	PurchaseAmount     json.Number `json:"purchase_amount"`
	CommissionAmount   json.Number `json:"commission_amount"`
	Kind               string      `json:"kind"`
	Status             string      `json:"settlement_status"`
	CreatedAt          time.Time   `json:"created_at"`
	SettledAt          *time.Time  `json:"settled_at,omitempty"`
}

type SettlementPeriod struct {
	OperationID string    `json:"operation_id"`
	Start       time.Time `json:"start"`
	End         time.Time `json:"end"`
}

func validAgentOperation(id string) bool {
	return len(id) >= 8 && len(id) <= 128 && strings.TrimSpace(id) == id && !strings.ContainsRune(id, 0)
}

func (p *SettlementPeriod) Normalize() error {
	p.Start = p.Start.UTC().Truncate(time.Microsecond)
	p.End = p.End.UTC().Truncate(time.Microsecond)
	if !validAgentOperation(p.OperationID) ||
		p.Start.IsZero() || p.Start.Year() < 1 || p.End.Year() > 9999 || !p.End.After(p.Start) || p.End.Sub(p.Start) > 366*24*time.Hour {
		return infraerrors.BadRequest("INVALID_SETTLEMENT_PERIOD", "Invalid settlement period or operation ID")
	}
	return nil
}

type AgentSettlementBatch struct {
	ID          int64       `json:"id"`
	AgentUserID int64       `json:"agent_user_id"`
	Amount      json.Number `json:"amount"`
	EntryCount  int         `json:"entry_count"`
	PeriodStart time.Time   `json:"period_start"`
	PeriodEnd   time.Time   `json:"period_end"`
	Replayed    bool        `json:"replayed"`
}

type AgentProfile struct {
	UserID   int64  `json:"user_id"`
	Email    string `json:"email"`
	Username string `json:"username"`
	IsAgent  bool   `json:"is_agent"`
	AffCode  string `json:"aff_code"`
}
type AgentGroupRate struct {
	GroupID            int64       `json:"group_id"`
	GroupName          string      `json:"group_name"`
	PurchaseMultiplier json.Number `json:"purchase_multiplier"`
	SellMultiplier     json.Number `json:"sell_multiplier"`
	Enabled            bool        `json:"enabled"`
}
type AgentLedgerFilter struct {
	BeforeID, UserID, GroupID int64
	StartAt, EndAt            *time.Time
}

func ParseAgentLedgerFilter(before, user, group, start, end string) (AgentLedgerFilter, error) {
	f := AgentLedgerFilter{}
	invalid := infraerrors.BadRequest("AGENT_LEDGER_FILTER_INVALID", "invalid ledger cursor, customer, group or RFC3339 period")
	for _, field := range []struct {
		raw    string
		target *int64
	}{{before, &f.BeforeID}, {user, &f.UserID}, {group, &f.GroupID}} {
		raw, target := field.raw, field.target
		if raw == "" {
			continue
		}
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			return f, invalid
		}
		*target = v
	}
	for _, field := range []struct {
		raw    string
		target **time.Time
	}{{start, &f.StartAt}, {end, &f.EndAt}} {
		raw, target := field.raw, field.target
		if raw == "" {
			continue
		}
		v, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return f, invalid
		}
		*target = &v
	}
	if f.StartAt != nil && f.EndAt != nil && !f.EndAt.After(*f.StartAt) {
		return f, invalid
	}
	return f, nil
}

type AgentRepository interface {
	ListAgentProfiles(context.Context, string) ([]AgentProfile, error)
	SetAgentEnabled(context.Context, int64, bool) error
	SetAgentPurchaseMultiplier(context.Context, int64, int64, json.Number) error
	SetAgentGroupEnabled(context.Context, int64, int64, bool) error
	SetAgentSellMultiplier(context.Context, int64, int64, json.Number) error
	ListAgentGroupRates(ctx context.Context, agentID int64, self bool) ([]AgentGroupRate, error)
	AgentLedgerTotals(ctx context.Context, agentID int64, self bool) (*AgentLedgerTotals, error)
	ListAgentSettlements(ctx context.Context, agentID int64, self bool, limit int, f AgentLedgerFilter) ([]AgentUsageSettlement, error)
	SettleAgentLedger(context.Context, int64, int64, SettlementPeriod) (*AgentSettlementBatch, error)
	ReverseAgentUsage(context.Context, int64, int64, string) error
}

func (s *AffiliateService) AdminAgentProfiles(ctx context.Context, search string) ([]AgentProfile, error) {
	search = strings.TrimSpace(search)
	if len(search) > 256 || strings.ContainsRune(search, 0) {
		return nil, infraerrors.BadRequest("AGENT_SEARCH_INVALID", "Invalid search term")
	}
	return s.repo.ListAgentProfiles(ctx, search)
}

func (s *AffiliateService) AdminSetAgentEnabled(ctx context.Context, id int64, on bool) error {
	return s.repo.SetAgentEnabled(ctx, id, on)
}

func (s *AffiliateService) AdminSetAgentPurchaseMultiplier(ctx context.Context, id, group int64, n json.Number) error {
	if _, ok := agentMultiplier(n); !ok {
		return ErrAgentRate
	}
	return s.repo.SetAgentPurchaseMultiplier(ctx, id, group, n)
}

func (s *AffiliateService) AdminSetAgentGroupEnabled(ctx context.Context, id, group int64, on bool) error {
	return s.repo.SetAgentGroupEnabled(ctx, id, group, on)
}

func (s *AffiliateService) SetMyAgentSellMultiplier(ctx context.Context, id, group int64, n json.Number) error {
	if _, ok := agentMultiplier(n); !ok {
		return ErrAgentRate
	}
	return s.repo.SetAgentSellMultiplier(ctx, id, group, n)
}

func (s *AffiliateService) AdminListAgentGroupRates(ctx context.Context, id int64) ([]AgentGroupRate, error) {
	return s.repo.ListAgentGroupRates(ctx, id, false)
}

func (s *AffiliateService) GetMyAgentGroupRates(ctx context.Context, id int64) ([]AgentGroupRate, error) {
	return s.repo.ListAgentGroupRates(ctx, id, true)
}

func (s *AffiliateService) AdminAgentTotals(ctx context.Context, id int64) (*AgentLedgerTotals, error) {
	return s.repo.AgentLedgerTotals(ctx, id, false)
}

func (s *AffiliateService) GetMyAgentTotals(ctx context.Context, id int64) (*AgentLedgerTotals, error) {
	return s.repo.AgentLedgerTotals(ctx, id, true)
}

func (s *AffiliateService) AdminAgentLedger(ctx context.Context, id int64, f AgentLedgerFilter) ([]AgentUsageSettlement, error) {
	return s.repo.ListAgentSettlements(ctx, id, false, 100, f)
}

func (s *AffiliateService) GetMyAgentSettlements(ctx context.Context, id int64, limit int, f AgentLedgerFilter) ([]AgentUsageSettlement, error) {
	if limit < 1 || limit > 500 {
		return nil, infraerrors.BadRequest("AGENT_LIMIT_INVALID", "Expected a limit from 1 to 500")
	}
	items, err := s.repo.ListAgentSettlements(ctx, id, true, limit, f)
	if err != nil {
		return nil, err
	}
	for i := range items {
		items[i].UserEmail = maskEmail(items[i].UserEmail)
	}
	return items, nil
}

func (s *AffiliateService) AdminSettleAgent(ctx context.Context, id, actor int64, p SettlementPeriod) (*AgentSettlementBatch, error) {
	return s.repo.SettleAgentLedger(ctx, id, actor, p)
}

func (s *AffiliateService) AdminReverseAgentUsage(ctx context.Context, id, entry int64, op string) error {
	if !validAgentOperation(op) {
		return infraerrors.BadRequest("AGENT_REVERSAL_INVALID", "Invalid operation ID")
	}
	return s.repo.ReverseAgentUsage(ctx, id, entry, op)
}
