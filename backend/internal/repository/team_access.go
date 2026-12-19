package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/util/textsanitize"
	"github.com/shopspring/decimal"
)

type accessActor struct {
	member       int64
	role, period string
	quota        decimal.Decimal
	allowKeys    bool
}

// Writes serialize on the same team row as membership edits and key creation.
func accessMember(ctx context.Context, tx *sql.Tx, team, actor int64) (accessActor, error) {
	var a accessActor
	role, err := lockTeamActor(ctx, tx, actor, team)
	if err != nil {
		return a, err
	}
	a.role = role
	err = tx.QueryRowContext(ctx, `SELECT m.id,m.quota_limit,m.quota_period,t.allow_member_key_creation
		FROM teams t JOIN team_members m ON m.team_id=t.id WHERE t.id=$1 AND t.status='active' AND m.user_id=$2 AND m.status='active' AND m.deleted_at IS NULL`, team, actor).Scan(&a.member, &a.quota, &a.period, &a.allowKeys)
	if errors.Is(err, sql.ErrNoRows) {
		return a, service.ErrTeamDisabled
	}
	return a, err
}

func (r *teamRepository) CreateAccess(ctx context.Context, actor, team int64, in service.TeamAccessInput) (int64, error) {
	tx, err := r.begin(ctx, actor)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	a, err := accessMember(ctx, tx, team, actor)
	if err != nil {
		return 0, err
	}
	if a.role == "owner" {
		return 0, service.ErrTeamForbidden
	}
	value, err := in.Normalize()
	if err != nil {
		return 0, err
	}
	switch in.Kind {
	case "quota":
		if !a.quota.IsPositive() || !value.GreaterThan(a.quota) {
			return 0, service.ErrTeamInvalidAmount
		}
	case "key":
		if a.role != "member" || a.allowKeys || in.GroupID == nil {
			return 0, service.ErrTeamForbidden
		}
		if err = checkTeamKeyGroup(ctx, tx, actor, team, *in.GroupID); err != nil {
			return 0, err
		}
	default:
		return 0, service.ErrTeamInvalidInput
	}
	_, err = tx.ExecContext(ctx, `UPDATE team_access_requests SET status='expired',closed_at=statement_timestamp()
		WHERE member_id=$1 AND kind=$2 AND expires_at<=statement_timestamp() AND (status='pending' OR (kind='key' AND status='approved'))`, a.member, in.Kind)
	if err != nil {
		return 0, err
	}
	var id int64
	err = tx.QueryRowContext(ctx, `INSERT INTO team_access_requests(team_id,member_id,kind,reason,base_quota,quota_period,requested_quota,key_name,group_id)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING id`, team, a.member, in.Kind, in.Reason, a.quota, a.period, value, in.KeyName, in.GroupID).Scan(&id)
	if err != nil {
		if isUniqueConstraintViolation(err) {
			return 0, service.ErrTeamAccessConflict
		}
		return 0, err
	}
	if err = writeTeamActivity(ctx, tx, team, actor, "request_created", actor, id, service.TeamEventDetails{Kind: in.Kind}); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// A member can only read applications belonging to the current membership.
// Admins can additionally see ordinary members' requests, owners see all.
const accessFrom = ` FROM team_access_requests r
	JOIN team_members m ON m.id=r.member_id AND m.team_id=r.team_id
	LEFT JOIN users u ON u.id=m.user_id AND u.deleted_at IS NULL AND u.subsite_id IS NULL
	WHERE r.team_id=$1 AND (r.member_id=$2 OR $3='owner' OR ($3='admin' AND m.role='member'))`

func (r *teamRepository) ListAccess(ctx context.Context, actor, team int64, page, size int) (*service.TeamAccessPage, error) {
	tx, err := r.begin(ctx, actor)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	a, err := accessMember(ctx, tx, team, actor)
	if err != nil {
		return nil, err
	}
	if !validTeamPage(page, size) {
		return nil, service.ErrTeamInvalidInput
	}
	res := &service.TeamAccessPage{Items: []service.TeamAccessRequest{}, Page: page, PageSize: size}
	// Apply one expiry cutoff to both the counts and the paginated rows.
	var asOf time.Time
	err = tx.QueryRowContext(ctx, `SELECT statement_timestamp(),count(*),
		count(*) FILTER(WHERE r.status='pending' AND r.expires_at>statement_timestamp() AND r.member_id<>$2 AND m.user_id<>$4),
		count(*) FILTER(WHERE r.status='approved' AND r.kind='key' AND r.expires_at>statement_timestamp() AND r.member_id=$2),
		count(*) FILTER(WHERE r.status='pending' AND r.expires_at>statement_timestamp() AND r.member_id=$2)`+accessFrom, team, a.member, a.role, actor).Scan(&asOf, &res.Total, &res.PendingReview, &res.ReadyToClaim, &res.MyPending)
	if err != nil {
		return nil, err
	}
	res.Pages = (res.Total + int64(res.PageSize) - 1) / int64(res.PageSize)
	rows, err := tx.QueryContext(ctx, `SELECT r.id,r.team_id,m.user_id,COALESCE(u.username,''),r.kind,r.reason,r.base_quota,
		r.quota_period,r.requested_quota,r.key_name,r.group_id,
		CASE WHEN r.expires_at<=$6 AND (r.status='pending' OR (r.status='approved' AND r.kind='key')) THEN 'expired' ELSE r.status END,
		r.reviewer_id,r.review_note,r.key_id,r.created_at,r.expires_at,r.reviewed_at,r.member_id=$2`+accessFrom+`
		ORDER BY (r.expires_at>$6 AND ((r.status='pending' AND r.member_id<>$2)
			OR (r.kind='key' AND r.status='approved' AND r.member_id=$2))) DESC,
			(r.status='pending' AND r.expires_at>$6) DESC, r.id DESC LIMIT $4 OFFSET $5`,
		team, a.member, a.role, size, (page-1)*size, asOf)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var q service.TeamAccessRequest
		var mine bool
		if err = rows.Scan(&q.ID, &q.TeamID, &q.UserID, &q.Username, &q.Kind, &q.Reason, &q.BaseQuota, &q.QuotaPeriod, &q.RequestedQuota, &q.KeyName, &q.GroupID, &q.Status, &q.ReviewerID, &q.ReviewNote, &q.KeyID, &q.CreatedAt, &q.ExpiresAt, &q.ReviewedAt, &mine); err != nil {
			return nil, err
		}
		q.CanReview = !mine && q.UserID != actor && q.Status == "pending" && (a.role == "owner" || a.role == "admin")
		q.CanClaim = mine && q.Kind == "key" && q.Status == "approved"
		q.CanCancel = mine && (q.Status == "pending" || q.CanClaim)
		res.Items = append(res.Items, q)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	return res, tx.Commit()
}

func (r *teamRepository) DecideAccess(ctx context.Context, actor, team, request int64, action, note string) error {
	tx, err := r.begin(ctx, actor)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	a, err := accessMember(ctx, tx, team, actor)
	if err != nil {
		return err
	}
	var member, user int64
	var role, kind, status, period string
	var base, wanted decimal.Decimal
	var group *int64

	err = tx.QueryRowContext(ctx, `SELECT m.id,m.user_id,m.role,r.kind,r.status,r.base_quota,r.requested_quota,r.quota_period,r.group_id
		FROM team_access_requests r JOIN team_members m ON m.id=r.member_id AND m.team_id=r.team_id
		JOIN users u ON u.id=m.user_id AND u.status='active' AND u.deleted_at IS NULL AND u.subsite_id IS NULL
		WHERE r.id=$1 AND r.team_id=$2 AND r.expires_at>statement_timestamp() AND m.status='active' AND m.deleted_at IS NULL
		AND (r.status='pending' OR (r.kind='key' AND r.status='approved'))
		AND (m.id=$3 OR $4='owner' OR ($4='admin' AND m.role='member')) FOR NO KEY UPDATE OF m,r FOR SHARE OF u`,
		request, team, a.member, a.role).Scan(&member, &user, &role, &kind, &status, &base, &wanted, &period, &group)
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrTeamAccessUnavailable
	}
	if err != nil {
		return err
	}
	note = textsanitize.PlainTextMax(note, 500)
	if action == "reject" && note == "" {
		return service.ErrTeamInvalidInput
	}
	if action == "cancel" {
		if member != a.member {
			return service.ErrTeamForbidden
		}
		if _, err = tx.ExecContext(ctx, `UPDATE team_access_requests SET status='cancelled',closed_at=statement_timestamp() WHERE id=$1`, request); err != nil {
			return err
		}
		if err = writeTeamActivity(ctx, tx, team, actor, "request_cancelled", actor, request, service.TeamEventDetails{Kind: kind}); err != nil {
			return err
		}
		return tx.Commit()
	}
	canReview := a.role == "owner" || (a.role == "admin" && role == "member")
	if user == actor || !canReview {
		return service.ErrTeamForbidden
	}
	if status != "pending" {
		return service.ErrTeamAccessConflict
	}
	if action != "approve" && action != "reject" {
		return service.ErrTeamInvalidInput
	}
	if action == "approve" && kind == "key" {
		if group == nil || role != "member" {
			return service.ErrTeamForbidden
		}
		if err = checkTeamKeyGroup(ctx, tx, user, team, *group); err != nil {
			return err
		}
	}
	next := "rejected"
	if action == "approve" {
		next = "approved"
	}
	var decided int64
	err = tx.QueryRowContext(ctx, `UPDATE team_access_requests SET status=$2,reviewer_id=$3,review_note=$4,reviewed_at=statement_timestamp(),
		closed_at=CASE WHEN $2='approved' AND kind='key' THEN NULL ELSE statement_timestamp() END,
		expires_at=CASE WHEN $2='approved' AND kind='key' THEN statement_timestamp()+interval '7 days' ELSE expires_at END
		WHERE id=$1 AND expires_at>statement_timestamp() RETURNING id`, request, next, actor, note).Scan(&decided)
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrTeamAccessUnavailable
	}
	if err != nil {
		return err
	}
	if action == "approve" && kind == "quota" {
		result, err := tx.ExecContext(ctx, `UPDATE team_members SET quota_limit=$1,updated_at=statement_timestamp()
			WHERE id=$2 AND quota_limit=$3 AND quota_period=$4 AND quota_limit>0 AND quota_limit<$1`, wanted, member, base, period)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return service.ErrTeamAccessConflict
		}
	}
	details := service.TeamEventDetails{Kind: kind}
	if kind == "quota" && next == "approved" {
		old, updated := json.Number(base.String()), json.Number(wanted.String())
		details.Period, details.PreviousQuota, details.Quota = period, &old, &updated
	}
	if err = writeTeamActivity(ctx, tx, team, actor, "request_"+next, user, request, details); err != nil {
		return err
	}
	return tx.Commit()
}
