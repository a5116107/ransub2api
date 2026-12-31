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
	ErrSubsiteDisabled                    = infraerrors.ServiceUnavailable("SITE_UNAVAILABLE", "This site is unavailable")
	ErrSubsiteConflict                    = infraerrors.Conflict("SITE_CONFLICT", "Site, domain or price changed. Refresh and retry")
	ErrSubsiteOpeningFeeSnapshotInvalid   = infraerrors.Conflict("SITE_OPENING_FEE_SNAPSHOT_INVALID", "The original charge needs manual reconciliation before the application can be closed.")
	ErrSubsiteOpeningFeeWalletUnavailable = infraerrors.Conflict("SITE_OPENING_FEE_WALLET_UNAVAILABLE", "The original wallet needs manual reconciliation before the application can be closed.")
	ErrSubsiteOpeningFeeChanged           = infraerrors.Conflict("SITE_OPENING_FEE_CHANGED", "Opening fee changed. Refresh and confirm the current amount.")
	ErrSubsiteOpeningFeeUnavailable       = infraerrors.Conflict("SITE_OPENING_FEE_UNAVAILABLE", "The opening fee is not configured correctly.")
	ErrSubsitePaidOpeningUnavailable      = infraerrors.Conflict("SITE_PAID_OPENING_UNAVAILABLE", "Paid site applications are not yet available.")
	ErrSubsiteDomainTaken                 = infraerrors.Conflict("SITE_DOMAIN_TAKEN", "This domain is already registered")
	ErrSubsiteDNS                         = infraerrors.BadRequest("SITE_DNS_UNVERIFIED", "Domain verification record did not match")
	ErrSubsiteForbidden                   = infraerrors.Forbidden("SITE_ACCESS_DENIED", "Site or group is unavailable for this operation")
	ErrSubsiteInvalid                     = infraerrors.BadRequest("SITE_INVALID_INPUT", "Invalid site details or pricing")
)

type SubsiteOpeningConfig struct {
	OpeningFee           string `json:"opening_fee"`
	PaidOpeningAvailable bool   `json:"paid_opening_available"`
	SubsitePlatformPolicy
}

// SubsiteApplication preserves the original site fields for older clients.
type SubsiteApplication struct {
	*Subsite
	InitialDomain *SubsiteDomain `json:"initial_domain,omitempty"`
}

type SubsiteOpeningInput struct {
	SiteName       string
	ExpectedFee    json.Number
	PayOpeningFee  bool
	CustomDomain   string
	PlatformPrefix string
	PlatformSuffix string
	RequestHost    string
	FrontendHost   string
}

// ParseSubsiteOpeningFee accepts only nonnegative fixed-point prices that
// can be stored without rounding in the official two-decimal fee column.
func ParseSubsiteOpeningFee(raw string) (decimal.Decimal, bool) {
	if len(raw) == 0 || len(raw) > 48 || strings.HasPrefix(raw, ".") || strings.HasSuffix(raw, ".") {
		return decimal.Zero, false
	}
	for _, c := range raw {
		if c != '.' && (c < '0' || c > '9') {
			return decimal.Zero, false
		}
	}
	fee, err := decimal.NewFromString(raw)
	return fee, err == nil && fee.Equal(fee.Truncate(2)) && fee.LessThanOrEqual(decimal.NewFromInt(100000))
}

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
	buy, buyOK := agentMultiplier(g.PurchaseMultiplier)
	sell, sellOK := agentMultiplier(g.SellMultiplier)
	g.DisplayName = textsanitize.PlainText(g.DisplayName)
	if g.GroupID <= 0 || !buyOK || !sellOK || sell.LessThan(buy) || utf8.RuneCountInString(g.DisplayName) > 100 {
		return ErrSubsiteInvalid
	}
	return nil
}

type SubsiteDomain struct {
	ID                int64  `json:"id"`
	SubsiteID         int64  `json:"subsite_id"`
	Domain            string `json:"domain"`
	Status            string `json:"status"`
	VerificationToken string `json:"verification_token,omitempty"`
	Kind              string `json:"domain_kind,omitempty"`
}

type SubsiteCustomer struct {
	ID        int64       `json:"id"`
	Username  string      `json:"username"`
	Email     string      `json:"email"`
	Status    string      `json:"status"`
	Balance   json.Number `json:"balance"`
	CreatedAt time.Time   `json:"created_at"`
}

type SubsiteLedger struct {
	Totals  AgentLedgerTotals      `json:"totals"`
	Entries []AgentUsageSettlement `json:"entries"`
}

type SubsiteRepository interface {
	// Owner operations take the authenticated user first, then the site ID.
	ListOwned(context.Context, int64) ([]Subsite, error)
	OpeningConfig(context.Context, int64) (SubsiteOpeningConfig, error)
	Create(ctx context.Context, owner int64, input SubsiteOpeningInput) (*SubsiteApplication, error)
	GetOwned(context.Context, int64, int64) (*Subsite, error)
	UpdateBrand(context.Context, int64, int64, Subsite) error
	Domains(context.Context, int64, int64) ([]SubsiteDomain, error)
	AddDomain(context.Context, int64, int64, string) (*SubsiteDomain, error)
	DomainChallenge(context.Context, int64, int64, int64) (*SubsiteDomain, error)
	VerifyDomain(context.Context, int64, SubsiteDomain) error
	OwnedGroups(context.Context, int64, int64) ([]SubsiteGroup, error)
	SetOwnedGroup(context.Context, int64, int64, SubsiteGroup) error
	Customers(context.Context, int64, int64, int, int) ([]SubsiteCustomer, error)
	Ledger(context.Context, int64, int64) (*SubsiteLedger, error)

	List(context.Context) ([]Subsite, error)
	SetStatus(context.Context, int64, string) error
	Groups(context.Context, int64) ([]SubsiteGroup, error)
	SetGroup(context.Context, int64, SubsiteGroup) error
	Settle(context.Context, int64, int64, SettlementPeriod) (*AgentSettlementBatch, error)
}
