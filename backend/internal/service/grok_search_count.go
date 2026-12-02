package service

import (
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
)

// The original counter is shared by Responses, Grok, compatibility adapters and
// account probes. Client functions and tool discovery never prove a hosted fee.
func countGrokNativeSearchCallsFromJSONBytes(body []byte) int {
	return countGrokNativeSearchCallsInSSEData(body)
}

func countGrokNativeSearchCallsFromSSEBody(body string) int {
	seen := make(map[string]struct{})
	total := 0
	forEachOpenAISSEDataPayload(body, func(data []byte) {
		total += countGrokNativeSearchCallsInSSEDataDedup(data, seen)
	})
	return total
}

func countGrokNativeSearchCallsInSSEData(data []byte) int {
	return countGrokNativeSearchCallsInSSEDataDedup(data, make(map[string]struct{}))
}

// Callers retain seen for one physical response, never across requests. Real
// item IDs deduplicate item.done/terminal copies; id-less completions retain
// the existing ordered synthetic identity so multiple invocations survive.
func countGrokNativeSearchCallsInSSEDataDedup(data []byte, seen map[string]struct{}) int {
	if seen == nil {
		seen = make(map[string]struct{})
	}
	keys := collectGrokNativeSearchCallKeys(data)
	isItemDone := gjson.GetBytes(data, "type").String() == "response.output_item.done"
	added := 0
	for _, aliases := range keys {
		key := aliases[0]
		observed := false
		for _, alias := range aliases {
			_, exists := seen[alias]
			observed = observed || exists
		}
		if observed {
			if !isItemDone || !strings.HasPrefix(key, "synth:") {
				for _, alias := range aliases {
					seen[alias] = struct{}{}
				}
				continue
			}
			separator := strings.LastIndexByte(key, ':')
			base := key[:separator]
			for ordinal := 2; ; ordinal++ {
				candidate := base + ":" + strconv.Itoa(ordinal)
				if _, exists := seen[candidate]; !exists {
					key = candidate
					aliases[0] = key
					break
				}
			}
		}
		for _, alias := range aliases {
			seen[alias] = struct{}{}
		}
		added++
	}
	return added
}

func collectGrokNativeSearchCallKeys(data []byte) [][]string {
	if !gjson.ValidBytes(data) {
		return nil
	}
	root := gjson.ParseBytes(data)
	fields, valid := availabilityJSONObject(root)
	if !valid {
		return nil
	}
	if eventType := fields["type"]; eventType.Exists() && (eventType.Type != gjson.String || eventType.String() == "") {
		return nil
	}
	var output gjson.Result
	switch fields["type"].String() {
	case "response.output_item.done":
		output = fields["item"]
	case "response.completed", "response.done", "":
		// A compatibility copy at the top level must not add paid calls to
		// the canonical response, even when its output is explicitly empty.
		if response := fields["response"]; response.IsObject() {
			values, ok := availabilityJSONObject(response)
			if !ok {
				return nil
			}
			output = values["output"]
		}
		if !output.IsArray() {
			output = fields["output"]
		}
	default:
		return nil
	}
	keys := [][]string{}
	ordinals := make(map[string]int)
	consider := func(item gjson.Result) {
		values, ok := availabilityJSONObject(item)
		if !ok || values["type"].Type != gjson.String {
			return
		}
		kind := values["type"].String()
		if kind != "web_search_call" && kind != "x_search_call" {
			return
		}
		if status := values["status"]; status.Exists() && (status.Type != gjson.String || status.String() != "completed") {
			return
		}
		if execution := values["execution"]; execution.Exists() && (execution.Type != gjson.String || execution.String() != "server") {
			return
		}
		var aliases []string
		for _, field := range []string{"call_id", "id"} {
			if value := values[field]; value.Type == gjson.String && strings.TrimSpace(value.String()) != "" {
				aliases = append(aliases, "id:"+strings.TrimSpace(value.String()))
			}
		}
		if len(aliases) == 0 {
			base := "synth:" + kind
			ordinals[base]++
			aliases = []string{base + ":" + strconv.Itoa(ordinals[base])}
		}
		keys = append(keys, aliases)
	}
	if fields["type"].String() == "response.output_item.done" {
		consider(output)
	} else if output.IsArray() {
		output.ForEach(func(_, item gjson.Result) bool { consider(item); return true })
	}
	return keys
}
