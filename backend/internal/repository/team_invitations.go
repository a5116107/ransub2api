package repository

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

const invitationFrom = ` FROM team_invitations i JOIN teams t ON t.id=i.team_id AND t.subsite_id IS NULL AND t.deleted_at IS NULL
 JOIN users u ON u.id=i.inviter_user_id AND u.subsite_id IS NULL AND u.deleted_at IS NULL
 WHERE (i.invitee_user_id IS NULL OR EXISTS (SELECT 1 FROM users target WHERE target.id=i.invitee_user_id AND target.subsite_id IS NULL AND target.deleted_at IS NULL))`

const invitationFields = `SELECT i.id,i.team_id,t.name,i.inviter_user_id,COALESCE(u.username,''),i.invitee_user_id,i.invitee_email,i.invite_type,i.role,i.max_uses,i.used_count,
 CASE WHEN i.status='pending' AND i.expires_at<=statement_timestamp() THEN 'expired' ELSE i.status END,
 i.expires_at,i.created_at,i.updated_at,i.accepted_by,i.accepted_at,i.quota_limit::text,i.quota_period,i.allowed_group_ids,
 CASE WHEN i.delivery_status='queued' AND i.created_at<=statement_timestamp()-interval '5 minutes' THEN 'unknown' ELSE i.delivery_status END` + invitationFrom

const pendingInvite = ` AND i.status='pending' AND i.used_count<i.max_uses AND i.expires_at>statement_timestamp()`
const eligibleInviter = `t.status='active' AND u.status='active' AND EXISTS (
 SELECT 1 FROM team_members m WHERE m.user_id=u.id AND m.team_id=t.id AND m.status='active' AND m.deleted_at IS NULL
 AND ((m.role='owner' AND m.user_id=t.owner_user_id) OR (m.role='admin' AND i.role='member')))`

const directRecipient = `i.invite_type='direct' AND i.max_uses=1 AND ((i.invitee_user_id IS NOT NULL AND i.invitee_user_id=$1) OR
 (i.invitee_user_id IS NULL AND i.invitee_email<>'' AND LOWER(i.invitee_email)=(SELECT LOWER(email) FROM users WHERE id=$1)))`
const tokenInvitation = `i.invitee_user_id IS NULL AND ((i.invite_type='link' AND i.invitee_email='' AND i.max_uses<=1000)
 OR (i.invite_type='direct' AND i.invitee_email<>'' AND i.max_uses=1))`

// An invitation issued before removal cannot be used to undo that removal.
const priorDeparture = `EXISTS (SELECT 1 FROM team_members past WHERE past.team_id=i.team_id AND past.user_id=$1 AND past.deleted_at>=i.created_at)`
const previouslyAccepted = `EXISTS (SELECT 1 FROM team_invitation_acceptances a WHERE a.invitation_id=i.id AND a.user_id=$1)`
const existingMembership = `EXISTS (SELECT 1 FROM team_members current_member WHERE current_member.team_id=i.team_id AND current_member.user_id=$1 AND current_member.deleted_at IS NULL)`

func parseInvitationToken(raw string) (string, error) {
	token := strings.TrimSpace(raw)
	if len(token) != 53 || !strings.HasPrefix(token, "tinv_") {
		return "", service.ErrTeamInvitationInvalid
	}
	if _, err := hex.DecodeString(token[5:]); err != nil {
		return "", service.ErrTeamInvitationInvalid
	}
	return service.TeamInvitationDigest(token), nil
}

func scanTeamInvitation(row rowScanner) (*service.TeamInvitation, error) {
	var i service.TeamInvitation
	err := row.Scan(&i.ID, &i.TeamID, &i.TeamName, &i.InviterUserID, &i.InviterName, &i.InviteeUserID, &i.InviteeEmail, &i.InviteType, &i.Role, &i.MaxUses, &i.UsedCount, &i.Status, &i.ExpiresAt, &i.CreatedAt, &i.UpdatedAt, &i.AcceptedBy, &i.AcceptedAt, &i.QuotaLimit, &i.QuotaPeriod, pq.Array(&i.AllowedGroupIDs), &i.DeliveryStatus)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrTeamInvitationInvalid
	}
	if err != nil {
		return nil, err
	}
	return &i, nil
}

func (r *teamRepository) CreateInvitation(ctx context.Context, uid, teamID int64, req service.CreateTeamInvitationRequest) (*service.TeamInvitationCreated, error) {
	if err := req.Validate(uid); err != nil {
		return nil, err
	}
	tx, err := r.begin(ctx, uid)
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
	if err = validateTeamGroupList(ctx, tx, req.AllowedGroupIDs); err != nil {
		return nil, err
	}
	var eligible, conflict bool
	// Never resolve an email to a global account or expose its existence. Only
	// check the team's own members and pending invitations for duplicates.
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM teams WHERE id=$1 AND status='active') AND
 ($2::bigint IS NULL OR EXISTS(SELECT 1 FROM users WHERE id=$2 AND status='active' AND deleted_at IS NULL AND subsite_id IS NULL)),
 EXISTS(SELECT 1 FROM team_members m JOIN users member ON member.id=m.user_id AND member.deleted_at IS NULL AND member.subsite_id IS NULL
 WHERE m.team_id=$1 AND m.deleted_at IS NULL AND (m.user_id=$2 OR ($3<>'' AND LOWER(member.email)=LOWER($3))))
 OR (SELECT count(*)>=50 OR COALESCE(bool_or(i.invitee_user_id=$2 OR ($3<>'' AND LOWER(i.invitee_email)=LOWER($3))),false)
 FROM team_invitations i WHERE i.team_id=$1`+pendingInvite+`)`, teamID, req.InviteeUserID, req.InviteeEmail).Scan(&eligible, &conflict)
	if err != nil {
		return nil, err
	}
	if !eligible {
		return nil, service.ErrTeamForbidden
	}
	if conflict {
		return nil, service.ErrTeamInviteConflict
	}
	// ID-only invitations have no transferable credential. The other two
	// kinds disclose their credential just once, after a successful commit.
	var buf [24]byte
	if _, err = rand.Read(buf[:]); err != nil {
		return nil, err
	}
	token := "tinv_" + hex.EncodeToString(buf[:])
	prefix, digest := token[:12], service.TeamInvitationDigest(token)
	if req.InviteeUserID != nil {
		token, prefix = "", "direct"
	}
	delivery := "not_requested"
	if req.SendEmail && req.InviteType == "direct" && req.InviteeUserID == nil && req.InviteeEmail != "" {
		// Team locks alone cannot serialize an inviter's requests across teams.
		if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('team-mail:' || $1::bigint::text,0))`, uid); err != nil {
			return nil, err
		}
		err = tx.QueryRowContext(ctx, `SELECT CASE WHEN count(*)>=20 OR bool_or(lower(invitee_email)=lower($2)
 AND created_at>statement_timestamp()-interval '5 minutes') THEN 'limited' ELSE 'queued' END
 FROM team_invitations WHERE inviter_user_id=$1 AND delivery_status<>'not_requested'
 AND created_at>statement_timestamp()-interval '1 hour'`, uid, req.InviteeEmail).Scan(&delivery)
		if err != nil {
			return nil, err
		}
	}
	var id int64
	err = tx.QueryRowContext(ctx, `INSERT INTO team_invitations(team_id,inviter_user_id,invitee_user_id,invitee_email,invite_type,role,token_hash,token_prefix,max_uses,created_at,updated_at,expires_at,quota_limit,quota_period,allowed_group_ids,delivery_status)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,statement_timestamp(),statement_timestamp(),statement_timestamp()+$10*interval '1 hour',COALESCE($11::numeric,0),COALESCE($12,'lifetime'),COALESCE($13::bigint[],'{}'),$14) RETURNING id`,
		teamID, uid, req.InviteeUserID, req.InviteeEmail, req.InviteType, req.Role, digest, prefix, *req.MaxUses, *req.ExpiresInHours, req.Limit, req.QuotaPeriod, pq.Array(req.AllowedGroupIDs), delivery).Scan(&id)
	if err != nil {
		return nil, err
	}
	item, err := scanTeamInvitation(tx.QueryRowContext(ctx, invitationFields+` AND i.id=$1`, id))
	if err != nil {
		return nil, err
	}
	if err = writeTeamActivity(ctx, tx, teamID, uid, "invitation_created", 0, id, service.TeamEventDetails{Role: item.Role, Quota: &item.QuotaLimit, Period: item.QuotaPeriod, GroupIDs: &item.AllowedGroupIDs}); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return &service.TeamInvitationCreated{Invitation: item, Token: token}, nil
}

// A queued job can outlive the invitation or its issuer's permission.
func (r *teamRepository) CheckInvitationDelivery(ctx context.Context, id int64, address, digest string) error {
	var ok bool
	return r.db.QueryRowContext(ctx, `SELECT true`+invitationFrom+pendingInvite+` AND `+eligibleInviter+`
 AND i.id=$1 AND i.invitee_email=$2 AND i.token_hash=$3 AND i.invitee_user_id IS NULL
 AND i.invite_type='direct' AND i.max_uses=1 AND i.delivery_status='queued'
 AND i.created_at>statement_timestamp()-interval '5 minutes'
 AND EXISTS (SELECT 1 FROM settings WHERE key='teams_enabled' AND value='true')`, id, address, digest).Scan(&ok)
}

func (r *teamRepository) FinishInvitationDelivery(ctx context.Context, id int64, status string) error {
	var updated int64
	return r.db.QueryRowContext(ctx, `UPDATE team_invitations SET delivery_status=$2,updated_at=statement_timestamp()
 WHERE id=$1 AND delivery_status='queued' AND $2::text IN ('submitted','unavailable','failed') RETURNING id`, id, status).Scan(&updated)
}

func (r *teamRepository) ListInvitations(ctx context.Context, uid, teamID int64, page, size int) ([]service.TeamInvitation, int64, error) {
	tx, err := r.begin(ctx, uid)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = tx.Rollback() }()
	var rows *sql.Rows
	var total int64
	if teamID == 0 {
		rows, err = tx.QueryContext(ctx, invitationFields+` AND `+directRecipient+pendingInvite+` AND `+eligibleInviter+` AND NOT `+priorDeparture+` AND NOT `+existingMembership+` AND NOT `+previouslyAccepted+` ORDER BY i.id DESC`, uid)
	} else {
		if err = lockTeamManagerPage(ctx, tx, uid, teamID, page, size); err != nil {
			return nil, 0, err
		}
		query := invitationFields + ` AND i.team_id=$1`
		if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM (`+query+`) invites`, teamID).Scan(&total); err != nil {
			return nil, 0, err
		}
		rows, err = tx.QueryContext(ctx, query+` ORDER BY i.id DESC LIMIT $2 OFFSET $3`, teamID, size, (page-1)*size)
	}
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	items := []service.TeamInvitation{}
	for rows.Next() {
		item, err := scanTeamInvitation(rows)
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
	tx, err := r.begin(ctx, uid)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	query := `UPDATE team_invitations i SET status=$3,updated_at=statement_timestamp() WHERE i.id=$2` + pendingInvite
	action := "invitation_revoked"
	if teamID == 0 {
		action = "invitation_declined"
		err = tx.QueryRowContext(ctx, query+` AND `+directRecipient+` AND EXISTS(SELECT 1 FROM teams WHERE id=i.team_id AND subsite_id IS NULL AND deleted_at IS NULL) RETURNING i.team_id`, uid, id, "declined").Scan(&teamID)
	} else {
		role, lockErr := lockTeamManager(ctx, tx, uid, teamID)
		if lockErr != nil {
			return lockErr
		}
		err = tx.QueryRowContext(ctx, query+` AND i.team_id=$1 AND ($4 OR i.role='member') RETURNING i.team_id`, teamID, id, "revoked", role == "owner").Scan(&teamID)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrTeamInvitationInvalid
	}
	if err != nil {
		return err
	}
	if err = writeTeamActivity(ctx, tx, teamID, uid, action, 0, id, service.TeamEventDetails{}); err != nil {
		return err
	}
	return tx.Commit()
}

func (r *teamRepository) PreviewInvitation(ctx context.Context, viewerID int64, token string) (*service.TeamInvitationPreview, error) {
	digest, err := parseInvitationToken(token)
	if err != nil {
		return nil, err
	}
	var tx *sql.Tx
	if viewerID == 0 {
		tx, err = r.beginTeamsEnabled(ctx)
	} else {
		tx, err = r.begin(ctx, viewerID)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var p service.TeamInvitationPreview
	err = tx.QueryRowContext(ctx, `SELECT t.id,t.name,t.description,t.status,i.role,i.invite_type,COALESCE(u.username,''),i.expires_at,
 `+existingMembership+`, CASE
 WHEN t.status<>'active' THEN 'TEAM_DISABLED'
 WHEN i.status<>'pending' THEN 'INVITATION_'||upper(i.status)
 WHEN i.expires_at<=statement_timestamp() THEN 'INVITATION_EXPIRED'
 WHEN i.used_count>=i.max_uses THEN 'INVITATION_MAX_USES_REACHED'
 WHEN NOT (`+eligibleInviter+`) OR `+priorDeparture+` OR (`+previouslyAccepted+` AND NOT `+existingMembership+`) THEN 'INVITATION_REVOKED'
 WHEN $1>0 AND i.invite_type='direct' AND NOT (`+directRecipient+`) THEN 'TEAM_INVITATION_WRONG_TARGET'
 WHEN `+activeTeamMemberCount+`>=t.max_members THEN 'TEAM_MEMBER_LIMIT_REACHED'
 ELSE '' END`+invitationFrom+` AND i.token_hash=$2 AND `+tokenInvitation, viewerID, digest).Scan(
		&p.TeamID, &p.TeamName, &p.TeamDescription, &p.TeamStatus, &p.Role, &p.InviteType, &p.InviterName, &p.ExpiresAt, &p.AlreadyMember, &p.InvalidReason)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrTeamInvitationInvalid
	}
	if err != nil {
		return nil, err
	}
	p.Valid = p.InvalidReason == ""
	return &p, nil
}

func (r *teamRepository) AcceptInvitation(ctx context.Context, uid int64, claim service.TeamInvitationClaim) (*service.TeamMember, error) {
	// Numeric IDs never claim bearer invitations. An account's recorded email
	// alone is not proof of mailbox ownership, so email invites need both.
	match := `i.id=$2 AND i.invitee_user_id=$1 AND i.invite_type='direct' AND i.max_uses=1 AND i.invitee_email=''`
	var arg any = claim.ID
	if claim.ID == 0 {
		digest, err := parseInvitationToken(claim.Token)
		if err != nil {
			return nil, err
		}
		match = `i.token_hash=$2 AND ` + tokenInvitation + ` AND (i.invite_type='link' OR (` + directRecipient + `))`
		arg = digest
	} else if claim.ID < 0 || claim.Token != "" {
		return nil, service.ErrTeamInvitationInvalid
	}
	tx, err := r.begin(ctx, uid)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	// Acquire the team lock before locking the invitation. Re-read both
	// membership and capacity after any previous acceptance has committed.
	var teamID int64
	var capacity int
	err = tx.QueryRowContext(ctx, `SELECT t.id,t.max_members FROM teams t JOIN team_invitations i ON t.id=i.team_id WHERE `+match+` AND t.status='active' AND t.subsite_id IS NULL AND t.deleted_at IS NULL FOR NO KEY UPDATE OF t`, uid, arg).Scan(&teamID, &capacity)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrTeamInvitationInvalid
	}
	if err != nil {
		return nil, err
	}
	var id int64
	var groups []int64
	var count int
	var exists bool
	err = tx.QueryRowContext(ctx, `SELECT i.id,i.allowed_group_ids,`+activeTeamMemberCount+`,`+existingMembership+invitationFrom+
		` AND `+match+` AND t.id=$3`+pendingInvite+` AND `+eligibleInviter+` AND NOT `+priorDeparture+` FOR UPDATE OF i FOR SHARE OF u`, uid, arg, teamID).Scan(&id, pq.Array(&groups), &count, &exists)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrTeamInvitationInvalid
	}
	if err != nil {
		return nil, err
	}
	if exists {
		return nil, service.ErrTeamInviteConflict
	}
	if count >= capacity {
		return nil, service.ErrTeamMemberLimitReached
	}
	if err = validateTeamGroupList(ctx, tx, groups); err != nil {
		return nil, err
	}
	// Keep the exact NUMERIC value and record each recipient, including shared links.
	// A conflict with an earlier acceptance rolls the membership insert back.
	var memberID int64
	err = tx.QueryRowContext(ctx, `WITH joined AS (
 INSERT INTO team_members(team_id,user_id,role,invited_by,quota_limit,quota_period,allowed_group_ids)
 SELECT team_id,$2,role,inviter_user_id,quota_limit,quota_period,allowed_group_ids FROM team_invitations WHERE id=$1
 RETURNING id)
 INSERT INTO team_invitation_acceptances(invitation_id,user_id,member_id,accepted_at)
 SELECT $1,$2,id,statement_timestamp() FROM joined ON CONFLICT (invitation_id,user_id) DO NOTHING RETURNING member_id`, id, uid).Scan(&memberID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrTeamInvitationInvalid
	}
	if err != nil {
		return nil, err
	}
	err = tx.QueryRowContext(ctx, `UPDATE team_invitations i SET status=CASE WHEN used_count+1=max_uses THEN 'accepted' ELSE 'pending' END,
 accepted_by=$2,accepted_at=statement_timestamp(),used_count=used_count+1,updated_at=statement_timestamp() WHERE id=$1`+pendingInvite+` RETURNING id`, id, uid).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrTeamInvitationInvalid
	}
	if err != nil {
		return nil, err
	}
	// A link and one or more direct invitations can target the same person.
	// Retire unused direct invitations before releasing the team lock, so an
	// old invitation cannot block a fresh invitation after departure.
	if _, err = tx.ExecContext(ctx, `UPDATE team_invitations i SET status='revoked',updated_at=statement_timestamp()
 WHERE i.team_id=$2 AND `+directRecipient+pendingInvite, uid, teamID); err != nil {
		return nil, err
	}
	m, err := scanTeamMember(tx.QueryRowContext(ctx, teamMemberFields+` AND m.user_id=$1 AND m.id=$3`, uid, teamID, memberID))
	if err != nil {
		return nil, err
	}
	if err = writeTeamActivity(ctx, tx, teamID, uid, "invitation_accepted", uid, id, service.TeamEventDetails{Role: m.Role, Quota: m.QuotaLimit, Period: m.QuotaPeriod, GroupIDs: &groups}); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return m, nil
}
