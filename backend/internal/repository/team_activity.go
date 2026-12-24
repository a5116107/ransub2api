package repository

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func writeTeamActivity(ctx context.Context, tx *sql.Tx, team, actor int64, action string, target, object int64, details service.TeamEventDetails) error {
	data, err := json.Marshal(details)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO team_activity(team_id,actor_user_id,action,target_user_id,object_id,details)
		VALUES($1,$2,$3,NULLIF($4::bigint,0),NULLIF($5::bigint,0),$6::jsonb)`, team, actor, action, target, object, string(data))
	return err
}

func (r *teamRepository) ReadTeamAttention(ctx context.Context, user, team int64) (*service.TeamAttention, error) {
	tx, err := r.begin(ctx, user)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = lockTeamManager(ctx, tx, user, team); err != nil {
		return nil, err
	}
	res := &service.TeamAttention{NearLimit: []service.TeamAttentionMember{}}
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM team_invitations WHERE team_id=$1
		AND status='pending' AND expires_at>now() AND used_count<max_uses`, team).Scan(&res.PendingInvitations); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT m.user_id,COALESCE(u.username,''),team_quota_used(m.quota_period,m.quota_month_start,m.quota_used),m.quota_limit
		FROM team_members m JOIN users u ON u.id=m.user_id AND u.deleted_at IS NULL AND u.status='active' AND u.subsite_id IS NULL
		WHERE m.team_id=$1 AND m.status='active' AND m.deleted_at IS NULL AND m.quota_limit>0
		  AND team_quota_used(m.quota_period,m.quota_month_start,m.quota_used)>=m.quota_limit*0.8
		ORDER BY team_quota_used(m.quota_period,m.quota_month_start,m.quota_used)/NULLIF(m.quota_limit,0) DESC,m.id LIMIT 5`, team)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var item service.TeamAttentionMember
		if err = rows.Scan(&item.UserID, &item.Username, &item.Used, &item.Limit); err != nil {
			return nil, err
		}
		res.NearLimit = append(res.NearLimit, item)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	return res, tx.Commit()
}

func (r *teamRepository) ReadTeamActivity(ctx context.Context, user, team int64, page, size int) ([]service.TeamActivity, int64, error) {
	tx, err := r.begin(ctx, user)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if err = lockTeamManagerPage(ctx, tx, user, team, page, size); err != nil {
		return nil, 0, err
	}
	var total int64
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM team_activity WHERE team_id=$1", team).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT e.id,e.actor_user_id,COALESCE(a.username,''),e.action,e.target_user_id,COALESCE(t.username,''),e.object_id,e.details,e.created_at
		FROM team_activity e LEFT JOIN users a ON a.id=e.actor_user_id AND a.deleted_at IS NULL AND a.subsite_id IS NULL
		LEFT JOIN users t ON t.id=e.target_user_id AND t.deleted_at IS NULL AND t.subsite_id IS NULL
		WHERE e.team_id=$1 ORDER BY e.id DESC LIMIT $2 OFFSET $3`, team, size, (page-1)*size)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	events := make([]service.TeamActivity, 0)
	for rows.Next() {
		var item service.TeamActivity
		var details []byte
		if err = rows.Scan(&item.ID, &item.ActorID, &item.ActorName, &item.Action, &item.TargetID, &item.TargetName, &item.ObjectID, &details, &item.CreatedAt); err != nil {
			return nil, 0, err
		}
		if err = json.Unmarshal(details, &item.Details); err != nil {
			return nil, 0, err
		}
		events = append(events, item)
	}
	if err = rows.Err(); err != nil {
		return nil, 0, err
	}
	return events, total, tx.Commit()
}
