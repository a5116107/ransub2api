//go:build integration

package repository_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/pkg/requesttiming"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestUpstreamOperationsHTTPReturnsOnlyReceiptVerifiedSupplierGroup(t *testing.T) {
	db, client := repository.UpstreamChannelsTestDatabase(t)
	baseURL := "https://source-http-" + uuid.NewString() + ".invalid"
	var providerID int64
	require.NoError(t, db.QueryRow(`INSERT INTO mature_providers(name,site_type,base_url) VALUES($1,'sub2api',$2) RETURNING id`, "source-http-"+uuid.NewString(), baseURL).Scan(&providerID))
	_, err := db.Exec(`UPDATE provider_profit_links SET cost_mode='wallet',revision=revision+1 WHERE provider_id=$1`, providerID)
	require.NoError(t, err)

	channelRepo := repository.NewChannelRepository(db)
	chargeRepo, ok := channelRepo.(service.ProviderProfitChargeRepository)
	require.True(t, ok)
	epoch, err := chargeRepo.ProviderProfitIdentityFrom(t.Context(), providerID)
	require.NoError(t, err)

	const providerKeyID int64 = 11
	var accountID, userID, apiKeyID, localSalesGroupID, usageID, pendingUsageID int64
	require.NoError(t, db.QueryRow(`INSERT INTO accounts(name,type,platform,extra,credentials)
		SELECT $2,'apikey','openai',jsonb_build_object('provider_binding',jsonb_build_object('provider_id',$1::bigint,'key_id',$3::text,'provider_revision',p.revision)),
		jsonb_build_object('base_url',rtrim(p.base_url,'/'),'api_key','fixture-only') FROM mature_providers p WHERE p.id=$1 RETURNING id`, providerID, "source-http-account-"+uuid.NewString(), fmt.Sprint(providerKeyID)).Scan(&accountID))
	require.NoError(t, db.QueryRow(`INSERT INTO users(email,password_hash,balance) VALUES($1,'fixture',10) RETURNING id`, "source-http-"+uuid.NewString()+"@test.invalid").Scan(&userID))
	require.NoError(t, db.QueryRow(`INSERT INTO api_keys(user_id,key,name) VALUES($1,$2,'source-http-fixture') RETURNING id`, userID, "source-http-"+uuid.NewString()).Scan(&apiKeyID))
	require.NoError(t, db.QueryRow(`INSERT INTO groups(name,platform) VALUES($1,'openai') RETURNING id`, "source-http-local-"+uuid.NewString()).Scan(&localSalesGroupID))
	_, err = db.Exec(`INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, accountID, localSalesGroupID)
	require.NoError(t, err)

	// The receipt must follow the supplier binding's database timestamp.
	var sent time.Time
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT clock_timestamp()`).Scan(&sent))
	at := sent.UTC().Add(time.Millisecond)
	const requestID = "source-http-request"
	require.NoError(t, db.QueryRow(`INSERT INTO usage_logs(user_id,api_key_id,account_id,request_id,upstream_request_id,model,requested_model,upstream_model,service_tier,input_tokens,output_tokens,actual_cost,total_cost,group_id,created_at)
		VALUES($1,$2,$3,'local-source-http-bill',$4,'public-model','public-model','wire-model','priority',7,3,1,2,$5,$6) RETURNING id`, userID, apiKeyID, accountID, requestID, localSalesGroupID, at).Scan(&usageID))
	require.NoError(t, db.QueryRow(`INSERT INTO usage_logs(user_id,api_key_id,account_id,request_id,upstream_request_id,model,requested_model,upstream_model,service_tier,input_tokens,output_tokens,actual_cost,total_cost,group_id,created_at)
		VALUES($1,$2,$3,'local-source-http-pending','source-http-pending','public-model','public-model','wire-model','priority',7,3,1,2,$4,$5) RETURNING id`, userID, apiKeyID, accountID, localSalesGroupID, at.Add(time.Second)).Scan(&pendingUsageID))

	keyFingerprint := config.UpstreamKeyFingerprint("fixture-only")
	modelDigest := sha256.Sum256([]byte("wire-model"))
	requestDigest := sha256.Sum256([]byte(requestID))
	var originHash string
	require.NoError(t, db.QueryRow(`SELECT provider_profit_origin($1)`, baseURL).Scan(&originHash))
	receipt := requesttiming.ProviderUsageReceipt{
		AccountID: accountID, SentAtUS: sent.UnixMicro(), OriginHash: originHash,
		RequestHash: hex.EncodeToString(requestDigest[:]), CredentialFingerprint: keyFingerprint, ModelHash: hex.EncodeToString(modelDigest[:]),
	}
	receiptJSON, err := json.Marshal(receipt)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO request_timing_details(usage_log_id,trace_id,detail,provider_usage_receipt) VALUES($1,$2,'{}',$3::jsonb)`, usageID, uuid.NewString(), string(receiptJSON))
	require.NoError(t, err)

	const supplierGroupID int64 = 9007199254740993
	window := service.ProviderProfitWindow{From: at.Add(-time.Minute), Until: at.Add(time.Minute)}
	synced, err := chargeRepo.ReconcileProviderProfitCharges(t.Context(), providerID, epoch, baseURL, window, []service.ProviderProfitRemoteCharge{{
		UsageID: 1, UserID: 4, KeyID: providerKeyID, RequestID: requestID, UniqueAtSite: true,
		CreatedAt: at, Amount: "0.01", ReportedGroupID: supplierGroupID, RequestedModel: "wire-model",
	}})
	require.NoError(t, err)
	require.Equal(t, service.ProviderProfitSyncResult{Matched: 1, Unmatched: 1}, synced)

	handler := admin.NewChannelHandler(service.NewChannelService(channelRepo, repository.NewGroupRepository(client, db), nil, nil, nil), nil, nil)
	router := gin.New()
	router.GET("/upstream-operations/snapshot", handler.UpstreamOperations)
	request := httptest.NewRequest("GET", fmt.Sprintf("/upstream-operations/snapshot?account_id=%d&dimension=account&from=%s&until=%s", accountID, window.From.Format(time.RFC3339), window.Until.Format(time.RFC3339)), nil)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	require.Equal(t, 200, response.Code, response.Body.String())
	require.NotContains(t, response.Body.String(), "fixture-only")
	require.NotContains(t, response.Body.String(), fmt.Sprintf(`"supplier_group_id":"%d"`, localSalesGroupID))

	var body struct {
		Data struct {
			SourceUsage struct {
				Status string `json:"status"`
				Data   struct {
					Rows []struct {
						SupplierGroupStatus string  `json:"supplier_group_status"`
						SupplierGroupID     *string `json:"supplier_group_id"`
						Requests            int     `json:"requests"`
					} `json:"rows"`
				} `json:"data"`
			} `json:"source_usage"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body))
	require.Equal(t, "ready", body.Data.SourceUsage.Status)
	require.Len(t, body.Data.SourceUsage.Data.Rows, 2)
	verified, pending := false, false
	for _, row := range body.Data.SourceUsage.Data.Rows {
		switch row.SupplierGroupStatus {
		case "verified":
			require.NotNil(t, row.SupplierGroupID)
			require.Equal(t, fmt.Sprint(supplierGroupID), *row.SupplierGroupID)
			require.Equal(t, 1, row.Requests)
			verified = true
		case "pending":
			require.Nil(t, row.SupplierGroupID)
			require.Equal(t, 1, row.Requests)
			pending = true
		default:
			t.Fatalf("unexpected supplier-group status %q", row.SupplierGroupStatus)
		}
	}
	require.True(t, verified)
	require.True(t, pending)
	require.NotZero(t, pendingUsageID)

	// The product read must agree with the report without searching back for
	// proof. The newer ID wins even at identical usage timestamps.
	_, err = db.Exec(`UPDATE api_keys SET group_id=$1 WHERE id=$2`, localSalesGroupID, apiKeyID)
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE usage_logs SET created_at=$1 WHERE id=$2`, at, pendingUsageID)
	require.NoError(t, err)
	router.GET("/supply/overview", handler.SupplyOverview)
	lastSource := func(status string) *service.SupplyLastSource {
		t.Helper()
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest("GET", "/supply/overview", nil))
		require.Equal(t, 200, w.Code, w.Body.String())
		for _, value := range []string{baseURL, requestID, originHash, "fixture-only", "wire-model"} {
			require.NotContains(t, w.Body.String(), value)
		}
		var result struct {
			Data service.SupplyOverview `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
		require.Len(t, result.Data.Products, 1)
		product := result.Data.Products[0]
		require.Equal(t, localSalesGroupID, product.ID)
		require.NotNil(t, product.Risks)
		last := product.Risks.LastSource
		require.NotNil(t, last)
		require.Equal(t, status, last.Status)
		require.Equal(t, accountID, last.AccountID)
		require.Equal(t, "public-model", last.Model)
		require.True(t, at.Equal(last.ObservedAt))
		if status != "verified" {
			require.Empty(t, last.ProviderID)
			require.Empty(t, last.ProviderName)
			require.Empty(t, last.SupplierGroupID)
		}
		return last
	}
	lastSource("pending")
	_, err = db.Exec(`UPDATE usage_logs SET created_at=$1 WHERE id=$2`, at.Add(-time.Second), pendingUsageID)
	require.NoError(t, err)
	last := lastSource("verified")
	require.Equal(t, fmt.Sprint(providerID), last.ProviderID)
	require.NotEmpty(t, last.ProviderName)
	require.Equal(t, fmt.Sprint(supplierGroupID), last.SupplierGroupID)
	_, err = db.Exec(`UPDATE provider_profit_charges SET upstream_group_conflict=true WHERE usage_log_id=$1`, usageID)
	require.NoError(t, err)
	lastSource("conflict")
}
