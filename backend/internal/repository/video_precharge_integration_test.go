//go:build integration

package repository

import (
	"context"
	"database/sql"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func videoPrechargeFixture(t *testing.T) (context.Context, *usageBillingRepository, *service.VideoPrecharge, *service.User) {
	t.Helper()
	ctx := context.Background()
	db, client := newBillingAuditDatabase(t)
	user := mustCreateUser(t, client, &service.User{Email: uuid.NewString() + "@example.com", PasswordHash: "hash", Balance: 10})
	key := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, Key: "sk-video-" + uuid.NewString(), Name: "video", Quota: 100})
	account := mustCreateAccount(t, client, &service.Account{Name: "video-" + uuid.NewString(), Type: service.AccountTypeAPIKey})
	taskID := "video_proxy_" + uuid.NewString()
	taskUUID := uuid.NewString()
	price := 2.0
	created := time.Now().UTC()
	seconds := 8
	resolution := "720p"
	mode := string(service.BillingModeVideo)
	requestID := service.StableGrokVideoBillingRequestID(taskID)
	cmd := service.UsageBillingCommand{RequestID: requestID, UserID: user.ID, APIKeyID: key.ID, AccountID: account.ID, Model: "fixture-video", BalanceCost: price, APIKeyQuotaCost: price, QuotedActualCost: &price, RequestPayloadHash: service.HashUsageRequestPayload([]byte("request"))}
	cmd.Normalize()
	usage := service.UsageLog{RequestID: requestID, UserID: user.ID, APIKeyID: key.ID, AccountID: account.ID, Model: "fixture-video", RequestedModel: "fixture-video", ActualCost: price, TotalCost: price, BillingMode: &mode, VideoCount: 1, VideoDurationSeconds: &seconds, VideoResolution: &resolution, CreatedAt: created}
	v := &service.VideoPrecharge{RouteFingerprint: service.AccountRouteFingerprint(account), Task: service.VideoTask{ID: taskUUID, TaskID: taskID, UserID: user.ID, APIKeyID: key.ID, AccountID: account.ID, Model: "fixture-video", Platform: service.PlatformOpenAI, Protocol: string(service.OpenAIVideoEndpointCreate), Endpoint: "/v1/videos", CreatedAt: created, RequestedDurationSeconds: &seconds, RequestedResolution: &resolution}, Event: service.UsageBillingEvent{Version: 1, Command: cmd, Usage: usage}, Amount: price, State: "reserved"}
	return ctx, &usageBillingRepository{db: db}, v, user
}

func requireVideoFinal(t *testing.T, ctx context.Context, repo service.VideoPrechargeRepository, id, want string) {
	t.Helper()
	state, err := repo.FinalizeVideo(ctx, id)
	require.NoError(t, err)
	require.Equal(t, want, state)
}

func TestVideoPrechargeCapturesOnceAndKeepsWalletConserved(t *testing.T) {
	ctx, repo, v, user := videoPrechargeFixture(t)
	money := &videoTaskRepository{db: repo.db}
	require.NoError(t, money.ReserveVideo(ctx, v, "client-request"))
	require.ErrorIs(t, money.ReserveVideo(ctx, v, "client-request"), service.ErrVideoDuplicate)
	other := nextVideoIntent(v)
	require.ErrorIs(t, money.ReserveVideo(ctx, &other, "client-request"), service.ErrVideoDuplicate)
	var tasks int
	require.NoError(t, repo.db.QueryRowContext(ctx, "SELECT count(*) FROM video_tasks WHERE user_id=$1", user.ID).Scan(&tasks))
	require.Equal(t, 1, tasks)
	var balance, frozen string
	require.NoError(t, repo.db.QueryRowContext(ctx, "SELECT balance::text,frozen_balance::text FROM users WHERE id=$1", user.ID).Scan(&balance, &frozen))
	require.Equal(t, "8.00000000", balance)
	require.Equal(t, "2.00000000", frozen)
	require.NoError(t, money.BeginVideoDispatch(ctx, v.Task.ID))
	require.NoError(t, money.AcceptVideo(ctx, v.Task.ID, "fixture-upstream"))
	require.NoError(t, money.ObserveVideo(ctx, v.Task.ID, "completed"))
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); _, err := money.FinalizeVideo(ctx, v.Task.ID); errs <- err }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	require.NoError(t, repo.db.QueryRowContext(ctx, "SELECT balance::text,frozen_balance::text FROM users WHERE id=$1", user.ID).Scan(&balance, &frozen))
	require.Equal(t, "8.00000000", balance)
	require.Equal(t, "0.00000000", frozen)
	require.NoError(t, money.ObserveVideo(ctx, v.Task.ID, "failed"))
	requireVideoFinal(t, ctx, money, v.Task.ID, "settled")
	require.NoError(t, money.AckVideoCache(ctx, v.Task.ID, "refunded"))
	got, err := money.FindVideo(ctx, user.ID, v.Task.APIKeyID, v.Task.TaskID)
	require.NoError(t, err)
	require.Equal(t, "settled", got.State)
	require.True(t, got.CacheDirty)
	require.NoError(t, money.AckVideoCache(ctx, v.Task.ID, got.State))
	got, err = money.FindVideo(ctx, user.ID, v.Task.APIKeyID, v.Task.TaskID)
	require.NoError(t, err)
	require.False(t, got.CacheDirty)
	var usage, debits int
	require.NoError(t, repo.db.QueryRowContext(ctx, "SELECT count(*) FROM usage_logs WHERE request_id=$1", v.Event.Command.RequestID).Scan(&usage))
	require.NoError(t, repo.db.QueryRowContext(ctx, "SELECT count(*) FROM usage_billing_quotes WHERE request_id=$1 AND debited_user_id=$2 AND wallet_debit=2", v.Event.Command.RequestID, user.ID).Scan(&debits))
	require.Equal(t, 1, usage)
	require.Equal(t, 1, debits)
	var keyCost float64
	require.NoError(t, repo.db.QueryRowContext(ctx, "SELECT quota_used FROM api_keys WHERE id=$1", v.Task.APIKeyID).Scan(&keyCost))
	require.Equal(t, v.Amount, keyCost)
}

func TestVideoPrechargeExplicitFailureRefundsOnceAndUnknownDoesNotRefund(t *testing.T) {
	for _, tc := range []struct{ name, outcome string }{{"explicit_failure", "failed"}, {"ambiguous", "unknown"}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, repo, v, user := videoPrechargeFixture(t)
			money := &videoTaskRepository{db: repo.db}
			require.NoError(t, money.ReserveVideo(ctx, v, "client-request"))
			require.NoError(t, money.BeginVideoDispatch(ctx, v.Task.ID))
			if tc.outcome == "failed" {
				require.NoError(t, money.AcceptVideo(ctx, v.Task.ID, "fixture-upstream"))
			}
			require.NoError(t, money.ObserveVideo(ctx, v.Task.ID, tc.outcome))
			if tc.outcome == "unknown" {
				got, err := money.FindVideo(ctx, user.ID, v.Task.APIKeyID, v.Task.TaskID)
				require.NoError(t, err)
				require.Equal(t, "review", got.State)
			} else {
				requireVideoFinal(t, ctx, money, v.Task.ID, "refunded")
				requireVideoFinal(t, ctx, money, v.Task.ID, "refunded")
				for _, status := range []string{"cancelled", "failed", "completed"} {
					require.NoError(t, money.SaveVideoReceipt(ctx, v.Task.ID, &service.VideoTaskReceipt{Status: status}))
				}
				var cancelled bool
				require.NoError(t, repo.db.QueryRowContext(ctx, `SELECT status='cancelled' AND completed_at IS NOT NULL AND outputs='[]'::jsonb FROM video_tasks WHERE id=$1`, v.Task.ID).Scan(&cancelled))
				require.True(t, cancelled)
			}
			var balance, frozen, state string
			require.NoError(t, repo.db.QueryRowContext(ctx, "SELECT u.balance::text,u.frozen_balance::text,p.state FROM users u JOIN video_precharges p ON p.user_id=u.id WHERE p.task_uuid=$1", v.Task.ID).Scan(&balance, &frozen, &state))
			if tc.outcome == "unknown" {
				require.Equal(t, "8.00000000", balance)
				require.Equal(t, "2.00000000", frozen)
				require.Equal(t, "review", state)
			} else {
				require.Equal(t, "10.00000000", balance)
				require.Equal(t, "0.00000000", frozen)
				require.Equal(t, "refunded", state)
			}
		})
	}
}

func TestVideoAbandonedReservationRefundsWithoutSending(t *testing.T) {
	ctx, repo, v, _ := videoPrechargeFixture(t)
	money := &videoTaskRepository{db: repo.db}
	require.NoError(t, money.ReserveVideo(ctx, v, "abandoned"))
	_, err := repo.db.ExecContext(ctx, "UPDATE video_precharges SET due_at=now() WHERE task_uuid=$1", v.Task.ID)
	require.NoError(t, err)
	due, err := money.ClaimDueVideo(ctx)
	require.NoError(t, err)
	require.NotNil(t, due)
	require.Equal(t, "refund", due.State)
	require.Error(t, money.BeginVideoDispatch(ctx, v.Task.ID))
	requireVideoFinal(t, ctx, money, v.Task.ID, "refunded")
	var keyCost float64
	require.NoError(t, repo.db.QueryRowContext(ctx, "SELECT quota_used FROM api_keys WHERE id=$1", v.Task.APIKeyID).Scan(&keyCost))
	require.Zero(t, keyCost)
}

func TestVideoPlatformQuotaReservedWithWalletAndRefunded(t *testing.T) {
	ctx, repo, v, user := videoPrechargeFixture(t)
	money := &videoTaskRepository{db: repo.db}
	c := &v.Event.Command
	c.PlatformQuotaPlatform, c.PlatformQuotaCost, c.PlatformUsageAt = service.PlatformOpenAI, v.Amount, v.Task.CreatedAt
	c.RequestFingerprint = ""
	c.Normalize()
	_, err := repo.db.ExecContext(ctx, "INSERT INTO user_platform_quotas(user_id,platform,daily_limit_usd) VALUES($1,'openai',1)", user.ID)
	require.NoError(t, err)
	require.ErrorIs(t, money.ReserveVideo(ctx, v, "quota"), service.ErrUserPlatformDailyQuotaExhausted)
	var balance float64
	require.NoError(t, repo.db.QueryRowContext(ctx, "SELECT balance FROM users WHERE id=$1", user.ID).Scan(&balance))
	require.Equal(t, 10., balance)
	_, err = repo.db.ExecContext(ctx, "UPDATE user_platform_quotas SET daily_limit_usd=2 WHERE user_id=$1 AND platform='openai'", user.ID)
	require.NoError(t, err)
	require.NoError(t, money.ReserveVideo(ctx, v, "quota"))
	var usage float64
	read := func() {
		require.NoError(t, repo.db.QueryRowContext(ctx, "SELECT daily_usage_usd FROM usage_platform_quota_effective WHERE user_id=$1 AND platform='openai'", user.ID).Scan(&usage))
	}
	read()
	require.Equal(t, 2., usage)
	require.NoError(t, money.ObserveVideo(ctx, v.Task.ID, "rejected"))
	requireVideoFinal(t, ctx, money, v.Task.ID, "refunded")
	read()
	require.Zero(t, usage)
}

func nextVideoIntent(base *service.VideoPrecharge) service.VideoPrecharge {
	v := *base
	v.Task.ID = uuid.NewString()
	v.Task.TaskID = "video_proxy_" + uuid.NewString()
	v.Event.Command.RequestID = service.StableGrokVideoBillingRequestID(v.Task.TaskID)
	v.Event.Command.RequestFingerprint = ""
	v.Event.Command.Normalize()
	v.Event.Usage.RequestID = v.Event.Command.RequestID
	return v
}

func TestVideoConcurrentCreatesCannotOverdrawWallet(t *testing.T) {
	ctx, repo, base, user := videoPrechargeFixture(t)
	money := &videoTaskRepository{db: repo.db}
	start := make(chan struct{})
	results := make(chan error, 8)
	for range 8 {
		v := nextVideoIntent(base)
		go func() { <-start; results <- money.ReserveVideo(ctx, &v, v.Task.ID) }()
	}
	close(start)
	accepted := 0
	for range 8 {
		err := <-results
		if err == nil {
			accepted++
		} else {
			require.ErrorIs(t, err, service.ErrInsufficientBalance)
		}
	}
	require.Equal(t, 5, accepted)
	var available, frozen float64
	require.NoError(t, repo.db.QueryRowContext(ctx, "SELECT balance,frozen_balance FROM users WHERE id=$1", user.ID).Scan(&available, &frozen))
	require.Zero(t, available)
	require.Equal(t, 10., frozen)
}

func TestVideoSendingTimeoutAcceptsOnlyLateOriginalAcknowledgement(t *testing.T) {
	ctx, repo, v, user := videoPrechargeFixture(t)
	r := &videoTaskRepository{db: repo.db}
	require.NoError(t, r.ReserveVideo(ctx, v, "timeout"))
	require.NoError(t, r.BeginVideoDispatch(ctx, v.Task.ID))
	_, err := repo.db.ExecContext(ctx, "UPDATE video_precharges SET due_at=now() WHERE task_uuid=$1", v.Task.ID)
	require.NoError(t, err)
	due, err := r.ClaimDueVideo(ctx)
	require.NoError(t, err)
	require.NotNil(t, due)
	require.Equal(t, "review", due.State)
	require.Equal(t, v.RouteFingerprint, due.RouteFingerprint)
	require.Error(t, r.BeginVideoDispatch(ctx, v.Task.ID))
	_, err = r.FinalizeVideo(ctx, v.Task.ID)
	require.Error(t, err)
	require.NoError(t, r.AcceptVideo(ctx, v.Task.ID, "late-id"))
	require.Error(t, r.AcceptVideo(ctx, v.Task.ID, "other-id"))
	require.NoError(t, r.ObserveVideo(ctx, v.Task.ID, "failed"))
	requireVideoFinal(t, ctx, r, v.Task.ID, "refunded")
	require.NoError(t, r.ObserveVideo(ctx, v.Task.ID, "completed"))
	requireVideoFinal(t, ctx, r, v.Task.ID, "refunded")
	got, err := r.FindVideo(ctx, user.ID, v.Task.APIKeyID, v.Task.TaskID)
	require.NoError(t, err)
	require.Equal(t, "refunded", got.State)
	var balance, frozen float64
	require.NoError(t, repo.db.QueryRowContext(ctx, "SELECT balance,frozen_balance FROM users WHERE id=$1", user.ID).Scan(&balance, &frozen))
	require.Equal(t, 10., balance)
	require.Zero(t, frozen)
}

func TestVideoKeyFreshLimitsAndRefundWindow(t *testing.T) {
	ctx, repo, v, user := videoPrechargeFixture(t)
	r := &videoTaskRepository{db: repo.db}
	v.Event.Command.APIKeyQuotaCost = 0
	_, err := repo.db.ExecContext(ctx, `UPDATE api_keys SET quota=2,rate_limit_5h=2 WHERE id=$1`, v.Task.APIKeyID)
	require.NoError(t, err)
	require.NoError(t, r.ReserveVideo(ctx, v, "fresh"))
	stored, err := r.FindVideo(ctx, user.ID, v.Task.APIKeyID, v.Task.TaskID)
	require.NoError(t, err)
	require.Equal(t, v.Amount, stored.Event.Command.APIKeyQuotaCost)
	require.Equal(t, v.Amount, stored.Event.Command.APIKeyRateLimitCost)
	var charged bool
	require.NoError(t, repo.db.QueryRowContext(ctx, `SELECT quota_used=2 AND status='quota_exhausted' AND usage_5h=2 AND usage_1d=2 AND usage_7d=2 FROM api_keys WHERE id=$1`, v.Task.APIKeyID).Scan(&charged))
	require.True(t, charged)
	_, err = repo.db.ExecContext(ctx, `UPDATE api_keys SET usage_5h=1,usage_1d=3,usage_7d=4,window_5h_start=window_5h_start+interval '5 hours',window_1d_start=window_1d_start+interval '1 day',window_7d_start=window_7d_start+interval '7 days' WHERE id=$1`, v.Task.APIKeyID)
	require.NoError(t, err)
	require.NoError(t, r.ObserveVideo(ctx, v.Task.ID, "rejected"))
	requireVideoFinal(t, ctx, r, v.Task.ID, "refunded")
	require.NoError(t, repo.db.QueryRowContext(ctx, `SELECT quota_used=0 AND status='active' AND usage_5h=1 AND usage_1d=3 AND usage_7d=4 FROM api_keys WHERE id=$1`, v.Task.APIKeyID).Scan(&charged))
	require.True(t, charged)
}

func TestVideoSubscriptionLimitAtomicityAndRefund(t *testing.T) {
	ctx, repo, v, user := videoPrechargeFixture(t)
	r := &videoTaskRepository{db: repo.db}
	var group, sub int64
	require.NoError(t, repo.db.QueryRowContext(ctx, `INSERT INTO groups(name,platform,subscription_type,daily_limit_usd) VALUES('video-sub','openai','subscription',2) RETURNING id`).Scan(&group))
	require.NoError(t, repo.db.QueryRowContext(ctx, `INSERT INTO user_subscriptions(user_id,group_id,starts_at,expires_at,daily_window_start) VALUES($1,$2,now(),now()+interval '2 days',now()) RETURNING id`, user.ID, group).Scan(&sub))
	_, err := repo.db.ExecContext(ctx, `UPDATE api_keys SET group_id=$1 WHERE id=$2`, group, v.Task.APIKeyID)
	require.NoError(t, err)
	c, u := &v.Event.Command, &v.Event.Usage
	v.Task.GroupID, u.GroupID = &group, &group
	c.SubscriptionID, u.SubscriptionID = &sub, &sub
	c.BillingType, u.BillingType = service.BillingTypeSubscription, service.BillingTypeSubscription
	c.BalanceCost, c.SubscriptionCost = 0, v.Amount
	c.RequestFingerprint = ""
	c.Normalize()
	require.NoError(t, r.ReserveVideo(ctx, v, "sub"))
	next := nextVideoIntent(v)
	require.ErrorIs(t, r.ReserveVideo(ctx, &next, "over"), service.ErrAPIKeyQuotaExhausted)
	var ok bool
	require.NoError(t, repo.db.QueryRowContext(ctx, `SELECT daily_usage_usd=2 AND weekly_usage_usd=2 AND monthly_usage_usd=2 AND (SELECT count(*) FROM video_tasks WHERE user_id=$2)=1 FROM user_subscriptions WHERE id=$1`, sub, user.ID).Scan(&ok))
	require.True(t, ok)
	_, err = repo.db.ExecContext(ctx, `UPDATE user_subscriptions SET daily_usage_usd=1,daily_window_start=daily_window_start+interval '1 day' WHERE id=$1`, sub)
	require.NoError(t, err)
	require.NoError(t, r.ObserveVideo(ctx, v.Task.ID, "rejected"))
	requireVideoFinal(t, ctx, r, v.Task.ID, "refunded")
	require.NoError(t, repo.db.QueryRowContext(ctx, `SELECT s.daily_usage_usd=1 AND s.weekly_usage_usd=0 AND s.monthly_usage_usd=0 AND u.balance=10 AND u.frozen_balance=0 AND k.quota_used=0 FROM user_subscriptions s JOIN users u ON u.id=s.user_id JOIN api_keys k ON k.user_id=u.id WHERE s.id=$1`, sub).Scan(&ok))
	require.True(t, ok)
}

func TestVideoRealQuoteAndReceipt(t *testing.T) {
	ctx, repo, base, user := videoPrechargeFixture(t)
	r := NewVideoPrechargeRepository(repo.db)
	cfg := &config.Config{RunMode: config.RunModeStandard}
	gateway := service.NewOpenAIGatewayService(nil, nil, nil, nil, nil, nil, nil, nil, cfg, nil, nil, service.NewBillingService(cfg, nil), nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	t.Cleanup(func() {
		gateway.StopAsyncVideoKeyReleaseRecovery()
		gateway.StopBPS403Recovery()
		gateway.StopBPSWarmPool()
		gateway.StopOpenAICodexTicketHarvester()
		gateway.CloseOpenAIWSPool()
		require.NoError(t, gateway.CloseExcelBPSImages())
	})
	var groupID int64
	require.NoError(t, repo.db.QueryRowContext(ctx, `INSERT INTO groups(name,platform) VALUES('video-quote','openai') RETURNING id`).Scan(&groupID))
	_, err := repo.db.ExecContext(ctx, `UPDATE api_keys SET group_id=$1 WHERE id=$2`, groupID, base.Task.APIKeyID)
	require.NoError(t, err)
	account := &service.Account{ID: base.Task.AccountID, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey}
	for _, tc := range []struct {
		name               string
		unit, rate, amount float64
		outcome, state     string
	}{
		{"paid", .25, 1, 2, "completed", "settled"},
		{"zero-price", 0, 1, 0, "completed", "settled"},
		{"zero-rate", .25, 0, 0, "failed", "refunded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := nextVideoIntent(base).Task
			task.GroupID = &groupID
			group := &service.Group{ID: groupID, Platform: service.PlatformOpenAI, RateMultiplier: 1, VideoRateIndependent: true, VideoRateMultiplier: tc.rate, VideoPrice720P: &tc.unit}
			key := &service.APIKey{ID: task.APIKeyID, UserID: user.ID, User: user, GroupID: task.GroupID, Group: group, Quota: 100}
			v, err := gateway.QuoteVideo(ctx, task, key, account, nil, task.Model, service.PlatformOpenAI, nil)
			require.NoError(t, err)
			require.Equal(t, tc.amount, v.Amount)
			require.NoError(t, r.ReserveVideo(ctx, v, tc.name))
			require.NoError(t, r.BeginVideoDispatch(ctx, task.ID))
			require.NoError(t, r.AcceptVideo(ctx, task.ID, "upstream-"+tc.name))
			stored, err := r.FindVideo(ctx, user.ID, key.ID, task.TaskID)
			require.NoError(t, err)
			require.True(t, stored.MatchesAccount(account))
			require.Equal(t, tc.amount, stored.Event.Command.APIKeyQuotaCost)
			require.NoError(t, r.SaveVideoReceipt(ctx, task.ID, &service.VideoTaskReceipt{Status: "failed"}))
			var status string
			require.NoError(t, repo.db.QueryRowContext(ctx, `SELECT status FROM video_tasks WHERE id=$1 AND completed_at IS NULL`, task.ID).Scan(&status))
			require.Equal(t, "submitted", status)
			require.NoError(t, r.ObserveVideo(ctx, task.ID, tc.outcome))
			requireVideoFinal(t, ctx, r, task.ID, tc.state)
			require.NoError(t, r.SaveVideoReceipt(ctx, task.ID, &service.VideoTaskReceipt{Status: "completed", Outputs: []service.VideoTaskOutput{{ID: "content", Availability: "unverified"}}}))
			require.NoError(t, r.SaveVideoReceipt(ctx, task.ID, &service.VideoTaskReceipt{Status: "in_progress"}))
			var outputs, usage int
			require.NoError(t, repo.db.QueryRowContext(ctx, `SELECT status,jsonb_array_length(outputs),(SELECT count(*) FROM usage_logs WHERE request_id=$2 AND actual_cost=$3) FROM video_tasks WHERE id=$1 AND completed_at IS NOT NULL`, task.ID, v.Event.Command.RequestID, v.Amount).Scan(&status, &outputs, &usage))
			require.Equal(t, tc.outcome, status)
			if tc.state == "settled" {
				require.Equal(t, 1, usage)
				require.Equal(t, 1, outputs)
			} else {
				require.Zero(t, usage)
				require.Zero(t, outputs)
			}
		})
	}
	var conserved bool
	require.NoError(t, repo.db.QueryRowContext(ctx, `SELECT balance=8 AND frozen_balance=0 AND quota_used=2 FROM users u JOIN api_keys k ON k.user_id=u.id WHERE k.id=$1`, base.Task.APIKeyID).Scan(&conserved))
	require.True(t, conserved)
}

func TestVideoReceiptOnlyEnrichesHistory(t *testing.T) {
	ctx, repo, v, user := videoPrechargeFixture(t)
	r := NewVideoPrechargeRepository(repo.db)
	id := v.Task.ID
	require.NoError(t, r.ReserveVideo(ctx, v, "history"))
	require.NoError(t, r.BeginVideoDispatch(ctx, id))
	require.NoError(t, r.AcceptVideo(ctx, id, "history-1"))
	save := func(fields string) *service.VideoTaskReceipt {
		t.Helper()
		raw := `{"id":"` + v.Task.TaskID + `",` + fields + `}`
		receipt, err := service.ParseVideoTaskReceipt(&v.Task, service.OpenAIVideoEndpointStatus, []byte(raw))
		require.NoError(t, err)
		require.NoError(t, r.SaveVideoReceipt(ctx, id, receipt))
		return receipt
	}
	t.Run("progress", func(t *testing.T) {
		save(`"status":"queued"`)
		save(`"status":"running"`)
		save(`"status":"queued"`)
		var status string
		require.NoError(t, repo.db.QueryRowContext(ctx, `SELECT status FROM video_tasks WHERE id=$1 AND completed_at IS NULL`, id).Scan(&status))
		require.Equal(t, "in_progress", status)
	})
	require.NoError(t, r.ObserveVideo(ctx, id, "completed"))
	requireVideoFinal(t, ctx, r, id, "settled")
	var completed time.Time
	require.NoError(t, repo.db.QueryRowContext(ctx, `SELECT completed_at FROM video_tasks WHERE id=$1`, id).Scan(&completed))
	save(`"status":"done","duration":7.5`)
	var placeholder bool
	require.NoError(t, repo.db.QueryRowContext(ctx, `SELECT output_count IS NULL AND outputs->0->>'id'='content' FROM video_tasks WHERE id=$1`, id).Scan(&placeholder))
	require.True(t, placeholder)
	first := save(`"status":"completed","outputs":[{"url":"https://video.example/a?sig=private"},{"url":"https://video.example/b"}]`)
	require.Len(t, first.Outputs, 2)
	save(`"status":"completed","size":"720p"`)
	save(`"status":"completed","outputs":[{"url":"https://video.example/c"}],"size":"4k","seconds":30`)
	save(`"status":"done"`)
	save(`"status":"failed"`)
	var preserved, chargedOnce bool
	require.NoError(t, repo.db.QueryRowContext(ctx, `SELECT status='completed' AND completed_at=$2
		AND output_count=2 AND jsonb_array_length(outputs)=2 AND outputs->0->>'id'=$3 AND outputs->1->>'id'=$4
		AND observed_resolution='720p' AND video_duration_seconds=7.5,
		(SELECT count(*)=1 FROM usage_logs WHERE request_id=$5) AND
		(SELECT balance=8 AND frozen_balance=0 FROM users WHERE id=$6)
		FROM video_tasks WHERE id=$1`, id, completed, first.Outputs[0].ID, first.Outputs[1].ID, v.Event.Command.RequestID, user.ID).Scan(&preserved, &chargedOnce))
	require.True(t, preserved, "late replies must preserve the first explicit metadata")
	require.True(t, chargedOnce)
}

func TestVideoRejectsInactiveKeyAndExceededWindow(t *testing.T) {
	ctx, repo, v, user := videoPrechargeFixture(t)
	r := NewVideoPrechargeRepository(repo.db)
	for _, tc := range []struct {
		status  string
		h, d, w int
		want    error
	}{
		{"disabled", 0, 0, 0, service.ErrAPIKeyNotFound},
		{"active", 1, 0, 0, service.ErrAPIKeyRateLimit5hExceeded},
		{"active", 0, 1, 0, service.ErrAPIKeyRateLimit1dExceeded},
		{"active", 0, 0, 1, service.ErrAPIKeyRateLimit7dExceeded},
	} {
		_, err := repo.db.ExecContext(ctx, `UPDATE api_keys SET status=$2,rate_limit_5h=$3,rate_limit_1d=$4,rate_limit_7d=$5 WHERE id=$1`, v.Task.APIKeyID, tc.status, tc.h, tc.d, tc.w)
		require.NoError(t, err)
		intent := nextVideoIntent(v)
		require.ErrorIs(t, r.ReserveVideo(ctx, &intent, intent.Task.ID), tc.want)
	}
	var unchanged bool
	require.NoError(t, repo.db.QueryRowContext(ctx, `SELECT balance=10 AND frozen_balance=0 AND NOT EXISTS(SELECT 1 FROM video_tasks WHERE user_id=$1) FROM users WHERE id=$1`, user.ID).Scan(&unchanged))
	require.True(t, unchanged)
}

// Use two independent PostgreSQL sessions. Move only this private fixture's
// deadline so the test does not depend on machine speed or a real worker tick.
func TestVideoLeaseTakeoverAcrossPools(t *testing.T) {
	ctx, fixture, v, user := videoPrechargeFixture(t)
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var dbName string
	require.NoError(t, fixture.db.QueryRowContext(ctx, "SELECT current_database()").Scan(&dbName))
	dsn, err := url.Parse(integrationPostgresDSN)
	require.NoError(t, err)
	dsn.Path = "/" + dbName
	peer, err := sql.Open("postgres", dsn.String())
	require.NoError(t, err)
	defer func() { require.NoError(t, peer.Close()) }()
	peer.SetMaxOpenConns(1)
	fixture.db.SetMaxOpenConns(1)
	var firstPID, secondPID int
	require.NoError(t, fixture.db.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&firstPID))
	require.NoError(t, peer.QueryRowContext(ctx, "SELECT pg_backend_pid() WHERE current_database()=$1", dbName).Scan(&secondPID))
	require.NotEqual(t, firstPID, secondPID)
	workers := []service.VideoPrechargeRepository{NewVideoPrechargeRepository(fixture.db), NewVideoPrechargeRepository(peer)}
	expire := func() {
		t.Helper()
		_, err := fixture.db.ExecContext(ctx, `UPDATE video_precharges SET due_at=now()-interval '1 second' WHERE task_uuid=$1`, v.Task.ID)
		require.NoError(t, err)
	}
	require.NoError(t, workers[0].ReserveVideo(ctx, v, "once"))
	require.NoError(t, workers[0].AckVideoCache(ctx, v.Task.ID, "reserved"))
	require.NoError(t, workers[0].BeginVideoDispatch(ctx, v.Task.ID))
	require.Error(t, workers[1].BeginVideoDispatch(ctx, v.Task.ID))
	require.NoError(t, workers[0].AcceptVideo(ctx, v.Task.ID, "provider-job"))
	expire()
	type attempt struct {
		index  int
		charge *service.VideoPrecharge
		err    error
	}
	results := make(chan attempt, 2)
	start := make(chan struct{})
	for i, worker := range workers {
		go func() {
			<-start
			charge, err := worker.ClaimDueVideo(ctx)
			results <- attempt{i, charge, err}
		}()
	}
	close(start)
	first, second := <-results, <-results
	require.NoError(t, first.err)
	require.NoError(t, second.err)
	if first.charge == nil {
		first, second = second, first
	}
	require.NotNil(t, first.charge)
	require.Equal(t, "submitted", first.charge.State)
	require.Nil(t, second.charge)
	// First reader disappears while polling. Its replacement must use the
	// same job. After the decision is saved another crash precedes capture.
	expire()
	replacement, err := workers[second.index].ClaimDueVideo(ctx)
	require.NoError(t, err)
	require.NotNil(t, replacement)
	require.Equal(t, first.charge.Task.ID, replacement.Task.ID)
	require.Equal(t, "provider-job", replacement.UpstreamID)
	require.Error(t, workers[second.index].BeginVideoDispatch(ctx, v.Task.ID))
	require.NoError(t, workers[second.index].ObserveVideo(ctx, v.Task.ID, "completed"))
	decision, err := workers[first.index].ClaimDueVideo(ctx)
	require.NoError(t, err)
	require.NotNil(t, decision)
	require.Equal(t, "capture", decision.State)
	require.NoError(t, workers[second.index].ObserveVideo(ctx, v.Task.ID, "failed"))
	requireVideoFinal(t, ctx, workers[first.index], v.Task.ID, "settled")
	requireVideoFinal(t, ctx, workers[second.index], v.Task.ID, "settled")
	// Both readers finish after settlement. Neither has a complete receipt.
	resolution, duration := "720p", 7.5
	parts := []*service.VideoTaskReceipt{{Status: "completed", Resolution: &resolution}, {Status: "completed", DurationSeconds: &duration}}
	writes := make(chan error, len(workers))
	ready := make(chan struct{})
	for i, worker := range workers {
		go func() {
			<-ready
			writes <- worker.SaveVideoReceipt(ctx, v.Task.ID, parts[i])
		}()
	}
	close(ready)
	for range workers {
		require.NoError(t, <-writes)
	}
	var enriched bool
	require.NoError(t, fixture.db.QueryRowContext(ctx, `SELECT observed_resolution=$2 AND video_duration_seconds=$3 AND outputs='[]'::jsonb
		FROM video_tasks WHERE id=$1`, v.Task.ID, resolution, duration).Scan(&enriched))
	require.True(t, enriched)
	require.NoError(t, workers[first.index].AckVideoCache(ctx, v.Task.ID, decision.State))
	dirty, err := workers[second.index].ClaimDueVideo(ctx)
	require.NoError(t, err)
	require.NotNil(t, dirty)
	require.True(t, dirty.CacheDirty)
	require.Equal(t, "settled", dirty.State)
	require.NoError(t, workers[second.index].AckVideoCache(ctx, v.Task.ID, dirty.State))
	expire()
	none, err := workers[first.index].ClaimDueVideo(ctx)
	require.NoError(t, err)
	require.Nil(t, none)
	var conserved bool
	require.NoError(t, fixture.db.QueryRowContext(ctx, `SELECT balance=8 AND frozen_balance=0
        AND (SELECT quota_used=2 FROM api_keys WHERE id=$2)
        AND (SELECT count(*)=1 FROM usage_logs WHERE request_id=$3)
        AND (SELECT count(*)=1 FROM usage_billing_quotes WHERE request_id=$3 AND wallet_debit=2)
        FROM users WHERE id=$1`, user.ID, v.Task.APIKeyID, v.Event.Command.RequestID).Scan(&conserved))
	require.True(t, conserved)
}
