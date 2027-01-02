//go:build integration

package repository_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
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

func TestSubsiteOpeningFeeGuard(t *testing.T) {
	ctx := t.Context()
	f := newTeamHTTPFixture(t)
	api := newCollaborationHTTP(t, f)
	require.NoError(t, api.settings.SaveCollaborationSettings(ctx, service.CollaborationSettings{SubsitesEnabled: true}))
	owner := f.token(f.UserID)
	const create = `{"site_name":"Shop"}`
	for _, fee := range []string{"4.56", "NaN", "-1"} {
		f.exec(`UPDATE settings SET value=$1 WHERE key='subsite_opening_fee'`, fee)
		api.request(owner, "POST", mySitesPath, create, 409)
	}
	var unchanged bool
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT balance=100 AND NOT EXISTS(SELECT FROM subsites WHERE owner_user_id=$1) FROM users WHERE id=$1`, f.UserID).Scan(&unchanged))
	require.True(t, unchanged)
	f.exec(`UPDATE settings SET value='0.00' WHERE key='subsite_opening_fee'`)
	api.request(owner, "POST", mySitesPath, create, 201)
}

func TestSubsiteOpeningFeeQuote(t *testing.T) {
	ctx := t.Context()
	f := newTeamHTTPFixture(t)
	api := newCollaborationHTTP(t, f)
	owner := f.token(f.UserID)
	const path = mySitesPath + "/opening-config"
	api.request("", "GET", path, "", 401)
	api.request(owner, "GET", path, "", 503)
	require.NoError(t, api.settings.SaveCollaborationSettings(ctx, service.CollaborationSettings{SubsitesEnabled: true}))
	checkQuote := func(fee, expected string) {
		got := siteResponse[service.SubsiteOpeningConfig](t, api.request(owner, "GET", path, "", 200))
		require.Equal(t, fee, got.OpeningFee)
		require.Contains(t, api.request(owner, "POST", mySitesPath, `{"site_name":"Shop","expected_fee":`+expected+`}`, 409), "SITE_OPENING_FEE_CHANGED")
	}
	checkQuote("0.00", "4.56")
	f.exec(`UPDATE settings SET value=' 004.560 ' WHERE key='subsite_opening_fee'`)
	checkQuote("4.56", "0")
	require.Contains(t, api.request(owner, "POST", mySitesPath, `{"site_name":"Shop","expected_fee":4.56}`, 409), "SITE_PAID_OPENING_UNAVAILABLE")
	for _, bad := range []string{`null`, `"4.56"`, `4.561`, `-0`, `1e999999999`} {
		api.request(owner, "POST", mySitesPath, `{"site_name":"Shop","expected_fee":`+bad+`}`, 400)
	}
	api.request(owner, "POST", mySitesPath, `{"site_name":"Shop","expected_fee":0,"expected_fee":4.56}`, 400)
	f.exec(`UPDATE settings SET value='100000.00' WHERE key='subsite_opening_fee'`)
	maximum := siteResponse[service.SubsiteOpeningConfig](t, api.request(owner, "GET", path, "", 200))
	require.Equal(t, "100000.00", maximum.OpeningFee)
	require.Contains(t, api.request(owner, "POST", mySitesPath, `{"site_name":"Shop","expected_fee":100000.00}`, 409), "SITE_PAID_OPENING_UNAVAILABLE")
	for _, invalid := range []string{"NaN", "0.004", "4.561", "-1", "100000.01"} {
		f.exec(`UPDATE settings SET value=$1 WHERE key='subsite_opening_fee'`, invalid)
		api.request(owner, "GET", path, "", 409)
	}
	f.exec(`DELETE FROM settings WHERE key='subsite_opening_fee'`)
	api.request(owner, "GET", path, "", 409)
	var unchanged bool
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT balance=100 AND NOT EXISTS(SELECT FROM subsites WHERE owner_user_id=$1) FROM users WHERE id=$1`, f.UserID).Scan(&unchanged))
	require.True(t, unchanged)
	f.exec(`INSERT INTO settings(key,value) VALUES ('subsite_opening_fee','0')`)
	const create = `{"site_name":"Shop","expected_fee":0.00}`
	api.request(owner, "POST", mySitesPath, create, 201)
	api.request(owner, "POST", mySitesPath, create, 409)

	parallelOwner := f.newUser("parallel-quote@sites.test.invalid")
	f.exec(`UPDATE users SET balance=100 WHERE id=$1`, parallelOwner)
	sites := repository.NewSubsiteRepository(f.DB, repository.NewBillingCache(f.Redis))
	start := make(chan struct{})
	done := make(chan error, 2)
	for _, name := range []string{"Alpha", "Beta"} {
		go func() {
			<-start
			_, err := sites.Create(ctx, parallelOwner, service.SubsiteOpeningInput{SiteName: name, ExpectedFee: "0.00"})
			done <- err
		}()
	}
	close(start)
	first, second := <-done, <-done
	if first == nil {
		first, second = second, first
	}
	require.ErrorIs(t, first, service.ErrSubsiteConflict)
	require.NoError(t, second)
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT balance=100 AND (SELECT count(*) FROM subsites WHERE owner_user_id=$1)=1 FROM users WHERE id=$1`, parallelOwner).Scan(&unchanged))
	require.True(t, unchanged)
}

func TestSubsitePaidOpeningFundsAndRefund(t *testing.T) {
	ctx := t.Context()
	base := repository.NewTeamFundingHTTPFixture(t)
	clients, _ := repository.SharedConcurrencyRedisClients(t, 2)
	base.Redis = clients[0]
	f := teamHTTPFixtureFor(t, base)
	api := newCollaborationHTTP(t, f)
	require.NoError(t, api.settings.SaveCollaborationSettings(ctx, service.CollaborationSettings{SubsitesEnabled: true}))
	owner := f.token(f.UserID)
	f.exec(`UPDATE settings SET value='4.56' WHERE key='subsite_opening_fee'`)
	const apply = `{"site_name":"Shop","expected_fee":4.56,"pay_opening_fee":true}`
	quote := siteResponse[service.SubsiteOpeningConfig](t, api.request(owner, "GET", mySitesPath+"/opening-config", "", 200))
	require.Equal(t, "4.56", quote.OpeningFee)
	require.True(t, quote.PaidOpeningAvailable)
	snapshot := func(want string) {
		t.Helper()
		var balance string
		require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT balance::numeric(12,2)::text FROM users WHERE id=$1`, f.UserID).Scan(&balance))
		require.Equal(t, want, balance)
	}
	api.request(owner, "POST", mySitesPath, `{"site_name":"Shop","pay_opening_fee":true}`, 400)
	require.Contains(t, api.request(owner, "POST", mySitesPath, `{"site_name":"Shop","expected_fee":4.55,"pay_opening_fee":true}`, 409), "SITE_OPENING_FEE_CHANGED")
	f.exec(`INSERT INTO billing_balance_pending(user_id,stripe,amount_usd,event_count) VALUES($1,0,91,1)`, f.UserID)
	f.exec(`INSERT INTO personal_transfer_leases(id,user_id,funding_state,reserved_amount) VALUES('opening-bounded',$1,'bounded',5)`, f.UserID)
	require.Contains(t, api.request(owner, "POST", mySitesPath, apply, 400), "INSUFFICIENT_BALANCE")
	f.exec(`DELETE FROM personal_transfer_leases WHERE id='opening-bounded'`)
	f.exec(`INSERT INTO personal_transfer_leases(id,user_id,funding_state) VALUES('opening-review',$1,'review')`, f.UserID)
	require.Contains(t, api.request(owner, "POST", mySitesPath, apply, 503), "BILLING_SERVICE_ERROR")
	f.exec(`DELETE FROM personal_transfer_leases WHERE id='opening-review'`)
	snapshot("100.00")
	var count int
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT count(*) FROM subsites WHERE owner_user_id=$1`, f.UserID).Scan(&count))
	require.Zero(t, count)
	cache := repository.NewBillingCache(clients[1])
	require.NoError(t, cache.SetUserBalance(ctx, f.UserID, 100))
	f.exec(`ALTER TABLE subsites ADD CONSTRAINT reject_charge_fixture CHECK (opening_fee_status<>'charged')`)
	api.request(owner, "POST", mySitesPath, apply, 503)
	snapshot("100.00")
	balance, err := cache.GetUserBalance(ctx, f.UserID)
	require.NoError(t, err)
	require.Equal(t, 100.0, balance)
	f.exec(`ALTER TABLE subsites DROP CONSTRAINT reject_charge_fixture`)
	permit, err := cache.StartBalanceRefill(ctx, f.UserID)
	require.NoError(t, err)
	require.NotEmpty(t, permit)
	// Outlast the suite timeout so expiration cannot mask a missed revocation.
	permitKey := fmt.Sprintf("billing:balance-refill:%d", f.UserID)
	extended, err := clients[1].PExpire(ctx, permitKey, time.Hour).Result()
	require.NoError(t, err)
	require.True(t, extended)
	storedPermit, err := clients[1].Get(ctx, permitKey).Result()
	require.NoError(t, err)
	require.Equal(t, permit, storedPermit)
	site := siteResponse[service.Subsite](t, api.request(owner, "POST", mySitesPath, apply, 201))
	_, err = clients[1].Get(ctx, permitKey).Result()
	require.ErrorIs(t, err, redis.Nil, "a successful charge must revoke the still-live refill permit")
	require.Equal(t, "pending", site.Status)
	require.Equal(t, f.UserID, site.OwnerUserID)
	_, err = cache.GetUserBalance(ctx, f.UserID)
	require.ErrorIs(t, err, redis.Nil)
	require.NoError(t, cache.RefillUserBalance(ctx, f.UserID, permit, 100))
	_, err = cache.GetUserBalance(ctx, f.UserID)
	require.ErrorIs(t, err, redis.Nil, "a pre-charge refill permit cannot restore the old balance")
	users := repository.NewUserRepository(f.Client, f.DB)
	node := service.NewBillingCacheService(cache, users, nil, nil, nil, nil, &config.Config{}, nil)
	t.Cleanup(node.Stop)
	balance, err = node.GetUserBalance(ctx, f.UserID)
	require.NoError(t, err)
	require.Equal(t, 95.44, balance)
	node.Stop()
	var charged bool
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT opening_fee_amount=4.56 AND opening_fee_status='charged' AND opening_fee_charged_at IS NOT NULL FROM subsites WHERE id=$1`, site.ID).Scan(&charged))
	require.True(t, charged)
	api.request(owner, "POST", mySitesPath, apply, 409)
	snapshot("95.44")
	f.exec(`UPDATE settings SET value='7.89' WHERE key='subsite_opening_fee'`)
	require.NoError(t, repository.NewSubsiteRepository(f.DB, cache).SetStatus(ctx, site.ID, "closed"))
	snapshot("100.00")
}

func TestSubsitePaidOpeningConcurrent(t *testing.T) {
	ctx := t.Context()
	f := newTeamHTTPFixture(t)
	api := newCollaborationHTTP(t, f)
	require.NoError(t, api.settings.SaveCollaborationSettings(ctx, service.CollaborationSettings{SubsitesEnabled: true}))
	f.exec(`UPDATE settings SET value='4.56' WHERE key='subsite_opening_fee'`)
	// The owner can only afford one opening. The second caller must observe
	// the existing site after the first releases the wallet lock.
	f.exec(`UPDATE users SET balance=4.56 WHERE id=$1`, f.UserID)
	sites := repository.NewSubsiteRepository(f.DB, repository.NewBillingCache(f.Redis))
	start := make(chan struct{})
	done := make(chan error, 2)
	for _, name := range []string{"Alpha", "Beta"} {
		go func() {
			<-start
			_, err := sites.Create(ctx, f.UserID, service.SubsiteOpeningInput{SiteName: name, ExpectedFee: "4.56", PayOpeningFee: true})
			done <- err
		}()
	}
	close(start)
	first, second := <-done, <-done
	if first == nil {
		first, second = second, first
	}
	require.ErrorIs(t, first, service.ErrSubsiteConflict)
	require.NoError(t, second)
	var ok bool
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT balance=0 AND
		(SELECT count(*)=1 AND sum(opening_fee_amount)=4.56 AND bool_and(opening_fee_status='charged')
		 FROM subsites WHERE owner_user_id=$1) FROM users WHERE id=$1`, f.UserID).Scan(&ok))
	require.True(t, ok)
}

func TestSubsiteOpeningFeeQuoteWaitsForPriceChange(t *testing.T) {
	ctx := t.Context()
	f := newTeamHTTPFixture(t)
	api := newCollaborationHTTP(t, f)
	require.NoError(t, api.settings.SaveCollaborationSettings(ctx, service.CollaborationSettings{SubsitesEnabled: true}))
	sites := repository.NewSubsiteRepository(f.DB, repository.NewBillingCache(f.Redis))
	quote, err := sites.OpeningConfig(ctx, f.UserID)
	require.NoError(t, err)
	require.Equal(t, "0.00", quote.OpeningFee)

	tx, err := f.DB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	var pid int
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid))
	_, err = tx.ExecContext(ctx, `UPDATE settings SET value='4.56' WHERE key='subsite_opening_fee'`)
	require.NoError(t, err)
	result := make(chan error, 1)
	go func() {
		_, err := sites.Create(ctx, f.UserID, service.SubsiteOpeningInput{SiteName: "Shop", ExpectedFee: json.Number(quote.OpeningFee)})
		result <- err
	}()
	waitForCollaborationBlocker(t, f, pid)
	require.NoError(t, tx.Commit())
	select {
	case err := <-result:
		require.ErrorIs(t, err, service.ErrSubsiteOpeningFeeChanged)
	case <-time.After(5 * time.Second):
		t.Fatal("opening request did not complete after price commit")
	}
	var unchanged bool
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT balance=100 AND NOT EXISTS(SELECT FROM subsites WHERE owner_user_id=$1) FROM users WHERE id=$1`, f.UserID).Scan(&unchanged))
	require.True(t, unchanged)
}

func TestSubsiteOpeningFeeRefund(t *testing.T) {
	ctx := t.Context()
	f := newTeamHTTPFixture(t)
	api := newCollaborationHTTP(t, f)
	admin := f.newUser("review@sites.test.invalid")
	f.exec(`UPDATE users SET role='admin' WHERE id=$1`, admin)
	_, err := api.settings.AcceptAdminCompliance(ctx, service.AdminComplianceAcceptInput{AdminUserID: admin, Language: "en", Phrase: service.AdminComplianceAckPhraseEN})
	require.NoError(t, err)
	operator := f.token(admin)
	owner := f.newUser("paid@sites.test.invalid")
	f.exec(`UPDATE users SET balance=5.44 WHERE id=$1`, owner)
	f.exec(`UPDATE settings SET value='19.99' WHERE key='subsite_opening_fee'`)
	cache := repository.NewBillingCache(f.Redis)
	require.NoError(t, cache.SetUserBalance(ctx, owner, 5.44))
	var id int64
	require.NoError(t, f.DB.QueryRowContext(ctx, `INSERT INTO subsites(owner_user_id,site_name,opening_fee_amount,opening_fee_status,opening_fee_charged_at) VALUES($1,'Shop',4.56,'charged',now()) RETURNING id`, owner).Scan(&id))
	path := fmt.Sprintf("/api/v1/admin/subsites/%d/status", id)
	const closeSite = `{"status":"closed"}`
	api.request(f.token(owner), "PUT", path, closeSite, 403)
	api.request(operator, "PUT", path, `{"status":"suspended"}`, 403)
	f.exec(`ALTER TABLE subsites ADD CONSTRAINT reject_refund_fixture CHECK (opening_fee_status<>'refunded')`)
	api.request(operator, "PUT", path, closeSite, 503)
	var ok bool
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT u.balance=5.44 AND s.status='pending' AND s.opening_fee_status='charged' AND s.opening_fee_refunded_at IS NULL FROM subsites s JOIN users u ON u.id=s.owner_user_id WHERE s.id=$1`, id).Scan(&ok))
	require.True(t, ok)
	_, err = cache.GetUserBalance(ctx, owner)
	require.NoError(t, err)
	f.exec(`ALTER TABLE subsites DROP CONSTRAINT reject_refund_fixture`)
	api.request(operator, "PUT", path, closeSite, 200)
	api.request(operator, "PUT", path, closeSite, 403)
	_, err = cache.GetUserBalance(ctx, owner)
	require.ErrorIs(t, err, redis.Nil)
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT u.balance=10 AND s.status='closed' AND s.opening_fee_status='refunded' AND s.opening_fee_refunded_at IS NOT NULL FROM subsites s JOIN users u ON u.id=s.owner_user_id WHERE s.id=$1`, id).Scan(&ok))
	require.True(t, ok)
	sites := repository.NewSubsiteRepository(f.DB, repository.NewBillingCache(f.Redis))
	for _, status := range []string{"pending", "active", "suspended"} {
		require.NoError(t, f.DB.QueryRowContext(ctx, `INSERT INTO subsites(owner_user_id,site_name,status,opening_fee_amount,opening_fee_status,opening_fee_charged_at) VALUES($1,'Shop',$2,1.23,'charged',now()) RETURNING id`, owner, status).Scan(&id))
		done := make(chan error, 2)
		for range 2 {
			go func() { done <- sites.SetStatus(ctx, id, "closed") }()
		}
		first, second := <-done, <-done
		if first != nil {
			first, second = second, first
		}
		require.NoError(t, first)
		require.ErrorIs(t, second, service.ErrSubsiteForbidden)
		require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT u.balance=11.23 AND (s.opening_fee_status='refunded')=$2 FROM subsites s JOIN users u ON u.id=s.owner_user_id WHERE s.id=$1`, id, status == "pending").Scan(&ok))
		require.True(t, ok, status)
	}
}

type pausedBalanceRead struct {
	service.UserRepository
	read   chan float64
	resume chan struct{}
}

func (r *pausedBalanceRead) GetByID(ctx context.Context, id int64) (*service.User, error) {
	user, err := r.UserRepository.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	r.read <- user.Balance
	select {
	case <-r.resume:
		return user, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestSubsiteOpeningFeeRefundRejectsStaleBalanceRefill(t *testing.T) {
	ctx := t.Context()
	base := repository.NewTeamFundingHTTPFixture(t)
	clients, _ := repository.SharedConcurrencyRedisClients(t, 2)
	base.Redis = clients[0]
	f := teamHTTPFixtureFor(t, base)
	api := newCollaborationHTTP(t, f)
	admin := f.newUser("refund-balance-admin@sites.test.invalid")
	f.exec(`UPDATE users SET role='admin' WHERE id=$1`, admin)
	_, err := api.settings.AcceptAdminCompliance(ctx, service.AdminComplianceAcceptInput{AdminUserID: admin, Language: "en", Phrase: service.AdminComplianceAckPhraseEN})
	require.NoError(t, err)
	operator := f.token(admin)
	owner := f.newUser("refund-balance-owner@sites.test.invalid")
	f.exec(`UPDATE users SET balance=5.44 WHERE id=$1`, owner)
	var id int64
	require.NoError(t, f.DB.QueryRowContext(ctx, `INSERT INTO subsites(owner_user_id,site_name,opening_fee_amount,opening_fee_status,opening_fee_charged_at) VALUES($1,'Shop',4.56,'charged',now()) RETURNING id`, owner).Scan(&id))

	users := repository.NewUserRepository(f.Client, f.DB)
	paused := &pausedBalanceRead{UserRepository: users, read: make(chan float64, 1), resume: make(chan struct{})}
	cache := repository.NewBillingCache(clients[1])
	nodeA := service.NewBillingCacheService(cache, paused, nil, nil, nil, nil, &config.Config{}, nil)
	t.Cleanup(nodeA.Stop)
	resume := sync.OnceFunc(func() { close(paused.resume) })
	defer resume()
	done := make(chan error, 1)
	go func() {
		_, err := nodeA.GetUserBalance(ctx, owner)
		done <- err
	}()
	select {
	case balance := <-paused.read:
		require.Equal(t, 5.44, balance)
	case <-time.After(5 * time.Second):
		t.Fatal("gateway did not read pre-refund balance")
	}
	api.request(operator, "PUT", fmt.Sprintf("/api/v1/admin/subsites/%d/status", id), `{"status":"closed"}`, 200)
	resume()
	require.NoError(t, <-done)
	nodeA.Stop() // drain the write queue; the old refill must already have been rejected
	_, err = cache.GetUserBalance(ctx, owner)
	require.ErrorIs(t, err, redis.Nil, "a read from before the refund must not repopulate the balance cache")

	nodeB := service.NewBillingCacheService(repository.NewBillingCache(f.Redis), users, nil, nil, nil, nil, &config.Config{}, nil)
	t.Cleanup(nodeB.Stop)
	balance, err := nodeB.GetUserBalance(ctx, owner)
	require.NoError(t, err)
	require.Equal(t, 10.0, balance)
	nodeB.Stop()
	balance, err = cache.GetUserBalance(ctx, owner)
	require.NoError(t, err)
	require.Equal(t, 10.0, balance)
}

func TestSubsiteOpeningFeeOwnerDeletionHTTP(t *testing.T) {
	ctx := t.Context()
	f := newTeamHTTPFixture(t)
	api := newCollaborationHTTP(t, f)
	operator := f.newUser("refund-admin@sites.test.invalid")
	f.exec(`UPDATE users SET role='admin' WHERE id=$1`, operator)
	_, err := api.settings.AcceptAdminCompliance(ctx, service.AdminComplianceAcceptInput{AdminUserID: operator, Language: "en", Phrase: service.AdminComplianceAckPhraseEN})
	require.NoError(t, err)
	actor := f.token(operator)
	const email = "refund-owner@sites.test.invalid"
	owner := f.newUser(email)
	f.exec(`INSERT INTO api_keys(key,user_id,name) VALUES ('fixture-paid-owner',$1,'owner')`, owner)
	f.exec(`UPDATE users SET balance=2 WHERE id=$1`, owner)
	var site int64
	require.NoError(t, f.DB.QueryRowContext(ctx, `INSERT INTO subsites(owner_user_id,site_name,opening_fee_status,opening_fee_amount,opening_fee_charged_at) VALUES ($1,'Paid','charged',4.56,now()) RETURNING id`, owner).Scan(&site))
	userPath := fmt.Sprintf("/api/v1/admin/users/%d", owner)
	sitePath := fmt.Sprintf("/api/v1/admin/subsites/%d/status", site)
	const closeSite = `{"status":"closed"}`
	assertUser := func(balance string, active bool) {
		t.Helper()
		var gotBalance string
		var userActive, keyActive bool
		require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT u.balance::text,u.deleted_at IS NULL,k.deleted_at IS NULL
			FROM users u JOIN api_keys k ON k.user_id=u.id WHERE u.id=$1`, owner).Scan(&gotBalance, &userActive, &keyActive))
		require.Equal(t, balance, strings.TrimRight(strings.TrimRight(gotBalance, "0"), "."))
		require.Equal(t, active, userActive)
		require.Equal(t, active, keyActive)
	}
	assertSite := func(status, feeStatus string, refunded bool) {
		t.Helper()
		var gotStatus, gotFeeStatus string
		var refundedAt sql.NullTime
		require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT status,opening_fee_status,opening_fee_refunded_at FROM subsites WHERE id=$1`, site).Scan(&gotStatus, &gotFeeStatus, &refundedAt))
		require.Equal(t, status, gotStatus)
		require.Equal(t, feeStatus, gotFeeStatus)
		require.Equal(t, refunded, refundedAt.Valid)
	}

	require.Contains(t, api.request(actor, "DELETE", userPath, "", 409), `"reason":"USER_PENDING_SITE_OPENING_FEE"`)
	assertUser("2", true)
	assertSite("pending", "charged", false)
	f.exec(`UPDATE subsites SET opening_fee_charged_at=NULL WHERE id=$1`, site)
	require.Contains(t, api.request(actor, "DELETE", userPath, "", 409), `"reason":"USER_PENDING_SITE_OPENING_FEE"`)
	require.Contains(t, api.request(actor, "PUT", sitePath, closeSite, 409), `"reason":"SITE_OPENING_FEE_SNAPSHOT_INVALID"`)
	assertUser("2", true)
	assertSite("pending", "charged", false)
	f.exec(`UPDATE subsites SET opening_fee_charged_at=now() WHERE id=$1`, site)

	// An older release could soft-delete the original wallet before review.
	f.exec(`UPDATE users SET deleted_at=now() WHERE id=$1`, owner)
	replacement := f.newUser(email)
	require.Contains(t, api.request(actor, "PUT", sitePath, closeSite, 409), `"reason":"SITE_OPENING_FEE_WALLET_UNAVAILABLE"`)
	var untouched bool
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT balance=0 FROM users WHERE id=$1`, replacement).Scan(&untouched))
	require.True(t, untouched)
	assertSite("pending", "charged", false)
	f.exec(`UPDATE users SET deleted_at=now() WHERE id=$1`, replacement)
	f.exec(`UPDATE users SET deleted_at=NULL WHERE id=$1`, owner)
	assertUser("2", true)

	api.request(actor, "PUT", sitePath, closeSite, 200)
	api.request(actor, "PUT", sitePath, closeSite, 403)
	assertUser("6.56", true)
	assertSite("closed", "refunded", true)

	// A failure after the user update must still roll back both records.
	f.exec(`ALTER TABLE api_keys ADD CONSTRAINT keep_owner_key_fixture CHECK (user_id<>` + fmt.Sprint(owner) + ` OR deleted_at IS NULL)`)
	api.request(actor, "DELETE", userPath, "", 500)
	assertUser("6.56", true)
	f.exec(`ALTER TABLE api_keys DROP CONSTRAINT keep_owner_key_fixture`)
	api.request(actor, "DELETE", userPath, "", 200)
	assertUser("6.56", false)
	assertSite("closed", "refunded", true)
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

func TestMySiteInitialCustomDomain(t *testing.T) {
	ctx := t.Context()
	f := newTeamHTTPFixture(t)
	txt := make(chan string, 1)
	api := collaborationWithDNS(t, f, func(ctx context.Context, name string) ([]string, error) {
		if name != "_sub2api-verification.shop.example.org." {
			return nil, fmt.Errorf("unexpected TXT name: %s", name)
		}
		select {
		case token := <-txt:
			return []string{token}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	require.NoError(t, api.settings.SaveCollaborationSettings(ctx, service.CollaborationSettings{SubsitesEnabled: true}))
	f.exec(`UPDATE settings SET value='4.56' WHERE key='subsite_opening_fee'`)
	f.exec(`UPDATE settings SET value='["Hosted.Example.org."]' WHERE key='subsite_platform_domain_suffixes'`)
	f.exec(`INSERT INTO settings(key,value) VALUES ('api_base_url','https://api.example.org:443/v1'),('frontend_url','https://www.example.org') ON CONFLICT(key) DO UPDATE SET value=excluded.value`)
	apply := func(owner, host string, status int) string {
		return api.request(owner, "POST", mySitesPath, fmt.Sprintf(`{"site_name":"Shop","expected_fee":4.56,"pay_opening_fee":true,"domain_mode":"custom","custom_domain":%q}`, host), status)
	}
	owner := f.token(f.UserID)
	for _, bad := range []string{"main.example.org", "API.EXAMPLE.ORG.", "www.example.org", "Hosted.Example.org.", "child.hosted.example.org", "nested.child.hosted.example.org"} {
		apply(owner, bad, 400)
	}
	api.request(owner, "POST", mySitesPath, `{"site_name":"Shop","expected_fee":4.56,"pay_opening_fee":true,"domain_mode":"none","custom_domain":"shop.example.org"}`, 400)
	var unchanged bool
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT balance=100 AND NOT EXISTS(SELECT FROM subsites WHERE owner_user_id=$1) FROM users WHERE id=$1`, f.UserID).Scan(&unchanged))
	require.True(t, unchanged)
	type application struct {
		service.Subsite
		InitialDomain service.SubsiteDomain `json:"initial_domain"`
	}
	first := siteResponse[application](t, apply(owner, "Shop.Example.ORG.", 201))
	require.Equal(t, "pending", first.Status)
	require.Equal(t, first.ID, first.InitialDomain.SubsiteID)
	require.Equal(t, "pending", first.InitialDomain.Status)
	require.Equal(t, "shop.example.org", first.InitialDomain.Domain)
	require.Len(t, first.InitialDomain.VerificationToken, 48)
	other := f.newUser("domain-conflict@sites.test.invalid")
	f.exec(`UPDATE users SET balance=100 WHERE id=$1`, other)
	require.Contains(t, apply(f.token(other), "shop.example.org", 409), "SITE_DOMAIN_TAKEN")
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT balance=100 AND NOT EXISTS(SELECT FROM subsites WHERE owner_user_id=$1) FROM users WHERE id=$1`, other).Scan(&unchanged))
	require.True(t, unchanged)
	root := fmt.Sprintf("%s/%d/domains", mySitesPath, first.ID)
	api.request(owner, "POST", root, `{"domain":"child.hosted.example.org"}`, 400)
	domains := func(want string) {
		raw := api.request(owner, "GET", root, "", 200)
		require.NotContains(t, raw, first.InitialDomain.VerificationToken)
		rows := siteResponse[[]service.SubsiteDomain](t, raw)
		require.Len(t, rows, 1)
		require.Equal(t, want, rows[0].Status)
	}
	domains("pending")
	sites := repository.NewSubsiteRepository(f.DB, repository.NewBillingCache(f.Redis))
	require.NoError(t, sites.SetStatus(ctx, first.ID, "active"))
	domains("pending")
	txt <- first.InitialDomain.VerificationToken
	api.request(owner, "POST", fmt.Sprintf("%s/%d/verify", root, first.InitialDomain.ID), "", 200)
	domains("active")
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT balance=95.44 FROM users WHERE id=$1`, f.UserID).Scan(&unchanged))
	require.True(t, unchanged)
}

func TestMySiteInitialPlatformDomain(t *testing.T) {
	ctx := t.Context()
	f := newTeamHTTPFixture(t)
	api := collaborationWithDNS(t, f, func(context.Context, string) ([]string, error) {
		return nil, fmt.Errorf("TXT lookup is not part of platform assignment")
	})
	settings := service.CollaborationSettings{SubsitesEnabled: true, PlatformDomainSuffixes: []string{"example.org", "hosted.example.org"}}
	require.NoError(t, api.settings.SaveCollaborationSettings(ctx, settings))
	f.exec(`UPDATE settings SET value='4.56' WHERE key='subsite_opening_fee'`)
	f.exec(`INSERT INTO settings(key,value) VALUES ('api_base_url','https://sales.hosted.example.org/v1'),('frontend_url','https://store.hosted.example.org') ON CONFLICT(key) DO UPDATE SET value=excluded.value`)
	owner := f.token(f.UserID)
	quote := func() service.SubsiteOpeningConfig {
		return siteResponse[service.SubsiteOpeningConfig](t, api.request(owner, "GET", mySitesPath+"/opening-config", "", 200))
	}
	require.Equal(t, settings.PlatformDomainSuffixes, quote().Suffixes)
	require.Equal(t, 5, quote().MinLength)
	apply := func(prefix, suffix string, want int) string {
		return api.request(owner, "POST", mySitesPath, fmt.Sprintf(`{"site_name":"Shop","expected_fee":4.56,"pay_opening_fee":true,"domain_mode":"platform","platform_prefix":%q,"platform_suffix":%q}`, prefix, suffix), want)
	}
	for _, prefix := range []string{"short-", "éclair", "a.b", "admin", "tiny"} {
		require.Contains(t, apply(prefix, "hosted.example.org", 400), "SITE_PLATFORM_PREFIX_INVALID")
	}
	for _, blocked := range []struct{ prefix, suffix string }{{"sales", "hosted.example.org"}, {"store", "hosted.example.org"}} {
		apply(blocked.prefix, blocked.suffix, 400)
	}
	settings.PlatformDomainSuffixes = []string{"hosted.example.org"}
	settings.PlatformReservedPrefixes = []string{"blocked"}
	min := 4
	settings.PlatformPrefixMinLength = &min
	require.NoError(t, api.settings.SaveCollaborationSettings(ctx, settings))
	require.Contains(t, apply("works", "example.org", 409), "SITE_PLATFORM_DOMAIN_UNAVAILABLE")
	require.Contains(t, apply("blocked", "hosted.example.org", 400), "SITE_PLATFORM_PREFIX_INVALID")
	var ok bool
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT balance=100 AND NOT EXISTS(SELECT FROM subsites WHERE owner_user_id=$1) FROM users WHERE id=$1`, f.UserID).Scan(&ok))
	require.True(t, ok)
	req, err := http.NewRequestWithContext(ctx, "POST", api.server.URL+mySitesPath, strings.NewReader(`{"site_name":"Shop","expected_fee":4.56,"pay_opening_fee":true,"domain_mode":"platform","platform_prefix":"admin","platform_suffix":"hosted.example.org"}`))
	require.NoError(t, err)
	req.Host = "admin.hosted.example.org:9443"
	req.Header.Set("Authorization", "Bearer "+owner)
	req.Header.Set("Content-Type", "application/json")
	res, err := api.server.Client().Do(req)
	require.NoError(t, err)
	_ = res.Body.Close()
	require.Equal(t, 400, res.StatusCode)
	raw := apply(" ADMIN ", "Hosted.Example.org.", 201) // A nonempty configured list replaces the defaults.
	require.NotContains(t, raw, "verification_token")
	created := siteResponse[service.SubsiteApplication](t, raw)
	require.Equal(t, "pending", created.Status)
	d := created.InitialDomain
	require.NotNil(t, d)
	require.Equal(t, "admin.hosted.example.org", d.Domain)
	require.Equal(t, created.ID, d.SubsiteID)
	require.Equal(t, "verified", d.Status)
	require.Equal(t, "platform", d.Kind)
	root := fmt.Sprintf("%s/%d/domains", mySitesPath, created.ID)
	api.request(owner, "POST", fmt.Sprintf("%s/%d/verify", root, d.ID), "", 403)
	keyRepo := repository.NewAPIKeyRepository(f.Client, f.DB)
	keys := service.NewAPIKeyService(keyRepo, repository.NewUserRepository(f.Client, f.DB), nil, nil, nil, nil, &config.Config{})
	oauth := service.NewAppOAuthService(f.DB, nil)
	member := f.newUser("platform-customer@sites.test.invalid")
	f.exec(`UPDATE users SET subsite_id=$1 WHERE id=$2`, created.ID, member)
	var memberKey int64
	require.NoError(t, f.DB.QueryRowContext(ctx, `INSERT INTO api_keys(user_id,key,name,status)
		VALUES($1,'platform-customer-fixture-key','test','active') RETURNING id`, member).Scan(&memberKey))
	memberAPIKey, err := keyRepo.GetByID(ctx, memberKey)
	require.NoError(t, err)
	mainKey, err := keyRepo.GetByID(ctx, f.KeyID)
	require.NoError(t, err)
	hostActive := func(want bool) {
		t.Helper()
		_, foreign := keys.WithGatewaySaleAuthority(ctx, mainKey, d.Domain, false)
		require.ErrorIs(t, foreign, service.ErrGatewaySaleForbidden)
		_, err := keys.WithGatewaySaleAuthority(ctx, memberAPIKey, d.Domain, false)
		siteCtx, siteErr := oauth.WithRequestSite(ctx, d.Domain)
		if !want {
			require.ErrorIs(t, err, service.ErrGatewaySaleForbidden)
			require.EqualError(t, siteErr, "app_disabled")
			return
		}
		require.NoError(t, err)
		require.NoError(t, siteErr)
		apps, err := oauth.Apps(siteCtx)
		require.NoError(t, err)
		require.Len(t, apps, 1, "the domain selects the new site's OAuth directory")
	}
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM subsite_domains
		WHERE id=$1 AND verified_at IS NOT NULL AND verification_token='')`, d.ID).Scan(&ok))
	require.True(t, ok)
	f.exec(`INSERT INTO oauth_apps(site_id,client_id,config,secret_hash) VALUES($1,'platform-fixture','{}','unused')`, created.ID)
	hostActive(false)
	sites := repository.NewSubsiteRepository(f.DB, repository.NewBillingCache(f.Redis))
	require.NoError(t, sites.SetStatus(ctx, created.ID, "active"))
	hostActive(true)
	settings.PlatformDomainSuffixes = []string{}
	require.NoError(t, api.settings.SaveCollaborationSettings(ctx, settings))
	hostActive(true)
	require.NoError(t, sites.SetStatus(ctx, created.ID, "suspended"))
	hostActive(false)
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT balance=95.44 FROM users WHERE id=$1`, f.UserID).Scan(&ok))
	require.True(t, ok)
}

func TestMySiteInitialCustomDomainConcurrent(t *testing.T) {
	testMySiteInitialDomainConcurrent(t, false)
}

func TestMySiteInitialPlatformDomainWaitsForPolicyChange(t *testing.T) {
	ctx := t.Context()
	f := newTeamHTTPFixture(t)
	api := newCollaborationHTTP(t, f)
	suffix := "hosted.example.org"
	require.NoError(t, api.settings.SaveCollaborationSettings(ctx, service.CollaborationSettings{
		SubsitesEnabled: true, PlatformDomainSuffixes: []string{suffix},
	}))
	f.exec(`UPDATE settings SET value='4.56' WHERE key='subsite_opening_fee'`)
	sites := repository.NewSubsiteRepository(f.DB, repository.NewBillingCache(f.Redis))
	quote, err := sites.OpeningConfig(ctx, f.UserID)
	require.NoError(t, err)
	require.Equal(t, []string{suffix}, quote.Suffixes)

	tx, err := f.DB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	// Hold the suffix row separately so the application can get past the
	// switch and wallet locks before it has to wait for the policy change.
	var pid int
	require.NoError(t, tx.QueryRowContext(ctx, `UPDATE settings SET value='[]'
		WHERE key='subsite_platform_domain_suffixes' RETURNING pg_backend_pid()`).Scan(&pid))
	result := make(chan error, 1)
	go func() {
		_, err := sites.Create(ctx, f.UserID, service.SubsiteOpeningInput{
			SiteName: "Shop", ExpectedFee: json.Number(quote.OpeningFee), PayOpeningFee: true,
			PlatformPrefix: "north", PlatformSuffix: suffix,
		})
		result <- err
	}()
	waitForCollaborationBlocker(t, f, pid)
	require.NoError(t, tx.Commit())
	select {
	case err := <-result:
		require.ErrorIs(t, err, service.ErrSubsitePlatformDomainUnavailable)
	case <-time.After(5 * time.Second):
		t.Fatal("opening request did not complete after platform policy commit")
	}
	var unchanged bool
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT balance=100
		AND NOT EXISTS(SELECT FROM subsites WHERE owner_user_id=$1)
		AND NOT EXISTS(SELECT FROM subsite_domains WHERE domain=$2) FROM users WHERE id=$1`, f.UserID, "north."+suffix).Scan(&unchanged))
	require.True(t, unchanged)
}

func TestMySiteInitialPlatformDomainConcurrent(t *testing.T) {
	testMySiteInitialDomainConcurrent(t, true)
}

func testMySiteInitialDomainConcurrent(t *testing.T, platform bool) {
	t.Helper()
	ctx := t.Context()
	f := newTeamHTTPFixture(t)
	api := newCollaborationHTTP(t, f)
	require.NoError(t, api.settings.SaveCollaborationSettings(ctx, service.CollaborationSettings{SubsitesEnabled: true}))
	other := f.newUser("domain-race@sites.test.invalid")
	f.exec(`UPDATE users SET balance=100 WHERE id IN ($1,$2)`, f.UserID, other)
	f.exec(`UPDATE settings SET value='4.56' WHERE key='subsite_opening_fee'`)
	const domain = "race.example.org"
	payload := `{"site_name":"Shop","expected_fee":4.56,"pay_opening_fee":true,"domain_mode":"custom","custom_domain":"` + domain + `"}`
	if platform {
		f.exec(`UPDATE settings SET value='["example.org"]' WHERE key='subsite_platform_domain_suffixes'`)
		f.exec(`INSERT INTO settings(key,value) VALUES ('subsite_platform_prefix_min_length','4')`)
		payload = `{"site_name":"Shop","expected_fee":4.56,"pay_opening_fee":true,"domain_mode":"platform","platform_prefix":"race","platform_suffix":"example.org"}`
	}
	type result struct {
		owner  int64
		status int
		body   string
		err    error
	}
	start, done := make(chan struct{}), make(chan result, 2)
	for _, owner := range []int64{f.UserID, other} {
		req, err := http.NewRequestWithContext(ctx, "POST", api.server.URL+mySitesPath, strings.NewReader(payload))
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+f.token(owner))
		req.Header.Set("Content-Type", "application/json")
		go func() {
			<-start
			res, err := api.server.Client().Do(req)
			if err != nil {
				done <- result{owner: owner, err: err}
				return
			}
			defer func() { _ = res.Body.Close() }()
			data, err := io.ReadAll(res.Body)
			done <- result{owner: owner, status: res.StatusCode, body: string(data), err: err}
		}()
	}
	close(start)
	winner, loser := <-done, <-done
	require.NoError(t, winner.err)
	require.NoError(t, loser.err)
	if winner.status != http.StatusCreated {
		winner, loser = loser, winner
	}
	require.Equal(t, http.StatusCreated, winner.status, winner.body)
	require.Equal(t, http.StatusConflict, loser.status, loser.body)
	require.Contains(t, loser.body, "SITE_DOMAIN_TAKEN")
	site := siteResponse[service.SubsiteApplication](t, winner.body)
	require.Equal(t, winner.owner, site.OwnerUserID)
	require.NotNil(t, site.InitialDomain)
	require.Equal(t, domain, site.InitialDomain.Domain)
	status := "pending"
	if platform {
		status = "verified"
		require.Empty(t, site.InitialDomain.VerificationToken)
		require.Equal(t, "platform", site.InitialDomain.Kind)
	} else {
		require.Len(t, site.InitialDomain.VerificationToken, 48)
		require.NotContains(t, loser.body, site.InitialDomain.VerificationToken)
	}
	require.NotContains(t, loser.body, "initial_domain")
	var winnerCharged, loserUnchanged, oneDomain bool
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT balance=95.44 FROM users WHERE id=$1`, winner.owner).Scan(&winnerCharged))
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT balance=100 AND NOT EXISTS(SELECT FROM subsites WHERE owner_user_id=$1) FROM users WHERE id=$1`, loser.owner).Scan(&loserUnchanged))
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT count(*)=1 AND bool_and(subsite_id=$2 AND status=$3) FROM subsite_domains WHERE domain=$1`, domain, site.ID, status).Scan(&oneDomain))
	require.True(t, winnerCharged && loserUnchanged && oneDomain)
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
	sites := repository.NewSubsiteRepository(f.DB, repository.NewBillingCache(f.Redis))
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
	sites := repository.NewSubsiteRepository(f.DB, repository.NewBillingCache(f.Redis))
	old, err := sites.Create(ctx, owner, service.SubsiteOpeningInput{SiteName: "Archive"})
	require.NoError(t, err)
	require.NoError(t, sites.SetStatus(ctx, old.ID, "closed"))
	site, err := sites.Create(ctx, owner, service.SubsiteOpeningInput{SiteName: "Shop"})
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
	sites := repository.NewSubsiteRepository(f.DB, repository.NewBillingCache(f.Redis))
	owner := f.UserID
	f.exec(`INSERT INTO settings(key,value) VALUES('subsites_enabled','true') ON CONFLICT(key) DO UPDATE SET value='true'`)
	site, err := sites.Create(ctx, owner, service.SubsiteOpeningInput{SiteName: "Shop"})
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
