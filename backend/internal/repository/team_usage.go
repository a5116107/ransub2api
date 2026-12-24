package repository

import (
	"context"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// Daily buckets are written in UTC. The end day is inclusive.
func teamUsageWindow(start, end string) (string, string, error) {
	date := func(value string, fallback time.Time) (time.Time, error) {
		if value = strings.TrimSpace(value); value == "" {
			return fallback, nil
		}
		return time.Parse(time.DateOnly, value)
	}
	last, err := date(end, time.Now().UTC().Truncate(24*time.Hour))
	if err != nil {
		return "", "", service.ErrTeamInvalidInput
	}
	first, err := date(start, last.AddDate(0, 0, -29))
	if err != nil || first.Year() < 1 || first.After(last) || last.Sub(first) >= 366*24*time.Hour {
		return "", "", service.ErrTeamInvalidInput
	}
	return first.Format(time.DateOnly), last.Format(time.DateOnly), nil
}

func (r *teamRepository) GetTeamUsageSummary(ctx context.Context, uid, teamID int64, start, end string) (*service.TeamUsageSummary, error) {
	start, end, err := teamUsageWindow(start, end)
	if err != nil {
		return nil, err
	}
	tx, err := r.begin(ctx, uid)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	// Access, member rows and the grand total share one snapshot. Group before
	// joining current profiles so rejoining cannot multiply historical usage.
	rows, err := tx.QueryContext(ctx, `WITH access AS (
 SELECT t.id, a.role FROM teams t JOIN team_members a ON a.team_id=t.id AND a.user_id=$1
 WHERE t.id=$2 AND t.deleted_at IS NULL AND t.subsite_id IS NULL AND a.deleted_at IS NULL AND a.status='active'
 AND (a.role IN ('member','admin') OR (a.role='owner' AND t.owner_user_id=a.user_id))
 ), usage AS (
 SELECT d.user_id, sum(d.requests) AS requests, sum(d.input_tokens) AS inputs, sum(d.output_tokens) AS outputs,
 sum(d.cache_tokens) AS cached, sum(d.total_cost) AS total, sum(d.actual_cost) AS actual
 FROM access a JOIN team_usage_daily d ON d.team_id=a.id AND (a.role<>'member' OR d.user_id=$1)
 WHERE d.bucket_date BETWEEN $3::date AND $4::date
 GROUP BY GROUPING SETS ((d.user_id),())
 ) SELECT d.user_id,COALESCE(u.username,''),COALESCE(u.email,''),COALESCE(m.role,'removed'),COALESCE(m.status,'removed'),
 COALESCE(d.requests,0),COALESCE(d.inputs,0),COALESCE(d.outputs,0),COALESCE(d.cached,0),COALESCE(d.total,0)::text,COALESCE(d.actual,0)::text
 FROM access a CROSS JOIN usage d
 LEFT JOIN team_members m ON m.team_id=a.id AND m.user_id=d.user_id AND m.deleted_at IS NULL
 LEFT JOIN users u ON u.id=m.user_id AND u.deleted_at IS NULL AND u.subsite_id IS NULL
 ORDER BY d.actual DESC,d.requests DESC,d.user_id`, uid, teamID, start, end)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	summary := &service.TeamUsageSummary{TeamID: teamID, StartDate: start, EndDate: end, Members: []service.TeamMemberUsageItem{}}
	var authorized bool
	for rows.Next() {
		var id *int64
		var m service.TeamMemberUsageItem
		if err := rows.Scan(&id, &m.Username, &m.Email, &m.Role, &m.Status, &m.Requests, &m.InputTokens, &m.OutputTokens, &m.CacheTokens, &m.TotalCost, &m.ActualCost); err != nil {
			return nil, err
		}
		if id == nil {
			authorized = true
			summary.TeamUsageTotals = m.TeamUsageTotals
			continue
		}
		m.UserID = *id
		summary.Members = append(summary.Members, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if !authorized {
		return nil, service.ErrTeamNotFound
	}
	return summary, nil
}
