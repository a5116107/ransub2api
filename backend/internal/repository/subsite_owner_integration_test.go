//go:build integration

package repository_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

const mySitesPath = "/api/v1/my-sites"

func siteResponse[T any](t *testing.T, body string) T {
	t.Helper()
	var got struct {
		Data T `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &got))
	return got.Data
}

func TestMySitesHTTP(t *testing.T) {
	ctx := t.Context()
	f := newTeamHTTPFixture(t)
	api := newCollaborationHTTP(t, f)
	uid := f.newUser("owner@sites.test.invalid")
	owner := f.token(uid)
	stranger := f.token(f.UserID)
	const create = `{"site_name":" <b>Company</b> "}`
	call := func(method, path, body string, want int) string {
		t.Helper()
		return api.request(owner, method, mySitesPath+path, body, want)
	}
	api.request("", "GET", mySitesPath, "", 401)
	f.exec(`DELETE FROM settings WHERE key='subsites_enabled'`)
	require.Contains(t, call("GET", "", "", 503), "SITE_UNAVAILABLE")
	call("POST", "", create, 503)
	require.NoError(t, api.settings.SaveCollaborationSettings(ctx, service.CollaborationSettings{SubsitesEnabled: true}))
	require.Empty(t, siteResponse[[]service.Subsite](t, call("GET", "", "", 200)))
	for _, bad := range []string{`{"site_name":"   "}`, `{"site_name":"a","status":"active"}`, `{"site_name":"a","site_name":"b"}`, `{"site_name":"` + strings.Repeat("a", 101) + `"}`} {
		call("POST", "", bad, 400)
	}
	site := siteResponse[service.Subsite](t, call("POST", "", create, 201))
	id := site.ID
	require.Positive(t, id)
	require.Equal(t, uid, site.OwnerUserID)
	require.Equal(t, "pending", site.Status)
	require.Equal(t, "Company", site.SiteName)
	call("POST", "", create, 409)
	path := fmt.Sprintf("/%d", id)
	call("GET", "/0", "", 400)
	call("GET", "/9223372036854775807", "", 403)
	other := siteResponse[service.Subsite](t, api.request(stranger, "POST", mySitesPath, create, 201))
	require.Equal(t, []service.Subsite{site}, siteResponse[[]service.Subsite](t, call("GET", fmt.Sprintf("?owner_user_id=%d", f.UserID), "", 200)))
	for _, suffix := range []string{"", "/customers", "/domains", "/ledger", "/groups"} {
		api.request(stranger, "GET", mySitesPath+path+suffix, "", 403)
	}
	const brand = `{"site_name":"Public","site_subtitle":"<b>Tag</b>","logo_url":"https://static.example.org/p.png","contact_url":"https://contact.example.org/","footer_text":"brand-audit-marker"}`
	api.request(stranger, "PUT", mySitesPath+path+"/brand", brand, 403)
	call("PUT", path+"/brand", strings.Replace(brand, "p.png", "p.svg", 1), 400)
	call("PUT", path+"/brand", strings.Replace(brand, `"site_name"`, `"owner_user_id":99999999,"site_name"`, 1), 400)
	call("PUT", path+"/brand", strings.Replace(brand, `"site_name"`, `"status":"active","site_name"`, 1), 200)
	detail := siteResponse[service.Subsite](t, call("GET", path, "", 200))
	require.Equal(t, "pending", detail.Status)
	require.Equal(t, "Tag", detail.SiteSubtitle)
	require.Equal(t, "Public", detail.SiteName)
	echoed, err := json.Marshal(detail)
	require.NoError(t, err)
	call("PUT", path+"/brand", string(echoed), 200)
	call("PUT", path+"/groups", `{"group_id":1,"enabled":true,"display_name":"a","purchase_multiplier":1,"sell_multiplier":2}`, 403)
	require.JSONEq(t, `{"code":0,"message":"success","data":{"entries":[],"totals":{"commission":0,"settled":0,"pending":0}}}`, call("GET", path+"/ledger", "", 200))
	one := f.newUser("one@sites.test.invalid")
	two := f.newUser("two@sites.test.invalid")
	removed := f.newUser("deleted@sites.test.invalid")
	f.exec(`UPDATE users SET subsite_id=$1,balance=1.25 WHERE id IN ($2,$3,$4)`, id, one, two, removed)
	f.exec(`UPDATE users SET deleted_at=now() WHERE id=$1`, removed)
	f.exec(`UPDATE users SET subsite_id=$1 WHERE id=$2`, other.ID, f.newUser("another@sites.test.invalid"))
	for i, want := range []int64{two, one} {
		users := siteResponse[[]service.SubsiteCustomer](t, call("GET", path+fmt.Sprintf("/customers?page=%d&page_size=1", i+1), "", 200))
		require.Len(t, users, 1)
		require.Equal(t, want, users[0].ID)
		require.True(t, strings.HasPrefix(users[0].Balance.String(), "1.25"))
	}
	call("GET", path+"/customers?page=9223372036854775807&page_size=100", "", 400)
	call("GET", path+"/customers?page_size=101", "", 400)
	require.Len(t, siteResponse[[]service.SubsiteCustomer](t, call("GET", path+"/customers", "", 200)), 2)
	api.request(f.token(one), "POST", mySitesPath, create, 403)
	f.exec(`UPDATE users SET subsite_id=$1 WHERE id=$2`, other.ID, uid)
	call("GET", path+"/ledger", "", 403)
	call("GET", "", "", 403)
	f.exec(`UPDATE users SET subsite_id=NULL WHERE id=$1`, uid)
	f.exec(`UPDATE subsites SET status='closed' WHERE id=$1`, id)
	call("PUT", path+"/brand", brand, 403)
	call("GET", path+"/ledger", "", 200)
	next := siteResponse[service.Subsite](t, call("POST", "", create, 201))
	require.Greater(t, next.ID, id)
	require.Len(t, siteResponse[[]service.Subsite](t, call("GET", "", "", 200)), 2)
	require.NoError(t, api.settings.SaveCollaborationSettings(ctx, service.CollaborationSettings{}))
	call("GET", path+"/ledger", "", 503)
	call("PUT", fmt.Sprintf("/%d/brand", next.ID), brand, 503)
	api.audit.Stop()
	var reads, writes, leaks int
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE action='my_sites.ledger.read' AND status_code=200),
        count(*) FILTER (WHERE action='my_sites.brand.update' AND status_code=200),
        count(*) FILTER (WHERE request_body LIKE '%brand-audit-marker%') FROM audit_logs WHERE actor_user_id=$1`, uid).Scan(&reads, &writes, &leaks))
	require.Equal(t, []int{2, 2, 0}, []int{reads, writes, leaks})
}

func TestMySiteDomainsHTTP(t *testing.T) {
	ctx := t.Context()
	f := newTeamHTTPFixture(t)
	var mu sync.Mutex
	var expected, answer string
	var onLookup func() error
	lookups := 0
	api := collaborationWithDNS(t, f, func(ctx context.Context, name string) ([]string, error) {
		mu.Lock()
		defer mu.Unlock()
		lookups++
		if _, ok := ctx.Deadline(); !ok || name != expected {
			return nil, fmt.Errorf("unexpected lookup: %s", name)
		}
		if onLookup != nil {
			if err := onLookup(); err != nil {
				return nil, err
			}
		}
		return []string{"unrelated", answer}, nil
	})
	setResponse := func(host, value string, fn func() error) {
		mu.Lock()
		defer mu.Unlock()
		expected = "_sub2api-verification." + host + "."
		answer = value
		onLookup = fn
	}
	require.NoError(t, api.settings.SaveCollaborationSettings(ctx, service.CollaborationSettings{SubsitesEnabled: true}))
	f.exec(`INSERT INTO settings(key,value) VALUES ('api_base_url','https://api.example.org:443/v1'),('frontend_url','https://www.example.org') ON CONFLICT(key) DO UPDATE SET value=excluded.value`)
	uid := f.newUser("dns@sites.test.invalid")
	owner := f.token(uid)
	site := siteResponse[service.Subsite](t, api.request(owner, "POST", mySitesPath, `{"site_name":"Company"}`, 201))
	root := fmt.Sprintf("%s/%d/domains", mySitesPath, site.ID)
	add := func(host string, want int) service.SubsiteDomain {
		t.Helper()
		raw := api.request(owner, "POST", root, fmt.Sprintf(`{"domain":%q}`, host), want)
		if want != 201 {
			return service.SubsiteDomain{}
		}
		d := siteResponse[service.SubsiteDomain](t, raw)
		require.Len(t, d.VerificationToken, 48)
		require.Equal(t, "pending", d.Status)
		return d
	}
	for _, bad := range []string{"main.example.org", "API.EXAMPLE.ORG.", "www.example.org", "localhost", "127.0.0.1"} {
		add(bad, 400)
	}
	d := add("Shop.Example.ORG.", 201)
	require.Equal(t, "shop.example.org", d.Domain)
	add(d.Domain, 409)
	list := func() []service.SubsiteDomain {
		t.Helper()
		raw := api.request(owner, "GET", root, "", 200)
		require.False(t, strings.Contains(raw, "verification_token") || strings.Contains(raw, d.VerificationToken))
		return siteResponse[[]service.SubsiteDomain](t, raw)
	}
	require.Equal(t, "pending", list()[0].Status)
	verify := func(domain service.SubsiteDomain, user string, want int) {
		t.Helper()
		api.request(user, "POST", fmt.Sprintf("%s/%d/verify", root, domain.ID), "", want)
	}
	verify(d, f.token(f.UserID), 403)
	setResponse(d.Domain, "mismatch", nil)
	verify(d, owner, 400)
	setResponse(d.Domain, d.VerificationToken, nil)
	verify(d, owner, 200)
	require.Equal(t, "verified", list()[0].Status)
	sites := repository.NewSubsiteRepository(f.DB)
	require.NoError(t, sites.SetStatus(ctx, site.ID, "active"))
	require.Equal(t, "active", list()[0].Status)
	second := add("another.example.org", 201)
	setResponse(second.Domain, "kedaya-verify="+second.VerificationToken, nil)
	verify(second, owner, 200)
	require.Equal(t, "active", list()[1].Status)
	third := add("third.example.org", 201)
	setResponse(third.Domain, third.VerificationToken, func() error {
		_, err := f.DB.ExecContext(ctx, `UPDATE subsite_domains SET status='revoked' WHERE id=$1`, third.ID)
		return err
	})
	verify(third, owner, 403)
	verify(third, owner, 403)
	require.Equal(t, "revoked", list()[2].Status)
	for i := 3; i < 9; i++ {
		add(fmt.Sprintf("s%d.example.org", i), 201)
	}
	final := add("final.example.org", 201)
	add("extra.example.org", 400)
	setResponse(final.Domain, final.VerificationToken, func() error { return sites.SetStatus(ctx, site.ID, "closed") })
	verify(final, owner, 403)
	require.Equal(t, "pending", list()[9].Status)
	add("closed.example.org", 403)
	mu.Lock()
	got := lookups
	mu.Unlock()
	require.Equal(t, 5, got)
}

func TestMySiteLedgerScopeHTTP(t *testing.T) {
	ctx := t.Context()
	f := newTeamHTTPFixture(t)
	api := newCollaborationHTTP(t, f)
	require.NoError(t, api.settings.SaveCollaborationSettings(ctx, service.CollaborationSettings{SubsitesEnabled: true}))
	owner := f.newUser("ledger@sites.test.invalid")
	sites := repository.NewSubsiteRepository(f.DB)
	old, err := sites.Create(ctx, owner, "Archive")
	require.NoError(t, err)
	require.NoError(t, sites.SetStatus(ctx, old.ID, "closed"))
	site, err := sites.Create(ctx, owner, "Shop")
	require.NoError(t, err)
	token := f.token(owner)
	ledger := func() service.SubsiteLedger {
		t.Helper()
		return siteResponse[service.SubsiteLedger](t, api.request(token, "GET", fmt.Sprintf("%s/%d/ledger", mySitesPath, site.ID), "", 200))
	}
	const cols = `INSERT INTO agent_usage_settlements(request_id,api_key_id,user_id,agent_user_id,group_id,actual_cost,purchase_multiplier,sell_multiplier,base_cost,purchase_amount,commission_amount,subsite_id,created_at,kind,original_id) `
	f.exec(cols+`SELECT 'line-'||i,$1,$2,$3,1,0.00000002,1,2,0.00000001,0.00000001,0.00000001,$4,'2026-01-01','accrual',NULL FROM generate_series(1,201) i`, f.KeyID, f.UserID, owner, site.ID)
	f.exec(cols + `SELECT 'refund',api_key_id,user_id,agent_user_id,group_id,-actual_cost,purchase_multiplier,sell_multiplier,-base_cost,-purchase_amount,-commission_amount,subsite_id,created_at,'refund',id FROM agent_usage_settlements WHERE request_id='line-1'`)
	f.exec(cols+`VALUES('large',$1,$2,$3,1,900719925474.09999999,0,1,1,0,900719925474.09999999,$4,'2026-01-01','accrual',NULL)`, f.KeyID, f.UserID, owner, site.ID)
	for i, scope := range []struct {
		uid  int64
		site any
	}{{owner, nil}, {owner, old.ID}, {f.UserID, site.ID}} {
		f.exec(cols+`VALUES($1,$2,$3,$4,1,10,0,1,1,0,10,$5,'2026-01-01','accrual',NULL)`, fmt.Sprintf("excluded-%d", i), f.KeyID, f.UserID, scope.uid, scope.site)
	}
	before := ledger()
	require.Len(t, before.Entries, 200)
	require.Equal(t, "900719925474.10000199", before.Totals.Commission.String())
	require.Equal(t, before.Totals.Pending, before.Totals.Commission)
	require.Equal(t, "900719925474.09999999", before.Entries[0].ActualCost.String())
	require.Equal(t, "refund", before.Entries[1].Kind)
	require.Equal(t, "-0.00000001", before.Entries[1].CommissionAmount.String())
	require.Equal(t, "line-4", before.Entries[199].RequestID)
	start := time.Date(2025, 12, 31, 0, 0, 0, 0, time.UTC)
	batch, err := sites.Settle(ctx, site.ID, owner, service.SettlementPeriod{OperationID: "owner-ledger-1", Start: start, End: start.Add(72 * time.Hour)})
	require.NoError(t, err)
	require.Equal(t, 203, batch.EntryCount)
	require.Equal(t, before.Totals.Commission, batch.Amount)
	after := ledger()
	require.Equal(t, before.Totals.Commission, after.Totals.Settled)
	require.Equal(t, "0", after.Totals.Pending.String())
	for _, entry := range after.Entries {
		require.Equal(t, "settled", entry.Status)
		require.NotNil(t, entry.SettledAt)
	}
}

func TestMySiteConcurrentUpdates(t *testing.T) {
	ctx := t.Context()
	f := newTeamHTTPFixture(t)
	sites := repository.NewSubsiteRepository(f.DB)
	owner := f.UserID
	f.exec(`INSERT INTO settings(key,value) VALUES('subsites_enabled','true') ON CONFLICT(key) DO UPDATE SET value='true'`)
	site, err := sites.Create(ctx, owner, "Shop")
	require.NoError(t, err)
	require.NoError(t, sites.SetStatus(ctx, site.ID, "active"))
	g := &service.Group{Name: "owner-pricing", Status: service.StatusActive, Platform: service.PlatformAnthropic, SubscriptionType: service.SubscriptionTypeStandard, RateMultiplier: 1}
	require.NoError(t, repository.NewGroupRepository(f.Client, f.DB).Create(ctx, g))
	price := service.SubsiteGroup{GroupID: g.ID, PurchaseMultiplier: "1", SellMultiplier: "3", Enabled: true}
	require.ErrorIs(t, sites.SetOwnedGroup(ctx, owner, site.ID, price), service.ErrSubsiteForbidden)
	require.NoError(t, sites.SetGroup(ctx, site.ID, price))
	price.SellMultiplier = "4"
	stranger := f.newUser("pricing@sites.test.invalid")
	require.ErrorIs(t, sites.SetOwnedGroup(ctx, stranger, site.ID, price), service.ErrSubsiteForbidden)
	blocked := func(sql string, want error, args ...any) {
		t.Helper()
		tx, err := f.DB.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback() }()
		var pid int
		require.NoError(t, tx.QueryRowContext(ctx, sql+` RETURNING pg_backend_pid()`, args...).Scan(&pid))
		done := make(chan error, 1)
		go func() { done <- sites.SetOwnedGroup(ctx, owner, site.ID, price) }()
		waitForCollaborationBlocker(t, f, pid)
		require.NoError(t, tx.Commit())
		require.ErrorIs(t, <-done, want)
	}
	blocked(`UPDATE subsite_groups SET purchase_multiplier=2 WHERE subsite_id=$1`, service.ErrSubsiteConflict, site.ID)
	price.PurchaseMultiplier = "2"
	blocked(`UPDATE settings SET value='false' WHERE key='subsites_enabled'`, service.ErrSubsiteDisabled)
	f.exec(`UPDATE settings SET value='true' WHERE key='subsites_enabled'`)
	blocked(`UPDATE subsites SET status='closed' WHERE id=$1`, service.ErrSubsiteForbidden, site.ID)
	groups, err := sites.OwnedGroups(ctx, owner, site.ID)
	require.NoError(t, err)
	require.Len(t, groups, 1)
	require.Equal(t, "2.000000", groups[0].PurchaseMultiplier.String())
	require.Equal(t, "3.000000", groups[0].SellMultiplier.String())
}
