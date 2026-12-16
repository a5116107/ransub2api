package repository

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"math"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

const directInviteFields = `SELECT i.id,i.team_id,t.name,i.inviter_user_id,COALESCE(u.username,''),i.invitee_user_id,i.invite_type,i.role,i.max_uses,i.used_count,
 CASE WHEN i.status='pending' AND i.expires_at<=statement_timestamp() THEN 'expired' ELSE i.status END,
 i.expires_at,i.created_at,i.updated_at,i.accepted_by,i.accepted_at
 FROM team_invitations i JOIN teams t ON t.id=i.team_id AND t.subsite_id IS NULL AND t.deleted_at IS NULL
 JOIN users u ON u.id=i.inviter_user_id AND u.subsite_id IS NULL AND u.deleted_at IS NULL
 JOIN users target ON target.id=i.invitee_user_id AND target.subsite_id IS NULL AND target.deleted_at IS NULL
 WHERE i.invite_type='direct'`

const pendingInvite = ` AND i.status='pending' AND i.used_count=0 AND i.max_uses=1 AND i.expires_at>statement_timestamp()`
const eligibleInviter = ` AND t.status='active' AND u.status='active' AND EXISTS (
 SELECT 1 FROM team_members m WHERE m.user_id=u.id AND m.team_id=t.id AND m.status='active' AND m.deleted_at IS NULL
 AND ((m.role='owner' AND m.user_id=t.owner_user_id) OR (m.role='admin' AND i.role='member'))`

func scanDirectInvitation(row rowScanner) (*service.TeamInvitation, error) {
	var i service.TeamInvitation
	err := row.Scan(&i.ID, &i.TeamID, &i.TeamName, &i.InviterUserID, &i.InviterName, &i.InviteeUserID, &i.InviteType, &i.Role, &i.MaxUses, &i.UsedCount, &i.Status, &i.ExpiresAt, &i.CreatedAt, &i.UpdatedAt, &i.AcceptedBy, &i.AcceptedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrTeamInvitationInvalid
	}
	if err != nil {
		return nil, err
	}
	return &i, nil
}

func (r *teamRepository) CreateInvitation(ctx context.Context, uid, teamID int64, req service.DirectTeamInvitation) (*service.TeamInvitation, error) {
	if req.Role == "" {
		req.Role = "member"
	}
	hours := 168
	if req.ExpiresInHours != nil {
		hours = *req.ExpiresInHours
	}
	if (req.InviteType != "" && req.InviteType != "direct") || req.InviteeUserID <= 0 || req.InviteeUserID == uid || (req.Role != "admin" && req.Role != "member") || hours < 1 || hours > 720 || (req.MaxUses != nil && *req.MaxUses != 1) {
		return nil, service.ErrTeamInvalidInput
	}
	tx, err := r.begin(ctx, uid, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	role, err := lockTeamManager(ctx, tx, uid, teamID)
	if err != nil {
		return nil, err
	}
	if req.Role == "admin" && role != "owner" {
		return nil, service.ErrTeamForbidden
	}
	var eligible, conflict bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM teams t, users u WHERE t.id=$1 AND t.status='active' AND u.id=$2 AND u.status='active' AND u.deleted_at IS NULL AND u.subsite_id IS NULL),
 EXISTS(SELECT 1 FROM team_members WHERE team_id=$1 AND user_id=$2 AND deleted_at IS NULL)
 OR (SELECT count(*)>=50 OR COALESCE(bool_or(invitee_user_id=$2),false) FROM team_invitations WHERE team_id=$1 AND status='pending' AND expires_at>statement_timestamp() AND used_count<max_uses)`, teamID, req.InviteeUserID).Scan(&eligible, &conflict)
	if err != nil {
		return nil, err
	}
	if !eligible {
		return nil, service.ErrTeamForbidden
	}
	if conflict {
		return nil, service.ErrTeamInviteConflict
	}
	// Direct invitations are claimed by recipient ID only. Store the required
	// unique digest without issuing a transferable invitation link.
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(rand.Text())))
	var id int64
	err = tx.QueryRowContext(ctx, `INSERT INTO team_invitations(team_id,inviter_user_id,invitee_user_id,invite_type,role,token_hash,token_prefix,expires_at)
 VALUES($1,$2,$3,'direct',$4,$5,'direct',statement_timestamp()+$6*interval '1 hour') RETURNING id`, teamID, uid, req.InviteeUserID, req.Role, digest, hours).Scan(&id)
	if err != nil {
		return nil, err
	}
	item, err := scanDirectInvitation(tx.QueryRowContext(ctx, directInviteFields+` AND i.id=$1`, id))
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return item, nil
}

func (r *teamRepository) ListInvitations(ctx context.Context, uid, teamID int64, page, size int) ([]service.TeamInvitation, int64, error) {
	tx, err := r.begin(ctx, uid, false)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = tx.Rollback() }()
	var rows *sql.Rows
	var total int64
	if teamID == 0 {
		rows, err = tx.QueryContext(ctx, directInviteFields+` AND i.invitee_user_id=$1`+pendingInvite+eligibleInviter+`) ORDER BY i.id DESC`, uid)
	} else {
		if page < 1 || size < 1 || size > 1000 || page > math.MaxInt/size {
			return nil, 0, service.ErrTeamInvalidInput
		}
		if _, err = lockTeamManager(ctx, tx, uid, teamID); err != nil {
			return nil, 0, err
		}
		query := directInviteFields + ` AND i.team_id=$1`
		if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM (`+query+`) invites`, teamID).Scan(&total); err != nil {
			return nil, 0, err
		}
		rows, err = tx.QueryContext(ctx, query+` ORDER BY i.id DESC LIMIT $2 OFFSET $3`, teamID, size, (page-1)*size)
	}
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	items := []service.TeamInvitation{}
	for rows.Next() {
		item, err := scanDirectInvitation(rows)
		if err != nil {
			return nil, 0, err
		}
		items = append(items, *item)
	}
	if teamID == 0 {
		total = int64(len(items))
	}
	return items, total, rows.Err()
}

func (r *teamRepository) CloseInvitation(ctx context.Context, uid, teamID, id int64) error {
	tx, err := r.begin(ctx, uid, false)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	query := `UPDATE team_invitations i SET status=$3,updated_at=statement_timestamp() WHERE i.id=$1 AND i.invite_type='direct'` + pendingInvite
	var res sql.Result
	if teamID == 0 {
		res, err = tx.ExecContext(ctx, query+` AND i.invitee_user_id=$2 AND EXISTS(SELECT 1 FROM teams WHERE id=i.team_id AND subsite_id IS NULL AND deleted_at IS NULL)`, id, uid, "declined")
	} else {
		var role string
		role, err = lockTeamManager(ctx, tx, uid, teamID)
		if err != nil {
			return err
		}
		res, err = tx.ExecContext(ctx, query+` AND i.team_id=$2 AND ($4 OR i.role='member')`, id, teamID, "revoked", role == "owner")
	}
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return service.ErrTeamInvitationInvalid
	}
	return tx.Commit()
}

func (r *teamRepository) AcceptInvitation(ctx context.Context, uid, id int64) (*service.TeamMember, error) {
	tx, err := r.begin(ctx, uid, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	// Acquire the team lock before locking the invitation. Re-read both
	// membership and capacity after any previous acceptance has committed.
	var teamID int64
	var capacity int
	err = tx.QueryRowContext(ctx, `SELECT t.id,t.max_members FROM teams t JOIN team_invitations i ON t.id=i.team_id WHERE i.id=$1 AND i.invitee_user_id=$2 AND i.invite_type='direct' AND t.status='active' AND t.subsite_id IS NULL AND t.deleted_at IS NULL FOR NO KEY UPDATE OF t`, id, uid).Scan(&teamID, &capacity)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrTeamInvitationInvalid
	}
	if err != nil {
		return nil, err
	}
	item, err := scanDirectInvitation(tx.QueryRowContext(ctx, directInviteFields+` AND i.id=$1 AND i.invitee_user_id=$2 AND t.id=$3`+pendingInvite+eligibleInviter+` FOR SHARE OF m) FOR UPDATE OF i FOR SHARE OF u`, id, uid, teamID))
	if err != nil {
		return nil, err
	}
	var count int
	var exists bool
	err = tx.QueryRowContext(ctx, `SELECT `+activeTeamMemberCount+`,EXISTS(SELECT 1 FROM team_members WHERE team_id=t.id AND user_id=$2 AND deleted_at IS NULL) FROM teams t WHERE t.id=$1`, teamID, uid).Scan(&count, &exists)
	if err != nil {
		return nil, err
	}
	if exists {
		return nil, service.ErrTeamInviteConflict
	}
	if count >= capacity {
		return nil, service.ErrTeamMemberLimitReached
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO team_members(team_id,user_id,role,invited_by) VALUES($1,$2,$3,$4)`, teamID, uid, item.Role, item.InviterUserID)
	if err != nil {
		return nil, err
	}
	err = tx.QueryRowContext(ctx, `UPDATE team_invitations i SET status='accepted',accepted_by=$2,accepted_at=statement_timestamp(),used_count=1,updated_at=statement_timestamp() WHERE id=$1`+pendingInvite+` RETURNING id`, id, uid).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrTeamInvitationInvalid
	}
	if err != nil {
		return nil, err
	}
	m, err := scanTeamMember(tx.QueryRowContext(ctx, teamMemberFields+` AND m.user_id=$1`, uid, teamID))
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return m, nil
}
