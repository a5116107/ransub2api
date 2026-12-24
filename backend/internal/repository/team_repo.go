package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
	"github.com/redis/go-redis/v9"
)

type teamRepository struct {
	db  *sql.DB
	rdb *redis.Client
}

func NewTeamRepository(db *sql.DB, rdb *redis.Client) service.TeamRepository {
	return &teamRepository{db: db, rdb: rdb}
}

// Anonymous previews also require the feature switch, but never bypass the
// active main-site user check on authenticated reads or writes.
func (r *teamRepository) beginTeamsEnabled(ctx context.Context) (*sql.Tx, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, err
	}
	var enabled bool
	err = tx.QueryRowContext(ctx, `SELECT value='true' FROM settings WHERE key='teams_enabled' FOR SHARE`).Scan(&enabled)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !enabled) {
		err = service.ErrTeamsDisabled
	}
	if err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return tx, nil
}

func (r *teamRepository) begin(ctx context.Context, userID int64) (*sql.Tx, error) {
	tx, err := r.beginTeamsEnabled(ctx)
	if err != nil {
		return nil, err
	}
	const query = `SELECT id FROM users WHERE id=$1 AND status='active' AND deleted_at IS NULL AND subsite_id IS NULL FOR SHARE`
	if err = tx.QueryRowContext(ctx, query, userID).Scan(&userID); err != nil {
		_ = tx.Rollback()
		if errors.Is(err, sql.ErrNoRows) {
			return nil, service.ErrTeamForbidden
		}
		return nil, err
	}
	return tx, nil
}

const activeTeamMemberCount = `(SELECT count(*) FROM team_members cm JOIN users cu ON cu.id=cm.user_id AND cu.deleted_at IS NULL AND cu.subsite_id IS NULL WHERE cm.team_id=t.id AND cm.status='active' AND cm.deleted_at IS NULL)`

const teamManagerPredicate = `m.role='admin' OR (m.role='owner' AND m.user_id=t.owner_user_id)`

const teamFields = `SELECT t.id,t.name,t.description,t.owner_user_id,t.status,t.paused_by_owner,t.max_members,t.max_api_keys,t.allow_member_key_creation,
 ` + activeTeamMemberCount + `,
 m.role,m.status,m.quota_limit,team_quota_used(m.quota_period,m.quota_month_start,m.quota_used),m.quota_period,m.allowed_group_ids,t.created_at,t.updated_at,
 CASE WHEN p.manage THEN t.balance END,CASE WHEN p.manage THEN t.frozen_balance END,
 CASE WHEN p.manage THEN t.daily_limit_usd::text END,CASE WHEN p.manage THEN t.daily_usage_usd END,CASE WHEN p.manage THEN t.daily_window_start END,
 CASE WHEN p.manage THEN t.monthly_limit_usd::text END,CASE WHEN p.manage THEN t.monthly_usage_usd END,CASE WHEN p.manage THEN t.monthly_window_start END
 FROM teams t JOIN team_members m ON m.team_id=t.id
 CROSS JOIN LATERAL (SELECT ` + teamManagerPredicate + ` AS manage) p
 WHERE m.user_id=$1 AND m.status='active' AND m.deleted_at IS NULL AND t.deleted_at IS NULL AND t.subsite_id IS NULL`

func scanTeamDetail(row rowScanner) (*service.TeamDetail, error) {
	var d service.TeamDetail
	err := row.Scan(&d.ID, &d.Name, &d.Description, &d.OwnerUserID, &d.Status, &d.PausedByOwner, &d.MaxMembers, &d.MaxAPIKeys, &d.AllowMemberKeyCreation,
		&d.MemberCount, &d.MyRole, &d.MyStatus, &d.MyQuotaLimit, &d.MyQuotaUsed, &d.MyQuotaPeriod, pq.Array(&d.MyAllowedGroupIDs), &d.CreatedAt, &d.UpdatedAt, &d.Balance, &d.FrozenBalance,
		&d.DailyLimitUSD, &d.DailyUsageUSD, &d.DailyWindowStart, &d.MonthlyLimitUSD, &d.MonthlyUsageUSD, &d.MonthlyWindowStart)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrTeamNotFound
	}
	if err != nil {
		return nil, err
	}
	return &d, nil
}

func (r *teamRepository) ListMyTeams(ctx context.Context, userID int64) ([]service.TeamDetail, error) {
	tx, err := r.begin(ctx, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, teamFields+` ORDER BY t.created_at DESC,t.id DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	items := []service.TeamDetail{}
	for rows.Next() {
		d, err := scanTeamDetail(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, *d)
	}
	return items, rows.Err()
}

func readTeamDetail(ctx context.Context, tx *sql.Tx, userID, teamID int64) (*service.TeamDetail, error) {
	return scanTeamDetail(tx.QueryRowContext(ctx, teamFields+` AND t.id=$2`, userID, teamID))
}

func (r *teamRepository) GetTeamDetail(ctx context.Context, userID, teamID int64) (*service.TeamDetail, error) {
	tx, err := r.begin(ctx, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	return readTeamDetail(ctx, tx, userID, teamID)
}

func commitTeam(ctx context.Context, tx *sql.Tx, userID, teamID int64) (*service.TeamDetail, error) {
	d, err := readTeamDetail(ctx, tx, userID, teamID)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return d, nil
}

// Both creation and transfer consume an ownership slot. Lock the recipient's
// slot counter, not the user row: member updates can hold the team lock while
// taking a shared user lock. Count in a fresh statement after waiting.
func checkTeamOwnerCapacity(ctx context.Context, tx *sql.Tx, uid int64) error {
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('team-owner:' || $1::bigint::text, 0))`, uid); err != nil {
		return err
	}
	var owned int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM teams WHERE owner_user_id=$1 AND deleted_at IS NULL`, uid).Scan(&owned); err != nil {
		return err
	}
	if owned >= service.TeamDefaultMaxOwnedTeams {
		return service.ErrTeamLimitReached
	}
	return nil
}

func (r *teamRepository) CreateTeam(ctx context.Context, userID int64, s service.TeamSettings) (*service.TeamDetail, error) {
	if err := s.Validate(true); err != nil {
		return nil, err
	}
	tx, err := r.begin(ctx, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := checkTeamOwnerCapacity(ctx, tx, userID); err != nil {
		return nil, err
	}
	var id int64
	err = tx.QueryRowContext(ctx, `INSERT INTO teams(owner_user_id,name,description,max_members,max_api_keys,allow_member_key_creation,daily_limit_usd,monthly_limit_usd)
 VALUES($1,$2,COALESCE($3,''),COALESCE($4,20),COALESCE($5,50),COALESCE($6,true),$7,$8) RETURNING id`, userID, s.Name, s.Description, s.MaxMembers, s.MaxAPIKeys, s.AllowMemberKeyCreation, s.DailyLimitUSD, s.MonthlyLimitUSD).Scan(&id)
	if err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO team_members(team_id,user_id,role) VALUES($1,$2,'owner')`, id, userID); err != nil {
		return nil, err
	}
	if err = writeTeamActivity(ctx, tx, id, userID, "team_created", 0, 0, service.TeamEventDetails{}); err != nil {
		return nil, err
	}
	return commitTeam(ctx, tx, userID, id)
}

func (r *teamRepository) UpdateTeam(ctx context.Context, userID, teamID int64, s service.TeamSettings) (*service.TeamDetail, error) {
	if err := s.Validate(false); err != nil {
		return nil, err
	}
	tx, err := r.begin(ctx, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	role, err := lockTeamManager(ctx, tx, userID, teamID)
	if err != nil {
		return nil, err
	}
	// A disabled team accepts only a standalone resume from its current
	// owner. A repeated pause must never claim a platform lock.
	resumeOnly := role == "owner" && s.Status != nil && *s.Status == "active" && s == (service.TeamSettings{Status: s.Status})
	res, err := tx.ExecContext(ctx, `UPDATE teams SET name=COALESCE($2,name),description=COALESCE($3,description),
 max_members=COALESCE($4,max_members), max_api_keys=COALESCE($5,max_api_keys),
 allow_member_key_creation=COALESCE($6,allow_member_key_creation),status=COALESCE($7,status),
 paused_by_owner=COALESCE($7::varchar='disabled',false),
 daily_limit_usd=CASE WHEN $8 THEN NULL ELSE COALESCE($9,daily_limit_usd) END,
 monthly_limit_usd=CASE WHEN $10 THEN NULL ELSE COALESCE($11,monthly_limit_usd) END,updated_at=statement_timestamp()
 WHERE id=$1 AND ((status='disabled' AND paused_by_owner AND $13) OR
 (status='active' AND ($12 OR ($7::varchar IS NULL AND COALESCE($4,max_members)=max_members AND COALESCE($5,max_api_keys)=max_api_keys
 AND (CASE WHEN $8 THEN NULL ELSE COALESCE($9,daily_limit_usd) END) IS NOT DISTINCT FROM daily_limit_usd
 AND (CASE WHEN $10 THEN NULL ELSE COALESCE($11,monthly_limit_usd) END) IS NOT DISTINCT FROM monthly_limit_usd))))`,
		teamID, s.Name, s.Description, s.MaxMembers, s.MaxAPIKeys, s.AllowMemberKeyCreation, s.Status, s.ClearDailyLimit, s.DailyLimitUSD, s.ClearMonthlyLimit, s.MonthlyLimitUSD, role == "owner", resumeOnly)
	if err != nil {
		return nil, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n != 1 {
		return nil, service.ErrTeamForbidden
	}
	var details service.TeamEventDetails
	if s.Name != nil || s.Description != nil {
		details.Changes = append(details.Changes, "profile")
	}
	if s.Status != nil {
		details.Status = *s.Status
		details.Changes = append(details.Changes, "status")
	}
	if s.MaxAPIKeys != nil || s.MaxMembers != nil {
		details.Changes = append(details.Changes, "capacity")
	}
	if s.AllowMemberKeyCreation != nil {
		details.Changes = append(details.Changes, "self_service")
	}
	if s.DailyLimitUSD != nil || s.MonthlyLimitUSD != nil || s.ClearDailyLimit || s.ClearMonthlyLimit {
		details.Changes = append(details.Changes, "budget")
	}
	if err = writeTeamActivity(ctx, tx, teamID, userID, "team_updated", 0, 0, details); err != nil {
		return nil, err
	}
	return commitTeam(ctx, tx, userID, teamID)
}

// The expensive password and factor checks run outside the transaction.
// Never upgrade a shared user lock while holding the team row. A concurrent
// member operation can own that user lock while it waits for the same team.
func lockVerifiedTeamUser(ctx context.Context, tx *sql.Tx, actor *service.User, wallet bool) error {
	lock := " FOR SHARE"
	if wallet {
		lock = " FOR NO KEY UPDATE NOWAIT"
	}
	var current service.User
	err := tx.QueryRowContext(ctx, `SELECT email,password_hash,totp_enabled,totp_secret_encrypted FROM users
 WHERE id=$1 AND status='active' AND deleted_at IS NULL AND subsite_id IS NULL`+lock, actor.ID).
		Scan(&current.Email, &current.PasswordHash, &current.TotpEnabled, &current.TotpSecretEncrypted)
	if isPostgresLockNotAvailable(err) {
		return service.ErrTeamWalletBusy
	}
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrTeamForbidden
	}
	if err != nil {
		return err
	}
	if current.Email != actor.Email || current.PasswordHash != actor.PasswordHash || current.TotpEnabled != actor.TotpEnabled ||
		(current.TotpEnabled && (current.TotpSecretEncrypted == nil || actor.TotpSecretEncrypted == nil || *current.TotpSecretEncrypted != *actor.TotpSecretEncrypted)) {
		return service.ErrTeamForbidden
	}
	return nil
}

func checkTeamSettlement(ctx context.Context, tx *sql.Tx, teamID int64, requireZero bool) error {
	// Admission and settlement serialize on the team row. A batch can carry
	// a direct team reference even when its optional key is absent.
	var busy bool
	err := tx.QueryRowContext(ctx, `SELECT ($2 AND t.balance<>0) OR t.frozen_balance<>0
 OR EXISTS(SELECT 1 FROM team_request_leases WHERE team_id=t.id)
 OR EXISTS(SELECT 1 FROM batch_image_money_holds h LEFT JOIN api_keys k ON k.id=h.api_key_id
 WHERE (h.team_id=t.id OR k.team_id=t.id) AND h.state='held')
 OR EXISTS(SELECT 1 FROM batch_image_jobs j LEFT JOIN api_keys k ON k.id=j.api_key_id
 WHERE (j.team_id=t.id OR k.team_id=t.id) AND j.status NOT IN ('completed','failed','cancelled','expired'))
 OR EXISTS(SELECT 1 FROM usage_billing_events e JOIN api_keys k ON k.id=e.api_key_id
 WHERE k.team_id=t.id AND e.state IN ('pending','applied','blocked'))
 FROM teams t WHERE t.id=$1`, teamID, requireZero).Scan(&busy)
	if err != nil {
		return err
	}
	if busy {
		if requireZero {
			return service.ErrTeamTransferBusy
		}
		return service.ErrTeamWalletBusy
	}
	return nil
}

func (r *teamRepository) TransferOwnership(ctx context.Context, actor *service.User, teamID, targetID int64) (*service.TeamDetail, error) {
	if actor == nil || actor.ID <= 0 || targetID <= 0 || actor.ID == targetID {
		return nil, service.ErrTeamInvalidInput
	}
	uid := actor.ID
	tx, err := r.beginTeamsEnabled(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockVerifiedTeamUser(ctx, tx, actor, false); err != nil {
		return nil, err
	}
	role, err := lockTeamActor(ctx, tx, uid, teamID)
	if err != nil {
		return nil, err
	}
	if role != "owner" {
		return nil, service.ErrTeamForbidden
	}
	var targetMemberID int64
	err = tx.QueryRowContext(ctx, `SELECT m.id FROM team_members m JOIN teams t ON t.id=m.team_id AND t.status='active'
 JOIN users u ON u.id=m.user_id AND u.status='active' AND u.subsite_id IS NULL AND u.deleted_at IS NULL
 WHERE m.team_id=$1 AND m.user_id=$2 AND m.deleted_at IS NULL AND m.status='active' AND m.role IN ('admin','member')
 FOR NO KEY UPDATE OF m FOR SHARE OF u`, teamID, targetID).Scan(&targetMemberID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrTeamForbidden
	}
	if err != nil {
		return nil, err
	}
	if err := checkTeamOwnerCapacity(ctx, tx, targetID); err != nil {
		return nil, err
	}
	if err := checkTeamSettlement(ctx, tx, teamID, true); err != nil {
		return nil, err
	}
	// The partial unique index allows one active owner, so demote first.
	if _, err = tx.ExecContext(ctx, `UPDATE team_members SET role='admin',updated_at=statement_timestamp()
 WHERE team_id=$1 AND user_id=$2 AND deleted_at IS NULL`, teamID, uid); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE team_invitations SET status='revoked',updated_at=statement_timestamp()
 WHERE team_id=$1 AND inviter_user_id=$2 AND role='admin' AND status='pending' AND expires_at>statement_timestamp()`, teamID, uid); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE team_members SET role='owner',updated_at=statement_timestamp() WHERE id=$1`, targetMemberID); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE teams SET owner_user_id=$2,updated_at=statement_timestamp() WHERE id=$1`, teamID, targetID); err != nil {
		return nil, err
	}
	if err = writeTeamActivity(ctx, tx, teamID, uid, "ownership_transferred", targetID, targetMemberID, service.TeamEventDetails{}); err != nil {
		return nil, err
	}
	return commitTeam(ctx, tx, uid, teamID)
}

func validTeamPage(page, size int) bool {
	return page >= 1 && size >= 1 && size <= 1000 && page <= math.MaxInt/size
}

func lockTeamManagerPage(ctx context.Context, tx *sql.Tx, uid, teamID int64, page, size int) error {
	if !validTeamPage(page, size) {
		return service.ErrTeamInvalidInput
	}
	_, err := lockTeamManager(ctx, tx, uid, teamID)
	return err
}

func (r *teamRepository) ListWalletLedger(ctx context.Context, uid, teamID int64, page, size int) ([]service.TeamWalletLedgerEntry, int64, error) {
	tx, err := r.begin(ctx, uid)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if err = lockTeamManagerPage(ctx, tx, uid, teamID, page, size); err != nil {
		return nil, 0, err
	}
	var total int64
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM team_wallet_ledger WHERE team_id=$1`, teamID).Scan(&total); err != nil {
		return nil, 0, err
	}
	items := []service.TeamWalletLedgerEntry{}
	offset := (page - 1) * size
	if int64(offset) >= total {
		return items, total, nil
	}
	// Only project the caller's personal balance. Administrative adjustments
	// and former site identities must not pull current profile data into history.
	rows, err := tx.QueryContext(ctx, `SELECT l.id,l.team_id,l.actor_user_id,
 CASE WHEN l.action='admin_adjust' THEN 'admin' ELSE COALESCE(u.username,'') END,COALESCE(u.email,''),
 l.action,l.amount::text,l.team_balance_after::text,
 CASE WHEN l.actor_user_id=$2 AND l.action<>'admin_adjust' THEN l.user_balance_after::text END,
 l.ref_id,l.note,l.created_at
 FROM team_wallet_ledger l LEFT JOIN users u ON u.id=l.actor_user_id AND u.deleted_at IS NULL
 AND u.subsite_id IS NULL AND l.action<>'admin_adjust'
 WHERE l.team_id=$1 ORDER BY l.created_at DESC,l.id DESC LIMIT $3 OFFSET $4`, teamID, uid, size, offset)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var e service.TeamWalletLedgerEntry
		if err = rows.Scan(&e.ID, &e.TeamID, &e.ActorUserID, &e.ActorUsername, &e.ActorEmail, &e.Action, &e.Amount, &e.TeamBalanceAfter, &e.UserBalanceAfter, &e.RefID, &e.Note, &e.CreatedAt); err != nil {
			return nil, 0, err
		}
		items = append(items, e)
	}
	return items, total, rows.Err()
}

func lockTeamManager(ctx context.Context, tx *sql.Tx, userID, teamID int64) (string, error) {
	role, err := lockTeamActor(ctx, tx, userID, teamID)
	if err == nil && role == "member" {
		return "", service.ErrTeamForbidden
	}
	return role, err
}

func lockTeamActor(ctx context.Context, tx *sql.Tx, userID, teamID int64) (string, error) {
	// Match funding admission's team -> membership lock order. Recheck
	// permissions and limits after waiting for any preceding writer.
	var owner int64
	err := tx.QueryRowContext(ctx, `SELECT owner_user_id FROM teams WHERE id=$1 AND deleted_at IS NULL AND subsite_id IS NULL FOR NO KEY UPDATE`, teamID).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", service.ErrTeamNotFound
	}
	if err != nil {
		return "", err
	}
	var role string
	err = tx.QueryRowContext(ctx, `SELECT role FROM team_members WHERE team_id=$1 AND user_id=$2 AND status='active' AND deleted_at IS NULL FOR NO KEY UPDATE`, teamID, userID).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", service.ErrTeamNotFound
	}
	if err != nil {
		return "", err
	}
	if role != "member" && role != "admin" && (role != "owner" || owner != userID) {
		return "", service.ErrTeamForbidden
	}
	return role, nil
}

// Read the caller's role and every projected field in one statement so a
// concurrent revocation cannot expose private peer data in a later query.
const teamMemberFields = `SELECT m.id,m.team_id,m.user_id,COALESCE(u.username,''),m.role,m.status,m.joined_at,m.created_at,m.updated_at,
 CASE WHEN access.private THEN u.email ELSE '' END,
 CASE WHEN access.private THEN m.quota_limit::text END,
 CASE WHEN access.private THEN team_quota_used(m.quota_period,m.quota_month_start,m.quota_used)::text END,
 CASE WHEN access.private THEN m.quota_period ELSE '' END,
 CASE WHEN access.private THEN m.allowed_group_ids END,
 CASE WHEN access.private THEN m.invited_by END
 FROM teams t JOIN team_members actor ON actor.team_id=t.id AND actor.user_id=$1 AND actor.status='active' AND actor.deleted_at IS NULL
 JOIN team_members m ON m.team_id=t.id AND m.deleted_at IS NULL
 JOIN users u ON u.id=m.user_id AND u.deleted_at IS NULL AND u.subsite_id IS NULL
 CROSS JOIN LATERAL (SELECT actor.role='admin' OR (actor.role='owner' AND actor.user_id=t.owner_user_id) AS manage) p
 CROSS JOIN LATERAL (SELECT p.manage OR m.user_id=$1 AS private) access
 WHERE t.id=$2 AND t.deleted_at IS NULL AND t.subsite_id IS NULL AND (m.status='active' OR (p.manage AND m.status='suspended'))`

func scanTeamMember(row rowScanner) (*service.TeamMember, error) {
	var m service.TeamMember
	if err := row.Scan(&m.ID, &m.TeamID, &m.UserID, &m.Username, &m.Role, &m.Status, &m.JoinedAt, &m.CreatedAt, &m.UpdatedAt, &m.Email, &m.QuotaLimit, &m.QuotaUsed, &m.QuotaPeriod, pq.Array(&m.AllowedGroupIDs), &m.InvitedBy); err != nil {
		return nil, err
	}
	return &m, nil
}

func (r *teamRepository) ListMembers(ctx context.Context, userID, teamID int64) ([]service.TeamMember, error) {
	tx, err := r.begin(ctx, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, teamMemberFields+` ORDER BY m.joined_at,m.id`, userID, teamID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var items []service.TeamMember
	for rows.Next() {
		m, err := scanTeamMember(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, *m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// An eligible caller is always included in their own team's roster.
	if len(items) == 0 {
		return nil, service.ErrTeamNotFound
	}
	return items, nil
}

func validateTeamGroupList(ctx context.Context, tx *sql.Tx, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	var count int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM (SELECT id FROM groups
 WHERE id=ANY($1::bigint[]) AND status='active' AND deleted_at IS NULL AND subscription_type='standard'
 ORDER BY id FOR SHARE) eligible`, pq.Array(ids)).Scan(&count)
	if err != nil {
		return err
	}
	if count != len(ids) {
		return service.ErrTeamInvalidInput
	}
	return nil
}

func (r *teamRepository) UpdateMember(ctx context.Context, userID, teamID, targetID int64, q service.TeamMemberUpdate) (*service.TeamMember, error) {
	if !q.Valid() {
		return nil, service.ErrTeamInvalidInput
	}
	tx, err := r.begin(ctx, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	role, err := lockTeamManager(ctx, tx, userID, teamID)
	if err != nil {
		return nil, err
	}
	if q.Role != nil && role != "owner" {
		return nil, service.ErrTeamForbidden
	}
	var currentRole, currentStatus string
	var previous json.Number
	var full bool
	err = tx.QueryRowContext(ctx, `SELECT m.role,m.status,m.quota_limit::text,`+activeTeamMemberCount+` >= t.max_members
 FROM team_members m JOIN users u ON u.id=m.user_id AND u.deleted_at IS NULL AND u.subsite_id IS NULL
 JOIN teams t ON t.id=m.team_id AND t.status='active'
 WHERE m.team_id=$1 AND m.user_id=$2 AND m.deleted_at IS NULL AND m.status IN ('active','suspended')
 AND ($3 OR (m.role='member' AND m.user_id<>t.owner_user_id))
 AND ($4 OR (m.role<>'owner' AND m.user_id<>t.owner_user_id)) FOR NO KEY UPDATE OF m FOR SHARE OF u`,
		teamID, targetID, role == "owner", q.Role == nil && q.Status == nil).Scan(&currentRole, &currentStatus, &previous, &full)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrTeamForbidden
	}
	if err != nil {
		return nil, err
	}
	if q.Status != nil && *q.Status == "active" && currentStatus != "active" && full {
		return nil, service.ErrTeamMemberLimitReached
	}
	if err = validateTeamGroupList(ctx, tx, q.AllowedGroupIDs); err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE team_members SET quota_limit=COALESCE($3,quota_limit),
 role=COALESCE($4,role),status=COALESCE($5,status),
 quota_used=CASE WHEN $6 THEN 0 WHEN $7::text<>quota_period THEN team_quota_used(quota_period,quota_month_start,quota_used) ELSE quota_used END,
 quota_month_start=CASE WHEN $6 OR $7<>quota_period THEN team_current_month() ELSE quota_month_start END,
 quota_period=COALESCE($7,quota_period),allowed_group_ids=COALESCE($8::bigint[],allowed_group_ids),updated_at=statement_timestamp()
 WHERE team_id=$1 AND user_id=$2 AND deleted_at IS NULL`, teamID, targetID, q.Limit, q.Role, q.Status, q.ResetQuota, q.QuotaPeriod, pq.Array(q.AllowedGroupIDs))
	if err != nil {
		return nil, err
	}
	suspended := q.Status != nil && *q.Status == "suspended" && currentStatus == "active"
	demoted := currentRole == "admin" && q.Role != nil && *q.Role == "member"
	if suspended || demoted {
		if err = revokeTeamAccess(ctx, tx, teamID, &targetID, suspended); err != nil {
			return nil, err
		}
	}
	m, err := scanTeamMember(tx.QueryRowContext(ctx, teamMemberFields+` AND m.user_id=$3`, userID, teamID, targetID))
	if err != nil {
		return nil, err
	}
	action := "member_updated"
	if q.ResetQuota {
		action = "quota_reset"
	}
	details := service.TeamEventDetails{Role: m.Role, Status: m.Status, Quota: m.QuotaLimit, PreviousQuota: &previous, Period: m.QuotaPeriod}
	if q.AllowedGroupIDs != nil {
		details.GroupIDs = &q.AllowedGroupIDs
	}
	if err = writeTeamActivity(ctx, tx, teamID, userID, action, targetID, m.ID, details); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return m, nil
}

// Only dissolution passes nil to revoke the whole team, including expired
// invitations still marked pending. Demotion only revokes live invitations.
func revokeTeamAccess(ctx context.Context, tx *sql.Tx, teamID int64, targetID *int64, disableKeys bool) error {
	if disableKeys {
		if _, err := tx.ExecContext(ctx, `UPDATE api_keys SET status='disabled',updated_at=statement_timestamp()
 WHERE team_id=$1 AND ($2::bigint IS NULL OR user_id=$2) AND deleted_at IS NULL AND status<>'disabled'`, teamID, targetID); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE team_invitations SET status='revoked',updated_at=statement_timestamp()
 WHERE team_id=$1 AND status='pending' AND ($2::bigint IS NULL OR (inviter_user_id=$2 AND expires_at>statement_timestamp()))`, teamID, targetID)
	return err
}

func (r *teamRepository) RemoveMember(ctx context.Context, userID, teamID, targetID int64) error {
	tx, err := r.begin(ctx, userID)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	leaving := targetID == userID
	role, err := lockTeamActor(ctx, tx, userID, teamID)
	if err != nil {
		return err
	}
	if !leaving && role == "member" {
		return service.ErrTeamForbidden
	}
	var memberID int64
	err = tx.QueryRowContext(ctx, `SELECT m.id FROM team_members m
 JOIN teams t ON t.id=m.team_id AND t.status='active' AND t.owner_user_id<>m.user_id
 JOIN users u ON u.id=m.user_id AND u.deleted_at IS NULL AND u.subsite_id IS NULL
 WHERE m.team_id=$1 AND m.user_id=$2 AND m.deleted_at IS NULL AND m.status IN ('active','suspended')
 AND (m.role='member' OR (m.role='admin' AND $3)) FOR NO KEY UPDATE OF m FOR SHARE OF u`,
		teamID, targetID, leaving || role == "owner").Scan(&memberID)
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrTeamForbidden
	}
	if err != nil {
		return err
	}
	// Settlement attributes costs to the current (team,user) pair. Keep that
	// pair stable until the last reservation has settled or been released.
	var busy bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM team_request_leases WHERE team_id=$1 AND user_id=$2)
 OR EXISTS(SELECT 1 FROM batch_image_money_holds WHERE team_id=$1 AND user_id=$2 AND state='held')`, teamID, targetID).Scan(&busy)
	if err != nil {
		return err
	}
	if busy {
		return service.ErrTeamMemberBusy
	}
	if _, err = tx.ExecContext(ctx, `UPDATE team_members SET status='removed',deleted_at=statement_timestamp(),updated_at=statement_timestamp() WHERE id=$1`, memberID); err != nil {
		return err
	}
	if err = revokeTeamAccess(ctx, tx, teamID, &targetID, true); err != nil {
		return err
	}
	action := "member_removed"
	if leaving {
		action = "member_left"
	}
	if err = writeTeamActivity(ctx, tx, teamID, userID, action, targetID, memberID, service.TeamEventDetails{}); err != nil {
		return err
	}
	return tx.Commit()
}
