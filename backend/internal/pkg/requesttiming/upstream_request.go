package requesttiming

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/Wei-Shaw/sub2api/internal/util/transportdiag"
	"github.com/tidwall/gjson"
)

// UpstreamRequestObservation describes the request actually read by the final
// transport, not a response model, billing alias or mutable account setting.
// It is metadata only: it attests neither model quality nor supplier grouping.
type UpstreamRequestObservation struct {
	Version              int    `json:"version"`
	Status               string `json:"status"`
	Source               string `json:"source"`
	Protocol             string `json:"protocol,omitempty"`
	Model                string `json:"model,omitempty"`
	ServiceTier          string `json:"service_tier,omitempty"`
	ReasoningEffort      string `json:"reasoning_effort,omitempty"`
	ReasoningSummary     string `json:"reasoning_summary,omitempty"`
	EncryptedContent     string `json:"encrypted_content,omitempty"`
	TextVerbosity        string `json:"text_verbosity,omitempty"`
	Capability           string `json:"capability,omitempty"`
	Speed                string `json:"speed,omitempty"`
	ThinkingMode         string `json:"thinking_mode,omitempty"`
	ThinkingBudgetTokens int64  `json:"thinking_budget_tokens,omitempty"`
	ThinkingLevel        string `json:"thinking_level,omitempty"`
	IncludeThoughts      string `json:"include_thoughts,omitempty"`
	Stream               bool   `json:"stream"`
}

const maxUpstreamRequestScopeBytes = 1024 * 1024

// ObserveUpstreamRequest does not pre-read, replay or replace request bytes.
// Only a complete bounded body consumed by the transport can supply metadata.
// The transient body buffer is discarded at EOF/Close and never serialized.
func ObserveUpstreamRequest(req *http.Request) *http.Request {
	if req == nil {
		return req
	}
	tr, _ := req.Context().Value(attemptKey{}).(*Trace)
	if tr == nil {
		return req
	}
	physical := false
	tr.update(func(a *Attempt) {
		physical = a.Kind == "http"
		if a.UpstreamRequest != nil {
			a.UpstreamRequest = &UpstreamRequestObservation{Version: 1, Status: "changed_request", Source: "http_transport_body"}
		}
	})
	if !physical || req.URL == nil || req.Method != http.MethodPost || req.Body == nil || req.ContentLength > maxUpstreamRequestScopeBytes || req.Header.Get("Content-Encoding") != "" {
		return req
	}
	protocol := transportdiag.HTTPRoute(req).Endpoint
	gemini := protocol == "gemini_generate_content" || protocol == "gemini_stream_generate_content"
	if protocol != "responses" && protocol != "responses_compact" && protocol != "chat_completions" && protocol != "messages" && !gemini {
		return req
	}
	model, envelope := "", false
	if gemini {
		prefix, _, _ := strings.Cut(req.URL.Path, ":")
		envelope = strings.HasSuffix(prefix, "/v1internal")
		if !envelope {
			index := strings.LastIndex(prefix, "/models/")
			if index < 0 || !geminiScopeModel(prefix[index+len("/models/"):]) {
				return req
			}
			model = strings.Clone(prefix[index+len("/models/"):])
		}
	}
	clone := new(http.Request)
	*clone = *req
	clone.Body = &upstreamRequestBody{ReadCloser: req.Body, ctx: req.Context(), protocol: protocol, expected: req.ContentLength, geminiModel: model, geminiEnvelope: envelope}
	return clone
}

type upstreamRequestBody struct {
	io.ReadCloser
	mu             sync.Mutex
	ctx            context.Context
	protocol       string
	expected       int64
	data           []byte
	done           bool
	readErr        bool
	geminiModel    string
	geminiEnvelope bool
}

func (b *upstreamRequestBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done {
		return n, err
	}
	if n > maxUpstreamRequestScopeBytes-len(b.data) {
		b.done, b.data = true, nil
		return n, err
	}
	b.data = append(b.data, p[:n]...)
	b.readErr = b.readErr || err != nil && err != io.EOF
	if err == io.EOF || b.expected > 0 && int64(len(b.data)) == b.expected {
		b.finish()
	}
	return n, err
}

func (b *upstreamRequestBody) finish() {
	if !b.done && !b.readErr && (b.expected <= 0 || int64(len(b.data)) == b.expected) {
		if b.protocol == "gemini_generate_content" || b.protocol == "gemini_stream_generate_content" {
			recordUpstreamRequest(b.ctx, parseGeminiUpstreamRequest(b.protocol, b.geminiModel, b.geminiEnvelope, b.data))
		} else {
			recordUpstreamRequest(b.ctx, ParseUpstreamRequestMetadata(b.protocol, b.data, false))
		}
	}
	b.done, b.data = true, nil
}

func (b *upstreamRequestBody) Close() error {
	// Do not hold the observation mutex while closing the transport body: Close
	// must remain able to unblock a concurrent Read.
	err := b.ReadCloser.Close()
	b.mu.Lock()
	b.done, b.data = true, nil
	b.mu.Unlock()
	return err
}

func requestScopeFields(raw gjson.Result, identicalDuplicates bool) (map[string]gjson.Result, bool) {
	if !raw.IsObject() {
		return nil, false
	}
	fields, valid := make(map[string]gjson.Result), true
	raw.ForEach(func(k, v gjson.Result) bool {
		if previous, exists := fields[k.Str]; exists && (!identicalDuplicates || previous.Raw != v.Raw) {
			valid = false
			return false
		}
		fields[k.Str] = v
		return true
	})
	return fields, valid
}

func requestScopeOption(value gjson.Result, allowed ...string) (string, bool) {
	if !value.Exists() {
		return "unspecified", true
	}
	if value.Type == gjson.String {
		for _, option := range allowed {
			if value.Str == option {
				return option, true
			}
		}
	}
	return "", false
}

// Keep only a model identifier, never a Vertex project/location resource path.
func geminiScopeModel(model string) bool {
	if model == "" || len(model) > 200 {
		return false
	}
	for _, r := range model {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_' && r != '.' {
			return false
		}
	}
	return model != "." && model != ".."
}

func parseGeminiUpstreamRequest(protocol, model string, envelope bool, payload []byte) *UpstreamRequestObservation {
	if len(payload) > maxUpstreamRequestScopeBytes || !gjson.ValidBytes(payload) {
		return nil
	}
	fields, valid := requestScopeFields(gjson.ParseBytes(payload), false)
	if !valid {
		return nil
	}
	source := "http_transport_url_body"
	if envelope {
		if fields["model"].Type != gjson.String || !geminiScopeModel(fields["model"].Str) || fields["generationConfig"].Exists() || fields["stream"].Exists() {
			return nil
		}
		model, source = strings.Clone(fields["model"].Str), "http_transport_body"
		fields, valid = requestScopeFields(fields["request"], false)
		if !valid {
			return nil
		}
	}
	for _, key := range []string{"model", "request", "stream", "thinking", "thinkingConfig", "reasoning", "reasoning_effort", "service_tier", "speed", "output_config"} {
		if fields[key].Exists() {
			return nil
		}
	}
	out := &UpstreamRequestObservation{Version: 1, Status: "observed", Source: source, Protocol: protocol, Model: model,
		ServiceTier: "unspecified", ReasoningEffort: "unspecified", ThinkingMode: "unspecified", IncludeThoughts: "unspecified", Stream: protocol == "gemini_stream_generate_content"}
	if config := fields["generationConfig"]; config.Exists() {
		values, ok := requestScopeFields(config, false)
		if !ok {
			return nil
		}
		if thinking := values["thinkingConfig"]; thinking.Exists() {
			options, ok := requestScopeFields(thinking, false)
			if !ok {
				return nil
			}
			for key := range options {
				if key != "thinkingBudget" && key != "thinkingLevel" && key != "includeThoughts" {
					return nil
				}
			}
			if thoughts := options["includeThoughts"]; thoughts.Exists() {
				if thoughts.Type != gjson.True && thoughts.Type != gjson.False {
					return nil
				}
				out.IncludeThoughts = "disabled"
				if thoughts.Bool() {
					out.IncludeThoughts = "enabled"
				}
			}
			budget, level := options["thinkingBudget"], options["thinkingLevel"]
			if budget.Exists() && level.Exists() {
				return nil
			}
			if budget.Exists() {
				n, err := strconv.ParseInt(budget.Raw, 10, 64)
				if budget.Type != gjson.Number || err != nil || n < -1 || n > 1<<53-1 {
					return nil
				}
				switch n {
				case -1:
					out.ThinkingMode = "budget_dynamic"
				case 0:
					out.ThinkingMode = "budget_zero"
				default:
					out.ThinkingMode, out.ThinkingBudgetTokens = "budget_fixed", n
				}
			} else if level.Exists() {
				out.ThinkingLevel, valid = requestScopeOption(level, "minimal", "low", "medium", "high", "MINIMAL", "LOW", "MEDIUM", "HIGH")
				if !valid {
					return nil
				}
				out.ThinkingMode = "level"
			}
		}
	}
	return out
}

// ParseUpstreamRequestMetadata is the shared, side-effect-free wire decoder.
// Only transport EOF/frame collection establishes provenance; parsing a local
// comparison template is never evidence that a request was sent.
func ParseUpstreamRequestMetadata(protocol string, payload []byte, ws bool) *UpstreamRequestObservation {
	if len(payload) > maxUpstreamRequestScopeBytes || !gjson.ValidBytes(payload) {
		return nil
	}
	fields, valid := requestScopeFields(gjson.ParseBytes(payload), false)
	model := fields["model"]
	if !valid || model.Type != gjson.String || len(model.Str) == 0 || len(model.Str) > 200 {
		return nil
	}
	for _, r := range model.Str {
		if r <= ' ' || r > '~' {
			return nil
		}
	}
	out := &UpstreamRequestObservation{Version: 1, Status: "observed", Source: "http_transport_body", Protocol: protocol, Model: strings.Clone(model.Str), Stream: ws}
	if ws {
		if fields["type"].Type != gjson.String || fields["type"].Str != "response.create" {
			return nil
		}
		out.Source = "websocket_generation_payload"
	}
	if stream := fields["stream"]; stream.Exists() {
		if stream.Type != gjson.True && stream.Type != gjson.False {
			return nil
		}
		out.Stream = stream.Bool()
	}
	if protocol == "messages" {
		if ws || fields["reasoning"].Exists() || fields["reasoning_effort"].Exists() {
			return nil
		}
		out.ServiceTier, valid = requestScopeOption(fields["service_tier"], "auto", "standard_only")
		if !valid {
			return nil
		}
		out.Speed, valid = requestScopeOption(fields["speed"], "standard", "fast")
		if !valid {
			return nil
		}
		out.ThinkingMode = "unspecified"
		if thinking := fields["thinking"]; thinking.Exists() {
			values, ok := requestScopeFields(thinking, false)
			if !ok {
				return nil
			}
			out.ThinkingMode, ok = requestScopeOption(values["type"], "enabled", "disabled", "adaptive")
			if !ok || out.ThinkingMode == "unspecified" {
				return nil
			}
			budget := values["budget_tokens"]
			if out.ThinkingMode == "enabled" {
				n, err := strconv.ParseInt(budget.Raw, 10, 64)
				if budget.Type != gjson.Number || err != nil || n <= 0 || n > 1<<53-1 {
					return nil
				}
				out.ThinkingBudgetTokens = n
			} else if budget.Exists() {
				return nil
			}
		}
		effort := gjson.Result{}
		if config := fields["output_config"]; config.Exists() {
			values, ok := requestScopeFields(config, false)
			if !ok {
				return nil
			}
			effort = values["effort"]
		}
		out.ReasoningEffort, valid = requestScopeOption(effort, "low", "medium", "high", "max")
		if !valid {
			return nil
		}
		return out
	}
	out.ServiceTier, valid = requestScopeOption(fields["service_tier"], "auto", "default", "priority", "flex", "scale")
	if !valid {
		return nil
	}
	effort := fields["reasoning_effort"]
	if protocol != "chat_completions" {
		if effort.Exists() {
			return nil
		}
		if reasoning := fields["reasoning"]; reasoning.Exists() {
			values, ok := requestScopeFields(reasoning, false)
			if !ok {
				return nil
			}
			for key := range values {
				if key != "effort" && key != "summary" {
					return nil
				}
			}
			out.ReasoningSummary, valid = requestScopeOption(values["summary"], "none", "auto", "concise", "detailed")
			if !valid {
				return nil
			}
			effort = values["effort"]
		}
		// V1 omitted output options; V2 omitted input/tool categories. Keep
		// historical omissions distinct instead of inferring text or defaults.
		out.Version, out.EncryptedContent = 3, "not_requested"
		out.Capability, valid = ResponsesRequestCapability(fields)
		if !valid {
			out.Capability = "unconfirmed"
		}
		if out.ReasoningSummary == "" {
			out.ReasoningSummary = "unspecified"
		}
		if include := fields["include"]; include.Exists() {
			if !include.IsArray() {
				return nil
			}
			for _, option := range include.Array() {
				if option.Type != gjson.String || option.Str != "reasoning.encrypted_content" || out.EncryptedContent == "requested" {
					return nil
				}
				out.EncryptedContent = "requested"
			}
		}
		out.TextVerbosity = "unspecified"
		if text := fields["text"]; text.Exists() {
			values, ok := requestScopeFields(text, false)
			if !ok || len(values) > 1 || len(values) == 1 && !values["verbosity"].Exists() {
				return nil
			}
			out.TextVerbosity, valid = requestScopeOption(values["verbosity"], "low", "medium", "high")
			if !valid {
				return nil
			}
		}
	} else if fields["reasoning"].Exists() {
		return nil
	}
	out.ReasoningEffort, valid = requestScopeOption(effort, "none", "minimal", "low", "medium", "high", "xhigh", "max")
	if !valid {
		return nil
	}
	return out
}

// PlainTextContent validates content without treating tool or media data as text.
func PlainTextContent(value gjson.Result, messages bool) bool {
	if value.Type == gjson.String {
		return true
	}
	if !value.IsArray() {
		return false
	}
	valid := true
	value.ForEach(func(_, item gjson.Result) bool {
		fields, ok := requestScopeFields(item, true)
		if !ok || fields["text"].Type != gjson.String {
			valid = false
			return false
		}
		if cache, exists := fields["cache_control"]; exists && messages {
			options, ok := requestScopeFields(cache, true)
			if !ok || len(options) != 1 || options["type"].Type != gjson.String || options["type"].String() != "ephemeral" {
				valid = false
				return false
			}
			delete(fields, "cache_control")
		}
		if len(fields) != 2 || messages && fields["type"].String() != "text" {
			valid = false
			return false
		}
		switch fields["type"].String() {
		case "text", "input_text", "output_text":
		default:
			valid = false
		}
		return valid
	})
	return valid
}

// PlainTextInput validates native text-only input for existing protocol callers.
func PlainTextInput(value gjson.Result, protocol string) bool {
	_, valid := requestInput(value, protocol, false)
	return valid
}

func requestInput(value gjson.Result, protocol string, functions bool) (bool, bool) {
	if !value.Exists() {
		return false, protocol != "messages_http"
	}
	if protocol == "responses_http" && value.Type == gjson.String {
		return false, true
	}
	if !value.IsArray() {
		return false, false
	}
	valid, hasFunction := true, false
	value.ForEach(func(_, item gjson.Result) bool {
		fields, ok := requestScopeFields(item, true)
		if ok && functions && protocol == "responses_http" && (fields["type"].String() == "function_call" || fields["type"].String() == "function_call_output") {
			for name := range fields {
				if name != "type" && name != "call_id" && name != "id" && name != "status" &&
					(fields["type"].String() != "function_call" || name != "name" && name != "arguments") &&
					(fields["type"].String() != "function_call_output" || name != "output") {
					valid = false
				}
			}
			valid = valid && fields["call_id"].Type == gjson.String && fields["call_id"].String() != ""
			if id := fields["id"]; id.Exists() && (id.Type != gjson.String || id.String() == "") {
				valid = false
			}
			if status := fields["status"]; status.Exists() && (status.Type != gjson.String || status.String() != "completed") {
				valid = false
			}
			if fields["type"].String() == "function_call" {
				valid = valid && requestFunctionName(fields["name"]) && fields["arguments"].Type == gjson.String &&
					gjson.Valid(fields["arguments"].String()) && gjson.Parse(fields["arguments"].String()).IsObject()
			} else {
				valid = valid && fields["output"].Type == gjson.String
			}
			hasFunction = true
			return valid
		}
		if !ok || !PlainTextContent(fields["content"], protocol == "messages_http") {
			valid = false
			return false
		}
		for name := range fields {
			if name != "role" && name != "content" && name != "type" {
				valid = false
				return false
			}
		}
		if kind := fields["type"]; kind.Exists() && (protocol != "responses_http" || kind.Type != gjson.String || kind.String() != "message") {
			valid = false
			return false
		}
		switch fields["role"].String() {
		case "system", "developer":
			valid = protocol != "messages_http"
		case "user", "assistant":
		default:
			valid = false
		}
		return valid
	})
	return hasFunction, valid
}

func requestFunctionName(value gjson.Result) bool {
	if value.Type != gjson.String || len(value.String()) == 0 || len(value.String()) > 64 {
		return false
	}
	for _, r := range value.String() {
		if r != '_' && r != '-' && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

// Classify only client-executed function definitions. Server-side tools have
// different charge units and cannot inherit the token-only price envelope.
func requestFunctionTools(value gjson.Result) (map[string]bool, bool) {
	if !value.Exists() {
		return nil, true
	}
	if !value.IsArray() || len(value.Array()) > 128 {
		return nil, false
	}
	names := make(map[string]bool)
	for _, item := range value.Array() {
		fields, valid := requestScopeFields(item, true)
		if !valid || fields["type"].String() != "function" || !requestFunctionName(fields["name"]) || names[fields["name"].String()] {
			return nil, false
		}
		for name, field := range fields {
			switch name {
			case "type", "name":
			case "description":
				valid = valid && field.Type == gjson.String
			case "parameters":
				valid = valid && field.IsObject()
			case "strict":
				valid = valid && (field.Type == gjson.True || field.Type == gjson.False || field.Type == gjson.Null)
			default:
				valid = false
			}
		}
		if !valid {
			return nil, false
		}
		names[fields["name"].String()] = true
	}
	return names, true
}

// ResponsesRequestCapability classifies only visible input and tool structures.
// It records no names, schemas, arguments or content and grants no authority.
// A stored continuation hides its input scope and remains unconfirmed.
func ResponsesRequestCapability(fields map[string]gjson.Result) (string, bool) {
	if fields == nil {
		return "", false
	}
	if previous := fields["previous_response_id"]; previous.Exists() && (previous.Type != gjson.String || previous.String() != "") {
		return "", false
	}
	for _, name := range []string{"messages", "modalities", "audio", "attachments"} {
		if fields[name].Exists() {
			return "", false
		}
	}
	names, valid := requestFunctionTools(fields["tools"])
	if !valid {
		return "", false
	}
	history, valid := requestInput(fields["input"], "responses_http", true)
	if !valid {
		return "", false
	}
	if parallel := fields["parallel_tool_calls"]; parallel.Exists() && parallel.Type != gjson.True && parallel.Type != gjson.False {
		return "", false
	}
	if choice := fields["tool_choice"]; choice.Exists() {
		named, object := requestScopeFields(choice, true)
		stringChoice := choice.Type == gjson.String && (choice.String() == "none" || len(names) > 0 && (choice.String() == "auto" || choice.String() == "required"))
		namedChoice := object && len(named) == 2 && named["type"].String() == "function" && requestFunctionName(named["name"]) && names[named["name"].String()]
		if !stringChoice && !namedChoice {
			return "", false
		}
	}
	if len(names) > 0 || history {
		return "client_function", true
	}
	return "text", true
}

func recordUpstreamRequest(ctx context.Context, observation *UpstreamRequestObservation) {
	if observation == nil {
		return
	}
	tr, _ := ctx.Value(attemptKey{}).(*Trace)
	if tr == nil {
		return
	}
	tr.update(func(a *Attempt) {
		if a.EndMS != nil {
			return
		}
		if a.UpstreamRequest == nil {
			a.UpstreamRequest = observation
		} else if *a.UpstreamRequest != *observation {
			a.UpstreamRequest = &UpstreamRequestObservation{Version: 1, Status: "changed_request", Source: observation.Source}
		}
	})
}

// RecordRequest receives the final generation payload immediately before the
// existing socket write, independently for every physical WS generation.
func (w *WSTurnCapture) RecordRequest(payload []byte) {
	if w != nil {
		w.RecordRequestMetadata(ParseUpstreamRequestMetadata("responses", payload, true))
	}
}

// RecordRequestMetadata accepts an already reduced observation. Callers without
// the encoded payload must retain their explicit unknown capability and source.
func (w *WSTurnCapture) RecordRequestMetadata(observation *UpstreamRequestObservation) {
	if w != nil {
		recordUpstreamRequest(w.ctx, observation)
	}
}
