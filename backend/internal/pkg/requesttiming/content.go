package requesttiming

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"strings"
)

const maxTextStreamChunks = 1_000_000

// TextStreamTiming is a constant-size aggregate of parsed protocol text
// deltas, not tokens or network packets. No generated content is retained.
type TextStreamTiming struct {
	Protocol      string  `json:"protocol,omitempty"`
	Chunks        int     `json:"chunks"`
	FirstMS       float64 `json:"first_ms"`
	LastMS        float64 `json:"last_ms"`
	MaxGapMS      float64 `json:"max_gap_ms"`
	Terminal      string  `json:"terminal,omitempty"`
	TerminalMS    float64 `json:"terminal_ms,omitempty"`
	Truncated     bool    `json:"truncated,omitempty"`
	Invalid       bool    `json:"invalid,omitempty"`
	NonTextOutput bool    `json:"non_text_output,omitempty"`
}

type responseContentItem struct {
	Type    string `json:"type"`
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
}

func (item responseContentItem) visibleText() bool {
	if item.Type == "message" {
		for _, part := range item.Content {
			if part.Type == "output_text" && part.Text != "" {
				return true
			}
		}
	}
	return false
}

// Content records typed protocol observations without retaining generated text.
// The legacy first_semantic/first_visible meanings remain unchanged. The return
// value reports typed decoding, so bounded captures can mark a lost event.
func Content(ctx context.Context, data []byte, eventTypes ...string) bool {
	c := From(ctx)
	if c == nil {
		return false
	}
	if bytes.Equal(bytes.TrimSpace(data), []byte("[DONE]")) {
		return false // Compatibility marker is not a business terminal or a lost typed event.
	}
	if len(data) > 16*1024*1024 {
		Stage(ctx, "typed_content_truncated")
		return false
	}
	var event struct {
		Type       string              `json:"type"`
		Delta      json.RawMessage     `json:"delta"`
		Text       string              `json:"text"`
		Item       responseContentItem `json:"item"`
		StopReason string              `json:"stop_reason"`
		Content    []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Thinking string `json:"thinking"`
		} `json:"content"`
		ContentBlock struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content_block"`
		Response struct {
			Output []responseContentItem `json:"output"`
		} `json:"response"`
	}
	if json.Unmarshal(data, &event) != nil {
		Stage(ctx, "typed_content_truncated")
		return false
	}
	if event.Type == "" && len(eventTypes) > 0 {
		event.Type = strings.TrimSpace(eventTypes[0])
	}
	if strings.HasPrefix(event.Type, "content_block_") || strings.HasPrefix(event.Type, "message_") || event.Type == "message" || event.Type == "error" {
		var delta struct {
			Type       string `json:"type"`
			Text       string `json:"text"`
			Thinking   string `json:"thinking"`
			StopReason string `json:"stop_reason"`
		}
		if len(event.Delta) > 0 && json.Unmarshal(event.Delta, &delta) != nil {
			Stage(ctx, "typed_content_truncated")
			return false
		}
		start, change := event.Type == "content_block_start", event.Type == "content_block_delta"
		reasoning := (start && event.ContentBlock.Type == "thinking") ||
			(change && delta.Type == "thinking_delta" && delta.Thinking != "")
		textDelta := change && delta.Type == "text_delta" && delta.Text != ""
		visible := textDelta || (start && event.ContentBlock.Type == "text" && event.ContentBlock.Text != "")
		nonText := (start && event.ContentBlock.Type != "text" && event.ContentBlock.Type != "thinking" && event.ContentBlock.Type != "redacted_thinking") ||
			(change && delta.Type != "text_delta" && delta.Type != "thinking_delta" && delta.Type != "signature_delta")
		terminal := ""
		switch event.Type {
		case "message":
			for _, block := range event.Content {
				reasoning = reasoning || (block.Type == "thinking" && block.Thinking != "")
				visible = visible || (block.Type == "text" && block.Text != "")
				nonText = nonText || (block.Type != "text" && block.Type != "thinking" && block.Type != "redacted_thinking")
			}
			terminal = messagesStopTerminal(event.StopReason)
		case "message_delta":
			if delta.StopReason != "" && messagesStopTerminal(delta.StopReason) != "completed" {
				terminal = "incomplete"
			}
		case "message_stop":
			terminal = "completed"
		case "error":
			terminal = "failed"
		}
		protocol := "messages"
		if event.Type == "error" {
			protocol = ""
		}
		var cache *CacheUsage
		var output *OutputUsage
		if event.Type == "message_start" || event.Type == "message_delta" || event.Type == "message" {
			cache = readMessagesCacheUsage(data, event.Type)
			output = readProtocolOutputUsage(data, "messages", event.Type)
			if output != nil {
				output.Final = (event.Type == "message_delta" && delta.StopReason != "") || event.Type == "message"
			}
		}
		recordContent(ctx, protocol, reasoning, visible, textDelta, nonText, terminal, cache, output)
		return true
	}
	if !strings.HasPrefix(event.Type, "response.") {
		return true // Opaque metadata and pings have no typed delta contract.
	}
	var delta string
	if len(event.Delta) > 0 && json.Unmarshal(event.Delta, &delta) != nil {
		Stage(ctx, "typed_content_truncated")
		return false
	}
	reasoning := false
	switch event.Type {
	case "response.output_item.added", "response.output_item.done":
		reasoning = event.Item.Type == "reasoning"
	case "response.reasoning_text.delta", "response.reasoning_summary_text.delta":
		reasoning = delta != ""
	case "response.reasoning_text.done", "response.reasoning_summary_text.done":
		reasoning = event.Text != ""
	case "response.reasoning_summary_part.added", "response.reasoning_summary_part.done":
		reasoning = true
	}
	textDelta := event.Type == "response.output_text.delta" && delta != ""
	nonTextOutput := ((event.Type == "response.output_item.added" || event.Type == "response.output_item.done") &&
		event.Item.Type != "message" && event.Item.Type != "reasoning") ||
		(strings.HasPrefix(event.Type, "response.") && strings.HasSuffix(event.Type, ".delta") &&
			event.Type != "response.output_text.delta" && event.Type != "response.reasoning_text.delta" && event.Type != "response.reasoning_summary_text.delta")
	visibleText := textDelta || (event.Type == "response.output_text.done" && event.Text != "")
	if (event.Type == "response.output_item.added" || event.Type == "response.output_item.done") && event.Item.Type == "message" {
		visibleText = event.Item.visibleText()
	}
	terminal := ""
	switch event.Type {
	case "response.completed", "response.done":
		terminal = "completed"
		for _, item := range event.Response.Output {
			reasoning = reasoning || item.Type == "reasoning"
			visibleText = visibleText || item.visibleText()
		}
	case "response.failed":
		terminal = "failed"
	case "response.incomplete":
		terminal = "incomplete"
	}
	var cache *CacheUsage
	var output *OutputUsage
	if terminal != "" {
		cache, output = readTerminalUsage(data)
		if terminal == "completed" && cache != nil && output != nil && output.ContentStatus == "invalid_terminal" {
			cache.Status = "invalid_terminal"
		}
	}
	recordContent(ctx, "responses", reasoning, visibleText, textDelta, nonTextOutput, terminal, cache, output)
	return true
}

func messagesStopTerminal(reason string) string {
	switch reason {
	case "end_turn", "stop_sequence", "tool_use":
		return "completed"
	default:
		return "incomplete"
	}
}

// All protocols share the same bounded physical-attempt aggregate. Legacy
// first_semantic/first_visible and billing usage remain with their consumers.
func recordContent(ctx context.Context, protocol string, reasoning, visibleText, textDelta, nonTextOutput bool, terminal string, cache *CacheUsage, output *OutputUsage) {
	c := From(ctx)
	if c == nil {
		return
	}
	tr, _ := ctx.Value(attemptKey{}).(*Trace)
	if tr == nil || tr.c != c || (!reasoning && !visibleText && !nonTextOutput && terminal == "" && cache == nil && output == nil) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.finished {
		return
	}
	if protocol == "" {
		stream := c.data.Attempts[tr.index].TextStream
		if stream != nil {
			protocol = stream.Protocol
			if protocol == "" {
				protocol = "responses"
			}
		}
	}
	if stream := c.data.Attempts[tr.index].TextStream; stream != nil && stream.Terminal != "" {
		// Gemini and Chat may send trailing usage, but further output or
		// an error contradicts the earlier terminal and is not a healthy sample.
		if (protocol != "responses" || c.data.Attempts[tr.index].Kind == "ws_turn") &&
			(reasoning || visibleText || nonTextOutput || terminal == "failed" || terminal == "incomplete" ||
				(protocol == "messages" && cache != nil) || (protocol != "" && stream.Protocol != "" && protocol != stream.Protocol)) {
			stream.Invalid = true
		}
		if stream.Protocol == protocol && !stream.Invalid &&
			((protocol == "gemini" && stream.Terminal == "completed") || protocol == "chat_completions") {
			updateProtocolCache(&c.data.Attempts[tr.index], cache)
		}
		if stream.Protocol == protocol && protocol != "responses" {
			updateProtocolOutput(&c.data.Attempts[tr.index], output, true)
		}
		return
	}
	now := c.offset(c.now())
	if a := &c.data.Attempts[tr.index]; a.Kind == "http" || a.Kind == "ws_turn" {
		if protocol == "responses" && terminal != "" {
			a.CacheUsage = cache
			a.OutputUsage = output
		} else if protocol == "messages" || protocol == "gemini" || protocol == "chat_completions" {
			updateProtocolCache(a, cache)
			updateProtocolOutput(a, output, terminal != "")
		}
	}
	for index := tr.index; index >= 0; {
		a := &c.data.Attempts[index]
		if (protocol != "responses" || a.Kind == "ws_turn") && terminal != "" {
			a.Terminal = terminal
			a.Events["terminal"] = now
		}
		if reasoning {
			if _, exists := a.Events["first_reasoning"]; !exists {
				a.Events["first_reasoning"] = now
			}
		}
		if visibleText {
			if _, exists := a.Events["first_visible_text"]; !exists {
				a.Events["first_visible_text"] = now
			}
		}
		// Parents retain first-event diagnostics, but never a second copy of
		// physical content counts. Each parser invokes Content once per event.
		if (a.Kind == "http" || a.Kind == "ws_turn") && (textDelta || nonTextOutput || terminal != "" || protocol == "messages" || protocol == "gemini" || protocol == "chat_completions") {
			if a.TextStream == nil {
				a.TextStream = &TextStreamTiming{Protocol: protocol}
			}
			stream := a.TextStream
			if stream.Protocol != "" && stream.Protocol != protocol {
				stream.Invalid = true
			}
			if stream.Terminal == "" {
				stream.NonTextOutput = stream.NonTextOutput || nonTextOutput
				if textDelta && !stream.Invalid {
					switch {
					case !finite(now) || now < a.StartMS || (stream.Chunks > 0 && now < stream.LastMS):
						stream.Invalid = true
					case stream.Chunks >= maxTextStreamChunks:
						stream.Truncated = true
					default:
						if stream.Chunks == 0 {
							stream.FirstMS = now
						} else {
							stream.MaxGapMS = math.Max(stream.MaxGapMS, now-stream.LastMS)
						}
						stream.LastMS = now
						stream.Chunks++
					}
				}
				stream.Terminal = terminal
				if terminal != "" {
					stream.TerminalMS = now
				}
			}
		}
		index = a.Parent - 1
	}
	if (protocol != "responses" || c.data.Attempts[tr.index].Kind == "ws_turn") && terminal != "" {
		c.data.Terminal = terminal
		c.event("terminal", c.now())
	}
}

// HTTP success belongs to a physical request. WS success belongs to a finished
// generation with confirmed delivery, never the 101 handshake or a fake 200.
func contentAttemptSucceeded(s Snapshot, a Attempt) bool {
	if a.Terminal != "completed" || a.Error != "" || s.Canceled || s.ClientDisconnect || s.DownstreamError ||
		(s.Terminal != "" && s.Terminal != "completed") || (s.Outcome != "" && s.Outcome != "success") {
		return false
	}
	switch a.Kind {
	case "http":
		if s.TTFTMode == WSHTTPBridgeMode {
			return s.Status == 0 && a.Status >= 200 && a.Status < 300 && s.Terminal == "completed" && s.Outcome == "success"
		}
		return s.TTFTMode != "ws_turn" && a.Status >= 200 && a.Status < 300 && s.Status >= 200 && s.Status < 300
	case "ws_turn":
		return s.TTFTMode == "ws_turn" && a.Status == 0 && s.Status == 0 && s.Outcome == "success" && s.Terminal == "completed"
	default:
		return false
	}
}

// TextStreamObservation is parser-side diagnostic evidence. A partial maximum
// is only a lower bound; it is never used as a healthy scheduling sample.
type TextStreamObservation struct {
	Chunks     *int     `json:"chunks"`
	GapSamples *int     `json:"gap_samples"`
	SpanMS     *float64 `json:"span_ms"`
	MaxGapMS   *float64 `json:"max_gap_ms"`
	TailWaitMS *float64 `json:"tail_wait_ms"`
	Status     string   `json:"status"`
	Source     string   `json:"source"`
	Scope      string   `json:"scope"`
}

type SocketEvidence struct {
	MinRTTMS        *float64 `json:"min_rtt_ms"`
	Retransmissions *uint64  `json:"retransmissions"`
	Status          string   `json:"status"`
	Source          string   `json:"source"`
	Scope           string   `json:"scope"`
}
type ContentObservation struct {
	SSEEventFirstMS              *float64              `json:"sse_event_first_ms"`
	SemanticFirstMS              *float64              `json:"semantic_first_ms"`
	OutputRate                   OutputRateObservation `json:"output_rate"`
	Cache                        CacheObservation      `json:"cache"`
	TextStream                   TextStreamObservation `json:"text_stream"`
	ReasoningFirstMS             *float64              `json:"reasoning_first_ms"`
	VisibleTextFirstMS           *float64              `json:"visible_text_first_ms"`
	ResponseByteFirstMS          *float64              `json:"response_byte_first_ms"`
	Status                       string                `json:"status"`
	Source                       string                `json:"source"`
	Scope                        string                `json:"scope"`
	ReasoningStreamingCapability string                `json:"reasoning_streaming_capability"`
	CapabilitySource             string                `json:"capability_source"`
	ClientSocket                 SocketEvidence        `json:"client_socket"`
	UpstreamSocket               SocketEvidence        `json:"upstream_socket"`
}

func UnknownContentObservation() ContentObservation {
	return ContentObservation{Status: "not_collected", Source: "none", Scope: "final_physical_http_attempt_offsets_from_application_entry", ReasoningStreamingCapability: "unknown", CapabilitySource: "none",
		OutputRate:     unknownOutputRate(),
		Cache:          unknownCacheObservation(),
		TextStream:     TextStreamObservation{Status: "not_collected", Source: "none", Scope: "final_physical_http_responses_text_deltas_at_parser"},
		ClientSocket:   SocketEvidence{Status: "not_collected_or_reverse_proxy_obscured", Source: "none", Scope: "client_to_server; application_direct_peer_may_be_reverse_proxy"},
		UpstreamSocket: SocketEvidence{Status: "not_collected", Source: "none", Scope: "server_to_upstream"}}
}
func DeriveContentObservation(s Snapshot) ContentObservation {
	out := UnknownContentObservation()
	if s.Truncated || len(s.Attempts) == 0 {
		return out
	}
	a, ok := finalContentAttempt(s)
	if !ok {
		return out
	}
	wsTurn := a.Kind == "ws_turn" && s.TTFTMode == "ws_turn"
	plugin := a.Kind == "egress" && a.Route.Mode == "plugin" && a.Route.Upstream == "plugin"
	websocket := a.Kind == "egress" && a.Route.Upstream == "websocket"
	if a.Kind != "http" && !plugin && !websocket && !wsTurn {
		return out
	}
	out.Status = "partial"
	out.Source = "httptrace_and_typed_sse"
	if wsTurn {
		out.Source = "typed_responses_ws"
		out.Scope = "physical_websocket_turn_offsets_from_generation_start"
		out.TextStream.Source = "typed_responses_ws"
		out.TextStream.Scope = "physical_websocket_turn_text_deltas_at_parser"
	}
	out.Cache = deriveCacheObservation(s, a, contentAttemptSucceeded(s, a))
	if plugin {
		out.Source = "host_plugin_body_parser"
		out.Scope = "final_plugin_egress_attempt_offsets_from_application_entry"
		out.UpstreamSocket.Status = "plugin_transport_not_observed"
	} else if websocket {
		out.Source = "native_websocket_events"
		out.Scope = "final_websocket_egress_attempt_offsets_from_application_entry"
		out.UpstreamSocket.Status = "websocket_transport_not_observed"
	} else if a.ProxyID > 0 {
		out.UpstreamSocket.Status = "proxy_obscured"
		out.UpstreamSocket.Scope = "server_to_configured_proxy; upstream_origin_socket_not_observed"
	}
	_, incompleteCapture := a.Events["typed_content_truncated"]
	// A failed capture can precede the first typed event. In that case the
	// actual HTTP endpoint identifies Messages without borrowing other attempts.
	if (a.TextStream != nil && a.TextStream.Protocol == "messages") ||
		(incompleteCapture && a.Route.Endpoint == "messages") {
		out.TextStream.Source = "typed_messages_sse"
		out.TextStream.Scope = "final_physical_http_messages_text_deltas_at_parser"
	}
	if _, gemini := a.Events["typed_gemini_content"]; gemini ||
		(a.TextStream != nil && a.TextStream.Protocol == "gemini") ||
		(incompleteCapture && strings.HasPrefix(a.Route.Endpoint, "gemini_")) {
		out.Source = "httptrace_and_typed_gemini"
		out.TextStream.Source = "typed_gemini_content"
		out.TextStream.Scope = "final_physical_http_gemini_primary_text_chunks_at_parser"
	}
	if _, chat := a.Events["typed_chat_completions_content"]; chat || (a.TextStream != nil && a.TextStream.Protocol == "chat_completions") {
		out.Source = "httptrace_and_typed_chat_completions"
		out.TextStream.Source = "typed_chat_completions_sse"
		out.TextStream.Scope = "final_physical_http_chat_completions_primary_text_deltas_at_parser"
	}
	if incompleteCapture {
		out.TextStream.Status = "incomplete_capture"
		if out.TextStream.Source == "none" {
			out.TextStream.Source = "typed_responses_sse"
		}
	}
	read := func(key string) *float64 {
		if key != "first_byte" && incompleteCapture {
			return nil
		}
		v, ok := a.Events[key]
		if a.EndMS == nil || !finite(*a.EndMS) {
			return nil
		}
		upper := *a.EndMS
		if !websocket && key != "first_byte" && finite(s.TotalMS) && s.TotalMS > upper {
			upper = s.TotalMS
		}
		if !ok || !finite(v) || !finite(a.StartMS) || a.StartMS < 0 || v < a.StartMS || v > upper {
			return nil
		}
		return &v
	}
	out.ReasoningFirstMS = read("first_reasoning")
	out.VisibleTextFirstMS = read("first_visible_text")
	out.SSEEventFirstMS = read("first_sse_event_flush")
	out.SemanticFirstMS = read("first_semantic")
	if !plugin && !websocket {
		out.ResponseByteFirstMS = read("first_byte")
	}
	upper := s.TotalMS
	if a.EndMS != nil && finite(*a.EndMS) {
		upper = math.Max(upper, *a.EndMS)
	}
	out.TextStream = deriveTextStream(a, out.TextStream, upper, contentAttemptSucceeded(s, a))
	if out.ReasoningFirstMS != nil || out.VisibleTextFirstMS != nil || out.ResponseByteFirstMS != nil || out.SSEEventFirstMS != nil || out.SemanticFirstMS != nil {
		out.Status = "observed"
	}
	out.OutputRate = deriveOutputRate(a, out.TextStream, contentAttemptSucceeded(s, a) && s.Terminal == "completed")
	return out
}

// deriveTextStream reuses the bounded parser aggregate for final-delivery and
// per-generation observations. The caller owns the time boundary and success
// contract; partial maxima stay diagnostic lower bounds.
func deriveTextStream(a Attempt, out TextStreamObservation, upper float64, succeeded bool) TextStreamObservation {
	if _, lost := a.Events["typed_content_truncated"]; lost {
		out.Status = "incomplete_capture"
		return out
	}
	if stream := a.TextStream; stream != nil && stream.Chunks > 0 {
		if out.Source == "none" {
			out.Source = "typed_responses_sse"
		}
		out.Status = "invalid_boundary"
		span := stream.LastMS - stream.FirstMS
		terminalValid := stream.Terminal == "" && stream.TerminalMS == 0
		if stream.Terminal == "completed" || stream.Terminal == "failed" || stream.Terminal == "incomplete" {
			terminalValid = finite(stream.TerminalMS) && stream.TerminalMS >= stream.LastMS && stream.TerminalMS <= upper
		}
		if !stream.Invalid && stream.Chunks <= maxTextStreamChunks && a.EndMS != nil && finite(*a.EndMS) &&
			finite(upper) && finite(a.StartMS) && a.StartMS >= 0 && *a.EndMS >= a.StartMS &&
			finite(stream.FirstMS) && stream.FirstMS >= a.StartMS &&
			finite(stream.LastMS) && stream.LastMS >= stream.FirstMS && stream.LastMS <= upper &&
			finite(stream.MaxGapMS) && stream.MaxGapMS >= 0 && stream.MaxGapMS <= span && terminalValid &&
			((stream.Chunks == 1 && span == 0 && stream.MaxGapMS == 0) ||
				(stream.Chunks > 1 && stream.MaxGapMS+1e-9 >= span/float64(stream.Chunks-1))) {
			chunks, gaps, maxGap := stream.Chunks, stream.Chunks-1, stream.MaxGapMS
			out.Chunks, out.GapSamples = &chunks, &gaps
			if gaps > 0 {
				out.SpanMS, out.MaxGapMS = &span, &maxGap
			}
			if stream.Terminal != "" && !stream.Truncated {
				tail := stream.TerminalMS - stream.LastMS
				out.TailWaitMS = &tail
			}
			out.Status = "partial"
			if !stream.Truncated && stream.Terminal == "completed" && succeeded {
				out.Status = "observed"
			}
		}
	}
	return out
}

// New snapshots identify the logical response owner explicitly. Physical HTTP
// retries are children of that owner; a native WS handshake is not the response.
// Historical snapshots keep their original last-attempt projection.
func finalContentAttempt(s Snapshot) (Attempt, bool) {
	if s.FinalResponseAttempt == 0 {
		return s.Attempts[len(s.Attempts)-1], true
	}
	root := s.FinalResponseAttempt - 1
	if root < 0 || root >= len(s.Attempts) || s.Attempts[root].Number != s.FinalResponseAttempt || s.Attempts[root].Parent != 0 {
		return Attempt{}, false
	}
	a := s.Attempts[root]
	if a.Route.Upstream == "websocket" || (a.Route.Upstream == "plugin" && a.Route.Mode == "plugin") {
		return a, true
	}
	for i := len(s.Attempts) - 1; i > root; i-- {
		if s.Attempts[i].Kind != "http" {
			continue
		}
		for parent := s.Attempts[i].Parent; parent > 0; {
			if parent == s.FinalResponseAttempt {
				return s.Attempts[i], true
			}
			index := parent - 1
			// Parents must precede children. Malformed historical JSON cannot
			// create a cycle or borrow a different attempt's content evidence.
			if index < 0 || index >= i || index >= len(s.Attempts) || s.Attempts[index].Parent >= parent {
				break
			}
			parent = s.Attempts[index].Parent
		}
	}
	return a, true
}

func NormalizeObservationEffort(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if len(value) > 32 {
		return ""
	}
	return value
}
