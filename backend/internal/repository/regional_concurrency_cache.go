package repository

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/regional/control"
	"github.com/Wei-Shaw/sub2api/internal/regional/slots"
	"github.com/Wei-Shaw/sub2api/internal/regional/video"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// regionalConcurrencyCache keeps admission, FIFO, and Live ownership in SQL.
// Redis supplies auxiliary waiting statistics and idle ingress leases only.
type regionalConcurrencyCache struct {
	fundsHandler    atomic.Pointer[http.Handler]
	runtimeConfig   *RegionalConcurrencyRuntimeConfig
	runtimeFailed   atomic.Bool
	controlServer   *http.Server
	controlListener net.Listener
	broker          *control.Broker
	brokerClient    *control.Client
	videoForwarder  *video.Forwarder
	service.ConcurrencyCache
	primary            *slots.Primary
	local              *slots.Local
	subscriberAccounts map[int64]bool
	keyStats           service.APIKeyConcurrencyCache
	keyRefresh         service.APIKeySlotRefreshCache
	wsIngress          service.OpenAIWSIngressLeaseCache
}

func NewRegionalConcurrencyCache(base service.ConcurrencyCache, p *slots.Primary, l *slots.Local) (service.ConcurrencyCache, error) {
	if base == nil || (p == nil) == (l == nil) || (p != nil && (p.DB == nil || p.Limit == nil)) || (l != nil && (l.DB == nil || l.Region == "")) {
		return nil, errors.New("regional concurrency requires one local/primary authority and local auxiliary cache")
	}
	c := &regionalConcurrencyCache{ConcurrencyCache: base, primary: p, local: l}
	c.keyStats, _ = base.(service.APIKeyConcurrencyCache)
	c.keyRefresh, _ = base.(service.APIKeySlotRefreshCache)
	c.wsIngress, _ = base.(service.OpenAIWSIngressLeaseCache)
	return c, nil
}
func (c *regionalConcurrencyCache) acquire(ctx context.Context, kind string, id int64, request string, ceiling int) (bool, error) {
	if c.runtimeFailed.Load() {
		return false, errors.New("regional runtime unavailable")
	}
	r := slots.Resource{Kind: kind, ID: id}
	if c.primary != nil {
		return c.primary.Acquire(ctx, r, request, ceiling)
	}
	return c.local.AcquireResource(ctx, r, request, ceiling)
}
func (c *regionalConcurrencyCache) release(ctx context.Context, kind string, id int64, request string) error {
	r := slots.Resource{Kind: kind, ID: id}
	if c.primary != nil {
		return c.primary.Release(ctx, r, request)
	}
	return c.local.ReleaseResource(ctx, r, request)
}
func (c *regionalConcurrencyCache) count(ctx context.Context, kind string, id int64) (int, error) {
	r := slots.Resource{Kind: kind, ID: id}
	if c.primary != nil {
		return c.primary.Count(ctx, r)
	}
	return c.local.Count(ctx, r)
}

// A stale snapshot cannot turn a finite target into a grant-free account.
// Only the signed scheduler can positively authorize a subscriber request.
func (c *regionalConcurrencyCache) subscriberAllowsUnlimited(id int64) bool {
	return (c.subscriberAccounts == nil || c.subscriberAccounts[id]) && c.local.Targets[slots.Resource{Kind: "account", ID: id}] == 0
}

func (c *regionalConcurrencyCache) accountRequestOwner() (epoch, instance string) {
	if c.runtimeConfig == nil {
		return "", ""
	}
	return c.runtimeConfig.Epoch, c.runtimeConfig.Instance
}

// TrackAccountRequest records drain ownership, not a generation seat.
func (c *regionalConcurrencyCache) TrackAccountRequest(ctx context.Context, id int64, request string, finite bool, checkLocal func() (bool, error)) (bool, error) {
	auxiliary := strings.HasPrefix(request, service.AuxiliaryAccountRequestPrefix)
	if request == "" || len(request) > 128 || request == service.AuxiliaryAccountRequestPrefix || (finite && !auxiliary) {
		return false, errors.New("invalid account request identity")
	}
	if c.runtimeFailed.Load() {
		return false, errors.New("regional runtime unavailable")
	}
	tx, err := c.database().BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	if err = slots.LockAccountCapacity(ctx, tx, id); err != nil {
		return false, err
	}
	if c.primary != nil {
		limit, err := independentAccountLimit(ctx, tx, id)
		if errors.Is(err, errRegionalPoolBinding) || errors.Is(err, errRegionalAccountPaused) || errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil || (limit > 0) != finite {
			return false, err
		}
	} else {
		if checkLocal == nil || (auxiliary && !c.subscriberAccounts[id]) || (!finite && !c.subscriberAllowsUnlimited(id)) {
			return false, nil
		}
		draining, err := slots.AccountPoolDraining(ctx, tx, id, 0)
		if err != nil || draining {
			return false, err
		}
	}
	// Ordinary IDs can be handed to Live, cancelled early, or retried as
	// finite. Auxiliary IDs are private to one synchronous call; only their
	// active row is needed, not a permanent retirement record on every count.
	if !auxiliary {
		claimed, err := c.retireOrdinaryTx(ctx, tx, id, request)
		if err != nil || !claimed {
			return false, err
		}
	}
	epoch, instance := c.accountRequestOwner()
	active, err := tx.ExecContext(ctx, `INSERT INTO regional_unlimited_account_requests
 (account_id,region_id,request_id,epoch,instance_id) VALUES($1,$2,$3,$4,$5) ON CONFLICT DO NOTHING`, id, c.region(), request, epoch, instance)
	if err != nil {
		return false, err
	}
	if n, err := active.RowsAffected(); err != nil || n != 1 {
		return false, err
	}
	// The write and grant lock may wait. Recheck the signed scheduler after
	// both, then validate the admission window on the database clock.
	if c.local != nil {
		var grant slots.Grant
		if finite {
			grant, err = c.local.LockAccountGrantTx(ctx, tx, id)
			if errors.Is(err, slots.ErrUnavailable) {
				return false, nil
			}
			if err != nil {
				return false, err
			}
		}
		if allowed, err := checkLocal(); err != nil || !allowed {
			return false, err
		}
		if finite {
			var now time.Time
			if err := tx.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil || !grant.ValidAt(now) {
				return false, err
			}
		}
	}
	if c.runtimeFailed.Load() {
		return false, errors.New("regional runtime unavailable")
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func (c *regionalConcurrencyCache) retireOrdinaryTx(ctx context.Context, tx *sql.Tx, id int64, request string) (bool, error) {
	var claim sql.Result
	var err error
	if c.primary != nil {
		claim, err = tx.ExecContext(ctx, `INSERT INTO regional_primary_slots(kind,resource_id,request_id,released)
 VALUES('account',$1,$2,true) ON CONFLICT DO NOTHING`, id, request)
	} else {
		claim, err = tx.ExecContext(ctx, `INSERT INTO regional_slot_cancellations(region_id,kind,resource_id,request_id)
 SELECT $1,'account',$2,$3::varchar WHERE NOT EXISTS (SELECT FROM regional_local_slots
 WHERE kind='account' AND resource_id=$2 AND request_id=$3) ON CONFLICT DO NOTHING`, c.region(), id, request)
	}
	if err != nil {
		return false, err
	}
	n, err := claim.RowsAffected()
	return n == 1, err
}

// The account budget is locked by ordinary release or lockLive. A missing
// owner is an idempotent release, but never a valid source for a new handoff.
func (c *regionalConcurrencyCache) takeAccountRequestTx(ctx context.Context, tx *sql.Tx, id int64, request string) (bool, error) {
	epoch, instance := c.accountRequestOwner()
	res, err := tx.ExecContext(ctx, `DELETE FROM regional_unlimited_account_requests
 WHERE account_id=$1 AND region_id=$2 AND request_id=$3 AND epoch=$4 AND instance_id=$5`, id, c.region(), request, epoch, instance)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (c *regionalConcurrencyCache) AcquireAccountSlot(ctx context.Context, id int64, maxConcurrency int, request string) (bool, error) {
	if strings.HasPrefix(request, service.AuxiliaryAccountRequestPrefix) {
		return false, errors.New("auxiliary request cannot own an account seat")
	}
	ok, err := c.acquire(ctx, "account", id, request, maxConcurrency)
	if errors.Is(err, errRegionalPoolBinding) || errors.Is(err, errRegionalAccountPaused) {
		return false, nil
	}
	return ok, err
}

// Keep the same transactional ownership fence as Live abort, including the
// cancellation record that prevents a late ordinary acquisition.
func (c *regionalConcurrencyCache) ReleaseAccountSlot(ctx context.Context, id int64, request string) error {
	tx, err := c.database().BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if strings.HasPrefix(request, service.AuxiliaryAccountRequestPrefix) {
		err = slots.LockAccountCapacity(ctx, tx, id)
	} else {
		err = c.releaseTx(ctx, tx, slots.Resource{Kind: "account", ID: id}, request)
	}
	if err != nil {
		return err
	}
	if _, err := c.takeAccountRequestTx(ctx, tx, id, request); err != nil {
		return err
	}
	return tx.Commit()
}

func (c *regionalConcurrencyCache) AcquireUserSlot(ctx context.Context, id int64, _ int, request string) (bool, error) {
	return c.acquire(ctx, "user", id, request, 0)
}
func (c *regionalConcurrencyCache) ReleaseUserSlot(ctx context.Context, id int64, request string) error {
	return c.release(ctx, "user", id, request)
}
func (c *regionalConcurrencyCache) AcquireAPIKeySlot(ctx context.Context, id int64, _ int, request string) (bool, error) {
	return c.acquire(ctx, "api_key", id, request, 0)
}
func (c *regionalConcurrencyCache) GetAccountConcurrency(ctx context.Context, id int64) (int, error) {
	return c.count(ctx, "account", id)
}
func (c *regionalConcurrencyCache) GetUserConcurrency(ctx context.Context, id int64) (int, error) {
	loads, err := c.GetUsersLoadBatch(ctx, []service.UserWithConcurrency{{ID: id}})
	if err != nil {
		return 0, err
	}
	return loads[id].CurrentConcurrency, nil
}
func (c *regionalConcurrencyCache) TrackUserSlot(ctx context.Context, id int64, request string) error {
	if tracker, ok := c.ConcurrencyCache.(service.UserSlotTracker); ok {
		return tracker.TrackUserSlot(ctx, id, request)
	}
	return errors.New("user slot tracking unavailable")
}
func (c *regionalConcurrencyCache) ReleaseTrackedUserSlot(ctx context.Context, id int64, request string) error {
	if tracker, ok := c.ConcurrencyCache.(service.UserSlotTracker); ok {
		return tracker.ReleaseTrackedUserSlot(ctx, id, request)
	}
	return nil
}
func (c *regionalConcurrencyCache) GetAccountConcurrencyBatch(ctx context.Context, ids []int64) (map[int64]int, error) {
	return c.counts(ctx, "account", ids)
}

// OwnsUpstreamPoolCapacity pins settings writes to the admission database.
func (c *regionalConcurrencyCache) OwnsUpstreamPoolCapacity(db *sql.DB) bool {
	return !c.runtimeFailed.Load() && c.primary != nil && c.primary.DB == db && c.primary.AccountAdmission != nil
}

func (c *regionalConcurrencyCache) CountUpstreamPools(ctx context.Context, ids []int64) (map[int64]int, error) {
	if c.runtimeFailed.Load() || c.primary == nil {
		return nil, slots.ErrUnavailable
	}
	return c.primary.CountUpstreamPools(ctx, ids)
}
func (c *regionalConcurrencyCache) counts(ctx context.Context, kind string, ids []int64) (map[int64]int, error) {
	if c.primary != nil {
		return c.primary.CountBatch(ctx, kind, ids)
	}
	return c.local.CountBatch(ctx, kind, ids)
}
func (c *regionalConcurrencyCache) GetAPIKeyConcurrencyBatch(ctx context.Context, ids []int64) (map[int64]int, error) {
	out, err := c.counts(ctx, "api_key", ids)
	if err != nil {
		return nil, err
	}
	if c.keyStats != nil {
		stats, err := c.keyStats.GetAPIKeyConcurrencyBatch(ctx, ids)
		if err != nil {
			return nil, err
		}
		for id, n := range stats {
			out[id] += n
		}
	}
	return out, nil
}
func (c *regionalConcurrencyCache) TrackAPIKeySlot(ctx context.Context, id int64, request string) error {
	if c.keyStats == nil {
		return errors.New("regional key stats cache unavailable")
	}
	return c.keyStats.TrackAPIKeySlot(ctx, id, request)
}
func (c *regionalConcurrencyCache) ReleaseAPIKeySlot(ctx context.Context, id int64, request string) error {
	if err := c.release(ctx, "api_key", id, request); err != nil {
		return err
	}
	if c.keyStats != nil {
		return c.keyStats.ReleaseAPIKeySlot(ctx, id, request)
	}
	return nil
}
func (c *regionalConcurrencyCache) RefreshAPIKeySlot(ctx context.Context, id int64, request string) (bool, error) {
	r := slots.Resource{Kind: "api_key", ID: id}
	var held bool
	var err error
	if c.primary != nil {
		held, err = c.primary.Held(ctx, r, request)
	} else {
		held, err = c.local.Held(ctx, r, request)
	}
	if err != nil || held {
		return held, err
	}
	if c.keyRefresh != nil {
		return c.keyRefresh.RefreshAPIKeySlot(ctx, id, request)
	}
	return false, nil
}
func (c *regionalConcurrencyCache) APIKeySlotRefreshInterval() time.Duration { return 10 * time.Second }
func (c *regionalConcurrencyCache) APIKeySlotTTL() time.Duration             { return time.Minute }
func (c *regionalConcurrencyCache) AcquireOpenAIWSIngressLease(ctx context.Context, id int64, max int, lease string) (bool, error) {
	if c.wsIngress == nil {
		return false, errors.New("regional WS ingress cache unavailable")
	}
	return c.wsIngress.AcquireOpenAIWSIngressLease(ctx, id, max, lease)
}
func (c *regionalConcurrencyCache) RefreshOpenAIWSIngressLease(ctx context.Context, id int64, lease string) (bool, error) {
	if c.wsIngress == nil {
		return false, errors.New("regional WS ingress cache unavailable")
	}
	return c.wsIngress.RefreshOpenAIWSIngressLease(ctx, id, lease)
}
func (c *regionalConcurrencyCache) ReleaseOpenAIWSIngressLease(ctx context.Context, id int64, lease string) error {
	if c.wsIngress == nil {
		return errors.New("regional WS ingress cache unavailable")
	}
	return c.wsIngress.ReleaseOpenAIWSIngressLease(ctx, id, lease)
}
func (c *regionalConcurrencyCache) GetAccountsLoadBatch(ctx context.Context, accounts []service.AccountWithConcurrency) (map[int64]*service.AccountLoadInfo, error) {
	out := make(map[int64]*service.AccountLoadInfo, len(accounts))
	if len(accounts) == 0 {
		return out, nil
	}
	ids := make([]int64, len(accounts))
	for i, a := range accounts {
		ids[i] = a.ID
	}
	counts, err := c.GetAccountConcurrencyBatch(ctx, ids)
	if err != nil {
		return nil, err
	}
	var waits map[int64]int
	if reader, ok := c.ConcurrencyCache.(interface {
		accountWaitCounts(context.Context, []int64) (map[int64]int, error)
	}); ok {
		waits, err = reader.accountWaitCounts(ctx, ids)
		if err != nil {
			return nil, err
		}
	}
	for _, a := range accounts {
		n := counts[a.ID]
		waiting, ok := waits[a.ID]
		if !ok {
			waiting, err = c.GetAccountWaitingCount(ctx, a.ID)
			if err != nil {
				return nil, err
			}
		}
		rate := 0
		if a.MaxConcurrency > 0 {
			rate = (n + waiting) * 100 / a.MaxConcurrency
		}
		out[a.ID] = &service.AccountLoadInfo{AccountID: a.ID, CurrentConcurrency: n, WaitingCount: waiting, LoadRate: rate}
	}
	return out, nil
}
func (c *regionalConcurrencyCache) GetUsersLoadBatch(ctx context.Context, users []service.UserWithConcurrency) (map[int64]*service.UserLoadInfo, error) {
	if len(users) == 0 {
		return map[int64]*service.UserLoadInfo{}, nil
	}
	ids := make([]int64, len(users))
	for i, u := range users {
		ids[i] = u.ID
	}
	before, err := c.userLiveLoadSnapshot(ctx, ids)
	if err != nil {
		return nil, err
	}
	liveCounts := make(map[int64]int)
	excluded := make(map[int64][]string)
	for _, row := range before {
		if row.State == "active" {
			if !row.Fresh {
				return nil, errors.New("regional Live user statistics freshness unavailable")
			}
			liveCounts[row.UserID]++
		}
		// Closed/aborted handoffs also exclude their retired source, including
		// when Redis cleanup failed or is still queued behind the SQL commit.
		if row.Source != "" {
			excluded[row.UserID] = append(excluded[row.UserID], row.Source)
		}
	}
	var out map[int64]*service.UserLoadInfo
	if len(excluded) > 0 {
		reader, ok := c.ConcurrencyCache.(interface {
			getUsersLoadBatchExcluding(context.Context, []service.UserWithConcurrency, map[int64][]string) (map[int64]*service.UserLoadInfo, error)
		})
		if !ok {
			return nil, errors.New("regional user statistics reader unavailable")
		}
		out, err = reader.getUsersLoadBatchExcluding(ctx, users, excluded)
	} else {
		out, err = c.ConcurrencyCache.GetUsersLoadBatch(ctx, users)
	}
	if err != nil {
		return nil, err
	}
	counts, err := c.counts(ctx, "user", ids)
	if err != nil {
		return nil, err
	}
	// The Redis result is keyed by user; add SQL/Live occupancy just once,
	// using the last limit for repeated IDs, as the Redis reader does.
	for i := len(users) - 1; i >= 0; i-- {
		u := users[i]
		n, pending := counts[u.ID]
		if !pending {
			continue
		}
		delete(counts, u.ID)
		if out[u.ID] == nil {
			return nil, errors.New("regional user statistics incomplete")
		}
		n += out[u.ID].CurrentConcurrency + liveCounts[u.ID]
		out[u.ID].CurrentConcurrency = n
		if u.MaxConcurrency > 0 {
			out[u.ID].LoadRate = (n + out[u.ID].WaitingCount) * 100 / u.MaxConcurrency
		}
	}
	// Detect inserts, migration, refresh, close and abort across Redis sampling.
	// A changed/expired proof is unknown, never an authoritative zero/double count.
	after, err := c.userLiveLoadSnapshot(ctx, ids)
	if err != nil {
		return nil, err
	}
	if !slices.Equal(before, after) {
		return nil, errors.New("regional Live user statistics changed during sampling")
	}
	return out, nil
}

// Persistent ownership is never reclaimed by Redis TTL/startup cleanup.
func (c *regionalConcurrencyCache) CleanupStaleProcessSlots(context.Context, string) error {
	return nil
}
func (c *regionalConcurrencyCache) CleanupExpiredAccountSlots(context.Context, int64) error {
	return nil
}
func (c *regionalConcurrencyCache) CleanupExpiredAccountSlotKeys(context.Context) error { return nil }
