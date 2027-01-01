package slots

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/lib/pq"
)

type Local struct {
	DB     *sql.DB
	Region string
	// Populated once at runtime startup. An explicit empty assignment denies
	// all grants; standalone ledger users without a target broker leave it nil.
	Targets map[Resource]int
}

// AcceptsTarget is a veto, not proof that a grant was issued or is still live.
func (l *Local) AcceptsTarget(resource Resource, capacity int) bool {
	return capacity > 0 && (l.Targets == nil || l.Targets[resource] == capacity)
}

func localGrant(ctx context.Context, tx *sql.Tx, id, region string) (Grant, int, string, error) {
	return scanLocalGrant(tx.QueryRowContext(ctx, `SELECT grant_payload,used,state FROM regional_local_slot_grants WHERE lease_id=$1 AND region_id=$2 FOR UPDATE`, id, region))
}

func scanLocalGrant(row *sql.Row) (Grant, int, string, error) {
	var raw []byte
	var g Grant
	var used int
	var state string
	err := row.Scan(&raw, &used, &state)
	if err != nil {
		return g, 0, "", err
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		return g, 0, "", err
	}
	return g, used, state, g.Validate()
}

// LockTransferGrantTx locks the exact source, never another grant for the
// same resource. Callers already hold the resource budgets and must check
// ValidAt against the database clock after locking the last joint member.
func (l *Local) LockTransferGrantTx(ctx context.Context, tx *sql.Tx, r Resource, request string) (Grant, error) {
	g, used, state, err := scanLocalGrant(tx.QueryRowContext(ctx, `SELECT g.grant_payload,g.used,g.state
FROM regional_local_slots s JOIN regional_local_slot_grants g USING(lease_id,kind,resource_id)
WHERE g.region_id=$1 AND s.kind=$2 AND s.resource_id=$3 AND s.request_id=$4 AND NOT s.released
  AND g.grant_payload->>'lease_id'=s.lease_id FOR UPDATE OF g,s`, l.Region, r.Kind, r.ID, request))
	if err != nil {
		return Grant{}, err
	}
	if g.Region != l.Region || g.Resource != r || used < 1 {
		return Grant{}, ErrConflict
	}
	if state != "open" || !l.AcceptsTarget(g.Resource, g.Slots) {
		return Grant{}, ErrUnavailable
	}
	return g, nil
}

// Install only accepts tokens delivered by the authenticated broker. Renewal
// retains the same capacity/identity and advances revision without duplicating
// the local budget, including when a previous token is already expired.
func (l *Local) Install(ctx context.Context, g Grant) error {
	tx, err := l.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := l.InstallTx(ctx, tx, g); err != nil {
		return err
	}
	return tx.Commit()
}

// InstallTx lets the broker commit the grant and its acknowledgement together.
func (l *Local) InstallTx(ctx context.Context, tx *sql.Tx, g Grant) error {
	if err := g.Validate(); err != nil {
		return err
	}
	if g.Region != l.Region {
		return ErrConflict
	}
	if !l.AcceptsTarget(g.Resource, g.Slots) {
		return ErrUnavailable
	}
	if err := installUpstreamResource(ctx, tx, g.Resource); err != nil {
		return err
	}
	raw, err := json.Marshal(g)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO regional_local_slot_grants(lease_id,grant_payload,region_id,kind,resource_id,slots,state) VALUES($1,$2,$3,$4,$5,$6,'open') ON CONFLICT DO NOTHING`, g.LeaseID, string(raw), g.Region, g.Resource.Kind, g.Resource.ID, g.Slots); err != nil {
		return err
	}
	old, _, state, err := localGrant(ctx, tx, g.LeaseID, l.Region)
	if err != nil {
		return err
	}
	if !sameIdentity(old, g) || g.Revision < old.Revision {
		return ErrConflict
	}
	if g.Revision == old.Revision {
		if !g.ExpiresAt.Equal(old.ExpiresAt) {
			return ErrConflict
		}
		return nil
	}
	if state != "open" || !g.ExpiresAt.After(old.ExpiresAt) {
		return ErrConflict
	}
	if _, err := tx.ExecContext(ctx, `UPDATE regional_local_slot_grants SET grant_payload=$2 WHERE lease_id=$1`, g.LeaseID, string(raw)); err != nil {
		return err
	}
	return nil
}

// RecordAccountDrainTx is only for exact grants confirmed draining by the
// authority. Never install an open grant, reset usage or reopen a closed row.
func (l *Local) RecordAccountDrainTx(ctx context.Context, tx *sql.Tx, g Grant, pending bool) error {
	if g.Validate() != nil || g.Region != l.Region || g.Resource.Kind != "account" || l.Targets == nil || l.Targets[g.Resource] != 0 {
		return ErrConflict
	}
	if err := lockBudget(ctx, tx, g.Resource); err != nil {
		return err
	}
	raw, err := json.Marshal(g)
	if err != nil {
		return err
	}
	// Only a pending first issue may legitimately lack a local record.
	if pending && g.Revision == 1 {
		if _, err = tx.ExecContext(ctx, `INSERT INTO regional_local_slot_grants(lease_id, grant_payload, region_id, kind, resource_id, slots, state)
 VALUES ($1,$2,$3,'account',$4,$5,'draining') ON CONFLICT DO NOTHING`, g.LeaseID, string(raw), l.Region, g.Resource.ID, g.Slots); err != nil {
			return err
		}
	}
	old, _, _, err := localGrant(ctx, tx, g.LeaseID, l.Region)
	if err != nil {
		return err
	}
	exact := g.Revision == old.Revision && g.ExpiresAt.Equal(old.ExpiresAt)
	lostRenewal := pending && g.Revision-1 == old.Revision && g.ExpiresAt.After(old.ExpiresAt)
	if !sameIdentity(old, g) || (!exact && !lostRenewal) {
		return ErrConflict
	}
	var id string
	return tx.QueryRowContext(ctx, `UPDATE regional_local_slot_grants SET grant_payload=$2,
 state=CASE WHEN state='closed' THEN state ELSE 'draining' END
 WHERE lease_id=$1 AND region_id=$3 AND kind='account' AND resource_id=$4 AND slots=$5 RETURNING lease_id`,
		g.LeaseID, string(raw), l.Region, g.Resource.ID, g.Slots).Scan(&id)
}

// Read the immutable resource identity before taking the grant row lock.
func (l *Local) grantResource(ctx context.Context, tx *sql.Tx, id string) (Resource, error) {
	var r Resource
	err := tx.QueryRowContext(ctx, "SELECT kind,resource_id FROM regional_local_slot_grants WHERE lease_id=$1 AND region_id=$2", id, l.Region).Scan(&r.Kind, &r.ID)
	return r, err
}

func (l *Local) Acquire(ctx context.Context, id, request string) (bool, error) {
	tx, err := beginAdmission(ctx, l.DB)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	ok, err := l.AcquireTx(ctx, tx, id, request)
	if err != nil {
		return false, err
	}
	return ok, tx.Commit()
}
func (l *Local) AcquireTx(ctx context.Context, tx *sql.Tx, id, request string) (bool, error) {
	resource, err := l.grantResource(ctx, tx, id)
	if err != nil {
		return false, err
	}
	if err := completeUpstreamResource(ctx, tx, &resource); err != nil {
		return false, err
	}
	if err := lockBudget(ctx, tx, resource); err != nil {
		return false, err
	}
	var cancelled bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM regional_slot_cancellations WHERE region_id=$1 AND kind=$2 AND resource_id=$3 AND request_id=$4)", l.Region, resource.Kind, resource.ID, request).Scan(&cancelled); err != nil {
		return false, err
	}
	if cancelled {
		return false, nil
	}
	var prior string
	err = tx.QueryRowContext(ctx, "SELECT lease_id FROM regional_local_slots WHERE kind=$1 AND resource_id=$2 AND request_id=$3", resource.Kind, resource.ID, request).Scan(&prior)
	if err == nil && prior != id {
		return false, ErrConflict
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}

	if !validRequest(request) {
		return false, errors.New("invalid slot request id")
	}
	g, used, state, err := localGrant(ctx, tx, id, l.Region)
	if err != nil {
		return false, err
	}
	n, err := now(ctx, tx)
	if err != nil {
		return false, err
	}
	if g.LeaseID != id || g.Region != l.Region || g.Resource != resource {
		return false, ErrConflict
	}
	if state != "open" || !g.ValidAt(n) || !l.AcceptsTarget(g.Resource, g.Slots) {
		return false, ErrUnavailable
	}
	var released bool
	err = tx.QueryRowContext(ctx, `SELECT released FROM regional_local_slots WHERE lease_id=$1 AND request_id=$2`, id, request).Scan(&released)
	if err == nil {
		return !released, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if used >= g.Slots {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE regional_local_slot_grants SET used=used+1 WHERE lease_id=$1`, id); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO regional_local_slots(lease_id,request_id,kind,resource_id) VALUES($1,$2,$3,$4)`, id, request, g.Resource.Kind, g.Resource.ID); err != nil {
		return false, err
	}
	return true, nil
}
func (l *Local) Release(ctx context.Context, id, request string) error {
	tx, err := l.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := l.ReleaseTx(ctx, tx, id, request); err != nil {
		return err
	}
	return tx.Commit()
}
func (l *Local) ReleaseTx(ctx context.Context, tx *sql.Tx, id, request string) error {
	if !validRequest(request) {
		return errors.New("invalid slot request id")
	}
	resource, err := l.grantResource(ctx, tx, id)
	if err != nil {
		return err
	}
	if err := completeUpstreamResource(ctx, tx, &resource); err != nil {
		return err
	}
	if err := lockBudget(ctx, tx, resource); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO regional_slot_cancellations(region_id,kind,resource_id,request_id) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING", l.Region, resource.Kind, resource.ID, request); err != nil {
		return err
	}

	if _, _, _, err := localGrant(ctx, tx, id, l.Region); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE regional_local_slots SET released=true WHERE lease_id=$1 AND request_id=$2 AND NOT released`, id, request)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 1 {
		if _, err := tx.ExecContext(ctx, `UPDATE regional_local_slot_grants SET used=used-1 WHERE lease_id=$1`, id); err != nil {
			return err
		}
	}
	return nil
}
func (l *Local) Drain(ctx context.Context, id string) error {
	tx, err := l.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, _, state, err := localGrant(ctx, tx, id, l.Region); err != nil {
		return err
	} else if state == "closed" {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE regional_local_slot_grants SET state='draining' WHERE lease_id=$1`, id); err != nil {
		return err
	}
	return tx.Commit()
}

type DrainReceipt struct {
	LeaseID  string `json:"lease_id"`
	Region   string `json:"region_id"`
	Revision int64  `json:"revision,string"`
}

func (l *Local) Close(ctx context.Context, id string) (DrainReceipt, error) {
	tx, err := l.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return DrainReceipt{}, err
	}
	defer func() { _ = tx.Rollback() }()
	// The primary cannot see this database's handoffs. Take the same
	// budget-before-grant order as local admission, even when used is zero.
	resource, err := l.grantResource(ctx, tx, id)
	if err != nil {
		return DrainReceipt{}, err
	}
	if resource.Kind == "account" {
		if err := lockBudget(ctx, tx, resource); err != nil {
			return DrainReceipt{}, err
		}
	}
	g, used, state, err := localGrant(ctx, tx, id, l.Region)
	if err != nil {
		return DrainReceipt{}, err
	}
	if g.Region != l.Region || g.LeaseID != id || g.Resource.Kind != resource.Kind || g.Resource.ID != resource.ID {
		return DrainReceipt{}, ErrConflict
	}
	if state == "open" || used != 0 {
		return DrainReceipt{}, ErrUnavailable
	}
	if resource.Kind == "account" {
		var held bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
 SELECT 1 FROM regional_unlimited_account_requests WHERE account_id=$1 AND region_id=$2)
 OR EXISTS (SELECT 1 FROM regional_live_handoffs WHERE region_id=$2 AND `+liveAccountHeldSQL+`)`, resource.ID, l.Region).Scan(&held); err != nil {
			return DrainReceipt{}, err
		}
		if held {
			return DrainReceipt{}, ErrUnavailable
		}
	}
	// A receipt exists only after commit. Expiry, a failed check or an
	// ambiguous commit must never return a usable revision to the caller.
	if _, err := tx.ExecContext(ctx, `UPDATE regional_local_slot_grants SET state='closed' WHERE lease_id=$1`, id); err != nil {
		return DrainReceipt{}, err
	}
	if err := tx.Commit(); err != nil {
		return DrainReceipt{}, err
	}
	return DrainReceipt{LeaseID: id, Region: l.Region, Revision: g.Revision}, nil
}

// AcquireResource uses any currently held grant for the dimension. An existing
// request remains bound to its original grant; it cannot migrate to fresh
// capacity on a retry after expiry or release.
// Resource operations serialize the permanent request identity across grants.
func (l *Local) AcquireResource(ctx context.Context, r Resource, request string, ceiling int) (bool, error) {
	tx, err := beginAdmission(ctx, l.DB)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	ok, err := l.AcquireResourceTx(ctx, tx, r, request, ceiling)
	if err != nil {
		return false, err
	}
	return ok, tx.Commit()
}
func (l *Local) AcquireResourceTx(ctx context.Context, tx *sql.Tx, r Resource, request string, ceiling int) (bool, error) {
	if !validRequest(request) {
		return false, errors.New("invalid slot request id")
	}
	if err := lockBudget(ctx, tx, r); err != nil {
		return false, err
	}
	var cancelled bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM regional_slot_cancellations WHERE region_id=$1 AND kind=$2 AND resource_id=$3 AND request_id=$4)", l.Region, r.Kind, r.ID, request).Scan(&cancelled); err != nil {
		return false, err
	}
	if cancelled {
		return false, nil
	}
	var existing string
	err := tx.QueryRowContext(ctx, "SELECT s.lease_id FROM regional_local_slots s JOIN regional_local_slot_grants g ON g.lease_id=s.lease_id WHERE s.kind=$1 AND s.resource_id=$2 AND s.request_id=$3 AND g.region_id=$4", r.Kind, r.ID, request, l.Region).Scan(&existing)
	if err == nil {
		return l.AcquireTx(ctx, tx, existing, request)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	// Under the same budget lock, count all usage in this region, including
	// draining grants. Choosing a different open grant cannot bypass this cap.
	if ceiling > 0 {
		var full bool
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(used),0)>=$4 FROM regional_local_slot_grants WHERE kind=$1 AND resource_id=$2 AND region_id=$3`, r.Kind, r.ID, l.Region, ceiling).Scan(&full); err != nil {
			return false, err
		}
		if full {
			return false, nil
		}
	}
	ids, err := l.openGrantIDs(ctx, tx, r)
	if err != nil {
		return false, err
	}
	for _, id := range ids {
		ok, err := l.AcquireTx(ctx, tx, id, request)
		if err != nil {
			return false, err
		}
		if ok {
			return true, nil
		}
	}
	return false, nil
}

// Caller holds the resource budget. The candidate list is only a hint; each
// operation locks and rechecks the chosen grant before admitting the request.
func (l *Local) openGrantIDs(ctx context.Context, tx *sql.Tx, r Resource) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT lease_id,slots,COALESCE(grant_payload->'resource'->>'fingerprint','')
 FROM regional_local_slot_grants WHERE kind=$1 AND resource_id=$2 AND region_id=$3 AND state='open'
 AND (grant_payload->>'expires_at')::timestamptz>clock_timestamp() ORDER BY lease_id`, r.Kind, r.ID, l.Region)
	if err != nil {
		return nil, err
	}
	// Do not let a retired grant hide a matching one later in the list.
	var retired bool
	var ids []string
	for rows.Next() {
		var id, fp string
		var capacity int
		if err := rows.Scan(&id, &capacity, &fp); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if fp != r.Fingerprint || !l.AcceptsTarget(r, capacity) {
			retired = true
			continue
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return nil, err
	}
	if retired && len(ids) == 0 {
		return nil, ErrUnavailable
	}
	return ids, nil
}

// LockAccountGrantTx proves the subscriber can use this finite account even
// when every generation seat is occupied. It does not increment used.
func (l *Local) LockAccountGrantTx(ctx context.Context, tx *sql.Tx, accountID int64) (Grant, error) {
	r := Resource{Kind: "account", ID: accountID}
	if l.Targets[r] <= 0 {
		return Grant{}, ErrUnavailable
	}
	ids, err := l.openGrantIDs(ctx, tx, r)
	if err != nil {
		return Grant{}, err
	}
	for _, id := range ids {
		g, _, state, err := localGrant(ctx, tx, id, l.Region)
		if err != nil {
			return Grant{}, err
		}
		if g.LeaseID != id || g.Region != l.Region || g.Resource != r {
			return Grant{}, ErrConflict
		}
		n, err := now(ctx, tx)
		if err != nil {
			return Grant{}, err
		}
		if state == "open" && l.AcceptsTarget(r, g.Slots) && g.ValidAt(n) {
			return g, nil
		}
	}
	return Grant{}, ErrUnavailable
}

func (l *Local) ReleaseResource(ctx context.Context, r Resource, request string) error {
	tx, err := l.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := l.ReleaseResourceTx(ctx, tx, r, request); err != nil {
		return err
	}
	return tx.Commit()
}
func (l *Local) ReleaseResourceTx(ctx context.Context, tx *sql.Tx, r Resource, request string) error {
	if !validRequest(request) {
		return errors.New("invalid slot request id")
	}
	if err := lockBudget(ctx, tx, r); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO regional_slot_cancellations(region_id,kind,resource_id,request_id) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING", l.Region, r.Kind, r.ID, request); err != nil {
		return err
	}
	var id string
	err := tx.QueryRowContext(ctx, "SELECT s.lease_id FROM regional_local_slots s JOIN regional_local_slot_grants g ON g.lease_id=s.lease_id WHERE s.kind=$1 AND s.resource_id=$2 AND s.request_id=$3 AND g.region_id=$4", r.Kind, r.ID, request, l.Region).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return l.ReleaseTx(ctx, tx, id, request)
}

// A resource without a budget or grant has no occupied seats. Query failures,
// including a partial result, must never turn into a zero on the dashboard.
func countBatch(ctx context.Context, db *sql.DB, ids []int64, query string, args ...any) (map[int64]int, error) {
	counts := make(map[int64]int, len(ids))
	if len(ids) == 0 {
		return counts, nil
	}
	rows, err := db.QueryContext(ctx, query, append([]any{pq.Array(ids)}, args...)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for _, id := range ids {
		counts[id] = 0
	}
	for rows.Next() {
		var id int64
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		counts[id] = n
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return counts, nil
}

func (l *Local) CountBatch(ctx context.Context, kind string, ids []int64) (map[int64]int, error) {
	// Draining grants retain their in-flight requests until explicitly released.
	return countBatch(ctx, l.DB, ids, `SELECT resource_id,SUM(used) FROM regional_local_slot_grants
 WHERE resource_id=ANY($1::bigint[]) AND kind=$2 AND region_id=$3 GROUP BY resource_id`, kind, l.Region)
}

func (p *Primary) CountBatch(ctx context.Context, kind string, ids []int64) (map[int64]int, error) {
	return countBatch(ctx, p.DB, ids, `SELECT resource_id,primary_used+granted FROM regional_slot_budgets
 WHERE resource_id=ANY($1::bigint[]) AND kind=$2`, kind)
}

func (l *Local) Count(ctx context.Context, r Resource) (int, error) {
	counts, err := l.CountBatch(ctx, r.Kind, []int64{r.ID})
	return counts[r.ID], err
}

func (p *Primary) Count(ctx context.Context, r Resource) (int, error) {
	counts, err := p.CountBatch(ctx, r.Kind, []int64{r.ID})
	return counts[r.ID], err
}

// Held verifies an existing ownership record without creating or moving it.
// Expired/draining grants retain admitted request slots until explicit release.
func (l *Local) Held(ctx context.Context, r Resource, request string) (bool, error) {
	var held bool
	err := l.DB.QueryRowContext(ctx, `SELECT NOT s.released FROM regional_local_slots s JOIN regional_local_slot_grants g ON g.lease_id=s.lease_id WHERE s.kind=$1 AND s.resource_id=$2 AND s.request_id=$3 AND g.region_id=$4`, r.Kind, r.ID, request, l.Region).Scan(&held)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return held, err
}
func (p *Primary) Held(ctx context.Context, r Resource, request string) (bool, error) {
	var held bool
	err := p.DB.QueryRowContext(ctx, `SELECT NOT released FROM regional_primary_slots WHERE kind=$1 AND resource_id=$2 AND request_id=$3`, r.Kind, r.ID, request).Scan(&held)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return held, err
}
