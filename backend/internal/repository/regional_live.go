package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/regional/slots"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

type regionalLiveMember struct {
	Resource slots.Resource
	Source   string
	Limited  bool
}

func liveMembers(r service.LiveLeaseTransferRequest) []regionalLiveMember {
	return []regionalLiveMember{{slots.Resource{Kind: "account", ID: r.AccountID}, r.AccountRequestID, r.AccountMax > 0}, {slots.Resource{Kind: "api_key", ID: r.APIKeyID}, r.KeyRequestID, r.APIKeyMax > 0}, {slots.Resource{Kind: "user", ID: r.UserID}, r.UserRequestID, r.UserMax > 0}}
}

// An account-only release leaves the joint Key/user lease active. Keep the
// last identity for final cleanup, but never acknowledge the old account again.
// Legacy handoffs have no marker and still own their account until drained.
const readRegionalLive = `SELECT identity, CASE WHEN state='active' AND identity->'_account_released'='true'::jsonb
 THEN 'detached' ELSE state END FROM regional_live_handoffs WHERE region_id=$1 AND lease_id=$2`

// All multi-resource mutations lock the handoff first, then sorted budgets.
func (c *regionalConcurrencyCache) lockLive(ctx context.Context, tx *sql.Tx, r service.LiveLeaseTransferRequest, create bool) (service.LiveLeaseTransferRequest, string, error) {
	var old service.LiveLeaseTransferRequest
	if strings.HasPrefix(r.AccountRequestID, service.AuxiliaryAccountRequestPrefix) {
		return old, "", service.ErrLiveLeaseSourceLost
	}
	if r.LeaseID == "" || len(r.LeaseID) > 120 || r.AccountID <= 0 || r.UserID <= 0 || r.APIKeyID <= 0 || r.AccountMax < 0 || r.UserMax < 0 || r.APIKeyMax < 0 {
		return old, "", errors.New("invalid regional Live identity")
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return old, "", err
	}
	// A transaction-scoped lock fences an abort that arrives before insertion.
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", "regional-live:"+c.region()+":"+r.LeaseID); err != nil {
		return old, "", err
	}
	var state string
	var data []byte
	err = tx.QueryRowContext(ctx, readRegionalLive+" FOR UPDATE", c.region(), r.LeaseID).Scan(&data, &state)
	if create && errors.Is(err, sql.ErrNoRows) {
		_, err = tx.ExecContext(ctx, `INSERT INTO regional_live_handoffs(region_id,lease_id,identity,state)
VALUES($1,$2,$3::jsonb || jsonb_build_object('_user_stats_expires_at',extract(epoch FROM clock_timestamp())+$4),'active')`, c.region(), r.LeaseID, string(raw), liveLeaseTTLSeconds)
		old = r
		state = "new"
	} else if err == nil {
		err = json.Unmarshal(data, &old)
	}
	if err != nil {
		return old, "", err
	}
	members := append(liveMembers(r), liveMembers(old)...)
	if r.ReplacedAccountID > 0 {
		members = append(members, regionalLiveMember{Resource: slots.Resource{Kind: "account", ID: r.ReplacedAccountID}})
	}
	sort.Slice(members, func(i, j int) bool {
		a, b := members[i].Resource, members[j].Resource
		if a.Kind == b.Kind {
			return a.ID < b.ID
		}
		return a.Kind < b.Kind
	})
	var previous slots.Resource
	for _, m := range members {
		if m.Resource == previous {
			continue
		}
		previous = m.Resource
		if _, err = tx.ExecContext(ctx, "INSERT INTO regional_slot_budgets(kind,resource_id) VALUES($1,$2) ON CONFLICT DO NOTHING", m.Resource.Kind, m.Resource.ID); err != nil {
			return old, "", err
		}
		var id int64
		if err = tx.QueryRowContext(ctx, "SELECT resource_id FROM regional_slot_budgets WHERE kind=$1 AND resource_id=$2 FOR UPDATE", m.Resource.Kind, m.Resource.ID).Scan(&id); err != nil {
			return old, "", err
		}
	}
	return old, state, nil
}
func (c *regionalConcurrencyCache) moveLiveMember(ctx context.Context, tx *sql.Tx, m regionalLiveMember, destination string) error {
	if !m.Limited && m.Resource.Kind != "account" {
		return nil
	}
	if m.Source == "" {
		return service.ErrLiveLeaseSourceLost
	}
	if !m.Limited {
		held, err := c.takeAccountRequestTx(ctx, tx, m.Resource.ID, m.Source)
		if err != nil {
			return err
		}
		if !held {
			return service.ErrLiveLeaseSourceLost
		}
		return nil
	}
	var result sql.Result
	var err error
	if c.primary != nil {
		result, err = tx.ExecContext(ctx, "UPDATE regional_primary_slots SET request_id=$4 WHERE kind=$1 AND resource_id=$2 AND request_id=$3 AND NOT released AND upstream_pool_id IS NULL", m.Resource.Kind, m.Resource.ID, m.Source, destination)
	} else {
		result, err = tx.ExecContext(ctx, "UPDATE regional_local_slots s SET request_id=$4 FROM regional_local_slot_grants g WHERE s.lease_id=g.lease_id AND g.region_id=$5 AND s.kind=$1 AND s.resource_id=$2 AND s.request_id=$3 AND NOT s.released", m.Resource.Kind, m.Resource.ID, m.Source, destination, c.region())
	}
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return service.ErrLiveLeaseSourceLost
	}
	// Source remains permanently retired; late ordinary releases cannot touch Live.
	if c.primary != nil {
		_, err = tx.ExecContext(ctx, "INSERT INTO regional_primary_slots(kind,resource_id,request_id,released) VALUES($1,$2,$3,true)", m.Resource.Kind, m.Resource.ID, m.Source)
	} else {
		_, err = tx.ExecContext(ctx, "INSERT INTO regional_slot_cancellations(region_id,kind,resource_id,request_id) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING", c.region(), m.Resource.Kind, m.Resource.ID, m.Source)
	}
	return err
}
func (c *regionalConcurrencyCache) AcquireLiveLeaseTransferring(ctx context.Context, r service.LiveLeaseTransferRequest, beforeMove func()) (bool, error) {
	return c.transferLive(ctx, r, false, beforeMove)
}
func (c *regionalConcurrencyCache) MigrateLiveLeaseAccount(ctx context.Context, r service.LiveLeaseTransferRequest) (bool, error) {
	return c.transferLive(ctx, r, true, nil)
}

// Use the handoff transaction after locking the budgets, never a nested
// connection. Local permission comes only from the signed snapshot.
func (c *regionalConcurrencyCache) checkLiveAccount(ctx context.Context, tx *sql.Tx, id int64, selectedMax int) error {
	if c.primary == nil {
		if selectedMax == 0 && !c.subscriberAllowsUnlimited(id) {
			return service.ErrLiveAccountIneligible
		}
		// A co-located pool reservation can veto a stale snapshot, never grant
		// eligibility. Separate databases still require fleet-wide draining.
		draining, err := slots.AccountPoolDraining(ctx, tx, id, 0)
		if err != nil {
			return err
		}
		if draining {
			return service.ErrLiveAccountIneligible
		}
		return service.RecheckLiveTransferAccount(ctx, id, selectedMax, c.subscriberAccounts != nil)
	}
	var currentMax int
	var err error
	if c.primary.AccountAdmission != nil {
		currentMax, err = independentAccountLimit(ctx, tx, id)
	} else {
		currentMax, err = c.primary.Limit(ctx, tx, slots.Resource{Kind: "account", ID: id})
	}
	if errors.Is(err, errRegionalPoolBinding) || errors.Is(err, errRegionalAccountPaused) || errors.Is(err, sql.ErrNoRows) || (err == nil && selectedMax <= 0 && currentMax > 0) {
		return service.ErrLiveAccountIneligible
	}
	return err
}

// A retry keeps the joint Key/user seats, but the new SDP attempt still
// needs a valid grant for each limited member. Existing calls can drain;
// their refresh, release and idempotent replay do not enter this path.
func (c *regionalConcurrencyCache) lockLiveGrants(ctx context.Context, tx *sql.Tx, r service.LiveLeaseTransferRequest, migrate bool) ([]slots.Grant, error) {
	if c.primary != nil {
		return nil, nil
	}
	var grants []slots.Grant
	for _, m := range liveMembers(r) {
		if !m.Limited {
			continue
		}
		source := m.Source
		if migrate && m.Resource.Kind != "account" {
			source = "live:" + r.LeaseID
		}
		g, err := c.local.LockTransferGrantTx(ctx, tx, m.Resource, source)
		if errors.Is(err, slots.ErrUnavailable) && m.Resource.Kind == "account" {
			return nil, service.ErrLiveAccountIneligible
		}
		if errors.Is(err, slots.ErrUnavailable) || errors.Is(err, sql.ErrNoRows) {
			return nil, service.ErrLiveLeaseSourceLost
		}
		if err != nil {
			return nil, err
		}
		grants = append(grants, g)
	}
	return grants, nil
}

func (c *regionalConcurrencyCache) checkLiveTransfer(ctx context.Context, tx *sql.Tx, r service.LiveLeaseTransferRequest, grants []slots.Grant) error {
	if err := c.checkLiveAccount(ctx, tx, r.AccountID, r.AccountMax); err != nil || len(grants) == 0 {
		return err
	}
	var n time.Time
	if err := tx.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&n); err != nil {
		return err
	}
	for _, g := range grants {
		if !g.ValidAt(n) {
			if g.Resource.Kind == "account" {
				return service.ErrLiveAccountIneligible
			}
			return service.ErrLiveLeaseSourceLost
		}
	}
	return nil
}

func (c *regionalConcurrencyCache) transferLive(ctx context.Context, r service.LiveLeaseTransferRequest, migrate bool, beforeMove func()) (bool, error) {
	if c.runtimeFailed.Load() {
		return false, service.ErrLiveUnavailable
	}
	tx, err := c.database().BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	old, state, err := c.lockLive(ctx, tx, r, true)
	if err != nil {
		return false, err
	}
	if state == "aborted" || state == "closed" || (state == "detached" && (!migrate || r.AccountID == old.AccountID)) {
		return false, service.ErrLiveLeaseTransferFenced
	}
	if migrate && state != "new" {
		// Existing joint dimensions are retained; the service supplies only account
		// fields on migration, never fresh user/key limits or source identities.
		r.UserMax = old.UserMax
		r.APIKeyMax = old.APIKeyMax
		r.UserRequestID = old.UserRequestID
		r.KeyRequestID = old.KeyRequestID
	}
	if state != "new" && old == r {
		return true, tx.Commit()
	}
	if migrate {
		// Account-only release does not erase the previous owner. Using zero
		// here would make different retry gaps indistinguishable.
		if state == "new" || old.UserID != r.UserID || old.APIKeyID != r.APIKeyID || r.ReplacedAccountID != old.AccountID || r.AccountID == old.AccountID {
			return false, service.ErrLiveLeaseSourceLost
		}
	} else if state != "new" || r.ReplacedAccountID != 0 {
		return false, slots.ErrConflict
	}
	if state == "detached" {
		if err := c.clearDetachedLive(ctx, tx, old); err != nil {
			return false, err
		}
	}
	grants, err := c.lockLiveGrants(ctx, tx, r, migrate)
	if err != nil {
		return false, err
	}
	if err := c.checkLiveTransfer(ctx, tx, r, grants); err != nil {
		return false, err
	}
	// Validate and move the account before pausing ordinary Key renewal.
	// A later failure rolls the source and the handoff back together.
	members := liveMembers(r)
	if err = c.moveLiveMember(ctx, tx, members[0], "live:"+r.LeaseID); err != nil {
		return false, err
	}
	if migrate {
		// Reconcile the old metered seat even after account-only release.
		// This is idempotent and locks its grant before the final recheck.
		if old.AccountMax > 0 {
			if err = c.releaseTx(ctx, tx, slots.Resource{Kind: "account", ID: old.AccountID}, "live:"+r.LeaseID); err != nil {
				return false, err
			}
		}
	} else {
		if beforeMove != nil {
			beforeMove()
		}
		for _, m := range members[1:] {
			if err = c.moveLiveMember(ctx, tx, m, "live:"+r.LeaseID); err != nil {
				return false, err
			}
		}
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return false, err
	}
	// Preserve the original statistics deadline on migration. A retry or a new
	// account must not revive expired statistics or manufacture a new proof.
	if err = checkLiveMediaWrite(tx.ExecContext(ctx, `UPDATE regional_live_handoffs SET identity=$3::jsonb ||
jsonb_build_object('_user_stats_expires_at',identity->'_user_stats_expires_at')
WHERE region_id=$1 AND lease_id=$2 AND NOT (identity ? '_media_key')`, c.region(), r.LeaseID, string(raw))); err != nil {
		return false, err
	}
	// Grant rows are locked, but expiry and signed snapshots can change
	// while joining the renewal worker or releasing the previous account.
	if c.local != nil {
		if err := c.checkLiveTransfer(ctx, tx, r, grants); err != nil {
			if beforeMove != nil && errors.Is(err, service.ErrLiveAccountIneligible) {
				// Renewal is already stopped. The caller must release this Key,
				// not retry another account with a paused reservation.
				return false, service.ErrLiveLeaseSourceLost
			}
			return false, err
		}
	}
	if c.runtimeFailed.Load() {
		return false, service.ErrLiveUnavailable
	}
	if err = tx.Commit(); err != nil {
		return false, errors.Join(service.ErrLiveLeaseTransferUncertain, err)
	}
	if r.APIKeyMax == 0 && r.KeyRequestID != "" && c.keyStats != nil {
		_ = c.keyStats.ReleaseAPIKeySlot(context.WithoutCancel(ctx), r.APIKeyID, r.KeyRequestID)
	}
	return true, nil
}
func (c *regionalConcurrencyCache) AcquireLiveLease(ctx context.Context, a int64, am int, u int64, um int, k int64, km int, id string, replacing bool) (bool, error) {
	if replacing {
		return false, service.ErrLiveLeaseSourceLost
	}
	r := service.LiveLeaseTransferRequest{AccountID: a, AccountMax: am, UserID: u, UserMax: um, APIKeyID: k, APIKeyMax: km, LeaseID: id}
	tx, err := c.database().BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	old, state, err := c.lockLive(ctx, tx, r, true)
	if err != nil {
		return false, err
	}
	if state != "new" {
		return state == "active" && old == r, tx.Commit()
	}
	if c.runtimeFailed.Load() {
		return false, service.ErrLiveUnavailable
	}
	if err := c.checkLiveAccount(ctx, tx, r.AccountID, r.AccountMax); err != nil {
		return false, err
	}
	for _, m := range liveMembers(r) {
		if m.Limited {
			ceiling := 0
			if m.Resource.Kind == "account" {
				ceiling = r.AccountMax
			}
			ok, err := c.acquireTx(ctx, tx, m.Resource, "live:"+id, ceiling)
			if err != nil {
				return false, err
			}
			if !ok {
				return false, nil
			}
		}
	}
	if c.runtimeFailed.Load() {
		return false, service.ErrLiveUnavailable
	}
	return true, tx.Commit()
}
func (c *regionalConcurrencyCache) RefreshLiveLease(ctx context.Context, a, u, k int64, id string) (bool, error) {
	var raw []byte
	var state string
	err := c.database().QueryRowContext(ctx, readRegionalLive, c.region(), id).Scan(&raw, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var r service.LiveLeaseTransferRequest
	if err = json.Unmarshal(raw, &r); err != nil {
		return false, err
	}
	held := state == "active" && r.AccountID == a && r.UserID == u && r.APIKeyID == k
	if held && r.UserMax == 0 {
		// This auxiliary proof never changes the existing SQL admission/refresh
		// outcome. Missing/expired proof stays unknown until the lease is closed.
		// State and account identity fence a refresh delayed behind close/migrate.
		_ = c.refreshUserLiveLoadProof(ctx, r)
	}
	return held, nil
}

type liveFinish uint8

const (
	liveRelease liveFinish = iota
	liveDetach
	liveAbort
	liveMediaFinish
	liveMediaReject
	liveMediaReplay
)

func (c *regionalConcurrencyCache) finishLive(ctx context.Context, r service.LiveLeaseTransferRequest, action liveFinish) error {
	abort, accountOnly := action == liveAbort, action == liveDetach || action == liveMediaReject
	tx, err := c.database().BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	replay := action == liveMediaReplay
	if replay {
		action = liveMediaFinish
		// Bound each lock wait, not normal work (such as releasing several keys).
		if _, err = tx.ExecContext(ctx, `SET LOCAL lock_timeout = '150ms'`); err != nil {
			return err
		}
	}
	old, state, err := c.lockLive(ctx, tx, r, abort)
	if err != nil {
		return err
	}
	if old.UserID != r.UserID || old.APIKeyID != r.APIKeyID {
		return slots.ErrConflict
	}
	commit := func() error {
		if err := tx.Commit(); err != nil {
			return err
		}
		// The handoff owns unlimited-user statistics too. Retire any remaining
		// ordinary source on close/abort, even if the SDP handler has not returned.
		// Auxiliary failures never change admission or a successful SQL release.
		if !accountOnly && old.UserMax == 0 && old.UserRequestID != "" {
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			_ = c.ReleaseTrackedUserSlot(cleanupCtx, old.UserID, old.UserRequestID)
		}
		return nil
	}
	// Recheck after lockLive: a migration may have won after loadLive.
	// An abort must also clean up an uncertain transfer's original owner.
	if old.AccountID != r.AccountID && !(abort && r.ReplacedAccountID == old.AccountID) {
		return slots.ErrConflict
	}
	// A delayed abort for a different source on the same account must not
	// close the current lease. An uncommitted migration still names the old
	// account in ReplacedAccountID and needs both sides cleaned up.
	if abort && old.AccountID == r.AccountID && old.AccountRequestID != r.AccountRequestID {
		return slots.ErrConflict
	}
	if action == liveMediaFinish || action == liveMediaReject {
		if state != "active" && !(state == "closed" && !accountOnly) && !(state == "detached" && replay) {
			return slots.ErrConflict
		}
		if err := c.consumeLiveReceipt(ctx, tx, r, state, accountOnly); err != nil {
			return err
		}
	}
	if state == "closed" || state == "aborted" || (accountOnly && state == "detached") {
		return commit()
	}
	if state == "detached" && !replay {
		if err := c.clearDetachedLive(ctx, tx, old); err != nil {
			return err
		}
	}
	for _, m := range liveMembers(old) {
		if (accountOnly && m.Resource.Kind != "account") || (state == "detached" && m.Resource.Kind == "account") {
			continue
		}
		if m.Limited {
			if err = c.releaseTx(ctx, tx, m.Resource, "live:"+r.LeaseID); err != nil {
				return err
			}
		}
	}
	if abort {
		if r.AccountMax == 0 && r.AccountRequestID != "" {
			if _, err := c.takeAccountRequestTx(ctx, tx, r.AccountID, r.AccountRequestID); err != nil {
				return err
			}
		}
		for _, m := range liveMembers(r) {
			if m.Limited && m.Source != "" {
				if err = c.releaseTx(ctx, tx, m.Resource, m.Source); err != nil {
					return err
				}
			}
		}
	}
	if accountOnly {
		err = checkLiveMediaWrite(tx.ExecContext(ctx, `UPDATE regional_live_handoffs SET identity=jsonb_set(identity-'_media_key','{_account_released}','true')
 WHERE region_id=$1 AND lease_id=$2 AND ($3 OR NOT (identity ? '_media_key'))`, c.region(), r.LeaseID, action == liveMediaReject))
		if err != nil {
			return err
		}
		// Also cover a process exit after single-account release but before
		// the next selection. The old owner is removed atomically on migrate.
		_, err = tx.ExecContext(ctx, `INSERT INTO regional_live_media_receipts
 (region_id,lease_id,account_id,user_id,api_key_id,confirmed,retry_at)
 VALUES($1,$2,$3,$4,$5,true,clock_timestamp()+make_interval(secs=>$6))`,
			c.region(), old.LeaseID, old.AccountID, old.UserID, old.APIKeyID, liveLeaseTTLSeconds)
	} else if action != liveMediaFinish {
		next := "closed"
		if abort {
			next = "aborted"
		}
		err = checkLiveMediaWrite(tx.ExecContext(ctx, `UPDATE regional_live_handoffs SET state=$3
 WHERE region_id=$1 AND lease_id=$2 AND NOT (identity ? '_media_key')`, c.region(), r.LeaseID, next))
	}
	if err != nil {
		return err
	}
	return commit()
}
func (c *regionalConcurrencyCache) AbortLiveLeaseTransfer(ctx context.Context, r service.LiveLeaseTransferRequest) error {
	return c.finishLive(ctx, r, liveAbort)
}
func (c *regionalConcurrencyCache) loadLive(ctx context.Context, id string) (service.LiveLeaseTransferRequest, error) {
	var r service.LiveLeaseTransferRequest
	var raw []byte
	err := c.database().QueryRowContext(ctx, "SELECT identity FROM regional_live_handoffs WHERE region_id=$1 AND lease_id=$2", c.region(), id).Scan(&raw)
	if err != nil {
		return r, err
	}
	err = json.Unmarshal(raw, &r)
	return r, err
}
func (c *regionalConcurrencyCache) ReleaseLiveLease(ctx context.Context, a, u, k int64, id string) error {
	r, err := c.loadLive(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if r.AccountID != a || r.UserID != u || r.APIKeyID != k {
		return slots.ErrConflict
	}
	return c.finishLive(ctx, r, liveRelease)
}
func (c *regionalConcurrencyCache) ReleaseLiveLeaseAccount(ctx context.Context, a int64, id string) error {
	r, err := c.loadLive(ctx, id)
	if err != nil {
		return err
	}
	if r.AccountID != a {
		return slots.ErrConflict
	}
	return c.finishLive(ctx, r, liveDetach)
}

var _ service.LiveMediaFinalizer = (*regionalConcurrencyCache)(nil)
var _ service.LiveConcurrencyCache = (*regionalConcurrencyCache)(nil)
var _ service.LiveLeaseTransferCache = (*regionalConcurrencyCache)(nil)
