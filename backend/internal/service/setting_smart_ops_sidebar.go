package service

import "encoding/json"

const SettingKeySmartOpsHiddenMenuItems = "smart_ops_hidden_menu_items"

// Keep default hidden paths aligned with frontend/src/constants/smartOpsMenu.ts.
// Other entries, including the supply workbench and admin AI operations, remain
// visible subject to their existing role and feature gates.
func defaultSmartOpsHiddenMenuItems() []string {
	return []string{
		"/admin/lottery",
		"/admin/qqbot/overview",
		"/admin/controlled-experiments",
		"/admin/token-guard",
		"/admin/harvest-flow",
		"/admin/group-cache-tests",
		"/admin/request-captures",
		"/admin/oauth-apps",
	}
}

// Unknown paths are retained for forward compatibility; navigation only consults
// this list for the smart operations group. No runtime feature consumes it.
func normalizeSmartOpsHiddenMenuItems(items []string) []string {
	result := make([]string, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		switch item {
		case "", "/admin/channel-operations", "/admin/profit-operations", "/admin/account-ops":
			continue
		}
		if !seen[item] {
			result = append(result, item)
			seen[item] = true
		}
	}
	return result
}

func parseSmartOpsHiddenMenuItems(raw string) []string {
	var items []string
	if json.Unmarshal([]byte(raw), &items) != nil || items == nil {
		return defaultSmartOpsHiddenMenuItems()
	}
	return normalizeSmartOpsHiddenMenuItems(items)
}
