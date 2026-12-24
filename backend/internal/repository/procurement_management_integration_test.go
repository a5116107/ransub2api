//go:build integration

package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/stretchr/testify/require"
)

func TestProcurementManagementLegacyState(t *testing.T) {
	f := newMembershipFixture(t)
	var raw []byte
	err := integrationDB.QueryRowContext(t.Context(), `SELECT procurement_management FROM groups WHERE id=$1`, f.groups[0]).Scan(&raw)
	require.NoError(t, err, "review authorization must be persisted with the original Group")
	require.Empty(t, raw, "existing products must remain manual, not automatically claimed")
}

type managementFixture struct {
	db              *sql.DB
	client          *dbent.Client
	repo            *channelRepository
	product, source int64
	ids             []int64
}

func newManagementFixture(t *testing.T) managementFixture {
	t.Helper()
	db, client := UpstreamChannelsTestDatabase(t)
	f := managementFixture{db: db, client: client, repo: assertions.Type[*channelRepository](t, NewChannelRepository(db))}
	ctx := t.Context()
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform) VALUES('review product','openai') RETURNING id`).Scan(&f.product))
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform) VALUES('approved supply','openai') RETURNING id`).Scan(&f.source))
	policy := fmt.Sprintf(`{"version":6,"revision":1,"min_rate":"0","max_rate":"1","sources":{"account_ids":null},"buckets":{"codes":null},"quality":"not_required","availability":"not_required","source_group_ids":[%d]}`, f.source)
	_, err := db.ExecContext(ctx, `UPDATE groups SET procurement_policy=$2::jsonb WHERE id=$1`, f.product, policy)
	require.NoError(t, err)
	for i := 0; i < 3; i++ {
		var id int64
		require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,credentials,extra,status,schedulable)
 VALUES($1,'openai','apikey','{"api_key":"review-local-secret","base_url":"https://review.invalid"}','{}','active',true) RETURNING id`, fmt.Sprint("supplier-", i)).Scan(&id))
		f.ids = append(f.ids, id)
		_, err = db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id,priority,allowed_models) VALUES($1,$2,7,'["sol"]'),($1,$3,3,NULL)`, id, f.product, f.source)
		require.NoError(t, err)
	}
	return f
}

func (f managementFixture) preview(t *testing.T, ids ...int64) *service.ProcurementManagementPreview {
	t.Helper()
	p, err := f.repo.PreviewProcurementManagement(t.Context(), f.product, ids)
	require.NoError(t, err)
	return p
}

func managementCommand(p *service.ProcurementManagementPreview) *service.ProcurementManagementCommand {
	ids := make([]int64, 0, len(p.Memberships))
	for _, m := range p.Memberships {
		ids = append(ids, m.AccountID)
	}
	return &service.ProcurementManagementCommand{Version: 1, Mode: "review", ExpectedRevision: p.State.Revision, AccountIDs: ids, ObservedAt: p.ObservedAt, Fingerprint: p.Fingerprint}
}

func (f managementFixture) preserved(t *testing.T) string {
	t.Helper()
	var s string
	require.NoError(t, f.db.QueryRowContext(t.Context(), `SELECT jsonb_build_object(
 'group',(SELECT to_jsonb(g)-'procurement_management'-'updated_at' FROM groups g WHERE id=$1),
 'memberships',(SELECT jsonb_agg(to_jsonb(g)-'ownership' ORDER BY account_id,group_id) FROM account_groups g),
 'accounts',(SELECT jsonb_agg(to_jsonb(a)-'ai_ops_revision' ORDER BY id) FROM accounts a),
 'settings',(SELECT jsonb_agg(to_jsonb(s) ORDER BY key) FROM settings s),
 'plans',(SELECT jsonb_agg(to_jsonb(p) ORDER BY id) FROM scheduled_test_plans p),
 'states',(SELECT jsonb_agg(to_jsonb(s) ORDER BY plan_id) FROM account_quality_states s),
 'usage',(SELECT count(*) FROM usage_logs),
 'leases',(SELECT count(*) FROM monitoring_probe_budget_leases))::text`, f.product).Scan(&s))
	return s
}

func TestProcurementManagementPostgresLifecycle(t *testing.T) {
	f := newManagementFixture(t)
	before := f.preserved(t)
	p := f.preview(t, f.ids[0])
	require.True(t, p.CanConfirm)
	require.Equal(t, "manual", p.State.Mode)
	require.Zero(t, p.State.Revision)
	require.Nil(t, p.Memberships[0].Ownership)
	require.Equal(t, before, f.preserved(t), "preview must have zero side effects")
	var revisionBefore, revisionAfter int64
	require.NoError(t, f.db.QueryRowContext(t.Context(), `SELECT ai_ops_revision FROM accounts WHERE id=$1`, f.ids[0]).Scan(&revisionBefore))
	s, err := f.repo.SaveProcurementManagement(t.Context(), f.product, managementCommand(p))
	require.NoError(t, err)
	require.Equal(t, int64(1), s.Revision)
	require.Equal(t, "review", s.Mode)
	require.Equal(t, 1, s.CurrentOwned)
	require.Equal(t, 2, s.ManualMemberships)
	require.NoError(t, f.db.QueryRowContext(t.Context(), `SELECT ai_ops_revision FROM accounts WHERE id=$1`, f.ids[0]).Scan(&revisionAfter))
	require.Equal(t, revisionBefore+1, revisionAfter, "original membership trigger must advance configuration revision")
	require.Equal(t, before, f.preserved(t), "claim changes ownership only, never protections, plans or prices")
	read, err := f.repo.ReadProcurementManagement(t.Context(), f.product)
	require.NoError(t, err)
	require.Equal(t, s, read)
	_, err = f.repo.SaveProcurementManagement(t.Context(), f.product, managementCommand(p))
	require.ErrorIs(t, err, service.ErrProcurementManagementConflict)
	p = f.preview(t, f.ids[1])
	s, err = f.repo.SaveProcurementManagement(t.Context(), f.product, managementCommand(p))
	require.NoError(t, err)
	require.Equal(t, 1, s.CurrentOwned)
	require.Equal(t, 1, s.RetainedOwned)
	// Ordinary edits retain identity/ownership; remove and manually re-add does not.
	a := newAccountRepositoryWithSQL(f.client, f.db, nil)
	require.NoError(t, a.SetGroupAllowedModels(t.Context(), f.ids[1], map[int64][]string{f.product: {"sol"}}))
	require.NoError(t, a.RemoveFromGroup(t.Context(), f.ids[1], f.product))
	require.NoError(t, a.AddToGroup(t.Context(), f.ids[1], f.product, 7))
	s, err = f.repo.ReadProcurementManagement(t.Context(), f.product)
	require.NoError(t, err)
	require.Zero(t, s.CurrentOwned)
	require.Equal(t, 1, s.RetainedOwned)
	require.Equal(t, 2, s.ManualMemberships)
	// State read and return to manual do not depend on a healthy catalog/policy.
	_, err = f.db.ExecContext(t.Context(), `WITH saved AS (INSERT INTO settings(key,value) VALUES($1,'broken') ON CONFLICT(key) DO UPDATE SET value='broken' RETURNING key) UPDATE groups SET procurement_policy='{"future":true}' WHERE id=$2`, service.ProcurementCatalogSettingKey, f.product)
	require.NoError(t, err)
	s, err = f.repo.SaveProcurementManagement(t.Context(), f.product, &service.ProcurementManagementCommand{Version: 1, Mode: "manual", ExpectedRevision: s.Revision})
	require.NoError(t, err)
	require.Equal(t, "manual", s.Mode)
	require.Zero(t, s.CurrentOwned)
	require.Equal(t, 1, s.RetainedOwned)
	copyGroup := &service.Group{Name: "manual-copy", Platform: service.PlatformOpenAI}
	// Broken price policy is not copied for this independent schema check.
	_, err = f.db.ExecContext(t.Context(), `UPDATE groups SET procurement_policy=NULL WHERE id=$1`, f.product)
	require.NoError(t, err)
	require.NoError(t, newGroupRepositoryWithSQL(f.client, f.db).CreateFromSource(t.Context(), copyGroup, f.product))
	copyState, err := f.repo.ReadProcurementManagement(t.Context(), copyGroup.ID)
	require.NoError(t, err)
	require.Zero(t, copyState.Revision)
	require.Equal(t, "manual", copyState.Mode)
	require.Zero(t, copyState.RetainedOwned)
}

func TestProcurementManagementPostgresCAS(t *testing.T) {
	for _, change := range []string{"same_revision_policy", "same_revision_catalog", "membership_models", "remove_readd", "account_protection", "source_removed", "rule_added", "tampered_time", "expired", "future_time", "cancelled", "notification", "concurrent"} {
		t.Run(change, func(t *testing.T) {
			f := newManagementFixture(t)
			p := f.preview(t, f.ids[0])
			require.True(t, p.CanConfirm)
			cmd := managementCommand(p)
			switch change {
			case "same_revision_policy":
				_, err := f.db.ExecContext(t.Context(), `UPDATE groups SET procurement_policy=jsonb_set(procurement_policy,'{max_rate}','"0.8"') WHERE id=$1`, f.product)
				require.NoError(t, err)
			case "same_revision_catalog":
				_, err := f.db.ExecContext(t.Context(), `INSERT INTO settings(key,value) VALUES($1,'{"version":1,"revision":0,"buckets":[]}')`, service.ProcurementCatalogSettingKey)
				require.NoError(t, err)
			case "membership_models":
				_, err := f.db.ExecContext(t.Context(), `UPDATE account_groups SET allowed_models='["astra"]' WHERE account_id=$1 AND group_id=$2`, f.ids[0], f.product)
				require.NoError(t, err)
			case "remove_readd":
				_, err := f.db.ExecContext(t.Context(), `WITH removed AS (DELETE FROM account_groups WHERE account_id=$1 AND group_id=$2 RETURNING account_id) INSERT INTO account_groups(account_id,group_id,priority,allowed_models) SELECT account_id,$2,7,'["sol"]'::jsonb FROM removed`, f.ids[0], f.product)
				require.NoError(t, err)
			case "account_protection":
				_, err := f.db.ExecContext(t.Context(), `UPDATE accounts SET schedulable=false WHERE id=$1`, f.ids[0])
				require.NoError(t, err)
			case "source_removed":
				_, err := f.db.ExecContext(t.Context(), `DELETE FROM account_groups WHERE account_id=$1 AND group_id=$2`, f.ids[0], f.source)
				require.NoError(t, err)
			case "rule_added":
				_, err := f.db.ExecContext(t.Context(), `INSERT INTO scheduled_test_plans(account_id,model_id,cron_expression,enabled,max_results,auto_recover,pelican_config,next_run_at) VALUES($1,'sol','0 * * * *',true,10,false,'{"quality":{"action":"disable_scheduling"}}',now())`, f.ids[0])
				require.NoError(t, err)
			case "tampered_time":
				cmd.ObservedAt = cmd.ObservedAt.Add(time.Second)
			case "expired", "future_time":
				tx, err := f.db.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
				require.NoError(t, err)
				at := time.Now().Add(-3 * time.Minute)
				if change == "future_time" {
					at = time.Now().Add(time.Minute)
				}
				p, err = buildProcurementManagementPreview(t.Context(), tx, f.product, cmd.AccountIDs, at)
				require.NoError(t, err)
				require.NoError(t, tx.Rollback())
				cmd = managementCommand(p)
			case "notification":
				_, err := f.db.ExecContext(t.Context(), `CREATE FUNCTION reject_review_event() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'review outbox failed'; END $$;
 CREATE TRIGGER reject_review_event BEFORE INSERT ON scheduler_outbox FOR EACH ROW EXECUTE FUNCTION reject_review_event()`)
				require.NoError(t, err)
			case "concurrent":
				var wg sync.WaitGroup
				results := make(chan error, 2)
				for range 2 {
					wg.Add(1)
					go func() {
						defer wg.Done()
						_, err := f.repo.SaveProcurementManagement(t.Context(), f.product, cmd)
						results <- err
					}()
				}
				wg.Wait()
				close(results)
				success, conflicts := 0, 0
				for err := range results {
					if err == nil {
						success++
					} else {
						require.ErrorIs(t, err, service.ErrProcurementManagementConflict)
						conflicts++
					}
				}
				require.Equal(t, 1, success)
				require.Equal(t, 1, conflicts)
				return
			}
			before := f.preserved(t)
			ctx := t.Context()
			if change == "cancelled" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			_, err := f.repo.SaveProcurementManagement(ctx, f.product, cmd)
			switch change {
			case "notification":
				require.ErrorContains(t, err, "review outbox failed")
			case "cancelled":
				require.ErrorIs(t, err, context.Canceled)
			default:
				require.ErrorIs(t, err, service.ErrProcurementManagementConflict)
			}
			require.Equal(t, before, f.preserved(t))
			s, err := f.repo.ReadProcurementManagement(t.Context(), f.product)
			require.NoError(t, err)
			require.Zero(t, s.Revision)
		})
	}
}

func TestProcurementManagementPostgresProtections(t *testing.T) {
	for _, kind := range []string{"manual_stop", "quality_stop", "membership_rule", "saved_owner", "unknown_rule", "native_403", "unknown_settings", "outside_source", "unbound"} {
		t.Run(kind, func(t *testing.T) {
			f := newManagementFixture(t)
			exec := func(q string, args ...any) {
				t.Helper()
				_, err := f.db.ExecContext(t.Context(), q, args...)
				require.NoError(t, err)
			}
			switch kind {
			case "manual_stop":
				exec(`UPDATE accounts SET schedulable=false WHERE id=$1`, f.ids[0])
			case "quality_stop", "membership_rule", "saved_owner", "unknown_rule":
				config := `{"quality":{"action":"disable_scheduling"}}`
				if kind == "membership_rule" {
					config = fmt.Sprintf(`{"quality":{"action":"remove_groups","remove_group_ids":[%d]}}`, f.product)
				}
				if kind == "unknown_rule" {
					config = `{"quality":{"action":"future"}}`
				}
				var plan int64
				require.NoError(t, f.db.QueryRowContext(t.Context(), `INSERT INTO scheduled_test_plans(account_id,model_id,cron_expression,enabled,max_results,auto_recover,pelican_config,next_run_at) VALUES($1,'sol','0 * * * *',true,10,false,$2::jsonb,now()) RETURNING id`, f.ids[0], config).Scan(&plan))
				if kind == "saved_owner" {
					exec(`INSERT INTO account_quality_states(plan_id,state) VALUES($1,$2::jsonb)`, plan, fmt.Sprintf(`{"action":"remove_groups","removed":[{"group_id":%d,"priority":7}]}`, f.product))
					exec(`UPDATE scheduled_test_plans SET enabled=false WHERE id=$1`, plan)
				}
			case "native_403":
				exec(`UPDATE accounts SET type='oauth',extra='{"openai_excel_bps":true,"openai_excel_bps_auto_move_on_403":true,"openai_excel_bps_403_target_group_id":0}' WHERE id=$1`, f.ids[0])
			case "unknown_settings":
				exec(`INSERT INTO settings(key,value) VALUES('astra_routing_experiment_v1','{"future":true}')`)
			case "outside_source":
				exec(`DELETE FROM account_groups WHERE account_id=$1 AND group_id=$2`, f.ids[0], f.source)
			case "unbound":
				exec(`DELETE FROM account_groups WHERE account_id=$1 AND group_id=$2`, f.ids[0], f.product)
			}
			p := f.preview(t, f.ids[0])
			allowed := kind == "manual_stop" || kind == "quality_stop"
			require.Equal(t, allowed, p.CanConfirm)
			if allowed {
				require.NotEmpty(t, p.Memberships[0].Protections)
				before := f.preserved(t)
				_, err := f.repo.SaveProcurementManagement(t.Context(), f.product, managementCommand(p))
				require.NoError(t, err)
				require.Equal(t, before, f.preserved(t))
			} else {
				_, err := f.repo.SaveProcurementManagement(t.Context(), f.product, managementCommand(p))
				require.ErrorIs(t, err, service.ErrProcurementManagementConflict)
			}
		})
	}
}

func TestProcurementManagementPostgresRuntimeChurn(t *testing.T) {
	f := newManagementFixture(t)
	p := f.preview(t, f.ids[0])
	_, err := f.db.ExecContext(t.Context(), `UPDATE accounts SET last_used_at=now(),updated_at=now(),extra=extra||'{"codex_usage_updated_at":"runtime-refresh"}'::jsonb WHERE id=$1`, f.ids[0])
	require.NoError(t, err)
	_, err = f.db.ExecContext(t.Context(), `INSERT INTO settings(key,value) VALUES('unrelated_ui_preference','changed')`)
	require.NoError(t, err)
	_, err = f.repo.SaveProcurementManagement(t.Context(), f.product, managementCommand(p))
	require.NoError(t, err, "business usage and unrelated preferences must not invalidate a review")
}

func TestProcurementManagementPostgresLockRecheck(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		t.Run(fmt.Sprint(cancelled), func(t *testing.T) {
			f := newManagementFixture(t)
			p := f.preview(t, f.ids[0])
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			blocker, err := f.db.BeginTx(t.Context(), nil)
			require.NoError(t, err)
			defer func() { _ = blocker.Rollback() }()
			require.NoError(t, lockLiveAccountForGroupBindings(t.Context(), blocker, f.ids[0]))
			result := make(chan error, 1)
			go func() {
				_, err := f.repo.SaveProcurementManagement(ctx, f.product, managementCommand(p))
				result <- err
			}()
			// The SQL lock is the synchronization evidence; no arbitrary sleep decides
			// whether this confirmation actually reached the in-flight wait.
			require.Eventually(t, func() bool {
				var waiting int
				err := f.db.QueryRowContext(t.Context(), `SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock' AND query LIKE '%FROM accounts WHERE id=%FOR NO KEY UPDATE%'`).Scan(&waiting)
				return err == nil && waiting > 0
			}, 3*time.Second, 10*time.Millisecond)
			if cancelled {
				cancel()
			} else {
				_, err = blocker.ExecContext(t.Context(), `DELETE FROM account_groups WHERE account_id=$1 AND group_id=$2`, f.ids[0], f.source)
				require.NoError(t, err)
			}
			require.NoError(t, blocker.Commit())
			err = <-result
			if cancelled {
				require.Error(t, err)
			} else {
				require.ErrorIs(t, err, service.ErrProcurementManagementConflict)
			}
			saved, err := f.repo.ReadProcurementManagement(t.Context(), f.product)
			require.NoError(t, err)
			require.Zero(t, saved.Revision)
		})
	}
}

func TestProcurementManagementMigration(t *testing.T) {
	tx, err := integrationDB.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	_, err = tx.ExecContext(t.Context(), `CREATE TEMP TABLE groups(id BIGINT,name TEXT) ON COMMIT DROP; INSERT INTO groups VALUES(1,'legacy'); SAVEPOINT before_management`)
	require.NoError(t, err)
	var before string
	require.NoError(t, tx.QueryRowContext(t.Context(), `SELECT ctid::text||xmin::text FROM groups`).Scan(&before))
	raw, err := migrations.FS.ReadFile("350_group_procurement_management.sql")
	require.NoError(t, err)
	for range 2 {
		_, err = tx.ExecContext(t.Context(), string(raw))
		require.NoError(t, err)
	}
	var after string
	var manual bool
	require.NoError(t, tx.QueryRowContext(t.Context(), `SELECT ctid::text||xmin::text,procurement_management IS NULL FROM groups`).Scan(&after, &manual))
	require.Equal(t, before, after)
	require.True(t, manual)
	for _, value := range []string{`null`, `{}`, `[]`, `{"version":1,"revision":0,"mode":"review"}`, `{"version":1,"revision":1,"mode":"automatic"}`, `{"version":1,"revision":9007199254740992,"mode":"manual"}`, `{"version":1,"revision":1,"mode":"review","future":true}`} {
		_, err = tx.ExecContext(t.Context(), `SAVEPOINT invalid_management`)
		require.NoError(t, err)
		_, err = tx.ExecContext(t.Context(), `UPDATE groups SET procurement_management=$1::jsonb`, value)
		require.Error(t, err, value)
		_, err = tx.ExecContext(t.Context(), `ROLLBACK TO SAVEPOINT invalid_management`)
		require.NoError(t, err)
	}
	valid, err := json.Marshal(map[string]any{"version": 1, "revision": 9007199254740991, "mode": "review"})
	require.NoError(t, err)
	_, err = tx.ExecContext(t.Context(), `UPDATE groups SET procurement_management=$1::jsonb`, string(valid))
	require.NoError(t, err)
	_, err = tx.ExecContext(t.Context(), `ROLLBACK TO SAVEPOINT before_management`)
	require.NoError(t, err)
	var columns int
	require.NoError(t, tx.QueryRowContext(t.Context(), `SELECT count(*) FROM pg_attribute WHERE attrelid='groups'::regclass AND attname='procurement_management' AND NOT attisdropped`).Scan(&columns))
	require.Zero(t, columns)
}

func (f managementFixture) sourceScope(t *testing.T) service.ProcurementManagementEvidence {
	t.Helper()
	return f.sourceScopeForGroup(t, f.ids[0], "42")
}

func (f managementFixture) sourceScopeForGroup(t *testing.T, account int64, externalGroup string) service.ProcurementManagementEvidence {
	t.Helper()
	ctx := t.Context()
	var at time.Time
	require.NoError(t, f.db.QueryRowContext(ctx, `SELECT clock_timestamp()-interval '1 second'`).Scan(&at))
	fresh := at.Add(time.Hour)
	declaration := map[string]any{"schema_version": 1, "source_version": "member-review-v1", "observed_at": at, "expires_at": fresh, "entries": []any{map[string]any{"model": "sol", "protocol": "responses_http", "service_tier": "unspecified", "reasoning_effort": "unspecified", "context": "all", "group_rate_applies": true, "price_reference": map[string]any{"version": 1, "currency": "USD", "unit": "per_1m_tokens_before_group_rate", "components": map[string]string{"input": "2", "output": "10", "cache_read": "0", "cache_write": "2.5"}}}}}
	snapshot := service.UpstreamBillingProbeSnapshot{Status: "ok", LastAttemptAt: at, ReceivedAt: &at, FreshUntil: &fresh, Data: map[string]any{"object": "sub2api.key_billing", "schema_version": 1, "billing_scope": "token", "selected_group_id": externalGroup, "resolved_rate_multiplier": 0.5, "peak_rate_enabled": false, "observed_at": at.Format(time.RFC3339Nano), "rate_applicability": declaration}}
	raw, err := json.Marshal(snapshot)
	require.NoError(t, err)
	_, err = f.db.ExecContext(ctx, `UPDATE accounts SET credentials=credentials||jsonb_build_object('header_override_enabled',true,'header_overrides',jsonb_build_object('X-Sub2API-Group-ID',$3::text)),rate_multiplier=0.5,group_rate_multiplier=1,extra=jsonb_build_object('upstream_billing_probe_enabled',true,'upstream_billing_rate_sync_enabled',true,'upstream_billing_probe',$2::jsonb) WHERE id=$1`, account, string(raw), externalGroup)
	require.NoError(t, err)
	_, err = f.db.ExecContext(ctx, `UPDATE groups SET rate_multiplier=2,profit_control_enabled=true,profit_min_margin=0.1 WHERE id=$1`, f.product)
	require.NoError(t, err)
	mapping, err := f.repo.CreateProcurementSourceMapping(ctx, domain.ProcurementSourceMappingCommand{Version: 1, SiteCode: "member-review", SiteName: "Member review", Platform: "openai", ExternalGroupID: externalGroup, LocalGroupID: f.source, AccountID: account, Confirm: true})
	require.NoError(t, err)
	return service.ProcurementManagementEvidence{Scopes: []service.ProcurementMembershipScopeSelection{{SourceMapping: service.ProcurementSourceObservationSelection{ID: mapping.ID, Revision: mapping.Revision, GroupRevision: mapping.SourceGroupRevision, SiteRevision: mapping.SiteRevision}, Request: service.ProfitPreviewRequestScope{AccountID: account, PublicModel: "sol", Scope: service.AvailabilityRequestScope{Version: 2, Protocol: "responses_http", Stream: true, Model: "sol", ServiceTier: "unspecified", ReasoningEffort: "unspecified", Capability: "text"}}}}}
}

func scopeManagementCommand(p *service.ProcurementManagementPreview) *service.ProcurementManagementCommand {
	command := managementCommand(p)
	command.Version, command.Scopes = 2, p.Scopes
	return command
}

func TestProcurementManagementSourceScopePostgresLifecycle(t *testing.T) {
	f := newManagementFixture(t)
	input := f.sourceScope(t)
	_, err := f.repo.PreviewProcurementManagement(t.Context(), f.product, []int64{f.ids[0]}, service.ProcurementManagementEvidence{Scopes: []service.ProcurementMembershipScopeSelection{}})
	require.ErrorIs(t, err, service.ErrProcurementManagementInvalid)
	before := f.preserved(t)
	p, err := f.repo.PreviewProcurementManagement(t.Context(), f.product, []int64{f.ids[0]}, input)
	require.NoError(t, err)
	details, _ := json.Marshal(p)
	require.True(t, p.CanConfirm, "%s", details)
	require.Equal(t, 2, p.Version)
	require.Len(t, p.ScopeReviews, 1)
	require.Equal(t, "pass", p.ScopeReviews[0].Product.EvaluatedGates.State)
	require.Equal(t, "not_evaluated", p.ScopeReviews[0].Qualification)
	require.False(t, p.ScopeReviews[0].SourceObservation.Dispatchable)
	require.WithinDuration(t, p.ObservedAt.Add(service.ProcurementPreviewTTL), p.ExpiresAt, time.Millisecond)
	require.Equal(t, before, f.preserved(t), "scoped preview must remain read-only")
	_, err = f.db.ExecContext(t.Context(), `UPDATE accounts SET last_used_at=clock_timestamp(),updated_at=clock_timestamp() WHERE id=$1`, f.ids[0])
	require.NoError(t, err)
	before = f.preserved(t)
	saved, err := f.repo.SaveProcurementManagement(t.Context(), f.product, scopeManagementCommand(p))
	require.NoError(t, err)
	require.Equal(t, 1, saved.CurrentOwned)
	require.Equal(t, "review", saved.Mode)
	var persisted []byte
	require.NoError(t, f.db.QueryRowContext(t.Context(), `SELECT procurement_management->'scopes' FROM groups WHERE id=$1`, f.product).Scan(&persisted))
	selected, err := json.Marshal(p.Scopes)
	require.NoError(t, err)
	require.JSONEq(t, string(selected), string(persisted), "source authorization must survive confirmation and process restart")
	require.Equal(t, before, f.preserved(t), "only ownership may change, not price, model limits, protection or plans")

	channels := service.NewChannelService(f.repo, NewGroupRepository(f.client, f.db), nil, nil, nil)
	overview, err := channels.SupplyOverview(t.Context(), nil)
	require.NoError(t, err)
	require.Empty(t, overview.Failed)
	require.Len(t, overview.Products, 1)
	require.Equal(t, f.product, overview.Products[0].ID)
	require.True(t, overview.Products[0].HasSavedScopes)
	require.Equal(t, saved.Mode, overview.Products[0].Management)
	review := overview.Products[0].Review
	require.NotNil(t, review)
	require.Equal(t, 1, review.Scopes)
	require.True(t, review.ExpiresAt.After(overview.ObservedAt))
	require.NotNil(t, review.Issues)
	require.True(t, review.Qualified == 1 || len(review.Issues) > 0)
	require.Len(t, overview.Lines, 1)
	require.Len(t, overview.Lines[0].Rows, 1)
	require.Equal(t, f.ids[0], overview.Lines[0].Rows[0].AccountID)
	require.Equal(t, before, f.preserved(t), "overview must not change the saved product")
	_, err = f.repo.SaveProcurementManagement(t.Context(), f.product, scopeManagementCommand(p))
	require.ErrorIs(t, err, service.ErrProcurementManagementConflict)
}

func TestProcurementManagementSourceScopePostgresRejectAndRecover(t *testing.T) {
	for _, change := range []string{"price", "source_disabled", "source_deleted", "same_revision_evidence", "missing_required_cost", "member_model", "product_model", "other_scope", "outbox", "cancelled", "concurrent", "expiry"} {
		t.Run(change, func(t *testing.T) {
			f := newManagementFixture(t)
			input := f.sourceScope(t)
			p, err := f.repo.PreviewProcurementManagement(t.Context(), f.product, []int64{f.ids[0]}, input)
			require.NoError(t, err)
			require.True(t, p.CanConfirm, "%+v", p.ScopeReviews)
			command := scopeManagementCommand(p)
			ctx := t.Context()
			switch change {
			case "price":
				_, err = f.db.ExecContext(ctx, `UPDATE groups SET rate_multiplier=0.01 WHERE id=$1`, f.product)
			case "source_disabled":
				_, err = f.db.ExecContext(ctx, `UPDATE procurement_supplier_group_accounts SET enabled=false WHERE id=$1`, input.Scopes[0].SourceMapping.ID)
			case "source_deleted":
				_, err = f.db.ExecContext(ctx, `DELETE FROM procurement_supplier_group_accounts WHERE id=$1`, input.Scopes[0].SourceMapping.ID)
			case "same_revision_evidence":
				_, err = f.db.ExecContext(ctx, `UPDATE accounts SET extra=jsonb_set(extra,'{upstream_billing_probe,scope_review_generation}','2') WHERE id=$1`, f.ids[0])
			case "missing_required_cost":
				_, err = f.db.ExecContext(ctx, `UPDATE groups SET procurement_policy=procurement_policy||'{"version":8,"evidence_template":{"version":1,"code":"custom"},"text_cost":"required"}'::jsonb WHERE id=$1`, f.product)
			case "member_model":
				_, err = f.db.ExecContext(ctx, `UPDATE account_groups SET allowed_models='["other"]'::jsonb WHERE account_id=$1 AND group_id=$2`, f.ids[0], f.product)
			case "product_model":
				_, err = f.db.ExecContext(ctx, `UPDATE groups SET model_allowlist='{"enabled":true,"models":["other"]}'::jsonb WHERE id=$1`, f.product)
			case "other_scope":
				command.Scopes = append([]service.ProcurementMembershipScopeSelection{}, command.Scopes...)
				command.Scopes[0].Request.Scope.Stream = false
			case "outbox":
				_, err = f.db.ExecContext(ctx, `CREATE FUNCTION reject_scope_review_event() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'scope review outbox failed'; END $$; CREATE TRIGGER reject_scope_review_event BEFORE INSERT ON scheduler_outbox FOR EACH ROW EXECUTE FUNCTION reject_scope_review_event()`)
			case "cancelled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			case "concurrent":
				var wg sync.WaitGroup
				results := make(chan error, 2)
				for range 2 {
					wg.Add(1)
					go func() {
						defer wg.Done()
						_, err := f.repo.SaveProcurementManagement(ctx, f.product, command)
						results <- err
					}()
				}
				wg.Wait()
				close(results)
				success := 0
				for err := range results {
					if err == nil {
						success++
					} else {
						require.ErrorIs(t, err, service.ErrProcurementManagementConflict)
					}
				}
				require.Equal(t, 1, success)
				return
			case "expiry":
				tx, txErr := f.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
				require.NoError(t, txErr)
				p, err = buildProcurementManagementPreview(ctx, tx, f.product, command.AccountIDs, time.Now().Add(-time.Minute), input)
				require.NoError(t, err)
				require.NoError(t, tx.Rollback())
				command = scopeManagementCommand(p)
			}
			require.NoError(t, err)
			before := f.preserved(t)
			var eventsBefore int64
			require.NoError(t, f.db.QueryRowContext(t.Context(), `SELECT count(*) FROM scheduler_outbox`).Scan(&eventsBefore))
			_, err = f.repo.SaveProcurementManagement(ctx, f.product, command)
			switch change {
			case "outbox":
				require.ErrorContains(t, err, "scope review outbox failed")
			case "cancelled":
				require.ErrorIs(t, err, context.Canceled)
			default:
				require.ErrorIs(t, err, service.ErrProcurementManagementConflict)
			}
			require.Equal(t, before, f.preserved(t), "rejected confirm must not mutate any existing relationship or protection")
			state, readErr := f.repo.ReadProcurementManagement(t.Context(), f.product)
			require.NoError(t, readErr)
			require.Equal(t, "manual", state.Mode)
			require.Zero(t, state.Revision)
			require.Zero(t, state.CurrentOwned)
			require.Zero(t, state.RetainedOwned)
			var eventsAfter int64
			require.NoError(t, f.db.QueryRowContext(t.Context(), `SELECT count(*) FROM scheduler_outbox`).Scan(&eventsAfter))
			require.Equal(t, eventsBefore, eventsAfter)

			if change == "member_model" || change == "product_model" {
				p, err = f.repo.PreviewProcurementManagement(t.Context(), f.product, command.AccountIDs, input)
				require.NoError(t, err)
				require.False(t, p.CanConfirm)
				require.Contains(t, p.Memberships[0].Reasons, "scope_model_not_allowed")
			}
			switch change {
			case "price":
				_, err = f.db.ExecContext(t.Context(), `UPDATE groups SET rate_multiplier=2 WHERE id=$1`, f.product)
			case "source_disabled":
				_, err = f.db.ExecContext(t.Context(), `UPDATE procurement_supplier_group_accounts SET enabled=true WHERE id=$1`, input.Scopes[0].SourceMapping.ID)
			default:
				return
			}
			require.NoError(t, err)
			p, err = f.repo.PreviewProcurementManagement(t.Context(), f.product, command.AccountIDs, input)
			require.NoError(t, err)
			require.True(t, p.CanConfirm)
			_, err = f.repo.SaveProcurementManagement(t.Context(), f.product, scopeManagementCommand(p))
			require.NoError(t, err)
		})
	}
}

func TestProcurementManagementSourceScopePostgresExpiryDuringWrite(t *testing.T) {
	f := newManagementFixture(t)
	input := f.sourceScope(t)
	ctx := t.Context()
	tx, err := f.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	require.NoError(t, err)
	var observed time.Time
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT clock_timestamp()-interval '29 seconds'`).Scan(&observed))
	p, err := buildProcurementManagementPreview(ctx, tx, f.product, []int64{f.ids[0]}, observed, input)
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())
	require.True(t, p.CanConfirm)
	_, err = f.db.ExecContext(ctx, `CREATE FUNCTION delay_scope_review_event() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_sleep(2); RETURN NEW; END $$; CREATE TRIGGER delay_scope_review_event BEFORE INSERT ON scheduler_outbox FOR EACH ROW EXECUTE FUNCTION delay_scope_review_event()`)
	require.NoError(t, err)
	before := f.preserved(t)
	var eventsBefore, eventsAfter int64
	require.NoError(t, f.db.QueryRowContext(ctx, `SELECT count(*) FROM scheduler_outbox`).Scan(&eventsBefore))
	_, err = f.repo.SaveProcurementManagement(ctx, f.product, scopeManagementCommand(p))
	require.ErrorIs(t, err, service.ErrProcurementManagementConflict)
	require.Equal(t, before, f.preserved(t), "expiry during the real outbox write must roll back the claimed relationship")
	state, err := f.repo.ReadProcurementManagement(ctx, f.product)
	require.NoError(t, err)
	require.Equal(t, "manual", state.Mode)
	require.Zero(t, state.Revision)
	require.Zero(t, state.CurrentOwned)
	require.Zero(t, state.RetainedOwned)
	require.NoError(t, f.db.QueryRowContext(ctx, `SELECT count(*) FROM scheduler_outbox`).Scan(&eventsAfter))
	require.Equal(t, eventsBefore, eventsAfter)
}

// Test-only bridge exercises the same fixture through the real admin handler.
func ProcurementManagementSourceScopeTestInput(t *testing.T, db *sql.DB, product, source, account int64) service.ProcurementManagementEvidence {
	t.Helper()
	return (managementFixture{db: db, repo: &channelRepository{db: db}, product: product, source: source, ids: []int64{account}}).sourceScope(t)
}

func TestProcurementManagementScopeAuthorizationPostgresLifecycle(t *testing.T) {
	f := newManagementFixture(t)
	input := f.sourceScope(t)
	ctx := t.Context()
	p, err := f.repo.PreviewProcurementManagement(ctx, f.product, []int64{f.ids[0]}, input)
	require.NoError(t, err)
	require.True(t, p.CanConfirm)
	saved, err := f.repo.SaveProcurementManagement(ctx, f.product, scopeManagementCommand(p))
	require.NoError(t, err)
	require.Equal(t, 2, saved.Version)
	require.Equal(t, "saved", saved.ScopeState)
	require.Equal(t, p.Scopes, saved.Scopes)
	restarted := assertions.Type[*channelRepository](t, NewChannelRepository(f.db))
	read, err := restarted.ReadProcurementManagement(ctx, f.product)
	require.NoError(t, err)
	require.Equal(t, saved, read)
	groups := newGroupRepositoryWithSQL(f.client, f.db)
	product, err := groups.GetByID(ctx, f.product)
	require.NoError(t, err)
	product.Name = "review product renamed"
	require.NoError(t, groups.Update(ctx, product))
	read, err = restarted.ReadProcurementManagement(ctx, f.product)
	require.NoError(t, err)
	require.Equal(t, saved.Scopes, read.Scopes, "ordinary product saves must preserve the separate review authority")
	copied := &service.Group{Name: "copy of scoped review", Platform: service.PlatformOpenAI}
	require.NoError(t, groups.CreateFromSource(ctx, copied, f.product))
	copiedState, err := restarted.ReadProcurementManagement(ctx, copied.ID)
	require.NoError(t, err)
	require.Equal(t, "manual", copiedState.Mode)
	require.Empty(t, copiedState.Scopes)
	require.Zero(t, copiedState.Revision)
	implicit, err := restarted.PreviewProcurementManagement(ctx, f.product, []int64{f.ids[0]})
	require.NoError(t, err)
	require.Equal(t, 2, implicit.Version)
	require.True(t, implicit.CanConfirm)
	require.Equal(t, saved.Scopes, implicit.Scopes)
	legacy := managementCommand(implicit)
	_, err = restarted.SaveProcurementManagement(ctx, f.product, legacy)
	require.ErrorIs(t, err, service.ErrProcurementManagementConflict)
	_, err = restarted.PreviewProcurementManagement(ctx, f.product, []int64{f.ids[1]})
	require.ErrorIs(t, err, service.ErrProcurementManagementConflict, "omission cannot expand to an unreviewed account")
	_, err = f.db.ExecContext(ctx, `UPDATE groups SET rate_multiplier=0.01 WHERE id=$1`, f.product)
	require.NoError(t, err)
	current, err := restarted.PreviewProcurementManagement(ctx, f.product, []int64{f.ids[0]})
	require.NoError(t, err)
	require.False(t, current.CanConfirm, "saved authorization is not a cached green result")
	_, err = f.db.ExecContext(ctx, `UPDATE groups SET rate_multiplier=2 WHERE id=$1`, f.product)
	require.NoError(t, err)
	mapping, err := restarted.SetProcurementSourceMappingEnabled(ctx, input.Scopes[0].SourceMapping.ID, input.Scopes[0].SourceMapping.Revision, false, true)
	require.NoError(t, err)
	current, err = restarted.PreviewProcurementManagement(ctx, f.product, []int64{f.ids[0]})
	require.NoError(t, err)
	require.False(t, current.CanConfirm)
	mapping, err = restarted.SetProcurementSourceMappingEnabled(ctx, mapping.ID, mapping.Revision, true, true)
	require.NoError(t, err)
	old, err := restarted.PreviewProcurementManagement(ctx, f.product, []int64{f.ids[0]})
	require.NoError(t, err)
	require.False(t, old.CanConfirm, "changed registration is not silently reauthorized")
	input.Scopes[0].SourceMapping = service.ProcurementSourceObservationSelection{ID: mapping.ID, Revision: mapping.Revision, GroupRevision: mapping.SourceGroupRevision, SiteRevision: mapping.SiteRevision}
	fresh, err := restarted.PreviewProcurementManagement(ctx, f.product, []int64{f.ids[0]}, input)
	require.NoError(t, err)
	require.True(t, fresh.CanConfirm)
	saved, err = restarted.SaveProcurementManagement(ctx, f.product, scopeManagementCommand(fresh))
	require.NoError(t, err)
	require.Equal(t, input.Scopes, saved.Scopes)
	require.Equal(t, int64(2), saved.Revision)
	// A caller cannot mutate retained authority through the returned object.
	saved.Scopes[0].Request.PublicModel = "caller-mutated"
	read, err = restarted.ReadProcurementManagement(ctx, f.product)
	require.NoError(t, err)
	require.Equal(t, "sol", read.Scopes[0].Request.PublicModel)
	bindings := newAccountRepositoryWithSQL(f.client, f.db, nil)
	require.NoError(t, bindings.RemoveFromGroup(ctx, f.ids[0], f.product))
	removed, err := restarted.ReadProcurementManagement(ctx, f.product)
	require.NoError(t, err)
	require.Equal(t, read.Scopes, removed.Scopes)
	require.Zero(t, removed.CurrentOwned)
	missing, err := restarted.PreviewProcurementManagement(ctx, f.product, []int64{f.ids[0]})
	require.NoError(t, err)
	require.False(t, missing.CanConfirm)
	require.Contains(t, missing.Memberships[0].Reasons, "membership_missing")
	require.NoError(t, bindings.AddToGroup(ctx, f.ids[0], f.product, 7))
	before := f.preserved(t)
	_, err = f.db.ExecContext(ctx, `INSERT INTO settings(key,value) VALUES($1,'broken')`, service.ProcurementCatalogSettingKey)
	require.NoError(t, err)
	read, err = restarted.ReadProcurementManagement(ctx, f.product)
	require.NoError(t, err)
	require.Equal(t, "saved", read.ScopeState)
	manual, err := restarted.SaveProcurementManagement(ctx, f.product, &service.ProcurementManagementCommand{Version: 1, Mode: "manual", ExpectedRevision: read.Revision})
	require.NoError(t, err)
	require.Equal(t, 1, manual.Version)
	require.Empty(t, manual.Scopes)
	require.Empty(t, manual.ScopeState)
	require.Equal(t, "manual", manual.Mode)
	_, err = f.db.ExecContext(ctx, `DELETE FROM settings WHERE key=$1`, service.ProcurementCatalogSettingKey)
	require.NoError(t, err)
	require.Equal(t, before, f.preserved(t), "leaving review never changes bindings, prices, models or protections")
}

func TestProcurementManagementScopeAuthorizationCorruptionRecovery(t *testing.T) {
	for _, raw := range []string{`[null]`, `[{"credentials":"do-not-disclose"}]`, `[{"source_mapping":{"id":1},"request":null}]`, `[{"source_mapping":{"id":1,"revision":1,"group_revision":1,"site_revision":1},"request":{"account_id":1,"public_model":"sol","scope":{"version":2,"protocol":"responses_http","stream":true,"model":"sol","service_tier":"unspecified","reasoning_effort":"unspecified","capability":"text","protocol_options":"do-not-disclose"}}}]`, `null`, `[]`, `{}`, ``} {
		t.Run(raw, func(t *testing.T) {
			f := newManagementFixture(t)
			ctx := t.Context()
			value := `{"version":2,"revision":4,"mode":"review","scopes":` + raw + `}`
			if raw == "null" || raw == "[]" || raw == "{}" || raw == "" {
				_, err := f.db.ExecContext(ctx, `ALTER TABLE groups DROP CONSTRAINT groups_procurement_management_contract`)
				require.NoError(t, err)
				if raw == "" {
					value = `{"version":2,"revision":4,"mode":"review"}`
				}
			}
			_, err := f.db.ExecContext(ctx, `UPDATE groups SET procurement_management=$2::jsonb WHERE id=$1`, f.product, value)
			require.NoError(t, err)
			read, err := f.repo.ReadProcurementManagement(ctx, f.product)
			require.NoError(t, err)
			require.Equal(t, "invalid", read.ScopeState)
			require.Empty(t, read.Scopes)
			public, err := json.Marshal(read)
			require.NoError(t, err)
			require.NotContains(t, string(public), "do-not-disclose")
			_, err = f.repo.PreviewProcurementManagement(ctx, f.product, []int64{f.ids[0]})
			require.ErrorIs(t, err, service.ErrProcurementManagementUnavailable)
			manual, err := f.repo.SaveProcurementManagement(ctx, f.product, &service.ProcurementManagementCommand{Version: 1, Mode: "manual", ExpectedRevision: 4})
			require.NoError(t, err)
			require.Equal(t, "manual", manual.Mode)
			require.Equal(t, int64(5), manual.Revision)
		})
	}
}

func TestProcurementManagementScopeAuthorizationMigration(t *testing.T) {
	ctx := t.Context()
	tx, err := integrationDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	_, err = tx.ExecContext(ctx, `CREATE TEMP TABLE groups(id BIGINT,procurement_management JSONB) ON COMMIT DROP; INSERT INTO groups VALUES(1,NULL),(2,'{"version":1,"revision":3,"mode":"review"}')`)
	require.NoError(t, err)
	legacy, err := migrations.FS.ReadFile("350_group_procurement_management.sql")
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, string(legacy))
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, `SAVEPOINT before_scoped_contract`)
	require.NoError(t, err)
	var before, after string
	const snapshot = `SELECT jsonb_agg(jsonb_build_array(id,ctid::text,xmin::text,procurement_management) ORDER BY id)::text FROM groups`
	require.NoError(t, tx.QueryRowContext(ctx, snapshot).Scan(&before))
	raw, err := migrations.FS.ReadFile("403_group_procurement_management_scopes.sql")
	require.NoError(t, err)
	for range 2 {
		_, err = tx.ExecContext(ctx, string(raw))
		require.NoError(t, err)
	}
	require.NoError(t, tx.QueryRowContext(ctx, snapshot).Scan(&after))
	require.Equal(t, before, after, "new and repeated migration must not rewrite original authorization")
	for _, value := range []string{`{"version":2,"revision":1,"mode":"review","scopes":[{}]}`, `{"version":1,"revision":1,"mode":"manual"}`} {
		_, err = tx.ExecContext(ctx, `UPDATE groups SET procurement_management=$1::jsonb WHERE id=1`, value)
		require.NoError(t, err)
	}
	for _, value := range []string{`{"version":1,"revision":1,"mode":"review","scopes":[{}]}`, `{"version":2,"revision":1,"mode":"review"}`, `{"version":2,"revision":1,"mode":"manual","scopes":[{}]}`, `{"version":2,"revision":1,"mode":"review","scopes":null}`, `{"version":2,"revision":1,"mode":"review","scopes":[]}`, `{"version":2,"revision":1,"mode":"review","scopes":{}}`, `{"version":2,"revision":0,"mode":"review","scopes":[{}]}`, `{"version":2,"revision":1,"mode":"review","scopes":[{}],"eligible":true}`} {
		_, err = tx.ExecContext(ctx, `SAVEPOINT invalid_scope_contract`)
		require.NoError(t, err)
		_, err = tx.ExecContext(ctx, `UPDATE groups SET procurement_management=$1::jsonb WHERE id=1`, value)
		require.Error(t, err, value)
		_, err = tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT invalid_scope_contract`)
		require.NoError(t, err)
	}
	tooMany, err := json.Marshal(map[string]any{"version": 2, "revision": 1, "mode": "review", "scopes": make([]any, 101)})
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, `SAVEPOINT too_many_scopes`)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, `UPDATE groups SET procurement_management=$1::jsonb WHERE id=1`, string(tooMany))
	require.Error(t, err)
	_, err = tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT too_many_scopes`)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT before_scoped_contract`)
	require.NoError(t, err)
	require.NoError(t, tx.QueryRowContext(ctx, snapshot).Scan(&after))
	require.Equal(t, before, after)
	_, err = tx.ExecContext(ctx, `UPDATE groups SET procurement_management='{"version":2,"revision":1,"mode":"review","scopes":[{}]}'::jsonb WHERE id=1`)
	require.Error(t, err, "transaction rollback restores the original v1 CHECK as well as data")
}

func TestProcurementAutomaticMembershipMigration(t *testing.T) {
	testProcurementMembershipMigration(t, false)
}

func TestProcurementApprovedSourcesMigration(t *testing.T) {
	testProcurementMembershipMigration(t, true)
}

func TestProcurementExpandedSourcesMigration(t *testing.T) {
	testProcurementMembershipMigration(t, true, true)
}

func testProcurementMembershipMigration(t *testing.T, discovery bool, expanded ...bool) {
	ctx := t.Context()
	tx, err := integrationDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	_, err = tx.ExecContext(ctx, `CREATE TEMP TABLE groups(id BIGINT,procurement_management JSONB) ON COMMIT DROP;
	 INSERT INTO groups VALUES(1,NULL),(2,'{"version":1,"revision":3,"mode":"review"}'),(3,'{"version":2,"revision":4,"mode":"review","scopes":[{}]}')`)
	require.NoError(t, err)
	previousName, currentName := "403_group_procurement_management_scopes.sql", "406_group_procurement_automatic_members.sql"
	if discovery {
		previousName, currentName = currentName, "407_group_procurement_source_discovery.sql"
	}
	scaled := len(expanded) == 1 && expanded[0]
	if scaled {
		previousName, currentName = currentName, "408_group_procurement_expanded_sources.sql"
	}
	previous, err := migrations.FS.ReadFile(previousName)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, string(previous))
	require.NoError(t, err)
	if discovery {
		_, err = tx.ExecContext(ctx, `INSERT INTO groups VALUES(4,'{"version":3,"revision":5,"mode":"auto","scopes":[{}]}')`)
		require.NoError(t, err)
	}
	if scaled {
		_, err = tx.ExecContext(ctx, `INSERT INTO groups VALUES(5,'{"version":4,"revision":6,"mode":"auto","scopes":[{}],"approved_source_group_ids":[7]}')`)
		require.NoError(t, err)
	}
	const snapshot = `SELECT jsonb_agg(jsonb_build_array(id,ctid::text,xmin::text,procurement_management) ORDER BY id)::text FROM groups`
	var before, after string
	require.NoError(t, tx.QueryRowContext(ctx, snapshot).Scan(&before))
	raw, err := migrations.FS.ReadFile(currentName)
	require.NoError(t, err)
	for range 2 {
		_, err = tx.ExecContext(ctx, string(raw))
		require.NoError(t, err)
	}
	require.NoError(t, tx.QueryRowContext(ctx, snapshot).Scan(&after))
	require.Equal(t, before, after, "migration and reapplication preserve legacy rows, including MVCC identity")
	for _, value := range []string{`{"version":3,"revision":5,"mode":"review","scopes":[{}]}`, `{"version":3,"revision":5,"mode":"auto","scopes":[]}`, `{"version":3,"revision":5,"mode":"auto","scopes":[{}],"dispatchable":true}`} {
		_, err = tx.ExecContext(ctx, `SAVEPOINT invalid_auto_contract`)
		require.NoError(t, err)
		_, err = tx.ExecContext(ctx, `UPDATE groups SET procurement_management=$1::jsonb WHERE id=1`, value)
		require.Error(t, err, value)
		_, err = tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT invalid_auto_contract`)
		require.NoError(t, err)
	}
	if discovery {
		for _, value := range []string{`{"version":4,"revision":5,"mode":"auto","scopes":[{}]}`, `{"version":4,"revision":5,"mode":"auto","scopes":[{}],"approved_source_group_ids":[]}`, `{"version":4,"revision":5,"mode":"auto","scopes":[{}],"approved_source_group_ids":null}`} {
			_, err = tx.ExecContext(ctx, `SAVEPOINT invalid_discovery`)
			require.NoError(t, err)
			_, err = tx.ExecContext(ctx, `UPDATE groups SET procurement_management=$1::jsonb WHERE id=1`, value)
			require.Error(t, err)
			_, err = tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT invalid_discovery`)
			require.NoError(t, err)
		}
	}
	active := `{"version":3,"revision":5,"mode":"auto","scopes":[{}]}`
	if discovery {
		active = `{"version":4,"revision":5,"mode":"auto","scopes":[{}],"approved_source_group_ids":[7]}`
	}
	if scaled {
		active = `{"version":5,"revision":5,"mode":"auto","scopes":[{}],"approved_source_group_ids":[7]}`
	}
	_, err = tx.ExecContext(ctx, `UPDATE groups SET procurement_management=$1::jsonb WHERE id=1`, active)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, `SAVEPOINT old_contract`)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, string(previous))
	require.Error(t, err, "the old contract must reject active automatic authority instead of silently discarding it")
	_, err = tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT old_contract`)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, `UPDATE groups SET procurement_management='{"version":1,"revision":6,"mode":"manual"}' WHERE id=1`)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, string(previous))
	require.NoError(t, err, "explicit manual recovery permits the old v1/v2 contract")
}

func TestProcurementManagementScopeAuthorizationSharedLocalGroup(t *testing.T) {
	f := newManagementFixture(t)
	ctx := t.Context()
	first := f.sourceScope(t)
	second := f.sourceScopeForGroup(t, f.ids[1], "43")
	for i, scope := range []*service.ProcurementManagementEvidence{&first, &second} {
		m, err := f.repo.GetProcurementSourceMapping(ctx, scope.Scopes[0].SourceMapping.ID)
		require.NoError(t, err)
		require.Equal(t, f.source, m.LocalGroupID)
		require.Equal(t, "member-review", m.SiteCode)
		require.Equal(t, fmt.Sprint(42+i), m.ExternalGroupID)
		require.Equal(t, f.ids[i], m.AccountID)
		scope.Scopes[0].SourceMapping = service.ProcurementSourceObservationSelection{ID: m.ID, Revision: m.Revision, GroupRevision: m.SourceGroupRevision, SiteRevision: m.SiteRevision}
	}
	before := f.reviewSnapshot(t)
	_, err := f.repo.CreateProcurementSourceMapping(ctx, domain.ProcurementSourceMappingCommand{Version: 1, SiteCode: "member-review", SiteName: "Member review", Platform: "openai", ExternalGroupID: "43", LocalGroupID: f.source, AccountID: f.ids[0], Confirm: true})
	require.ErrorIs(t, err, service.ErrProcurementSourceMappingConflict)
	p, err := f.repo.PreviewProcurementManagement(ctx, f.product, f.ids[:1], first)
	require.NoError(t, err)
	require.True(t, p.CanConfirm)
	require.Equal(t, first.Scopes, p.Scopes)
	require.Equal(t, before, f.reviewSnapshot(t), "neither a rejected registration nor a preview may change the product")
	saved, err := f.repo.SaveProcurementManagement(ctx, f.product, scopeManagementCommand(p))
	require.NoError(t, err)
	require.Equal(t, 1, saved.CurrentOwned)
	require.Equal(t, first.Scopes, f.reviewSaved(t).Scopes)
	var untouched bool
	require.NoError(t, f.db.QueryRowContext(ctx, `SELECT ownership IS NULL FROM account_groups WHERE group_id=$1 AND account_id=$2`, f.product, f.ids[1]).Scan(&untouched))
	require.True(t, untouched, "shared local group does not grant authority for the other account")
	_, err = f.repo.PreviewProcurementManagement(ctx, f.product, f.ids[:2])
	require.ErrorIs(t, err, service.ErrProcurementManagementConflict, "inherited authority cannot include the other fixed group")

	both := service.ProcurementManagementEvidence{Scopes: append(saved.Scopes, second.Scopes...)}
	p, err = f.repo.PreviewProcurementManagement(ctx, f.product, f.ids[:2], both)
	require.NoError(t, err)
	require.True(t, p.CanConfirm)
	require.Equal(t, first.Scopes, f.reviewSaved(t).Scopes, "the second group still needs explicit confirmation")
	saved, err = f.repo.SaveProcurementManagement(ctx, f.product, scopeManagementCommand(p))
	require.NoError(t, err)
	require.Equal(t, "review", saved.Mode)
	require.Equal(t, 2, saved.CurrentOwned)
	require.ElementsMatch(t, both.Scopes, f.reviewSaved(t).Scopes)
}

func TestProcurementManagementScopeAuthorizationSubset(t *testing.T) {
	f := newManagementFixture(t)
	ctx := t.Context()
	first := f.sourceScope(t)
	second := f.sourceScopeForGroup(t, f.ids[1], "42")
	for _, entry := range []*service.ProcurementManagementEvidence{&first, &second} {
		m, err := f.repo.GetProcurementSourceMapping(ctx, entry.Scopes[0].SourceMapping.ID)
		require.NoError(t, err)
		entry.Scopes[0].SourceMapping = service.ProcurementSourceObservationSelection{ID: m.ID, Revision: m.Revision, GroupRevision: m.SourceGroupRevision, SiteRevision: m.SiteRevision}
	}
	input := service.ProcurementManagementEvidence{Scopes: append(first.Scopes, second.Scopes...)}
	p, err := f.repo.PreviewProcurementManagement(ctx, f.product, f.ids[:2], input)
	require.NoError(t, err)
	require.True(t, p.CanConfirm)
	saved, err := f.repo.SaveProcurementManagement(ctx, f.product, scopeManagementCommand(p))
	require.NoError(t, err)
	require.Len(t, saved.Scopes, 2)
	partial, err := f.repo.PreviewProcurementManagement(ctx, f.product, []int64{f.ids[1]})
	require.NoError(t, err)
	require.True(t, partial.CanConfirm)
	require.Len(t, partial.Scopes, 1)
	require.Equal(t, f.ids[1], partial.Scopes[0].Request.AccountID)
	saved, err = f.repo.SaveProcurementManagement(ctx, f.product, scopeManagementCommand(partial))
	require.NoError(t, err)
	require.Len(t, saved.Scopes, 1)
	require.Equal(t, 1, saved.CurrentOwned)
	require.Equal(t, 1, saved.RetainedOwned)
}

func (f managementFixture) reviewSnapshot(t *testing.T) string {
	t.Helper()
	var raw string
	require.NoError(t, f.db.QueryRowContext(t.Context(), `SELECT jsonb_build_object(
 'management',(SELECT procurement_management FROM groups WHERE id=$1),
 'bindings',(SELECT jsonb_agg(to_jsonb(a) ORDER BY account_id,group_id) FROM account_groups a),
 'outbox',(SELECT jsonb_agg(to_jsonb(e) ORDER BY id) FROM scheduler_outbox e),
 'sources',(SELECT jsonb_agg(to_jsonb(m) ORDER BY id) FROM procurement_supplier_group_accounts m))::text`, f.product).Scan(&raw))
	return raw + f.preserved(t)
}

func (f managementFixture) reviewSaved(t *testing.T) *service.ProcurementManagementPreview {
	t.Helper()
	before := f.reviewSnapshot(t)
	// A separately constructed repository reads only saved authority.
	restarted := assertions.Type[*channelRepository](t, NewChannelRepository(f.db))
	out, err := restarted.PreviewProcurementManagement(t.Context(), f.product, nil, service.ProcurementManagementEvidence{ReviewSaved: true})
	require.NoError(t, err)
	require.Equal(t, before, f.reviewSnapshot(t), "saved review must not change ownership, outbox, settings, probes, usage or authority")
	require.Equal(t, 3, out.Version)
	require.False(t, out.CanConfirm)
	require.Empty(t, out.Fingerprint, "read-only differences never issue a write confirmation")
	require.False(t, out.ReadCompletedAt.Before(out.ObservedAt))
	require.NotNil(t, out.Reconciliation)
	require.Equal(t, "saved_review_authority", out.Reconciliation.Scope)
	require.Equal(t, "not_evaluated", out.Reconciliation.Qualification)
	require.False(t, out.Reconciliation.CanApply)
	require.False(t, out.Reconciliation.Dispatchable)
	require.Equal(t, out.State.Scopes, out.Scopes)
	require.Len(t, out.Reconciliation.Changes, len(out.Memberships))
	for _, change := range out.Reconciliation.Changes {
		require.NotEmpty(t, change.Checks)
		for _, check := range change.Checks {
			require.Equal(t, change.AccountID, out.Scopes[check.ScopeIndex].Request.AccountID)
			if check.Review != nil {
				require.Equal(t, "not_evaluated", check.Review.Qualification)
				require.False(t, check.Review.SourceObservation.Dispatchable)
			}
		}
	}
	return out
}

func TestProcurementManagementSavedReviewLifecycle(t *testing.T) {
	f := newManagementFixture(t)
	ctx := t.Context()
	_, err := f.repo.PreviewProcurementManagement(ctx, f.product, nil, service.ProcurementManagementEvidence{ReviewSaved: true})
	require.ErrorIs(t, err, service.ErrProcurementManagementConflict, "manual products must not infer review authority")
	input := f.sourceScope(t)
	second := input.Scopes[0]
	second.Request.Scope.Stream = false
	input.Scopes = append(input.Scopes, second)
	preview, err := f.repo.PreviewProcurementManagement(ctx, f.product, []int64{f.ids[0]}, input)
	require.NoError(t, err)
	require.True(t, preview.CanConfirm)
	_, err = f.repo.SaveProcurementManagement(ctx, f.product, scopeManagementCommand(preview))
	require.NoError(t, err)
	out := f.reviewSaved(t)
	require.Len(t, out.Reconciliation.Changes, 1)
	change := out.Reconciliation.Changes[0]
	require.Equal(t, "retain", change.Operation)
	require.Equal(t, "pass", change.GateState)
	require.Equal(t, "current_revision", change.MembershipState)
	require.Len(t, change.Checks, 2, "all authorized scopes must participate, not only one green sample")
	_, err = f.db.ExecContext(ctx, `UPDATE groups SET rate_multiplier=0.01 WHERE id=$1`, f.product)
	require.NoError(t, err)
	out = f.reviewSaved(t)
	require.Equal(t, "withdraw", out.Reconciliation.Changes[0].Operation)
	require.Equal(t, "fail", out.Reconciliation.Changes[0].GateState)
	_, err = f.db.ExecContext(ctx, `UPDATE groups SET rate_multiplier=2 WHERE id=$1`, f.product)
	require.NoError(t, err)
	require.Equal(t, "retain", f.reviewSaved(t).Reconciliation.Changes[0].Operation)
	bindings := newAccountRepositoryWithSQL(f.client, f.db, nil)
	require.NoError(t, bindings.RemoveFromGroup(ctx, f.ids[0], f.product))
	out = f.reviewSaved(t)
	require.Equal(t, "restore", out.Reconciliation.Changes[0].Operation)
	require.Equal(t, "missing", out.Reconciliation.Changes[0].MembershipState)
	require.Equal(t, preview.Scopes, out.State.Scopes, "ordinary removal must retain saved review authority")
	require.NoError(t, bindings.AddToGroup(ctx, f.ids[0], f.product, 7))
	out = f.reviewSaved(t)
	require.Equal(t, "protected", out.Reconciliation.Changes[0].Operation)
	require.Equal(t, "manual_membership", out.Reconciliation.Changes[0].Reason)
	_, err = f.db.ExecContext(ctx, `UPDATE account_groups SET ownership='{"version":1,"kind":"procurement","revision":2}' WHERE account_id=$1 AND group_id=$2`, f.ids[0], f.product)
	require.NoError(t, err)
	out = f.reviewSaved(t)
	require.Equal(t, "protected", out.Reconciliation.Changes[0].Operation)
	require.Equal(t, "other_revision", out.Reconciliation.Changes[0].Reason)
	_, err = f.db.ExecContext(ctx, `UPDATE account_groups SET ownership='{"version":1,"kind":"procurement","revision":1}' WHERE account_id=$1 AND group_id=$2;`, f.ids[0], f.product)
	require.NoError(t, err)
	_, err = f.db.ExecContext(ctx, `UPDATE accounts SET schedulable=false WHERE id=$1`, f.ids[0])
	require.NoError(t, err)
	out = f.reviewSaved(t)
	require.Equal(t, "protected", out.Reconciliation.Changes[0].Operation)
	require.Contains(t, out.Memberships[0].Protections, "manual_restriction")
}

func TestProcurementManagementSavedReviewFailureAndRecovery(t *testing.T) {
	f := newManagementFixture(t)
	ctx := t.Context()
	input := f.sourceScope(t)
	preview, err := f.repo.PreviewProcurementManagement(ctx, f.product, []int64{f.ids[0]}, input)
	require.NoError(t, err)
	_, err = f.repo.SaveProcurementManagement(ctx, f.product, scopeManagementCommand(preview))
	require.NoError(t, err)
	before := f.reviewSnapshot(t)
	for _, evidence := range []service.ProcurementManagementEvidence{
		{ReviewSaved: true, Scopes: input.Scopes},
		{ReviewSaved: true, Scopes: []service.ProcurementMembershipScopeSelection{}},
	} {
		_, err := f.repo.PreviewProcurementManagement(ctx, f.product, nil, evidence)
		require.ErrorIs(t, err, service.ErrProcurementManagementInvalid)
	}
	_, err = f.repo.PreviewProcurementManagement(ctx, f.product, []int64{f.ids[0]}, service.ProcurementManagementEvidence{ReviewSaved: true})
	require.ErrorIs(t, err, service.ErrProcurementManagementInvalid)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = f.repo.PreviewProcurementManagement(cancelled, f.product, nil, service.ProcurementManagementEvidence{ReviewSaved: true})
	require.Error(t, err)
	require.Equal(t, before, f.reviewSnapshot(t))
	_, err = f.db.ExecContext(ctx, `INSERT INTO settings(key,value) VALUES($1,'broken') ON CONFLICT(key) DO UPDATE SET value='broken'`, service.ProcurementCatalogSettingKey)
	require.NoError(t, err)
	_, err = f.repo.PreviewProcurementManagement(ctx, f.product, nil, service.ProcurementManagementEvidence{ReviewSaved: true})
	require.Error(t, err, "a failed dependency must not return a partial green diff")
	_, err = f.db.ExecContext(ctx, `DELETE FROM settings WHERE key=$1`, service.ProcurementCatalogSettingKey)
	require.NoError(t, err)
	require.Equal(t, "retain", f.reviewSaved(t).Reconciliation.Changes[0].Operation)
	_, err = f.db.ExecContext(ctx, `UPDATE account_groups SET allowed_models='["other-model"]' WHERE account_id=$1 AND group_id=$2`, f.ids[0], f.product)
	require.NoError(t, err)
	modelRestricted := f.reviewSaved(t)
	require.Equal(t, "withdraw", modelRestricted.Reconciliation.Changes[0].Operation)
	require.Equal(t, "scope_model_not_allowed", modelRestricted.Reconciliation.Changes[0].Checks[0].Reason)
	_, err = f.db.ExecContext(ctx, `UPDATE account_groups SET allowed_models='["sol"]' WHERE account_id=$1 AND group_id=$2`, f.ids[0], f.product)
	require.NoError(t, err)
	require.Equal(t, "retain", f.reviewSaved(t).Reconciliation.Changes[0].Operation)
	_, err = f.db.ExecContext(ctx, `DELETE FROM procurement_supplier_group_accounts WHERE id=$1`, input.Scopes[0].SourceMapping.ID)
	require.NoError(t, err)
	out := f.reviewSaved(t)
	require.Equal(t, "unconfirmed", out.Reconciliation.Changes[0].Operation)
	require.Equal(t, "source_changed", out.Reconciliation.Changes[0].Checks[0].Reason)
	_, err = f.db.ExecContext(ctx, `ALTER TABLE groups DROP CONSTRAINT groups_procurement_management_contract`)
	require.NoError(t, err)
	_, err = f.db.ExecContext(ctx, `UPDATE groups SET procurement_management=jsonb_set(procurement_management,'{scopes}','null') WHERE id=$1`, f.product)
	require.NoError(t, err)
	_, err = f.repo.PreviewProcurementManagement(ctx, f.product, nil, service.ProcurementManagementEvidence{ReviewSaved: true})
	require.ErrorIs(t, err, service.ErrProcurementManagementConflict, "invalid authority cannot expand into a product-wide scan")
}

func TestProcurementManagementSavedReviewSnapshot(t *testing.T) {
	f := newManagementFixture(t)
	ctx := t.Context()
	input := f.sourceScope(t)
	second := input.Scopes[0]
	second.Request.Scope.Stream = false
	input.Scopes = append(input.Scopes, second)
	p, err := f.repo.PreviewProcurementManagement(ctx, f.product, []int64{f.ids[0]}, input)
	require.NoError(t, err)
	_, err = f.repo.SaveProcurementManagement(ctx, f.product, scopeManagementCommand(p))
	require.NoError(t, err)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	// The pricing callback is inside the existing repeatable-read transaction.
	// Both scopes must see the same Group even after another writer commits.
	evaluator := func(ctx context.Context, price service.ProcurementComponentPriceInput) *service.ProcurementComponentPricePreview {
		once.Do(func() { close(entered); <-release })
		return nil
	}
	type result struct {
		preview *service.ProcurementManagementPreview
		err     error
	}
	done := make(chan result, 1)
	go func() {
		out, err := f.repo.PreviewProcurementManagement(ctx, f.product, nil, service.ProcurementManagementEvidence{ReviewSaved: true, Pricing: evaluator})
		done <- result{out, err}
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		close(release)
		t.Fatal("native scope evaluation did not enter the price callback")
	}
	_, updateErr := f.db.ExecContext(ctx, `UPDATE groups SET rate_multiplier=0.01 WHERE id=$1`, f.product)
	close(release)
	require.NoError(t, updateErr)
	var got result
	select {
	case got = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("snapshot review did not finish")
	}
	require.NoError(t, got.err)
	require.Equal(t, "retain", got.preview.Reconciliation.Changes[0].Operation, "a single response must not mix old and new product prices")
	require.Len(t, got.preview.Reconciliation.Changes[0].Checks, 2)
	require.Equal(t, "withdraw", f.reviewSaved(t).Reconciliation.Changes[0].Operation, "a new snapshot must observe the committed price")
}

func TestProcurementManagementSavedReviewExpiry(t *testing.T) {
	f := newManagementFixture(t)
	ctx := t.Context()
	input := f.sourceScope(t)
	p, err := f.repo.PreviewProcurementManagement(ctx, f.product, []int64{f.ids[0]}, input)
	require.NoError(t, err)
	_, err = f.repo.SaveProcurementManagement(ctx, f.product, scopeManagementCommand(p))
	require.NoError(t, err)
	before := f.reviewSnapshot(t)
	tx, err := f.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	var observed time.Time
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT clock_timestamp()-interval '31 seconds'`).Scan(&observed))
	out, err := buildProcurementManagementPreview(ctx, tx, f.product, nil, observed, service.ProcurementManagementEvidence{ReviewSaved: true})
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	require.False(t, out.ReadCompletedAt.Before(out.ExpiresAt))
	change := out.Reconciliation.Changes[0]
	require.Equal(t, "unconfirmed", change.Operation)
	require.Equal(t, "unknown", change.GateState)
	require.Equal(t, "scope_review_expired", change.Reason)
	for _, check := range change.Checks {
		require.Equal(t, "unknown", check.State)
		require.Equal(t, "scope_review_expired", check.Reason)
	}
	require.Equal(t, before, f.reviewSnapshot(t))
}

func (f managementFixture) reconciliationPreview(t *testing.T) *service.ProcurementManagementPreview {
	t.Helper()
	before := f.reviewSnapshot(t)
	out, err := f.repo.PreviewProcurementManagement(t.Context(), f.product, nil, service.ProcurementManagementEvidence{ReconcileSaved: true})
	require.NoError(t, err)
	require.Equal(t, before, f.reviewSnapshot(t), "confirmation preview itself must remain read-only")
	require.Equal(t, 4, out.Version)
	require.NotNil(t, out.Reconciliation)
	require.Equal(t, "not_evaluated", out.Reconciliation.Qualification)
	require.False(t, out.Reconciliation.Dispatchable)
	require.Equal(t, out.CanConfirm, out.Reconciliation.CanApply)
	return out
}

func reconciliationCommand(p *service.ProcurementManagementPreview) *service.ProcurementManagementCommand {
	return &service.ProcurementManagementCommand{Version: 3, Mode: "reconcile", ExpectedRevision: p.State.Revision, ObservedAt: p.ObservedAt, Fingerprint: p.Fingerprint}
}

func authorizeManagementScope(t *testing.T, f managementFixture) {
	t.Helper()
	input := f.sourceScope(t)
	p, err := f.repo.PreviewProcurementManagement(t.Context(), f.product, []int64{f.ids[0]}, input)
	require.NoError(t, err)
	_, err = f.repo.SaveProcurementManagement(t.Context(), f.product, scopeManagementCommand(p))
	require.NoError(t, err)
}

func (f managementFixture) reconciliationPreserved(t *testing.T) string {
	t.Helper()
	var raw string
	require.NoError(t, f.db.QueryRowContext(t.Context(), `SELECT jsonb_build_object(
 'product',(SELECT to_jsonb(g) FROM groups g WHERE id=$1),
 'accounts',(SELECT jsonb_agg(to_jsonb(a)-'ai_ops_revision' ORDER BY id) FROM accounts a),
 'other_memberships',(SELECT jsonb_agg(to_jsonb(g) ORDER BY account_id,group_id) FROM account_groups g WHERE group_id<>$1),
 'sources',(SELECT jsonb_agg(to_jsonb(m) ORDER BY id) FROM procurement_supplier_group_accounts m),
 'settings',(SELECT jsonb_agg(to_jsonb(s) ORDER BY key) FROM settings s),
 'plans',(SELECT jsonb_agg(to_jsonb(p) ORDER BY id) FROM scheduled_test_plans p),
 'states',(SELECT jsonb_agg(to_jsonb(s) ORDER BY plan_id) FROM account_quality_states s),
 'usage',(SELECT count(*) FROM usage_logs),
 'leases',(SELECT count(*) FROM monitoring_probe_budget_leases))::text`, f.product).Scan(&raw))
	return raw
}

func TestProcurementManagementReconciliationLifecycle(t *testing.T) {
	f := newManagementFixture(t)
	ctx := t.Context()
	_, err := f.repo.PreviewProcurementManagement(ctx, f.product, nil, service.ProcurementManagementEvidence{ReconcileSaved: true})
	require.ErrorIs(t, err, service.ErrProcurementManagementConflict)
	authorizeManagementScope(t, f)
	p := f.reconciliationPreview(t)
	require.False(t, p.CanConfirm, "all-retain reviews must not mint a write confirmation")
	require.Empty(t, p.Fingerprint)
	_, err = f.db.ExecContext(ctx, `UPDATE groups SET rate_multiplier=0.01 WHERE id=$1`, f.product)
	require.NoError(t, err)
	p = f.reconciliationPreview(t)
	require.True(t, p.CanConfirm)
	require.Equal(t, "withdraw", p.Reconciliation.Changes[0].Operation)
	_, err = f.db.ExecContext(ctx, `DELETE FROM scheduler_outbox`)
	require.NoError(t, err)
	before := f.reconciliationPreserved(t)
	var events int
	require.NoError(t, f.db.QueryRowContext(ctx, `SELECT count(*) FROM scheduler_outbox`).Scan(&events))
	state, err := f.repo.SaveProcurementManagement(ctx, f.product, reconciliationCommand(p))
	require.NoError(t, err)
	require.Equal(t, int64(1), state.Revision, "association changes do not replace the saved authorization")
	require.Zero(t, state.CurrentOwned)
	require.Equal(t, before, f.reconciliationPreserved(t))
	var actual int
	require.NoError(t, f.db.QueryRowContext(ctx, `SELECT count(*) FROM scheduler_outbox`).Scan(&actual))
	require.Equal(t, events+1, actual)
	_, err = f.repo.SaveProcurementManagement(ctx, f.product, reconciliationCommand(p))
	require.ErrorIs(t, err, service.ErrProcurementManagementConflict, "old confirmation must not replay")
	_, err = f.db.ExecContext(ctx, `UPDATE groups SET rate_multiplier=2 WHERE id=$1`, f.product)
	require.NoError(t, err)
	// Restarted repository must derive restoration solely from persisted scopes.
	f.repo = assertions.Type[*channelRepository](t, NewChannelRepository(f.db))
	p = f.reconciliationPreview(t)
	require.True(t, p.CanConfirm)
	change := p.Reconciliation.Changes[0]
	require.Equal(t, "restore", change.Operation)
	require.Equal(t, 50, *change.RestorePriority)
	require.Equal(t, []string{"sol"}, change.RestoreAllowedModels)
	before = f.reconciliationPreserved(t)
	state, err = f.repo.SaveProcurementManagement(ctx, f.product, reconciliationCommand(p))
	require.NoError(t, err)
	require.Equal(t, 1, state.CurrentOwned)
	require.Equal(t, p.State.Scopes, state.Scopes)
	require.Equal(t, before, f.reconciliationPreserved(t))
	var priority int
	var models, owner string
	require.NoError(t, f.db.QueryRowContext(ctx, `SELECT priority,allowed_models::text,ownership::text FROM account_groups WHERE account_id=$1 AND group_id=$2`, f.ids[0], f.product).Scan(&priority, &models, &owner))
	require.Equal(t, 50, priority)
	require.JSONEq(t, `["sol"]`, models, "restoration must never turn a bounded scope into an unrestricted account")
	require.JSONEq(t, `{"version":1,"kind":"procurement","revision":1}`, owner)
	require.NoError(t, f.db.QueryRowContext(ctx, `SELECT count(*) FROM scheduler_outbox`).Scan(&actual))
	require.Equal(t, events+2, actual, "each committed delta emits one native account/bucket refresh event")
	require.False(t, f.reconciliationPreview(t).CanConfirm)
	_, err = f.repo.SaveProcurementManagement(ctx, f.product, reconciliationCommand(p))
	require.ErrorIs(t, err, service.ErrProcurementManagementConflict)
}

func TestProcurementManagementConfirmationStability(t *testing.T) {
	for _, count := range []int{1, 2} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			f := newManagementFixture(t)
			input := f.sourceScope(t)
			if count == 2 {
				second := input.Scopes[0]
				second.Request.Scope.Stream = false
				input.Scopes = append(input.Scopes, second)
			}
			p, err := f.repo.PreviewProcurementManagement(t.Context(), f.product, []int64{f.ids[0]}, input)
			require.NoError(t, err)
			for range 24 {
				tx, err := f.db.BeginTx(t.Context(), &sql.TxOptions{Isolation: sql.LevelSerializable})
				require.NoError(t, err)
				var locked int64
				require.NoError(t, tx.QueryRowContext(t.Context(), `SELECT id FROM groups WHERE id=$1 FOR NO KEY UPDATE`, f.product).Scan(&locked))
				require.NoError(t, lockLiveAccountForGroupBindings(t.Context(), tx, f.ids[0]))
				next, readErr := buildProcurementManagementPreview(t.Context(), tx, f.product, []int64{f.ids[0]}, p.ObservedAt, input)
				require.NoError(t, tx.Rollback())
				require.NoError(t, readErr)
				if p.Fingerprint != next.Fingerprint {
					for _, row := range next.ScopeReviews {
						if row.Product != nil && row.Product.EvaluatedGates != nil {
							t.Logf("changed gates: state=%s reason=%s", row.Product.EvaluatedGates.State, row.Product.EvaluatedGates.Reason)
							for _, gate := range row.Product.EvaluatedGates.Gates {
								if gate.State != "pass" {
									t.Logf("changed gate %s: %s/%s", gate.Key, gate.State, gate.Reason)
								}
							}
						}
					}
					a, b := *p, *next
					a.Fingerprint, b.Fingerprint = "", ""
					a.ScopeReviews, b.ScopeReviews = nil, nil
					a.ReadCompletedAt, b.ReadCompletedAt = time.Time{}, time.Time{}
					original, err := json.Marshal(a)
					require.NoError(t, err)
					current, err := json.Marshal(b)
					require.NoError(t, err)
					require.JSONEq(t, string(original), string(current), "unchanged read projection must remain stable")
					require.Equal(t, p.Fingerprint, next.Fingerprint, "unchanged private evidence and gate outcomes must remain stable")
				}
			}
			_, err = f.repo.SaveProcurementManagement(t.Context(), f.product, scopeManagementCommand(p))
			require.NoError(t, err)
		})
	}
}

func TestProcurementManagementReconciliationRejectAndRecover(t *testing.T) {
	for _, mutation := range []string{"price", "source", "evidence", "manual", "other_revision", "protection", "model", "outbox", "cancel", "expired", "concurrent", "runtime"} {
		t.Run(mutation, func(t *testing.T) {
			f := newManagementFixture(t)
			ctx := t.Context()
			authorizeManagementScope(t, f)
			_, err := f.db.ExecContext(ctx, `UPDATE groups SET rate_multiplier=0.01 WHERE id=$1`, f.product)
			require.NoError(t, err)
			p := f.reconciliationPreview(t)
			require.True(t, p.CanConfirm)
			command := reconciliationCommand(p)
			switch mutation {
			case "price":
				_, err = f.db.ExecContext(ctx, `UPDATE groups SET rate_multiplier=2 WHERE id=$1`, f.product)
			case "source":
				_, err = f.db.ExecContext(ctx, `UPDATE procurement_supplier_group_accounts SET enabled=false`)
			case "evidence":
				_, err = f.db.ExecContext(ctx, `UPDATE accounts SET extra=jsonb_set(extra,'{upstream_billing_probe,data,resolved_rate_multiplier}','0.6') WHERE id=$1`, f.ids[0])
			case "manual":
				_, err = f.db.ExecContext(ctx, `UPDATE account_groups SET ownership=NULL WHERE account_id=$1 AND group_id=$2`, f.ids[0], f.product)
			case "other_revision":
				_, err = f.db.ExecContext(ctx, `UPDATE account_groups SET ownership='{"version":1,"kind":"procurement","revision":2}' WHERE account_id=$1 AND group_id=$2`, f.ids[0], f.product)
			case "protection":
				_, err = f.db.ExecContext(ctx, `UPDATE accounts SET schedulable=false WHERE id=$1`, f.ids[0])
			case "model":
				_, err = f.db.ExecContext(ctx, `UPDATE account_groups SET allowed_models='["other"]' WHERE account_id=$1 AND group_id=$2`, f.ids[0], f.product)
			case "outbox":
				_, err = f.db.ExecContext(ctx, `CREATE FUNCTION reject_reconcile_event() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'reconcile outbox failed'; END $$; CREATE TRIGGER reject_reconcile_event BEFORE INSERT ON scheduler_outbox FOR EACH ROW EXECUTE FUNCTION reject_reconcile_event()`)
			case "cancel":
				cancelled, cancel := context.WithCancel(ctx)
				cancel()
				ctx = cancelled
			case "expired":
				command.ObservedAt = command.ObservedAt.Add(-time.Minute)
			case "concurrent":
				_, err = f.repo.SaveProcurementManagement(ctx, f.product, &service.ProcurementManagementCommand{Version: 1, Mode: "manual", ExpectedRevision: 1})
			case "runtime":
				_, err = f.db.ExecContext(ctx, `UPDATE accounts SET last_used_at=clock_timestamp(),updated_at=clock_timestamp() WHERE id=$1`, f.ids[0])
			}
			require.NoError(t, err)
			before := f.reviewSnapshot(t)
			_, err = f.repo.SaveProcurementManagement(ctx, f.product, command)
			switch mutation {
			case "runtime":
				require.NoError(t, err, "ordinary usage bookkeeping must not invalidate a confirmation")
				return
			case "outbox":
				require.ErrorContains(t, err, "reconcile outbox failed")
			case "cancel":
				require.ErrorIs(t, err, context.Canceled)
			default:
				require.ErrorIs(t, err, service.ErrProcurementManagementConflict)
			}
			require.Equal(t, before, f.reviewSnapshot(t), "failed confirmation must roll back all memberships, ownership, authority and notifications")
			if mutation == "outbox" {
				_, err = f.db.ExecContext(t.Context(), `DROP TRIGGER reject_reconcile_event ON scheduler_outbox; DROP FUNCTION reject_reconcile_event()`)
				require.NoError(t, err)
				recovered := f.reconciliationPreview(t)
				_, err = f.repo.SaveProcurementManagement(t.Context(), f.product, reconciliationCommand(recovered))
				require.NoError(t, err)
			}
		})
	}
}

func TestProcurementManagementReconciliationExpiryDuringWrite(t *testing.T) {
	f := newManagementFixture(t)
	ctx := t.Context()
	authorizeManagementScope(t, f)
	_, err := f.db.ExecContext(ctx, `UPDATE groups SET rate_multiplier=0.01 WHERE id=$1`, f.product)
	require.NoError(t, err)
	tx, err := f.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	var observed time.Time
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT clock_timestamp()-interval '28 seconds'`).Scan(&observed))
	p, err := buildProcurementManagementPreview(ctx, tx, f.product, nil, observed, service.ProcurementManagementEvidence{ReconcileSaved: true})
	require.NoError(t, err)
	require.True(t, p.CanConfirm)
	require.NoError(t, tx.Commit())
	_, err = f.db.ExecContext(ctx, `CREATE FUNCTION delay_reconcile_event() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_sleep(3); RETURN NEW; END $$; CREATE TRIGGER delay_reconcile_event BEFORE INSERT ON scheduler_outbox FOR EACH ROW EXECUTE FUNCTION delay_reconcile_event()`)
	require.NoError(t, err)
	before := f.reviewSnapshot(t)
	_, err = f.repo.SaveProcurementManagement(ctx, f.product, reconciliationCommand(p))
	require.ErrorIs(t, err, service.ErrProcurementManagementConflict)
	require.Equal(t, before, f.reviewSnapshot(t), "expiry in the actual notification write must roll back the entire delta")
}

func TestProcurementManagementReconciliationConcurrent(t *testing.T) {
	for _, operation := range []string{"withdraw", "restore"} {
		t.Run(operation, func(t *testing.T) {
			f := newManagementFixture(t)
			ctx := t.Context()
			authorizeManagementScope(t, f)
			var err error
			if operation == "withdraw" {
				_, err = f.db.ExecContext(ctx, `UPDATE groups SET rate_multiplier=0.01 WHERE id=$1`, f.product)
			} else {
				err = newAccountRepositoryWithSQL(f.client, f.db, nil).RemoveFromGroup(ctx, f.ids[0], f.product)
			}
			require.NoError(t, err)
			p := f.reconciliationPreview(t)
			require.True(t, p.CanConfirm)
			require.Equal(t, operation, p.Reconciliation.Changes[0].Operation)
			done := make(chan error, 2)
			for range 2 {
				go func() {
					_, err := f.repo.SaveProcurementManagement(ctx, f.product, reconciliationCommand(p))
					done <- err
				}()
			}
			successes := 0
			for range 2 {
				if err := <-done; err == nil {
					successes++
				} else {
					require.ErrorIs(t, err, service.ErrProcurementManagementConflict)
				}
			}
			require.Equal(t, 1, successes, "only one concurrent confirmation may commit")
			var events int
			require.NoError(t, f.db.QueryRowContext(ctx, `SELECT count(*) FROM scheduler_outbox WHERE event_type=$1`, service.SchedulerOutboxEventAccountBulkChanged).Scan(&events))
			require.Equal(t, 1, events)
		})
	}
}

func TestProcurementManagementReconciliationMixedAtomicDelta(t *testing.T) {
	for _, scenario := range []string{"protected", "unknown", "second_write_failure", "outbox_failure"} {
		t.Run(scenario, func(t *testing.T) {
			f := newManagementFixture(t)
			ctx := t.Context()
			input := service.ProcurementManagementEvidence{}
			for _, id := range f.ids {
				input.Scopes = append(input.Scopes, f.sourceScopeForGroup(t, id, "42").Scopes...)
			}
			for i := range input.Scopes {
				mapping, err := f.repo.GetProcurementSourceMapping(ctx, input.Scopes[i].SourceMapping.ID)
				require.NoError(t, err)
				input.Scopes[i].SourceMapping = service.ProcurementSourceObservationSelection{ID: mapping.ID, Revision: mapping.Revision, GroupRevision: mapping.SourceGroupRevision, SiteRevision: mapping.SiteRevision}
			}
			p, err := f.repo.PreviewProcurementManagement(ctx, f.product, f.ids, input)
			require.NoError(t, err)
			require.True(t, p.CanConfirm)
			_, err = f.repo.SaveProcurementManagement(ctx, f.product, scopeManagementCommand(p))
			require.NoError(t, err)
			require.NoError(t, newAccountRepositoryWithSQL(f.client, f.db, nil).RemoveFromGroup(ctx, f.ids[1], f.product))
			_, err = f.db.ExecContext(ctx, `UPDATE account_groups SET allowed_models='["other"]' WHERE account_id=$1 AND group_id=$2`, f.ids[0], f.product)
			require.NoError(t, err)
			if scenario == "unknown" {
				_, err = f.db.ExecContext(ctx, `UPDATE procurement_supplier_group_accounts SET revision=revision+1 WHERE account_id=$1`, f.ids[2])
			} else {
				_, err = f.db.ExecContext(ctx, `UPDATE accounts SET schedulable=false WHERE id=$1`, f.ids[2])
			}
			require.NoError(t, err)
			p = f.reconciliationPreview(t)
			require.True(t, p.CanConfirm, "unconfirmed or protected accounts must not block independent safe changes")
			require.Equal(t, "withdraw", p.Reconciliation.Changes[0].Operation)
			require.Equal(t, "restore", p.Reconciliation.Changes[1].Operation)
			if scenario == "unknown" {
				require.Equal(t, "unconfirmed", p.Reconciliation.Changes[2].Operation)
			} else {
				require.Equal(t, "protected", p.Reconciliation.Changes[2].Operation)
			}
			switch scenario {
			case "second_write_failure":
				_, err = f.db.ExecContext(ctx, `CREATE FUNCTION reject_reconcile_member() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'reconcile member failed'; END $$; CREATE TRIGGER reject_reconcile_member BEFORE INSERT ON account_groups FOR EACH ROW EXECUTE FUNCTION reject_reconcile_member()`)
			case "outbox_failure":
				_, err = f.db.ExecContext(ctx, `CREATE FUNCTION reject_reconcile_batch() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'reconcile batch failed'; END $$; CREATE TRIGGER reject_reconcile_batch BEFORE INSERT ON scheduler_outbox FOR EACH ROW EXECUTE FUNCTION reject_reconcile_batch()`)
			}
			require.NoError(t, err)
			before, preserved := f.reviewSnapshot(t), f.reconciliationPreserved(t)
			var third string
			require.NoError(t, f.db.QueryRowContext(ctx, `SELECT to_jsonb(ag)::text FROM account_groups ag WHERE account_id=$1 AND group_id=$2`, f.ids[2], f.product).Scan(&third))
			_, err = f.repo.SaveProcurementManagement(ctx, f.product, reconciliationCommand(p))
			if scenario == "second_write_failure" || scenario == "outbox_failure" {
				require.Error(t, err)
				require.Equal(t, before, f.reviewSnapshot(t), "second-write and notification failures must roll back the earlier removal too")
				return
			}
			require.NoError(t, err)
			require.Equal(t, preserved, f.reconciliationPreserved(t))
			var after string
			require.NoError(t, f.db.QueryRowContext(ctx, `SELECT to_jsonb(ag)::text FROM account_groups ag WHERE account_id=$1 AND group_id=$2`, f.ids[2], f.product).Scan(&after))
			require.Equal(t, third, after, "protected/unknown membership metadata must remain byte-for-byte unchanged")
			var payload string
			require.NoError(t, f.db.QueryRowContext(ctx, `SELECT payload::text FROM scheduler_outbox WHERE event_type=$1`, service.SchedulerOutboxEventAccountBulkChanged).Scan(&payload))
			require.JSONEq(t, fmt.Sprintf(`{"account_ids":[%d,%d],"group_ids":[%d]}`, f.ids[0], f.ids[1], f.product), payload)
		})
	}
}

func TestProcurementManagementReconciliationSchedulerPublication(t *testing.T) {
	f := newManagementFixture(t)
	ctx := t.Context()
	authorizeManagementScope(t, f)
	accounts := newAccountRepositoryWithSQL(f.client, f.db, nil)
	cache := NewSchedulerCache(testRedis(t))
	outbox := NewSchedulerOutboxRepository(f.db)
	cfg := &config.Config{RunMode: config.RunModeStandard}
	cfg.Gateway.Scheduling.OutboxPollIntervalSeconds = 1
	cfg.Gateway.Scheduling.FullRebuildIntervalSeconds = 0
	cfg.Gateway.Scheduling.DbFallbackEnabled = false
	scheduler := service.NewSchedulerSnapshotService(cache, outbox, accounts, newGroupRepositoryWithSQL(f.client, f.db), cfg)
	scheduler.Start()
	t.Cleanup(scheduler.Stop)
	maxID, err := outbox.MaxID(ctx)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		watermark, err := cache.GetOutboxWatermark(ctx)
		return err == nil && watermark >= maxID
	}, 10*time.Second, 50*time.Millisecond)
	_, err = f.db.ExecContext(ctx, `UPDATE groups SET rate_multiplier=0.01 WHERE id=$1`, f.product)
	require.NoError(t, err)
	p := f.reconciliationPreview(t)
	_, err = f.repo.SaveProcurementManagement(ctx, f.product, reconciliationCommand(p))
	require.NoError(t, err)
	withdrawalEvent, err := outbox.MaxID(ctx)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		watermark, err := cache.GetOutboxWatermark(ctx)
		if err != nil || watermark < withdrawalEvent {
			return false
		}
		account, err := cache.GetAccount(ctx, f.ids[0])
		if err != nil || account == nil {
			return false
		}
		for _, groupID := range account.GroupIDs {
			if groupID == f.product {
				return false
			}
		}
		return true
	}, 10*time.Second, 50*time.Millisecond, "removed memberships must disappear from the real Redis account snapshot")
	selected, _, err := scheduler.ListSchedulableAccounts(ctx, &f.product, service.PlatformOpenAI, false)
	require.NoError(t, err)
	for _, account := range selected {
		require.NotEqual(t, f.ids[0], account.ID, "the former product bucket must also exclude the withdrawn account")
	}
	_, err = f.db.ExecContext(ctx, `UPDATE groups SET rate_multiplier=2 WHERE id=$1`, f.product)
	require.NoError(t, err)
	p = f.reconciliationPreview(t)
	_, err = f.repo.SaveProcurementManagement(ctx, f.product, reconciliationCommand(p))
	require.NoError(t, err)
	restorationEvent, err := outbox.MaxID(ctx)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		watermark, err := cache.GetOutboxWatermark(ctx)
		if err != nil || watermark < restorationEvent {
			return false
		}
		account, err := cache.GetAccount(ctx, f.ids[0])
		if err != nil || account == nil {
			return false
		}
		for _, group := range account.AccountGroups {
			if group.GroupID == f.product {
				return group.Priority == 50 && len(group.AllowedModels) == 1 && group.AllowedModels[0] == "sol"
			}
		}
		return false
	}, 10*time.Second, 50*time.Millisecond, "restored memberships and exact model limits must reach the same live scheduler")
}
