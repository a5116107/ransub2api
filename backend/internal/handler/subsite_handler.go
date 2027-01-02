package handler

import (
	"context"
	"math"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

type SubsiteHandler struct {
	sites        service.SubsiteRepository
	frontendHost string
	lookupTXT    func(context.Context, string) ([]string, error)
}

func ProvideSubsiteHandler(sites service.SubsiteRepository, cfg *config.Config) *SubsiteHandler {
	return NewSubsiteHandler(sites, cfg.Server.FrontendURL, net.DefaultResolver.LookupTXT)
}

func NewSubsiteHandler(sites service.SubsiteRepository, frontend string, lookup func(context.Context, string) ([]string, error)) *SubsiteHandler {
	h := &SubsiteHandler{sites: sites, lookupTXT: lookup}
	if u, err := url.Parse(frontend); err == nil {
		h.frontendHost, _ = service.NormalizeSubsiteDomain(u.Hostname())
	}
	return h
}

func ownerSite(c *gin.Context) (int64, int64, bool) {
	uid, ok := collaborationActor(c, service.ErrSubsiteForbidden)
	if !ok {
		return 0, 0, false
	}
	id, ok := positivePathID(c, "id")
	return uid, id, ok
}

func (h *SubsiteHandler) List(c *gin.Context) {
	uid, ok := collaborationActor(c, service.ErrSubsiteForbidden)
	if !ok {
		return
	}
	data, err := h.sites.ListOwned(c.Request.Context(), uid)
	if !response.ErrorFrom(c, err) {
		response.Success(c, data)
	}
}

func (h *SubsiteHandler) OpeningConfig(c *gin.Context) {
	uid, ok := collaborationActor(c, service.ErrSubsiteForbidden)
	if !ok {
		return
	}
	data, err := h.sites.OpeningConfig(c.Request.Context(), uid)
	if !response.ErrorFrom(c, err) {
		response.Success(c, data)
	}
}

func (h *SubsiteHandler) Create(c *gin.Context) {
	uid, ok := collaborationActor(c, service.ErrSubsiteForbidden)
	if !ok {
		return
	}
	var input service.SubsiteOpeningInput
	var mode string
	if !httputil.DecodeFields(c, map[string]any{
		"site_name": &input.SiteName, "expected_fee": &input.ExpectedFee, "pay_opening_fee": &input.PayOpeningFee,
		"domain_mode": &mode, "custom_domain": &input.CustomDomain,
		"platform_prefix": &input.PlatformPrefix, "platform_suffix": &input.PlatformSuffix,
	}, "expected_fee", "pay_opening_fee", "domain_mode", "custom_domain", "platform_prefix", "platform_suffix") || (input.PayOpeningFee && input.ExpectedFee == "") {
		response.BadRequest(c, "Expected site_name; confirming payment requires numeric expected_fee")
		return
	}
	platform := input.PlatformPrefix != "" || input.PlatformSuffix != ""
	switch {
	case (mode == "" || mode == "none") && !platform && input.CustomDomain == "":
	case mode == "custom" && !platform:
		domain, err := service.NormalizeSubsiteDomain(input.CustomDomain)
		if response.ErrorFrom(c, err) {
			return
		}
		input.CustomDomain = domain
	case mode == "platform" && input.CustomDomain == "" && strings.TrimSpace(input.PlatformPrefix) != "" && strings.TrimSpace(input.PlatformSuffix) != "":
	default:
		response.ErrorFrom(c, service.ErrSubsiteInvalid)
		return
	}
	if mode == "custom" || mode == "platform" {
		c.Header("Cache-Control", "private, no-store")
		input.RequestHost = subsiteRequestHost(c)
		input.FrontendHost = h.frontendHost
	}
	data, err := h.sites.Create(c.Request.Context(), uid, input)
	if !response.ErrorFrom(c, err) {
		response.Created(c, data)
	}
}

func (h *SubsiteHandler) Detail(c *gin.Context) {
	uid, id, ok := ownerSite(c)
	if !ok {
		return
	}
	data, err := h.sites.GetOwned(c.Request.Context(), uid, id)
	if !response.ErrorFrom(c, err) {
		response.Success(c, data)
	}
}

func (h *SubsiteHandler) Brand(c *gin.Context) {
	uid, id, ok := ownerSite(c)
	if !ok {
		return
	}
	// The upstream form echoes the complete site. Never persist its metadata.
	var s service.Subsite
	if !httputil.DecodeFields(c, map[string]any{
		"site_name": &s.SiteName, "site_subtitle": &s.SiteSubtitle, "logo_url": &s.LogoURL, "contact_url": &s.ContactURL, "footer_text": &s.FooterText,
		"id": &s.ID, "owner_user_id": &s.OwnerUserID, "status": &s.Status, "created_at": &s.CreatedAt,
	}, "id", "owner_user_id", "status", "created_at") || (s.ID != 0 && s.ID != id) || (s.OwnerUserID != 0 && s.OwnerUserID != uid) {
		response.BadRequest(c, "Expected site branding for the current site")
		return
	}
	if !response.ErrorFrom(c, h.sites.UpdateBrand(c.Request.Context(), uid, id, s)) {
		response.Success(c, gin.H{"updated": true})
	}
}

func (h *SubsiteHandler) Groups(c *gin.Context) {
	uid, id, ok := ownerSite(c)
	if !ok {
		return
	}
	data, err := h.sites.OwnedGroups(c.Request.Context(), uid, id)
	if !response.ErrorFrom(c, err) {
		response.Success(c, data)
	}
}

func (h *SubsiteHandler) SetGroup(c *gin.Context) {
	uid, id, ok := ownerSite(c)
	if !ok {
		return
	}
	var g service.SubsiteGroup
	if !httputil.DecodeFields(c, map[string]any{
		"group_id": &g.GroupID, "group_name": &g.GroupName, "enabled": &g.Enabled, "display_name": &g.DisplayName,
		"purchase_multiplier": &g.PurchaseMultiplier, "sell_multiplier": &g.SellMultiplier,
	}, "group_name") {
		response.BadRequest(c, "Expected group pricing and current purchase multiplier")
		return
	}
	if !response.ErrorFrom(c, h.sites.SetOwnedGroup(c.Request.Context(), uid, id, g)) {
		response.Success(c, gin.H{"updated": true})
	}
}

func (h *SubsiteHandler) Customers(c *gin.Context) {
	uid, id, ok := ownerSite(c)
	if !ok {
		return
	}
	page, e1 := strconv.Atoi(c.DefaultQuery("page", "1"))
	size, e2 := strconv.Atoi(c.DefaultQuery("page_size", "50"))
	if e1 != nil || e2 != nil || page < 1 || size < 1 || size > 100 || page > math.MaxInt/size {
		response.BadRequest(c, "Invalid page or page_size")
		return
	}
	data, err := h.sites.Customers(c.Request.Context(), uid, id, size, (page-1)*size)
	if !response.ErrorFrom(c, err) {
		response.Success(c, data)
	}
}

func (h *SubsiteHandler) Ledger(c *gin.Context) {
	uid, id, ok := ownerSite(c)
	if !ok {
		return
	}
	data, err := h.sites.Ledger(c.Request.Context(), uid, id)
	if !response.ErrorFrom(c, err) {
		response.Success(c, data)
	}
}

func (h *SubsiteHandler) Domains(c *gin.Context) {
	uid, id, ok := ownerSite(c)
	if !ok {
		return
	}
	data, err := h.sites.Domains(c.Request.Context(), uid, id)
	if !response.ErrorFrom(c, err) {
		response.Success(c, data)
	}
}

func subsiteRequestHost(c *gin.Context) string {
	host, _ := service.NormalizeSubsiteDomain((&url.URL{Host: c.Request.Host}).Hostname())
	return host
}

func (h *SubsiteHandler) AddDomain(c *gin.Context) {
	uid, id, ok := ownerSite(c)
	if !ok {
		return
	}
	var raw string
	if !httputil.DecodeFields(c, map[string]any{"domain": &raw}) {
		response.BadRequest(c, "Expected domain")
		return
	}
	domain, err := service.NormalizeSubsiteDomain(raw)
	if err != nil || domain == subsiteRequestHost(c) || domain == h.frontendHost {
		response.ErrorFrom(c, service.ErrSubsiteInvalid)
		return
	}
	data, err := h.sites.AddDomain(c.Request.Context(), uid, id, domain)
	if !response.ErrorFrom(c, err) {
		response.Created(c, data)
	}
}

func (h *SubsiteHandler) VerifyDomain(c *gin.Context) {
	uid, id, ok := ownerSite(c)
	if !ok {
		return
	}
	domainID, ok := positivePathID(c, "domain_id")
	if !ok {
		return
	}
	ctx := c.Request.Context()
	d, err := h.sites.DomainChallenge(ctx, uid, id, domainID)
	if response.ErrorFrom(c, err) {
		return
	}
	domain, err := service.NormalizeSubsiteDomain(d.Domain)
	if err != nil || d.VerificationToken == "" {
		response.ErrorFrom(c, service.ErrSubsiteDNS)
		return
	}
	deadline, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	records, err := h.lookupTXT(deadline, "_sub2api-verification."+domain+".")
	if err == nil {
		for _, record := range records {
			value := strings.TrimSpace(record)
			if value == d.VerificationToken || value == "kedaya-verify="+d.VerificationToken {
				if !response.ErrorFrom(c, h.sites.VerifyDomain(ctx, uid, *d)) {
					response.Success(c, gin.H{"verified": true})
				}
				return
			}
		}
	}
	response.ErrorFrom(c, service.ErrSubsiteDNS)
}
