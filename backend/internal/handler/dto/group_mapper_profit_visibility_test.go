package dto

import (
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// profitControlJSONFields 是分组利润控制的三个 JSON 字段。它们与同响应中的
// rate_multiplier 相乘即可反推出运营方的上游采购成本上限，属于内部经营信息，
// 只能出现在管理员 DTO 中。
var profitControlJSONFields = []string{
	"profit_control_enabled",
	"profit_min_margin",
	"profit_safety_buffer",
}

func profitControlServiceGroup() *service.Group {
	return &service.Group{
		ID:                   7,
		Name:                 "profit-gated",
		Platform:             service.PlatformAnthropic,
		RateMultiplier:       2.0,
		Status:               service.StatusActive,
		ProfitControlEnabled: true,
		ProfitMinMargin:      0.3,
		ProfitSafetyBuffer:   0.05,
	}
}

func procurementControlServiceGroup() *service.Group {
	group := profitControlServiceGroup()
	group.ProcurementPolicy = &service.ProcurementPolicy{
		Version:        6,
		Revision:       2,
		Sources:        &domain.ProcurementSources{},
		Buckets:        &domain.ProcurementBuckets{},
		SourceGroupIDs: []int64{7001},
	}
	return group
}

func marshalToMap(t *testing.T, v any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return out
}

// TestGroupFromServiceOmitsProfitControl 钉死普通用户侧的分组 DTO 不泄露利润控制配置。
func TestGroupFromServiceOmitsProfitControl(t *testing.T) {
	for name, got := range map[string]any{
		"GroupFromService":        GroupFromService(profitControlServiceGroup()),
		"GroupFromServiceShallow": GroupFromServiceShallow(profitControlServiceGroup()),
	} {
		fields := marshalToMap(t, got)
		for _, f := range profitControlJSONFields {
			if _, ok := fields[f]; ok {
				t.Errorf("%s: 普通用户 DTO 不得包含 %q", name, f)
			}
		}
		if _, ok := fields["rate_multiplier"]; !ok {
			t.Errorf("%s: 应仍返回 rate_multiplier", name)
		}
	}
}

// TestGroupFromServiceAdminIncludesProfitControl 钉死管理端仍能读写利润控制配置。
func TestGroupFromServiceAdminIncludesProfitControl(t *testing.T) {
	admin := GroupFromServiceAdmin(profitControlServiceGroup())
	if admin.ProfitControlEnabled != true || admin.ProfitMinMargin != 0.3 || admin.ProfitSafetyBuffer != 0.05 {
		t.Fatalf("管理员 DTO 未透传利润控制配置: %+v", admin)
	}
	fields := marshalToMap(t, admin)
	for _, f := range profitControlJSONFields {
		if _, ok := fields[f]; !ok {
			t.Errorf("管理员 DTO 应包含 %q", f)
		}
	}
}

// Supplier and purchasing scope stays in the admin DTO. Customer group and
// API-key responses use the ordinary/shallow mappers and must not expose it.
func TestGroupFromServiceKeepsProcurementPolicyAdminOnly(t *testing.T) {
	for name, got := range map[string]any{
		"GroupFromService":        GroupFromService(procurementControlServiceGroup()),
		"GroupFromServiceShallow": GroupFromServiceShallow(procurementControlServiceGroup()),
	} {
		fields := marshalToMap(t, got)
		if _, ok := fields["procurement_policy"]; ok {
			t.Errorf("%s: customer DTO must not include procurement policy or source group IDs", name)
		}
		if _, ok := fields["model_pricing"]; ok {
			t.Errorf("%s: customer DTO must not include internal model pricing", name)
		}
	}

	apiKey := marshalToMap(t, APIKeyFromService(&service.APIKey{
		ID:    1,
		Group: procurementControlServiceGroup(),
	}))
	apiKeyGroup, ok := apiKey["group"].(map[string]any)
	if !ok {
		t.Fatal("API key response must retain its customer-facing group")
	}
	if _, ok := apiKeyGroup["procurement_policy"]; ok {
		t.Error("API key response must not expose procurement policy or source group IDs")
	}
	if _, ok := apiKeyGroup["model_pricing"]; ok {
		t.Error("API key response must not expose internal model pricing")
	}

	admin := marshalToMap(t, GroupFromServiceAdmin(procurementControlServiceGroup()))
	policy, ok := admin["procurement_policy"].(map[string]any)
	if !ok {
		t.Fatal("admin DTO must retain the procurement policy")
	}
	groups, ok := policy["source_group_ids"].([]any)
	if !ok || len(groups) != 1 || groups[0] != float64(7001) {
		t.Fatalf("admin DTO must retain the approved source group scope, got %#v", policy["source_group_ids"])
	}
}
