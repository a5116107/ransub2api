package repository

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

const sourceMappingColumns = `COALESCE(m.id,0),s.id,s.code,s.name,s.revision,g.id,g.platform,g.external_group_id,g.external_group_name,
 g.local_group_id,lg.platform,lg.name,lg.status,lg.deleted_at IS NOT NULL,g.enabled,g.revision,
 COALESCE(a.id,0),COALESCE(a.name,''),COALESCE(a.status,''),COALESCE(a.deleted_at IS NOT NULL,false),COALESCE(a.platform,''),
 ag.account_id IS NOT NULL,COALESCE(m.enabled,false),COALESCE(m.revision,0),COALESCE(m.updated_at,g.updated_at),m.route_fingerprint,
 COALESCE(a.type,''),COALESCE(a.credentials,'{}'::jsonb),a.proxy_id,COALESCE(a.extra->'upstream_billing_probe','null'::jsonb),
 COALESCE(nb.authorization_id,0),COALESCE(np.site_url,''),COALESCE(np.upstream_user_id,0),COALESCE(np.revision,0),
 COALESCE(nb.upstream_token_id,0),COALESCE(nb.account_fingerprint,''),COALESCE(nb.token_group,'')`

const sourceRegistrationFrom = ` FROM procurement_supplier_groups g
 JOIN procurement_supplier_sites s ON s.id=g.site_id
 JOIN groups lg ON lg.id=g.local_group_id
 LEFT JOIN procurement_supplier_group_accounts m ON m.source_group_id=g.id
 LEFT JOIN accounts a ON a.id=m.account_id
 LEFT JOIN account_groups ag ON ag.account_id=a.id AND ag.group_id=g.local_group_id`

const sourceMappingFrom = sourceRegistrationFrom + `
 LEFT JOIN new_api_account_bindings nb ON nb.account_id=a.id
 LEFT JOIN new_api_site_authorizations np ON np.id=nb.authorization_id`

const sourceMappingFilter = `($1='' OR s.code ILIKE '%'||$1||'%' OR s.name ILIKE '%'||$1||'%' OR g.external_group_id ILIKE '%'||$1||'%' OR g.external_group_name ILIKE '%'||$1||'%' OR a.name ILIKE '%'||$1||'%' OR lg.name ILIKE '%'||$1||'%') AND ($2='' OR g.platform=$2) AND ($3::bigint=0 OR g.local_group_id=$3)`

const sourceMappingOrder = ` ORDER BY s.code,s.id,g.platform,g.external_group_id,g.id,COALESCE(a.id,0)`

// Read only the named accounts and their current-platform declarations. This
// screen does not need secrets, route fingerprints, model evidence or prices.
func (r *channelRepository) ListProcurementClaims(ctx context.Context, ids []int64) ([]service.ProcurementClaimAccount, error) {
	if err := procurementSourceMappingAccess(ctx); err != nil {
		return nil, err
	}
	if !service.ValidSupplySelection(ids) {
		return nil, service.ErrProcurementSourceMappingInvalid
	}
	rows, err := r.db.QueryContext(ctx, `SELECT chosen.id,COALESCE(a.name,''),COALESCE(a.platform,''),COALESCE(a.type,''),
 COALESCE(m.id,0),COALESCE(s.code,''),COALESCE(s.name,''),COALESCE(g.external_group_id,'')
 FROM unnest($1::bigint[]) WITH ORDINALITY AS chosen(id,pos)
 LEFT JOIN accounts a ON a.id=chosen.id AND a.deleted_at IS NULL
 LEFT JOIN procurement_supplier_group_accounts m ON m.account_id=a.id AND m.platform=a.platform
 LEFT JOIN procurement_supplier_groups g ON g.id=m.source_group_id
 LEFT JOIN procurement_supplier_sites s ON s.id=g.site_id ORDER BY chosen.pos`, pq.Array(ids))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	items := make([]service.ProcurementClaimAccount, 0, len(ids))
	for rows.Next() {
		var item service.ProcurementClaimAccount
		var accountType string
		if err := rows.Scan(&item.AccountID, &item.Name, &item.Platform, &accountType, &item.MappingID, &item.SiteCode, &item.SiteName, &item.ExternalGroupID); err != nil {
			return nil, err
		}
		if item.Platform != "" {
			supported := service.IsUpstreamBillingProbeIdentity(item.Platform, accountType)
			item.CatalogSupported = &supported
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

type sourceMappingRow struct {
	item    service.ProcurementSourceMapping
	route   []byte
	account *service.Account
	binding *service.NewAPIAccountBinding
}

func scanProcurementSourceMapping(row interface{ Scan(...any) error }) (sourceMappingRow, error) {
	var out sourceMappingRow
	item := &out.item
	account, binding := &service.Account{}, &service.NewAPIAccountBinding{}
	var credentials, snapshot []byte
	err := row.Scan(&item.ID, &item.SourceSiteID, &item.SiteCode, &item.SiteName, &item.SiteRevision,
		&item.SourceGroupID, &item.Platform, &item.ExternalGroupID, &item.ExternalGroupName,
		&item.LocalGroupID, &item.LocalGroupPlatform, &item.LocalGroupName, &item.LocalGroupStatus, &item.LocalGroupDeleted,
		&item.SourceGroupEnabled, &item.SourceGroupRevision, &item.AccountID, &item.AccountName, &item.AccountStatus, &item.AccountDeleted, &item.AccountPlatform,
		&item.InLocalGroup, &item.Enabled, &item.Revision, &item.UpdatedAt, &out.route,
		&account.Type, &credentials, &account.ProxyID, &snapshot,
		&binding.Profile.ID, &binding.Profile.SiteURL, &binding.Profile.UserID, &binding.Profile.Revision,
		&binding.TokenID, &binding.Fingerprint, &binding.Group)
	if errors.Is(err, sql.ErrNoRows) {
		err = service.ErrProcurementSourceMappingNotFound
	}
	if err != nil {
		return out, err
	}
	if item.AccountID > 0 {
		account.ID, account.Platform = item.AccountID, item.AccountPlatform
		if err := json.Unmarshal(credentials, &account.Credentials); err != nil {
			return out, err
		}
		account.Extra = map[string]any{service.UpstreamBillingProbeExtraKey: json.RawMessage(snapshot)}
		out.account = account
	}
	if binding.Profile.ID > 0 {
		binding.AccountID = item.AccountID
		out.binding = binding
	}
	return out, err
}

func (row *sourceMappingRow) matchRoute(fingerprint [32]byte) {
	row.item.RouteIdentity = "current"
	if !bytes.Equal(fingerprint[:], row.route) {
		row.item.RouteIdentity = "changed"
	}
}

func checkSourceRoute(ctx context.Context, tx *sql.Tx, row *sourceMappingRow) error {
	item := &row.item
	item.RouteIdentity = "unknown"
	if item.AccountID > 0 && !item.AccountDeleted {
		fingerprint, err := accountRouteFingerprint(ctx, tx, item.AccountID, false)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil {
			row.matchRoute(fingerprint)
		}
	}
	return nil
}

func assessProcurementSourceMapping(ctx context.Context, tx *sql.Tx, row *sourceMappingRow, at time.Time) error {
	if err := checkSourceRoute(ctx, tx, row); err != nil {
		return err
	}
	item := &row.item
	classifyProcurementSourceMapping(item)
	item.Evidence = service.BuildProcurementSourceEvidence(item, row.account, row.binding, at)
	return nil
}

func (r *channelRepository) ListProcurementSourceMappings(ctx context.Context, search, platform string, page, size int, localGroupID int64, views ...service.ProcurementSiteView) (*service.ProcurementSourceMappingPage, error) {
	if err := procurementSourceMappingAccess(ctx); err != nil {
		return nil, err
	}
	if len(views) > 1 || len(views) > 0 && localGroupID != 0 || localGroupID < 0 || page < 1 || page > 1_000_000 || size < 1 || size > 100 || len(search) > 200 || platform != "" && !domain.IsConcretePlatform(platform) {
		return nil, service.ErrProcurementSourceMappingInvalid
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	out := &service.ProcurementSourceMappingPage{Version: 1, Items: []service.ProcurementSourceMapping{}, Page: page, PageSize: size, LocalGroupID: localGroupID}
	var rows *sql.Rows
	var keys []int64
	if len(views) == 1 {
		keys, err = readProcurementSites(ctx, tx, search, platform, views[0], out)
		if err != nil {
			return nil, err
		}
		if len(keys) == 0 {
			if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&out.ObservedAt); err != nil {
				return nil, err
			}
			return out, tx.Commit()
		}
		// An empty group is represented by its negative group ID, never by a
		// shared zero mapping ID that could select every unassigned group.
		rows, err = tx.QueryContext(ctx, `SELECT `+sourceMappingColumns+sourceMappingFrom+` WHERE s.id=$1 AND COALESCE(m.id,-g.id)=ANY($2::bigint[])`+sourceMappingOrder, views[0].SiteID, pq.Array(keys))
	} else {
		if err := tx.QueryRowContext(ctx, `SELECT count(*)`+sourceMappingFrom+` WHERE `+sourceMappingFilter, search, platform, localGroupID).Scan(&out.Total); err != nil {
			return nil, err
		}
		rows, err = tx.QueryContext(ctx, `SELECT `+sourceMappingColumns+sourceMappingFrom+` WHERE `+sourceMappingFilter+sourceMappingOrder+` LIMIT $4 OFFSET $5`, search, platform, localGroupID, size, (page-1)*size)
	}
	if err != nil {
		return nil, err
	}
	var loaded []sourceMappingRow
	for rows.Next() {
		row, err := scanProcurementSourceMapping(rows)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		loaded = append(loaded, row)
	}
	err = rows.Err()
	closeErr := rows.Close()
	if err != nil || closeErr != nil {
		return nil, errors.Join(err, closeErr)
	}
	if out.Inventory != nil && len(loaded) != len(keys) {
		return nil, service.ErrProcurementSourceMappingUnavailable
	}
	// Finish the row stream before using the same connection for route checks.
	if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&out.ObservedAt); err != nil {
		return nil, err
	}
	for i := range loaded {
		if err := assessProcurementSourceMapping(ctx, tx, &loaded[i], out.ObservedAt); err != nil {
			return nil, err
		}
		item := loaded[i].item
		if out.Inventory != nil && (sourceRegistrationKey(&item) != keys[i] || out.Inventory.ProblemsOnly && !sourceRegistrationProblem(&item)) {
			return nil, service.ErrProcurementSourceMappingUnavailable
		}
		out.Items = append(out.Items, item)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

func sourceRegistrationKey(m *service.ProcurementSourceMapping) int64 {
	if m.ID == 0 {
		return -m.SourceGroupID
	}
	return m.ID
}

func sourceRegistrationProblem(m *service.ProcurementSourceMapping) bool {
	return m.Conclusion == service.ProcurementSourceConclusionBlocked || m.Conclusion == service.ProcurementSourceConclusionStale
}

// Read only registration and route state across pages. Catalogs, supplier
// bindings, evidence and model prices are fetched only for the open detail page.
func readProcurementSites(ctx context.Context, tx *sql.Tx, search, platform string, view service.ProcurementSiteView, out *service.ProcurementSourceMappingPage) ([]int64, error) {
	if view.SiteID < 0 || view.SiteID > domain.MaxProcurementPolicyRevision || view.SitePage < 0 || view.SitePage > 1_000_000 || (view.SiteID == 0) != (view.SitePage == 0) {
		return nil, service.ErrProcurementSourceMappingInvalid
	}
	entries, err := readSourceRegistrations(ctx, tx, search, platform)
	if err != nil {
		return nil, err
	}
	return summarizeSourceSites(ctx, tx, entries, platform, view, out)
}

func readSourceRegistrations(ctx context.Context, tx *sql.Tx, search, platform string) ([]sourceMappingRow, error) {
	const limit = 10000
	rows, err := tx.QueryContext(ctx, `SELECT s.id,s.code,s.name,g.platform,g.id,g.enabled,lg.platform,lg.status,lg.deleted_at IS NOT NULL,
 COALESCE(m.id,0),COALESCE(m.enabled,false),COALESCE(a.id,0),COALESCE(a.platform,''),COALESCE(a.status,''),a.deleted_at IS NOT NULL,ag.account_id IS NOT NULL,m.route_fingerprint,
 COALESCE(a.type,''),a.parent_account_id,a.proxy_id,a.credentials,a.extra-'upstream_billing_probe',
 COALESCE(p.id,0),COALESCE(p.protocol,''),COALESCE(p.host,''),COALESCE(p.port,0),COALESCE(p.username,''),COALESCE(p.password,'')`+sourceRegistrationFrom+`
 LEFT JOIN proxies p ON p.id=a.proxy_id AND p.deleted_at IS NULL WHERE `+sourceMappingFilter+sourceMappingOrder+` LIMIT $4`, search, platform, 0, limit+1)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var entries []sourceMappingRow
	for rows.Next() {
		if len(entries) == limit {
			return nil, service.ErrProcurementInventoryTooLarge
		}
		var row sourceMappingRow
		var account service.Account
		var proxy service.Proxy
		var credentials, extra []byte
		m := &row.item
		if err := rows.Scan(&m.SourceSiteID, &m.SiteCode, &m.SiteName, &m.Platform, &m.SourceGroupID, &m.SourceGroupEnabled, &m.LocalGroupPlatform, &m.LocalGroupStatus, &m.LocalGroupDeleted,
			&m.ID, &m.Enabled, &m.AccountID, &m.AccountPlatform, &m.AccountStatus, &m.AccountDeleted, &m.InLocalGroup, &row.route,
			&account.Type, &account.ParentAccountID, &account.ProxyID, &credentials, &extra, &proxy.ID, &proxy.Protocol, &proxy.Host, &proxy.Port, &proxy.Username, &proxy.Password); err != nil {
			return nil, err
		}
		// Resolve ordinary routes in this stream, not one SQL round trip per
		// account. Parented routes use the canonical chain check after Close.
		if account.ParentAccountID == nil {
			m.RouteIdentity = "unknown"
			if m.AccountID > 0 && !m.AccountDeleted && (account.ProxyID == nil || proxy.ID > 0) {
				account.Platform = m.AccountPlatform
				if proxy.ID > 0 {
					account.Proxy = &proxy
				}
				if len(credentials) > 0 {
					if err := json.Unmarshal(credentials, &account.Credentials); err != nil {
						return nil, err
					}
				}
				if len(extra) > 0 {
					if err := json.Unmarshal(extra, &account.Extra); err != nil {
						return nil, err
					}
				}
				row.matchRoute(service.AccountRouteFingerprint(&account))
			}
			row.route = nil
		}
		entries = append(entries, row)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	return entries, nil
}

func summarizeSourceSites(ctx context.Context, tx *sql.Tx, entries []sourceMappingRow, platform string, view service.ProcurementSiteView, out *service.ProcurementSourceMappingPage) ([]int64, error) {
	inventory := &service.ProcurementSiteInventory{ProcurementSiteView: view, Platform: platform, Rows: len(entries), Sites: []service.ProcurementSiteSummary{}}
	out.Inventory = inventory
	var sites []service.ProcurementSiteSummary
	var keys []int64
	for i := range entries {
		m := &entries[i].item
		if m.RouteIdentity == "" {
			if err := checkSourceRoute(ctx, tx, &entries[i]); err != nil {
				return nil, err
			}
		}
		classifyProcurementSourceMapping(m)
		if i == 0 || m.SourceSiteID != entries[i-1].item.SourceSiteID {
			sites = append(sites, service.ProcurementSiteSummary{ID: m.SourceSiteID, Code: m.SiteCode, Name: m.SiteName})
		}
		site := &sites[len(sites)-1]
		if len(site.Platforms) == 0 || site.Platforms[len(site.Platforms)-1] != m.Platform {
			site.Platforms = append(site.Platforms, m.Platform)
		}
		if i == 0 || m.SourceGroupID != entries[i-1].item.SourceGroupID {
			site.Groups++
		}
		site.Rows++
		problem := sourceRegistrationProblem(m)
		switch {
		case problem:
			if site.Problems == 0 {
				inventory.ProblemSites++
			}
			site.Problems++
			inventory.Problems++
		case m.Conclusion == service.ProcurementSourceConclusionPaused:
			site.Paused++
		case m.Conclusion == service.ProcurementSourceConclusionPending:
			site.Pending++
		default:
			return nil, service.ErrProcurementSourceMappingUnavailable
		}
		if view.SiteID == site.ID && (!view.ProblemsOnly || problem) {
			keys = append(keys, sourceRegistrationKey(m))
		}
	}
	inventory.SiteCount = len(sites)
	start := (out.Page - 1) * out.PageSize
	selected := false
	for _, site := range sites {
		if view.ProblemsOnly && site.Problems == 0 {
			continue
		}
		if int(out.Total) >= start && len(inventory.Sites) < out.PageSize {
			inventory.Sites = append(inventory.Sites, site)
			selected = selected || view.SiteID == site.ID
		}
		out.Total++
	}
	if view.SiteID == 0 {
		return nil, nil
	}
	offset := (view.SitePage - 1) * out.PageSize
	if !selected || offset >= len(keys) {
		return nil, service.ErrProcurementSourceMappingConflict
	}
	return keys[offset:min(offset+out.PageSize, len(keys))], nil
}

// Mutation responses are read before commit from the writer's transaction;
// a concurrent writer cannot change or delete the just-saved revision first.
func readProcurementSourceMappingInTx(ctx context.Context, tx *sql.Tx, id int64) (*service.ProcurementSourceMapping, error) {
	row, err := scanProcurementSourceMapping(tx.QueryRowContext(ctx, `SELECT `+sourceMappingColumns+sourceMappingFrom+` WHERE m.id=$1`, id))
	if err != nil {
		return nil, err
	}
	var at time.Time
	if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&at); err != nil {
		return nil, err
	}
	if err := assessProcurementSourceMapping(ctx, tx, &row, at); err != nil {
		return nil, err
	}
	return &row.item, nil
}

func (r *channelRepository) GetProcurementSourceMapping(ctx context.Context, id int64) (*service.ProcurementSourceMapping, error) {
	if err := procurementSourceMappingAccess(ctx); err != nil {
		return nil, err
	}
	if id < 1 || id > domain.MaxProcurementPolicyRevision {
		return nil, service.ErrProcurementSourceMappingInvalid
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	out, err := readProcurementSourceMappingInTx(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

func classifyProcurementSourceMapping(item *service.ProcurementSourceMapping) {
	item.Dispatchable = false
	item.SourceIdentity = "declared"
	item.FixedGroupSelection = "unverified"
	item.Reasons = []string{}
	if !item.SourceGroupEnabled || item.ID > 0 && !item.Enabled {
		item.Conclusion = service.ProcurementSourceConclusionPaused
		item.Reasons = append(item.Reasons, "source_mapping_paused")
		return
	}
	blocked := false
	stale := false
	if item.AccountID < 1 {
		blocked = true
		item.Reasons = append(item.Reasons, "source_account_not_mapped")
	} else if item.AccountDeleted {
		blocked = true
		item.Reasons = append(item.Reasons, "source_account_deleted")
	}
	if item.LocalGroupDeleted {
		blocked = true
		item.Reasons = append(item.Reasons, "local_group_deleted")
	}
	if item.AccountID > 0 && (item.AccountPlatform != item.Platform || item.LocalGroupPlatform != item.Platform) {
		blocked = true
		item.Reasons = append(item.Reasons, "source_platform_mismatch")
	}
	if item.AccountID > 0 && !item.InLocalGroup {
		blocked = true
		item.Reasons = append(item.Reasons, "source_account_not_in_local_group")
	}
	if item.AccountID > 0 && item.AccountStatus != "active" {
		blocked = true
		item.Reasons = append(item.Reasons, "source_account_inactive")
	}
	if item.LocalGroupStatus != "active" {
		blocked = true
		item.Reasons = append(item.Reasons, "local_group_inactive")
	}
	if item.RouteIdentity == "changed" {
		stale = true
		item.Reasons = append(item.Reasons, "source_account_route_changed")
	} else if item.AccountID > 0 && item.RouteIdentity != "current" {
		blocked = true
		item.Reasons = append(item.Reasons, "source_account_route_unknown")
	}
	if blocked {
		item.Conclusion = service.ProcurementSourceConclusionBlocked
	} else if stale {
		item.Conclusion = service.ProcurementSourceConclusionStale
	} else {
		item.Conclusion = service.ProcurementSourceConclusionPending
		item.Reasons = append(item.Reasons, "fixed_group_selection_unverified")
	}
}
