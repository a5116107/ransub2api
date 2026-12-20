//go:build integration

package repository

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// Exercise the money consumers independently of the producer switch. A restart
// with enqueue disabled still has to respect durable, even deferred, charges.
func pendingWalletFixture(t *testing.T, pending float64) (*usageBillingRepository, service.UsageBillingCommand, *userRepository) {
	t.Helper()
	repo, cmd, _, client := durableBillingFixture(t)
	_, err := repo.db.ExecContext(context.Background(), `WITH event AS (
		INSERT INTO billing_balance_settlements(request_id,api_key_id,request_fingerprint,user_id,amount_usd,attempts,available_at)
		VALUES($1,$2,'pending-wallet',$3,$4,2,now()+interval '1 hour') RETURNING id,user_id,amount_usd
	) INSERT INTO billing_balance_pending(user_id,stripe,amount_usd,event_count)
		SELECT user_id,id%128,amount_usd,1 FROM event`, cmd.RequestID, cmd.APIKeyID, cmd.UserID, pending)
	require.NoError(t, err)
	return repo, cmd, newUserRepositoryWithSQL(client, repo.db)
}

func TestPendingWalletGuardsExistingMoneyPaths(t *testing.T) {
	ctx := context.Background()
	t.Run("refund respects deferred charges", func(t *testing.T) {
		_, cmd, users := pendingWalletFixture(t, 90)
		deducted, err := users.DeductAvailableBalance(ctx, cmd.UserID, 100)
		require.NoError(t, err)
		require.Equal(t, 10.0, deducted)
		user, err := users.GetByID(ctx, cmd.UserID)
		require.NoError(t, err)
		require.Equal(t, 90.0, user.Balance)
	})
	t.Run("freeze cannot spend pending charges", func(t *testing.T) {
		repo, cmd, _ := pendingWalletFixture(t, 90)
		hold := &service.BatchImageBalanceHoldCommand{UserID: cmd.UserID, APIKeyID: cmd.APIKeyID,
			BatchID: "pending-freeze", RequestID: service.BatchImageHoldRequestID("pending-freeze"), MonetaryVersion: 2, HoldAmount: 11}
		_, err := repo.ReserveBatchImageBalance(ctx, hold)
		require.ErrorIs(t, err, service.ErrBatchImageInsufficientBalance)
	})
	t.Run("freeze respects staged charges and rolls back rejected holds", func(t *testing.T) {
		repo, cmd, users := pendingWalletFixture(t, 90)
		cmd.RequestID = "staged-before-hold"
		usage := service.UsageLog{UserID: cmd.UserID, APIKeyID: cmd.APIKeyID, AccountID: cmd.AccountID, RequestID: cmd.RequestID}
		require.NoError(t, repo.StageUsageBilling(ctx, &cmd, &usage))
		available, err := users.RefundableBalance(ctx, cmd.UserID)
		require.NoError(t, err)
		require.Equal(t, 9.0, available)
		hold := &service.BatchImageBalanceHoldCommand{UserID: cmd.UserID, APIKeyID: cmd.APIKeyID,
			BatchID: "staged-freeze", RequestID: service.BatchImageHoldRequestID("staged-freeze"), MonetaryVersion: 2, HoldAmount: 9.00000001}
		_, err = repo.ReserveBatchImageBalance(ctx, hold)
		require.ErrorIs(t, err, service.ErrBatchImageInsufficientBalance)
		_, err = repo.db.ExecContext(ctx, `INSERT INTO personal_transfer_leases(id,user_id) VALUES('hold-test',$1)`, cmd.UserID)
		require.NoError(t, err)
		available, err = users.RefundableBalance(ctx, cmd.UserID)
		require.NoError(t, err)
		require.Zero(t, available)
		hold.HoldAmount = 9
		hold.RequestFingerprint = ""
		_, err = repo.ReserveBatchImageBalance(ctx, hold)
		require.ErrorIs(t, err, service.ErrBatchImageInsufficientBalance)
		_, err = repo.db.ExecContext(ctx, `DELETE FROM personal_transfer_leases WHERE id='hold-test'`)
		require.NoError(t, err)
		result, err := repo.ReserveBatchImageBalance(ctx, hold)
		require.NoError(t, err)
		require.True(t, result.Applied)
		require.Equal(t, 91.0, *result.NewBalance)
		require.Equal(t, 9.0, *result.FrozenBalance)
	})
	t.Run("deletion waits for settlement", func(t *testing.T) {
		repo, cmd, users := pendingWalletFixture(t, 90)
		require.Equal(t, "USER_PENDING_BILLING", infraerrors.Reason(users.Delete(ctx, cmd.UserID)))
		_, err := users.GetByID(ctx, cmd.UserID)
		require.NoError(t, err)
		_, err = repo.db.ExecContext(ctx, "DELETE FROM billing_balance_pending WHERE user_id=$1", cmd.UserID)
		require.NoError(t, err)
		_, err = repo.db.ExecContext(ctx, "DELETE FROM billing_balance_settlements WHERE user_id=$1", cmd.UserID)
		require.NoError(t, err)
		require.NoError(t, users.Delete(ctx, cmd.UserID))
	})
	t.Run("balance group recovery uses effective funds", func(t *testing.T) {
		repo, cmd, _ := pendingWalletFixture(t, 101)
		credit := &autoCreditRepository{db: repo.db}
		allowed, err := credit.CanRecover(ctx, cmd.UserID, "0.000001")
		require.NoError(t, err)
		require.False(t, allowed)
	})
}

func TestPendingWalletStagedRefundAndDeletion(t *testing.T) {
	ctx := t.Context()
	repo, cmd, usage, client := durableBillingFixture(t)
	users := newUserRepositoryWithSQL(client, repo.db)
	require.NoError(t, repo.StageUsageBilling(ctx, &cmd, &usage))
	debit, err := users.DeductRefundBalance(ctx, cmd.UserID, 99.00000001, false)
	require.NoError(t, err)
	require.Zero(t, debit)
	debit, err = users.DeductAvailableBalance(ctx, cmd.UserID, 100)
	require.NoError(t, err)
	require.Equal(t, 99.0, debit)
	require.Equal(t, "USER_PENDING_BILLING", infraerrors.Reason(users.Delete(ctx, cmd.UserID)))
	key := service.UsageBillingEventKey{RequestID: cmd.RequestID, APIKeyID: cmd.APIKeyID}
	_, err = repo.ApplyStagedUsageBilling(ctx, key)
	require.NoError(t, err)
	user, err := users.GetByID(ctx, cmd.UserID)
	require.NoError(t, err)
	require.Zero(t, user.Balance)
	require.NoError(t, users.Delete(ctx, cmd.UserID))
	created, err := repo.StageUsageBillingForReceipt(ctx, &cmd, &usage)
	require.NoError(t, err)
	require.False(t, created)
}

func TestPendingWalletRecoveryDoesNotIssueAgainstUnsettledBills(t *testing.T) {
	ctx := t.Context()
	repo, cmd, usage, client := durableBillingFixture(t)
	credit := &autoCreditRepository{db: repo.db}
	users := newUserRepositoryWithSQL(client, repo.db)
	check := func(minimum string, want bool) {
		t.Helper()
		allowed, err := credit.CanRecover(ctx, cmd.UserID, minimum)
		require.NoError(t, err)
		require.Equal(t, want, allowed)
	}
	_, err := repo.db.ExecContext(ctx, `INSERT INTO auto_credit_config(user_id,enabled,threshold,amount,cap) VALUES($1,true,100,5,20)`, cmd.UserID)
	require.NoError(t, err)
	require.NoError(t, repo.StageUsageBilling(ctx, &cmd, &usage))
	check("99", true)
	check("99.00000001", false) // The staged dollar cannot cross the issuance threshold.
	_, err = repo.db.ExecContext(ctx, `UPDATE auto_credit_config SET threshold=101 WHERE user_id=$1`, cmd.UserID)
	require.NoError(t, err)
	check("104", true)
	_, err = repo.db.ExecContext(ctx, `INSERT INTO auto_credit_ledger(user_id,epoch,trigger_identity,amount,balance_before,balance_after)
 VALUES ($1,0,'initial-admission',5,95,100)`, cmd.UserID)
	require.NoError(t, err)
	check("104", false) // Remaining cap does not entitle the same epoch to a second advance.
	_, err = repo.db.ExecContext(ctx, `UPDATE usage_billing_events SET state='blocked' WHERE request_id=$1 AND api_key_id=$2`, cmd.RequestID, cmd.APIKeyID)
	require.NoError(t, err)
	check("0", false)
	available, err := users.RefundableBalance(ctx, cmd.UserID)
	require.NoError(t, err)
	require.Zero(t, available)
	debit, err := users.DeductAvailableBalance(ctx, cmd.UserID, 10)
	require.NoError(t, err)
	require.Zero(t, debit)
	require.Equal(t, "USER_PENDING_BILLING", infraerrors.Reason(users.Delete(ctx, cmd.UserID)))
}

func TestPendingWalletRefundParticipatesInCallerTransaction(t *testing.T) {
	ctx := context.Background()
	_, cmd, users := pendingWalletFixture(t, 90)
	tx, err := users.client.Tx(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	txCtx := dbent.NewTxContext(ctx, tx)
	n, err := users.DeductRefundBalance(txCtx, cmd.UserID, 10, false)
	require.NoError(t, err)
	require.Equal(t, 10.0, n)
	available, err := users.RefundableBalance(txCtx, cmd.UserID)
	require.NoError(t, err)
	require.Zero(t, available)
	require.NoError(t, tx.Rollback())
	available, err = users.RefundableBalance(ctx, cmd.UserID)
	require.NoError(t, err)
	require.Equal(t, 10.0, available)
}

func TestPendingWalletRefundRequiresFullFunds(t *testing.T) {
	ctx := context.Background()
	repo, cmd, users := pendingWalletFixture(t, 90)
	available, err := users.RefundableBalance(ctx, cmd.UserID)
	require.NoError(t, err)
	require.Equal(t, 10.0, available)
	deducted, err := users.DeductRefundBalance(ctx, cmd.UserID, 11, false)
	require.NoError(t, err)
	require.Zero(t, deducted)
	var balance float64
	require.NoError(t, repo.db.QueryRowContext(ctx, "SELECT balance FROM users WHERE id=$1", cmd.UserID).Scan(&balance))
	require.Equal(t, 100.0, balance)
	deducted, err = users.DeductRefundBalance(ctx, cmd.UserID, 11, true)
	require.NoError(t, err)
	require.Equal(t, 10.0, deducted)
	_, err = users.DeductRefundBalance(ctx, cmd.UserID, -1, true)
	require.Error(t, err)
	_, err = users.DeductRefundBalance(ctx, -1, 1, true)
	require.ErrorIs(t, err, service.ErrUserNotFound)
}

func TestPendingWalletConcurrentRefundAndFreeze(t *testing.T) {
	ctx := context.Background()
	repo, cmd, users := pendingWalletFixture(t, 90)
	hold := &service.BatchImageBalanceHoldCommand{UserID: cmd.UserID, APIKeyID: cmd.APIKeyID,
		BatchID: "pending-freeze", RequestID: service.BatchImageHoldRequestID("pending-freeze"), MonetaryVersion: 2, HoldAmount: 4}
	var wg sync.WaitGroup
	var refundErr, freezeErr error
	var deducted float64
	wg.Add(2)
	go func() { defer wg.Done(); deducted, refundErr = users.DeductRefundBalance(ctx, cmd.UserID, 6, false) }()
	go func() { defer wg.Done(); _, freezeErr = repo.ReserveBatchImageBalance(ctx, hold) }()
	wg.Wait()
	require.NoError(t, refundErr)
	require.NoError(t, freezeErr)
	require.Equal(t, 6.0, deducted)
	var balance, frozen float64
	require.NoError(t, repo.db.QueryRowContext(ctx, "SELECT balance,frozen_balance FROM users WHERE id=$1", cmd.UserID).Scan(&balance, &frozen))
	require.Equal(t, 90.0, balance)
	require.Equal(t, 4.0, frozen)
	available, err := users.RefundableBalance(ctx, cmd.UserID)
	require.NoError(t, err)
	require.Zero(t, available)
}

func TestPendingWalletRefundReadsAfterWaitingForSettlement(t *testing.T) {
	ctx := context.Background()
	repo, cmd, users := pendingWalletFixture(t, 90)
	tx, err := repo.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	_, err = tx.ExecContext(ctx, "UPDATE users SET balance=10 WHERE id=$1", cmd.UserID)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, "DELETE FROM billing_balance_settlements WHERE user_id=$1", cmd.UserID)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, "DELETE FROM billing_balance_pending WHERE user_id=$1", cmd.UserID)
	require.NoError(t, err)
	result := make(chan error, 1)
	go func() {
		waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		n, e := users.DeductRefundBalance(waitCtx, cmd.UserID, 10, false)
		if e == nil && n != 10 {
			e = service.ErrInsufficientBalance
		}
		result <- e
	}()
	require.Eventually(t, func() bool {
		var waiting bool
		e := repo.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity
			WHERE datname=current_database() AND pid<>pg_backend_pid() AND wait_event_type='Lock')`).Scan(&waiting)
		return e == nil && waiting
	}, 3*time.Second, 10*time.Millisecond)
	require.NoError(t, tx.Commit())
	require.NoError(t, <-result)
	available, err := users.RefundableBalance(ctx, cmd.UserID)
	require.NoError(t, err)
	require.Zero(t, available)
}

func TestPendingWalletSpendingAndDeletion(t *testing.T) {
	ctx := context.Background()
	repo, cmd, usage, client := durableBillingFixture(t)
	users := newUserRepositoryWithSQL(client, repo.db)
	repo.EnableBalanceMerge(service.BalanceMergeScope{Users: map[int64]bool{cmd.UserID: true}})
	cmd.BalanceCost, cmd.APIKeyQuotaCost, usage.ActualCost = 90, 0, 90
	cmd.QuotedActualCost = &cmd.BalanceCost
	got, err := repo.ApplyUsage(ctx, &cmd, &usage)
	require.NoError(t, err)
	require.True(t, got.Result.BalanceQueued)
	_, err = repo.db.ExecContext(ctx, "UPDATE billing_balance_settlements SET attempts=2, available_at=now()+interval '1 hour'")
	require.NoError(t, err)
	available, err := users.RefundableBalance(ctx, cmd.UserID)
	require.NoError(t, err)
	require.Equal(t, 10.0, available)
	deducted, err := users.DeductRefundBalance(ctx, cmd.UserID, 100, false)
	require.NoError(t, err)
	require.Zero(t, deducted)
	require.Error(t, users.Delete(ctx, cmd.UserID))
	hold := &service.BatchImageBalanceHoldCommand{UserID: cmd.UserID, APIKeyID: cmd.APIKeyID, BatchID: "hold", RequestID: service.BatchImageHoldRequestID("hold"), MonetaryVersion: 2, HoldAmount: 11}
	_, err = repo.ReserveBatchImageBalance(ctx, hold)
	require.ErrorIs(t, err, service.ErrBatchImageInsufficientBalance)
	_, err = repo.db.ExecContext(ctx, "UPDATE billing_balance_settlements SET available_at=now()")
	require.NoError(t, err)
	hold.HoldAmount, hold.RequestFingerprint = 4, ""
	var wg sync.WaitGroup
	var flush, refund, freeze error
	var batch service.BalanceSettlementBatch
	wg.Add(3)
	go func() { defer wg.Done(); batch, flush = repo.FlushBalanceSettlements(ctx) }()
	go func() { defer wg.Done(); deducted, refund = users.DeductRefundBalance(ctx, cmd.UserID, 6, false) }()
	go func() { defer wg.Done(); _, freeze = repo.ReserveBatchImageBalance(ctx, hold) }()
	wg.Wait()
	require.NoError(t, flush)
	require.NoError(t, refund)
	require.NoError(t, freeze)
	require.Equal(t, 6.0, deducted)
	if batch.Deferred > 0 {
		_, err = repo.db.ExecContext(ctx, "UPDATE billing_balance_settlements SET available_at=now()")
		require.NoError(t, err)
		batch, err = repo.FlushBalanceSettlements(ctx)
		require.NoError(t, err)
	}
	require.Zero(t, batch.Deferred)
	var balance, frozen float64
	require.NoError(t, repo.db.QueryRowContext(ctx, "SELECT balance,frozen_balance FROM users WHERE id=$1", cmd.UserID).Scan(&balance, &frozen))
	require.Zero(t, balance)
	require.Equal(t, 4.0, frozen)
}

type scanTimeoutWallet struct {
	*usageBillingRepository
	scans atomic.Int32
}

func (w *scanTimeoutWallet) PendingBalanceUsers(ctx context.Context) ([]int64, error) {
	if w.scans.Add(1) == 1 {
		return nil, context.DeadlineExceeded
	}
	return w.usageBillingRepository.PendingBalanceUsers(ctx)
}

func TestPendingWalletEmptyListScanRecovers(t *testing.T) {
	ctx := context.Background()
	repo, cmd, usage, _ := durableBillingFixture(t)
	cmd.QuotedActualCost = &cmd.BalanceCost
	repo.EnableBalanceMerge(service.BalanceMergeScope{Users: map[int64]bool{cmd.UserID: true}})
	_, err := repo.ApplyUsage(ctx, &cmd, &usage)
	require.NoError(t, err)
	fresh := &scanTimeoutWallet{usageBillingRepository: &usageBillingRepository{db: repo.db}}
	cache := &service.BillingCacheService{}
	worker := service.ProvideUsageRecordWorkerPool(&config.Config{}, fresh, cache, nil, nil)
	defer worker.Stop()
	available, err := cache.GetUserBalance(ctx, cmd.UserID)
	require.NoError(t, err)
	require.Equal(t, 99.0, available)
	require.Eventually(t, func() bool {
		var done bool
		err := repo.db.QueryRowContext(ctx, `SELECT balance=99 AND NOT EXISTS(SELECT 1 FROM billing_balance_settlements)
            FROM users WHERE id=$1`, cmd.UserID).Scan(&done)
		return err == nil && done && fresh.scans.Load() >= 2
	}, 6*time.Second, 50*time.Millisecond)
	require.False(t, fresh.balanceMergeEnabled(cmd.UserID))
}

func TestPendingWalletCreditCrossingsAndCap(t *testing.T) {
	ctx := context.Background()
	repo, cmd, usage, _ := durableBillingFixture(t)
	repo.EnableBalanceMerge(service.BalanceMergeScope{Users: map[int64]bool{cmd.UserID: true}})
	_, err := repo.db.ExecContext(ctx, "UPDATE users SET balance=2 WHERE id=$1", cmd.UserID)
	require.NoError(t, err)
	_, err = repo.db.ExecContext(ctx, "INSERT INTO auto_credit_config(user_id,enabled,threshold,amount,cap) VALUES($1,true,1,5,20)", cmd.UserID)
	require.NoError(t, err)
	cmd.BalanceCost, cmd.APIKeyQuotaCost, usage.ActualCost = 4, 0, 4
	cmd.QuotedActualCost = &cmd.BalanceCost
	for _, id := range []string{"one", "two"} {
		cmd.RequestID, usage.RequestID = id, id
		_, err = repo.ApplyUsage(ctx, &cmd, &usage)
		require.NoError(t, err)
	}
	for range 2 {
		batch, err := repo.FlushBalanceSettlements(ctx)
		require.NoError(t, err)
		require.Zero(t, batch.Deferred)
		var balance float64
		var epochs, triggers int
		require.NoError(t, repo.db.QueryRowContext(ctx, `SELECT balance,
            (SELECT count(DISTINCT epoch) FROM auto_credit_ledger),
            (SELECT count(DISTINCT trigger_identity) FROM auto_credit_ledger)
            FROM users WHERE id=$1`, cmd.UserID).Scan(&balance, &epochs, &triggers))
		require.Equal(t, 4.0, balance)
		require.Equal(t, 2, epochs)
		require.Equal(t, 2, triggers)
	}
	_, err = repo.db.ExecContext(ctx, "UPDATE auto_credit_config SET cap=15 WHERE user_id=$1", cmd.UserID)
	require.NoError(t, err)
	for _, id := range []string{"three", "four", "five"} {
		cmd.RequestID, usage.RequestID = id, id
		_, err = repo.ApplyUsage(ctx, &cmd, &usage)
		require.NoError(t, err)
	}
	batch, err := repo.FlushBalanceSettlements(ctx)
	require.NoError(t, err)
	require.Zero(t, batch.Deferred)
	var issued int
	require.NoError(t, repo.db.QueryRowContext(ctx, "SELECT count(*) FROM auto_credit_ledger").Scan(&issued))
	require.Equal(t, 3, issued)
}
