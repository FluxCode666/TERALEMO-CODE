package service

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const (
	openAIAgentEncryptedContentPlaceholder = "[Encrypted content from another upstream account cannot be read on the current account. Please ask the sender to resend it in plaintext if needed.]"
	openAIAgentEncryptedLineageKeyPrefix   = "agent_enc"
)

// openAIAgentEncryptedLineageSessionKey scopes rejected agent ciphertext digests
// to (group, account, session) without changing the OpenAIWSStateStore interface.
func openAIAgentEncryptedLineageSessionKey(sessionHash string, accountID int64) string {
	sessionHash = strings.TrimSpace(sessionHash)
	if sessionHash == "" || accountID <= 0 {
		return ""
	}
	return fmt.Sprintf("%s:%d:%s", openAIAgentEncryptedLineageKeyPrefix, accountID, sessionHash)
}

func isOpenAIEncryptedFunctionOutputMessage(msg string) bool {
	lower := strings.ToLower(strings.TrimSpace(msg))
	if lower == "" {
		return false
	}
	return strings.Contains(lower, "encrypted function output") &&
		(strings.Contains(lower, "could not be decrypted") ||
			strings.Contains(lower, "could not be decoded"))
}

func parseOpenAIInputItemParamIndex(param string) (int, bool) {
	param = strings.TrimSpace(param)
	var numStr string
	switch {
	case strings.HasPrefix(param, "input[") && strings.HasSuffix(param, "]"):
		numStr = param[len("input[") : len(param)-1]
	case strings.HasPrefix(param, "input."):
		numStr = param[len("input."):]
	default:
		return 0, false
	}
	if numStr == "" {
		return 0, false
	}
	idx, err := strconv.Atoi(numStr)
	if err != nil || idx < 0 {
		return 0, false
	}
	return idx, true
}

// isLikelyPlaintextAgentEncryptedContent stays conservative: only characters
// outside ASCII letters, digits, and -_+/=.: mark plaintext.
func isLikelyPlaintextAgentEncryptedContent(value string) bool {
	return apicompat.IsLikelyPlaintextAgentEncryptedContent(value)
}

func bytesMayContainAgentEncryptedContent(payload []byte) bool {
	if len(payload) == 0 {
		return false
	}
	if bytes.Contains(payload, []byte("encrypted_function_args")) {
		return true
	}
	if bytes.Contains(payload, []byte("encrypted_content")) &&
		(bytes.Contains(payload, []byte("agent_message")) ||
			bytes.Contains(payload, []byte("function_call_output")) ||
			bytes.Contains(payload, []byte("custom_tool_call_output"))) {
		return true
	}
	return jsonMayEscapePlainASCII(payload)
}

func gjsonArrayHasEncryptedContentPart(arr gjson.Result) bool {
	if !arr.IsArray() {
		return false
	}
	found := false
	arr.ForEach(func(_, part gjson.Result) bool {
		if !part.IsObject() {
			return true
		}
		if strings.TrimSpace(part.Get("type").String()) != "encrypted_content" {
			return true
		}
		ec := part.Get("encrypted_content")
		if ec.Type == gjson.String && ec.String() != "" {
			found = true
			return false
		}
		return true
	})
	return found
}

func gjsonEncryptedFunctionArgNames(item gjson.Result) []string {
	args := item.Get("encrypted_function_args")
	if !args.IsArray() {
		return nil
	}
	var names []string
	args.ForEach(func(_, v gjson.Result) bool {
		if v.Type == gjson.String {
			if name := strings.TrimSpace(v.String()); name != "" {
				names = append(names, name)
			}
		}
		return true
	})
	return names
}

func openAIInputItemHasAgentEncryptedContent(item gjson.Result) bool {
	if !item.IsObject() {
		return false
	}
	switch strings.TrimSpace(item.Get("type").String()) {
	case "agent_message":
		return gjsonArrayHasEncryptedContentPart(item.Get("content"))
	case "function_call_output", "custom_tool_call_output":
		return gjsonArrayHasEncryptedContentPart(item.Get("output"))
	case "function_call":
		return len(gjsonEncryptedFunctionArgNames(item)) > 0
	default:
		return false
	}
}

func gjsonArrayMatchesAgentEncryptedDigests(arr gjson.Result, invalid map[string]struct{}) bool {
	if !arr.IsArray() {
		return false
	}
	hit := false
	arr.ForEach(func(_, part gjson.Result) bool {
		if !part.IsObject() || strings.TrimSpace(part.Get("type").String()) != "encrypted_content" {
			return true
		}
		ec := part.Get("encrypted_content")
		if ec.Type != gjson.String || ec.String() == "" {
			return true
		}
		if _, ok := invalid[openAIEncryptedContentDigest(ec.String())]; ok {
			hit = true
			return false
		}
		return true
	})
	return hit
}

func decodeFunctionCallArgumentsObject(argsRaw string) map[string]any {
	if strings.TrimSpace(argsRaw) == "" {
		return nil
	}
	var parsed map[string]any
	if err := decodeOpenAIJSONUseNumber([]byte(argsRaw), &parsed); err != nil {
		return nil
	}
	return parsed
}

func openAIFunctionCallEncryptedDigests(callID, encryptedContent string, argNames []string, argsMap map[string]any) []string {
	digests := make([]string, 0, len(argNames)+1)
	if encryptedContent != "" {
		digests = append(digests, openAIEncryptedContentDigest("fc_ec:"+encryptedContent))
	}
	callID = strings.TrimSpace(callID)
	for _, argName := range argNames {
		valRaw := ""
		if argsMap != nil {
			if val, exists := argsMap[argName]; exists {
				if b, err := json.Marshal(val); err == nil {
					valRaw = string(b)
				}
			}
		}
		digests = append(digests, openAIEncryptedContentDigest("fc_arg:"+callID+":"+argName+":"+valRaw))
	}
	return digests
}

func openAIInputItemMatchesAgentEncryptedDigests(item gjson.Result, invalid map[string]struct{}) bool {
	if !item.IsObject() {
		return false
	}
	switch strings.TrimSpace(item.Get("type").String()) {
	case "agent_message":
		return gjsonArrayMatchesAgentEncryptedDigests(item.Get("content"), invalid)
	case "function_call_output", "custom_tool_call_output":
		return gjsonArrayMatchesAgentEncryptedDigests(item.Get("output"), invalid)
	case "function_call":
		argNames := gjsonEncryptedFunctionArgNames(item)
		if len(argNames) == 0 {
			return false
		}
		ec := ""
		if ecField := item.Get("encrypted_content"); ecField.Type == gjson.String {
			ec = ecField.String()
		}
		if ec != "" {
			if _, ok := invalid[openAIEncryptedContentDigest("fc_ec:"+ec)]; ok {
				return true
			}
		}
		argsMap := decodeFunctionCallArgumentsObject(item.Get("arguments").String())
		digests := openAIFunctionCallEncryptedDigests(item.Get("call_id").String(), "", argNames, argsMap)
		for _, d := range digests {
			if _, ok := invalid[d]; ok {
				return true
			}
		}
		return false
	default:
		return false
	}
}

// openAIRawPayloadHasAgentEncryptedContent probes payload using zero-copy gjson
// views so requests without agent ciphertext skip full JSON decoding.
func openAIRawPayloadHasAgentEncryptedContent(payload []byte, invalid map[string]struct{}) bool {
	if !bytesMayContainAgentEncryptedContent(payload) {
		return false
	}
	input := gjson.Get(openAIWSPayloadStringView(payload), "input")
	if !input.Exists() {
		return false
	}
	check := openAIInputItemHasAgentEncryptedContent
	if len(invalid) > 0 {
		check = func(item gjson.Result) bool {
			return openAIInputItemMatchesAgentEncryptedDigests(item, invalid)
		}
	}
	if input.IsArray() {
		hit := false
		input.ForEach(func(_, item gjson.Result) bool {
			hit = check(item)
			return !hit
		})
		return hit
	}
	return input.IsObject() && check(input)
}

func openAIAgentTaskHasEncryptedContent(payload, reqBody []byte) bool {
	param := firstNonEmptyString(gjson.GetBytes(payload, "error.param").String(), gjson.GetBytes(payload, "response.error.param").String(), gjson.GetBytes(payload, "param").String())
	idx, ok := parseOpenAIInputItemParamIndex(param)
	if !ok || !bytesMayContainAgentEncryptedContent(reqBody) {
		return false
	}
	input := gjson.Get(openAIWSPayloadStringView(reqBody), "input")
	if input.IsArray() {
		return openAIInputItemHasAgentEncryptedContent(input.Get(strconv.Itoa(idx)))
	}
	return idx == 0 && input.IsObject() && openAIInputItemHasAgentEncryptedContent(input)
}

func agentEncStringSlice(raw any) []string {
	items, ok := raw.([]any)
	if !ok {
		if strs, ok := raw.([]string); ok {
			return strs
		}
		return nil
	}
	names := make([]string, 0, len(items))
	for _, entry := range items {
		if s, ok := entry.(string); ok {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				names = append(names, trimmed)
			}
		}
	}
	return names
}

func rewriteAgentEncryptedContentParts(parts []any, invalid map[string]struct{}) (rewritten int, digests []string, changed bool) {
	for i, rawPart := range parts {
		part, ok := rawPart.(map[string]any)
		if !ok {
			continue
		}
		partType, _ := part["type"].(string)
		if strings.TrimSpace(partType) != "encrypted_content" {
			continue
		}
		content, ok := part["encrypted_content"].(string)
		if !ok || content == "" {
			continue
		}
		digest := openAIEncryptedContentDigest(content)
		if len(invalid) > 0 {
			if _, hit := invalid[digest]; !hit {
				continue
			}
		}
		text := openAIAgentEncryptedContentPlaceholder
		if isLikelyPlaintextAgentEncryptedContent(content) {
			text = content
		}
		parts[i] = map[string]any{
			"type": "input_text",
			"text": text,
		}
		digests = append(digests, digest)
		rewritten++
		changed = true
	}
	return rewritten, digests, changed
}

func rewriteOpenAIAgentEncryptedContentInItem(item map[string]any, invalid map[string]struct{}) (rewritten int, digests []string, changed bool) {
	if item == nil {
		return 0, nil, false
	}
	itemType, _ := item["type"].(string)
	switch strings.TrimSpace(itemType) {
	case "agent_message":
		parts, ok := item["content"].([]any)
		if !ok {
			return 0, nil, false
		}
		return rewriteAgentEncryptedContentParts(parts, invalid)
	case "function_call_output", "custom_tool_call_output":
		parts, ok := item["output"].([]any)
		if !ok {
			return 0, nil, false
		}
		return rewriteAgentEncryptedContentParts(parts, invalid)
	case "function_call":
		argNames := agentEncStringSlice(item["encrypted_function_args"])
		if len(argNames) == 0 {
			return 0, nil, false
		}
		callID, _ := item["call_id"].(string)
		ec, _ := item["encrypted_content"].(string)
		argsRaw, _ := item["arguments"].(string)
		argsMap := decodeFunctionCallArgumentsObject(argsRaw)
		itemDigests := openAIFunctionCallEncryptedDigests(callID, ec, argNames, argsMap)
		if len(invalid) > 0 {
			hit := false
			for _, d := range itemDigests {
				if _, ok := invalid[d]; ok {
					hit = true
					break
				}
			}
			if !hit {
				return 0, nil, false
			}
		}
		replacedArgs := 0
		if argsMap != nil {
			for _, argName := range argNames {
				if _, exists := argsMap[argName]; exists {
					argsMap[argName] = openAIAgentEncryptedContentPlaceholder
					replacedArgs++
				}
			}
			if replacedArgs > 0 {
				marshaled, err := marshalOpenAIUpstreamJSON(argsMap)
				if err != nil {
					return 0, nil, false
				}
				item["arguments"] = string(marshaled)
			}
		}
		item["encrypted_function_args"] = []string{}
		strippedEC := 0
		if _, hasEC := item["encrypted_content"]; hasEC {
			delete(item, "encrypted_content")
			strippedEC = 1
		}
		rewritten = replacedArgs + strippedEC
		if rewritten == 0 {
			rewritten = 1
		}
		return rewritten, itemDigests, true
	default:
		return 0, nil, false
	}
}

func rewriteOpenAIAgentEncryptedContentRaw(payload []byte, invalid map[string]struct{}) ([]byte, int, []string, error) {
	if !openAIRawPayloadHasAgentEncryptedContent(payload, invalid) {
		return payload, 0, nil, nil
	}
	var decoded map[string]any
	if err := decodeOpenAIJSONUseNumber(payload, &decoded); err != nil {
		return payload, 0, nil, err
	}
	inputValue, exists := decoded["input"]
	if !exists {
		return payload, 0, nil, nil
	}
	totalRewritten := 0
	var digests []string
	switch input := inputValue.(type) {
	case []any:
		for _, rawItem := range input {
			if item, ok := rawItem.(map[string]any); ok {
				r, d, changed := rewriteOpenAIAgentEncryptedContentInItem(item, invalid)
				if changed {
					totalRewritten += r
					digests = append(digests, d...)
				}
			}
		}
	case map[string]any:
		r, d, changed := rewriteOpenAIAgentEncryptedContentInItem(input, invalid)
		if changed {
			totalRewritten += r
			digests = append(digests, d...)
		}
	}
	if totalRewritten == 0 {
		return payload, 0, nil, nil
	}
	rebuilt, err := marshalOpenAIUpstreamJSON(decoded)
	if err != nil {
		return payload, 0, nil, err
	}
	return rebuilt, totalRewritten, digests, nil
}

func (s *OpenAIGatewayService) rewriteAgentEncryptedContentFromLineage(
	c *gin.Context,
	account *Account,
	stateStore OpenAIWSStateStore,
	groupID int64,
	lineageEntryBody []byte,
	lineageSessionHash *string,
	body []byte,
) ([]byte, int) {
	if s == nil || account == nil || stateStore == nil || len(body) == 0 {
		return body, 0
	}
	if !bytesMayContainAgentEncryptedContent(body) {
		return body, 0
	}
	if *lineageSessionHash == "" {
		*lineageSessionHash = s.GenerateSessionHash(c, lineageEntryBody)
	}
	agentKey := openAIAgentEncryptedLineageSessionKey(*lineageSessionHash, account.ID)
	if agentKey == "" {
		return body, 0
	}
	invalidDigests := stateStore.GetSessionInvalidEncryptedContentDigests(groupID, agentKey)
	if len(invalidDigests) == 0 {
		return body, 0
	}
	rewrittenBody, rewrittenParts, _, err := rewriteOpenAIAgentEncryptedContentRaw(body, invalidDigests)
	if err != nil || rewrittenParts == 0 {
		return body, 0
	}
	logger.LegacyPrintf(
		"service.openai_gateway",
		"[OpenAI] Pre-rewrote agent encrypted content from lineage (account_id=%d, rewritten_parts=%d)",
		account.ID, rewrittenParts,
	)
	return rewrittenBody, rewrittenParts
}

func (s *OpenAIGatewayService) recoverOpenAIAgentEncryptedContent(
	c *gin.Context,
	account *Account,
	body []byte,
	lineageEntryBody []byte,
	lineageGroupID int64,
	lineageSessionHash *string,
	statusCode int,
	upstreamRequestID string,
	kind string,
	reason string,
	usage *OpenAIUsage,
) ([]byte, bool, error) {
	rewrittenBody, rewrittenParts, digests, err := rewriteOpenAIAgentEncryptedContentRaw(body, nil)
	if err != nil {
		return body, false, fmt.Errorf("rewrite agent encrypted content retry body: %w", err)
	}
	if rewrittenParts == 0 {
		return body, false, nil
	}
	if len(digests) > 0 {
		if *lineageSessionHash == "" {
			*lineageSessionHash = s.GenerateSessionHash(c, lineageEntryBody)
		}
		if agentKey := openAIAgentEncryptedLineageSessionKey(*lineageSessionHash, account.ID); agentKey != "" {
			s.markOpenAIWSInvalidEncryptedContentLineage(lineageGroupID, agentKey, digests)
		}
	}
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
		ProxyID:            opsUpstreamProxyID(account),
		ProxyName:          opsUpstreamProxyName(account),
		Platform:           account.Platform,
		AccountID:          account.ID,
		AccountName:        account.Name,
		UpstreamStatusCode: statusCode,
		UpstreamRequestID:  strings.TrimSpace(upstreamRequestID),
		Kind:               kind,
		Message:            encryptedRetryUsageMessage(fmt.Sprintf("agent encrypted content unavailable (%s); account_id=%d rewritten_parts=%d", reason, account.ID, rewrittenParts), usage),
	})
	logger.LegacyPrintf(
		"service.openai_gateway",
		"[OpenAI] Retrying request once after agent encrypted content unavailable (account_id=%d, account=%s, reason=%s, rewritten_parts=%d)",
		account.ID, account.Name, reason, rewrittenParts,
	)
	return rewrittenBody, true, nil
}
