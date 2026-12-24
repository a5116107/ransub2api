//go:build integration

package repository

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestProcurementSourceMappingsRequireExplicitCurrentRouteAndNeverAuthorizeDispatch(t *testing.T) {
	ctx := context.Background()
	db, client := UpstreamChannelsTestDatabase(t)
	defer func() { _ = db.Close(); _ = client.Close() }()
	repo := assertions.Type[service.ProcurementSourceMappingRepository](t, NewChannelRepository(db))

	groupA, accountA := seedProcurementSourceMappingRoute(t, db, "source-map-a", "openai")
	groupB, accountB := seedProcurementSourceMappingRoute(t, db, "source-map-b", "openai")
	externalID := strconv.FormatInt(groupA, 10)
	first, err := repo.CreateProcurementSourceMapping(ctx, domain.ProcurementSourceMappingCommand{
		Version: 1, SiteCode: "supplier-a", SiteName: "Supplier A", Platform: "openai",
		ExternalGroupID: externalID, ExternalGroupName: "Tier A", LocalGroupID: groupA, AccountID: accountA, Confirm: true,
	})
	require.NoError(t, err)
	require.Equal(t, externalID, first.ExternalGroupID)
	require.Equal(t, groupA, first.LocalGroupID, "equal numeric IDs remain separate explicit fields")
	require.Equal(t, service.ProcurementSourceConclusionPending, first.Conclusion)
	require.Equal(t, "current", first.RouteIdentity)
	require.Equal(t, "declared", first.SourceIdentity)
	require.Equal(t, "unverified", first.FixedGroupSelection)
	require.False(t, first.Dispatchable)

	// The same external ID at another site is a distinct namespace and can only
	// be attached through an explicit local account/group relation.
	second, err := repo.CreateProcurementSourceMapping(ctx, domain.ProcurementSourceMappingCommand{
		Version: 1, SiteCode: "supplier-b", SiteName: "Supplier B", Platform: "openai",
		ExternalGroupID: externalID, ExternalGroupName: "Tier B", LocalGroupID: groupB, AccountID: accountB, Confirm: true,
	})
	require.NoError(t, err)
	require.NotEqual(t, first.ID, second.ID)
	require.Equal(t, groupB, second.LocalGroupID)

	// An account cannot silently claim a second supplier site/group route.
	_, err = repo.CreateProcurementSourceMapping(ctx, domain.ProcurementSourceMappingCommand{
		Version: 1, SiteCode: "supplier-c", SiteName: "Supplier C", Platform: "openai",
		ExternalGroupID: "other", LocalGroupID: groupA, AccountID: accountA, Confirm: true,
	})
	require.ErrorIs(t, err, service.ErrProcurementSourceMappingConflict)

	// A changed endpoint invalidates the identity snapshot, while no map result
	// becomes dispatchable merely because the account route still exists.
	_, err = db.ExecContext(ctx, `UPDATE accounts SET credentials=jsonb_set(credentials,'{base_url}','"https://changed.example/v1"'::jsonb) WHERE id=$1`, accountA)
	require.NoError(t, err)
	page, err := repo.ListProcurementSourceMappings(ctx, "supplier-a", "openai", 1, 10, 0)
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Equal(t, service.ProcurementSourceConclusionStale, page.Items[0].Conclusion)
	require.Contains(t, page.Items[0].Reasons, "source_account_route_changed")
	require.False(t, page.Items[0].Dispatchable)

	// Pausing the external group is a versioned, explicit state change.
	paused, err := repo.SetProcurementSourceGroupEnabled(ctx, first.SourceGroupID, first.SourceGroupRevision, false, true)
	require.NoError(t, err)
	require.False(t, paused.Enabled)
	page, err = repo.ListProcurementSourceMappings(ctx, "supplier-a", "openai", 1, 10, 0)
	require.NoError(t, err)
	require.Equal(t, service.ProcurementSourceConclusionPaused, page.Items[0].Conclusion)

	// Deleting a mapping removes only the declaration, not the account or its
	// existing local Group membership.
	require.NoError(t, repo.DeleteProcurementSourceMapping(ctx, first.ID, first.Revision, true))
	var stillExists, stillMember bool
	require.NoError(t, db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM accounts WHERE id=$1),EXISTS(SELECT 1 FROM account_groups WHERE account_id=$1 AND group_id=$2)`, accountA, groupA).Scan(&stillExists, &stillMember))
	require.True(t, stillExists)
	require.True(t, stillMember)
}

func TestProcurementSourceMappingWritersLockSiteBeforeChildren(t *testing.T) {
	db, _ := UpstreamChannelsTestDatabase(t)
	repo := assertions.Type[service.ProcurementSourceMappingRepository](t, NewChannelRepository(db))
	group, account := seedProcurementSourceMappingRoute(t, db, "lock-order", "openai")
	mapping, err := repo.CreateProcurementSourceMapping(t.Context(), domain.ProcurementSourceMappingCommand{
		Version: 1, SiteCode: "lock-order", SiteName: "Lock order", Platform: "openai",
		ExternalGroupID: "external-1", LocalGroupID: group, AccountID: account, Confirm: true,
	})
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	holder, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = holder.Rollback() }()
	var id int64
	require.NoError(t, holder.QueryRowContext(ctx, `SELECT id FROM procurement_supplier_sites WHERE id=$1 FOR UPDATE`, mapping.SourceSiteID).Scan(&id))
	finished := make(chan error, 1)
	go func() {
		_, err := repo.SetProcurementSourceMappingEnabled(ctx, mapping.ID, mapping.Revision, false, true)
		finished <- err
	}()
	// The mutation must wait on the parent site without already holding a child
	// row lock. Otherwise create (site -> child) can deadlock with this writer.
	require.Eventually(t, func() bool {
		var waiting bool
		err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND pid<>pg_backend_pid() AND wait_event='transactionid')`).Scan(&waiting)
		return err == nil && waiting
	}, 3*time.Second, 20*time.Millisecond)
	err = holder.QueryRowContext(ctx, `SELECT id FROM procurement_supplier_group_accounts WHERE id=$1 FOR UPDATE NOWAIT`, mapping.ID).Scan(&id)
	_ = holder.Rollback()
	require.NoError(t, <-finished)
	require.NoError(t, err, "child must remain unlocked while the writer waits for its parent")
}

func TestProcurementSourceMappingProductReferenceConcurrency(t *testing.T) {
	db, client := UpstreamChannelsTestDatabase(t)
	groups := newGroupRepositoryWithSQL(client, db)
	repo := assertions.Type[service.ProcurementSourceMappingRepository](t, NewChannelRepository(db))
	draft := func(name string, sources ...int64) *service.Group {
		return &service.Group{Name: name, Platform: "openai", Status: "active", RateMultiplier: 1, SubscriptionType: service.SubscriptionTypeStandard,
			ProcurementPolicy: &domain.ProcurementPolicy{Version: 6, Revision: 1, Sources: &domain.ProcurementSources{}, Buckets: &domain.ProcurementBuckets{}, Quality: "not_required", Availability: "not_required", SourceGroupIDs: sources}}
	}
	prepare := func(t *testing.T, name string) domain.ProcurementSourceMappingCommand {
		t.Helper()
		target, _ := seedProcurementSourceMappingRoute(t, db, name+"-target", "openai")
		_, account := seedProcurementSourceMappingRoute(t, db, name+"-candidate", "openai")
		check, err := repo.ReviewProcurementRegistration(t.Context(), "openai", account, target)
		require.NoError(t, err)
		require.Equal(t, "join", check.Action)
		return domain.ProcurementSourceMappingCommand{Version: 1, SiteCode: name, SiteName: name, Platform: "openai", ExternalGroupID: "001", LocalGroupID: target, AccountID: account, Confirm: true, JoinLocalGroup: true, ExpectedRegistration: check.VersionKey}
	}
	startRegistration := func(t *testing.T, cmd domain.ProcurementSourceMappingCommand, blocker int) <-chan error {
		t.Helper()
		done := make(chan error, 1)
		go func() {
			_, err := repo.CreateProcurementSourceMapping(t.Context(), cmd)
			done <- err
		}()
		require.Eventually(t, func() bool {
			var waiting bool
			err := db.QueryRowContext(t.Context(), `SELECT EXISTS (SELECT FROM pg_stat_activity WHERE datname=current_database() AND $1=ANY(pg_blocking_pids(pid)))`, blocker).Scan(&waiting)
			return err == nil && waiting
		}, 3*time.Second, 20*time.Millisecond, "the registration must wait for this transaction")
		return done
	}
	t.Run("registration owns the source first", func(t *testing.T) {
		ctx := t.Context()
		cmd := prepare(t, "join-first")
		other, _ := seedProcurementSourceMappingRoute(t, db, "unrelated", "openai")
		product := draft("existing", other)
		require.NoError(t, groups.Create(ctx, product))
		lock, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer func() { _ = lock.Rollback() }()
		var pid int
		require.NoError(t, lock.QueryRowContext(ctx, `SELECT pg_backend_pid() FROM accounts WHERE id=$1 FOR UPDATE`, cmd.AccountID).Scan(&pid))
		// Registration has already locked its destination, but needs the account.
		done := startRegistration(t, cmd, pid)
		defer func() { _ = lock.Rollback(); require.NoError(t, <-done) }()
		for _, name := range []string{"create", "copy", "edit", "oauth"} {
			t.Run(name, func(t *testing.T) {
				writeCtx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
				defer cancel()
				g := draft(name, other, cmd.LocalGroupID)
				var err error
				switch name {
				case "create":
					err = groups.Create(writeCtx, g)
				case "copy":
					err = groups.CreateFromSource(writeCtx, g, product.ID)
				default:
					g.ID, g.ProcurementPolicy.Revision, g.RequireOAuthOnly = product.ID, 2, name == "oauth"
					g.ProcurementPolicyExpectedRevision = &product.ProcurementPolicy.Revision
					err = groups.Update(writeCtx, g)
				}
				require.ErrorIs(t, err, service.ErrProcurementPolicyConflict)
			})
		}
		var n int
		require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM groups WHERE name IN ('create','copy','edit','oauth')`).Scan(&n))
		require.Zero(t, n)
		require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM scheduler_outbox WHERE group_id=$1`, product.ID).Scan(&n))
		require.Equal(t, 1, n)
		current, err := groups.GetByIDLite(ctx, product.ID)
		require.NoError(t, err)
		require.Equal(t, []int64{other}, current.ProcurementPolicy.SourceGroupIDs)
		require.EqualValues(t, 1, current.ProcurementPolicy.Revision)
		require.NoError(t, groups.Create(ctx, draft("other-source", other)))
		// No policy revision means a legacy edit, not a request to replace the policy.
		current.ProcurementPolicy = draft("ignored", cmd.LocalGroupID).ProcurementPolicy
		current.Description = "legacy edit"
		require.NoError(t, groups.Update(ctx, current))
		require.Equal(t, []int64{other}, current.ProcurementPolicy.SourceGroupIDs)
	})
	t.Run("policy transaction owns the source first", func(t *testing.T) {
		ctx := t.Context()
		cmd := prepare(t, "policy-first")
		product := draft("updated-product")
		require.NoError(t, groups.Create(ctx, product))
		tx, err := client.Tx(ctx)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback() }()
		var pid int
		require.NoError(t, scanSingleRow(ctx, tx, `SELECT pg_backend_pid()`, nil, &pid))
		product.ProcurementPolicyExpectedRevision = &product.ProcurementPolicy.Revision
		product.ProcurementPolicy = draft("new", cmd.LocalGroupID).ProcurementPolicy.WithRevision(2)
		require.NoError(t, groups.Update(dbent.NewTxContext(ctx, tx), product))
		before, err := groups.GetByIDLite(ctx, product.ID)
		require.NoError(t, err)
		require.EqualValues(t, 1, before.ProcurementPolicy.Revision)
		done := startRegistration(t, cmd, pid)
		require.NoError(t, tx.Commit())
		require.ErrorIs(t, <-done, service.ErrProcurementSourceMappingConflict)
		check, err := repo.ReviewProcurementRegistration(ctx, cmd.Platform, cmd.AccountID, cmd.LocalGroupID)
		require.NoError(t, err)
		require.Equal(t, "sales", check.Action)
		var n int
		require.NoError(t, db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM account_groups WHERE account_id=$1 AND group_id=$2)+
		(SELECT count(*) FROM scheduler_outbox WHERE account_id=$1)+(SELECT count(*) FROM procurement_supplier_sites WHERE code=$3)+
		(SELECT count(*) FROM procurement_supplier_group_accounts WHERE account_id=$1)`, cmd.AccountID, cmd.LocalGroupID, cmd.SiteCode).Scan(&n))
		require.Zero(t, n)
	})
	t.Run("old review cannot join on a new writer", func(t *testing.T) {
		ctx := t.Context()
		cmd := prepare(t, "older-review")
		var accountAt, groupAt time.Time
		tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		require.NoError(t, err)
		defer func() { _ = tx.Rollback() }()
		require.NoError(t, tx.QueryRowContext(ctx, `SELECT a.updated_at,g.updated_at FROM accounts a,groups g WHERE a.id=$1 AND g.id=$2`, cmd.AccountID, cmd.LocalGroupID).Scan(&accountAt, &groupAt))
		route, err := accountRouteFingerprint(ctx, tx, cmd.AccountID, false)
		require.NoError(t, err)
		require.NoError(t, tx.Commit())
		// The prior writer checks equality against this exact v1 review, too.
		legacy := fmt.Sprintf("registration/v1:openai:%d:%d:join:false:%d:%d:%d:%x", cmd.AccountID, cmd.LocalGroupID, accountAt.UnixMicro(), groupAt.UnixMicro(), time.Time{}.UnixMicro(), route)
		old := cmd
		old.ExpectedRegistration = fmt.Sprintf("%x", sha256.Sum256([]byte(legacy)))
		require.NotEqual(t, old.ExpectedRegistration, cmd.ExpectedRegistration)
		_, err = repo.CreateProcurementSourceMapping(ctx, old)
		require.ErrorIs(t, err, service.ErrProcurementSourceMappingConflict)
		_, err = repo.CreateProcurementSourceMapping(ctx, cmd)
		require.NoError(t, err)
	})
	t.Run("failed publication preserves the stored policy and draft", func(t *testing.T) {
		ctx := t.Context()
		source, _ := seedProcurementSourceMappingRoute(t, db, "publish", "openai")
		product := draft("before")
		require.NoError(t, groups.Create(ctx, product))
		_, err := db.ExecContext(ctx, `CREATE FUNCTION fail_product_update() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		IF EXISTS(SELECT FROM groups WHERE id=NEW.group_id AND name='after') THEN RAISE EXCEPTION 'failed publication'; END IF;
		RETURN NEW; END $$; CREATE TRIGGER fail_product_update BEFORE INSERT ON scheduler_outbox FOR EACH ROW EXECUTE FUNCTION fail_product_update()`)
		require.NoError(t, err)
		change := draft("after", source)
		require.ErrorContains(t, groups.Create(ctx, change), "failed publication")
		require.Zero(t, change.ID)
		change.ID = product.ID
		change.ProcurementPolicy.Revision = 2
		change.ProcurementPolicyExpectedRevision = &product.ProcurementPolicy.Revision
		require.ErrorContains(t, groups.Update(ctx, change), "failed publication")
		require.NotNil(t, change.ProcurementPolicyExpectedRevision)
		current, err := groups.GetByIDLite(ctx, product.ID)
		require.NoError(t, err)
		require.Equal(t, "before", current.Name)
		require.EqualValues(t, 1, current.ProcurementPolicy.Revision)
		require.Nil(t, current.ProcurementPolicy.SourceGroupIDs)
	})
	t.Run("outer rollback releases sources and outbox", func(t *testing.T) {
		ctx := t.Context()
		cmd := prepare(t, "rolled-back")
		tx, err := client.Tx(ctx)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback() }()
		txCtx := dbent.NewTxContext(ctx, tx)
		first, second := draft("first", cmd.LocalGroupID), draft("second", cmd.LocalGroupID)
		require.NoError(t, groups.Create(txCtx, first))
		require.NoError(t, groups.CreateFromSource(txCtx, second, first.ID))
		require.NoError(t, tx.Rollback())
		var n int
		require.NoError(t, db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM groups WHERE id IN ($1,$2))+(SELECT count(*) FROM scheduler_outbox WHERE group_id IN ($1,$2))`, first.ID, second.ID).Scan(&n))
		require.Zero(t, n)
		_, err = repo.CreateProcurementSourceMapping(ctx, cmd)
		require.NoError(t, err)
	})
}

func seedProcurementSourceMappingRoute(t *testing.T, db *sql.DB, name, platform string) (int64, int64) {
	t.Helper()
	var groupID, accountID int64
	err := db.QueryRow(`INSERT INTO groups(name,platform,status) VALUES($1,$2,'active') RETURNING id`, name+"-group", platform).Scan(&groupID)
	require.NoError(t, err)
	credentials, err := json.Marshal(map[string]string{"api_key": "fixture-" + name, "base_url": "https://" + name + ".example/v1"})
	require.NoError(t, err)
	err = db.QueryRow(`INSERT INTO accounts(name,platform,type,credentials,status,schedulable) VALUES($1,$2,'apikey',$3::jsonb,'active',true) RETURNING id`, name+"-account", platform, string(credentials)).Scan(&accountID)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, accountID, groupID)
	require.NoError(t, err)
	return groupID, accountID
}

func TestProcurementSourceMappingCreateRejectsPlatformAndMembershipMismatch(t *testing.T) {
	ctx := context.Background()
	db, client := UpstreamChannelsTestDatabase(t)
	defer func() { _ = db.Close(); _ = client.Close() }()
	repo := assertions.Type[service.ProcurementSourceMappingRepository](t, NewChannelRepository(db))
	groupID, accountID := seedProcurementSourceMappingRoute(t, db, "source-map-negative", "openai")
	_, err := repo.CreateProcurementSourceMapping(ctx, domain.ProcurementSourceMappingCommand{
		Version: 1, SiteCode: "supplier-negative", SiteName: "Supplier Negative", Platform: "anthropic",
		ExternalGroupID: "group-9", LocalGroupID: groupID, AccountID: accountID, Confirm: true,
	})
	require.ErrorIs(t, err, service.ErrProcurementSourceMappingInvalid)
	_, err = db.ExecContext(ctx, `DELETE FROM account_groups WHERE account_id=$1 AND group_id=$2`, accountID, groupID)
	require.NoError(t, err)
	_, err = repo.CreateProcurementSourceMapping(ctx, domain.ProcurementSourceMappingCommand{
		Version: 1, SiteCode: "supplier-negative", SiteName: "Supplier Negative", Platform: "openai",
		ExternalGroupID: "group-9", LocalGroupID: groupID, AccountID: accountID, Confirm: true,
	})
	require.ErrorIs(t, err, service.ErrProcurementSourceMappingInvalid)
}

func TestProcurementSourceMappingInventoryIsPagedAndSearchable(t *testing.T) {
	ctx := context.Background()
	db, client := UpstreamChannelsTestDatabase(t)
	defer func() { _ = db.Close(); _ = client.Close() }()
	repo := assertions.Type[service.ProcurementSourceMappingRepository](t, NewChannelRepository(db))
	for i := range 100 {
		groupID, accountID := seedProcurementSourceMappingRoute(t, db, fmt.Sprintf("source-map-page-%d", i), "openai")
		_, err := repo.CreateProcurementSourceMapping(ctx, domain.ProcurementSourceMappingCommand{
			Version: 1, SiteCode: fmt.Sprintf("supplier-page-%d", i), SiteName: fmt.Sprintf("Supplier Page %d", i), Platform: "openai",
			ExternalGroupID: fmt.Sprintf("external-%05d", i), LocalGroupID: groupID, AccountID: accountID, Confirm: true,
		})
		require.NoError(t, err)
	}
	page, err := repo.ListProcurementSourceMappings(ctx, "supplier-page", "openai", 1, 2, 0)
	require.NoError(t, err)
	require.EqualValues(t, 100, page.Total)
	require.Len(t, page.Items, 2)
	page, err = repo.ListProcurementSourceMappings(ctx, "external-00042", "openai", 1, 10, 0)
	require.NoError(t, err)
	require.EqualValues(t, 1, page.Total)
	require.Equal(t, "external-00042", page.Items[0].ExternalGroupID)
	groupID := page.Items[0].LocalGroupID
	scoped, err := repo.ListProcurementSourceMappings(ctx, "supplier-page", "openai", 1, 2, groupID)
	require.NoError(t, err)
	require.EqualValues(t, 1, scoped.Total)
	require.Len(t, scoped.Items, 1)
	require.Equal(t, groupID, scoped.Items[0].LocalGroupID)
	outside, err := repo.ListProcurementSourceMappings(ctx, "supplier-page", "gemini", 1, 2, groupID)
	require.NoError(t, err)
	require.Zero(t, outside.Total)
	require.Empty(t, outside.Items)
	last, err := repo.ListProcurementSourceMappings(ctx, "supplier-page", "openai", 5, 20, 0)
	require.NoError(t, err)
	require.Len(t, last.Items, 20)
	for _, item := range last.Items {
		require.False(t, item.Dispatchable)
	}
	_, err = repo.ListProcurementSourceMappings(ctx, "", "", 1, 101, 0)
	require.ErrorIs(t, err, service.ErrProcurementSourceMappingInvalid)
}

func TestProcurementSourceMappingRouteAndMembershipDriftStaysUnverified(t *testing.T) {
	db, _ := UpstreamChannelsTestDatabase(t)
	repo := assertions.Type[service.ProcurementSourceMappingRepository](t, NewChannelRepository(db))
	group, account := seedProcurementSourceMappingRoute(t, db, "drift", "openai")
	mapping, err := repo.CreateProcurementSourceMapping(t.Context(), domain.ProcurementSourceMappingCommand{
		Version: 1, SiteCode: "drift", SiteName: "Drift", Platform: "openai", ExternalGroupID: "fixed-1", LocalGroupID: group, AccountID: account, Confirm: true,
	})
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE accounts SET credentials=jsonb_set(credentials,'{api_key}','"rotated-private-key"'::jsonb) WHERE id=$1`, account)
	require.NoError(t, err)
	changed, err := repo.SetProcurementSourceMappingEnabled(t.Context(), mapping.ID, mapping.Revision, true, true)
	require.NoError(t, err)
	require.Equal(t, service.ProcurementSourceConclusionStale, changed.Conclusion, "resuming a declaration does not renew its route evidence")
	_, err = db.Exec(`DELETE FROM account_groups WHERE account_id=$1 AND group_id=$2`, account, group)
	require.NoError(t, err)
	page, err := repo.ListProcurementSourceMappings(t.Context(), "drift", "", 1, 20, 0)
	require.NoError(t, err)
	require.Contains(t, page.Items[0].Reasons, "source_account_not_in_local_group")
	_, err = db.Exec(`UPDATE accounts SET deleted_at=NOW() WHERE id=$1`, account)
	require.NoError(t, err)
	page, err = repo.ListProcurementSourceMappings(t.Context(), "drift", "", 1, 20, 0)
	require.NoError(t, err)
	require.Contains(t, page.Items[0].Reasons, "source_account_deleted")
	require.Equal(t, "unknown", page.Items[0].RouteIdentity)
}

func TestProcurementSourceMappingFailedInsertRollsBackEntireDeclaration(t *testing.T) {
	db, _ := UpstreamChannelsTestDatabase(t)
	repo := assertions.Type[service.ProcurementSourceMappingRepository](t, NewChannelRepository(db))
	group, account := seedProcurementSourceMappingRoute(t, db, "rollback", "openai")
	_, err := db.Exec(`CREATE FUNCTION source_mapping_fixture_fail() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'fixture insert failure'; END $$;
 CREATE TRIGGER source_mapping_fixture_fail BEFORE INSERT ON procurement_supplier_group_accounts FOR EACH ROW EXECUTE FUNCTION source_mapping_fixture_fail()`)
	require.NoError(t, err)
	command := domain.ProcurementSourceMappingCommand{Version: 1, SiteCode: "rollback", SiteName: "Rollback", Platform: "openai", ExternalGroupID: "fixed-1", LocalGroupID: group, AccountID: account, Confirm: true}
	_, err = repo.CreateProcurementSourceMapping(t.Context(), command)
	require.Error(t, err)
	var sites, groups, mappings int
	require.NoError(t, db.QueryRow(`SELECT (SELECT count(*) FROM procurement_supplier_sites),(SELECT count(*) FROM procurement_supplier_groups),(SELECT count(*) FROM procurement_supplier_group_accounts)`).Scan(&sites, &groups, &mappings))
	require.Zero(t, sites)
	require.Zero(t, groups)
	require.Zero(t, mappings)
	_, err = db.Exec(`DROP TRIGGER source_mapping_fixture_fail ON procurement_supplier_group_accounts; DROP FUNCTION source_mapping_fixture_fail()`)
	require.NoError(t, err)
	created, err := repo.CreateProcurementSourceMapping(t.Context(), command)
	require.NoError(t, err)
	require.False(t, created.Dispatchable)
}

func TestProcurementSourceMappingInventoryEvidenceAtScale(t *testing.T) {
	db, _ := UpstreamChannelsTestDatabase(t)
	repo := assertions.Type[service.ProcurementSourceMappingRepository](t, NewChannelRepository(db))
	at := time.Now().UTC().Add(-time.Minute)
	fresh := at.Add(time.Hour)
	for i := range 100 {
		for _, platform := range []string{"openai", "gemini"} {
			name := fmt.Sprintf("evidence-scale-%03d-%s", i, platform)
			group, account := seedProcurementSourceMappingRoute(t, db, name, platform)
			snapshot := service.UpstreamBillingProbeSnapshot{Status: "ok", LastAttemptAt: at, ReceivedAt: &at, FreshUntil: &fresh,
				Data: map[string]any{"object": "sub2api.key_billing", "schema_version": 1, "billing_scope": "token", "resolved_rate_multiplier": .1, "selected_group_id": "42", "observed_at": at.Format(time.RFC3339Nano),
					"rate_applicability": map[string]any{"schema_version": 1, "source_version": "scale-1", "observed_at": at, "expires_at": fresh, "entries": []any{map[string]any{
						"model": platform + "-fixture", "protocol": "responses_http", "service_tier": "unspecified", "reasoning_effort": "unspecified", "context": "all", "group_rate_applies": true}}}}}
			raw, err := json.Marshal(snapshot)
			require.NoError(t, err)
			_, err = db.Exec(`UPDATE accounts SET credentials=credentials||'{"header_override_enabled":true,"header_overrides":{"X-Sub2API-Group-ID":"42"}}'::jsonb,extra=jsonb_set(COALESCE(extra,'{}'::jsonb),'{upstream_billing_probe}',$2::jsonb) WHERE id=$1`, account, string(raw))
			require.NoError(t, err)
			_, err = repo.CreateProcurementSourceMapping(t.Context(), domain.ProcurementSourceMappingCommand{Version: 1, SiteCode: fmt.Sprintf("evidence-scale-%03d", i), SiteName: fmt.Sprintf("Supplier %03d", i), Platform: platform, ExternalGroupID: "42", ExternalGroupName: "Same group name", LocalGroupID: group, AccountID: account, Confirm: true})
			require.NoError(t, err)
		}
	}
	var before, after string
	digest := `SELECT md5(string_agg(id::text||ctid::text||xmin::text||extra::text,'' ORDER BY id)) FROM accounts`
	require.NoError(t, db.QueryRow(digest).Scan(&before))
	start := time.Now()
	page, err := repo.ListProcurementSourceMappings(t.Context(), "evidence-scale", "", 1, 100, 0)
	require.NoError(t, err)
	require.EqualValues(t, 200, page.Total)
	require.Len(t, page.Items, 100)
	for _, row := range page.Items {
		if row.Platform == "openai" {
			require.Equal(t, "receipt_confirmed", row.Evidence.Selection.Status)
			require.Equal(t, "42", row.Evidence.Selection.GroupID)
			require.Equal(t, "openai-fixture", row.Evidence.Models.Entries[0].Model)
		} else {
			// Gemini's existing forwarder does not apply these header
			// overrides. A stored receipt must not invent routing support.
			require.Equal(t, "unverified", row.Evidence.Selection.Status)
			require.Empty(t, row.Evidence.Models.Entries)
		}
		require.False(t, row.Dispatchable)
	}
	next, err := repo.ListProcurementSourceMappings(t.Context(), "evidence-scale", "", 2, 100, 0)
	require.NoError(t, err)
	require.Len(t, next.Items, 100)
	require.NotEqual(t, page.Items[0].ID, next.Items[0].ID)
	filtered, err := repo.ListProcurementSourceMappings(t.Context(), "evidence-scale-097", "gemini", 1, 20, 0)
	require.NoError(t, err)
	require.EqualValues(t, 1, filtered.Total)
	require.Equal(t, "gemini", filtered.Items[0].Platform)
	require.Equal(t, "unverified", filtered.Items[0].Evidence.Selection.Status)
	require.Empty(t, filtered.Items[0].Evidence.Models.Entries)
	sitesStarted := time.Now()
	seen := map[int64]bool{}
	for p := 1; p <= 5; p++ {
		result, err := repo.ListProcurementSourceMappings(t.Context(), "evidence-scale", "", p, 20, 0, service.ProcurementSiteView{})
		require.NoError(t, err)
		require.EqualValues(t, 100, result.Total)
		require.Equal(t, 200, result.Inventory.Rows)
		require.Zero(t, result.Inventory.Problems)
		require.Len(t, result.Inventory.Sites, 20)
		require.Empty(t, result.Items)
		for _, site := range result.Inventory.Sites {
			require.False(t, seen[site.ID])
			seen[site.ID] = true
			require.ElementsMatch(t, []string{"gemini", "openai"}, site.Platforms)
			require.Equal(t, 2, site.Groups)
			require.Equal(t, 2, site.Pending)
		}
	}
	require.Len(t, seen, 100)
	t.Logf("100 sites / 200 registrations: five distinct site pages and cross-page totals in %s", time.Since(sitesStarted))
	for _, ctx := range []context.Context{service.WithObserverScope(t.Context(), []int64{1}), adminaccess.WithPrincipal(t.Context(), &adminaccess.Principal{})} {
		_, err = repo.ListProcurementSourceMappings(ctx, "", "", 1, 20, 0, service.ProcurementSiteView{})
		require.ErrorIs(t, err, service.ErrObserverScope)
	}
	require.NoError(t, db.QueryRow(digest).Scan(&after))
	require.Equal(t, before, after, "registry evidence reads must not touch accounts or renew quotation TTLs")
	t.Logf("100 sites / 200 explicit routes, two 100-row pages and vendor/search read: %s", time.Since(start))
}

func TestProcurementSourceMappingSiteRoutesAndLimit(t *testing.T) {
	db, _ := UpstreamChannelsTestDatabase(t)
	repo := assertions.Type[service.ProcurementSourceMappingRepository](t, NewChannelRepository(db))
	local, primary := seedProcurementSourceMappingRoute(t, db, "site-primary", "openai")
	second, child := seedProcurementSourceMappingRoute(t, db, "site-child", "openai")
	var proxy int64
	require.NoError(t, db.QueryRow(`INSERT INTO proxies(name,protocol,host,port) VALUES('site-test','http','127.0.0.1',9981) RETURNING id`).Scan(&proxy))
	_, err := db.Exec(`UPDATE accounts SET proxy_id=$1 WHERE id=$2`, proxy, primary)
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE accounts SET parent_account_id=$1,quota_dimension='spark' WHERE id=$2`, primary, child)
	require.NoError(t, err)
	var siteID int64
	for group, account := range map[int64]int64{local: primary, second: child} {
		item, err := repo.CreateProcurementSourceMapping(t.Context(), domain.ProcurementSourceMappingCommand{Version: 1, SiteCode: "route-limit", SiteName: "Site", Platform: "openai", ExternalGroupID: fmt.Sprint(account), LocalGroupID: group, AccountID: account, Confirm: true})
		require.NoError(t, err)
		siteID = item.SourceSiteID
	}
	view := service.ProcurementSiteView{SiteID: siteID, SitePage: 1}
	read := func(want string, problems int) {
		t.Helper()
		page, err := repo.ListProcurementSourceMappings(t.Context(), "route-limit", "", 1, 20, 0, view)
		require.NoError(t, err)
		require.Equal(t, problems, page.Inventory.Problems)
		require.Len(t, page.Items, 2)
		for _, item := range page.Items {
			require.Equal(t, want, item.RouteIdentity)
		}
	}
	read("current", 0)
	_, err = db.Exec(`UPDATE proxies SET port=9982 WHERE id=$1`, proxy)
	require.NoError(t, err)
	read("changed", 2)
	_, err = db.Exec(`UPDATE proxies SET deleted_at=now() WHERE id=$1`, proxy)
	require.NoError(t, err)
	read("unknown", 2)
	_, err = db.Exec(`INSERT INTO procurement_supplier_groups(site_id,platform,external_group_id,local_group_id) SELECT $1,'openai','empty-'||n,$2 FROM generate_series(1,9999) n`, siteID, local)
	require.NoError(t, err)
	_, err = repo.ListProcurementSourceMappings(t.Context(), "route-limit", "", 1, 20, 0, view)
	require.ErrorIs(t, err, service.ErrProcurementInventoryTooLarge)
	page, err := repo.ListProcurementSourceMappings(t.Context(), "empty-", "", 1, 20, 0, view)
	require.NoError(t, err)
	require.Equal(t, 9999, page.Inventory.Problems)
	require.Len(t, page.Items, 20)
}

// Exercise the full site/claim read matrix without issuing probes or treating
// the two routes sharing the same credential as independent capacity.
func TestProcurementSourceMappingClaimMatrix(t *testing.T) {
	ctx := t.Context()
	db, client := UpstreamChannelsTestDatabase(t)
	repo := assertions.Type[service.ProcurementSourceMappingRepository](t, NewChannelRepository(db))
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := tx.ExecContext(ctx, query, args...)
		require.NoError(t, err)
	}
	encode := func(v any) string {
		t.Helper()
		raw, err := json.Marshal(v)
		require.NoError(t, err)
		return string(raw)
	}
	exec(`INSERT INTO procurement_supplier_sites(code,name) SELECT 'matrix-'||lpad(n::text,3,'0'),'Same supplier' FROM generate_series(1,100) n`)
	at := time.Now().UTC().Add(-time.Minute)
	until := at.Add(time.Hour)
	for _, platform := range []string{"openai", "anthropic", "gemini"} {
		entries := []map[string]any{}
		for _, model := range []string{"one", "two"} {
			for _, tier := range []string{"unspecified", "priority"} {
				entries = append(entries, map[string]any{"model": platform + "-" + model, "protocol": "responses_http", "service_tier": tier, "reasoning_effort": "unspecified", "context": "all", "group_rate_applies": true})
			}
		}
		for i, rate := range []float64{.05, .1, .2} {
			external := strconv.Itoa(41 + i)
			source := "matrix-" + platform + "-" + external
			creds := map[string]any{"api_key": "matrix-shared", "base_url": "https://matrix.invalid/v1", "header_override_enabled": true, "header_overrides": map[string]any{"X-Sub2API-Group-ID": external}}
			fingerprint := service.AccountRouteFingerprint(&service.Account{Platform: platform, Type: "apikey", Credentials: creds})
			snap := service.UpstreamBillingProbeSnapshot{Status: "ok", LastAttemptAt: at, ReceivedAt: &at, FreshUntil: &until, Data: map[string]any{"object": "sub2api.key_billing", "schema_version": 1, "billing_scope": "token", "peak_rate_enabled": false, "resolved_rate_multiplier": rate, "selected_group_id": external, "observed_at": at, "rate_applicability": map[string]any{"schema_version": 1, "source_version": "matrix", "observed_at": at, "expires_at": until, "entries": entries}}}
			exec(`INSERT INTO groups(name,platform,rate_multiplier) VALUES($1,$2,$3)`, source, platform, rate)
			exec(`INSERT INTO procurement_supplier_groups(site_id,platform,external_group_id,local_group_id)
     SELECT s.id,g.platform,$2,g.id FROM procurement_supplier_sites s CROSS JOIN groups g WHERE g.name=$1 AND s.code LIKE 'matrix-%'`, source, external)
			exec(`WITH inserted AS (INSERT INTO accounts(name,platform,type,credentials,extra,schedulable)
     SELECT 'pair-'||sg.id||'-'||n,sg.platform,'apikey',$2::jsonb,jsonb_build_object('upstream_billing_probe',$3::jsonb),true
     FROM procurement_supplier_groups sg JOIN groups g ON sg.local_group_id=g.id CROSS JOIN generate_series(1,2) n WHERE g.name=$1 RETURNING id,name),
     mappings AS (INSERT INTO procurement_supplier_group_accounts(source_group_id,site_id,platform,account_id,route_fingerprint)
       SELECT sg.id,sg.site_id,sg.platform,a.id,$4 FROM inserted a JOIN procurement_supplier_groups sg ON sg.id=split_part(a.name,'-',2)::bigint RETURNING account_id,source_group_id)
     INSERT INTO account_groups(account_id,group_id) SELECT m.account_id,sg.local_group_id FROM mappings m JOIN procurement_supplier_groups sg ON sg.id=m.source_group_id`, source, encode(creds), encode(snap), fingerprint[:])
			exec(`WITH products AS (INSERT INTO groups(name,platform,profit_control_enabled) SELECT $1||'-sale-'||n,$2,true FROM generate_series(1,5) n RETURNING id)
     INSERT INTO account_groups(account_id,group_id) SELECT ag.account_id,p.id FROM products p CROSS JOIN account_groups ag JOIN groups g ON g.id=ag.group_id WHERE g.name=$1`, source, platform)
		}
	}
	require.NoError(t, tx.Commit())
	var scopes int
	require.NoError(t, db.QueryRow(`SELECT sum(jsonb_array_length(extra->'upstream_billing_probe'->'data'->'rate_applicability'->'entries')) FROM accounts WHERE name LIKE 'pair-%'`).Scan(&scopes))
	require.Equal(t, 7200, scopes)
	products, err := newGroupRepositoryWithSQL(client, db).ListSupplyProducts(ctx)
	require.NoError(t, err)
	require.Len(t, products, 45)
	for _, product := range products {
		require.EqualValues(t, 200, product.BoundAccounts)
		require.EqualValues(t, 200, product.EnabledAccounts)
	}
	start := time.Now()
	seen := map[int64]bool{}
	var last int64
	for n := 1; n <= 5; n++ {
		page, err := repo.ListProcurementSourceMappings(ctx, "matrix-", "", n, 20, 0, service.ProcurementSiteView{})
		require.NoError(t, err)
		require.Len(t, page.Inventory.Sites, 20)
		require.Empty(t, page.Items)
		require.Equal(t, 1800, page.Inventory.Rows)
		require.Zero(t, page.Inventory.Problems)
		for _, site := range page.Inventory.Sites {
			require.False(t, seen[site.ID])
			seen[site.ID] = true
			last = site.ID
			require.Equal(t, 9, site.Groups)
			require.Equal(t, 18, site.Pending)
			require.Len(t, site.Platforms, 3)
		}
	}
	require.Len(t, seen, 100)
	pages := time.Since(start)
	var ids []int64
	require.NoError(t, db.QueryRow(`SELECT array_agg(id ORDER BY id DESC) FROM accounts WHERE name LIKE 'pair-%'`).Scan(pq.Array(&ids)))
	require.Len(t, ids, 1800)
	start = time.Now()
	for i := 0; i < len(ids); i += service.SupplyImpactLimit {
		batch := ids[i : i+service.SupplyImpactLimit]
		list, err := repo.ListProcurementClaims(ctx, batch)
		require.NoError(t, err)
		require.Len(t, list, len(batch))
		for j, item := range list {
			require.Equal(t, batch[j], item.AccountID)
			require.Positive(t, item.MappingID)
			require.NotEmpty(t, item.SiteCode)
		}
	}
	_, err = repo.ListProcurementClaims(ctx, ids[:101])
	require.ErrorIs(t, err, service.ErrProcurementSourceMappingInvalid)
	for _, limited := range []context.Context{service.WithObserverScope(ctx, []int64{1}), adminaccess.WithPrincipal(ctx, &adminaccess.Principal{})} {
		_, err = repo.ListProcurementClaims(limited, ids[:1])
		require.ErrorIs(t, err, service.ErrObserverScope)
	}
	t.Logf("100 sites / 900 groups / 1800 accounts / %d quoted scopes / %d products: five summary pages %s; 18 exact claim batches %s", scopes, len(products), pages, time.Since(start))
	page, err := repo.ListProcurementSourceMappings(ctx, "matrix-", "openai", 5, 20, 0, service.ProcurementSiteView{SiteID: last, SitePage: 1})
	require.NoError(t, err)
	require.Equal(t, 600, page.Inventory.Rows)
	require.Len(t, page.Items, 6)
	rates := map[float64]int{}
	for _, item := range page.Items {
		require.Equal(t, last, item.SourceSiteID)
		require.False(t, item.Dispatchable)
		require.Equal(t, "receipt_confirmed", item.Evidence.Selection.Status)
		require.Len(t, item.Evidence.Models.Entries, 4)
		require.NotNil(t, item.Evidence.Selection.EffectiveGroupRate)
		rates[*item.Evidence.Selection.EffectiveGroupRate]++
	}
	require.Equal(t, map[float64]int{.05: 2, .1: 2, .2: 2}, rates)
	// Share one account between the first two OpenAI sources. Count it
	// once for the product, retaining both groups for local failover order.
	first, second := page.Items[0], page.Items[2]
	require.Less(t, first.LocalGroupID, second.LocalGroupID)
	_, err = db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, first.AccountID, second.LocalGroupID)
	require.NoError(t, err)
	policy := &domain.ProcurementPolicy{Version: 6, Revision: 1, Sources: &domain.ProcurementSources{}, Buckets: &domain.ProcurementBuckets{}, Quality: "not_required", Availability: "not_required", SourceGroupIDs: []int64{first.LocalGroupID}}
	product := &service.Group{ID: products[0].ID, Platform: "openai", ProcurementPolicy: policy}
	single, err := loadProcurementSources(ctx, db, product)
	require.NoError(t, err)
	require.Len(t, single.AccountIDs, 200)
	require.Equal(t, []int64{first.LocalGroupID}, single.AccountSourceGroups[first.AccountID])
	policy.SourceGroupIDs = append(policy.SourceGroupIDs, second.LocalGroupID)
	combined, err := loadProcurementSources(ctx, db, product)
	require.NoError(t, err)
	require.Len(t, combined.AccountIDs, 400)
	require.Len(t, combined.AccountSourceGroups, 400)
	require.Equal(t, policy.SourceGroupIDs, combined.AccountSourceGroups[first.AccountID])
	require.Equal(t, []int64{second.LocalGroupID}, combined.AccountSourceGroups[second.AccountID])
	_, err = db.ExecContext(ctx, `UPDATE accounts SET status='inactive' WHERE id IN (SELECT account_id FROM procurement_supplier_group_accounts WHERE site_id=$1)`, last)
	require.NoError(t, err)
	failed, err := repo.ListProcurementSourceMappings(ctx, "matrix-", "", 1, 20, 0, service.ProcurementSiteView{SiteID: last, SitePage: 1, ProblemsOnly: true})
	require.NoError(t, err)
	require.Equal(t, 1, failed.Inventory.ProblemSites)
	require.Equal(t, 18, failed.Inventory.Problems)
	require.Len(t, failed.Items, 18)
	for _, row := range failed.Items {
		require.Equal(t, last, row.SourceSiteID)
		require.Empty(t, row.Evidence.Models.Entries)
		require.False(t, row.Dispatchable)
	}
}
