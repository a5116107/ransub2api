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
// explicit output positions also identify completions before an ID arrives.
// Two counts track legacy anonymous web/x invocations without synthetic IDs or
// rescanning earlier completions. The zero value is ready to use.
type grokNativeSearchCounter struct {
	seen      map[string]struct{}
	positions map[uint64]grokNativeSearchPosition
	anonymous [2]int
}

type grokNativeSearchPosition struct {
	kind    int
	aliases [2]string // call_id and id remain separate when checking conflicts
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
	var position uint64
	positioned := false
	if index, exists := fields["output_index"]; isItemDone && exists {
		var err error
		position, err = strconv.ParseUint(index.Raw, 10, 53)
		if index.Type != gjson.Number || err != nil {
			return 0
		}
		positioned = true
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
	consider := func(item gjson.Result, position uint64, positioned bool) {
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
		for i, field := range []string{"call_id", "id"} {
			if value := values[field]; value.Type == gjson.String && strings.TrimSpace(value.String()) != "" {
				aliases[i] = strings.TrimSpace(value.String())
				count++
			}
		}
		observed := false
		if positioned {
			prior, exists := c.positions[position]
			shared, conflict := false, prior.kind != kind
			for i, alias := range aliases {
				if alias == "" {
					continue
				}
				conflict = conflict || prior.aliases[i] != "" && prior.aliases[i] != alias
				shared = shared || prior.aliases[0] == alias || prior.aliases[1] == alias
			}
			observed = exists && prior.kind == kind && (!conflict || shared)
			// Only explicit completion events establish positional identity.
			// A sparse terminal can contain a different call at the same array
			// offset. Known conflicting IDs/kinds must not hide that charge.
			if isItemDone && exists && !observed && count == 0 {
				return
			}
			if isItemDone && !exists || observed {
				if c.positions == nil {
					c.positions = make(map[uint64]grokNativeSearchPosition)
				}
				prior.kind = kind
				for i, alias := range aliases {
					if prior.aliases[i] == "" {
						prior.aliases[i] = alias
					}
				}
				c.positions[position] = prior
			}
		}
		if count == 0 && (!isItemDone || !positioned) && !observed {
			ordinals[kind]++
			if isItemDone {
				c.anonymous[kind]++
			} else if ordinals[kind] > c.anonymous[kind] {
				c.anonymous[kind] = ordinals[kind]
			} else {
				return
			}
		} else if count > 0 {
			if c.seen == nil {
				c.seen = make(map[string]struct{})
			}
			for _, alias := range aliases {
				if alias == "" {
					continue
				}
				_, exists := c.seen[alias]
				observed = observed || exists
			}
			for _, alias := range aliases {
				if alias != "" {
					c.seen[alias] = struct{}{}
				}
			}
		}
		if observed {
			return
		}
		added++
	}
	if isItemDone {
		consider(output, position, positioned)
	} else if output.IsArray() {
		output.ForEach(func(index, item gjson.Result) bool { consider(item, index.Uint(), true); return true })
	}
	return added
}
