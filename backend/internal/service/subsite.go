package service

import (
	"context"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/util/textsanitize"
	"github.com/shopspring/decimal"
)

var (
	ErrSubsiteSettlementConflict = infraerrors.Conflict("AGENT_SETTLEMENT_CONFLICT", "Operation ID already used for a different settlement")
	ErrSubsiteNoPending          = infraerrors.BadRequest("AGENT_NO_PENDING_ENTRIES", "No pending entries in the selected period")
	ErrSubsiteTooLarge           = infraerrors.BadRequest("AGENT_SETTLEMENT_TOO_LARGE", "Narrow the period to at most 50000 entries")
	ErrSubsiteForbidden          = infraerrors.Forbidden("SITE_ACCESS_DENIED", "Site or group is unavailable for this operation")
	ErrSubsiteInvalid            = infraerrors.BadRequest("SITE_INVALID_INPUT", "Invalid site status or group pricing")
)

type Subsite struct {
	ID           int64     `json:"id"`
	OwnerUserID  int64     `json:"owner_user_id"`
	Status       string    `json:"status"`
	SiteName     string    `json:"site_name"`
	SiteSubtitle string    `json:"site_subtitle"`
	LogoURL      string    `json:"logo_url"`
	ContactURL   string    `json:"contact_url"`
	FooterText   string    `json:"footer_text"`
	CreatedAt    time.Time `json:"created_at"`
}

type SubsiteGroup struct {
	GroupID            int64       `json:"group_id"`
	GroupName          string      `json:"group_name"`
	Enabled            bool        `json:"enabled"`
	DisplayName        string      `json:"display_name"`
	PurchaseMultiplier json.Number `json:"purchase_multiplier"`
	SellMultiplier     json.Number `json:"sell_multiplier"`
}

// Match NUMERIC(12,6) without rounding a submitted rate before comparison.
func (g *SubsiteGroup) Normalize() error {
	rate := func(n json.Number) (decimal.Decimal, bool) {
		if len(n) > 48 {
			return decimal.Zero, false
		}
		d, err := decimal.NewFromString(n.String())
		return d, err == nil && d.Exponent() >= -6 && d.Exponent() <= 2 && !d.IsNegative() && d.LessThanOrEqual(decimal.NewFromInt(100))
	}
	buy, buyOK := rate(g.PurchaseMultiplier)
	sell, sellOK := rate(g.SellMultiplier)
	g.DisplayName = textsanitize.PlainText(g.DisplayName)
	if g.GroupID <= 0 || !buyOK || !sellOK || sell.LessThan(buy) || utf8.RuneCountInString(g.DisplayName) > 100 {
		return ErrSubsiteInvalid
	}
	return nil
}

type SubsiteRepository interface {
	List(context.Context) ([]Subsite, error)
	SetStatus(context.Context, int64, string) error
	Groups(context.Context, int64) ([]SubsiteGroup, error)
	SetGroup(context.Context, int64, SubsiteGroup) error
	Settle(context.Context, int64, int64, SettlementPeriod) (*AgentSettlementBatch, error)
}

type SettlementPeriod struct {
	OperationID string    `json:"operation_id"`
	Start       time.Time `json:"start"`
	End         time.Time `json:"end"`
}

func (p *SettlementPeriod) Normalize() error {
	p.Start = p.Start.UTC().Truncate(time.Microsecond)
	p.End = p.End.UTC().Truncate(time.Microsecond)
	if len(p.OperationID) < 8 || len(p.OperationID) > 128 || strings.TrimSpace(p.OperationID) != p.OperationID || strings.ContainsRune(p.OperationID, 0) ||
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
