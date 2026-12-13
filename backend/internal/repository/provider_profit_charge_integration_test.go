//go:build integration

package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/requesttiming"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type profitChargeFixture struct {
	t                                     *testing.T
	db                                    *sql.DB
	r                                     *channelRepository
	pid, account, user, key, channel, seq int64
	epoch                                 time.Time
}

const profitChargeBase = "https://profit-fixture.invalid"

func newProfitChargeFixture(t *testing.T) *profitChargeFixture {
	t.Helper()
	db, _ := UpstreamChannelsTestDatabase(t)
	f := &profitChargeFixture{t: t, db: db, r: &channelRepository{db: db}}
	f.pid = f.provider()
	f.channel = f.id(`SELECT channel_id FROM provider_profit_links WHERE provider_id=$1`, f.pid)
	var err error
	f.epoch, err = f.r.ProviderProfitIdentityFrom(context.Background(), f.pid)
	require.NoError(t, err)
	f.account = f.imported(f.pid, 11)
	f.user = f.id(`INSERT INTO users(email,password_hash,balance) VALUES('reconcile@test.invalid','synthetic',23) RETURNING id`)
	f.key = f.id(`INSERT INTO api_keys(user_id,key,name) VALUES($1,'local-synthetic','fixture') RETURNING id`, f.user)
	return f
}
func (f *profitChargeFixture) id(q string, args ...any) int64 {
	f.t.Helper()
	var id int64
	require.NoError(f.t, f.db.QueryRow(q, args...).Scan(&id))
	return id
}
func (f *profitChargeFixture) exec(q string, args ...any) {
	f.t.Helper()
	_, err := f.db.Exec(q, args...)
	require.NoError(f.t, err)
}
func (f *profitChargeFixture) provider() int64 {
	pid := f.id(`INSERT INTO mature_providers(name,site_type,base_url) VALUES('fixture','sub2api',$1) RETURNING id`, profitChargeBase)
	f.exec(`UPDATE provider_profit_links SET cost_mode='wallet',revision=revision+1 WHERE provider_id=$1`, pid)
	return pid
}
func (f *profitChargeFixture) imported(provider, key int64) int64 {
	return f.id(`INSERT INTO accounts(name,type,platform,extra,credentials) VALUES('fixture','apikey','openai',jsonb_build_object('provider_binding',jsonb_build_object('provider_id',$1::bigint,'key_id',$2::text,'provider_revision',(SELECT revision FROM mature_providers WHERE id=$1))),jsonb_build_object('base_url',(SELECT rtrim(base_url,'/') FROM mature_providers WHERE id=$1),'api_key','fixture-only')) RETURNING id`, provider, fmt.Sprint(key))
}
func (f *profitChargeFixture) now() time.Time {
	f.t.Helper()
	var at time.Time
	require.NoError(f.t, f.db.QueryRow(`SELECT clock_timestamp()`).Scan(&at))
	return at
}
func (f *profitChargeFixture) usage(acct int64, up any, at time.Time) int64 {
	return f.usageWithIncome(acct, up, at, 1)
}
func (f *profitChargeFixture) usageWithIncome(acct int64, up any, at time.Time, income int) int64 {
	f.seq++
	return f.id(`INSERT INTO usage_logs(user_id,api_key_id,account_id,request_id,upstream_request_id,model,actual_cost,total_cost,created_at) VALUES($1,$2,$3,$4,$5,'fixture-model',$7,12,$6) RETURNING id`, f.user, f.key, acct, fmt.Sprintf("local-bill-%d", f.seq), up, at, income)
}
func profitRemote(id, key int64, req string, at time.Time) service.ProviderProfitRemoteCharge {
	return service.ProviderProfitRemoteCharge{UsageID: id, UserID: 4, KeyID: key, RequestID: req, CreatedAt: at, Amount: "0.000123456789123456789"}
}
func (f *profitChargeFixture) sync(w service.ProviderProfitWindow, rows ...service.ProviderProfitRemoteCharge) (service.ProviderProfitSyncResult, error) {
	return f.r.ReconcileProviderProfitCharges(context.Background(), f.pid, f.epoch, profitChargeBase, w, rows)
}
func (f *profitChargeFixture) counts(w service.ProviderProfitWindow, m, u int, rows ...service.ProviderProfitRemoteCharge) {
	f.t.Helper()
	out, err := f.sync(w, rows...)
	require.NoError(f.t, err)
	require.Equal(f.t, service.ProviderProfitSyncResult{Matched: m, Unmatched: u}, out)
	require.EqualValues(f.t, 1, f.id(`SELECT count(*) FROM provider_profit_sync_runs WHERE provider_id=$1 AND window_from=$2 AND window_until=$3`, f.pid, w.From, w.Until))
	require.EqualValues(f.t, m, f.id(`SELECT matched FROM provider_profit_sync_runs WHERE provider_id=$1 AND window_from=$2 AND window_until=$3`, f.pid, w.From, w.Until))
}
func (f *profitChargeFixture) snapshot(q string) string {
	f.t.Helper()
	var s string
	require.NoError(f.t, f.db.QueryRow(q).Scan(&s))
	return s
}

func TestProviderProfitChargesRequireUniqueImportedEvidence(t *testing.T) {
	f := newProfitChargeFixture(t)
	second := f.imported(f.pid, 11)
	different := f.imported(f.pid, 12)
	alias := f.imported(f.provider(), 11)
	at := f.now().Add(10 * time.Minute)
	w := service.ProviderProfitWindow{From: at, Until: at.Add(15 * time.Minute)}
	ok := f.usage(f.account, "exact", at)
	f.usage(different, "exact", at)
	f.usage(f.account, "duplicate", at)
	f.usage(second, "duplicate", at)
	f.usage(f.account, "edge-duplicate", at)
	f.usage(second, "edge-duplicate", at.Add(-time.Microsecond))
	f.usage(f.account, "alias-duplicate", at)
	f.usage(alias, "alias-duplicate", at)
	f.usage(f.account, nil, at)
	f.usage(f.account, "prefix", at)
	f.usage(f.account, "wrong-key", at)
	f.usage(f.account, "skew", at)
	f.usage(f.account, "end", w.Until)
	// The eleventh row in the requested window has no upstream ID. Its own
	// billing request_id matching the upstream (by design) is insufficient.
	f.usage(f.account, nil, at)
	rows := []service.ProviderProfitRemoteCharge{
		profitRemote(1, 11, "exact", at), profitRemote(2, 12, "exact", at), profitRemote(3, 11, "duplicate", at), profitRemote(4, 11, "edge-duplicate", at), profitRemote(5, 11, "alias-duplicate", at), profitRemote(6, 11, "client:prefix", at), profitRemote(7, 12, "wrong-key", at), profitRemote(8, 11, "skew", at.Add(service.ProviderProfitClockSkew+time.Microsecond)), profitRemote(9, 11, "local-bill-14", at), profitRemote(10, 11, "unrelated-wallet-activity", at),
	}
	const billing = `SELECT jsonb_build_array((SELECT jsonb_agg(to_jsonb(u) ORDER BY id) FROM usage_logs u),(SELECT jsonb_agg(to_jsonb(k) ORDER BY id) FROM api_keys k),(SELECT jsonb_agg(to_jsonb(u) ORDER BY id) FROM users u),(SELECT count(*) FROM usage_billing_quotes))::text`
	before := f.snapshot(billing)
	f.counts(w, 2, 9, rows...)
	f.counts(w, 2, 9, rows...)
	require.EqualValues(t, 2, f.id(`SELECT count(*) FROM provider_profit_charges`))
	require.Equal(t, before, f.snapshot(billing))
	var raw string
	require.NoError(t, f.db.QueryRow(`SELECT to_jsonb(c)::text FROM provider_profit_charges c WHERE usage_log_id=$1`, ok).Scan(&raw))
	for _, secret := range []string{"fixture-only", "profit-fixture.invalid", "exact", "local-bill"} {
		require.NotContains(t, raw, secret)
	}
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(raw), &fields))
	require.Equal(t, "null", string(fields["settled_amount"]))
	require.Equal(t, `"reported_usage"`, string(fields["evidence_kind"]))
	require.Equal(t, "0.000123456789123456789", string(fields["amount"]))
	// PostgreSQL instants are microsecond precise; a submicrosecond start
	// excludes exactly-at, and a submicrosecond end still includes it.
	f.counts(service.ProviderProfitWindow{From: at.Add(time.Nanosecond), Until: at.Add(time.Microsecond)}, 0, 0, rows...)
	f.counts(service.ProviderProfitWindow{From: at, Until: at.Add(time.Nanosecond)}, 2, 9, rows...)
}

func TestProviderProfitSupplierGroupRequiresMatchingTransportAndRetainedEvidence(t *testing.T) {
	f := newProfitChargeFixture(t)
	alias := f.imported(f.provider(), 11)
	start := f.now()
	at := f.now()
	window := service.ProviderProfitWindow{From: at, Until: at.Add(time.Hour)}
	const groupID int64 = 9007199254740993
	origin := providerProfitDigest(profitChargeBase)
	keyHash := config.UpstreamKeyFingerprint("fixture-only")
	require.Equal(t, origin, f.snapshot("SELECT provider_profit_origin('https://PROFIT-FIXTURE.invalid.:443/')"))
	require.Equal(t, keyHash, f.snapshot("SELECT DISTINCT credential_fingerprint FROM provider_profit_account_source_history WHERE effective_until IS NULL"))

	makeReceipt := func(request, site string, sent time.Time) requesttiming.ProviderUsageReceipt {
		return requesttiming.ProviderUsageReceipt{AccountID: f.account, SentAtUS: sent.UnixMicro(), OriginHash: site,
			RequestHash: providerProfitDigest(request), CredentialFingerprint: keyHash, ModelHash: providerProfitDigest("wire-model")}
	}
	saveReceipt := func(id int64, receipt requesttiming.ProviderUsageReceipt) {
		t.Helper()
		raw, err := json.Marshal(receipt)
		require.NoError(t, err)
		f.exec("INSERT INTO request_timing_details (usage_log_id,trace_id,detail,provider_usage_receipt) VALUES ($1,$2,'{}',$3::jsonb)", id, uuid.NewString(), string(raw))
	}

	type example struct {
		name, status string
		patch        func(*requesttiming.ProviderUsageReceipt, *service.ProviderProfitRemoteCharge)
		absent, tied bool
	}
	cases := []example{
		{name: "verified", status: "verified"},
		{name: "late-duplicate-trace", status: "verified"},
		{name: "late-duplicate-bill", status: "verified"},
		{name: "late-local-alias", status: "verified"},
		{name: "expired-trace", status: "verified"},
		{name: "correction-group-and-amount", status: "verified"},
		{name: "correction-model-and-debit", status: "verified"},
		{name: "correction-amount-only", status: "verified"},
		{name: "wrong-account", status: "pending", patch: func(r *requesttiming.ProviderUsageReceipt, _ *service.ProviderProfitRemoteCharge) { r.AccountID++ }},
		{name: "wrong-site", status: "pending", patch: func(r *requesttiming.ProviderUsageReceipt, _ *service.ProviderProfitRemoteCharge) {
			r.OriginHash = providerProfitDigest("https://another.invalid")
		}},
		{name: "wrong-credential", status: "pending", patch: func(r *requesttiming.ProviderUsageReceipt, _ *service.ProviderProfitRemoteCharge) {
			r.CredentialFingerprint = config.UpstreamKeyFingerprint("another-key")
		}},
		{name: "wrong-request", status: "pending", patch: func(r *requesttiming.ProviderUsageReceipt, _ *service.ProviderProfitRemoteCharge) {
			r.RequestHash = providerProfitDigest("other-request")
		}},
		{name: "old-binding", status: "pending", patch: func(r *requesttiming.ProviderUsageReceipt, _ *service.ProviderProfitRemoteCharge) {
			r.SentAtUS = f.epoch.Add(-time.Microsecond).UnixMicro()
		}},
		{name: "after-usage", status: "pending", patch: func(r *requesttiming.ProviderUsageReceipt, _ *service.ProviderProfitRemoteCharge) {
			r.SentAtUS = at.Add(time.Microsecond).UnixMicro()
		}},
		{name: "wrong-model", status: "conflict", patch: func(r *requesttiming.ProviderUsageReceipt, _ *service.ProviderProfitRemoteCharge) {
			r.ModelHash = providerProfitDigest("other-model")
		}},
		{name: "no-group", status: "pending", patch: func(_ *requesttiming.ProviderUsageReceipt, r *service.ProviderProfitRemoteCharge) {
			r.ReportedGroupID = 0
		}},
		{name: "no-trace", status: "pending", absent: true},
		{name: "duplicate-trace", status: "conflict", tied: true},
	}
	ids := make(map[string]int64, len(cases))
	bills := make([]service.ProviderProfitRemoteCharge, 0, len(cases))
	for i, tc := range cases {
		id := f.usage(f.account, tc.name, at)
		ids[tc.name] = id
		// Give each row a distinct public model for inspecting the API verdict.
		f.exec("UPDATE usage_logs SET requested_model=$2 WHERE id=$1", id, tc.name)
		bill := profitRemote(int64(i+1), 11, tc.name, at)
		bill.RequestedModel, bill.ReportedGroupID = "wire-model", groupID
		receipt := makeReceipt(tc.name, origin, start)
		if tc.patch != nil {
			tc.patch(&receipt, &bill)
		}
		if !tc.absent {
			saveReceipt(id, receipt)
		}
		if tc.tied {
			f.exec("INSERT INTO request_timing_details (usage_log_id,trace_id,detail) VALUES ($1,$2,'{}')", id, uuid.NewString())
		}
		bills = append(bills, bill)
	}
	count := len(cases)
	f.counts(window, count, 0, bills...)
	for _, tc := range cases {
		var group sql.NullInt64
		var conflict bool
		require.NoError(t, f.db.QueryRow("SELECT upstream_group_id,upstream_group_conflict FROM provider_profit_charges WHERE usage_log_id=$1", ids[tc.name]).Scan(&group, &conflict), tc.name)
		require.Equal(t, tc.status == "conflict", conflict, tc.name)
		require.Equal(t, tc.status == "verified", group.Valid, tc.name)
		if group.Valid {
			require.Equal(t, groupID, group.Int64)
		}
	}

	// Duplicate logs discovered after a proof must not keep advertising it.
	f.exec("INSERT INTO request_timing_details (usage_log_id,trace_id,detail) VALUES ($1,$2,'{}')", ids["late-duplicate-trace"], uuid.NewString())
	f.exec("UPDATE request_timing_details SET created_at=statement_timestamp()-interval '31 days' WHERE usage_log_id=$1", ids["expired-trace"])
	f.usage(alias, "late-local-alias", at)
	for i := range bills {
		if bills[i].RequestID == "late-duplicate-bill" {
			bills[i] = service.ProviderProfitRemoteCharge{UserID: bills[i].UserID, KeyID: bills[i].KeyID, RequestID: bills[i].RequestID, Ambiguous: true}
		}
	}
	f.counts(window, count-2, 2, bills...)
	debit := "0.00007813"
	settled := bills[0]
	settled.SettledAmount = &debit
	f.counts(window, 1, count-1, settled)
	changed := settled
	changed.ReportedGroupID++
	f.counts(window, 1, count-1, changed)
	f.counts(window, 1, count-1, settled)
	var frozen int64
	var amount, paid string
	require.NoError(t, f.db.QueryRow("SELECT upstream_group_id,amount::text,settled_amount::text FROM provider_profit_charges WHERE usage_log_id=$1", ids["verified"]).Scan(&frozen, &amount, &paid))
	require.Equal(t, groupID, frozen)
	require.Equal(t, bills[0].Amount, amount)
	require.Equal(t, debit, paid)
	_, err := f.db.Exec("UPDATE provider_profit_charges SET upstream_group_conflict=false WHERE usage_log_id=$1", ids["verified"])
	require.ErrorContains(t, err, "immutable")

	// An adjustment may disqualify an immutable charge as a monetary match
	// without making its request-time group contradiction disappear.
	for _, bill := range bills {
		settled := bill
		settled.SettledAmount = &debit
		correction := settled
		wantConflict := true
		switch bill.RequestID {
		case "correction-group-and-amount":
			correction.ReportedGroupID++
			correction.Amount = "0.5"
		case "correction-model-and-debit":
			correction.RequestedModel = "corrected-model"
			newDebit := "0.5"
			correction.SettledAmount = &newDebit
		case "correction-amount-only":
			correction.Amount = "0.5"
			wantConflict = false
		default:
			continue
		}
		f.counts(window, 1, count-1, settled)
		before := f.snapshot("SELECT synced_at::text FROM provider_profit_sync_runs")
		out, err := f.sync(window, correction)
		require.ErrorIs(t, err, service.ErrMatureProviderConflict)
		require.Zero(t, out)
		require.Equal(t, before, f.snapshot("SELECT synced_at::text FROM provider_profit_sync_runs"))
		var conflict bool
		require.NoError(t, f.db.QueryRow("SELECT upstream_group_id,amount::text,settled_amount::text,upstream_group_conflict FROM provider_profit_charges WHERE usage_log_id=$1", ids[bill.RequestID]).Scan(&frozen, &amount, &paid, &conflict))
		require.Equal(t, groupID, frozen)
		require.Equal(t, bill.Amount, amount)
		require.Equal(t, debit, paid)
		require.Equal(t, wantConflict, conflict, bill.RequestID)
	}

	// The async timing writer may arrive after the first bill sync.
	saveReceipt(ids["no-trace"], makeReceipt("no-trace", origin, start))
	f.counts(window, count-2, 2, bills...)

	// The same numeric group at a different site is a separate bucket even
	// after a single local account has been reassigned.
	const siteB = "https://second-fixture.invalid"
	pid := f.id("INSERT INTO mature_providers(name,site_type,base_url) VALUES ('Other fixture','sub2api',$1) RETURNING id", siteB)
	f.exec(`UPDATE accounts SET extra=jsonb_build_object('provider_binding',jsonb_build_object('provider_id',$2::bigint,'key_id','11','provider_revision',1)),
		credentials=jsonb_set(credentials,'{base_url}',to_jsonb($3::text)) WHERE id=$1`, f.account, pid, siteB)
	epoch, err := f.r.ProviderProfitIdentityFrom(t.Context(), pid)
	require.NoError(t, err)
	startB, atB := f.now(), f.now()
	for _, setup := range []struct {
		remote  service.ProviderProfitRemoteCharge
		hash    string
		owner   int64
		epoch   time.Time
		started time.Time
		base    string
	}{
		{profitRemote(101, 11, "same-group-site-a", at), origin, f.pid, f.epoch, start, profitChargeBase},
		{profitRemote(101, 11, "same-group-site-b", atB), providerProfitDigest(siteB), pid, epoch, startB, siteB},
	} {
		id := f.usage(f.account, setup.remote.RequestID, setup.remote.CreatedAt)
		f.exec("UPDATE usage_logs SET requested_model='same-public-model' WHERE id=$1", id)
		saveReceipt(id, makeReceipt(setup.remote.RequestID, setup.hash, setup.started))
		setup.remote.RequestedModel, setup.remote.ReportedGroupID = "wire-model", groupID
		out, err := f.r.ReconcileProviderProfitCharges(t.Context(), setup.owner, setup.epoch, setup.base, window, []service.ProviderProfitRemoteCharge{setup.remote})
		require.NoError(t, err)
		require.Equal(t, 1, out.Matched)
	}

	filter := service.UpstreamOperationsFilter{From: window.From, Until: f.now(), AccountID: f.account,
		Dimension: "account", ModelScope: "public", Sort: "requests", Direction: "desc", Page: 1, PageSize: 1}
	verdicts := map[string]string{}
	sites := map[string]string{}
	for {
		out, err := f.r.ReadUpstreamOperations(t.Context(), filter)
		require.NoError(t, err)
		require.Equal(t, "ready", out.SourceUsage.Status)
		var data struct {
			Total int
			Rows  []struct {
				Model  string  `json:"requested_model"`
				Status string  `json:"supplier_group_status"`
				Group  *string `json:"supplier_group_id"`
				Site   *string `json:"supplier_site_ref"`
			}
		}
		raw := string(out.SourceUsage.Data)
		for _, private := range []string{"fixture-only", keyHash, "upstream_group_trace_id", "provider_usage_receipt", "request_hash", "api_key_id", "user_id"} {
			require.NotContains(t, raw, private)
		}
		require.NoError(t, json.Unmarshal(out.SourceUsage.Data, &data))
		require.Len(t, data.Rows, 1)
		row := data.Rows[0]
		if row.Model == "same-public-model" {
			if row.Status == "verified" {
				require.NotNil(t, row.Site)
				sites[*row.Site] = row.Status
			}
		} else {
			require.NotContains(t, verdicts, row.Model, "pagination returned a duplicate")
			verdicts[row.Model] = row.Status
		}
		if row.Status == "verified" {
			require.NotNil(t, row.Group)
			require.Equal(t, strconv.FormatInt(groupID, 10), *row.Group)
		} else {
			require.Nil(t, row.Group)
			require.Nil(t, row.Site)
		}
		if filter.Page == data.Total {
			break
		}
		filter.Page++
	}
	require.Equal(t, map[string]string{origin: "verified", providerProfitDigest(siteB): "verified"}, sites)
	require.Equal(t, "pending", verdicts["expired-trace"])
	require.Equal(t, "verified", verdicts["no-trace"])
	require.Equal(t, "verified", verdicts["correction-amount-only"])
	for _, name := range []string{"verified", "late-duplicate-trace", "late-duplicate-bill", "late-local-alias", "correction-group-and-amount", "correction-model-and-debit"} {
		require.Equal(t, "conflict", verdicts[name], name)
	}
	f.exec("DELETE FROM request_timing_details WHERE usage_log_id=$1 AND provider_usage_receipt IS NULL", ids["late-duplicate-trace"])
	require.EqualValues(t, 1, f.id("SELECT count(*) FROM provider_profit_charges WHERE usage_log_id=$1 AND upstream_group_conflict", ids["late-duplicate-trace"]))
}

func TestProviderProfitChargesLargeWindowAtomicReplay(t *testing.T) {
	f := newProfitChargeFixture(t)
	const total = 5207
	start := f.now()
	at := f.now()
	w := service.ProviderProfitWindow{From: at, Until: at.Add(time.Hour)}
	f.exec(`INSERT INTO usage_logs(user_id,api_key_id,account_id,request_id,upstream_request_id,model,actual_cost,total_cost,created_at)
		SELECT $1,$2,$3,'local-'||i,'synthetic-bill-'||i,'fixture-model',1,12,$4 FROM generate_series(1,$5::int) AS i ORDER BY i`, f.user, f.key, f.account, at, total)
	remote := make([]service.ProviderProfitRemoteCharge, total)
	for i := range remote {
		remote[i] = profitRemote(int64(i+1), 11, fmt.Sprintf("synthetic-bill-%d", i+1), at)
		remote[i].Amount = "0.125"
	}
	// The first bill has two local candidates, farther apart than the skew.
	// Only a whole-window ambiguity check rejects the first one. A second
	// collision in the upper skew margin is not itself counted as unmatched.
	f.usage(f.account, remote[0].RequestID, at.Add(time.Minute*20))
	f.usage(f.account, remote[1].RequestID, w.Until)
	f.usage(f.account, nil, at)
	early, late, last := &remote[2], &remote[total-2], &remote[total-1]
	for _, bill := range []*service.ProviderProfitRemoteCharge{early, late} {
		bill.ReportedGroupID, bill.RequestedModel = 11, "fixture-model"
		receipt, err := json.Marshal(requesttiming.ProviderUsageReceipt{
			AccountID: f.account, SentAtUS: start.UnixMicro(), OriginHash: providerProfitDigest(profitChargeBase),
			RequestHash: providerProfitDigest(bill.RequestID), CredentialFingerprint: config.UpstreamKeyFingerprint("fixture-only"),
			ModelHash: providerProfitDigest(bill.RequestedModel),
		})
		require.NoError(t, err)
		f.exec(`INSERT INTO request_timing_details(usage_log_id,trace_id,detail,provider_usage_receipt)
			SELECT id,$2,'{}',$3::jsonb FROM usage_logs WHERE upstream_request_id=$1`, bill.RequestID, uuid.NewString(), string(receipt))
	}
	const matched, unmatched = total - 2, 4
	// The first batch promotes a debit and detects a group contradiction.
	// A later batch must roll back only the financial work, not the withdrawal.
	f.counts(w, 3, total-1, *early, *late, *last)
	require.EqualValues(t, 2, f.id("SELECT count(*) FROM provider_profit_charges WHERE upstream_group_id=11"))
	debit := "0.1"
	early.SettledAmount = &debit
	early.ReportedGroupID++
	last.Amount = "9"
	for _, bill := range []*service.ProviderProfitRemoteCharge{early, late} {
		out, err := f.sync(w, remote...)
		require.ErrorIs(t, err, service.ErrMatureProviderConflict)
		require.Zero(t, out)
		require.EqualValues(t, 3, f.id(`SELECT count(*) FROM provider_profit_charges`))
		require.Zero(t, f.id(`SELECT count(settled_amount) FROM provider_profit_charges`))
		require.EqualValues(t, 1, f.id(`SELECT count(*) FROM provider_profit_sync_runs`))
		require.EqualValues(t, 3, f.id(`SELECT matched FROM provider_profit_sync_runs`))
		require.EqualValues(t, 1, f.id(`SELECT count(*) FROM provider_profit_charges WHERE upstream_usage_id=$1 AND upstream_group_conflict`, bill.UsageID))
		// For the second pass the bill conflicts first; the group correction
		// in the last batch must still be processed.
		last.Amount = "0.125"
		early.Amount = "9"
		late.ReportedGroupID = 12
	}
	early.Amount = "0.125"
	for range 2 {
		f.counts(w, matched, unmatched, remote...)
		require.EqualValues(t, matched, f.id(`SELECT count(*) FROM provider_profit_charges`))
		require.EqualValues(t, 1, f.id(`SELECT count(*) FROM provider_profit_charges WHERE settled_amount=0.1`))
		require.Equal(t, "650.625", f.snapshot(`SELECT sum(amount)::text FROM provider_profit_charges`))
		require.Zero(t, f.id(`SELECT count(*) FROM provider_profit_charges WHERE upstream_usage_id IN (1,2)`))
	}
}

func TestProviderProfitChargesFreezeOwnershipAndPromoteOnlyMatchingDebit(t *testing.T) {
	f := newProfitChargeFixture(t)
	at := f.now()
	w := service.ProviderProfitWindow{From: at, Until: at.Add(time.Hour)}
	a := f.usage(f.account, "private-observation-a", at)
	b := f.usage(f.account, "private-observation-b", at)
	ra := profitRemote(100, 11, "private-observation-a", at)
	rb := profitRemote(101, 11, "private-observation-b", at)
	f.counts(w, 1, 1, ra)
	f.counts(w, 1, 1, ra)
	// Return different evidence about a previously frozen row together with
	// a new valid row. The entire statement must roll back, including b.
	bad := ra
	bad.Amount = "9"
	_, err := f.sync(w, bad, rb)
	require.ErrorIs(t, err, service.ErrMatureProviderConflict)
	require.Zero(t, f.id(`SELECT count(*) FROM provider_profit_charges WHERE usage_log_id=$1`, b))
	debit := "0.00007813"
	ra.SettledAmount = &debit
	f.counts(w, 2, 0, ra, rb)
	f.counts(w, 2, 0, ra, rb)
	check := func() {
		t.Helper()
		var amount, settled, kind string
		var channel, account, provider int64
		require.NoError(t, f.db.QueryRow(`SELECT amount::text,settled_amount::text,evidence_kind,channel_id,account_id,provider_id FROM provider_profit_charges WHERE usage_log_id=$1`, a).Scan(&amount, &settled, &kind, &channel, &account, &provider))
		require.Equal(t, ra.Amount, amount)
		require.Equal(t, debit, settled)
		require.Equal(t, "settled_debit", kind)
		require.Equal(t, []int64{f.channel, f.account, f.pid}, []int64{channel, account, provider})
	}
	check()
	bad = ra
	mismatch := "0.00007812"
	bad.SettledAmount = &mismatch
	_, err = f.sync(w, bad)
	require.ErrorIs(t, err, service.ErrMatureProviderConflict)
	check()
	ra.SettledAmount = nil
	f.counts(w, 1, 1, ra)
	check() // absence of proof on a later lookup does not erase the first one
	for _, q := range []string{`UPDATE provider_profit_charges SET settled_amount=NULL WHERE usage_log_id=$1`, `UPDATE provider_profit_charges SET provider_id=provider_id+1 WHERE usage_log_id=$1`, `DELETE FROM provider_profit_charges WHERE usage_log_id=$1`} {
		_, err := f.db.Exec(q, a)
		require.ErrorContains(t, err, "immutable")
	}
	// Relinking this provider changes only future ownership. The same evidence
	// is attributed to its original channel even when replayed after the edit.
	other := f.id(`INSERT INTO upstream_channels(code,name) VALUES('relink-fixture','relink fixture') RETURNING id`)
	f.exec(`UPDATE provider_profit_links SET channel_id=$1, revision=revision+1 WHERE provider_id=$2`, other, f.pid)
	f.counts(w, 2, 0, ra, rb)
	check()
	// An event before/after a channel move is not one proven owner.
	cross := profitRemote(102, 11, "across-link", f.now())
	f.usage(f.account, cross.RequestID, at)
	f.counts(w, 0, 3, cross)
	f.exec(`UPDATE accounts SET credentials=jsonb_set(credentials,'{api_key}','"other-key"') WHERE id=$1`, f.account)
	unattributed := f.now()
	f.usage(f.account, "after-key-edit", unattributed)
	f.counts(w, 0, 3, profitRemote(103, 11, "after-key-edit", unattributed))
	check()
	// A racing administrative account edit invalidates the captured session,
	// even if its base URL and numeric upstream key IDs still look identical.
	f.exec(`UPDATE mature_providers SET account='other-account', revision=revision+1 WHERE id=$1`, f.pid)
	_, err = f.sync(w, ra)
	require.ErrorIs(t, err, service.ErrMatureProviderConflict)
	f.epoch, err = f.r.ProviderProfitIdentityFrom(context.Background(), f.pid)
	require.NoError(t, err)
	f.counts(w, 0, 3, ra, rb)
	check()
	f.exec(`DELETE FROM mature_providers WHERE id=$1`, f.pid)
	check()
}
