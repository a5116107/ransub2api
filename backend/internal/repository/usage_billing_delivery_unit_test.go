//go:build unit

package repository

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestUsageBillingDeliveryCommitUnknownChecksReceiptBeforeReplay(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	cmd := service.UsageBillingCommand{RequestID: "unknown", APIKeyID: 2, UserID: 1, AccountID: 3, BalanceCost: 1}
	cmd.Normalize()
	e := service.UsageBillingEvent{Version: 1, Command: cmd, Usage: service.UsageLog{
		RequestID: "unknown", APIKeyID: 2, UserID: 1, AccountID: 3, ActualCost: 1, Model: "mock", CreatedAt: time.Now(),
	}}
	payload, err := json.Marshal(e)
	require.NoError(t, err)
	result := service.UsageBillingApplyResult{Applied: true}
	storedResult, err := json.Marshal(result)
	require.NoError(t, err)
	mock.ExpectQuery("SELECT COALESCE").WithArgs(cmd.RequestID, cmd.APIKeyID).
		WillReturnRows(sqlmock.NewRows([]string{"owner"}).AddRow("1"))
	mock.ExpectBegin()
	mock.ExpectQuery("SELECT schema_version,payload,state,result,request_fingerprint").WillReturnRows(
		sqlmock.NewRows([]string{"schema_version", "payload", "state", "result", "request_fingerprint"}).AddRow(1, payload, "pending", nil, cmd.RequestFingerprint))
	mock.ExpectQuery("INSERT INTO usage_billing_dedup").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	mock.ExpectQuery("SELECT request_fingerprint.*FROM usage_billing_dedup_archive").WillReturnRows(sqlmock.NewRows([]string{"request_fingerprint"}))
	mock.ExpectQuery("SELECT EXISTS.*unnest.*api_keys").WillReturnRows(sqlmock.NewRows([]string{"conflict"}).AddRow(false))
	mock.ExpectQuery("SELECT EXISTS.*FROM usage_logs").WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
	mock.ExpectQuery(conditionalBalanceDeductSQL).WillReturnRows(sqlmock.NewRows([]string{"balance"}).AddRow(99))
	mock.ExpectQuery("SELECT balance::text,status FROM users").WithArgs(int64(1)).WillReturnRows(sqlmock.NewRows([]string{"balance", "status"}).AddRow("99.00000000", "active"))
	mock.ExpectQuery("UPDATE auto_credit_config SET debit_epoch").WillReturnRows(sqlmock.NewRows([]string{"debit_epoch"}))
	mock.ExpectExec("INSERT INTO usage_logs").WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectExec("UPDATE usage_billing_events SET state='applied'").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit().WillReturnError(errors.New("lost commit response"))
	mock.ExpectQuery("SELECT state,result FROM usage_billing_events").WillReturnRows(sqlmock.NewRows([]string{"state", "result"}).AddRow("applied", storedResult))
	recovered, err := (&usageBillingRepository{db: db}).ApplyStagedUsageBilling(context.Background(), service.UsageBillingEventKey{RequestID: "unknown", APIKeyID: 2})
	require.NoError(t, err)
	require.True(t, recovered.NeedsCache)
	require.True(t, recovered.Settled)
	require.NoError(t, mock.ExpectationsWereMet(), "only one money UPDATE is allowed")
}

func TestUsageBillingStageCommitUnknownChecksStoredCommand(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	cmd := service.UsageBillingCommand{RequestID: "stage-unknown", APIKeyID: 2, UserID: 1, AccountID: 3}
	usage := service.UsageLog{RequestID: cmd.RequestID, APIKeyID: 2, UserID: 1, AccountID: 3, CreatedAt: time.Now()}
	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO usage_billing_events").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`SELECT schema_version IN \(1,\$5\) AND request_fingerprint`).WillReturnRows(sqlmock.NewRows([]string{"same"}).AddRow(true))
	mock.ExpectCommit().WillReturnError(errors.New("stage commit response lost"))
	mock.ExpectQuery(`SELECT schema_version IN \(1,\$5\) AND request_fingerprint`).WillReturnRows(sqlmock.NewRows([]string{"same"}).AddRow(true))
	created, err := (&usageBillingRepository{db: db}).StageUsageBillingForReceipt(context.Background(), &cmd, &usage)
	require.NoError(t, err)
	require.False(t, created, "an ambiguous Stage commit cannot prove fresh ownership")
	require.NoError(t, mock.ExpectationsWereMet(), "stage must not execute money effects")
}

func TestUsageFundingRejectsMalformedSnapshot(t *testing.T) {
	group := int64(11)
	terms := service.AgentBillingSnapshot{AgentUserID: 2, GroupID: group, PurchaseMultiplier: .625, SellMultiplier: 1, BaseCost: 1, CustomerCost: 1, PurchaseAmount: .625, CommissionAmount: .375, CustomerRateMultiplier: 1}
	cmd := service.UsageBillingCommand{UserID: 1, APIKeyID: 7, AccountID: 4, RequestID: "test", BalanceCost: 1, AgentPricing: &terms}
	cmd.Normalize()
	usage := service.UsageLog{UserID: 1, APIKeyID: 7, AccountID: 4, RequestID: "test", ActualCost: 1, AgentPricing: &terms, GroupID: &group, CreatedAt: time.Now()}
	key := service.UsageBillingEventKey{RequestID: cmd.RequestID, APIKeyID: cmd.APIKeyID}
	e := service.UsageBillingEvent{Version: 2, Command: cmd, Usage: usage}
	require.NoError(t, validateUsageBillingEvent(&e, key, cmd.RequestFingerprint))
	for name, change := range map[string]func(*service.UsageBillingEvent){
		"subscription":    func(e *service.UsageBillingEvent) { e.Command.SubscriptionCost = 1 },
		"missing group":   func(e *service.UsageBillingEvent) { e.Usage.GroupID = nil },
		"missing pricing": func(e *service.UsageBillingEvent) { e.Usage.AgentPricing = nil },
		"only usage":      func(e *service.UsageBillingEvent) { e.Command.AgentPricing = nil; e.Version = 1 },
		"wrong amount":    func(e *service.UsageBillingEvent) { e.Usage.ActualCost = 2 },
		"forged split": func(e *service.UsageBillingEvent) {
			e.Command.AgentPricing.PurchaseAmount = .5
			e.Command.AgentPricing.CommissionAmount = .5
		},
		"wrong customer": func(e *service.UsageBillingEvent) { e.Command.AgentPricing.CustomerCost = .9 },
		"non finite":     func(e *service.UsageBillingEvent) { e.Command.AgentPricing.PurchaseAmount = math.NaN() },
		"blank lease":    func(e *service.UsageBillingEvent) { e.Command.FundingLeaseID = " " },
		"team amount differs from usage": func(e *service.UsageBillingEvent) {
			e.Command.TeamID, e.Command.AgentPricing, e.Usage.AgentPricing = &group, nil, nil
			e.Usage.ActualCost = 2
		},
		"team usage has subscription": func(e *service.UsageBillingEvent) {
			e.Command.TeamID, e.Command.AgentPricing, e.Usage.AgentPricing = &group, nil, nil
			e.Usage.SubscriptionID = &group
		},
		"agent usage has subscription type": func(e *service.UsageBillingEvent) { e.Usage.BillingType = service.BillingTypeSubscription },
		"team quota":                        func(e *service.UsageBillingEvent) { e.Command.TeamID = &group; e.Command.PlatformQuotaCost = 1 },
		"unknown version":                   func(e *service.UsageBillingEvent) { e.Version = 3 },
		"version 2 stripped":                func(e *service.UsageBillingEvent) { e.Command.AgentPricing = nil; e.Usage.AgentPricing = nil },
	} {
		t.Run(name, func(t *testing.T) {
			input, snapshot := e, terms
			input.Command.AgentPricing, input.Usage.AgentPricing = &snapshot, &snapshot
			change(&input)
			require.Error(t, validateUsageBillingEvent(&input, key, cmd.RequestFingerprint))
		})
	}
}

func TestUsageBillingCacheCommitReceipt(t *testing.T) {
	for _, tc := range []string{"rollback", "lost-confirmed", "lost-different", "duplicate"} {
		t.Run(tc, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer func() { _ = db.Close() }()
			cmd := service.UsageBillingCommand{RequestID: "gcache:create:local", APIKeyID: 2, UserID: 1, AccountID: 3}
			usage := service.UsageLog{RequestID: cmd.RequestID, APIKeyID: 2, UserID: 1, AccountID: 3}
			record := &service.GeminiCachedContent{PublicID: "local", UserID: 1, APIKeyID: 2, AccountID: 3}
			before := *record
			now := time.Now().UTC()
			mock.ExpectBegin()
			if tc == "duplicate" {
				mock.ExpectExec("INSERT INTO usage_billing_events").WillReturnResult(sqlmock.NewResult(0, 0))
				mock.ExpectRollback()
			} else {
				mock.ExpectExec("INSERT INTO usage_billing_events").WillReturnResult(sqlmock.NewResult(0, 1))
				mock.ExpectQuery("INSERT INTO gemini_cached_contents").WillReturnRows(sqlmock.NewRows([]string{"id", "created_at", "updated_at"}).AddRow(41, now, now))
				mock.ExpectQuery("SELECT schema_version").WillReturnRows(sqlmock.NewRows([]string{"same"}).AddRow(tc != "rollback"))
				if tc == "rollback" {
					mock.ExpectRollback()
				} else {
					mock.ExpectCommit().WillReturnError(errors.New("lost commit response"))
					mock.ExpectQuery(`SELECT schema_version .*cache_write_receipt`).WillReturnRows(sqlmock.NewRows([]string{"same"}).AddRow(tc == "lost-confirmed"))
				}
			}
			err = (&usageBillingRepository{db: db}).StageGeminiCacheUsage(t.Context(), &cmd, &usage, &service.GeminiCacheWrite{Record: record})
			if tc == "lost-confirmed" {
				require.NoError(t, err)
				require.EqualValues(t, 41, record.ID)
				require.Equal(t, now, record.CreatedAt)
			} else {
				if tc == "lost-different" {
					require.ErrorIs(t, err, service.ErrUsageBillingOutcomeUnknown)
				} else {
					require.ErrorIs(t, err, service.ErrUsageBillingRequestConflict)
				}
				require.Equal(t, before, *record)
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}
