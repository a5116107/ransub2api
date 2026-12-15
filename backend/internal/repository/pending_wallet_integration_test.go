//go:build integration

package repository

import (
	"context"
	"sync"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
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
