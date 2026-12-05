package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpenAIInitialAdmissionMarker(t *testing.T) {
	eligible := []string{"account_binding_changed", "account_ineligible", "credential_parent_ineligible", "account_runtime_blocked", "group_membership_changed",
		"profit_threshold", "profit_account_sale_rate_mismatch", "procurement_range", "procurement_source", "procurement_bucket",
		"procurement_quality_failed", "procurement_model_behavior_failed", "procurement_availability_failed", "procurement_text_cost_failed",
		"availability_not_confirmed", "availability_rule_paused", "availability_model_unobserved"}
	closed := []string{"latest_state_unavailable", "model_ticket_unavailable", "model_not_supported", "unknown_reason",
		"profit_group_config_unavailable", "profit_invalid_account_rate", "profit_upstream_rate_unavailable", "profit_account_refresh_failed",
		"procurement_catalog_unavailable", "procurement_policy_unavailable", "procurement_quality_unavailable", "procurement_availability_unavailable",
		"procurement_text_cost_unavailable", "procurement_model_behavior_unavailable", "procurement_new_reason", "profit_future_reason", "http_continuation_scope_changed", "turn_pricing_unavailable"}
	for _, reason := range append(slices.Clone(eligible), closed...) {
		t.Run(reason, func(t *testing.T) {
			ctx, scope := withPriorityAttemptScope(t.Context(), "gpt-fixture", "/v1/responses")
			defer scope.finish(nil)
			original := denyOpenAITurn(reason)
			marked := markOpenAIInitialAdmissionError(ctx, original)
			require.False(t, IsOpenAIInitialAdmissionRejection(original), "later admission errors must remain non-retryable")
			expected := slices.Contains(eligible, reason)
			require.Equal(t, expected, IsOpenAIInitialAdmissionRejection(fmt.Errorf("wrapped: %w", marked)))
			require.True(t, IsOpenAITurnAdmissionError(marked))
		})
	}
}

func TestOpenAIInitialAdmissionMarkerRequiresUnsentLiveForward(t *testing.T) {
	for _, reason := range []string{"account_binding_changed", "profit_threshold", "procurement_text_cost_failed", "procurement_model_behavior_failed", "availability_not_confirmed"} {
		for _, state := range []string{"after-send", "after-finish", "no-scope", "recovery", "canceled"} {
			t.Run(reason+"/"+state, func(t *testing.T) {
				ctx, scope := withPriorityAttemptScope(t.Context(), "gpt-fixture", "/v1/responses")
				defer scope.finish(nil)
				switch state {
				case "after-send", "after-finish":
					scope.begin()
					if state == "after-finish" {
						scope.finish(nil)
					}
				case "no-scope":
					ctx = t.Context()
				case "recovery":
					ctx = markAgentIdentityTaskRecoveryTried(ctx)
				case "canceled":
					var cancel context.CancelFunc
					ctx, cancel = context.WithCancel(ctx)
					cancel()
				}
				original := denyOpenAITurn(reason)
				marked := markOpenAIInitialAdmissionError(ctx, original)
				require.Same(t, original, marked, "unsafe scope must not acquire replay permission")
				require.False(t, IsOpenAIInitialAdmissionRejection(marked))
			})
		}
	}
}

func TestOpenAIInitialAdmissionRecoveryDoesNotMarkReplaySafe(t *testing.T) {
	selected := ticketTestAccount(100)
	latest := *selected
	latest.Extra = map[string]any{"openai_excel_bps": true}
	svc := &OpenAIGatewayService{accountRepo: &turnAdmissionRepo{account: &latest}}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	_, err := svc.forwardAsChatCompletions(markAgentIdentityTaskRecoveryTried(context.Background()), c, selected,
		[]byte(`{"model":"gpt-6-astra","messages":[]}`), "", "", false)
	require.True(t, IsOpenAITurnAdmissionError(err))
	require.False(t, IsOpenAIInitialAdmissionRejection(err), "task recovery has already sent an upstream request")
}
