//go:build unit

package apicompat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestChatBufferedMessageContentOnWire(t *testing.T) {
	for _, tt := range []struct {
		name, response, content, finish, extraPath, extraValue string
	}{
		{"reasoning only", `{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[{"type":"reasoning","summary":[{"type":"summary_text","text":"thinking"}]}]}`, `null`, "length", "reasoning_content", "thinking"},
		{"tool only", `{"status":"completed","output":[{"type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"}]}`, `null`, "tool_calls", "tool_calls.0.function.name", "lookup"},
		{"refusal only", `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"refusal","refusal":"declined"}]}]}`, `null`, "stop", "refusal", "declined"},
		{"empty", `{"status":"completed","output":[]}`, `null`, "stop", "role", "assistant"},
		{"text", `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello"}]}]}`, `"hello"`, "stop", "role", "assistant"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var resp ResponsesResponse
			require.NoError(t, json.Unmarshal([]byte(tt.response), &resp))
			wire, err := json.Marshal(ResponsesToChatCompletions(&resp, "gpt-4o"))
			require.NoError(t, err)
			choice := gjson.GetBytes(wire, "choices.0")
			require.Equal(t, tt.finish, choice.Get("finish_reason").String())
			require.Equal(t, tt.extraValue, choice.Get("message."+tt.extraPath).String())
			require.Equal(t, tt.content, choice.Get("message.content").Raw, string(wire))
		})
	}
}

// chatToAnthropicWire converts a Chat Completions body the way the Anthropic
// forwarders do and returns the Messages body that would go upstream.
func chatToAnthropicWire(t *testing.T, body string, opts ResponsesToAnthropicOptions) []byte {
	t.Helper()
	var req ChatCompletionsRequest
	require.NoError(t, json.Unmarshal([]byte(body), &req))
	bridge, err := ChatCompletionsToResponsesForAnthropic(&req)
	require.NoError(t, err)
	out, err := ResponsesToAnthropicRequestWithOptions(bridge, opts)
	require.NoError(t, err)
	wire, err := json.Marshal(out)
	require.NoError(t, err)
	return wire
}

const chatPersonSchema = `{"type":"object","properties":{"name":{"type":"string"},"age":{"type":"integer"}},"required":["name","age"],"additionalProperties":false}`

func TestChatAnthropicStopSequences(t *testing.T) {
	native := ResponsesToAnthropicOptions{NativeTarget: true}
	for _, tt := range []struct {
		name, stop, want string
	}{
		{"string", `"END"`, `["END"]`},
		{"array", `["5","\n\nUser:"]`, `["5","\n\nUser:"]`},
		{"whitespace entries dropped", `[""," \n","x"]`, `["x"]`},
		{"whitespace string", `" "`, ``},
		{"empty array", `[]`, ``},
		{"null", `null`, ``},
		{"not a string", `5`, ``},
	} {
		t.Run(tt.name, func(t *testing.T) {
			wire := chatToAnthropicWire(t, `{"model":"claude-opus-5-5","stop":`+tt.stop+`,"messages":[{"role":"user","content":"hi"}]}`, native)
			require.Equal(t, tt.want, gjson.GetBytes(wire, "stop_sequences").Raw, string(wire))
		})
	}

	body := `{"model":"claude-opus-5-5","stop":["5"],"messages":[{"role":"user","content":"hi"}]}`
	wire := chatToAnthropicWire(t, body, ResponsesToAnthropicOptions{})
	require.False(t, gjson.GetBytes(wire, "stop_sequences").Exists(), "intermediate callers are unchanged: %s", wire)

	// The Responses API has no stop parameter, so an OpenAI upstream must not get one.
	var req ChatCompletionsRequest
	require.NoError(t, json.Unmarshal([]byte(body), &req))
	openAI, err := ChatCompletionsToResponses(&req)
	require.NoError(t, err)
	wire, err = json.Marshal(openAI)
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(wire, "stop").Exists(), string(wire))
}

func TestChatAnthropicStructuredOutput(t *testing.T) {
	native := ResponsesToAnthropicOptions{NativeTarget: true}
	strict := `{"type":"json_schema","json_schema":{"name":"person","strict":true,"schema":` + chatPersonSchema + `}}`
	chat := func(model, format string) string {
		return `{"model":"` + model + `","response_format":` + format + `,"messages":[{"role":"user","content":"hi"}]}`
	}

	t.Run("strict json_schema", func(t *testing.T) {
		wire := chatToAnthropicWire(t, chat("claude-sonnet-4-5", strict), native)
		require.JSONEq(t, `{"format":{"type":"json_schema","schema":`+chatPersonSchema+`}}`, gjson.GetBytes(wire, "output_config").Raw, string(wire))
	})
	t.Run("kept next to effort", func(t *testing.T) {
		wire := chatToAnthropicWire(t, chat("claude-opus-5-5", strict), native)
		require.Equal(t, "medium", gjson.GetBytes(wire, "output_config.effort").String(), string(wire))
		require.JSONEq(t, chatPersonSchema, gjson.GetBytes(wire, "output_config.format.schema").Raw, string(wire))
	})
	for name, body := range map[string]string{
		// Chat Completions defaults strict to false: best-effort JSON, with a
		// schema Anthropic's strict validation could reject.
		"strict omitted":   chat("claude-opus-5-5", `{"type":"json_schema","json_schema":{"name":"person","schema":`+chatPersonSchema+`}}`),
		"strict false":     chat("claude-opus-5-5", `{"type":"json_schema","json_schema":{"name":"person","strict":false,"schema":`+chatPersonSchema+`}}`),
		"strict null":      chat("claude-opus-5-5", `{"type":"json_schema","json_schema":{"name":"person","strict":null,"schema":{"type":"object"}}}`),
		"json_object":      chat("claude-opus-5-5", `{"type":"json_object"}`),
		"schema missing":   chat("claude-opus-5-5", `{"type":"json_schema","json_schema":{"name":"person","strict":true}}`),
		"non-Claude model": chat("glm-4.6", strict),
	} {
		t.Run(name, func(t *testing.T) {
			wire := chatToAnthropicWire(t, body, native)
			require.False(t, gjson.GetBytes(wire, "output_config.format").Exists(), string(wire))
		})
	}
	t.Run("intermediate callers unchanged", func(t *testing.T) {
		wire := chatToAnthropicWire(t, chat("claude-sonnet-4-5", strict), ResponsesToAnthropicOptions{})
		require.False(t, gjson.GetBytes(wire, "output_config").Exists(), string(wire))
	})
}

func TestResponsesAnthropicOutputControls(t *testing.T) {
	convert := func(t *testing.T, body string) []byte {
		t.Helper()
		var req ResponsesRequest
		require.NoError(t, json.Unmarshal([]byte(body), &req))
		out, err := ResponsesToAnthropicRequestWithOptions(&req, ResponsesToAnthropicOptions{NativeTarget: true})
		require.NoError(t, err)
		wire, err := json.Marshal(out)
		require.NoError(t, err)
		return wire
	}

	// Responses text.format is strict unless it says otherwise.
	wire := convert(t, `{"model":"claude-opus-4-8","input":"hi","stop":"END","text":{"format":{"type":"json_schema","name":"person","schema":`+chatPersonSchema+`}}}`)
	require.JSONEq(t, `{"type":"json_schema","schema":`+chatPersonSchema+`}`, gjson.GetBytes(wire, "output_config.format").Raw, string(wire))
	require.Equal(t, `["END"]`, gjson.GetBytes(wire, "stop_sequences").Raw, string(wire))

	wire = convert(t, `{"model":"claude-opus-4-8","input":"hi","text":{"verbosity":"low","format":{"type":"json_schema","name":"person","strict":false,"schema":`+chatPersonSchema+`}}}`)
	require.False(t, gjson.GetBytes(wire, "output_config").Exists(), string(wire))
	wire = convert(t, `{"model":"claude-opus-4-8","input":"hi","text":{"format":{"type":"text"}}}`)
	require.False(t, gjson.GetBytes(wire, "output_config").Exists(), string(wire))
}

func TestChatAnthropicReasoningEffortThinking(t *testing.T) {
	native := ResponsesToAnthropicOptions{NativeTarget: true}
	for _, tt := range []struct {
		name, model, effort string
		opts                ResponsesToAnthropicOptions
		thinking            string
		budget              int64
		wantEffort          string
		maxTokens           int64
	}{
		// Opus 4.7 and later return a 400 for thinking.type=enabled.
		{"opus 4.8", "claude-opus-4-8", "high", native, "adaptive", 0, "high", 2000},
		{"opus 4.8 vertex", "claude-opus-4-8@20260501", "high", native, "adaptive", 0, "high", 2000},
		{"opus 4.8 alias", "anthropic/claude-opus-4.8", "high", native, "adaptive", 0, "high", 2000},
		{"opus 5", "claude-opus-5", "high", native, "adaptive", 0, "high", 2000},
		{"opus 4.7", "claude-opus-4-7", "medium", native, "adaptive", 0, "medium", 2000},
		{"sonnet 5 xhigh maps to max", "claude-sonnet-5", "xhigh", native, "adaptive", 0, "max", 2000},
		{"fable 5.1 xhigh maps to max", "claude-fable-5-1", "xhigh", native, "adaptive", 0, "max", 2000},
		{"fable 5.1", "claude-fable-5-1", "max", native, "adaptive", 0, "max", 2000},
		{"low leaves thinking unset", "claude-opus-4-8", "low", native, "", 0, "low", 2000},
		// Only a real Messages target adjusts the budget to fit the caller’s cap.
		{"opus 4.6", "claude-opus-4-6", "high", native, "enabled", 1999, "high", 2000},
		{"haiku 4.5 xhigh", "claude-haiku-4-5", "xhigh", native, "enabled", 1999, "max", 2000},
		{"intermediate", "claude-opus-4-8", "high", ResponsesToAnthropicOptions{}, "enabled", 10240, "high", 2000},
		{"opus 5.5", "claude-opus-5-5", "high", native, "adaptive", 0, "high", 2000},
		{"opus 5.5 keeps xhigh", "claude-opus-5-5", "xhigh", native, "adaptive", 0, "xhigh", 2000},
	} {
		t.Run(tt.name, func(t *testing.T) {
			wire := chatToAnthropicWire(t, `{"model":"`+tt.model+`","max_tokens":2000,"reasoning_effort":"`+tt.effort+`","messages":[{"role":"user","content":"hi"}]}`, tt.opts)
			require.Equal(t, tt.thinking, gjson.GetBytes(wire, "thinking.type").String(), string(wire))
			require.Equal(t, tt.budget, gjson.GetBytes(wire, "thinking.budget_tokens").Int(), string(wire))
			require.Equal(t, tt.wantEffort, gjson.GetBytes(wire, "output_config.effort").String(), string(wire))
			require.Equal(t, tt.maxTokens, gjson.GetBytes(wire, "max_tokens").Int(), string(wire))
		})
	}
}

func TestResponsesAnthropicManualBudgetLimits(t *testing.T) {
	for _, tc := range []struct {
		effort                   string
		limit, maxTokens, budget int
	}{
		{"medium", 0, 8192, 4096}, {"high", 0, 11240, 10240}, {"xhigh", 0, 33768, 32768},
		{"high", 1024, 0, 0}, {"high", 1025, 1025, 1024}, {"high", 10240, 10240, 10239},
		{"high", 12000, 12000, 10240},
	} {
		req := &ResponsesRequest{Model: "claude-opus-4-6", Input: json.RawMessage(`"hi"`), Reasoning: &ResponsesReasoning{Effort: tc.effort}}
		if tc.limit > 0 {
			req.MaxOutputTokens = &tc.limit
		}
		out, err := ResponsesToAnthropicRequestWithOptions(req, ResponsesToAnthropicOptions{NativeTarget: true})
		if tc.budget == 0 {
			require.ErrorIs(t, err, ErrAnthropicThinkingLimit)
			continue
		}
		require.NoError(t, err)
		require.Equal(t, tc.maxTokens, out.MaxTokens)
		require.Equal(t, tc.budget, out.Thinking.BudgetTokens)
	}
}
