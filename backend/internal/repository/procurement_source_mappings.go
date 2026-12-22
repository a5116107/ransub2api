package repository

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

func procurementSourceMappingAccess(ctx context.Context) error {
	if _, scoped := service.ObserverGroupIDs(ctx); scoped || adminaccess.FromContext(ctx) != nil {
		return service.ErrObserverScope
	}
	return nil
}

func (r *channelRepository) ReviewProcurementRegistration(ctx context.Context, platform string, accountID, groupID int64) (*service.ProcurementRegistration, error) {
	if err := procurementSourceMappingAccess(ctx); err != nil {
		return nil, err
	}
	if !domain.IsConcretePlatform(platform) || accountID < 1 || accountID > domain.MaxProcurementPolicyRevision || groupID < 1 || groupID > domain.MaxProcurementPolicyRevision {
		return nil, service.ErrProcurementSourceMappingInvalid
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	route, err := accountRouteFingerprint(ctx, tx, accountID, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrProcurementSourceMappingInvalid
	}
	if err != nil {
		return nil, err
	}
	out, err := reviewSourceBinding(ctx, tx, platform, accountID, groupID, route)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

// Adding an account can make it immediately routable, independently of the
// supplier declaration. Protect configured and dormant grants as well as live
// sales. Existing memberships are declarations only; never rewrite them.
func reviewSourceBinding(ctx context.Context, tx *sql.Tx, platform string, accountID, groupID int64, route [32]byte) (*service.ProcurementRegistration, error) {
	out := &service.ProcurementRegistration{AccountID: accountID, LocalGroupID: groupID, Platform: platform}
	account := service.Account{ID: accountID, Platform: platform}
	group := service.Group{ID: groupID, Platform: platform}
	var member sql.NullTime
	var configured bool
	err := tx.QueryRowContext(ctx, `SELECT a.name,g.name,a.type,a.updated_at,g.updated_at,g.status,g.require_oauth_only,ag.created_at,COALESCE(m.id,0),
  (g.profit_control_enabled OR g.procurement_policy IS NOT NULL OR g.procurement_management IS NOT NULL OR g.subscription_type='subscription')
  FROM accounts a JOIN groups g ON g.id=$2
  LEFT JOIN account_groups ag ON ag.account_id=a.id AND ag.group_id=g.id
  LEFT JOIN procurement_supplier_group_accounts m ON m.account_id=a.id AND m.platform=a.platform
  WHERE a.id=$1 AND a.platform=$3 AND g.platform=$3 AND a.deleted_at IS NULL AND g.deleted_at IS NULL`, accountID, groupID, platform).Scan(&out.AccountName, &out.LocalGroupName, &account.Type, &account.UpdatedAt, &group.UpdatedAt, &group.Status, &group.RequireOAuthOnly, &member, &out.MappingID, &configured)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrProcurementSourceMappingInvalid
	}
	if err != nil {
		return nil, err
	}
	switch {
	case out.MappingID > 0:
		out.Action = "registered"
		return out, nil
	case member.Valid:
		out.Action = "declare"
	case !group.IsActive() || group.RequireOAuthOnly && !account.IsOAuth() || service.ValidateGatewayAccountGroup(&account, &group) != nil:
		out.Action = "restricted"
		return out, nil
	default:
		if !configured {
			err = tx.QueryRowContext(ctx, `SELECT
    EXISTS(SELECT FROM api_keys WHERE group_id=$1 AND deleted_at IS NULL)
    OR EXISTS(SELECT FROM api_key_groups b JOIN api_keys k ON k.id=b.api_key_id WHERE b.group_id=$1 AND k.deleted_at IS NULL)
    OR EXISTS(SELECT FROM user_subscriptions WHERE group_id=$1 AND deleted_at IS NULL)
    OR EXISTS(SELECT FROM user_allowed_groups WHERE group_id=$1)
    OR EXISTS(SELECT FROM user_group_rate_multipliers WHERE group_id=$1)
    OR EXISTS(SELECT FROM channel_groups WHERE group_id=$1)
    OR EXISTS(SELECT FROM groups p WHERE p.deleted_at IS NULL AND
       (p.fallback_group_id=$1 OR p.fallback_group_id_on_invalid_request=$1 OR
        p.procurement_policy->'source_group_ids' @> jsonb_build_array($1::bigint) OR
        p.procurement_management->'approved_source_group_ids' @> jsonb_build_array($1::bigint)))`, groupID).Scan(&configured)
			if err != nil {
				return nil, err
			}
		}
		if configured {
			out.Action = "sales"
			return out, nil
		}
		// A paused quality plan may still own an earlier removal. Registration is
		// not an approval to undo isolation or to discard the original record.
		states, err := tx.QueryContext(ctx, `SELECT s.state FROM scheduled_test_plans p JOIN account_quality_states s ON s.plan_id=p.id WHERE p.account_id=$1`, accountID)
		if err != nil {
			return nil, err
		}
		defer func() { _ = states.Close() }()
		for states.Next() {
			var raw []byte
			if err := states.Scan(&raw); err != nil {
				return nil, err
			}
			_, state, invalid := decodeProcurementRule(nil, raw)
			var rule service.ProcurementManagementRule
			classifyProcurementRule(groupID, &rule, false, nil, state, invalid)
			if state == nil || rule.SavedProductOwnership || rule.Risk == "unknown" {
				out.Action = "quality"
				return out, nil
			}
		}
		if err := errors.Join(states.Err(), states.Close()); err != nil {
			return nil, err
		}
		out.Action = "join"
		if current := service.MixedChannelPlatform(platform); current != "" {
			rows, err := tx.QueryContext(ctx, `SELECT DISTINCT a.platform FROM account_groups ag JOIN accounts a ON a.id=ag.account_id WHERE ag.group_id=$1 AND a.deleted_at IS NULL`, groupID)
			if err != nil {
				return nil, err
			}
			defer func() { _ = rows.Close() }()
			for rows.Next() {
				var name string
				if err := rows.Scan(&name); err != nil {
					return nil, err
				}
				if other := service.MixedChannelPlatform(name); other != "" && other != current {
					out.Mixed = true
				}
			}
			if err := rows.Err(); err != nil {
				return nil, err
			}
		}
	}
	// Bind consent to the displayed names even if a rename did not bump a
	// timestamp. v1 writers must not accept a review from the new lock protocol.
	version := fmt.Sprintf("registration/v2:%s:%d:%d:%s:%t:%d:%d:%d:%x:%q:%q", platform, accountID, groupID, out.Action, out.Mixed,
		account.UpdatedAt.UnixMicro(), group.UpdatedAt.UnixMicro(), member.Time.UnixMicro(), route, out.AccountName, out.LocalGroupName)
	out.VersionKey = fmt.Sprintf("%x", sha256.Sum256([]byte(version)))
	return out, nil
}

func (r *channelRepository) CreateProcurementSourceMapping(ctx context.Context, command domain.ProcurementSourceMappingCommand) (*service.ProcurementSourceMapping, error) {
	if err := procurementSourceMappingAccess(ctx); err != nil {
		return nil, err
	}
	if err := command.Validate(); err != nil {
		return nil, service.ErrProcurementSourceMappingInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	_, err = tx.ExecContext(ctx, `INSERT INTO procurement_supplier_sites(code,name) VALUES($1,$2) ON CONFLICT(code) DO NOTHING`, command.SiteCode, command.SiteName)
	if err != nil {
		return nil, err
	}
	var siteID int64
	var siteName string
	if err := tx.QueryRowContext(ctx, `SELECT id,name FROM procurement_supplier_sites WHERE code=$1 FOR UPDATE`, command.SiteCode).Scan(&siteID, &siteName); err != nil {
		return nil, err
	}
	if siteName != command.SiteName {
		return nil, service.ErrProcurementSourceMappingConflict
	}
	// Lock before the account, in the same order as manual binding writers.
	// FOR UPDATE serializes both FK grants and product JSON source references.
	if !command.JoinLocalGroup {
		if err := lockLiveGroups(ctx, tx, []int64{command.LocalGroupID}); err != nil {
			if errors.Is(err, service.ErrGroupNotFound) {
				return nil, service.ErrProcurementSourceMappingInvalid
			}
			return nil, err
		}
	} else {
		var id int64
		err = tx.QueryRowContext(ctx, `SELECT id FROM groups WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, command.LocalGroupID).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, service.ErrProcurementSourceMappingConflict
		}
		if err != nil {
			return nil, err
		}
	}
	// AccountRouteFingerprint takes the account/parent row locks once. Taking a
	// shared account lock first and upgrading it later deadlocks two suppliers
	// trying to claim the same account concurrently.
	routeFingerprint, err := accountRouteFingerprint(ctx, tx, command.AccountID, true)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrProcurementSourceMappingInvalid
	}
	if err != nil {
		return nil, err
	}
	if command.ExpectedRegistration != "" {
		review, err := reviewSourceBinding(ctx, tx, command.Platform, command.AccountID, command.LocalGroupID, routeFingerprint)
		if err != nil {
			return nil, err
		}
		if review.VersionKey != command.ExpectedRegistration || (review.Action == "join") != command.JoinLocalGroup || review.Mixed != command.ConfirmMixedChannelRisk {
			return nil, service.ErrProcurementSourceMappingConflict
		}
		if command.JoinLocalGroup {
			_, err = tx.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id,priority) SELECT $1,$2,count(*)+1 FROM account_groups WHERE account_id=$1`, command.AccountID, command.LocalGroupID)
			if isUniqueViolation(err) {
				return nil, service.ErrProcurementSourceMappingConflict
			}
			if err != nil {
				return nil, err
			}
			if err = enqueueSchedulerOutbox(ctx, tx, service.SchedulerOutboxEventAccountGroupsChanged, &command.AccountID, nil, buildSchedulerGroupPayload([]int64{command.LocalGroupID})); err != nil {
				return nil, err
			}
		}
	}
	var accountPlatform, groupPlatform string
	err = tx.QueryRowContext(ctx, `SELECT a.platform,g.platform
 FROM accounts a JOIN groups g ON g.id=$2 JOIN account_groups ag ON ag.account_id=a.id AND ag.group_id=g.id
 WHERE a.id=$1 AND a.deleted_at IS NULL AND g.deleted_at IS NULL
		FOR SHARE OF g,ag`, command.AccountID, command.LocalGroupID).Scan(&accountPlatform, &groupPlatform)
	if err == sql.ErrNoRows {
		return nil, service.ErrProcurementSourceMappingInvalid
	}
	if err != nil {
		return nil, err
	}
	if accountPlatform != command.Platform || groupPlatform != command.Platform {
		return nil, service.ErrProcurementSourceMappingInvalid
	}
	var groupID int64
	var externalName string
	var localGroupID int64
	err = tx.QueryRowContext(ctx, `SELECT id,external_group_name,local_group_id FROM procurement_supplier_groups
 WHERE site_id=$1 AND platform=$2 AND external_group_id=$3 FOR UPDATE`, siteID, command.Platform, command.ExternalGroupID).Scan(&groupID, &externalName, &localGroupID)
	switch err {
	case sql.ErrNoRows:
		err = tx.QueryRowContext(ctx, `INSERT INTO procurement_supplier_groups(site_id,platform,external_group_id,external_group_name,local_group_id)
 VALUES($1,$2,$3,$4,$5) RETURNING id`, siteID, command.Platform, command.ExternalGroupID, command.ExternalGroupName, command.LocalGroupID).Scan(&groupID)
	case nil:
		if externalName != command.ExternalGroupName || localGroupID != command.LocalGroupID {
			return nil, service.ErrProcurementSourceMappingConflict
		}
	default:
		return nil, err
	}
	if err != nil {
		if isUniqueViolation(err) {
			return nil, service.ErrProcurementSourceMappingConflict
		}
		return nil, err
	}
	enabled := true
	if command.Enabled != nil {
		enabled = *command.Enabled
	}
	var routeID int64
	err = tx.QueryRowContext(ctx, `INSERT INTO procurement_supplier_group_accounts(source_group_id,site_id,platform,account_id,route_fingerprint,enabled)
 VALUES($1,$2,$3,$4,$5,$6) RETURNING id`, groupID, siteID, command.Platform, command.AccountID, routeFingerprint[:], enabled).Scan(&routeID)
	if err != nil {
		if isUniqueViolation(err) {
			return nil, service.ErrProcurementSourceMappingConflict
		}
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE procurement_supplier_groups SET revision=revision+1,updated_at=CURRENT_TIMESTAMP WHERE id=$1`, groupID); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE procurement_supplier_sites SET revision=revision+1,updated_at=CURRENT_TIMESTAMP WHERE id=$1`, siteID); err != nil {
		return nil, err
	}
	out, err := readProcurementSourceMappingInTx(ctx, tx, routeID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *channelRepository) SetProcurementSourceMappingEnabled(ctx context.Context, id, expectedRevision int64, enabled, confirm bool) (*service.ProcurementSourceMapping, error) {
	if err := procurementSourceMappingAccess(ctx); err != nil {
		return nil, err
	}
	if !validProcurementMappingMutation(id, expectedRevision, confirm) {
		return nil, service.ErrProcurementSourceMappingInvalid
	}
	var out *service.ProcurementSourceMapping
	err := r.runInTx(ctx, func(tx *sql.Tx) error {
		if _, err := lockProcurementSourceMappingSite(ctx, tx, id); err != nil {
			return err
		}
		var groupID int64
		err := tx.QueryRowContext(ctx, `UPDATE procurement_supplier_group_accounts SET enabled=$3,revision=revision+1,updated_at=CURRENT_TIMESTAMP
 WHERE id=$1 AND revision=$2 RETURNING source_group_id`, id, expectedRevision, enabled).Scan(&groupID)
		if err == sql.ErrNoRows {
			var exists bool
			if checkErr := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM procurement_supplier_group_accounts WHERE id=$1)`, id).Scan(&exists); checkErr != nil {
				return checkErr
			}
			if exists {
				return service.ErrProcurementSourceMappingConflict
			}
			return service.ErrProcurementSourceMappingNotFound
		}
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE procurement_supplier_groups SET revision=revision+1,updated_at=CURRENT_TIMESTAMP WHERE id=$1`, groupID)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE procurement_supplier_sites SET revision=revision+1,updated_at=CURRENT_TIMESTAMP WHERE id=(SELECT site_id FROM procurement_supplier_groups WHERE id=$1)`, groupID)
		if err != nil {
			return err
		}
		out, err = readProcurementSourceMappingInTx(ctx, tx, id)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (r *channelRepository) DeleteProcurementSourceMapping(ctx context.Context, id, expectedRevision int64, confirm bool) error {
	if err := procurementSourceMappingAccess(ctx); err != nil {
		return err
	}
	if !validProcurementMappingMutation(id, expectedRevision, confirm) {
		return service.ErrProcurementSourceMappingInvalid
	}
	return r.runInTx(ctx, func(tx *sql.Tx) error {
		if _, err := lockProcurementSourceMappingSite(ctx, tx, id); err != nil {
			return err
		}
		var groupID int64
		err := tx.QueryRowContext(ctx, `DELETE FROM procurement_supplier_group_accounts WHERE id=$1 AND revision=$2 RETURNING source_group_id`, id, expectedRevision).Scan(&groupID)
		if err == sql.ErrNoRows {
			var exists bool
			if checkErr := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM procurement_supplier_group_accounts WHERE id=$1)`, id).Scan(&exists); checkErr != nil {
				return checkErr
			}
			if exists {
				return service.ErrProcurementSourceMappingConflict
			}
			return service.ErrProcurementSourceMappingNotFound
		}
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE procurement_supplier_groups SET revision=revision+1,updated_at=CURRENT_TIMESTAMP WHERE id=$1`, groupID)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE procurement_supplier_sites SET revision=revision+1,updated_at=CURRENT_TIMESTAMP WHERE id=(SELECT site_id FROM procurement_supplier_groups WHERE id=$1)`, groupID)
		return err
	})
}

func (r *channelRepository) SetProcurementSourceGroupEnabled(ctx context.Context, id, expectedRevision int64, enabled, confirm bool) (*service.ProcurementSourceGroupState, error) {
	if err := procurementSourceMappingAccess(ctx); err != nil {
		return nil, err
	}
	if !validProcurementMappingMutation(id, expectedRevision, confirm) {
		return nil, service.ErrProcurementSourceMappingInvalid
	}
	state := &service.ProcurementSourceGroupState{ID: id}
	err := r.runInTx(ctx, func(tx *sql.Tx) error {
		if _, err := lockProcurementSourceGroupSite(ctx, tx, id); err != nil {
			return err
		}
		var siteID int64
		err := tx.QueryRowContext(ctx, `UPDATE procurement_supplier_groups SET enabled=$3,revision=revision+1,updated_at=CURRENT_TIMESTAMP
 WHERE id=$1 AND revision=$2 RETURNING site_id,enabled,revision`, id, expectedRevision, enabled).Scan(&siteID, &state.Enabled, &state.Revision)
		if err == sql.ErrNoRows {
			var exists bool
			if checkErr := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM procurement_supplier_groups WHERE id=$1)`, id).Scan(&exists); checkErr != nil {
				return checkErr
			}
			if exists {
				return service.ErrProcurementSourceMappingConflict
			}
			return service.ErrProcurementSourceMappingNotFound
		}
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE procurement_supplier_sites SET revision=revision+1,updated_at=CURRENT_TIMESTAMP WHERE id=$1`, siteID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return state, nil
}

func (r *channelRepository) RenameProcurementSourceSite(ctx context.Context, id int64, command domain.ProcurementSupplierSiteRenameCommand) (*service.ProcurementSourceSiteState, error) {
	if err := procurementSourceMappingAccess(ctx); err != nil {
		return nil, err
	}
	if id < 1 || id > domain.MaxProcurementPolicyRevision || command.Validate() != nil {
		return nil, service.ErrProcurementSourceMappingInvalid
	}
	state := &service.ProcurementSourceSiteState{ID: id}
	err := r.runInTx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `UPDATE procurement_supplier_sites SET name=$3,revision=revision+1,updated_at=CURRENT_TIMESTAMP
 WHERE id=$1 AND revision=$2 RETURNING code,name,revision`, id, command.ExpectedRevision, command.Name).Scan(&state.Code, &state.Name, &state.Revision)
		if err == sql.ErrNoRows {
			var exists bool
			if checkErr := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM procurement_supplier_sites WHERE id=$1)`, id).Scan(&exists); checkErr != nil {
				return checkErr
			}
			if exists {
				return service.ErrProcurementSourceMappingConflict
			}
			return service.ErrProcurementSourceMappingNotFound
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return state, nil
}

func (r *channelRepository) DeleteProcurementSourceSite(ctx context.Context, id, expectedRevision int64, confirm bool) error {
	if err := procurementSourceMappingAccess(ctx); err != nil {
		return err
	}
	if !validProcurementMappingMutation(id, expectedRevision, confirm) {
		return service.ErrProcurementSourceMappingInvalid
	}
	return r.runInTx(ctx, func(tx *sql.Tx) error {
		var revision int64
		if err := tx.QueryRowContext(ctx, `SELECT revision FROM procurement_supplier_sites WHERE id=$1 FOR UPDATE`, id).Scan(&revision); err != nil {
			if err == sql.ErrNoRows {
				return service.ErrProcurementSourceMappingNotFound
			}
			return err
		}
		if revision != expectedRevision {
			return service.ErrProcurementSourceMappingConflict
		}
		var mappingCount int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM procurement_supplier_groups WHERE site_id=$1`, id).Scan(&mappingCount); err != nil {
			return err
		}
		if mappingCount != 0 {
			return service.ErrProcurementSourceMappingConflict
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM procurement_supplier_sites WHERE id=$1 AND revision=$2`, id, revision)
		return err
	})
}

func (r *channelRepository) DeleteProcurementSourceGroup(ctx context.Context, id, expectedRevision int64, confirm bool) error {
	if err := procurementSourceMappingAccess(ctx); err != nil {
		return err
	}
	if !validProcurementMappingMutation(id, expectedRevision, confirm) {
		return service.ErrProcurementSourceMappingInvalid
	}
	return r.runInTx(ctx, func(tx *sql.Tx) error {
		if _, err := lockProcurementSourceGroupSite(ctx, tx, id); err != nil {
			return err
		}
		var siteID int64
		var mappingCount int
		err := tx.QueryRowContext(ctx, `SELECT site_id,(SELECT count(*) FROM procurement_supplier_group_accounts WHERE source_group_id=procurement_supplier_groups.id)
 FROM procurement_supplier_groups WHERE id=$1 AND revision=$2 FOR UPDATE`, id, expectedRevision).Scan(&siteID, &mappingCount)
		if err == sql.ErrNoRows {
			var exists bool
			if checkErr := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM procurement_supplier_groups WHERE id=$1)`, id).Scan(&exists); checkErr != nil {
				return checkErr
			}
			if exists {
				return service.ErrProcurementSourceMappingConflict
			}
			return service.ErrProcurementSourceMappingNotFound
		}
		if err != nil {
			return err
		}
		if mappingCount != 0 {
			return service.ErrProcurementSourceMappingConflict
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM procurement_supplier_groups WHERE id=$1 AND revision=$2`, id, expectedRevision); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE procurement_supplier_sites SET revision=revision+1,updated_at=CURRENT_TIMESTAMP WHERE id=$1`, siteID)
		return err
	})
}

func validProcurementMappingMutation(id, revision int64, confirm bool) bool {
	return id > 0 && id <= domain.MaxProcurementPolicyRevision && revision > 0 && revision < domain.MaxProcurementPolicyRevision && confirm
}

// Every registry writer takes the site lock before any child row. Reading the
// parent in a join locks only s: child rows are rechecked by the CAS statement
// after waiting, so a concurrent deletion cannot resurrect a stale relation.
func lockProcurementSourceMappingSite(ctx context.Context, tx *sql.Tx, id int64) (int64, error) {
	var siteID int64
	err := tx.QueryRowContext(ctx, `SELECT s.id FROM procurement_supplier_sites s
 JOIN procurement_supplier_group_accounts m ON m.site_id=s.id WHERE m.id=$1 FOR UPDATE OF s`, id).Scan(&siteID)
	if err == sql.ErrNoRows {
		err = service.ErrProcurementSourceMappingNotFound
	}
	return siteID, err
}

func lockProcurementSourceGroupSite(ctx context.Context, tx *sql.Tx, id int64) (int64, error) {
	var siteID int64
	err := tx.QueryRowContext(ctx, `SELECT s.id FROM procurement_supplier_sites s
 JOIN procurement_supplier_groups g ON g.site_id=s.id WHERE g.id=$1 FOR UPDATE OF s`, id).Scan(&siteID)
	if err == sql.ErrNoRows {
		err = service.ErrProcurementSourceMappingNotFound
	}
	return siteID, err
}
