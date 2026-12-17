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
