package apicompat

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
)

type chatMessageContent struct {
	Text  *string
	Parts []ChatContentPart
}

// ChatCompletionsToResponses converts a Chat Completions request into a
// Responses API request. The upstream always streams, so Stream is forced to
// true. store is always false and reasoning.encrypted_content is always
// included so that the response translator has full context.
func ChatCompletionsToResponses(req *ChatCompletionsRequest) (*ResponsesRequest, error) {
	return ChatCompletionsToResponsesWithMinOutputTokens(req, DefaultMinMaxOutputTokens)
}

// ChatCompletionsToResponsesWithMinOutputTokens converts a Chat Completions
// request using the supplied max_output_tokens floor.
func ChatCompletionsToResponsesWithMinOutputTokens(req *ChatCompletionsRequest, minOutputTokens int) (*ResponsesRequest, error) {
	if err := openai.ValidateGPT61SolReasoningEffort(req.Model, req.ReasoningEffort); err != nil {
		return nil, err
	}
	input, err := convertChatMessagesToResponsesInput(req.Messages)
	if err != nil {
		return nil, err
	}

	inputJSON, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}

	out := &ResponsesRequest{
		Model:              req.Model,
		Instructions:       req.Instructions,
		Input:              inputJSON,
		Stream:             true, // upstream always streams
		Include:            []string{"reasoning.encrypted_content"},
		ServiceTier:        req.ServiceTier,
		PromptCacheKey:     strings.TrimSpace(req.PromptCacheKey),
		PromptCacheOptions: normalizedRawJSON(req.PromptCacheOptions),
		ParallelToolCalls:  req.ParallelToolCalls,
		StopSequences:      parseChatStopSequences(req.Stop),
	}

	// Reasoning models (gpt-5.x) do not accept sampling parameters.
	// See isReasoningModel in anthropic_to_responses.go.
	if !isReasoningModel(req.Model) || (openai.IsGPT6SolOrLunaModelSpelling(req.Model) && req.ReasoningEffort == "none") {
		out.Temperature = req.Temperature
		out.TopP = req.TopP
	}

	storeFalse := false
	out.Store = &storeFalse

	// max_tokens / max_completion_tokens → max_output_tokens, prefer max_completion_tokens
	maxTokens := 0
	if req.MaxTokens != nil {
		maxTokens = *req.MaxTokens
	}
	if req.MaxCompletionTokens != nil {
		maxTokens = *req.MaxCompletionTokens
	}
	if maxTokens > 0 {
		v := maxTokens
		if v < minOutputTokens {
			v = minOutputTokens
		}
		out.MaxOutputTokens = &v
	}

	// reasoning_effort → reasoning.effort + reasoning.summary="auto"
	if req.ReasoningEffort != "" {
		out.Reasoning = &ResponsesReasoning{
			Effort:  req.ReasoningEffort,
			Summary: "auto",
		}
	}

	if format := chatResponseFormatToResponsesTextFormat(req.ResponseFormat); len(format) > 0 {
		if out.Text == nil {
			out.Text = &ResponsesText{}
		}
		out.Text.Format = format
	}
	if verbosity := strings.TrimSpace(req.Verbosity); verbosity != "" {
		if out.Text == nil {
			out.Text = &ResponsesText{}
		}
		out.Text.Verbosity = verbosity
	}

	// tools[] and legacy functions[] → ResponsesTool[]
	if len(req.Tools) > 0 || len(req.Functions) > 0 {
		out.Tools = convertChatToolsToResponses(req.Tools, req.Functions)
	}
	if wsTool, ok := chatWebSearchOptionsToResponsesTool(req.WebSearchOptions); ok && !hasResponsesWebSearchTool(out.Tools) {
		out.Tools = append(out.Tools, wsTool)
	}

	// tool_choice: strings and Responses-shaped objects pass through; named and
	// allowed_tools Chat choices must be flattened. Explicit JSON null is treated
	// as absent. Legacy function_call needs mapping.
	if tcRaw := normalizedRawJSON(req.ToolChoice); len(tcRaw) > 0 {
		out.ToolChoice = convertChatToolChoiceToResponses(tcRaw)
	} else if fcRaw := normalizedRawJSON(req.FunctionCall); len(fcRaw) > 0 {
		tc, err := convertChatFunctionCallToToolChoice(fcRaw)
		if err != nil {
			return nil, fmt.Errorf("convert function_call: %w", err)
		}
		out.ToolChoice = tc
	}

	return out, nil
}

// convertChatMessagesToResponsesInput converts the Chat Completions messages
// array into a Responses API input items array.
func convertChatMessagesToResponsesInput(msgs []ChatMessage) ([]ResponsesInputItem, error) {
	var out []ResponsesInputItem
	legacyIDs := legacyFunctionCallIDs{msgs: msgs}
	customCallIDs := make(map[string]bool)
	for _, m := range msgs {
		switch {
		case m.Role == "assistant" && m.FunctionCall != nil && len(m.ToolCalls) == 0:
			m.ToolCalls = []ChatToolCall{{
				ID:       legacyIDs.assign(m.FunctionCall.Name),
				Type:     "function",
				Function: *m.FunctionCall,
			}}
		case m.Role == "function" && m.ToolCallID == "":
			m.ToolCallID = legacyIDs.claim(m.Name)
		}
		if m.Role == "assistant" {
			for _, tc := range m.ToolCalls {
				if isChatCustomToolCall(tc) && tc.ID != "" {
					customCallIDs[tc.ID] = true
				}
			}
		}
		items, err := chatMessageToResponsesItems(m, customCallIDs)
		if err != nil {
			return nil, err
		}
		out = append(out, items...)
	}
	return out, nil
}

// legacyFunctionCallIDs pairs legacy function calls with their results. Legacy
// function calling carries no call IDs: the assistant turn has function_call
// and the role=function result refers to it only by name, while the Responses
// API pairs function_call and function_call_output by call_id. IDs follow
// message order, so a replayed history converts to the same input, and skip
// IDs already used by tool_calls in the same conversation.
type legacyFunctionCallIDs struct {
	msgs    []ChatMessage
	used    map[string]bool
	next    int
	pending map[string][]string
}

// assign returns a new call ID for a legacy function call and queues it for
// the next result with the same function name.
func (ids *legacyFunctionCallIDs) assign(name string) string {
	if ids.used == nil {
		ids.used = make(map[string]bool)
		ids.pending = make(map[string][]string)
		for _, m := range ids.msgs {
			for _, tc := range m.ToolCalls {
				ids.used[tc.ID] = true
			}
			if m.ToolCallID != "" {
				ids.used[m.ToolCallID] = true
			}
		}
	}
	var id string
	for {
		ids.next++
		id = fmt.Sprintf("call_legacy_%d", ids.next)
		if !ids.used[id] {
			break
		}
	}
	ids.used[id] = true
	ids.pending[name] = append(ids.pending[name], id)
	return id
}

// claim returns the oldest unanswered call ID for name, or "" when no legacy
// call with that name precedes the result.
func (ids *legacyFunctionCallIDs) claim(name string) string {
	queue := ids.pending[name]
	if len(queue) == 0 {
		return ""
	}
	ids.pending[name] = queue[1:]
	return queue[0]
}

// chatMessageToResponsesItems converts a single ChatMessage into one or more
// ResponsesInputItem values.
func chatMessageToResponsesItems(m ChatMessage, customCallIDs map[string]bool) ([]ResponsesInputItem, error) {
	switch m.Role {
	case "system", "developer":
		return chatSystemToResponses(m)
	case "user":
		return chatUserToResponses(m)
	case "assistant":
		return chatAssistantToResponses(m)
	case "tool":
		return chatToolToResponses(m, customCallIDs)
	case "function":
		return chatFunctionToResponses(m)
	default:
		return chatUserToResponses(m)
	}
}

// chatSystemToResponses converts a system or developer message, keeping its
// role: the Responses API accepts both, and developer must not be demoted to
// a user turn.
func chatSystemToResponses(m ChatMessage) ([]ResponsesInputItem, error) {
	parsed, err := parseChatMessageContent(m.Content)
	if err != nil {
		return nil, err
	}
	content, err := marshalChatInputContent(parsed)
	if err != nil {
		return nil, err
	}
	return []ResponsesInputItem{{Type: "message", Role: m.Role, Content: content}}, nil
}

// chatUserToResponses converts a user message, handling both plain strings and
// multi-modal content arrays.
func chatUserToResponses(m ChatMessage) ([]ResponsesInputItem, error) {
	parsed, err := parseChatMessageContent(m.Content)
	if err != nil {
		return nil, fmt.Errorf("parse user content: %w", err)
	}
	content, err := marshalChatInputContent(parsed)
	if err != nil {
		return nil, err
	}
	return []ResponsesInputItem{{Type: "message", Role: "user", Content: content}}, nil
}

// chatAssistantToResponses converts an assistant message. If there is both
// text/refusal content and tool_calls, the assistant message is emitted first,
// then each tool_call becomes a function_call or custom_tool_call item.
func chatAssistantToResponses(m ChatMessage) ([]ResponsesInputItem, error) {
	var items []ResponsesInputItem
	content := ""

	if m.ReasoningContent != "" {
		content = "<thinking>" + m.ReasoningContent + "</thinking>"
	}

	var refusals []string
	if len(m.Content) > 0 {
		s, partRefusals, err := parseAssistantContentAndRefusals(m.Content)
		if err != nil {
			return nil, err
		}
		if s != "" {
			if content != "" {
				content += "\n"
			}
			content += s
		}
		refusals = append(refusals, partRefusals...)
	}
	if m.Refusal != "" && !containsStringSlice(refusals, m.Refusal) {
		refusals = append(refusals, m.Refusal)
	}

	var parts []ResponsesContentPart
	if content != "" {
		parts = append(parts, ResponsesContentPart{Type: "output_text", Text: content})
	}
	for _, refusal := range refusals {
		parts = append(parts, ResponsesContentPart{Type: "refusal", Refusal: refusal})
	}
	if len(parts) > 0 {
		partsJSON, err := json.Marshal(parts)
		if err != nil {
			return nil, err
		}
		items = append(items, ResponsesInputItem{Type: "message", Role: "assistant", Content: partsJSON})
	}

	// Emit one function_call or custom_tool_call item per tool_call.
	for _, tc := range m.ToolCalls {
		if isChatCustomToolCall(tc) {
			name, input := "", ""
			if tc.Custom != nil {
				name = tc.Custom.Name
				input = tc.Custom.Input
			}
			items = append(items, ResponsesInputItem{
				Type:   "custom_tool_call",
				CallID: tc.ID,
				Name:   name,
				Input:  input,
			})
			continue
		}
		args := tc.Function.Arguments
		if args == "" {
			args = "{}"
		}
		items = append(items, ResponsesInputItem{
			Type:      "function_call",
			CallID:    tc.ID,
			Name:      tc.Function.Name,
			Arguments: args,
		})
	}

	return items, nil
}

func isChatCustomToolCall(tc ChatToolCall) bool {
	return strings.EqualFold(strings.TrimSpace(tc.Type), "custom") || tc.Custom != nil
}

func containsStringSlice(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}

// parseAssistantContentAndRefusals returns assistant text and any refusal parts.
func parseAssistantContentAndRefusals(raw json.RawMessage) (string, []string, error) {
	if len(raw) == 0 {
		return "", nil, nil
	}

	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s, nil, nil
	}

	var parts []map[string]any
	if err := json.Unmarshal(raw, &parts); err != nil {
		// Keep compatibility with prior behavior: unsupported assistant content
		// formats are ignored instead of failing the whole request conversion.
		return "", nil, nil
	}

	var b strings.Builder
	var refusals []string
	write := func(v string) error {
		_, err := b.WriteString(v)
		return err
	}
	for _, p := range parts {
		typ, _ := p["type"].(string)
		text, _ := p["text"].(string)
		thinking, _ := p["thinking"].(string)
		refusal, _ := p["refusal"].(string)

		switch typ {
		case "thinking", "reasoning":
			if thinking != "" {
				if err := write("<thinking>"); err != nil {
					return "", nil, err
				}
				if err := write(thinking); err != nil {
					return "", nil, err
				}
				if err := write("</thinking>"); err != nil {
					return "", nil, err
				}
			} else if text != "" {
				if err := write("<thinking>"); err != nil {
					return "", nil, err
				}
				if err := write(text); err != nil {
					return "", nil, err
				}
				if err := write("</thinking>"); err != nil {
					return "", nil, err
				}
			}
		case "refusal":
			if refusal != "" {
				refusals = append(refusals, refusal)
			} else if text != "" {
				refusals = append(refusals, text)
			}
		default:
			if text != "" {
				if err := write(text); err != nil {
					return "", nil, err
				}
			}
		}
	}

	return b.String(), refusals, nil
}

// chatToolToResponses converts a tool result message (role=tool) into a
// function_call_output or custom_tool_call_output item.
func chatToolToResponses(m ChatMessage, customCallIDs map[string]bool) ([]ResponsesInputItem, error) {
	output, err := parseChatContent(m.Content)
	if err != nil {
		return nil, err
	}
	if output == "" {
		output = "(empty)"
	}
	itemType := "function_call_output"
	if customCallIDs[m.ToolCallID] {
		itemType = "custom_tool_call_output"
	}
	return []ResponsesInputItem{{
		Type:   itemType,
		CallID: m.ToolCallID,
		Output: output,
	}}, nil
}

// chatFunctionToResponses converts a legacy function result message
// (role=function) into a function_call_output item. ToolCallID holds the ID
// assigned to the matching legacy call (see legacyFunctionCallIDs); without a
// matching call the Name field is used as call_id.
func chatFunctionToResponses(m ChatMessage) ([]ResponsesInputItem, error) {
	output, err := parseChatContent(m.Content)
	if err != nil {
		return nil, err
	}
	if output == "" {
		output = "(empty)"
	}
	callID := m.ToolCallID
	if callID == "" {
		callID = m.Name
	}
	return []ResponsesInputItem{{
		Type:   "function_call_output",
		CallID: callID,
		Output: output,
	}}, nil
}

// parseChatContent returns the string value of a ChatMessage Content field.
// Content can be a JSON string or an array of typed parts. Array content is
// flattened to text by concatenating text parts and ignoring non-text parts.
func parseChatContent(raw json.RawMessage) (string, error) {
	parsed, err := parseChatMessageContent(raw)
	if err != nil {
		return "", err
	}
	if parsed.Text != nil {
		return *parsed.Text, nil
	}
	return flattenChatContentParts(parsed.Parts), nil
}

func parseChatMessageContent(raw json.RawMessage) (chatMessageContent, error) {
	if len(raw) == 0 {
		return chatMessageContent{Text: stringPtr("")}, nil
	}

	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return chatMessageContent{Text: &s}, nil
	}

	var parts []ChatContentPart
	if err := json.Unmarshal(raw, &parts); err == nil {
		return chatMessageContent{Parts: parts}, nil
	}

	return chatMessageContent{}, fmt.Errorf("parse content as string or parts array")
}

func marshalChatInputContent(content chatMessageContent) (json.RawMessage, error) {
	if content.Text != nil {
		return json.Marshal(*content.Text)
	}
	parts := convertChatContentPartsToResponses(content.Parts)
	if len(parts) == 0 {
		// A nil slice marshals to JSON null, which the upstream Responses API
		// rejects ("expected an array of objects or string, but got null").
		// Fall back to an empty string when no usable parts remain.
		return json.Marshal("")
	}
	return json.Marshal(parts)
}

func convertChatContentPartsToResponses(parts []ChatContentPart) []ResponsesContentPart {
	var responseParts []ResponsesContentPart
	for _, p := range parts {
		switch p.Type {
		case "text":
			if p.Text != "" || len(p.PromptCacheBreakpoint) > 0 {
				responseParts = append(responseParts, ResponsesContentPart{
					PromptCacheBreakpoint: p.PromptCacheBreakpoint,
					Type:                  "input_text",
					Text:                  p.Text,
				})
			}
		case "image_url":
			if p.ImageURL != nil && p.ImageURL.URL != "" && !isEmptyBase64DataURI(p.ImageURL.URL) {
				responseParts = append(responseParts, ResponsesContentPart{
					PromptCacheBreakpoint: p.PromptCacheBreakpoint,
					Type:                  "input_image",
					ImageURL:              p.ImageURL.URL,
					Detail:                p.ImageURL.Detail,
				})
			}
		case "file":
			if p.File != nil && (p.File.FileData != "" || p.File.FileID != "") {
				responseParts = append(responseParts, ResponsesContentPart{
					PromptCacheBreakpoint: p.PromptCacheBreakpoint,
					Type:                  "input_file",
					Filename:              p.File.Filename,
					FileData:              p.File.FileData,
					FileID:                p.File.FileID,
				})
			}
		case "input_audio":
			if audioURL := chatInputAudioToDataURI(p.InputAudio); audioURL != "" {
				responseParts = append(responseParts, ResponsesContentPart{
					PromptCacheBreakpoint: p.PromptCacheBreakpoint,
					Type:                  "input_audio",
					AudioURL:              audioURL,
				})
			}
		}
	}
	return responseParts
}

func chatInputAudioToDataURI(audio *ChatInputAudio) string {
	if audio == nil {
		return ""
	}
	data := strings.TrimSpace(audio.Data)
	if data == "" {
		return ""
	}
	if strings.HasPrefix(data, "data:") {
		if isEmptyBase64DataURI(data) {
			return ""
		}
		return data
	}
	mimeType := chatAudioFormatToMIME(audio.Format)
	return "data:" + mimeType + ";base64," + data
}

func chatAudioFormatToMIME(format string) string {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "mp3", "mpeg", "audio/mpeg", "audio/mp3":
		return "audio/mpeg"
	case "wav", "wave", "x-wav", "audio/wav", "audio/x-wav", "audio/wave":
		return "audio/wav"
	case "mp4", "m4a", "audio/mp4":
		return "audio/mp4"
	case "webm", "audio/webm":
		return "audio/webm"
	case "ogg", "audio/ogg":
		return "audio/ogg"
	case "":
		return "audio/wav"
	default:
		trimmed := strings.ToLower(strings.TrimSpace(format))
		if strings.HasPrefix(trimmed, "audio/") {
			return trimmed
		}
		return "audio/" + trimmed
	}
}

func isEmptyBase64DataURI(raw string) bool {
	if !strings.HasPrefix(raw, "data:") {
		return false
	}
	rest := strings.TrimPrefix(raw, "data:")
	semicolonIdx := strings.Index(rest, ";")
	if semicolonIdx < 0 {
		return false
	}
	rest = rest[semicolonIdx+1:]
	if !strings.HasPrefix(rest, "base64,") {
		return false
	}
	return strings.TrimSpace(strings.TrimPrefix(rest, "base64,")) == ""
}

func flattenChatContentParts(parts []ChatContentPart) string {
	var textParts []string
	for _, p := range parts {
		if p.Type == "text" && p.Text != "" {
			textParts = append(textParts, p.Text)
		}
	}
	return strings.Join(textParts, "")
}

func stringPtr(s string) *string {
	return &s
}

// convertChatToolsToResponses maps Chat Completions tool definitions and legacy
// function definitions to Responses API tool definitions.
func convertChatToolsToResponses(tools []ChatTool, functions []ChatFunction) []ResponsesTool {
	var out []ResponsesTool

	for _, t := range tools {
		toolType := strings.ToLower(strings.TrimSpace(t.Type))
		if toolType == "x_search" {
			out = append(out, ResponsesTool{
				Type:                     "x_search",
				AllowedXHandles:          t.AllowedXHandles,
				ExcludedXHandles:         t.ExcludedXHandles,
				FromDate:                 t.FromDate,
				ToDate:                   t.ToDate,
				EnableImageUnderstanding: t.EnableImageUnderstanding,
				EnableVideoUnderstanding: t.EnableVideoUnderstanding,
			})
			continue
		}
		if strings.HasPrefix(toolType, "web_search") || toolType == "google_search" || toolType == "code_execution" {
			if strings.HasPrefix(toolType, "web_search") || toolType == "google_search" {
				out = append(out, ResponsesTool{Type: "web_search"})
			} else {
				out = append(out, ResponsesTool{Type: toolType})
			}
			continue
		}
		if toolType == "custom" && t.Custom != nil && strings.TrimSpace(t.Custom.Name) != "" {
			out = append(out, ResponsesTool{
				Type:        "custom",
				Name:        t.Custom.Name,
				Description: t.Custom.Description,
				Format:      flattenChatCustomToolFormat(t.Custom.Format),
			})
			continue
		}
		if t.Type != "function" || t.Function == nil {
			continue
		}
		rt := ResponsesTool{
			Type:        "function",
			Name:        t.Function.Name,
			Description: t.Function.Description,
			Parameters:  normalizeToolParameters(t.Function.Parameters),
			Strict:      defaultStrictFalse(t.Function.Strict),
		}
		out = append(out, rt)
	}

	// Legacy functions[] are treated as function-type tools.
	for _, f := range functions {
		rt := ResponsesTool{
			Type:        "function",
			Name:        f.Name,
			Description: f.Description,
			Parameters:  normalizeToolParameters(f.Parameters),
			Strict:      defaultStrictFalse(f.Strict),
		}
		out = append(out, rt)
	}

	return out
}

// flattenChatCustomToolFormat converts Chat's nested grammar format
// (`{"type":"grammar","grammar":{"syntax":...,"definition":...}}`) into
// Responses' flat grammar format (`{"type":"grammar","syntax":...,"definition":...}`).
func flattenChatCustomToolFormat(raw json.RawMessage) json.RawMessage {
	raw = normalizedRawJSON(raw)
	if len(raw) == 0 {
		return nil
	}
	obj, ok := rawJSONObject(raw)
	if !ok || rawString(obj["type"]) != "grammar" {
		return raw
	}
	nestedRaw := normalizedRawJSON(obj["grammar"])
	if len(nestedRaw) == 0 {
		return raw
	}
	nested, ok := rawJSONObject(nestedRaw)
	if !ok {
		return raw
	}
	flat := make(map[string]json.RawMessage, len(nested)+1)
	for k, v := range nested {
		flat[k] = v
	}
	flat["type"] = rawJSONString("grammar")
	out, err := json.Marshal(flat)
	if err != nil {
		return raw
	}
	return out
}

func chatWebSearchOptionsToResponsesTool(raw json.RawMessage) (ResponsesTool, bool) {
	raw = normalizedRawJSON(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return ResponsesTool{}, false
	}
	var opts struct {
		SearchContextSize string          `json:"search_context_size"`
		UserLocation      json.RawMessage `json:"user_location"`
	}
	if err := json.Unmarshal(raw, &opts); err != nil {
		return ResponsesTool{}, false
	}
	return ResponsesTool{
		Type:              "web_search",
		SearchContextSize: strings.TrimSpace(opts.SearchContextSize),
		UserLocation:      flattenChatWebSearchUserLocation(opts.UserLocation),
	}, true
}

// flattenChatWebSearchUserLocation flattens Chat Completions' nested
// `{"type":"approximate","approximate":{"city":...}}` shape to the flat
// `{"type":"approximate","city":...}` shape expected by Responses web_search.
func flattenChatWebSearchUserLocation(raw json.RawMessage) json.RawMessage {
	raw = normalizedRawJSON(raw)
	if len(raw) == 0 {
		return nil
	}
	obj, ok := rawJSONObject(raw)
	if !ok {
		return raw
	}
	approxRaw := normalizedRawJSON(obj["approximate"])
	if len(approxRaw) == 0 {
		return raw
	}
	approx, ok := rawJSONObject(approxRaw)
	if !ok {
		return raw
	}
	flat := make(map[string]json.RawMessage, len(approx)+1)
	for k, v := range approx {
		flat[k] = v
	}
	if typ := rawString(obj["type"]); typ != "" {
		flat["type"] = rawJSONString(typ)
	} else {
		flat["type"] = rawJSONString("approximate")
	}
	out, err := json.Marshal(flat)
	if err != nil {
		return raw
	}
	return out
}

func hasResponsesWebSearchTool(tools []ResponsesTool) bool {
	for _, t := range tools {
		toolType := strings.ToLower(strings.TrimSpace(t.Type))
		if strings.HasPrefix(toolType, "web_search") || toolType == "google_search" {
			return true
		}
	}
	return false
}

func parseChatStopSequences(raw json.RawMessage) []string {
	raw = normalizedRawJSON(raw)
	if len(raw) == 0 {
		return nil
	}
	var single string
	if err := json.Unmarshal(raw, &single); err == nil {
		if single == "" {
			return nil
		}
		return []string{single}
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err == nil {
		out := make([]string, 0, len(list))
		for _, item := range list {
			if item != "" {
				out = append(out, item)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return nil
}

func defaultStrictFalse(src *bool) *bool {
	if src == nil {
		value := false
		return &value
	}
	return src
}

// convertChatToolChoiceToResponses maps a Chat Completions tool_choice to the
// Responses API shape:
//
//	{"type":"function","function":{"name":"X"}}                   → {"type":"function","name":"X"}
//	{"type":"custom","custom":{"name":"X"}}                       → {"type":"custom","name":"X"}
//	{"type":"allowed_tools","allowed_tools":{"mode":M,"tools":T}} → {"type":"allowed_tools","mode":M,"tools":flat(T)}
//
// Strings ("auto", "none", "required") and objects that already use the
// Responses shape are returned unchanged.
func convertChatToolChoiceToResponses(raw json.RawMessage) json.RawMessage {
	obj, ok := rawJSONObject(raw)
	if !ok {
		return raw
	}
	switch rawString(obj["type"]) {
	case "function":
		name := strings.TrimSpace(rawNestedString(obj["function"], "name"))
		if name == "" {
			return raw
		}
		flat, err := json.Marshal(map[string]string{"type": "function", "name": name})
		if err != nil {
			return raw
		}
		return flat
	case "custom":
		name := strings.TrimSpace(rawNestedString(obj["custom"], "name"))
		if name == "" {
			return raw
		}
		flat, err := json.Marshal(map[string]string{"type": "custom", "name": name})
		if err != nil {
			return raw
		}
		return flat
	case "allowed_tools":
		return flattenChatAllowedToolsChoice(raw, obj)
	default:
		return raw
	}
}

func flattenChatAllowedToolsChoice(raw json.RawMessage, obj map[string]json.RawMessage) json.RawMessage {
	source := obj
	if nestedRaw := normalizedRawJSON(obj["allowed_tools"]); len(nestedRaw) > 0 {
		nested, ok := rawJSONObject(nestedRaw)
		if !ok {
			return raw
		}
		source = nested
	}
	mode := strings.TrimSpace(rawString(source["mode"]))
	if mode == "" {
		return raw
	}
	var rawTools []json.RawMessage
	if err := json.Unmarshal(source["tools"], &rawTools); err != nil {
		return raw
	}
	flatTools := make([]json.RawMessage, 0, len(rawTools))
	for _, entry := range rawTools {
		flatTools = append(flatTools, convertChatToolChoiceToResponses(entry))
	}
	out, err := json.Marshal(struct {
		Type  string            `json:"type"`
		Mode  string            `json:"mode"`
		Tools []json.RawMessage `json:"tools"`
	}{
		Type:  "allowed_tools",
		Mode:  mode,
		Tools: flatTools,
	})
	if err != nil {
		return raw
	}
	return out
}

// convertChatFunctionCallToToolChoice maps the legacy function_call field to a
// Responses API tool_choice value.
//
//	"auto" → "auto"
//	"none" → "none"
//	{"name":"X"} → {"type":"function","name":"X"}
func convertChatFunctionCallToToolChoice(raw json.RawMessage) (json.RawMessage, error) {
	// Try string first ("auto", "none", etc.) — pass through as-is.
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return json.Marshal(s)
	}

	// Object form: {"name":"X"}
	var obj struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{
		"type": "function",
		"name": obj.Name,
	})
}
