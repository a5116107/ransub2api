package service

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCountGrokNativeSearchChargesOnlyHostedCalls(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, item string
		want       int
	}{
		{"web completed", `{"type":"web_search_call","id":"hosted","status":"completed"}`, 1},
		{"x legacy", `{"type":"x_search_call","id":"hosted"}`, 1},
		{"web server execution", `{"type":"web_search_call","id":"hosted","execution":"server","status":"completed"}`, 1},
		{"web client execution", `{"type":"web_search_call","id":"local","execution":"client","status":"completed"}`, 0},
		{"tool discovery", `{"type":"tool_search_call","id":"discovery","execution":"client","status":"completed"}`, 0},
		{"tool discovery unspecified", `{"type":"tool_search_call","id":"discovery"}`, 0},
		{"function web", `{"type":"function_call","name":"web_search","call_id":"local","status":"completed"}`, 0},
		{"function x", `{"type":"function_call","name":"x_search","call_id":"local","status":"completed"}`, 0},
		{"function discovery", `{"type":"function_call","name":"tool_search","call_id":"local","status":"completed"}`, 0},
		{"custom web", `{"type":"custom_tool_call","name":"web_search","call_id":"local","status":"completed"}`, 0},
		{"web failed", `{"type":"web_search_call","id":"hosted","status":"failed"}`, 0},
		{"web progress", `{"type":"web_search_call","id":"hosted","status":"in_progress"}`, 0},
		{"web incomplete", `{"type":"web_search_call","id":"hosted","status":"incomplete"}`, 0},
		{"status type", `{"type":"web_search_call","id":"hosted","status":true}`, 0},
		{"execution type", `{"type":"web_search_call","id":"hosted","execution":false}`, 0},
		{"unknown execution", `{"type":"web_search_call","id":"hosted","execution":"future"}`, 0},
		{"case sensitive", `{"type":"WEB_SEARCH_CALL","id":"hosted"}`, 0},
		{"unknown", `{"type":"future_search_call","id":"hosted"}`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"output":[` + tc.item + `]}`)
			done := []byte(`{"type":"response.output_item.done","item":` + tc.item + `}`)
			terminal := []byte(`{"type":"response.completed","response":` + string(body) + `}`)
			require.Equal(t, tc.want, countGrokNativeSearchCallsFromJSONBytes(body))
			require.Equal(t, tc.want, countGrokNativeSearchCallsInSSEData(done))
			require.Equal(t, tc.want, countGrokNativeSearchCallsFromSSEBody("data: "+string(done)+"\n\ndata: "+string(terminal)+"\n\n"))
		})
	}
}

func TestCountGrokNativeSearchStableIdentityAcrossEnvelopes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body string
		want       int
	}{
		{"duplicate id", `{"output":[{"type":"web_search_call","id":"one"},{"type":"web_search_call","id":"one"}]}`, 1},
		{"same call id", `{"output":[{"type":"web_search_call","id":"one","call_id":"shared"},{"type":"web_search_call","id":"two","call_id":"shared"}]}`, 1},
		{"distinct ids", `{"output":[{"type":"web_search_call","id":"one"},{"type":"web_search_call","id":"two"}]}`, 2},
		{"same response copy", `{"output":[{"type":"web_search_call"},{"type":"web_search_call"}],"response":{"output":[{"type":"web_search_call"},{"type":"web_search_call"}]}}`, 2},
		{"canonical empty", `{"output":[{"type":"web_search_call"}],"response":{"output":[]}}`, 0},
		{"canonical different", `{"output":[{"type":"web_search_call","id":"stale"}],"response":{"output":[{"type":"web_search_call","id":"actual"}]}}`, 1},
		{"null fallback", `{"output":[{"type":"web_search_call"}],"response":{"output":null}}`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, countGrokNativeSearchCallsFromJSONBytes([]byte(tc.body)))
			var body map[string]json.RawMessage
			require.NoError(t, json.Unmarshal([]byte(tc.body), &body))
			body["type"] = json.RawMessage(`"response.completed"`)
			raw, err := json.Marshal(body)
			require.NoError(t, err)
			require.Equal(t, tc.want, countGrokNativeSearchCallsInSSEData(raw))
			require.Equal(t, tc.want, countGrokNativeSearchCallsFromSSEBody(fmt.Sprintf("data: %s\n\n", raw)))
		})
	}
}

func TestCountGrokNativeSearchPhysicalCompletionBoundaries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, events string
		want         int
	}{
		{"id then call id", stringsJoin(
			`data: {"type":"response.output_item.done","item":{"type":"web_search_call","id":"item"}}`,
			`data: {"type":"response.completed","response":{"output":[{"type":"web_search_call","id":"item","call_id":"call"}]}}`), 1},
		{"call id then item id", stringsJoin(
			`data: {"type":"response.output_item.done","item":{"type":"x_search_call","call_id":"call"}}`,
			`data: {"type":"response.completed","response":{"output":[{"type":"x_search_call","id":"item","call_id":"call"}]}}`,
			`data: {"type":"response.done","response":{"output":[{"type":"x_search_call","id":"item"}]}}`), 1},
		{"failed after completed tool", stringsJoin(
			`data: {"type":"response.output_item.done","item":{"type":"web_search_call","id":"completed","status":"completed"}}`,
			`data: {"type":"response.failed","response":{"output":[{"type":"web_search_call","id":"pending","status":"in_progress"}]}}`), 1},
		{"partial then EOF", stringsJoin(`data: {"type":"response.output_item.done","item":{"type":"web_search_call","id":"completed"}}`), 1},
		{"only started", stringsJoin(`data: {"type":"response.output_item.added","item":{"type":"web_search_call","id":"pending","status":"completed"}}`), 0},
		{"unrelated after terminal", stringsJoin(
			`data: {"type":"response.completed","response":{"output":[]}}`,
			`data: {"type":"future_event","output":[{"type":"web_search_call"}]}`), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, countGrokNativeSearchCallsFromSSEBody(tc.events))
		})
	}
	for i, body := range []string{
		`{"output":[{"type":"function_call","type":"web_search_call","id":"ambiguous"}]}`,
		`{"output":[{"type":"web_search_call","execution":"client","execution":"server"}]}`,
		`{"output":[{"type":"web_search_call","status":"failed","status":"completed"}]}`,
		`{"output":[{"type":"web_search_call"}],"output":[]}`,
		`{"response":{"output":[{"type":"web_search_call"}],"output":[]}}`,
		`{"type":null,"output":[{"type":"web_search_call"}]}`,
		`{"type":"","output":[{"type":"web_search_call"}]}`,
		`{"type":"web_search_call","id":"not-a-response-output"}`,
	} {
		t.Run(fmt.Sprintf("ambiguous envelope %d", i), func(t *testing.T) {
			require.Zero(t, countGrokNativeSearchCallsFromJSONBytes([]byte(body)))
		})
	}
}

func TestCountGrokNativeSearchOutputPositions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		events []string
		want   []int
	}{
		{"repeated anonymous completion", []string{
			`{"type":"response.output_item.done","output_index":0,"item":{"type":"web_search_call","status":"completed"}}`,
			`{"type":"response.output_item.done","output_index":0,"item":{"type":"web_search_call","status":"completed"}}`,
		}, []int{1, 0}},
		{"terminal supplies identity", []string{
			`{"type":"response.output_item.done","output_index":0,"item":{"type":"web_search_call"}}`,
			`{"type":"response.completed","response":{"output":[{"type":"web_search_call","id":"item","call_id":"call"}]}}`,
			`{"type":"response.done","response":{"output":[{"type":"web_search_call","call_id":"call"}]}}`,
		}, []int{1, 0, 0}},
		{"out of order with non search items", []string{
			`{"type":"response.output_item.done","output_index":3,"item":{"type":"x_search_call"}}`,
			`{"type":"response.output_item.done","output_index":1,"item":{"type":"web_search_call"}}`,
			`{"type":"response.completed","response":{"output":[{"type":"message"},{"type":"web_search_call","id":"web"},{"type":"function_call","name":"web_search","call_id":"local"},{"type":"x_search_call","id":"x"}]}}`,
		}, []int{1, 1, 0}},
		{"completion supplies identity", []string{
			`{"type":"response.output_item.done","output_index":2,"item":{"type":"web_search_call"}}`,
			`{"type":"response.output_item.done","output_index":2,"item":{"type":"web_search_call","id":"item","call_id":"call"}}`,
			`{"type":"response.output_item.done","item":{"type":"web_search_call","call_id":"call"}}`,
		}, []int{1, 0, 0}},
		{"explicit positions and legacy anonymous are distinct", []string{
			`{"type":"response.output_item.done","output_index":1,"item":{"type":"web_search_call"}}`,
			`{"type":"response.output_item.done","item":{"type":"web_search_call"}}`,
			`{"type":"response.completed","response":{"output":[{"type":"web_search_call"},{"type":"web_search_call"}]}}`,
		}, []int{1, 1, 0}},
		{"positions and aliases are distinct", []string{
			`{"type":"response.output_item.done","output_index":1,"item":{"type":"web_search_call","id":"0"}}`,
			`{"type":"response.output_item.done","output_index":0,"item":{"type":"x_search_call","id":"1"}}`,
			`{"type":"response.completed","response":{"output":[{"type":"x_search_call","id":"1"},{"type":"web_search_call","id":"0"}]}}`,
		}, []int{1, 1, 0}},
		{"position joins separate identity fields", []string{
			`{"type":"response.output_item.done","output_index":0,"item":{"type":"web_search_call","id":"item"}}`,
			`{"type":"response.output_item.done","output_index":0,"item":{"type":"web_search_call","call_id":"call"}}`,
			`{"type":"response.output_item.done","item":{"type":"web_search_call","call_id":"call"}}`,
		}, []int{1, 0, 0}},
		{"sparse terminal has a different stable identity", []string{
			`{"type":"response.output_item.done","output_index":0,"item":{"type":"web_search_call","id":"first"}}`,
			`{"type":"response.completed","response":{"output":[{"type":"web_search_call","id":"second"}]}}`,
			`{"type":"response.done","response":{"output":[{"type":"web_search_call","id":"second"}]}}`,
		}, []int{1, 1, 0}},
		{"sparse terminal has another tool kind", []string{
			`{"type":"response.output_item.done","output_index":0,"item":{"type":"web_search_call"}}`,
			`{"type":"response.completed","response":{"output":[{"type":"x_search_call"}]}}`,
			`{"type":"response.done","response":{"output":[{"type":"x_search_call"}]}}`,
		}, []int{1, 1, 0}},
		{"distinct IDs survive reused completion positions", []string{
			`{"type":"response.output_item.done","output_index":0,"item":{"type":"web_search_call","id":"first"}}`,
			`{"type":"response.output_item.done","output_index":0,"item":{"type":"web_search_call","id":"second"}}`,
			`{"type":"response.output_item.done","output_index":0,"item":{"type":"web_search_call","id":"second"}}`,
		}, []int{1, 1, 0}},
		{"distinct tool IDs survive reused completion positions", []string{
			`{"type":"response.output_item.done","output_index":0,"item":{"type":"web_search_call","id":"web"}}`,
			`{"type":"response.output_item.done","output_index":0,"item":{"type":"x_search_call","id":"x"}}`,
			`{"type":"response.output_item.done","output_index":0,"item":{"type":"x_search_call","id":"x"}}`,
		}, []int{1, 1, 0}},
		{"no payment for client or unfinished position", []string{
			`{"type":"response.output_item.done","output_index":0,"item":{"type":"web_search_call","execution":"client"}}`,
			`{"type":"response.output_item.done","output_index":1,"item":{"type":"web_search_call","status":"in_progress"}}`,
			`{"type":"response.completed","response":{"output":[{"type":"web_search_call","execution":"client"},{"type":"web_search_call","status":"failed"}]}}`,
		}, []int{0, 0, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var counter grokNativeSearchCounter
			for i, event := range tc.events {
				require.Equal(t, tc.want[i], counter.add([]byte(event)), "event %d", i)
			}
			body := "data: " + strings.Join(tc.events, "\n\ndata: ") + "\n\n"
			want := 0
			for _, count := range tc.want {
				want += count
			}
			require.Equal(t, want, countGrokNativeSearchCallsFromSSEBody(body))
		})
	}
	for _, index := range []string{`null`, `"0"`, `-1`, `0.5`, `1e0`, `9007199254740992`, `0,"output_index":1`} {
		t.Run("invalid position "+index, func(t *testing.T) {
			raw := fmt.Sprintf(`{"type":"response.output_item.done","output_index":%s,"item":{"type":"web_search_call","id":"invalid"}}`, index)
			require.Zero(t, countGrokNativeSearchCallsInSSEData([]byte(raw)))
		})
	}
}

func TestCountGrokNativeSearchManyIndexedCompletions(t *testing.T) {
	var counter grokNativeSearchCounter
	var output strings.Builder
	_, err := output.WriteString(`{"type":"response.completed","response":{"output":[`)
	require.NoError(t, err)
	const calls = 4096
	for index := range calls {
		if index > 0 {
			require.NoError(t, output.WriteByte(','))
		}
		kind := "web_search_call"
		if index%2 == 1 {
			kind = "x_search_call"
		}
		_, err := fmt.Fprintf(&output, `{"type":%q,"id":"item-%d"}`, kind, index)
		require.NoError(t, err)
		event := []byte(fmt.Sprintf(`{"type":"response.output_item.done","output_index":%d,"item":{"type":%q}}`, index, kind))
		require.Equal(t, 1, counter.add(event))
		require.Zero(t, counter.add(event), "one output position never adds a second call")
	}
	_, err = output.WriteString(`]}}`)
	require.NoError(t, err)
	terminal := []byte(output.String())
	require.Zero(t, counter.add(terminal), "late IDs do not add another 4096 charges")
	require.Zero(t, counter.add(terminal))
	require.Equal(t, calls, countGrokNativeSearchCallsInSSEData(terminal), "a new physical response has independent identities")
}

func BenchmarkGrokNativeSearchIndexedCompletions(b *testing.B) {
	for _, calls := range []int{64, 256, 1024, 4096} {
		b.Run(fmt.Sprint(calls), func(b *testing.B) {
			events := make([][]byte, calls)
			for index := range calls {
				events[index] = []byte(fmt.Sprintf(`{"type":"response.output_item.done","output_index":%d,"item":{"type":"web_search_call"}}`, index))
			}
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				var counter grokNativeSearchCounter
				total := 0
				for _, event := range events {
					total += counter.add(event) + counter.add(event)
				}
				if total != calls {
					b.Fatalf("want %d unique calls, got %d", calls, total)
				}
			}
		})
	}
}

func TestCountGrokNativeSearchCallsFromJSONBytes(t *testing.T) {
	t.Parallel()
	require.Equal(t, 0, countGrokNativeSearchCallsFromJSONBytes(nil))
	require.Equal(t, 0, countGrokNativeSearchCallsFromJSONBytes([]byte(`{"output":[]}`)))
	body := []byte(`{"output":[
		{"type":"web_search_call","id":"ws1","status":"completed"},
		{"type":"x_search_call","id":"xs1"},
		{"type":"function_call","name":"tool_search","call_id":"ts1"},
		{"type":"function_call","name":"lookup","call_id":"other"}
	]}`)
	require.Equal(t, 2, countGrokNativeSearchCallsFromJSONBytes(body), "tool discovery is a client function, not a paid hosted search")
}

// xAI runs X Search (call_id xs_) and attachment search (as_) on its own server and reports
// them as custom_tool_call items. A custom tool the client declared keeps its call_ id.
func TestCountGrokNativeSearchCalls_ServerSideSearchCustomToolCall(t *testing.T) {
	t.Parallel()
	xSearch := `{"type":"custom_tool_call","id":"ctc_1","call_id":"xs_1","name":"x_keyword_search","input":"{}"}`
	attachment := `{"type":"custom_tool_call","id":"ctc_2","call_id":"as_1","name":"attachment_search","input":"{}"}`
	client := `{"type":"custom_tool_call","id":"ctc_3","call_id":"call_1","name":"exec","input":"dir"}`

	require.Equal(t, 2, countGrokNativeSearchCallsFromJSONBytes([]byte(`{"output":[`+xSearch+`,`+attachment+`,`+client+`]}`)))
	require.Equal(t, 0, countGrokNativeSearchCallsFromJSONBytes([]byte(`{"output":[`+client+`]}`)))

	sse := stringsJoin(
		`data: {"type":"response.output_item.done","item":`+xSearch+`}`,
		`data: {"type":"response.output_item.done","item":`+client+`}`,
		`data: {"type":"response.completed","response":{"output":[`+xSearch+`,`+client+`]}}`,
	)
	require.Equal(t, 1, countGrokNativeSearchCallsFromSSEBody(sse), "item.done and the terminal output list the same call once")
}

func TestCountGrokNativeSearchCallsFromJSONBytes_PrefersNestedResponse(t *testing.T) {
	t.Parallel()
	body := []byte(`{"output":[{"type":"web_search_call","id":"duplicate"}],"response":{"output":[{"type":"web_search_call","id":"duplicate"},{"type":"x_search_call","id":"xs1"}]}}`)
	require.Equal(t, 2, countGrokNativeSearchCallsFromJSONBytes(body))
}

func TestCountGrokNativeSearchCallsFromJSONBytes_FallsBackWhenNestedOutputNull(t *testing.T) {
	t.Parallel()
	body := []byte(`{"output":[{"type":"web_search_call","id":"ws1"}],"response":{"output":null}}`)
	require.Equal(t, 1, countGrokNativeSearchCallsFromJSONBytes(body))
}

func TestCountGrokNativeSearchCallsFromSSEBodyDedups(t *testing.T) {
	t.Parallel()
	sse := stringsJoin(
		`data: {"type":"response.output_item.done","item":{"type":"web_search_call","id":"ws1","call_id":"c1"}}`,
		`data: {"type":"response.output_item.done","item":{"type":"web_search_call","id":"ws1","call_id":"c1"}}`,
		`data: {"type":"response.completed","response":{"output":[{"type":"web_search_call","id":"ws1","call_id":"c1"},{"type":"x_search_call","id":"xs1","call_id":"c2"}]}}`,
	)
	require.Equal(t, 2, countGrokNativeSearchCallsFromSSEBody(sse))
}

func TestCountGrokNativeSearchLiveStreamIdentity(t *testing.T) {
	t.Parallel()
	// Mirrors the live streaming accumulator: item.done then response.completed
	// for the same call_id must bill once (regression for ~2× surcharge).
	var counter grokNativeSearchCounter
	done := []byte(`{"type":"response.output_item.done","item":{"type":"web_search_call","id":"ws1","call_id":"c1"}}`)
	completed := []byte(`{"type":"response.completed","response":{"output":[{"type":"web_search_call","id":"ws1","call_id":"c1"},{"type":"x_search_call","id":"xs1","call_id":"c2"}]}}`)
	require.Equal(t, 1, counter.add(done))
	require.Equal(t, 1, counter.add(completed))
	// Raw (no-dedup) path still double-counts the same envelope pair.
	require.Equal(t, 1, countGrokNativeSearchCallsInSSEData(done))
	require.Equal(t, 2, countGrokNativeSearchCallsInSSEData(completed))
}

func TestCountGrokNativeSearchAnonymousTerminalDedup(t *testing.T) {
	t.Parallel()
	// Upstream sometimes omits call_id/id; synthetic keys must still prevent 2×.
	var counter grokNativeSearchCounter
	done := []byte(`{"type":"response.output_item.done","item":{"type":"web_search_call"}}`)
	completed := []byte(`{"type":"response.completed","response":{"output":[{"type":"web_search_call"}]}}`)
	require.Equal(t, 1, counter.add(done))
	require.Equal(t, 0, counter.add(completed))
}

func TestCountGrokNativeSearchMultipleAnonymousCalls(t *testing.T) {
	t.Parallel()
	var counter grokNativeSearchCounter
	firstDone := []byte(`{"type":"response.output_item.done","item":{"type":"web_search_call"}}`)
	secondDone := []byte(`{"type":"response.output_item.done","item":{"type":"web_search_call"}}`)
	completed := []byte(`{"type":"response.completed","response":{"output":[{"type":"web_search_call"},{"type":"web_search_call"}]}}`)
	require.Equal(t, 1, counter.add(firstDone))
	require.Equal(t, 1, counter.add(secondDone))
	require.Equal(t, 0, counter.add(completed))
}

func TestCountGrokNativeSearchMixedIdentitiesAndRepeatedTerminals(t *testing.T) {
	t.Parallel()
	var counter grokNativeSearchCounter
	for _, event := range []string{
		`{"type":"response.output_item.done","item":{"type":"web_search_call"}}`,
		`{"type":"response.output_item.done","item":{"type":"x_search_call"}}`,
		`{"type":"response.output_item.done","item":{"type":"web_search_call","id":"synth:web_search_call:1"}}`,
	} {
		require.Equal(t, 1, counter.add([]byte(event)))
	}
	terminal := []byte(`{"type":"response.completed","response":{"output":[{"type":"web_search_call"},{"type":"x_search_call"},{"type":"web_search_call","id":"synth:web_search_call:1","call_id":"call"},{"type":"web_search_call"},{"type":"x_search_call","execution":"client"}]}}`)
	require.Equal(t, 1, counter.add(terminal), "only the extra anonymous web call is new")
	require.Zero(t, counter.add(terminal), "repeated terminal output adds no charge")
	require.Zero(t, counter.add([]byte(`{"type":"response.output_item.done","item":{"type":"web_search_call","call_id":"call"}}`)))
	require.Equal(t, 4, countGrokNativeSearchCallsInSSEData(terminal), "a fresh physical response has its own identities and counts")
}

func TestCountGrokNativeSearchManyAnonymousCalls(t *testing.T) {
	t.Parallel()
	const calls = 4096
	var counter grokNativeSearchCounter
	event := []byte(`{"type":"response.output_item.done","item":{"type":"web_search_call"}}`)
	for range calls {
		require.Equal(t, 1, counter.add(event))
	}
	items := strings.Repeat(`{"type":"web_search_call"},`, calls)
	terminal := []byte(`{"type":"response.done","response":{"output":[` + strings.TrimSuffix(items, ",") + `]}}`)
	require.Zero(t, counter.add(terminal))
	require.Zero(t, counter.add(terminal))
	require.Equal(t, calls, countGrokNativeSearchCallsInSSEData(terminal))
}

func stringsJoin(lines ...string) string {
	out := ""
	for _, l := range lines {
		out += l + "\n\n"
	}
	return out
}

func BenchmarkGrokNativeSearchAnonymousCompletions(b *testing.B) {
	event := []byte(`{"type":"response.output_item.done","item":{"type":"web_search_call","status":"completed"}}`)
	for _, calls := range []int{64, 256, 1024, 4096} {
		b.Run(fmt.Sprintf("calls=%d", calls), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				var counter grokNativeSearchCounter
				got := 0
				for range calls {
					got += counter.add(event)
				}
				if got != calls {
					b.Fatalf("completed search count: got %d, want %d", got, calls)
				}
			}
		})
	}
}
