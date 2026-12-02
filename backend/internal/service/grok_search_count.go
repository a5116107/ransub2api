package service

import (
	"strings"

	"github.com/tidwall/gjson"
)

// The original counter is shared by Responses, Grok, compatibility adapters and
// account probes. Client functions and tool discovery never prove a hosted fee.
func countGrokNativeSearchCallsFromJSONBytes(body []byte) int {
	return countGrokNativeSearchCallsInSSEData(body)
}

func countGrokNativeSearchCallsFromSSEBody(body string) int {
	var counter grokNativeSearchCounter
	total := 0
	forEachOpenAISSEDataPayload(body, func(data []byte) {
		total += counter.add(data)
	})
	return total
}

func countGrokNativeSearchCallsInSSEData(data []byte) int {
	var counter grokNativeSearchCounter
	return counter.add(data)
}

// One counter belongs to one physical response. Stable IDs deduplicate aliases;
// two counts track anonymous web/x invocations without retaining synthetic IDs
// or rescanning earlier completions. The zero value is ready to use.
type grokNativeSearchCounter struct {
	seen      map[string]struct{}
	anonymous [2]int
}

func (c *grokNativeSearchCounter) add(data []byte) int {
	if !gjson.ValidBytes(data) {
		return 0
	}
	fields, valid := availabilityJSONObject(gjson.ParseBytes(data))
	if !valid {
		return 0
	}
	if eventType := fields["type"]; eventType.Exists() && (eventType.Type != gjson.String || eventType.String() == "") {
		return 0
	}
	isItemDone := fields["type"].String() == "response.output_item.done"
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
				return 0
			}
			output = values["output"]
		}
		if !output.IsArray() {
			output = fields["output"]
		}
	default:
		return 0
	}
	var ordinals [2]int
	added := 0
	consider := func(item gjson.Result) {
		values, ok := availabilityJSONObject(item)
		if !ok || values["type"].Type != gjson.String {
			return
		}
		kind := 0
		switch values["type"].String() {
		case "web_search_call":
		case "x_search_call":
			kind = 1
		default:
			return
		}
		if status := values["status"]; status.Exists() && (status.Type != gjson.String || status.String() != "completed") {
			return
		}
		if execution := values["execution"]; execution.Exists() && (execution.Type != gjson.String || execution.String() != "server") {
			return
		}
		var aliases [2]string
		count := 0
		for _, field := range []string{"call_id", "id"} {
			if value := values[field]; value.Type == gjson.String && strings.TrimSpace(value.String()) != "" {
				aliases[count] = strings.TrimSpace(value.String())
				count++
			}
		}
		if count == 0 {
			ordinals[kind]++
			if isItemDone {
				c.anonymous[kind]++
			} else if ordinals[kind] > c.anonymous[kind] {
				c.anonymous[kind] = ordinals[kind]
			} else {
				return
			}
		} else {
			observed := false
			if c.seen == nil {
				c.seen = make(map[string]struct{})
			}
			for _, alias := range aliases[:count] {
				_, exists := c.seen[alias]
				observed = observed || exists
			}
			for _, alias := range aliases[:count] {
				c.seen[alias] = struct{}{}
			}
			if observed {
				return
			}
		}
		added++
	}
	if isItemDone {
		consider(output)
	} else if output.IsArray() {
		output.ForEach(func(_, item gjson.Result) bool { consider(item); return true })
	}
	return added
}
