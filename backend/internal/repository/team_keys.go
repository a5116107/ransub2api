package repository

import (
	"context"
	"database/sql"
	"errors"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/apikey"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// Ent can start a graph transaction for a write. The team repository already
// holds the SQL transaction and is the only owner of commit and rollback.
type teamKeyTxDriver struct{ dialect.Driver }

func (d teamKeyTxDriver) Tx(context.Context) (dialect.Tx, error) {
	return dialect.NopTx(d.Driver), nil
}

func (teamKeyTxDriver) Close() error { return nil }

// All reads and writes use the same transaction as the membership and team
// locks. The member filter is applied before a key is selected or locked.
func teamKeyAccess(ctx context.Context, tx *sql.Tx, uid, teamID int64, write bool) (*apiKeyRepository, *dbent.APIKeyQuery, error) {
	role, err := lockTeamActor(ctx, tx, uid, teamID)
	if err != nil {
		return nil, nil, err
	}
	var active, allowed bool
	err = tx.QueryRowContext(ctx, `SELECT status='active',allow_member_key_creation FROM teams WHERE id=$1`, teamID).Scan(&active, &allowed)
	if err != nil {
		return nil, nil, err
	}
	if !active {
		return nil, nil, service.ErrTeamDisabled
	}
	if write && role == "member" && !allowed {
		return nil, nil, service.ErrTeamForbidden
	}
	driver := entsql.NewDriver(dialect.Postgres, entsql.Conn{ExecQuerier: tx})
	client := dbent.NewClient(dbent.Driver(teamKeyTxDriver{Driver: driver}))
	keys := newAPIKeyRepositoryWithSQL(client, tx)
	q := keys.activeQuery().Where(apikey.TeamIDEQ(teamID))
	if role == "member" {
		q.Where(apikey.UserIDEQ(uid))
	}
	return keys, q, nil
}

func (r *teamRepository) ListTeamKeys(ctx context.Context, userID, teamID int64) ([]service.APIKey, error) {
	tx, err := r.begin(ctx, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	_, q, err := teamKeyAccess(ctx, tx, userID, teamID, false)
	if err != nil {
		return nil, err
	}
	rows, err := q.Order(dbent.Desc(apikey.FieldID)).Select(
		apikey.FieldID, apikey.FieldUserID, apikey.FieldTeamID, apikey.FieldGroupID, apikey.FieldName, apikey.FieldStatus,
		apikey.FieldCreatedAt, apikey.FieldUpdatedAt, apikey.FieldExpiresAt, apikey.FieldLastUsedAt,
		apikey.FieldIPWhitelist, apikey.FieldIPBlacklist, apikey.FieldConcurrencyLimit, apikey.FieldAllowLongContext,
		apikey.FieldQuota, apikey.FieldQuotaUsed, apikey.FieldRateLimit5h, apikey.FieldRateLimit1d, apikey.FieldRateLimit7d,
		apikey.FieldUsage5h, apikey.FieldUsage1d, apikey.FieldUsage7d, apikey.FieldWindow5hStart, apikey.FieldWindow1dStart, apikey.FieldWindow7dStart,
	).All(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]service.APIKey, 0, len(rows))
	for _, row := range rows {
		out = append(out, *apiKeyEntityToService(row))
	}
	return out, tx.Commit()
}

// Use the same sale permissions at submission, approval, and issuance.
func checkTeamKeyGroup(ctx context.Context, tx *sql.Tx, user, team, group int64) error {
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT g.id FROM groups g,users u JOIN team_members m ON m.user_id=u.id
 WHERE m.team_id=$3 AND m.deleted_at IS NULL AND m.status='active' AND u.id=$1 AND u.status='active' AND u.deleted_at IS NULL AND u.subsite_id IS NULL
 AND g.id=$2 AND g.deleted_at IS NULL AND g.status='active' AND g.subscription_type='standard'
 `+teamSaleGroupPermission+` FOR SHARE OF g`, user, group, team).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrGroupNotAllowed
	}
	return err
}

func (r *teamRepository) CreateTeamKey(ctx context.Context, actor *service.User, teamID int64, req service.CreateAPIKeyRequest) (*service.TeamKeyChange, error) {
	return r.issueTeamKey(ctx, actor, teamID, req, 0)
}

func (r *teamRepository) ClaimTeamKey(ctx context.Context, actor *service.User, teamID, request int64) (*service.TeamKeyChange, error) {
	if request <= 0 {
		return nil, service.ErrTeamInvalidInput
	}
	return r.issueTeamKey(ctx, actor, teamID, service.CreateAPIKeyRequest{}, request)
}

func (r *teamRepository) issueTeamKey(ctx context.Context, actor *service.User, teamID int64, req service.CreateAPIKeyRequest, request int64) (*service.TeamKeyChange, error) {
	if actor == nil {
		return nil, service.ErrTeamForbidden
	}
	tx, err := r.begin(ctx, actor.ID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	// Only a locked grant supplies the parameters when self-service is disabled.
	keys, _, err := teamKeyAccess(ctx, tx, actor.ID, teamID, request == 0)
	if err != nil {
		return nil, err
	}
	if err = lockVerifiedTeamUser(ctx, tx, actor, false); err != nil {
		return nil, err
	}
	if request != 0 {
		err = tx.QueryRowContext(ctx, `SELECT r.key_name,r.group_id FROM team_access_requests r
   JOIN team_members m ON m.id=r.member_id AND m.team_id=r.team_id
   WHERE r.id=$1 AND r.team_id=$2 AND m.user_id=$3 AND m.deleted_at IS NULL AND m.status='active' AND m.role='member'
   AND r.kind='key' AND r.status='approved' AND r.reviewer_id<>$3 AND r.expires_at>statement_timestamp() FOR UPDATE OF r`, request, teamID, actor.ID).Scan(&req.Name, &req.GroupID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, service.ErrTeamAccessUnavailable
		}
		if err != nil {
			return nil, err
		}
	}
	key, err := service.NewTeamAPIKey(actor.ID, teamID, req)
	if err != nil {
		return nil, err
	}
	if err = checkTeamKeyGroup(ctx, tx, actor.ID, teamID, *key.GroupID); err != nil {
		return nil, err
	}
	var room bool
	err = tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM api_keys k WHERE k.team_id=t.id AND k.deleted_at IS NULL)<t.max_api_keys FROM teams t WHERE t.id=$1`, teamID).Scan(&room)
	if err != nil {
		return nil, err
	}
	if !room {
		return nil, service.ErrAPIKeyCountExceeded
	}
	change := &service.TeamKeyChange{Key: key}
	if err = change.Issue(); err != nil {
		return nil, err
	}
	if err = keys.create(dbent.NewTxContext(ctx, nil), key); err != nil {
		return nil, err
	}
	action := "key_created"
	if request != 0 {
		action = "key_claimed"
		var id int64
		err = tx.QueryRowContext(ctx, `UPDATE team_access_requests SET status='claimed',key_id=$2,closed_at=statement_timestamp()
  WHERE id=$1 AND status='approved' AND expires_at>statement_timestamp() RETURNING id`, request, key.ID).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, service.ErrTeamAccessUnavailable
		}
		if err != nil {
			return nil, err
		}
	}
	if err = writeTeamActivity(ctx, tx, teamID, actor.ID, action, actor.ID, key.ID, service.TeamEventDetails{GroupIDs: &key.GroupIDs}); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	key.Key = ""
	return change, nil
}

func (r *teamRepository) DeleteTeamKey(ctx context.Context, userID, teamID, keyID int64) (*service.TeamKeyChange, error) {
	return r.mutateTeamKey(ctx, &service.User{ID: userID}, teamID, keyID, nil)
}

func (r *teamRepository) UpdateTeamKey(ctx context.Context, actor *service.User, teamID, keyID int64, req service.TeamKeyUpdate) (*service.TeamKeyChange, error) {
	return r.mutateTeamKey(ctx, actor, teamID, keyID, &req)
}

func (r *teamRepository) mutateTeamKey(ctx context.Context, actor *service.User, teamID, keyID int64, req *service.TeamKeyUpdate) (*service.TeamKeyChange, error) {
	if actor == nil {
		return nil, service.ErrTeamForbidden
	}
	tx, err := r.begin(ctx, actor.ID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	keys, q, err := teamKeyAccess(ctx, tx, actor.ID, teamID, true)
	if err != nil {
		return nil, err
	}
	if req != nil && req.Regenerate {
		if err = lockVerifiedTeamUser(ctx, tx, actor, false); err != nil {
			return nil, err
		}
	}
	row, err := q.Where(apikey.IDEQ(keyID)).ForUpdate().Only(ctx)
	if dbent.IsNotFound(err) {
		return nil, service.ErrAPIKeyNotFound
	}
	if err != nil {
		return nil, err
	}
	k := apiKeyEntityToService(row)
	change := &service.TeamKeyChange{Key: k, Previous: row.Key}
	if req == nil {
		// Do not remove a key while a bill still needs its quota counters.
		var busy bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM team_request_leases WHERE api_key_id=$1)
        OR EXISTS(SELECT 1 FROM usage_billing_events WHERE api_key_id=$1 AND state IN ('pending','applied','blocked'))
        OR EXISTS(SELECT 1 FROM batch_image_money_holds WHERE api_key_id=$1 AND state='held')
        OR EXISTS(SELECT 1 FROM batch_image_jobs WHERE api_key_id=$1 AND status NOT IN ('completed','failed','cancelled','expired'))`, keyID).Scan(&busy)
		if err != nil {
			return nil, err
		}
		if busy {
			return nil, service.ErrTeamWalletBusy
		}
		if err = keys.Delete(ctx, keyID); err != nil {
			return nil, err
		}
		change.ResetWindows = true
	} else {
		fields, err := req.Apply(k)
		if err != nil {
			return nil, err
		}
		if req.Regenerate || (fields.Status && k.Status == service.StatusActive) {
			var eligible bool
			err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM team_members m JOIN users u ON u.id=m.user_id
                JOIN api_keys k ON k.team_id=m.team_id AND k.user_id=m.user_id AND k.id=$2 AND k.deleted_at IS NULL
                JOIN groups g ON g.id=k.group_id AND g.deleted_at IS NULL AND g.status='active' AND g.subscription_type='standard'
                WHERE m.team_id=$1 AND m.status='active' AND m.deleted_at IS NULL
                  AND u.deleted_at IS NULL AND u.status='active' AND u.subsite_id IS NULL
                  `+teamSingleGroupBinding+teamSaleGroupPermission+`)`, teamID, keyID).Scan(&eligible)
			if err != nil {
				return nil, err
			}
			if !eligible {
				return nil, service.ErrTeamForbidden
			}
		}
		if err = keys.update(dbent.NewTxContext(ctx, nil), k, fields); err != nil {
			return nil, err
		}
		change.ResetWindows = fields.RateLimitUsage
		if req.Regenerate {
			if err = change.Issue(); err != nil {
				return nil, err
			}
			saved, err := keys.client.APIKey.UpdateOneID(keyID).SetKey(k.Key).Save(ctx)
			if err != nil {
				return nil, err
			}
			k.UpdatedAt = saved.UpdatedAt
		}
	}
	action := "key_updated"
	if req == nil {
		action = "key_deleted"
	} else if req.Regenerate {
		action = "key_rotated"
	}
	if err = writeTeamActivity(ctx, tx, teamID, actor.ID, action, k.UserID, keyID, service.TeamEventDetails{Status: k.Status}); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	k.Key = ""
	return change, nil
}
