//go:build integration

package repository_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/accounttimer"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestSupplyOverviewCurrentSalesPostgresHTTP(t *testing.T) {
	db, client := repository.UpstreamChannelsTestDatabase(t)
	ctx := t.Context()
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := db.ExecContext(ctx, query, args...)
		require.NoError(t, err)
	}
	insert := func(query string, args ...any) int64 {
		t.Helper()
		var id int64
		require.NoError(t, db.QueryRowContext(ctx, query+" RETURNING id", args...).Scan(&id))
		return id
	}
	group := func(name, platform string) int64 {
		return insert(`INSERT INTO groups(name,platform) VALUES($1,$2)`, name, platform)
	}
	user := insert(`INSERT INTO users(email,password_hash) VALUES('overview-owner@test.invalid','fixture')`)
	key := func(id int64) int64 {
		return insert(`INSERT INTO api_keys(user_id,group_id,key,name) VALUES($1,$2,$3,'fixture')`, user, id, fmt.Sprintf("local-only-%d", id))
	}
	claude, openai, gemini := group("Claude", "anthropic"), group("OpenAI", "openai"), group("Gemini", "gemini")
	source := group("Source only", "openai")
	group("No sales evidence", "openai")
	primary := key(claude)
	salesKey := key(openai)
	exec(`INSERT INTO api_key_groups(api_key_id,group_id) VALUES($1,$2),($1,$3)`, primary, openai, gemini)
	var accounts []int64
	for i := 0; i < 4; i++ {
		account := insert(`INSERT INTO accounts(name,platform,type,credentials,extra,schedulable) VALUES($1,$2,'apikey','{}','{}',true)`, fmt.Sprintf("account-%d", i), []string{"anthropic", "openai", "openai", "openai"}[i])
		accounts = append(accounts, account)
		exec(`INSERT INTO account_groups(account_id,group_id) VALUES($1,$2),($1,$3)`, account, []int64{claude, openai, openai, openai}[i], source)
	}
	exec(`UPDATE groups SET rate_multiplier=.20,profit_min_margin=.10,profit_safety_buffer=.05,
 model_allowlist='{"enabled":true,"models":["alpha","beta"]}' WHERE id=$1`, openai)
	exec(`UPDATE accounts SET rate_multiplier=.20 WHERE id=$1`, accounts[1])
	for i, quote := range []float64{.2, .04, .75} {
		exec(`UPDATE accounts SET extra=jsonb_build_object('upstream_billing_probe',jsonb_build_object('status','ok','received_at',now(),'last_attempt_at',now(),'fresh_until',now()+interval '1 hour','data',jsonb_build_object('billing_scope','token','peak_rate_enabled',false,'resolved_rate_multiplier',$2::float8))) WHERE id=$1`, accounts[i+1], quote)
	}
	exec(`INSERT INTO user_group_rate_multipliers(user_id,group_id,rate_multiplier) VALUES($1,$2,.1)`, user, openai)
	exec(`INSERT INTO usage_logs(user_id,api_key_id,account_id,request_id,model,requested_model,group_id,created_at) VALUES
 ($1,$2,$3,'first','local-wire','alpha',$4,now()),($1,$2,$3,'old','local-wire','old-model',$4,now()-interval '8 days')`, user, salesKey, accounts[1], openai)
	exec(`WITH others AS (INSERT INTO accounts(name,platform,type,credentials,extra,schedulable)
 SELECT 'other-'||n,'anthropic','apikey','{}','{}',true FROM generate_series(1,17) AS n RETURNING id)
 INSERT INTO scheduled_test_plans(account_id,model_id,cron_expression,enabled,max_results,auto_recover,pelican_config)
 SELECT id,'alpha' ,'0 * * * *',true,10,false,jsonb_build_object('question_kind','candy','quality',jsonb_build_object('action','observe_only','judge',jsonb_build_object('group_id',$1::bigint,'prompt','fixture-prompt'))) FROM others`, openai)
	exec(`INSERT INTO scheduled_test_plans(account_id,model_id,cron_expression,enabled,max_results,auto_recover,pelican_config) VALUES
 ($1,'beta','0 * * * *',true,10,false,'{"question_kind":"candy","model_ids":["alpha"],"quality":{"action":"remove_models","remove_models":["beta"]}}'),
 ($1,'beta','0 * * * *',true,10,false,NULL)`, accounts[1])
	paused := insert(`INSERT INTO scheduled_test_plans(account_id,model_id,cron_expression,enabled,max_results,auto_recover) VALUES($1,'beta','0 * * * *',false,10,false)`, accounts[2])
	exec(`INSERT INTO account_quality_states(plan_id,state) VALUES($1,jsonb_build_object('action','remove_groups','removed',jsonb_build_array(jsonb_build_object('group_id',$2::bigint))))`, paused, openai)
	h := admin.NewChannelHandler(service.NewChannelService(repository.NewChannelRepository(db), repository.NewGroupRepository(client, db), nil, nil, nil), nil, nil)
	r := gin.New()
	r.GET("/api/v1/admin/supply/overview", h.SupplyOverview)
	read := func(want ...int64) map[int64]service.SupplyOverviewProduct {
		t.Helper()
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/admin/supply/overview", nil))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		for _, sensitive := range []string{"overview-owner", "local-only-", "user_id", "credentials", "procurement_policy", "Source only", "fixture-prompt", "upstream_billing_probe", "local-wire"} {
			require.NotContains(t, w.Body.String(), sensitive)
		}
		var response struct {
			Data service.SupplyOverview `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
		require.False(t, response.Data.Dispatchable)
		require.Empty(t, response.Data.Failed)
		for _, n := range response.Data.Counts {
			require.Zero(t, n)
		}
		require.NotNil(t, response.Data.Products)
		var ids []int64
		products := map[int64]service.SupplyOverviewProduct{}
		for _, p := range response.Data.Products {
			ids = append(ids, p.ID)
			products[p.ID] = p
		}
		require.ElementsMatch(t, want, ids)
		return products
	}
	before := func() string {
		t.Helper()
		var snapshot string
		require.NoError(t, db.QueryRowContext(ctx, `SELECT jsonb_build_array(
            (SELECT jsonb_agg(to_jsonb(g) ORDER BY id) FROM groups g),
            (SELECT jsonb_agg(to_jsonb(ag) ORDER BY account_id, group_id) FROM account_groups ag),
            (SELECT count(*) FROM scheduled_test_plans), (SELECT count(*) FROM scheduler_outbox))::text`).Scan(&snapshot))
		return snapshot
	}
	original := before()
	products := read(claude, openai, gemini)
	require.Equal(t, original, before())
	require.Equal(t, "manual", products[openai].Management)
	require.Equal(t, "key", products[gemini].Downstream)
	require.EqualValues(t, 0, products[gemini].BoundAccounts)
	require.EqualValues(t, 1, products[claude].BoundAccounts)
	require.EqualValues(t, 3, products[openai].EnabledAccounts)

	risk := products[openai].Risks
	require.NotNil(t, risk)
	require.Nil(t, products[gemini].Risks.LastSource)
	require.NotNil(t, risk.LastSource)
	require.Equal(t, "pending", risk.LastSource.Status)
	require.Equal(t, "alpha", risk.LastSource.Model)
	require.Empty(t, risk.LastSource.SupplierGroupID)
	require.False(t, risk.Partial)
	require.Equal(t, 17, risk.JudgeRules)
	require.Equal(t, 1, risk.ConflictRules)
	require.Equal(t, 1, risk.ReboundRules)
	require.Equal(t, []service.SupplyModelCoverage{{Model: "alpha", Requests: 1, Promised: true, Supported: 3, Planned: 1}, {Model: "beta", Promised: true, Supported: 3}}, risk.Models)
	require.Equal(t, map[string][]int64{"alpha": accounts[2:], "beta": accounts[1:]}, risk.UnplannedAccounts)
	require.Equal(t, map[string][]int64{}, products[gemini].Risks.UnplannedAccounts)
	require.NotNil(t, risk.Price)
	require.InDelta(t, .17, risk.Price.Ceiling, .00001)
	require.InDelta(t, .085, risk.Price.LowestCeiling, .00001)
	require.Equal(t, 3, risk.Price.Excluded)
	require.Equal(t, 3, risk.Price.ExcludedAtLowest)
	require.Len(t, risk.Rates, 3)
	require.Equal(t, .04, *risk.Rates[1].Quote)
	require.Equal(t, 1.0, *risk.Rates[1].Effective)
	t.Run("immediate switch impact is a single snapshot, not independent backup evidence", func(t *testing.T) {
		r.GET("/api/v1/admin/supply/account-impact", h.SupplyAccountImpact)
		readImpact := func(status int, ids ...int64) service.SupplyAccountImpact {
			t.Helper()
			var parts []string
			for _, id := range ids {
				parts = append(parts, fmt.Sprint(id))
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/admin/supply/account-impact?ids="+strings.Join(parts, ","), nil))
			require.Equal(t, status, w.Code, w.Body.String())
			require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
			for _, secret := range []string{"auth_token", "credential", "requested_by", "Source only", "fixture-prompt", "pelican_config", "private-fixture", "local-only-"} {
				require.NotContains(t, w.Body.String(), secret)
			}
			var response struct {
				Data service.SupplyAccountImpact `json:"data"`
			}
			if status == 200 {
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
				require.Equal(t, ids, response.Data.AccountIDs)
				require.False(t, response.Data.ObservedAt.IsZero())
			} else {
				require.NotContains(t, w.Body.String(), "account_ids")
			}
			return response.Data
		}
		exec(`INSERT INTO account_schedulable_timers(account_id,action,version,execute_at,timezone,requested_by,status,next_attempt_at,recurrence,daily_time,reason) VALUES
   ($1,'open',2,now()+interval '1 day','UTC',7,'pending',now(),'daily','12:00','private-fixture'),
   ($1,'close',1,now()+interval '2 days','UTC',7,'pending',now(),'once','',''),
   ($2,'open',1,now()+interval '1 hour','UTC',7,'cancelled',now(),'once','','')`, accounts[1], accounts[2])
		stateBefore := func() string {
			var v string
			require.NoError(t, db.QueryRowContext(ctx, `SELECT jsonb_build_array((SELECT jsonb_agg(to_jsonb(a) ORDER BY id) FROM accounts a),
    (SELECT jsonb_agg(to_jsonb(s) ORDER BY plan_id) FROM account_quality_states s),
    (SELECT jsonb_agg(to_jsonb(t) ORDER BY account_id,action) FROM account_schedulable_timers t),
    (SELECT count(*) FROM account_schedulable_timer_audit))::text`).Scan(&v))
			return v + before()
		}
		saved := stateBefore()
		one := readImpact(200, accounts[1])
		require.Len(t, one.Products, 1)
		require.Equal(t, openai, one.Products[0].ID)
		require.Equal(t, 3, one.Products[0].Enabled)
		require.Equal(t, 2, one.Products[0].IfClosed)
		require.Equal(t, 3, one.Products[0].IfOpened)
		require.Len(t, one.Timers, 2)
		require.Equal(t, "daily", one.Timers[0].Recurrence)
		require.Equal(t, "once", one.Timers[1].Recurrence)
		require.Empty(t, one.Conflicts)
		require.False(t, one.HistoryIncomplete)
		all := readImpact(200, accounts...)
		require.Len(t, all.Products, 2)
		require.Len(t, all.Timers, 2)
		for _, p := range all.Products {
			require.Zero(t, p.IfClosed)
			require.Positive(t, p.Enabled)
		}
		require.Len(t, all.Conflicts, 1)
		require.Equal(t, paused, all.Conflicts[0].PlanID)
		require.Nil(t, all.Conflicts[0].RemovedAt)
		readImpact(404, accounts[1], 9999999)
		require.Equal(t, saved, stateBefore())
		t.Run("old guard may reopen selected accounts but never owns managed accounts", func(t *testing.T) {
			const key = "account_token_guard_config_v1"
			settings := repository.NewSettingRepository(client)
			set := func(config string) { require.NoError(t, settings.Set(ctx, key, config)) }
			other := group("Guard only", "openai")
			eligible := insert(`INSERT INTO accounts(name,platform,type,credentials,extra,schedulable) VALUES('Guard one','openai','oauth','{}','{}',false)`)
			failed := insert(`INSERT INTO accounts(name,platform,type,credentials,extra,status) VALUES('Guard two','openai','setup-token','{}','{}','error')`)
			exec(`INSERT INTO account_groups(account_id,group_id) VALUES($1,$3),($2,$3)`, eligible, failed, other)
			ids := []int64{failed, accounts[1], eligible}
			check := func(expected ...string) {
				t.Helper()
				snapshot := readImpact(200, ids...)
				require.Len(t, snapshot.Timers, 2)
				require.Equal(t, expected, []string{snapshot.Switches[0].GuardRestore, snapshot.Switches[1].GuardRestore, snapshot.Switches[2].GuardRestore})
				require.False(t, snapshot.Switches[2].Schedulable)
			}
			check("", "", "")
			set(fmt.Sprintf(`{"enabled":true,"auto_relogin":false,"group_ids":[%d]}`, source))
			check("", "", "")
			set(fmt.Sprintf(`{"enabled":true,"auto_relogin":false,"group_ids":[%d],"probe_model":"private-fixture"}`, other))
			before := stateBefore()
			check("possible", "", "possible")
			require.Equal(t, "possible", readImpact(200, eligible).Switches[0].GuardRestore)
			require.Equal(t, before, stateBefore())
			set(`{"enabled":true,"auto_relogin":false,"restore_schedulable":false}`)
			check("", "", "")
			set(`{"enabled":false,"restore_schedulable":true}`)
			check("", "", "")
			exec(`INSERT INTO account_token_guard_v2_accounts(account_id,enabled) VALUES($1,false)`, failed)
			set(`{"enabled":true,"auto_relogin":false}`)
			check("", "", "possible")
			set(`{"enabled":"private-fixture"}`)
			check("", "", "unknown")
			set(`{"enabled":true,"auto_relogin":false}`)
			exec(`UPDATE accounts SET status='disabled' WHERE id=$1`, eligible)
			check("", "", "")

			// Drive the original recovery with one in-process health response.
			// Only this explicit cycle may contact it, never the impact read.
			var probes atomic.Int32
			local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				probes.Add(1)
				_, _ = w.Write([]byte(`{"status":"active"}`))
			}))
			defer local.Close()
			repo := repository.NewAdminAccountRepository(client, db, nil)
			management := service.NewAdminService(&config.Config{}, nil, nil, repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, client, nil, nil, nil, nil, nil, nil, nil, nil, nil)
			guard := service.NewAccountTokenGuardService(settings, repository.NewAccountTokenGuardRepository(db), repo, management, nil)
			for i, restore := range []bool{false, true} {
				exec(`UPDATE accounts SET status='error', credentials='{"access_token":"private-fixture"}' WHERE id=$1`, eligible)
				require.NoError(t, repo.SetSchedulable(accounttimer.WithManualIntent(ctx, user), eligible, false))
				set(fmt.Sprintf(`{"enabled":true,"auto_relogin":false,"probe_endpoint":%q,"group_ids":[%d],"restore_schedulable":%t}`, local.URL, other, restore))
				cfg, err := guard.GetConfig(ctx)
				require.NoError(t, err)
				require.Equal(t, local.URL, cfg.ProbeEndpoint)
				selected := readImpact(200, eligible).Switches[0]
				require.Equal(t, restore, selected.GuardRestore == "possible")
				require.False(t, selected.Schedulable)
				require.Equal(t, int32(i), probes.Load())
				stats, err := guard.RunCycle(ctx, false)
				require.NoError(t, err)
				require.Equal(t, 1, stats.StateFixed)
				require.Zero(t, stats.Failed)
				observed := readImpact(200, eligible).Switches[0]
				require.True(t, observed.Active)
				require.Equal(t, restore, observed.Schedulable)
				var on bool
				var message, event string
				require.NoError(t, db.QueryRowContext(ctx, `SELECT s.schedulable,s.last_fix_result,e.detail FROM account_token_guard_states s JOIN account_token_guard_events e USING(account_id) WHERE s.account_id=$1 AND e.kind='state_fixed' ORDER BY e.id DESC LIMIT 1`, eligible).Scan(&on, &message, &event))
				require.Equal(t, restore, on)
				require.Equal(t, message, event)
				require.Contains(t, message, []string{"调度开关已关", "调度开关已开"}[i])
				require.Equal(t, int32(i+1), probes.Load())
				t.Logf("guard restore=%t switch=%t observed=%s", restore, on, message)
			}
			exec(`DELETE FROM settings WHERE key=$1`, key)
			exec(`DELETE FROM account_groups WHERE group_id=$1`, other)
			exec(`DELETE FROM accounts WHERE id IN ($1,$2)`, failed, eligible)
			exec(`DELETE FROM groups WHERE id=$1`, other)
		})
		// Ordinary removal affects only the membership selected in the editor.
		require.NotNil(t, one.GroupIDs)
		require.ElementsMatch(t, []int64{openai, source}, *one.GroupIDs)
		require.Nil(t, all.GroupIDs)
		t.Run("editing one membership preserves the other product, switch and both timers", func(t *testing.T) {
			repo := repository.NewAccountRepository(client, db, nil)
			other := group("Edit product", "openai")
			exec(`UPDATE groups SET profit_control_enabled=true WHERE id=$1`, other)
			require.NoError(t, repo.BindGroups(ctx, accounts[1], []int64{openai, source, other}))
			preview := readImpact(200, accounts[1])
			require.Len(t, preview.Products, 2)
			require.Equal(t, other, preview.Products[0].ID)
			require.Equal(t, 1, preview.Products[0].Enabled)
			require.Zero(t, preview.Products[0].IfClosed)
			require.Equal(t, 3, preview.Products[1].Enabled)
			require.NoError(t, repo.BindGroups(ctx, accounts[1], []int64{openai, source}))
			current := readImpact(200, accounts[1])
			require.Equal(t, one.GroupIDs, current.GroupIDs)
			require.Equal(t, one.Products, current.Products)
			require.Equal(t, one.Timers, current.Timers)
			require.Equal(t, one.Switches, current.Switches)
			var n int
			require.NoError(t, db.QueryRow(`SELECT count(*) FROM account_groups WHERE group_id=$1`, other).Scan(&n))
			require.Zero(t, n)
			exec(`UPDATE groups SET profit_control_enabled=false WHERE id=$1`, other)
			unassigned := insert(`INSERT INTO accounts(name,platform,type,credentials) VALUES('No membership','openai','apikey','{}')`)
			empty := readImpact(200, unassigned)
			require.NotNil(t, empty.GroupIDs)
			require.Equal(t, []int64{}, *empty.GroupIDs)
		})
		exec(`UPDATE accounts SET schedulable=false WHERE id=$1`, accounts[1])
		exec(`UPDATE accounts SET status='inactive' WHERE id=$1`, accounts[2])
		two := readImpact(200, accounts[1], accounts[2])
		require.Len(t, two.Products, 1)
		require.Equal(t, 1, two.Products[0].Enabled)
		require.Equal(t, 1, two.Products[0].IfClosed)
		require.Equal(t, 2, two.Products[0].IfOpened)
		require.Equal(t, []service.SupplyAccountSwitch{
			{AccountID: accounts[1], Active: true, Schedulable: false},
			{AccountID: accounts[2], Active: false, Schedulable: true},
		}, two.Switches)
		exec(`UPDATE accounts SET schedulable=true,status='active' WHERE id IN ($1,$2)`, accounts[1], accounts[2])
		for _, seconds := range []int{-3600, 0, 3600} {
			exec(`UPDATE account_quality_states SET state=jsonb_set(state,'{account_version}',to_jsonb(now()-interval '1 day')) WHERE plan_id=$1`, paused)
			exec(`UPDATE account_groups SET created_at=(SELECT (state->>'account_version')::timestamptz FROM account_quality_states WHERE plan_id=$1)+$2*interval '1 second' WHERE account_id=$3 AND group_id=$4`, paused, seconds, accounts[2], openai)
			one = readImpact(200, accounts[2])
			require.Len(t, one.Conflicts, 1)
			item := one.Conflicts[0]
			require.NotNil(t, item.RemovedAt)
			require.Equal(t, seconds, int(item.JoinedAt.Sub(*item.RemovedAt).Seconds()))
		}
		exec(`UPDATE account_quality_states SET state=jsonb_build_object('action','isolate_models','groups',state-'account_version') WHERE plan_id=$1`, paused)
		one = readImpact(200, accounts[2])
		require.Len(t, one.Conflicts, 1)
		require.Nil(t, one.Conflicts[0].RemovedAt)
		exec(`UPDATE account_quality_states SET state=state->'groups'||'{"future_field":true}'::jsonb WHERE plan_id=$1`, paused)
		require.True(t, readImpact(200, accounts[2]).HistoryIncomplete)
		exec(`UPDATE account_quality_states SET state=state-'future_field' WHERE plan_id=$1`, paused)
		exec(`UPDATE accounts SET deleted_at=now() WHERE id=$1`, accounts[2])
		readImpact(404, accounts[2])
		exec(`UPDATE accounts SET deleted_at=NULL WHERE id=$1`, accounts[2])

		// Exercise the original manual transactions, then go through a separate
		// admin GET. Even a same-value bulk write cancels both pending timers.
		repo := repository.NewAccountRepository(client, db, nil)
		manual := accounttimer.WithManualIntent(ctx, user)
		on := true
		n, err := repo.BulkUpdate(manual, []int64{accounts[1], accounts[2]}, service.AccountBulkUpdate{Schedulable: &on})
		require.NoError(t, err)
		require.EqualValues(t, 2, n)
		two = readImpact(200, accounts[2], accounts[1])
		require.Empty(t, two.Timers)
		require.Equal(t, []service.SupplyAccountSwitch{
			{AccountID: accounts[2], Active: true, Schedulable: true},
			{AccountID: accounts[1], Active: true, Schedulable: true},
		}, two.Switches)
		require.NoError(t, repo.SetSchedulable(manual, accounts[1], false))
		one = readImpact(200, accounts[1])
		require.Len(t, one.Switches, 1)
		require.False(t, one.Switches[0].Schedulable)
		require.Equal(t, 2, one.Products[0].Enabled)
		require.NoError(t, repo.SetSchedulable(manual, accounts[1], true))
		one = readImpact(200, accounts[1])
		require.True(t, one.Switches[0].Schedulable)
		require.Empty(t, one.Timers)

		// A performance release does not own the AI pause, cooldowns or switch.
		id := accounts[1]
		exec(`INSERT INTO account_performance_monitors(account_id,config,revision,pause_generation,paused) VALUES($1,'{"enabled":true}',4,2,true)`, id)
		exec(`INSERT INTO ai_ops_controls(account_id,ai_paused) VALUES($1,true)`, id)
		exec(`UPDATE accounts SET rate_limit_reset_at=now()+interval '1 hour',overload_until=now()+interval '1 hour',
 temp_unschedulable_until=now()+interval '1 hour',expires_at=now(),auto_pause_on_expired=true WHERE id=$1`, id)
		one = readImpact(200, id)
		require.ElementsMatch(t, []string{"performance", "ai", "expired", "limited", "overloaded", "cooldown"}, one.Switches[0].Holds)
		require.Equal(t, 3, one.Products[0].Enabled)
		require.NoError(t, repo.SetSchedulable(manual, id, false))
		monitor := repository.NewAccountPerformanceRepository(db, nil, &config.Config{})
		t.Cleanup(repository.RequireFixtureType[interface{ Stop() }](t, monitor).Stop)
		require.ErrorIs(t, monitor.Release(ctx, id, 4, 1, user), service.ErrPerformanceConflict)
		require.NoError(t, monitor.Release(ctx, id, 4, 2, user))
		one = readImpact(200, id)
		require.False(t, one.Switches[0].Schedulable)
		require.ElementsMatch(t, []string{"ai", "expired", "limited", "overloaded", "cooldown"}, one.Switches[0].Holds)
		metrics, err := monitor.Read(ctx, []int64{id}, time.Now())
		require.NoError(t, err)
		require.EqualValues(t, 5, metrics[id].Revision)
		require.EqualValues(t, 2, metrics[id].PauseGeneration)
		require.False(t, metrics[id].Config.Enabled || metrics[id].Paused)
		exec(`UPDATE ai_ops_controls SET ai_paused=false WHERE account_id=$1`, id)
		exec(`UPDATE accounts SET rate_limit_reset_at=now(),overload_until=now(),temp_unschedulable_until=now(),auto_pause_on_expired=false WHERE id=$1`, id)
		require.Empty(t, readImpact(200, id).Switches[0].Holds)
		require.NoError(t, repo.SetSchedulable(manual, id, true))
	})
	exec(`UPDATE accounts SET rate_multiplier=.12,extra=jsonb_set(extra,'{upstream_billing_probe,fresh_until}',to_jsonb(now())) WHERE id=$1`, accounts[2])
	risk = read(claude, openai, gemini)[openai].Risks
	require.Nil(t, risk.Rates[1].Quote)
	require.Equal(t, 2, risk.Price.Excluded)
	require.Equal(t, 3, risk.Price.ExcludedAtLowest)
	exec(`UPDATE accounts SET extra=jsonb_set(extra,'{upstream_billing_probe,last_attempt_at}',to_jsonb(now()+interval '1 day')) WHERE id=$1`, accounts[1])
	exec(`UPDATE scheduled_test_plans SET pelican_config=jsonb_set(pelican_config,'{quality,action}','"unknown_action"') WHERE account_id=$1 AND pelican_config IS NOT NULL`, accounts[1])
	risk = read(claude, openai, gemini)[openai].Risks
	require.True(t, risk.Partial)
	require.Nil(t, risk.Rates[0].Quote)
	require.Zero(t, risk.Models[0].Planned)
	require.Nil(t, risk.UnplannedAccounts)

	exec(`UPDATE scheduled_test_plans SET pelican_config=jsonb_set(pelican_config,'{quality,action}','"remove_models"') WHERE account_id=$1 AND pelican_config IS NOT NULL`, accounts[1])
	exec(`INSERT INTO usage_logs(user_id,api_key_id,account_id,request_id,model,requested_model,group_id,created_at)
 VALUES($1,$2,$3,'claude-1','local-wire','alpha',$4,now())`, user, primary, accounts[0], claude)
	t.Run("promised models retain their actual usage below the top twenty", func(t *testing.T) {
		exec(`UPDATE groups SET model_allowlist='{"enabled":true,"models":["hot-1","alpha","beta","unused","alpha"]}' WHERE id=$1`, openai)
		exec(`INSERT INTO usage_logs(user_id,api_key_id,account_id,request_id,model,requested_model,group_id,created_at)
 SELECT $1,$2,$3,'usage-'||m||'-'||n,'local-wire','hot-'||m,$4,now() FROM generate_series(1,20) m CROSS JOIN generate_series(1,4) n`, user, salesKey, accounts[1], openai)
		exec(`INSERT INTO usage_logs(user_id,api_key_id,account_id,request_id,model,requested_model,group_id,created_at) VALUES
 ($1,$2,$3,'beta-1','beta','',$4,now()),($1,$2,$3,'beta-2','local-wire','beta',$4,now()),
 ($1,$2,$3,'beta-3','local-wire','beta',$4,now()),($1,$2,$3,'old-usage','local-wire','alpha',$4,now()-interval '8 days'),
 ($1,$2,$3,'other-1','local-wire','other',$4,now()),($1,$2,$3,'other-2','local-wire','other',$4,now())`, user, salesKey, accounts[1], openai)
		unchanged := before()
		all := read(claude, openai, gemini)
		require.Equal(t, unchanged, before())
		require.Equal(t, []service.SupplyModelCoverage{{Model: "alpha", Requests: 1, Supported: 1}}, all[claude].Risks.Models)
		checks := all[openai].Risks
		require.True(t, checks.Partial)
		require.Len(t, checks.Models, 23)
		byName := map[string]service.SupplyModelCoverage{}
		for _, m := range checks.Models {
			byName[m.Model] = m
		}
		require.Len(t, byName, 23)
		require.NotContains(t, byName, "other")
		require.EqualValues(t, 3, byName["beta"].Requests, "rank 21")
		require.EqualValues(t, 1, byName["alpha"].Requests, "rank 23")
		require.EqualValues(t, 4, byName["hot-1"].Requests)
		require.True(t, byName["hot-1"].Promised)
		require.False(t, byName["hot-2"].Promised)
		require.Equal(t, service.SupplyModelCoverage{Model: "unused", Promised: true, Supported: 3}, byName["unused"])
		require.Equal(t, 1, byName["alpha"].Planned)
		require.Equal(t, accounts[2:], checks.UnplannedAccounts["alpha"])
		require.Equal(t, accounts[1:], checks.UnplannedAccounts["beta"])
		require.NotContains(t, checks.UnplannedAccounts, "hot-2")
		t.Logf("traffic: rows=%d rank21=%d rank23=%d unused=%d", len(checks.Models), byName["beta"].Requests, byName["alpha"].Requests, byName["unused"].Requests)
	})

	settings := repository.NewSettingRepository(client)
	require.NoError(t, settings.Set(ctx, service.SettingKeyAPIKeyMultiGroupEnabled, "off"))
	read(claude, openai)
	require.NoError(t, settings.Set(ctx, service.SettingKeyAPIKeyMultiGroupEnabled, "true"))
	exec(`UPDATE groups SET is_exclusive=true WHERE id=$1`, gemini)
	read(claude, openai)
	exec(`UPDATE users SET restrict_public_groups=true WHERE id=$1`, user)
	read()
	exec(`INSERT INTO user_allowed_groups(user_id,group_id) VALUES($1,$2),($1,$3)`, user, openai, gemini)
	read(openai, gemini)
	exec(`UPDATE api_keys SET quota=1,quota_used=1 WHERE id=$1`, primary)
	read(openai)
	exec(`UPDATE users SET status='disabled' WHERE id=$1`, user)
	read()
	exec(`UPDATE users SET status='active',restrict_public_groups=false WHERE id=$1`, user)
	exec(`UPDATE api_keys SET expires_at=now() WHERE group_id=$1`, openai)
	read()
	exec(`UPDATE api_keys SET expires_at=NULL,status='disabled' WHERE group_id=$1`, openai)
	read()
	exec(`UPDATE api_keys SET status='active',deleted_at=now() WHERE group_id=$1`, openai)
	read()
	exec(`UPDATE groups SET subscription_type='subscription' WHERE id=$1`, claude)
	sub := insert(`INSERT INTO user_subscriptions(user_id,group_id,starts_at,expires_at) VALUES($1,$2,now(),now()+interval '1 day')`, user, claude)
	products = read(claude)
	require.Equal(t, "subscription", products[claude].Downstream)
	exec(`UPDATE user_subscriptions SET starts_at=now()+interval '1 hour' WHERE id=$1`, sub)
	read()
	exec(`UPDATE user_subscriptions SET starts_at=now()-interval '1 day',expires_at=now() WHERE id=$1`, sub)
	read()
	exec(`UPDATE user_subscriptions SET expires_at=now()+interval '1 day',status='suspended' WHERE id=$1`, sub)
	read()
	exec(`UPDATE user_subscriptions SET status='active',deleted_at=now() WHERE id=$1`, sub)
	read()
	exec(`UPDATE api_keys SET quota=0 WHERE id=$1`, primary)
	read(openai, gemini) // A subscription key alone no longer represents a current subscription.
	policy := fmt.Sprintf(`{"version":6,"revision":1,"min_rate":null,"max_rate":null,"sources":{"account_ids":null},"buckets":{"codes":null},"quality":"not_required","availability":"not_required","source_group_ids":[%d,%d]}`, openai, source)
	planned := group("Policy only", "openai")
	exec(`UPDATE groups SET procurement_policy=$1::jsonb WHERE id=$2`, policy, planned)
	exec(`UPDATE groups SET profit_control_enabled=true WHERE id IN ($1,$2)`, claude, openai)
	products = read(claude, openai, gemini, planned)
	require.Equal(t, "none", products[planned].Downstream)
	require.Equal(t, "key", products[openai].Downstream)
	exec(`UPDATE groups SET status='inactive' WHERE id IN ($1,$2)`, planned, openai)
	exec(`UPDATE groups SET deleted_at=now() WHERE id=$1`, gemini)
	read(claude)
	exec(`UPDATE users SET deleted_at=now() WHERE id=$1`, user)
	exec(`UPDATE groups SET status='active',profit_control_enabled=false WHERE id IN ($1,$2)`, claude, openai)
	read()

	t.Run("bounded coverage does not invent a missing plan", func(t *testing.T) {
		exec(`UPDATE groups SET profit_control_enabled=true,model_allowlist='{"enabled":false,"models":["hidden"]}' WHERE id=$1`, claude)
		risk := read(claude)[claude].Risks
		require.False(t, risk.Partial)
		require.Len(t, risk.Models, 1)
		require.False(t, risk.Models[0].Promised)
		exec(`UPDATE groups SET model_allowlist='{"enabled":true,"models":["*","", " abc "]}' WHERE id=$1`, claude)
		risk = read(claude)[claude].Risks
		require.True(t, risk.Partial)
		require.Equal(t, []service.SupplyModelCoverage{{Model: "alpha", Requests: 1, Supported: 1}, {Model: "abc", Promised: true, Supported: 1}}, risk.Models)
		require.Equal(t, accounts[:1], risk.UnplannedAccounts["alpha"])
		exec(`UPDATE groups SET model_allowlist=jsonb_build_object('enabled',true,'models',
 (SELECT jsonb_agg('name-'||n ORDER BY n) FROM generate_series(1,102) n)) WHERE id=$1`, claude)
		risk = read(claude)[claude].Risks
		require.True(t, risk.Partial)
		require.Len(t, risk.Models, 100)
		require.Equal(t, "alpha", risk.Models[0].Model)
		require.Equal(t, "name-99", risk.Models[99].Model)
		require.Len(t, risk.UnplannedAccounts, 99)
		exec(`UPDATE groups SET model_allowlist=jsonb_set(model_allowlist,'{models}',(model_allowlist->'models')||'["alpha"]'::jsonb) WHERE id=$1`, claude)
		risk = read(claude)[claude].Risks
		require.Len(t, risk.Models, 100)
		require.True(t, risk.Models[0].Promised, "a popular model remains promised even when listed last")
		require.Equal(t, accounts[:1], risk.UnplannedAccounts["alpha"])
		// One observation rule per account. Place this product's actual plan
		// after the global limit, where a truncated read would miss it.
		exec(`WITH others AS (INSERT INTO accounts(name,platform,type,credentials,extra,schedulable)
 SELECT 'batch-'||n,'anthropic','apikey','{}','{}',true FROM generate_series(1,10000) n RETURNING id)
 INSERT INTO scheduled_test_plans(account_id,model_id,cron_expression,enabled,max_results,auto_recover,pelican_config)
 SELECT id,'other','0 * * * *',true,10,false,'{"question_kind":"candy","quality":{"action":"observe_only"}}'::jsonb FROM others`)
		exec(`INSERT INTO scheduled_test_plans(account_id,model_id,cron_expression,enabled,max_results,auto_recover,pelican_config)
 VALUES($1,'name-1','0 * * * *',true,10,false,'{"question_kind":"candy","quality":{"action":"observe_only"}}')`, accounts[0])
		risk = read(claude)[claude].Risks
		require.True(t, risk.Partial)
		require.Nil(t, risk.UnplannedAccounts)
		require.Zero(t, risk.Models[1].Planned, "the late plan was not read")
		require.EqualValues(t, 1, risk.Models[0].Requests)
	})
}
