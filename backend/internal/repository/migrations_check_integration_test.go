//go:build integration

package repository

import (
	"context"
	"database/sql"
	_ "embed"
	"net/url"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func newMigrationCheckDatabase(t *testing.T) *sql.DB {
	t.Helper()
	u, err := url.Parse(integrationPostgresDSN)
	require.NoError(t, err)
	name := "migration_check_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	_, err = integrationDB.Exec("CREATE DATABASE " + pq.QuoteIdentifier(name))
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := integrationDB.Exec("DROP DATABASE " + pq.QuoteIdentifier(name))
		require.NoError(t, err)
	})
	u.Path = "/" + name
	db, err := sql.Open("postgres", u.String())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	return db
}

// The shared integration harness applies the complete embedded set, including
// indexes introduced by the other PRs. Validate that real history unchanged.
func TestMigrationCheckCompleteCombinedSchema(t *testing.T) {
	var before, after string
	const journal = "SELECT json_agg(s ORDER BY filename)::text FROM schema_migrations s"
	require.NoError(t, integrationDB.QueryRow(journal).Scan(&before))
	require.NoError(t, CheckMigrations(t.Context(), integrationDB))
	require.NoError(t, integrationDB.QueryRow(journal).Scan(&after))
	require.Equal(t, before, after)
	var indexExists bool
	require.NoError(t, integrationDB.QueryRow("SELECT to_regclass('idx_accounts_upstream_cost_guard_scan') IS NOT NULL").Scan(&indexExists))
	require.True(t, indexExists)
}

func historicalMigrations(t *testing.T, include func(string) bool) fstest.MapFS {
	t.Helper()
	legacy := fstest.MapFS{}
	files, err := migrations.FS.ReadDir(".")
	require.NoError(t, err)
	for _, file := range files {
		if !include(file.Name()) || !strings.HasSuffix(file.Name(), ".sql") {
			continue
		}
		data, err := migrations.FS.ReadFile(file.Name())
		require.NoError(t, err)
		legacy[file.Name()] = &fstest.MapFile{Data: data}
	}
	return legacy
}

func TestMigrationOAuthAndSupportTicketStructures(t *testing.T) {
	ctx := t.Context()
	var before, after string
	journal := "SELECT json_agg(s ORDER BY filename)::text FROM schema_migrations s"
	require.NoError(t, integrationDB.QueryRowContext(ctx, journal).Scan(&before))
	require.NoError(t, CheckMigrations(ctx, integrationDB))
	require.NoError(t, integrationDB.QueryRowContext(ctx, journal).Scan(&after))
	require.Equal(t, before, after, "rechecking migrations must not change the journal")

	for _, name := range []string{
		"oauth_binding_history", "oauth_active_grants_by_app", "oauth_app_browser_hash_idx",
		"idx_support_ticket_ai_reviews_urgency", "idx_support_ticket_violations_user_created",
		"idx_support_ticket_penalty_events_user_id",
	} {
		var exists bool
		require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT to_regclass($1) IS NOT NULL", name).Scan(&exists))
		require.True(t, exists, "expected migration index %s", name)
	}
	for _, table := range []string{
		"support_ticket_ai_reviews", "support_ticket_violations", "support_ticket_penalty_events",
	} {
		var exists bool
		require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT to_regclass($1) IS NOT NULL", table).Scan(&exists))
		require.True(t, exists, "expected migration table %s", table)
	}
	var columnCount int
	require.NoError(t, integrationDB.QueryRowContext(ctx, `
		SELECT count(*) FROM information_schema.columns
		WHERE table_name='users' AND column_name = ANY($1)
	`, pq.Array([]string{"support_ticket_banned", "support_ticket_temp_banned_until", "support_ticket_penalty_stage"})).Scan(&columnCount))
	require.Equal(t, 3, columnCount)
	var defaults string
	require.NoError(t, integrationDB.QueryRowContext(ctx, `
		SELECT string_agg(column_name || '=' || COALESCE(column_default,''), ',' ORDER BY column_name)
		FROM information_schema.columns
		WHERE table_name='users' AND column_name = ANY($1)
	`, pq.Array([]string{"support_ticket_banned", "support_ticket_penalty_stage"})).Scan(&defaults))
	require.Contains(t, defaults, "support_ticket_banned=false")
	require.Contains(t, defaults, "support_ticket_penalty_stage=0")
	var aiReviewFK bool
	require.NoError(t, integrationDB.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM pg_constraint c
			JOIN pg_class child ON child.oid=c.conrelid
			JOIN pg_class parent ON parent.oid=c.confrelid
			WHERE child.relname='support_ticket_ai_reviews'
			  AND parent.relname='support_tickets' AND c.contype='f'
		)
	`).Scan(&aiReviewFK))
	require.True(t, aiReviewFK)
	var keyProbeCheck bool
	require.NoError(t, integrationDB.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM pg_constraint c
			JOIN pg_class r ON r.oid=c.conrelid
			WHERE r.relname='mature_providers' AND c.conname='mature_providers_auth_mode_check'
			  AND pg_get_constraintdef(c.oid) LIKE '%key_probe%'
		)
	`).Scan(&keyProbeCheck))
	require.True(t, keyProbeCheck)
}

func TestMigrationRechargeIndexesRetryAndLegacyOrders(t *testing.T) {
	ctx := t.Context()
	db := newMigrationCheckDatabase(t)
	const migration = "438_user_recharge_indexes_notx.sql"
	before := historicalMigrations(t, func(name string) bool { return name < "437_user_recharge_provenance.sql" })
	require.NoError(t, applyMigrationsFS(ctx, db, before))
	_, err := db.Exec(`INSERT INTO users(email,password_hash) VALUES ('order@example.invalid','fixture');
 INSERT INTO catfk_orders(trade_no,user_id,shop_url,goods_key,quantity,visitor_id,status,amount,redeemed_at)
 SELECT n::text,id,'shop','item',1,'visitor','redeemed',10,now() FROM users CROSS JOIN generate_series(1,2) n;
 INSERT INTO redeem_codes(code,type,value,status,used_by,used_at)
 SELECT 'credit-'||n,'balance',10,'used',id,now() FROM users CROSS JOIN generate_series(1,2) n;
 INSERT INTO payment_orders(user_id,amount,pay_amount,recharge_code,payment_type,order_type,status,expires_at,paid_at)
 SELECT id,10,10,'credit-'||n,'alipay','balance','COMPLETED',now(),now() FROM users CROSS JOIN generate_series(1,2) n`)
	require.NoError(t, err)
	// Interrupted concurrent builds leave catalog entries that IF NOT EXISTS skips.
	for index, table := range map[string]string{
		"idx_redeem_positive_receipts": "redeem_codes",
		"idx_payment_receipt_code":     "payment_orders",
		"idx_catfk_receipt_ids":        "catfk_orders",
		"idx_catfk_receipt_time":       "catfk_orders",
	} {
		_, err := db.Exec(`CREATE UNIQUE INDEX CONCURRENTLY ` + index + ` ON ` + table + ` ((1))`)
		require.ErrorContains(t, err, "could not create unique index")
	}
	const indexes = `SELECT array_agg(indexrelid ORDER BY indexrelid)::text, count(*) FILTER (WHERE indisvalid AND indisready)
 FROM pg_index WHERE indexrelid IN ('idx_redeem_positive_receipts'::regclass,'idx_payment_receipt_code'::regclass,
 'idx_catfk_receipt_ids'::regclass,'idx_catfk_receipt_time'::regclass)`
	var built, replayed string
	var valid int
	require.NoError(t, db.QueryRow(indexes).Scan(&built, &valid))
	require.Zero(t, valid)
	require.NoError(t, ApplyMigrations(ctx, db))
	require.NoError(t, db.QueryRow(indexes).Scan(&built, &valid))
	require.Equal(t, 4, valid)
	// Simulate loss of the process after all four builds but before journaling.
	_, err = db.Exec(`DELETE FROM schema_migrations WHERE filename=$1`, migration)
	require.NoError(t, err)
	require.ErrorContains(t, CheckMigrations(ctx, db), migration)
	require.NoError(t, ApplyMigrations(ctx, db))
	require.NoError(t, CheckMigrations(ctx, db))
	require.NoError(t, db.QueryRow(indexes).Scan(&replayed, &valid))
	require.Equal(t, built, replayed)
	require.Equal(t, 4, valid)
	var untouched bool
	require.NoError(t, db.QueryRow(`SELECT count(*)=2 AND bool_and(status='redeemed' AND amount=10
 AND cardinality(receipt_redeem_ids)=0 AND receipt_paid_amount IS NULL) FROM catfk_orders`).Scan(&untouched))
	require.True(t, untouched, "matching timestamps and amounts are not a receipt identity")
}

func TestMigrationPelicanSelfTestsBackfillAndPersonalDefaults(t *testing.T) {
	ctx := t.Context()
	db := newMigrationCheckDatabase(t)
	const selfMigration = "436_pelican_self_tests.sql"
	const banksMigration = "437_pelican_personal_banks.sql"
	legacy := historicalMigrations(t, func(name string) bool { return name < selfMigration })
	require.NoError(t, applyMigrationsFS(ctx, db, legacy))

	var userID, openAIGroupID, anthropicGroupID, openAIAccountID, anthropicAccountID int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO users(email,password_hash) VALUES ('pelican-migration@example.invalid','fixture') RETURNING id`).Scan(&userID))
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform) VALUES ('pelican-openai-migration','openai') RETURNING id`).Scan(&openAIGroupID))
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform) VALUES ('pelican-anthropic-migration','anthropic') RETURNING id`).Scan(&anthropicGroupID))
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type) VALUES ('pelican-openai-migration','openai','apikey') RETURNING id`).Scan(&openAIAccountID))
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type) VALUES ('pelican-anthropic-migration','anthropic','apikey') RETURNING id`).Scan(&anthropicAccountID))

	var openAIPlanID, anthropicPlanID int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO pelican_group_test_plans(group_id,pelican_config) VALUES ($1,'{"prompt":"openai question"}') RETURNING id`, openAIGroupID).Scan(&openAIPlanID))
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO pelican_group_test_plans(group_id,pelican_config) VALUES ($1,'{"prompt":"anthropic question"}') RETURNING id`, anthropicGroupID).Scan(&anthropicPlanID))
	var openAIResultID, anthropicResultID, deletedAccountResultID, deletedAccountID int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO pelican_group_test_results(plan_id,account_id,status,started_at,finished_at,pelican_config) VALUES ($1,$2,'success',now(),now(),'{"prompt":"openai question"}') RETURNING id`, openAIPlanID, openAIAccountID).Scan(&openAIResultID))
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO pelican_group_test_results(plan_id,account_id,status,started_at,finished_at,pelican_config) VALUES ($1,$2,'success',now(),now(),'{"prompt":"anthropic question"}') RETURNING id`, anthropicPlanID, anthropicAccountID).Scan(&anthropicResultID))
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type) VALUES ('pelican-deleted-account','openai','apikey') RETURNING id`).Scan(&deletedAccountID))
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO pelican_group_test_results(plan_id,account_id,status,started_at,finished_at,pelican_config) VALUES ($1,$2,'success',now(),now(),'{"prompt":"unrecoverable question"}') RETURNING id`, openAIPlanID, deletedAccountID).Scan(&deletedAccountResultID))
	_, err := db.ExecContext(ctx, `DELETE FROM accounts WHERE id=$1`, deletedAccountID)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO pelican_showcase_items(group_id,source_result_id,model_id,reasoning_effort,response_text,generated_at)
 VALUES ($1,$2,'gpt-test','high','openai response',now()),($3,$4,'claude-test','medium','anthropic response',now()),
 ($3,$2,'wrong-group','low','must stay unbackfilled',now()),($1,$5,'deleted-account','low','must stay unbackfilled',now()),
 ($1,999999999,'missing-result','low','must stay unbackfilled',now())`,
		openAIGroupID, openAIResultID, anthropicGroupID, anthropicResultID, deletedAccountResultID)
	require.NoError(t, err)

	selfSQL, err := migrations.FS.ReadFile(selfMigration)
	require.NoError(t, err)
	legacy[selfMigration] = &fstest.MapFile{Data: selfSQL}
	require.NoError(t, applyMigrationsFS(ctx, db, legacy))
	var backfilled int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM pelican_showcase_items WHERE question_config IS NOT NULL`).Scan(&backfilled))
	require.Equal(t, 2, backfilled, "only source results matched to the same group should be snapshotted")
	var openAIConfig, anthropicConfig string
	var unavailableRowsClean bool
	var openAITokens, anthropicTokens int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT question_config::text,max_tokens FROM pelican_showcase_items WHERE source_result_id=$1 AND group_id=$2`, openAIResultID, openAIGroupID).Scan(&openAIConfig, &openAITokens))
	require.NoError(t, db.QueryRowContext(ctx, `SELECT question_config::text,max_tokens FROM pelican_showcase_items WHERE source_result_id=$1 AND group_id=$2`, anthropicResultID, anthropicGroupID).Scan(&anthropicConfig, &anthropicTokens))
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*)=3 AND bool_and(question_config IS NULL AND max_tokens IS NULL)
 FROM pelican_showcase_items WHERE model_id IN ('wrong-group','deleted-account','missing-result')`).Scan(&unavailableRowsClean))
	require.Contains(t, openAIConfig, "openai question")
	require.Contains(t, anthropicConfig, "anthropic question")
	require.True(t, unavailableRowsClean, "group mismatches or deleted sources must not receive fabricated question snapshots")
	require.Zero(t, openAITokens)
	require.Equal(t, 32000, anthropicTokens)

	_, err = db.ExecContext(ctx, `INSERT INTO pelican_self_tests(user_id,api_key_id,group_id,model_id,batch_id,sample,request_id,question_config,question_name,max_tokens,status)
 VALUES ($1,1,$2,'gpt-test','00000000-0000-4000-8000-000000000001',1,'pelican-migration-request','{}','fixture',0,'success')`, userID, openAIGroupID)
	require.NoError(t, err)
	bankSQL, err := migrations.FS.ReadFile(banksMigration)
	require.NoError(t, err)
	require.NoError(t, applyMigrationsFS(ctx, db, fstest.MapFS{banksMigration: &fstest.MapFile{Data: bankSQL}}))
	var personal bool
	require.NoError(t, db.QueryRowContext(ctx, `SELECT personal FROM pelican_self_tests WHERE request_id='pelican-migration-request'`).Scan(&personal))
	require.False(t, personal, "existing self-test rows must remain non-personal by default")
	_, err = db.ExecContext(ctx, `INSERT INTO pelican_personal_banks(user_id,revision,questions) VALUES ($1,1,ARRAY['saved question'])`, userID)
	require.NoError(t, err)
	var savedQuestions string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT questions[1] FROM pelican_personal_banks WHERE user_id=$1`, userID).Scan(&savedQuestions))
	require.Equal(t, "saved question", savedQuestions)
}

func TestMigrationGroupImagePrice8KRemainsUnpriced(t *testing.T) {
	ctx := t.Context()
	db := newMigrationCheckDatabase(t)
	const migration = "440_group_image_price_8k.sql"
	legacy := historicalMigrations(t, func(name string) bool { return name < migration })
	require.NoError(t, applyMigrationsFS(ctx, db, legacy))
	var existingGroupID int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform) VALUES ('image-price-existing','openai') RETURNING id`).Scan(&existingGroupID))

	ddl, err := migrations.FS.ReadFile(migration)
	require.NoError(t, err)
	legacy[migration] = &fstest.MapFile{Data: ddl}
	require.NoError(t, applyMigrationsFS(ctx, db, legacy))
	var newGroupID int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform) VALUES ('image-price-new','openai') RETURNING id`).Scan(&newGroupID))
	var columnValid bool
	require.NoError(t, db.QueryRowContext(ctx, `SELECT data_type='numeric' AND numeric_precision=20 AND numeric_scale=8 AND column_default IS NULL AND is_nullable='YES'
 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='groups' AND column_name='image_price_8k'`).Scan(&columnValid))
	require.True(t, columnValid)
	var nullPriceRows int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM groups WHERE id IN ($1,$2) AND image_price_8k IS NULL`, existingGroupID, newGroupID).Scan(&nullPriceRows))
	require.Equal(t, 2, nullPriceRows, "migration must not activate a new image price for existing or new groups")
	_, err = db.ExecContext(ctx, `UPDATE groups SET image_price_8k=0.125 WHERE id=$1`, existingGroupID)
	require.NoError(t, err)
	var configuredPrice float64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT image_price_8k FROM groups WHERE id=$1`, existingGroupID).Scan(&configuredPrice))
	require.InDelta(t, 0.125, configuredPrice, 0.00000001)
}

func TestMigrationEstimateShapeDriftFailsClosed(t *testing.T) {
	ctx := t.Context()
	db := newMigrationCheckDatabase(t)
	const guard = "435_ransub_validate_estimates.sql"
	legacy := historicalMigrations(t, func(name string) bool { return name < "435_personal_transfer_estimates.sql" })
	require.NoError(t, applyMigrationsFS(ctx, db, legacy))
	_, err := db.Exec(`ALTER TABLE personal_transfer_leases ADD COLUMN estimated_amount NUMERIC(10,2)`)
	require.NoError(t, err)
	require.ErrorContains(t, ApplyMigrations(ctx, db), "incompatible personal_transfer_leases.estimated_amount shape")
	var recorded bool
	require.NoError(t, db.QueryRow(`SELECT EXISTS(SELECT FROM schema_migrations WHERE filename=$1)`, guard).Scan(&recorded))
	require.False(t, recorded)
	// Simulate operator repair without changing the already journaled upstream SQL.
	_, err = db.Exec(`ALTER TABLE personal_transfer_leases ALTER COLUMN estimated_amount TYPE numeric(20,8)`)
	require.NoError(t, err)
	require.ErrorContains(t, ApplyMigrations(ctx, db), "estimated_amount check")
	_, err = db.Exec(`ALTER TABLE personal_transfer_leases ADD CONSTRAINT existing_estimate
 CHECK (estimated_amount > 0 AND estimated_amount < 'Infinity'::numeric)`)
	require.NoError(t, err)
	ddl, err := migrations.FS.ReadFile(guard)
	require.NoError(t, err)
	for _, change := range []string{
		`ALTER COLUMN estimated_amount SET NOT NULL`, `ALTER COLUMN estimated_amount SET DEFAULT 1`,
		`DROP CONSTRAINT existing_estimate, ADD CHECK (estimated_amount > 0 OR estimated_amount < 'Infinity'::numeric)`,
		`DROP CONSTRAINT existing_estimate, ADD CHECK (estimated_amount > 0 AND estimated_amount < 'Infinity'::numeric) NOT VALID`,
	} {
		t.Run(change, func(t *testing.T) {
			tx, err := db.BeginTx(ctx, nil)
			require.NoError(t, err)
			defer func() { require.NoError(t, tx.Rollback()) }()
			_, err = tx.Exec(`ALTER TABLE personal_transfer_leases ` + change)
			require.NoError(t, err)
			_, err = tx.Exec(string(ddl))
			require.ErrorContains(t, err, "incompatible personal_transfer_leases.estimated_amount")
		})
	}
	require.NoError(t, ApplyMigrations(ctx, db))
	require.NoError(t, CheckMigrations(ctx, db))
}

func releasedRansub18Migrations(t *testing.T) fstest.MapFS {
	t.Helper()
	// The last .18 file sorts after the incoming 431 and 432, not before them.
	legacy := historicalMigrations(t, func(name string) bool {
		return name < "431_" || name == "433_announcement_show_in_header.sql"
	})
	require.Len(t, legacy, 559)
	return legacy
}

// Simulate the .18 migration set, not a downgrade of the running service.
// Explicit apply tolerates a newer journal; only validation gates old traffic.
func TestMigrationRansub18ReupgradePreservesLateWrites(t *testing.T) {
	for _, history := range []struct {
		name, extra string
	}{{"standard", ""}, {"mixed", mixedV2255History}} {
		t.Run(history.name, func(t *testing.T) {
			ctx := t.Context()
			db := newMigrationCheckDatabase(t)
			legacy := releasedRansub18Migrations(t)
			exec := func(q string) {
				t.Helper()
				_, err := db.ExecContext(ctx, q)
				require.NoError(t, err)
			}
			journal := func() string {
				t.Helper()
				var rows string
				require.NoError(t, db.QueryRowContext(ctx, `SELECT json_agg(s ORDER BY filename)::text FROM schema_migrations s`).Scan(&rows))
				return rows
			}
			require.NoError(t, applyMigrationsFS(ctx, db, legacy))
			if history.extra != "" {
				exec(history.extra)
			}
			require.NoError(t, checkMigrationsFS(ctx, db, legacy))
			exec(`INSERT INTO users(id,email,password_hash,balance) VALUES (551,'reupgrade@example.invalid','fixture',90.12345678);
 INSERT INTO personal_transfer_leases(id,user_id,funding_state,reserved_amount) VALUES ('fixed',551,'bounded',2.5);
 INSERT INTO subsites(id,owner_user_id,site_name,status) VALUES (71,551,'existing','active');
 INSERT INTO subsite_domains(subsite_id,domain,verification_token,status) VALUES (71,'old.example.invalid','proof','verified');
 INSERT INTO subsite_domains(subsite_id,domain,verification_token) VALUES (71,'pending.example.invalid','pending-proof');
 INSERT INTO accounts(id,name,platform,type) VALUES (61,'old','openai','apikey');
 INSERT INTO oauth_apps(id,client_id,config,secret_hash) VALUES (81,'existing','{}','fixture');
 INSERT INTO oauth_app_grants(id,app_id,user_id) VALUES (91,81,551);
 INSERT INTO oauth_app_sessions(grant_id,grant_version,scopes,access_hash,expires_at,deadline)
 SELECT 91,1,'profile',v,now()+interval '1h',now()+interval '1d' FROM (VALUES ('first'),('second')) AS sessions(v);
 INSERT INTO support_tickets(id,user_id,title) VALUES (301,551,'before');
 INSERT INTO mature_providers(name,site_type,base_url,auth_mode) VALUES ('existing','sub2api','https://provider.example.com','token')`)
			fee, suffixes := "0", "[]"
			if history.extra != "" {
				fee, suffixes = "12.30", `["example.invalid"]`
				_, err := db.ExecContext(ctx, `INSERT INTO settings(key,value) VALUES ('subsite_opening_fee',$1),('subsite_platform_domain_suffixes',$2)`, fee, suffixes)
				require.NoError(t, err)
			}
			require.NoError(t, ApplyMigrations(ctx, db))
			require.NoError(t, CheckMigrations(ctx, db))
			var preserved bool
			require.NoError(t, db.QueryRowContext(ctx, `SELECT s.status='active' AND s.admin_password_hash=''
 AND s.opening_fee_amount=0 AND s.opening_fee_status='none' AND s.opening_fee_charged_at IS NULL AND s.opening_fee_refunded_at IS NULL
 AND d.domain_kind='custom' AND d.status='verified' AND d.verification_token='proof'
 AND (SELECT count(*)=2 AND count(browser_hash)=0 FROM oauth_app_sessions WHERE grant_id=91 AND revoked_at IS NULL)
 AND (SELECT balance=90.12345678 FROM users WHERE id=551)
 AND EXISTS (SELECT FROM subsite_domains WHERE domain='pending.example.invalid' AND domain_kind='custom' AND status='pending')
 AND EXISTS (SELECT FROM accounts WHERE id=61 AND stream_only IS FALSE)
 AND EXISTS (SELECT FROM settings WHERE key='subsite_opening_fee' AND value=$1)
 AND EXISTS (SELECT FROM settings WHERE key='subsite_platform_domain_suffixes' AND value=$2)
 FROM subsites s JOIN subsite_domains d ON d.subsite_id=s.id WHERE s.id=71 AND d.domain='old.example.invalid'`, fee, suffixes).Scan(&preserved))
			require.True(t, preserved, "no retroactive charge, domain reclassification or browser grant")
			exec(`UPDATE accounts SET stream_only=true WHERE id=61;
 UPDATE subsites SET opening_fee_amount=4.56,opening_fee_status='charged',opening_fee_charged_at='2026-01-01 00:00:00Z',admin_password_hash='new-fixture' WHERE id=71;
 UPDATE settings SET value='4.56' WHERE key='subsite_opening_fee';
 UPDATE oauth_app_sessions SET browser_hash='browser-one' WHERE access_hash='first';
 INSERT INTO subsite_domains(subsite_id,domain,verification_token,domain_kind) VALUES (71,'new.example.invalid','','platform')`)
			_, err := db.ExecContext(ctx, `UPDATE oauth_app_sessions SET browser_hash='browser-one' WHERE access_hash='second'`)
			var pgErr *pq.Error
			require.ErrorAs(t, err, &pgErr)
			require.Equal(t, "oauth_app_browser_hash_idx", pgErr.Constraint)
			exec(`INSERT INTO mature_providers(name,site_type,base_url,auth_mode) VALUES ('new','sub2api','https://provider.example.com','key_probe');
 INSERT INTO support_ticket_ai_reviews(ticket_id,status,urgency_score) VALUES (301,'success',0);
 UPDATE users SET support_ticket_penalty_stage=1 WHERE id=551;
 INSERT INTO support_ticket_penalty_events(user_id,kind,stage) VALUES (551,'warning',1)`)
			upgraded := journal()
			err = checkMigrationsFS(ctx, db, legacy)
			require.ErrorContains(t, err, "unknown applied migration(s):")
			require.ErrorContains(t, err, "444_mature_providers_key_probe_auth_mode.sql")
			require.NoError(t, applyMigrationsFS(ctx, db, legacy))
			require.Equal(t, upgraded, journal())

			// Late writes must survive: restoring a pre-upgrade snapshot would lose them.
			exec(`UPDATE users SET balance=balance-0.00000001 WHERE id=551;
 INSERT INTO personal_transfer_leases(id,user_id) VALUES ('late',551)`)
			require.NoError(t, ApplyMigrations(ctx, db))
			require.NoError(t, CheckMigrations(ctx, db))
			require.Equal(t, upgraded, journal())
			require.NoError(t, db.QueryRowContext(ctx, `SELECT
 EXISTS (SELECT FROM settings WHERE key='subsite_opening_fee' AND value='4.56')
 AND EXISTS (SELECT FROM settings WHERE key='subsite_platform_domain_suffixes' AND value=$1)
 AND EXISTS (SELECT FROM accounts WHERE id=61 AND stream_only)
 AND EXISTS (SELECT FROM subsites WHERE id=71 AND opening_fee_status='charged' AND opening_fee_amount=4.56
             AND opening_fee_charged_at='2026-01-01 00:00:00Z' AND admin_password_hash='new-fixture')
 AND EXISTS (SELECT FROM subsite_domains WHERE domain='new.example.invalid' AND domain_kind='platform')
 AND EXISTS (SELECT FROM oauth_app_sessions WHERE access_hash='first' AND browser_hash='browser-one')`, suffixes).Scan(&preserved))
			require.True(t, preserved, "settings and new writes survive old migrator and reupgrade")
			var funds, tickets, providers bool
			require.NoError(t, db.QueryRowContext(ctx, `SELECT
 u.balance=90.12345677 AND EXISTS (SELECT FROM personal_transfer_leases WHERE id='fixed' AND user_id=u.id AND reserved_amount=2.5)
 AND EXISTS (SELECT FROM personal_transfer_leases WHERE id='late' AND user_id=u.id AND funding_state='legacy'),
 u.support_ticket_penalty_stage=1 AND EXISTS (SELECT FROM support_ticket_penalty_events WHERE user_id=u.id AND stage=1)
 AND EXISTS (SELECT FROM support_ticket_ai_reviews WHERE ticket_id=301 AND status='success' AND urgency_score=0),
 EXISTS (SELECT FROM mature_providers WHERE name='existing' AND auth_mode='token')
 AND EXISTS (SELECT FROM mature_providers WHERE name='new' AND auth_mode='key_probe')
 FROM users u WHERE u.id=551`).Scan(&funds, &tickets, &providers))
			require.True(t, funds, "late debit and both lease types")
			require.True(t, tickets, "penalty and real zero review score")
			require.True(t, providers, "legacy and member balance providers")
		})
	}
}

func TestMigrationAdminExtensionDrift(t *testing.T) {
	ctx := t.Context()
	db := newMigrationCheckDatabase(t)
	legacy := releasedRansub18Migrations(t)
	require.NoError(t, applyMigrationsFS(ctx, db, legacy))
	exec := func(q string) {
		t.Helper()
		_, err := db.ExecContext(ctx, q)
		require.NoError(t, err)
	}
	// IF NOT EXISTS in the upstream files must not hide incompatible objects.
	exec(`ALTER TABLE accounts ADD COLUMN stream_only boolean NOT NULL DEFAULT true;
 ALTER TABLE subsites ADD COLUMN opening_fee_status text NOT NULL DEFAULT 'none';
 CREATE INDEX oauth_app_browser_hash_idx ON oauth_app_sessions(access_hash)`)
	require.ErrorContains(t, ApplyMigrations(ctx, db), "accounts.stream_only")
	exec(`ALTER TABLE accounts ALTER COLUMN stream_only SET DEFAULT false,
 ADD CONSTRAINT legacy_stream_check CHECK (stream_only IS FALSE)`)
	require.ErrorContains(t, ApplyMigrations(ctx, db), "accounts.stream_only")
	exec(`ALTER TABLE accounts DROP CONSTRAINT legacy_stream_check`)
	require.ErrorContains(t, ApplyMigrations(ctx, db), "subsites.opening_fee_status")
	exec(`ALTER TABLE subsites ADD CHECK (opening_fee_status IN ('none','charged','refunded'));
 ALTER TABLE subsite_domains ADD CONSTRAINT custom_only CHECK (domain_kind='custom')`)
	require.ErrorContains(t, ApplyMigrations(ctx, db), "subsite_domains.domain_kind")
	exec(`ALTER TABLE subsite_domains DROP CONSTRAINT custom_only`)
	require.ErrorContains(t, ApplyMigrations(ctx, db), "oauth_app_browser_hash_idx")
	exec(`DROP INDEX oauth_app_browser_hash_idx;
 CREATE UNIQUE INDEX oauth_app_browser_hash_idx ON oauth_app_sessions(browser_hash) WHERE browser_hash IS NOT NULL`)
	require.NoError(t, ApplyMigrations(ctx, db))
	require.NoError(t, CheckMigrations(ctx, db))
}

func TestMigrationUpstreamPoolLeavesExistingAccountsUnassigned(t *testing.T) {
	const migration = "439_upstream_pools.sql"
	ctx := t.Context()
	db := newMigrationCheckDatabase(t)
	legacy := releasedRansub18Migrations(t)
	require.NoError(t, applyMigrationsFS(ctx, db, legacy))
	_, err := db.ExecContext(ctx, `INSERT INTO accounts(name,platform,type,credentials,extra,status,schedulable,concurrency)
 VALUES ('existing','openai','apikey','{}','{"local_setting":"retained"}','active',true,3),
 ('invalid-pool','openai','apikey','{}','{"upstream_pool_id":"not-a-number","upstream_pool_concurrency":"NaN"}','active',true,1)`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO users(email,password_hash,balance) VALUES ('hold@example.invalid','fixture',90);
 INSERT INTO personal_transfer_leases(id,user_id,funding_state,reserved_amount) SELECT 'fixed',id,'bounded',2.5 FROM users`)
	require.NoError(t, err)
	// Retain the account identity exactly, including handoffs that were never
	// counted in the account budget and old completed calls without metadata.
	_, err = db.Exec(`INSERT INTO regional_live_handoffs(region_id,lease_id,identity,state) VALUES
 ('','held','{"AccountID":9007199254740993,"AccountMax":0}','active'),
 ('','old','{"AccountID":9007199254740993,"AccountMax":0}','closed')`)
	require.NoError(t, err)
	const calls = `SELECT jsonb_agg(to_jsonb(h) ORDER BY lease_id)::text FROM regional_live_handoffs h`
	var callsBefore, callsAfter string
	require.NoError(t, db.QueryRowContext(ctx, calls).Scan(&callsBefore))
	const account = `SELECT jsonb_agg(to_jsonb(a) - 'stream_only' ORDER BY id)::text FROM accounts a`
	const oldJournal = `SELECT jsonb_object_agg(filename, to_jsonb(s))::text FROM schema_migrations s WHERE filename=ANY($1)`
	files := make([]string, 0, len(legacy))
	for name := range legacy {
		files = append(files, name)
	}
	var before, after, journalBefore, journalAfter string
	require.NoError(t, db.QueryRowContext(ctx, account).Scan(&before))
	require.NoError(t, db.QueryRowContext(ctx, oldJournal, pq.Array(files)).Scan(&journalBefore))
	require.ErrorContains(t, CheckMigrations(ctx, db), migration)

	require.NoError(t, ApplyMigrations(ctx, db))
	require.NoError(t, ApplyMigrations(ctx, db))
	require.NoError(t, CheckMigrations(ctx, db))
	require.NoError(t, db.QueryRowContext(ctx, account).Scan(&after))
	require.Equal(t, before, after)
	var unrestricted bool
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*)=2 AND bool_and(stream_only IS FALSE) FROM accounts`).Scan(&unrestricted))
	require.True(t, unrestricted)
	require.NoError(t, db.QueryRowContext(ctx, oldJournal, pq.Array(files)).Scan(&journalAfter))
	require.Equal(t, journalBefore, journalAfter)
	// The old writer still omits estimates and review metadata after upgrade.
	_, err = db.Exec(`INSERT INTO personal_transfer_leases(id,user_id) SELECT 'old-writer',id FROM users`)
	require.NoError(t, err)
	var preserved bool
	require.NoError(t, db.QueryRow(`SELECT count(*)=2 AND bool_and(u.balance=90 AND l.estimated_amount IS NULL
 AND l.origin_api_key_id IS NULL AND l.origin_client_request_id IS NULL AND l.origin_turn IS NULL)
 AND count(*) FILTER (WHERE l.id='fixed' AND l.funding_state='bounded' AND l.reserved_amount=2.5)=1
 AND count(*) FILTER (WHERE l.id='old-writer' AND l.funding_state='legacy' AND l.reserved_amount IS NULL)=1
 FROM personal_transfer_leases l JOIN users u ON u.id=l.user_id`).Scan(&preserved))
	require.True(t, preserved)
	require.NoError(t, db.QueryRow(`SELECT NOT EXISTS (SELECT FROM personal_transfer_reviews)
 AND NOT EXISTS (SELECT FROM channel_cost_records) AND NOT EXISTS (SELECT FROM global_price_catalog_audit)
 AND EXISTS (SELECT FROM global_price_catalog WHERE id=1 AND revision=0 AND active IS NULL AND pending IS NULL
 AND manual='{}'::jsonb AND source_url='' AND check_minutes=0)`).Scan(&preserved))
	require.True(t, preserved)
	var pools, records int
	var indexValid bool
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM upstream_pools`).Scan(&pools))
	require.Zero(t, pools, "migration must not create or activate a pool")
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM schema_migrations WHERE filename=$1`, migration).Scan(&records))
	require.Equal(t, 1, records)
	require.NoError(t, db.QueryRowContext(ctx, `SELECT indisvalid FROM pg_index
 WHERE indexrelid='idx_accounts_upstream_pool'::regclass AND indrelid='accounts'::regclass`).Scan(&indexValid))
	require.True(t, indexValid)
	require.NoError(t, db.QueryRowContext(ctx, calls).Scan(&callsAfter))
	require.Equal(t, callsBefore, callsAfter)
	require.NoError(t, db.QueryRowContext(ctx, `SELECT indisvalid AND indisready AND indpred IS NOT NULL FROM pg_index
 WHERE indexrelid='regional_live_handoffs_active_account_idx'::regclass AND indrelid='regional_live_handoffs'::regclass`).Scan(&indexValid))
	require.True(t, indexValid)
	var added string
	require.NoError(t, db.QueryRow(`SELECT string_agg(filename, ', ' ORDER BY filename COLLATE "C")
 FROM schema_migrations WHERE NOT filename=ANY($1)`, pq.Array(files)).Scan(&added))
	require.Contains(t, added, migration)
	var pending int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM regional_live_media_receipts`).Scan(&pending))
	require.Zero(t, pending, "upgrade must not invent media receipts")
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM regional_unlimited_account_requests`).Scan(&pending))
	require.Zero(t, pending, "upgrade cannot infer in-flight requests on old servers")
	require.NoError(t, db.QueryRowContext(ctx, `SELECT indisvalid AND indisready AND indisprimary FROM pg_index
 WHERE indrelid='regional_unlimited_account_requests'::regclass AND indisprimary`).Scan(&indexValid))
	require.True(t, indexValid)
	beforeUnlimited := historicalMigrations(t, func(name string) bool { return name < "451_" })
	require.ErrorContains(t, checkMigrationsFS(ctx, db, beforeUnlimited), "unknown applied migration(s): 451_regional_unlimited_account_requests.sql")
	beforeReceipts := historicalMigrations(t, func(name string) bool { return name < "450_" })
	require.ErrorContains(t, checkMigrationsFS(ctx, db, beforeReceipts), "unknown applied migration(s): 450_regional_live_media_receipts.sql")
	beforeDrainIndex := historicalMigrations(t, func(name string) bool { return name < "449_" })
	require.ErrorContains(t, checkMigrationsFS(ctx, db, beforeDrainIndex), "unknown applied migration(s): 449_regional_live_account_drain.sql")
	require.ErrorContains(t, checkMigrationsFS(ctx, db, legacy), "unknown applied migration(s): "+added+";")
}

func TestMigrationTeamDepositBoundsUpgradeAndRollback(t *testing.T) {
	db := newMigrationCheckDatabase(t)
	ctx := t.Context()
	const migration = "429_ransub_personal_transfer_bounds.sql"
	// Current installations can already contain both 430 index migrations.
	legacy := historicalMigrations(t, func(name string) bool {
		return name != migration && name != "430_ransub_validate_personal_bounds.sql"
	})
	require.NoError(t, applyMigrationsFS(ctx, db, legacy))
	var uid int64
	require.NoError(t, db.QueryRow(`INSERT INTO users(email,password_hash) VALUES ('bounds@example.invalid','fixture') RETURNING id`).Scan(&uid))
	insertOld := func(id string) {
		t.Helper()
		_, err := db.Exec(`INSERT INTO personal_transfer_leases(id,user_id) VALUES ($1,$2)`, id, uid)
		require.NoError(t, err)
	}
	insertOld("before")
	require.ErrorContains(t, CheckMigrations(ctx, db), migration)
	require.NoError(t, ApplyMigrations(ctx, db))
	for _, bad := range []string{"'bounded',NULL", "'legacy',1", "'review',0", "'active',1", "'bounded',-1", "'bounded','NaN'", "'unknown',NULL"} {
		_, err := db.Exec(`INSERT INTO personal_transfer_leases(id,user_id,funding_state,reserved_amount) VALUES ('bad',$1,`+bad+`)`, uid)
		require.ErrorContains(t, err, "violates check constraint")
	}
	_, err := db.Exec(`INSERT INTO personal_transfer_leases(id,user_id,funding_state,reserved_amount) VALUES ('fixed',$1,'bounded',0.00000001)`, uid)
	require.NoError(t, err)
	require.NoError(t, applyMigrationsFS(ctx, db, legacy))
	require.ErrorContains(t, checkMigrationsFS(ctx, db, legacy), "unknown applied migration(s)")
	insertOld("after")
	require.NoError(t, ApplyMigrations(ctx, db))
	require.NoError(t, CheckMigrations(ctx, db))
	var ok bool
	require.NoError(t, db.QueryRow(`SELECT count(*)=3 AND count(*) FILTER (WHERE funding_state='legacy' AND reserved_amount IS NULL)=2
 AND count(*) FILTER (WHERE id='fixed' AND funding_state='bounded' AND reserved_amount=0.00000001)=1 FROM personal_transfer_leases WHERE user_id=$1`, uid).Scan(&ok))
	require.True(t, ok)
	// Replaying the SQL on the upstream shape must keep the original check.
	ddl, err := migrations.FS.ReadFile(migration)
	require.NoError(t, err)
	_, err = db.Exec(string(ddl))
	require.NoError(t, err)
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	_, err = tx.Exec(`ALTER TABLE personal_transfer_leases DROP CONSTRAINT personal_transfer_bound,
 ADD CONSTRAINT personal_transfer_bound CHECK(true)`)
	require.NoError(t, err)
	_, err = tx.Exec(string(ddl))
	require.ErrorContains(t, err, "incompatible personal_transfer_bound")
	require.NoError(t, tx.Rollback())
	require.NoError(t, CheckMigrations(ctx, db))
}

func TestMigrationTeamDepositBoundsDrift(t *testing.T) {
	db := newMigrationCheckDatabase(t)
	ctx := t.Context()
	const migration = "430_ransub_validate_personal_bounds.sql"
	before := historicalMigrations(t, func(name string) bool { return name != migration })
	require.NoError(t, applyMigrationsFS(ctx, db, before))
	_, err := db.Exec(`ALTER TABLE personal_transfer_leases ALTER COLUMN reserved_amount TYPE numeric(20,2)`)
	require.NoError(t, err)
	require.ErrorContains(t, ApplyMigrations(ctx, db), "incompatible personal transfer columns")
	var marked bool
	require.NoError(t, db.QueryRow(`SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE filename=$1)`, migration).Scan(&marked))
	require.False(t, marked)
	_, err = db.Exec(`ALTER TABLE personal_transfer_leases ALTER COLUMN reserved_amount TYPE numeric(20,8)`)
	require.NoError(t, err)
	ddl, err := migrations.FS.ReadFile(migration)
	require.NoError(t, err)
	for _, change := range []string{
		`ALTER COLUMN funding_state DROP NOT NULL`, `ALTER COLUMN funding_state SET DEFAULT 'active'`,
		`ALTER COLUMN funding_state TYPE varchar(30)`, `ALTER COLUMN reserved_amount SET DEFAULT 0`,
		`ALTER COLUMN reserved_amount SET NOT NULL`, `ALTER COLUMN reserved_amount TYPE numeric`,
		`DROP CONSTRAINT personal_transfer_bound, ADD CONSTRAINT personal_transfer_bound CHECK(true)`,
		`DROP CONSTRAINT personal_transfer_leases_reserved_amount_check, ADD CONSTRAINT personal_transfer_leases_reserved_amount_check CHECK(true)`,
	} {
		t.Run(change, func(t *testing.T) {
			tx, err := db.BeginTx(ctx, nil)
			require.NoError(t, err)
			defer func() { require.NoError(t, tx.Rollback()) }()
			_, err = tx.Exec(`ALTER TABLE personal_transfer_leases ` + change)
			require.NoError(t, err)
			_, err = tx.Exec(string(ddl))
			require.ErrorContains(t, err, "incompatible personal transfer")
		})
	}
	_, err = db.Exec(`ALTER TABLE personal_transfer_leases DROP CONSTRAINT personal_transfer_leases_reserved_amount_check,
 DROP CONSTRAINT personal_transfer_leases_funding_state_check;
 INSERT INTO users(email,password_hash) VALUES ('drift@example.invalid','fixture');
 INSERT INTO personal_transfer_leases(id,user_id,funding_state,reserved_amount) SELECT 'bad',id,'bounded',-1 FROM users WHERE email='drift@example.invalid'`)
	require.NoError(t, err)
	require.ErrorContains(t, ApplyMigrations(ctx, db), "violated by some row")
	_, err = db.Exec(`UPDATE personal_transfer_leases SET reserved_amount=0.00000001 WHERE id='bad' AND reserved_amount=-1`)
	require.NoError(t, err)
	require.NoError(t, ApplyMigrations(ctx, db))
	require.NoError(t, ApplyMigrations(ctx, db))
	for _, change := range []string{`funding_state='unknown', reserved_amount=NULL`, `reserved_amount=-1`} {
		_, err = db.Exec(`UPDATE personal_transfer_leases SET ` + change + ` WHERE id='bad'`)
		require.ErrorContains(t, err, "violates check constraint")
	}
}

func TestMigrationTeamDepositIndexesRetryAndRollback(t *testing.T) {
	db := newMigrationCheckDatabase(t)
	ctx := t.Context()
	const migration = "430_ransub_team_deposit_indexes_notx.sql"
	legacy := historicalMigrations(t, func(name string) bool { return name < migration })
	require.NoError(t, applyMigrationsFS(ctx, db, legacy))
	_, err := db.Exec(`INSERT INTO batch_image_money_holds(batch_id,api_key_id,user_id,hold_amount,state)
 VALUES ('first',1,42,0.5,'held'),('second',1,42,0.25,'held');
 INSERT INTO usage_billing_events(request_id,api_key_id,request_fingerprint,schema_version,payload,state,observed_at)
 VALUES ('legacy',1,'test',1,'{"command":{"UserID":"unreadable"}}','pending',now()),
 ('oversized',1,'test',1,jsonb_build_object('command',jsonb_build_object('UserID',
 (SELECT string_agg(md5(i::text),'') FROM generate_series(1,500) i))),'blocked',now())`)
	require.NoError(t, err)
	// Failed concurrent builds leave real invalid entries. IF NOT EXISTS alone
	// would silently keep them and mark the migration complete.
	_, err = db.Exec(`CREATE UNIQUE INDEX CONCURRENTLY batch_image_held_personal_user ON batch_image_money_holds(user_id)`)
	require.ErrorContains(t, err, "could not create unique index")
	_, err = db.Exec(`CREATE INDEX CONCURRENTLY usage_billing_unsettled_personal_user ON usage_billing_events (((payload->'command'->>'UserID')::bigint)) WHERE state='pending'`)
	require.ErrorContains(t, err, "invalid input syntax for type bigint")
	_, err = db.Exec(`CREATE UNIQUE INDEX CONCURRENTLY usage_billing_team_lease_receipt ON usage_billing_events(api_key_id)`)
	require.ErrorContains(t, err, "could not create unique index")
	const indexes = `SELECT count(*) FROM pg_index WHERE indexrelid IN
 ('batch_image_held_personal_user'::regclass,'usage_billing_unsettled_personal_user'::regclass,
 'usage_billing_team_lease_receipt'::regclass) AND indisvalid=$1`
	var count int
	require.NoError(t, db.QueryRow(indexes, false).Scan(&count))
	require.Equal(t, 3, count)
	require.ErrorContains(t, CheckMigrations(ctx, db), migration)
	require.NoError(t, ApplyMigrations(ctx, db))
	require.NoError(t, db.QueryRow(indexes, true).Scan(&count))
	require.Equal(t, 3, count)
	// Simulate interruption after DDL but before journaling. Retain valid indexes.
	const ids = `SELECT ARRAY['batch_image_held_personal_user'::regclass::oid,'usage_billing_unsettled_personal_user'::regclass::oid,
 'usage_billing_team_lease_receipt'::regclass::oid]::text`
	var before, after string
	require.NoError(t, db.QueryRow(ids).Scan(&before))
	_, err = db.Exec(`DELETE FROM schema_migrations WHERE filename IN ($1,'430_ransub_team_lease_receipts_notx.sql')`, migration)
	require.NoError(t, err)
	require.NoError(t, ApplyMigrations(ctx, db))
	require.NoError(t, applyMigrationsFS(ctx, db, legacy))
	require.ErrorContains(t, checkMigrationsFS(ctx, db, legacy), "unknown applied migration(s)")
	require.NoError(t, ApplyMigrations(ctx, db))
	require.NoError(t, CheckMigrations(ctx, db))
	require.NoError(t, db.QueryRow(ids).Scan(&after))
	require.Equal(t, before, after)
}

func TestMigrationTeamPoliciesUpgradeAndRollback(t *testing.T) {
	db := newMigrationCheckDatabase(t)
	ctx := t.Context()
	const firstPolicy = "424_team_owner_pause.sql"
	legacy := historicalMigrations(t, func(name string) bool { return name < firstPolicy })
	require.NoError(t, applyMigrationsFS(ctx, db, legacy))
	_, err := db.Exec(`WITH u AS (INSERT INTO users(email,password_hash) VALUES ('legacy@example.invalid','fixture') RETURNING id)
 INSERT INTO teams(owner_user_id,name,status,balance) SELECT u.id,s,s,1.00000001 FROM u CROSS JOIN unnest(ARRAY['active','disabled']) AS s`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO team_members(team_id,user_id,role,quota_used)
 SELECT id,owner_user_id,'owner',1.00000001 FROM teams;
 INSERT INTO team_invitations(team_id,inviter_user_id,invite_type,role,token_hash,token_prefix,expires_at,accepted_by,accepted_at,status,used_count)
 SELECT id,owner_user_id,'link','member',repeat('a',64),'legacy',now(),owner_user_id,now(),'accepted',1 FROM teams WHERE name='active'`)
	require.NoError(t, err)
	require.ErrorContains(t, CheckMigrations(ctx, db), firstPolicy)
	require.NoError(t, ApplyMigrations(ctx, db))
	var ok bool
	require.NoError(t, db.QueryRow(`SELECT count(*)=2 AND bool_and(status=name AND NOT paused_by_owner AND balance=1.00000001) FROM teams`).Scan(&ok))
	require.True(t, ok)
	require.NoError(t, db.QueryRow(`SELECT count(*)=2 AND bool_and(quota_period='lifetime' AND cardinality(allowed_group_ids)=0 AND quota_used=1.00000001) FROM team_members`).Scan(&ok))
	require.True(t, ok)
	_, err = db.Exec(`UPDATE teams SET status='disabled',paused_by_owner=true WHERE name='active';
 UPDATE team_members SET quota_period='monthly',quota_limit=2.00000001;
 UPDATE team_invitations SET delivery_status='limited' WHERE delivery_status='not_requested';
 WITH request AS (INSERT INTO team_access_requests(team_id,member_id,kind,reason,quota_period,base_quota,requested_quota)
 SELECT team_id,id,'quota','upgrade',quota_period,quota_limit,3.00000001 FROM team_members RETURNING team_id,id)
 INSERT INTO team_activity(team_id,actor_user_id,action,object_id)
 SELECT r.team_id,t.owner_user_id,'request_created',r.id FROM request r JOIN teams t ON t.id=r.team_id`)
	require.NoError(t, err)
	// Old apply mode keeps new columns and journal rows. Its strict check
	// still rejects newer history, as required during a binary rollback.
	require.NoError(t, applyMigrationsFS(ctx, db, legacy))
	require.ErrorContains(t, checkMigrationsFS(ctx, db, legacy), "unknown applied migration(s)")
	require.NoError(t, ApplyMigrations(ctx, db))
	require.NoError(t, CheckMigrations(ctx, db))
	require.NoError(t, db.QueryRow(`SELECT count(*)=2 AND bool_and(r.status='pending' AND r.requested_quota=3.00000001 AND a.action='request_created') FROM team_access_requests r JOIN team_activity a ON a.team_id=r.team_id AND a.object_id=r.id`).Scan(&ok))
	require.True(t, ok)
	require.NoError(t, db.QueryRow(`SELECT count(*)=1 AND bool_and(a.user_id=i.accepted_by AND a.accepted_at=i.accepted_at AND a.member_id IS NULL AND i.delivery_status='limited' AND i.quota_period='lifetime' AND i.quota_limit=0 AND cardinality(i.allowed_group_ids)=0) FROM team_invitation_acceptances a JOIN team_invitations i ON i.id=a.invitation_id`).Scan(&ok))
	require.True(t, ok)
	require.NoError(t, db.QueryRow(`SELECT count(*)=2 AND bool_and(quota_period='monthly' AND quota_limit=2.00000001 AND quota_used=1.00000001) FROM team_members`).Scan(&ok))
	require.True(t, ok)
	require.NoError(t, db.QueryRow(`SELECT count(*)=2 AND bool_and(status='disabled' AND paused_by_owner=(name='active') AND balance=1.00000001) FROM teams`).Scan(&ok))
	require.True(t, ok)
}

func rollbackCheck(t *testing.T, db *sql.DB) func(string) {
	t.Helper()
	check, err := os.ReadFile("../../../deploy/check-v2255-rollback.sql")
	require.NoError(t, err)
	return func(expected string) {
		t.Helper()
		var result string
		require.NoError(t, db.QueryRowContext(t.Context(), string(check)).Scan(&result))
		require.JSONEq(t, expected, result)
	}
}

func TestRollbackCheckGeminiCacheMutations(t *testing.T) {
	ctx := t.Context()
	db := newMigrationCheckDatabase(t)
	require.NoError(t, ApplyMigrations(ctx, db))
	assertBlockers := rollbackCheck(t, db)
	repo := NewGeminiCachedContentRepository(db)
	record := &service.GeminiCachedContent{
		PublicID: "rollback", UserID: 1, APIKeyID: 2, GroupID: 3, AccountID: 4,
		UpstreamName: "cachedContents/rollback", Model: "fixture", UpstreamModel: "models/fixture",
		ExpireTime: time.Now().UTC().Truncate(time.Microsecond).Add(time.Hour),
	}
	require.NoError(t, repo.Create(ctx, record))
	assertBlockers(`[]`)
	const blocked = `["gemini_cache_mutations"]`
	acquired, err := repo.BeginMutation(ctx, record.ID, record.ExpireTime, "patch", time.Minute)
	require.NoError(t, err)
	require.True(t, acquired)
	assertBlockers(blocked)
	require.NoError(t, repo.CommitMutation(ctx, record.ID, "patch", record.ExpireTime))
	assertBlockers(`[]`)

	// A stale lease is ready for recovery, not safe for legacy takeover.
	acquired, err = repo.BeginMutation(ctx, record.ID, record.ExpireTime, "delete:first", time.Minute)
	require.NoError(t, err)
	require.True(t, acquired)
	assertBlockers(blocked)
	_, err = db.ExecContext(ctx, `UPDATE gemini_cached_contents SET mutation_lease_until=now()-interval '1 minute' WHERE id=$1`, record.ID)
	require.NoError(t, err)
	assertBlockers(blocked)
	_, err = db.ExecContext(ctx, `UPDATE gemini_cached_contents SET expire_time=now()-interval '1 second' WHERE id=$1`, record.ID)
	require.NoError(t, err)
	assertBlockers(blocked)
	_, claimed, err := repo.TakeOverStaleMutation(ctx, record.ID, "second", time.Minute)
	require.NoError(t, err)
	require.Equal(t, "delete:second", claimed)
	assertBlockers(blocked)
	require.NoError(t, repo.DeleteMutation(ctx, record.ID, claimed))
	assertBlockers(`[]`)
}

// The integration branch already recorded 424-428 when 422 and 423 arrived.
func TestMigrationSidebarAndVideoBackfill(t *testing.T) {
	db := newMigrationCheckDatabase(t)
	ctx := t.Context()
	legacy := historicalMigrations(t, func(name string) bool {
		return !strings.HasPrefix(name, "422_") && !strings.HasPrefix(name, "423_")
	})
	require.NoError(t, applyMigrationsFS(ctx, db, legacy))
	_, err := db.Exec(`INSERT INTO settings(key,value) VALUES ('smart_ops_hidden_menu_items','["/admin/ai-ops"]')
		ON CONFLICT (key) DO UPDATE SET value=excluded.value;
		WITH u AS (INSERT INTO users(email,password_hash) VALUES ('video@example.invalid','fixture') RETURNING id)
		INSERT INTO video_tasks(id,user_id,api_key_id,account_id,task_id,model,protocol,endpoint,created_at)
		SELECT gen_random_uuid(),u.id,1,2,n,'fixture','fixture','fixture',now() FROM u CROSS JOIN unnest(ARRAY['historical','first','second']) n`)
	require.NoError(t, err)
	require.ErrorContains(t, CheckMigrations(ctx, db), "2 pending migration(s)")
	require.NoError(t, ApplyMigrations(ctx, db))
	require.NoError(t, CheckMigrations(ctx, db))
	var hidden string
	const menu = `SELECT value FROM settings WHERE key='smart_ops_hidden_menu_items'`
	require.NoError(t, db.QueryRow(menu).Scan(&hidden))
	require.JSONEq(t, `["/admin/ai-ops","/admin/oauth-apps"]`, hidden)
	var count int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM video_precharges`).Scan(&count))
	require.Zero(t, count, "old task metadata must not generate charges")

	assertBlockers := rollbackCheck(t, db)
	assertBlockers(`[]`)
	const insert = `INSERT INTO video_precharges(task_uuid,user_id,api_key_id,idempotency_hash,state,amount,event)
		SELECT id,user_id,api_key_id,'same-intent','reserved',123456789.00000001,'{}' FROM video_tasks WHERE task_id=$1`
	_, err = db.Exec(insert, "first")
	require.NoError(t, err)
	_, err = db.Exec(insert, "second")
	var pgErr *pq.Error
	require.ErrorAs(t, err, &pgErr)
	require.Equal(t, pq.ErrorCode("23505"), pgErr.Code)
	_, err = db.Exec(`DELETE FROM video_tasks WHERE task_id='first'`)
	require.ErrorAs(t, err, &pgErr)
	// PostgreSQL reports ON DELETE RESTRICT as restrict_violation on newer servers.
	require.Contains(t, []pq.ErrorCode{"23001", "23503"}, pgErr.Code)
	require.Equal(t, "video_precharges_task_uuid_fkey", pgErr.Constraint)
	const blocked = `["video_precharges"]`
	for _, state := range []string{"reserved", "sending", "submitted", "review", "capture", "refund"} {
		_, err = db.Exec(`UPDATE video_precharges SET state=$1,cache_dirty=false`, state)
		require.NoError(t, err)
		assertBlockers(blocked)
	}
	for _, state := range []string{"settled", "refunded"} {
		_, err = db.Exec(`UPDATE video_precharges SET state=$1,final_at=NULL,cache_dirty=false`, state)
		require.NoError(t, err)
		assertBlockers(blocked)
		_, err = db.Exec(`UPDATE video_precharges SET final_at=now(),cache_dirty=true`)
		require.NoError(t, err)
		assertBlockers(blocked)
		_, err = db.Exec(`UPDATE video_precharges SET cache_dirty=false`)
		require.NoError(t, err)
		assertBlockers(`[]`)
	}
	_, err = db.Exec(`UPDATE settings SET value='[]' WHERE key='smart_ops_hidden_menu_items'`)
	require.NoError(t, err)
	require.NoError(t, applyMigrationsFS(ctx, db, legacy))
	require.ErrorContains(t, checkMigrationsFS(ctx, db, legacy), "unknown applied migration(s)")
	require.NoError(t, ApplyMigrations(ctx, db))
	require.NoError(t, CheckMigrations(ctx, db))
	require.NoError(t, db.QueryRow(menu).Scan(&hidden))
	require.JSONEq(t, `[]`, hidden, "re-upgrade must honor the operator's saved choice")
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM video_precharges WHERE amount=123456789.00000001 AND state='refunded'`).Scan(&count))
	require.Equal(t, 1, count)
	assertBlockers(`[]`)
}

func TestMigrationCheckPostgresReadOnlyAndRecovery(t *testing.T) {
	db := newMigrationCheckDatabase(t)
	ctx := context.Background()
	fsys := fstest.MapFS{"001_fixture.sql": &fstest.MapFile{Data: []byte("CREATE TABLE fixture (id bigint);")}}
	require.ErrorContains(t, checkMigrationsFS(ctx, db, fsys), "read schema_migrations")
	var tables int
	require.NoError(t, db.QueryRow("SELECT count(*) FROM pg_tables WHERE schemaname='public'").Scan(&tables))
	require.Zero(t, tables, "check must not create schema_migrations or Atlas tables")
	require.NoError(t, applyMigrationsFS(ctx, db, fsys))
	require.NoError(t, checkMigrationsFS(ctx, db, fsys))

	// Pending and checksum errors must retain the exact journal contents.
	var historyBefore string
	require.NoError(t, db.QueryRow("SELECT json_agg(s ORDER BY filename)::text FROM schema_migrations s").Scan(&historyBefore))
	fsys["002_pending.sql"] = &fstest.MapFile{Data: []byte("ALTER TABLE fixture ADD COLUMN label text;")}
	require.ErrorContains(t, checkMigrationsFS(ctx, db, fsys), "002_pending.sql")
	fsys["001_fixture.sql"] = &fstest.MapFile{Data: []byte("SELECT 2;")}
	require.ErrorContains(t, checkMigrationsFS(ctx, db, fsys), "checksum mismatch")
	var historyAfter string
	require.NoError(t, db.QueryRow("SELECT json_agg(s ORDER BY filename)::text FROM schema_migrations s").Scan(&historyAfter))
	require.Equal(t, historyBefore, historyAfter)
	fsys["001_fixture.sql"] = &fstest.MapFile{Data: []byte("CREATE TABLE fixture (id bigint);")}
	require.NoError(t, applyMigrationsFS(ctx, db, fsys))
	require.NoError(t, checkMigrationsFS(ctx, db, fsys))
	_, err := db.Exec("INSERT INTO schema_migrations(filename, checksum) VALUES ('999_future.sql', 'future')")
	require.NoError(t, err)
	require.ErrorContains(t, checkMigrationsFS(ctx, db, fsys), "unknown applied migration(s): 999_future.sql")
	// Rolling back to a previous binary keeps migrations from newer versions.
	require.NoError(t, applyMigrationsFS(ctx, db, fsys))
	require.ErrorContains(t, checkMigrationsFS(ctx, db, fsys), "unknown applied migration(s): 999_future.sql")
	_, err = db.Exec("DELETE FROM schema_migrations WHERE filename='999_future.sql'")
	require.NoError(t, err)

	// A view with a write-producing read proves the transaction itself forbids
	// writes; this catches regressions even if the application still issues SELECT.
	_, err = db.Exec(`DROP TABLE schema_migrations;
 CREATE SEQUENCE forbidden_write;
 CREATE VIEW schema_migrations AS SELECT '001_fixture.sql'::text AS filename, nextval('forbidden_write')::text AS checksum;`)
	require.NoError(t, err)
	require.ErrorContains(t, checkMigrationsFS(ctx, db, fsys), "read-only transaction")
	var called bool
	require.NoError(t, db.QueryRow("SELECT is_called FROM forbidden_write").Scan(&called))
	require.False(t, called)
}

func TestMigrationCheckPostgresLocksAndApplyFailure(t *testing.T) {
	db := newMigrationCheckDatabase(t)
	ctx := context.Background()
	fsys := fstest.MapFS{"001_fixture.sql": &fstest.MapFile{Data: []byte("CREATE TABLE fixture(id bigint);")}}
	lock, err := db.Conn(ctx)
	require.NoError(t, err)
	defer func() { _ = lock.Close() }()
	require.NoError(t, pgAdvisoryLock(ctx, lock))
	require.ErrorContains(t, checkMigrationsFS(ctx, db, fsys), "migration is in progress")
	bounded, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	require.ErrorContains(t, applyMigrationsFS(bounded, db, fsys), "acquire migrations lock")
	require.NoError(t, pgAdvisoryUnlock(ctx, lock))
	require.NoError(t, applyMigrationsFS(ctx, db, fsys))
	require.NoError(t, checkMigrationsFS(ctx, db, fsys))
	// A failed transactional migration rolls back and releases the session lock.
	fsys["002_failure.sql"] = &fstest.MapFile{Data: []byte("CREATE TABLE rolled_back(id bigint); SELECT 1/0;")}
	require.ErrorContains(t, applyMigrationsFS(ctx, db, fsys), "002_failure.sql")
	var exists bool
	require.NoError(t, db.QueryRow("SELECT to_regclass('rolled_back') IS NOT NULL").Scan(&exists))
	require.False(t, exists)
	fsys["002_failure.sql"] = &fstest.MapFile{Data: []byte("CREATE TABLE rolled_back(id bigint);")}
	fsys["003_index_notx.sql"] = &fstest.MapFile{Data: []byte("CREATE INDEX CONCURRENTLY IF NOT EXISTS fixture_id_idx ON fixture(id);")}
	require.NoError(t, applyMigrationsFS(ctx, db, fsys))
	require.NoError(t, checkMigrationsFS(ctx, db, fsys))
}

func TestMigrationCheckPostgresVerifiedRenames(t *testing.T) {
	db := newMigrationCheckDatabase(t)
	ctx := context.Background()
	_, err := db.Exec(schemaMigrationsTableDDL)
	require.NoError(t, err)
	const name = "152_scheduler_outbox_dedup_key.sql"
	rename := renamedMigrations[name]
	data, err := migrations.FS.ReadFile(name)
	require.NoError(t, err)
	fsys := fstest.MapFS{name: &fstest.MapFile{Data: data}}
	_, err = db.Exec("INSERT INTO schema_migrations(filename, checksum) VALUES ($1,$2)", rename.previousName, rename.checksum)
	require.NoError(t, err)
	require.NoError(t, checkMigrationsFS(ctx, db, fsys))
	// There is no scheduler_outbox table. Neither path may replay equivalent DDL.
	require.NoError(t, applyMigrationsFS(ctx, db, fsys))
	var count int
	require.NoError(t, db.QueryRow("SELECT count(*) FROM schema_migrations").Scan(&count))
	require.Equal(t, 1, count)
	fsys[name].Data = []byte("SELECT 1;")
	require.ErrorContains(t, checkMigrationsFS(ctx, db, fsys), "renamed file")
	require.ErrorContains(t, applyMigrationsFS(ctx, db, fsys), "renamed file")
	require.NoError(t, db.QueryRow("SELECT count(*) FROM schema_migrations").Scan(&count))
	require.Equal(t, 1, count)
	fsys[name].Data = data
	_, err = db.Exec("UPDATE schema_migrations SET checksum='drift'")
	require.NoError(t, err)
	require.ErrorContains(t, checkMigrationsFS(ctx, db, fsys), "previous name")
	// Even an earlier pending migration must wait for verified history.
	fsys["001_pending.sql"] = &fstest.MapFile{Data: []byte("CREATE TABLE premature(id bigint);")}
	require.ErrorContains(t, applyMigrationsFS(ctx, db, fsys), "previous name")
	var created bool
	require.NoError(t, db.QueryRow("SELECT to_regclass('premature') IS NOT NULL").Scan(&created))
	require.False(t, created)
}

//go:embed testdata/v2255_mixed_history.sql
var mixedV2255History string

// Some .9 installations have both the fork's migrations and four upstream
// entries. Keep their checksums independent of the implementation's rules.
func TestMigrationCheckPostgresMixedUpstreamHistory(t *testing.T) {
	db := newMigrationCheckDatabase(t)
	ctx := t.Context()
	legacy := releasedRansub18Migrations(t)
	require.NoError(t, applyMigrationsFS(ctx, db, legacy))
	_, err := db.Exec(mixedV2255History)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO groups (name, platform, allow_image_generation) VALUES
        ('operator-gemini', 'gemini', false), ('operator-antigravity', 'antigravity', false)`)
	require.NoError(t, err)
	require.NoError(t, checkMigrationsFS(ctx, db, legacy))
	require.NoError(t, ApplyMigrations(ctx, db))
	const history = "SELECT json_agg(s ORDER BY filename)::text FROM schema_migrations s"
	var before, after string
	require.NoError(t, db.QueryRow(history).Scan(&before))
	require.NoError(t, CheckMigrations(ctx, db))
	require.NoError(t, ApplyMigrations(ctx, db))
	require.NoError(t, db.QueryRow(history).Scan(&after))
	require.Equal(t, before, after)
	var disabled int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM groups
        WHERE name IN ('operator-gemini','operator-antigravity') AND NOT allow_image_generation`).Scan(&disabled))
	require.Equal(t, 2, disabled, "the retired 246 backfill must not reopen either group")

	// 247 and 248 were renumbered verbatim. 246 only updated existing rows,
	// so it must never stand in for the columns and defaults created by 134.
	_, err = db.Exec(`DELETE FROM schema_migrations WHERE filename IN
        ('310_scoped_admin_api_keys.sql', '311_group_image_count_billing.sql')`)
	require.NoError(t, err)
	require.NoError(t, CheckMigrations(ctx, db))
	require.NoError(t, db.QueryRow(history).Scan(&before))
	require.NoError(t, ApplyMigrations(ctx, db))
	require.NoError(t, db.QueryRow(history).Scan(&after))
	require.Equal(t, before, after, "equivalent 247 and 248 must not be replayed or duplicated")
	_, err = db.Exec(`DELETE FROM schema_migrations WHERE filename = '134_image_generation_group_controls.sql'`)
	require.NoError(t, err)
	require.ErrorContains(t, CheckMigrations(ctx, db), "1 pending migration(s): 134_image_generation_group_controls.sql")
	_, err = db.Exec(`INSERT INTO schema_migrations(filename, checksum)
        SELECT '246_unknown.sql', checksum FROM schema_migrations WHERE filename = '246_enable_gemini_image_generation_groups.sql'`)
	require.NoError(t, err)
	require.ErrorContains(t, CheckMigrations(ctx, db), "unknown applied migration(s): 246_unknown.sql")
	_, err = db.Exec(`UPDATE schema_migrations SET checksum = 'drift' WHERE filename = '246_enable_gemini_image_generation_groups.sql'`)
	require.NoError(t, err)
	require.ErrorContains(t, CheckMigrations(ctx, db), "checksum mismatch for previous name 246_enable_gemini_image_generation_groups.sql")
	require.ErrorContains(t, ApplyMigrations(ctx, db), "checksum mismatch for previous name 246_enable_gemini_image_generation_groups.sql")
}

func TestMigrationAppBindingRetirementAndLateUsage(t *testing.T) {
	db := newMigrationCheckDatabase(t)
	ctx := t.Context()
	require.NoError(t, ApplyMigrations(ctx, db))
	assertBlockers := rollbackCheck(t, db)
	assertBlockers(`[]`)
	exec := func(query string) {
		t.Helper()
		_, err := db.ExecContext(ctx, query)
		require.NoError(t, err)
	}
	exec(`INSERT INTO users(id,email,password_hash) VALUES (101,'app@example.invalid','fixture');
 INSERT INTO groups(id,name,platform,status) VALUES (201,'app-group','openai','active');
 INSERT INTO accounts(id,name,platform,type,credentials,status,schedulable) VALUES(301,'app-account','openai','apikey','{}','active',true);
 INSERT INTO account_groups(group_id,account_id) VALUES (201,301);
 INSERT INTO oauth_apps(id,client_id,config,secret_hash) VALUES(401,'calendar','{}','fixture');
 INSERT INTO oauth_app_grants(id,app_id,user_id) VALUES(501,401,101);
 INSERT INTO api_keys(id,user_id,key,name,group_id,status) VALUES
 (601,101,'app:first','app',201,'active'),(602,101,'app-personal','personal',201,'active');
 INSERT INTO oauth_app_bindings(grant_id,api_key_id,group_id) VALUES(501,601,201)`)
	assertBlockers(`["app_keys"]`)
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	driver := entsql.NewDriver(dialect.Postgres, entsql.Conn{ExecQuerier: tx})
	source := &regionalAuthSource{client: dbent.NewClient(dbent.Driver(driver)), sql: tx}
	exported, err := source.ListRegionalAuth(ctx, []int64{101})
	require.NoError(t, err)
	require.Len(t, exported, 1)
	require.Equal(t, int64(602), exported[0].APIKey.ID)
	_, err = readRegionalSalePolicy(ctx, tx, 101, 602, 301)
	require.NoError(t, err)
	_, err = readRegionalSalePolicy(ctx, tx, 101, 601, 301)
	require.ErrorIs(t, err, sql.ErrNoRows)
	require.NoError(t, tx.Commit())
	exec(`UPDATE api_keys SET status='disabled',quota=1 WHERE id=601`)
	assertBlockers(`["app_keys"]`)
	exec(`UPDATE oauth_app_bindings SET retired_at=now() WHERE api_key_id=601;
 INSERT INTO api_keys(id,user_id,key,name,group_id,status,quota) VALUES (603,101,'app:second','app',201,'active',1);
 INSERT INTO oauth_app_bindings(grant_id,api_key_id,group_id) VALUES(501,603,201);
 UPDATE api_keys SET deleted_at=now() WHERE id=602;
 INSERT INTO api_keys(id,user_id,key,name,group_id,status,deleted_at) VALUES (604,101,'app:unbound','orphan',201,'disabled',now())`)
	late, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = late.Rollback() }()
	for _, id := range []int64{602, 604} {
		_, err = incrementUsageBillingAPIKeyQuota(ctx, late, id, 0.25)
		require.ErrorIs(t, err, service.ErrAPIKeyNotFound)
	}
	_, err = incrementUsageBillingAPIKeyQuota(ctx, late, 601, 0.25)
	require.NoError(t, err)
	require.NoError(t, applyUsageBillingBatchAPIKeyQuota(ctx, late, 601, &usageBillingAmountGroup{sum: usageBillingAmount(0.5)}, nil, nil))
	require.NoError(t, late.Commit())
	repo := newAPIKeyRepositoryWithSQL(nil, db)
	state, err := repo.IncrementQuotaUsedAndGetState(ctx, 601, 0.25)
	require.NoError(t, err)
	require.Equal(t, 1.0, state.QuotaUsed)
	require.Equal(t, "disabled", state.Status)
	var ok bool
	require.NoError(t, db.QueryRowContext(ctx, `SELECT quota_used=1 AND status='quota_exhausted' FROM api_keys WHERE id=603`).Scan(&ok))
	require.True(t, ok)
	assertBlockers(`["app_keys"]`)
	exec(`UPDATE oauth_app_bindings SET retired_at=now() WHERE api_key_id=603`)
	assertBlockers(`[]`)
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*)=2 AND bool_and(retired_at IS NOT NULL) FROM oauth_app_bindings`).Scan(&ok))
	require.True(t, ok)

	exec(`INSERT INTO oauth_apps(id,client_id,config,secret_hash) VALUES (402,'channel','{}','fixture'),(403,'channel-late','{}','fixture'),(404,'channel-unbound','{}','fixture');
 INSERT INTO oauth_app_grants(id,app_id,user_id) VALUES (502,402,101),(503,403,101),(504,404,101);
 INSERT INTO api_keys(id,user_id,key,name,group_id,status,quota,quota_used,deleted_at) VALUES
 (607,101,'sk-app.late-old','old channel',201,'disabled',100,2,now()),
 (608,101,'sk-app.late-new','new channel',201,'active',100,7,NULL),
 (605,101,'sk-app.channel','channel',201,'active',100,0,NULL),
 (609,101,'sk-app.unbound','deleted unbound channel',201,'disabled',100,0,now()),
 (610,101,'sk-app.not-retired','deleted active binding',201,'disabled',100,0,now());
 INSERT INTO oauth_app_bindings(grant_id,api_key_id,group_id,retired_at) VALUES(503,607,201,now());
 INSERT INTO oauth_app_bindings(grant_id,api_key_id,group_id) VALUES(503,608,201),(502,605,201),(504,610,201);
`)
	lateChannel, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	_, err = incrementUsageBillingAPIKeyQuota(ctx, lateChannel, 607, 3)
	require.NoError(t, err)
	for _, id := range []int64{609, 610} {
		_, err = incrementUsageBillingAPIKeyQuota(ctx, lateChannel, id, 1)
		require.ErrorIs(t, err, service.ErrAPIKeyNotFound)
	}
	require.NoError(t, lateChannel.Commit())
	var lateQuota float64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT quota_used FROM api_keys WHERE id=608`).Scan(&lateQuota))
	require.Equal(t, float64(10), lateQuota, "late usage on a retired channel key must carry to the latest key")
	exec(`UPDATE oauth_app_grants SET revoked_at=now(),version=version+1 WHERE id=502`)
	require.NoError(t, db.QueryRowContext(ctx, `SELECT b.retired_at IS NOT NULL AND k.status='disabled' AND k.deleted_at IS NOT NULL
 FROM oauth_app_bindings b JOIN api_keys k ON k.id=b.api_key_id WHERE b.grant_id=502`).Scan(&ok))
	require.True(t, ok, "revoking a channel grant must retire only its bound channel key")
	assertBlockers(`[]`)
}
