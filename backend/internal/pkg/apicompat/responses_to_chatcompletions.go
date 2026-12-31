package apicompat

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// ---------------------------------------------------------------------------
// Non-streaming: ResponsesResponse → ChatCompletionsResponse
// ---------------------------------------------------------------------------

// ResponsesToChatCompletions converts a Responses API response into a Chat
// Completions response. Text output items are concatenated into
// choices[0].message.content, refusal parts into choices[0].message.refusal;
// function_call items become tool_calls.
func ResponsesToChatCompletions(resp *ResponsesResponse, model string) *ChatCompletionsResponse {
	id := resp.ID
	if id == "" {
		id = generateChatCmplID()
	}

	out := &ChatCompletionsResponse{
		ID:          id,
		Object:      "chat.completion",
		Created:     time.Now().Unix(),
		Model:       model,
		ServiceTier: resp.ServiceTier,
	}

	var contentText string
	var refusalText string
	var reasoningText string
	var toolCalls []ChatToolCall
	var annotations []ChatAnnotation
	textRuneOffset := 0

	for _, item := range resp.Output {
		switch item.Type {
		case "message":
			for _, part := range item.Content {
				switch {
				case part.Type == "output_text":
					if len(part.Annotations) > 0 {
						for _, ann := range part.Annotations {
							if chatAnn, ok := responsesAnnotationToChat(ann, textRuneOffset); ok {
								annotations = append(annotations, chatAnn)
							}
						}
					}
					if part.Text != "" {
						contentText += part.Text
						textRuneOffset += len([]rune(part.Text))
					}
				case part.Type == "refusal" && part.Refusal != "":
					refusalText += part.Refusal
				}
			}
		case "function_call":
			toolCalls = append(toolCalls, ChatToolCall{
				ID:   item.CallID,
				Type: "function",
				Function: ChatFunctionCall{
					Name:      item.Name,
					Arguments: item.Arguments,
				},
			})
		case "custom_tool_call":
			toolCalls = append(toolCalls, ChatToolCall{
				ID:   item.CallID,
				Type: "custom",
				Custom: &ChatCustomToolCall{
					Name:  item.Name,
					Input: item.Input,
				},
			})
		case "reasoning":
			for _, s := range item.Summary {
				if s.Type == "summary_text" && s.Text != "" {
					reasoningText += s.Text
				}
			}
		case "web_search_call":
			// silently consumed — results already incorporated into text output
		}
	}

	msg := ChatMessage{Role: "assistant", Refusal: refusalText}
	if len(toolCalls) > 0 {
		msg.ToolCalls = toolCalls
	}
	if len(annotations) > 0 {
		msg.Annotations = annotations
	}
	if contentText != "" {
		raw, _ := json.Marshal(contentText)
		msg.Content = raw
	}
	if reasoningText != "" {
		msg.ReasoningContent = reasoningText
	}

	finishReason := responsesStatusToChatFinishReason(resp.Status, resp.IncompleteDetails, toolCalls)

	out.Choices = []ChatChoice{{
		Index:        0,
		Message:      msg,
		FinishReason: finishReason,
	}}

	out.Usage = chatUsageFromResponsesUsage(resp.Usage)

	return out
}

func responsesStatusToChatFinishReason(status string, details *ResponsesIncompleteDetails, toolCalls []ChatToolCall) string {
	switch status {
	case "incomplete":
		if details != nil {
			switch details.Reason {
			case "max_output_tokens":
				return "length"
			case "content_filter":
				return "content_filter"
			}
		}
		return "stop"
	case "completed":
		if len(toolCalls) > 0 {
			return "tool_calls"
		}
		return "stop"
	default:
		return "stop"
	}
}

// ---------------------------------------------------------------------------
// Streaming: ResponsesStreamEvent → []ChatCompletionsChunk (stateful converter)
// ---------------------------------------------------------------------------

// ResponsesEventToChatState tracks state for converting a sequence of Responses
// SSE events into Chat Completions SSE chunks.
type ResponsesEventToChatState struct {
	ID                     string
	Model                  string
	Created                int64
	ServiceTier            string // upstream tier observed on response events; echoed on chunks
	SentRole               bool
	SawToolCall            bool
	SawText                bool
	Finalized              bool        // true after finish chunk has been emitted
	NextToolCallIndex      int         // next sequential tool_call index to assign
	OutputIndexToToolIndex map[int]int // Responses output_index → Chat tool_calls index
	OutputIndexToArguments map[int]string
	textRunes              int
	textPartOffsets        map[[2]int]int
	refusal                chatRefusalStream
	IncludeUsage           bool
	Usage                  *ChatUsage
}

// NewResponsesEventToChatState returns an initialised stream state.
func NewResponsesEventToChatState() *ResponsesEventToChatState {
	return &ResponsesEventToChatState{
		ID:                     generateChatCmplID(),
		Created:                time.Now().Unix(),
		OutputIndexToToolIndex: make(map[int]int),
		OutputIndexToArguments: make(map[int]string),
	}
}

// ResponsesEventToChatChunks converts a single Responses SSE event into zero
// or more Chat Completions chunks, updating state as it goes.
func ResponsesEventToChatChunks(evt *ResponsesStreamEvent, state *ResponsesEventToChatState) []ChatCompletionsChunk {
	switch evt.Type {
	case "response.created":
		return resToChatHandleCreated(evt, state)
	case "response.output_text.delta":
		return resToChatHandleTextDelta(evt, state)
	case "response.output_text.annotation.added":
		return resToChatHandleTextAnnotationAdded(evt, state)
	case "response.refusal.delta":
		return resToChatRefusal(evt, state, evt.Delta)
	case "response.refusal.done":
		return resToChatRefusal(evt, state, evt.Refusal)
	case "response.content_part.done":
		if evt.Part != nil && evt.Part.Type == "refusal" {
			return resToChatRefusal(evt, state, evt.Part.Refusal)
		}
		return nil
	case "response.output_item.added":
		return resToChatHandleOutputItemAdded(evt, state)
	case "response.output_item.done":
		return resToChatHandleOutputItemDone(evt, state)
	case "response.function_call_arguments.delta",
		// custom/freeform 工具（如新版 apply_patch）的输入增量与 function_call 参数增量同形，
		// 均按 OutputIndex 累加到对应工具调用。
		"response.custom_tool_call_input.delta":
		return resToChatHandleFuncArgsDelta(evt, state)
	case "response.function_call_arguments.done", "response.custom_tool_call_input.done":
		return resToChatHandleFuncArgsDone(evt, state)
	case "response.reasoning_summary_text.delta",
		// 原始推理文本增量（真实 Codex 客户端消费的 reasoning_text.delta），
		// 与 reasoning summary 一样映射为 reasoning_content。
		"response.reasoning_text.delta":
		return resToChatHandleReasoningDelta(evt, state)
	case "response.reasoning_summary_text.done":
		return nil
	// response.done 是 Realtime/WS 与项目透传路径使用的终止别名；
	// 普通 Responses HTTP SSE 的公开终止事件仍以 response.completed 为主。
	case "response.completed", "response.done", "response.incomplete", "response.failed":
		return resToChatHandleCompleted(evt, state)
	default:
		return nil
	}
}

// FinalizeResponsesChatStream emits a final chunk with finish_reason if the
// stream ended without a proper completion event (e.g. upstream disconnect).
// It is idempotent: if a completion event already emitted the finish chunk,
// this returns nil.
func FinalizeResponsesChatStream(state *ResponsesEventToChatState) []ChatCompletionsChunk {
	if state.Finalized {
		return nil
	}
	state.Finalized = true

	finishReason := "stop"
	if state.SawToolCall {
		finishReason = "tool_calls"
	}

	chunks := []ChatCompletionsChunk{makeChatFinishChunk(state, finishReason)}

	if state.IncludeUsage && state.Usage != nil {
		chunks = append(chunks, ChatCompletionsChunk{
			ID:          state.ID,
			Object:      "chat.completion.chunk",
			Created:     state.Created,
			Model:       state.Model,
			ServiceTier: state.ServiceTier,
			Choices:     []ChatChunkChoice{},
			Usage:       state.Usage,
		})
	}

	return chunks
}

// ChatChunkToSSE formats a ChatCompletionsChunk as an SSE data line.
func ChatChunkToSSE(chunk ChatCompletionsChunk) (string, error) {
	data, err := json.Marshal(chunk)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("data: %s\n\n", data), nil
}

// --- internal handlers ---

func resToChatHandleCreated(evt *ResponsesStreamEvent, state *ResponsesEventToChatState) []ChatCompletionsChunk {
	if evt.Response != nil {
		if evt.Response.ID != "" {
			state.ID = evt.Response.ID
		}
		if state.Model == "" && evt.Response.Model != "" {
			state.Model = evt.Response.Model
		}
		if evt.Response.ServiceTier != "" {
			state.ServiceTier = evt.Response.ServiceTier
		}
	}
	// Emit the role chunk.
	if state.SentRole {
		return nil
	}
	state.SentRole = true

	role := "assistant"
	return []ChatCompletionsChunk{makeChatDeltaChunk(state, ChatDelta{Role: role})}
}

func resToChatHandleTextDelta(evt *ResponsesStreamEvent, state *ResponsesEventToChatState) []ChatCompletionsChunk {
	if evt.Delta == "" {
		return nil
	}
	state.SawText = true
	if state.textPartOffsets == nil {
		state.textPartOffsets = make(map[[2]int]int)
	}
	part := [2]int{evt.OutputIndex, evt.ContentIndex}
	if _, seen := state.textPartOffsets[part]; !seen {
		state.textPartOffsets[part] = state.textRunes
	}
	state.textRunes += utf8.RuneCountInString(evt.Delta)
	content := evt.Delta
	return []ChatCompletionsChunk{makeChatDeltaChunk(state, ChatDelta{Content: &content})}
}

func resToChatHandleTextAnnotationAdded(evt *ResponsesStreamEvent, state *ResponsesEventToChatState) []ChatCompletionsChunk {
	if evt == nil || evt.Annotation == nil {
		return nil
	}
	chatAnn, ok := responsesAnnotationToChat(*evt.Annotation, state.textPartOffsets[[2]int{evt.OutputIndex, evt.ContentIndex}])
	if !ok {
		return nil
	}
	return []ChatCompletionsChunk{makeChatDeltaChunk(state, ChatDelta{
		Annotations: []ChatAnnotation{chatAnn},
	})}
}

func responsesAnnotationToChat(ann ResponsesAnnotation, runeOffset int) (ChatAnnotation, bool) {
	if ann.Type != "url_citation" || strings.TrimSpace(ann.URL) == "" {
		return ChatAnnotation{}, false
	}
	startIdx := ann.StartIndex
	endIdx := ann.EndIndex
	if runeOffset > 0 && (startIdx > 0 || endIdx > 0) {
		startIdx += runeOffset
		endIdx += runeOffset
	}
	return ChatAnnotation{
		Type: "url_citation",
		URLCitation: &ChatURLCitation{
			URL:        ann.URL,
			Title:      ann.Title,
			StartIndex: startIdx,
			EndIndex:   endIdx,
		},
	}, true
}

// Chat exposes one append-only refusal, but snapshots can arrive interleaved
// and refer only to text from their own message.
type chatRefusalStream struct {
	sent  strings.Builder
	items map[int]*chatRefusalItem
}

type chatRefusalItem struct {
	chatRefusalSpan
	id    string
	text  strings.Builder
	parts map[int]*chatRefusalSpan
}

type chatRefusalSpan struct {
	start int // byte offset in chatRefusalItem.text
	done  bool
}

func (stream *chatRefusalStream) spanFor(evt *ResponsesStreamEvent) *chatRefusalSpan {
	id := evt.ItemID
	if evt.Item != nil && evt.Item.ID != "" {
		id = evt.Item.ID
	}
	item := stream.items[evt.OutputIndex]
	if item == nil || (id != "" && item.id != "" && item.id != id) {
		item = &chatRefusalItem{parts: make(map[int]*chatRefusalSpan)}
		stream.items[evt.OutputIndex] = item
	}
	if item.id == "" {
		item.id = id
	}

	// An item snapshot may omit non-refusal parts and renumber the rest.
	// Match it against the whole message, not individual content indices.
	if evt.Type == "response.output_item.done" {
		return &item.chatRefusalSpan
	}
	if item.done {
		return nil
	}
	if item.parts[evt.ContentIndex] == nil {
		item.parts[evt.ContentIndex] = &chatRefusalSpan{start: item.text.Len()}
	}
	return item.parts[evt.ContentIndex]
}

func resToChatRefusal(evt *ResponsesStreamEvent, state *ResponsesEventToChatState, text string) []ChatCompletionsChunk {
	if state.Finalized || text == "" {
		return nil
	}
	text = state.refusal.append(evt, text)
	if text == "" {
		return nil
	}
	return []ChatCompletionsChunk{makeChatDeltaChunk(state, ChatDelta{Refusal: &text})}
}

func (stream *chatRefusalStream) append(evt *ResponsesStreamEvent, text string) string {
	if text == "" {
		return ""
	}
	if stream.items == nil {
		stream.items = make(map[int]*chatRefusalItem)
	}
	span := stream.spanFor(evt)
	if span == nil {
		return ""
	}
	item := stream.items[evt.OutputIndex]
	if evt.Type == "response.refusal.delta" {
		if span.done {
			return ""
		}
	} else {
		tail, ok := strings.CutPrefix(text, item.text.String()[span.start:])
		if !ok {
			return ""
		}
		span.done = true
		if tail == "" {
			return ""
		}
		text = tail
	}
	_, _ = stream.sent.WriteString(text)
	_, _ = item.text.WriteString(text)
	return text
}

func chatRefusalText(items ...ResponsesOutput) string {
	var refusal strings.Builder
	for _, item := range items {
		if item.Type != "message" {
			continue
		}
		for _, part := range item.Content {
			if part.Type == "refusal" {
				_, _ = refusal.WriteString(part.Refusal)
			}
		}
	}
	return refusal.String()
}

func resToChatHandleOutputItemDone(evt *ResponsesStreamEvent, state *ResponsesEventToChatState) []ChatCompletionsChunk {
	if evt.Item != nil && evt.Item.Type == "message" {
		return resToChatRefusal(evt, state, chatRefusalText(*evt.Item))
	}
	return nil
}

func resToChatHandleOutputItemAdded(evt *ResponsesStreamEvent, state *ResponsesEventToChatState) []ChatCompletionsChunk {
	// function_call 与 custom_tool_call（custom/freeform 工具）均按工具调用注册，
	// 以便后续 *_input.delta / *_arguments.delta 能映射到正确的工具索引。
	if evt.Item == nil || (evt.Item.Type != "function_call" && evt.Item.Type != "custom_tool_call") {
		return nil
	}

	state.SawToolCall = true
	idx := state.NextToolCallIndex
	state.OutputIndexToToolIndex[evt.OutputIndex] = idx
	state.NextToolCallIndex++

	return []ChatCompletionsChunk{makeChatDeltaChunk(state, ChatDelta{
		ToolCalls: []ChatToolCall{{
			Index: &idx,
			ID:    evt.Item.CallID,
			Type:  "function",
			Function: ChatFunctionCall{
				Name: evt.Item.Name,
			},
		}},
	})}
}

func resToChatHandleFuncArgsDelta(evt *ResponsesStreamEvent, state *ResponsesEventToChatState) []ChatCompletionsChunk {
	if evt.Delta == "" {
		return nil
	}

	idx, ok := state.OutputIndexToToolIndex[evt.OutputIndex]
	if !ok {
		return nil
	}
	state.OutputIndexToArguments[evt.OutputIndex] += evt.Delta

	return []ChatCompletionsChunk{makeChatDeltaChunk(state, ChatDelta{
		ToolCalls: []ChatToolCall{{
			Index: &idx,
			Function: ChatFunctionCall{
				Arguments: evt.Delta,
			},
		}},
	})}
}

func resToChatHandleFuncArgsDone(evt *ResponsesStreamEvent, state *ResponsesEventToChatState) []ChatCompletionsChunk {
	idx, ok := state.OutputIndexToToolIndex[evt.OutputIndex]
	if !ok {
		return nil
	}

	completed := evt.Arguments
	if evt.Type == "response.custom_tool_call_input.done" {
		completed = evt.Input
	}
	current := state.OutputIndexToArguments[evt.OutputIndex]
	if completed == "" || !strings.HasPrefix(completed, current) || completed == current {
		return nil
	}

	remainder := completed[len(current):]
	state.OutputIndexToArguments[evt.OutputIndex] = completed
	return []ChatCompletionsChunk{makeChatDeltaChunk(state, ChatDelta{
		ToolCalls: []ChatToolCall{{
			Index: &idx,
			Function: ChatFunctionCall{
				Arguments: remainder,
			},
		}},
	})}
}

func resToChatHandleReasoningDelta(evt *ResponsesStreamEvent, state *ResponsesEventToChatState) []ChatCompletionsChunk {
	if evt.Delta == "" {
		return nil
	}
	reasoning := evt.Delta
	return []ChatCompletionsChunk{makeChatDeltaChunk(state, ChatDelta{ReasoningContent: &reasoning})}
}

func resToChatHandleCompleted(evt *ResponsesStreamEvent, state *ResponsesEventToChatState) []ChatCompletionsChunk {
	if state.Finalized {
		return nil
	}
	state.Finalized = true
	finishReason := "stop"

	if evt.Usage != nil {
		state.Usage = chatUsageFromResponsesUsage(evt.Usage)
	}
	if evt.Response != nil {
		if evt.Response.Usage != nil {
			state.Usage = chatUsageFromResponsesUsage(evt.Response.Usage)
		}
		if evt.Response.ServiceTier != "" {
			state.ServiceTier = evt.Response.ServiceTier
		}

		switch evt.Response.Status {
		case "incomplete":
			if evt.Response.IncompleteDetails != nil {
				switch evt.Response.IncompleteDetails.Reason {
				case "max_output_tokens":
					finishReason = "length"
				case "content_filter":
					finishReason = "content_filter"
				}
			}
		case "completed":
			if state.SawToolCall {
				finishReason = "tool_calls"
			}
		}
	} else if state.SawToolCall {
		finishReason = "tool_calls"
	}

	var chunks []ChatCompletionsChunk
	if evt.Response != nil && evt.Type != "response.failed" {
		sent := state.refusal.sent.String()
		if tail, ok := strings.CutPrefix(chatRefusalText(evt.Response.Output...), sent); ok && tail != "" {
			chunks = append(chunks, makeChatDeltaChunk(state, ChatDelta{Refusal: &tail}))
		}
	}
	chunks = append(chunks, makeChatFinishChunk(state, finishReason))

	if state.IncludeUsage && state.Usage != nil {
		chunks = append(chunks, ChatCompletionsChunk{
			ID:          state.ID,
			Object:      "chat.completion.chunk",
			Created:     state.Created,
			Model:       state.Model,
			ServiceTier: state.ServiceTier,
			Choices:     []ChatChunkChoice{},
			Usage:       state.Usage,
		})
	}

	return chunks
}

func chatUsageFromResponsesUsage(u *ResponsesUsage) *ChatUsage {
	if u == nil {
		return nil
	}
	usage := &ChatUsage{
		PromptTokens:     u.InputTokens,
		CompletionTokens: u.OutputTokens,
		TotalTokens:      u.InputTokens + u.OutputTokens,
	}
	usage.PromptTokensDetails = promptDetailsFromResponses(u.InputTokensDetails)
	if u.CacheCreationInputTokens > 0 {
		if usage.PromptTokensDetails == nil {
			usage.PromptTokensDetails = &ChatTokenDetails{}
		}
		if usage.PromptTokensDetails.CacheWriteTokens == 0 && usage.PromptTokensDetails.CacheCreationTokens == 0 {
			usage.PromptTokensDetails.CacheWriteTokens = u.CacheCreationInputTokens
			usage.PromptTokensDetails.CacheCreationTokens = u.CacheCreationInputTokens
		}
	}
	usage.CompletionTokensDetails = completionDetailsFromResponses(u.OutputTokensDetails)
	return usage
}

// promptDetailsFromResponses maps Responses-API input_tokens_details into a
// Chat-Completions prompt_tokens_details. Returns nil when nothing would be
// emitted, so upstreams that do not break down prompt usage stay clean.
func promptDetailsFromResponses(src *ResponsesInputTokensDetails) *ChatTokenDetails {
	if src == nil {
		return nil
	}
	if src.CachedTokens == 0 && src.AudioTokens == 0 && src.CacheCreationTokens == 0 && src.CacheWriteTokens == 0 {
		return nil
	}
	return &ChatTokenDetails{
		CachedTokens:        src.CachedTokens,
		AudioTokens:         src.AudioTokens,
		CacheCreationTokens: src.CacheCreationTokens,
		CacheWriteTokens:    src.CacheWriteTokens,
	}
}

// completionDetailsFromResponses maps Responses-API output_tokens_details
// into a Chat-Completions completion_tokens_details. Mirrors the OpenAI
// official CompletionUsage schema: reasoning_tokens, audio_tokens, and
// the predicted-outputs accepted/rejected counts. Returns nil when nothing
// would be emitted so non-reasoning, non-audio responses stay clean.
func completionDetailsFromResponses(src *ResponsesOutputTokensDetails) *ChatTokenDetails {
	if src == nil {
		return nil
	}
	if src.ReasoningTokens == 0 && src.AudioTokens == 0 &&
		src.AcceptedPredictionTokens == 0 && src.RejectedPredictionTokens == 0 {
		return nil
	}
	return &ChatTokenDetails{
		ReasoningTokens:          src.ReasoningTokens,
		AudioTokens:              src.AudioTokens,
		AcceptedPredictionTokens: src.AcceptedPredictionTokens,
		RejectedPredictionTokens: src.RejectedPredictionTokens,
	}
}

func makeChatDeltaChunk(state *ResponsesEventToChatState, delta ChatDelta) ChatCompletionsChunk {
	return ChatCompletionsChunk{
		ID:          state.ID,
		Object:      "chat.completion.chunk",
		Created:     state.Created,
		Model:       state.Model,
		ServiceTier: state.ServiceTier,
		Choices: []ChatChunkChoice{{
			Index:        0,
			Delta:        delta,
			FinishReason: nil,
		}},
	}
}

func makeChatFinishChunk(state *ResponsesEventToChatState, finishReason string) ChatCompletionsChunk {
	return ChatCompletionsChunk{
		ID:          state.ID,
		Object:      "chat.completion.chunk",
		Created:     state.Created,
		Model:       state.Model,
		ServiceTier: state.ServiceTier,
		Choices: []ChatChunkChoice{{
			Index:        0,
			Delta:        ChatDelta{},
			FinishReason: &finishReason,
		}},
	}
}

// generateChatCmplID returns a "chatcmpl-" prefixed random hex ID.
func generateChatCmplID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return "chatcmpl-" + hex.EncodeToString(b)
}

// ---------------------------------------------------------------------------
// BufferedResponseAccumulator: accumulates SSE delta events for non-streaming
// paths where the terminal event may have empty output.
// ---------------------------------------------------------------------------

type bufferedFuncCall struct {
	ItemID                string
	OutputIndex           int
	ItemType              string // "function_call" | "custom_tool_call"
	CallID                string
	Name                  string
	Namespace             string
	EncryptedFunctionArgs json.RawMessage
	EncryptedContent      string
	Args                  strings.Builder
}

// BufferedResponseAccumulator collects content from Responses SSE delta events
// so that non-streaming handlers can reconstruct output when the terminal event
// (response.completed / response.done) carries an empty output array.
type BufferedResponseAccumulator struct {
	text                 strings.Builder
	refusal              chatRefusalStream
	reasoning            strings.Builder
	funcCalls            []*bufferedFuncCall
	outputIndexToFuncIdx map[int]int
}

// NewBufferedResponseAccumulator returns an initialised accumulator.
func NewBufferedResponseAccumulator() *BufferedResponseAccumulator {
	return &BufferedResponseAccumulator{
		outputIndexToFuncIdx: make(map[int]int),
	}
}

// ProcessEvent inspects a single Responses SSE event and accumulates any
// content it carries. Only delta events that contribute to the final output
// are handled; all other event types are silently ignored.
func (a *BufferedResponseAccumulator) ProcessEvent(event *ResponsesStreamEvent) {
	switch event.Type {
	case "response.output_text.delta":
		if event.Delta != "" {
			_, _ = a.text.WriteString(event.Delta)
		}
	case "response.refusal.delta":
		a.refusal.append(event, event.Delta)
	case "response.refusal.done":
		a.refusal.append(event, event.Refusal)
	case "response.content_part.done":
		if event.Part != nil && event.Part.Type == "refusal" {
			a.refusal.append(event, event.Part.Refusal)
		}
	case "response.output_item.added", "response.output_item.done":
		item := event.Item
		if item == nil {
			return
		}
		if item.Type == "message" && event.Type == "response.output_item.done" {
			a.refusal.append(event, chatRefusalText(*item))
		}
		if item.Type != "function_call" && item.Type != "custom_tool_call" {
			return
		}
		idx, exists := a.outputIndexToFuncIdx[event.OutputIndex]
		if !exists {
			idx = len(a.funcCalls)
			a.outputIndexToFuncIdx[event.OutputIndex] = idx
			a.funcCalls = append(a.funcCalls, &bufferedFuncCall{
				ItemID: item.ID, OutputIndex: event.OutputIndex, ItemType: item.Type, CallID: item.CallID,
				Name: item.Name, Namespace: item.Namespace,
				EncryptedFunctionArgs: item.EncryptedFunctionArgs, EncryptedContent: item.EncryptedContent,
			})
		}
		if event.Type == "response.output_item.done" {
			call := a.funcCalls[idx]
			if call.ItemType != item.Type || (call.CallID != "" && item.CallID != "" && call.CallID != item.CallID) {
				return
			}
			completed := item.Arguments
			if item.Type == "custom_tool_call" {
				completed = item.Input
			}
			if completed != "" {
				call.Args.Reset()
				_, _ = call.Args.WriteString(completed)
			}
		}
	case "response.function_call_arguments.delta", "response.custom_tool_call_input.delta":
		if event.Delta != "" {
			if idx, ok := a.outputIndexToFuncIdx[event.OutputIndex]; ok {
				_, _ = a.funcCalls[idx].Args.WriteString(event.Delta)
			}
		}
	case "response.function_call_arguments.done", "response.custom_tool_call_input.done":
		completed := event.Arguments
		if event.Type == "response.custom_tool_call_input.done" {
			completed = event.Input
		}
		if completed != "" {
			if idx, ok := a.outputIndexToFuncIdx[event.OutputIndex]; ok {
				call := a.funcCalls[idx]
				if event.CallID != "" && call.CallID != "" && event.CallID != call.CallID {
					return
				}
				call.Args.Reset()
				_, _ = call.Args.WriteString(completed)
			}
		}
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		if event.Delta != "" {
			_, _ = a.reasoning.WriteString(event.Delta)
		}
	}
}

// HasContent reports whether any content has been accumulated.
func (a *BufferedResponseAccumulator) HasContent() bool {
	return a.text.Len() > 0 || a.refusal.sent.Len() > 0 || len(a.funcCalls) > 0 || a.reasoning.Len() > 0
}

// PartialOutputs indexes refusal and custom input by the upstream output_index
// so a raw done item for a different output cannot hide them.
func (a *BufferedResponseAccumulator) PartialOutputs() map[int]ResponsesOutput {
	if a == nil || (len(a.refusal.items) == 0 && len(a.funcCalls) == 0) {
		return nil
	}
	items := make(map[int]ResponsesOutput)
	for index, item := range a.refusal.items {
		if item.text.Len() == 0 {
			continue
		}
		items[index] = ResponsesOutput{Type: "message", ID: item.id, Role: "assistant", Content: []ResponsesContentPart{{
			Type: "refusal", Refusal: item.text.String(),
		}}}
	}
	for _, call := range a.funcCalls {
		if call.ItemType == "custom_tool_call" {
			items[call.OutputIndex] = call.customOutput()
		}
	}
	return items
}

func (c *bufferedFuncCall) customOutput() ResponsesOutput {
	return ResponsesOutput{
		Type: c.ItemType, ID: c.ItemID, CallID: c.CallID, Name: c.Name,
		Namespace: c.Namespace, EncryptedContent: c.EncryptedContent, Input: c.Args.String(),
	}
}

// BuildOutput constructs a []ResponsesOutput from the accumulated delta
// content. The order matches what ResponsesToChatCompletions expects:
// reasoning → message → function_calls.
func (a *BufferedResponseAccumulator) BuildOutput() []ResponsesOutput {
	var out []ResponsesOutput

	if a.reasoning.Len() > 0 {
		out = append(out, ResponsesOutput{
			Type: "reasoning",
			Summary: []ResponsesSummary{{
				Type: "summary_text",
				Text: a.reasoning.String(),
			}},
		})
	}

	if a.text.Len() > 0 || a.refusal.sent.Len() > 0 {
		var content []ResponsesContentPart
		if a.text.Len() > 0 {
			content = append(content, ResponsesContentPart{Type: "output_text", Text: a.text.String()})
		}
		if a.refusal.sent.Len() > 0 {
			content = append(content, ResponsesContentPart{Type: "refusal", Refusal: a.refusal.sent.String()})
		}
		out = append(out, ResponsesOutput{
			Type:    "message",
			Role:    "assistant",
			Content: content,
		})
	}

	for i := range a.funcCalls {
		if a.funcCalls[i].ItemType == "custom_tool_call" {
			out = append(out, a.funcCalls[i].customOutput())
			continue
		}
		out = append(out, ResponsesOutput{
			Type:                  "function_call",
			CallID:                a.funcCalls[i].CallID,
			Name:                  a.funcCalls[i].Name,
			Namespace:             a.funcCalls[i].Namespace,
			EncryptedFunctionArgs: a.funcCalls[i].EncryptedFunctionArgs,
			EncryptedContent:      a.funcCalls[i].EncryptedContent,
			Arguments:             a.funcCalls[i].Args.String(),
		})
	}

	return out
}

// SupplementResponseOutput fills resp.Output from accumulated stream content
// when the terminal event delivered an empty output array. It also fills empty
// function-call arguments, custom_tool_call inputs, text, and refusal from
// accumulated stream events.
func (a *BufferedResponseAccumulator) SupplementResponseOutput(resp *ResponsesResponse) {
	if resp == nil {
		return
	}
	if len(resp.Output) == 0 {
		if a.HasContent() {
			resp.Output = a.BuildOutput()
		}
		return
	}

	// The terminal event can carry a non-empty output array whose message has
	// no usable text. Trusting it as-is silently drops the text that already
	// streamed: the client gets an empty reply while usage still bills the
	// terminal output_tokens. Refill it from the accumulated deltas; non-empty
	// terminal text stays authoritative.
	if a.text.Len() > 0 && !responsesOutputHasText(resp.Output) {
		if !fillResponsesOutputText(resp.Output, a.text.String()) {
			resp.Output = append(resp.Output, ResponsesOutput{
				Type: "message",
				Role: "assistant",
				Content: []ResponsesContentPart{{
					Type: "output_text",
					Text: a.text.String(),
				}},
			})
		}
	}

	if a.refusal.sent.Len() > 0 && !responsesOutputHasRefusal(resp.Output) {
		if !fillResponsesOutputRefusal(resp.Output, a.refusal.sent.String()) {
			resp.Output = append(resp.Output, ResponsesOutput{
				Type: "message",
				Role: "assistant",
				Content: []ResponsesContentPart{{
					Type:    "refusal",
					Refusal: a.refusal.sent.String(),
				}},
			})
		}
	}

	for outputIndex := range resp.Output {
		item := &resp.Output[outputIndex]
		var target *string
		switch item.Type {
		case "custom_tool_call":
			target = &item.Input
		case "function_call":
			target = &item.Arguments
		default:
			continue
		}
		if *target != "" {
			continue
		}
		// 终态可能裁掉前面的调用，只有缺少 ID 时下标才可用于回填。
		var match *bufferedFuncCall
		for _, call := range a.funcCalls {
			if call.ItemType != item.Type {
				continue
			}
			if item.CallID != "" && call.CallID != "" {
				if item.CallID == call.CallID {
					match = call
					break
				}
			} else if call.OutputIndex == outputIndex {
				match = call
			}
		}
		if match != nil {
			*target = match.Args.String()
		}
	}
}

func responsesOutputHasRefusal(output []ResponsesOutput) bool {
	for i := range output {
		if output[i].Type != "message" {
			continue
		}
		for _, part := range output[i].Content {
			if part.Type == "refusal" && strings.TrimSpace(part.Refusal) != "" {
				return true
			}
		}
	}
	return false
}

func fillResponsesOutputRefusal(output []ResponsesOutput, refusal string) bool {
	for i := range output {
		if output[i].Type != "message" {
			continue
		}
		for j := range output[i].Content {
			if output[i].Content[j].Type != "refusal" {
				continue
			}
			if strings.TrimSpace(output[i].Content[j].Refusal) == "" {
				output[i].Content[j].Refusal = refusal
				return true
			}
		}
		output[i].Content = append(output[i].Content, ResponsesContentPart{
			Type:    "refusal",
			Refusal: refusal,
		})
		return true
	}
	return false
}

// responsesOutputHasText reports whether the terminal output already carries
// usable message text. Whitespace-only text does not count.
func responsesOutputHasText(output []ResponsesOutput) bool {
	for i := range output {
		if output[i].Type != "message" {
			continue
		}
		for _, part := range output[i].Content {
			if part.Type == "output_text" && strings.TrimSpace(part.Text) != "" {
				return true
			}
		}
	}
	return false
}

// fillResponsesOutputText writes text into the first empty output_text part of
// the first message item, adding an output_text part when that message has
// none. It returns false when the output holds no message item, leaving the
// caller to append one.
func fillResponsesOutputText(output []ResponsesOutput, text string) bool {
	for i := range output {
		if output[i].Type != "message" {
			continue
		}
		for j := range output[i].Content {
			if output[i].Content[j].Type != "output_text" {
				continue
			}
			if strings.TrimSpace(output[i].Content[j].Text) == "" {
				output[i].Content[j].Text = text
				return true
			}
		}
		output[i].Content = append(output[i].Content, ResponsesContentPart{
			Type: "output_text",
			Text: text,
		})
		return true
	}
	return false
}
