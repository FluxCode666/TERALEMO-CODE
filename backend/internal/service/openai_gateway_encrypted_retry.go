package service

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const openAIEncryptedContentReason GatewayFailureReason = "openai_encrypted_content"

var errRetryOpenAIEncryptedContent = errors.New("retry rewritten OpenAI encrypted content")

type openAIEncryptedContentRequestError struct{ error }

func (e *openAIEncryptedContentRequestError) Unwrap() error { return e.error }

func openAIEncryptedRequestError(err error, encrypted bool) error {
	if !encrypted || err == nil {
		return err
	}
	var failover *UpstreamFailoverError
	if errors.As(err, &failover) {
		failover.Scope = GatewayFailureScopeRequest
		failover.Reason = openAIEncryptedContentReason
		return err
	}
	return &openAIEncryptedContentRequestError{err}
}

type openAIEncryptedRetry struct {
	entryBody, body, agentBody []byte
	groupID                    int64
	sessionHash                string
	agentTried, reasoningTried bool
}

type openAIEncryptedRejection string

const (
	encryptedReasoning   openAIEncryptedRejection = "invalid_encrypted_content"
	encryptedAgentOutput openAIEncryptedRejection = "encrypted_function_output"
	encryptedAgentTask   openAIEncryptedRejection = "agent_task_unavailable"
)

func openAIEncryptedErrorCode(payload []byte) string {
	return strings.ToLower(strings.TrimSpace(firstNonEmptyString(
		gjson.GetBytes(payload, "error.code").String(),
		gjson.GetBytes(payload, "response.error.code").String(),
		gjson.GetBytes(payload, "code").String(),
		extractUpstreamErrorCode(payload),
	)))
}

func openAIStreamInvalidEncryptedContentEvent(payload []byte) bool {
	return openAIEncryptedErrorCode(payload) == "invalid_encrypted_content" || isOpenAIEncryptedFunctionOutputMessage(extractOpenAISSEErrorMessage(payload))
}

func (r *openAIEncryptedRetry) classify(payload []byte, message string) openAIEncryptedRejection {
	code := openAIEncryptedErrorCode(payload)
	if code == "codex_unsupported_capability" && strings.Contains(strings.ToLower(message), "agent_task_unavailable") {
		if r != nil && (openAIAgentTaskHasEncryptedContent(payload, r.body) || (r.agentTried && openAIAgentTaskHasEncryptedContent(payload, r.agentBody))) {
			return encryptedAgentTask
		}
		return ""
	}
	if isOpenAIEncryptedFunctionOutputMessage(message) {
		// Some providers use the same message for reasoning-only histories.
		// Classify against the original history even after a retry replaced its agent parts.
		if r == nil || r.agentTried || openAIRawPayloadHasAgentEncryptedContent(r.entryBody, nil) {
			return encryptedAgentOutput
		}
		return encryptedReasoning
	}
	if code == "invalid_encrypted_content" || (code == "thinking_signature_invalid" &&
		strings.Contains(message, "The encrypted content") && strings.Contains(message, "could not be verified") &&
		strings.Contains(message, "could not be decrypted or parsed")) {
		return encryptedReasoning
	}
	return ""
}

func isOpenAIEncryptedHTTPFailure(account *Account, status int, payload []byte, message string, request []byte) bool {
	if account == nil || account.Platform != PlatformOpenAI || status != http.StatusBadRequest {
		return false
	}
	retry := openAIEncryptedRetry{body: request, entryBody: request}
	return retry.classify(payload, message) != ""
}

func encryptedRetryUsageMessage(message string, usage *OpenAIUsage) string {
	if !openAIUsageHasTokens(usage) {
		return message
	}
	return fmt.Sprintf("%s input_tokens=%d output_tokens=%d", message, usage.InputTokens, usage.OutputTokens)
}

func (s *OpenAIGatewayService) recoverOpenAIEncryptedContent(c *gin.Context, account *Account, retry *openAIEncryptedRetry, rejection openAIEncryptedRejection, resp *http.Response, payload []byte, message string, usage *OpenAIUsage) error {
	if retry == nil || rejection == "" || account.Platform != PlatformOpenAI {
		return nil
	}
	requestID := resp.Header.Get("x-request-id")
	status := resp.StatusCode
	kind := "http_error"
	if status < http.StatusBadRequest {
		kind = "stream_failed"
		status = openAIStreamFailureStatus(payload, message)
	} else if parsed, ok := extractOpenAIUsageFromJSONBytes(payload); ok {
		usage = &parsed
	}
	if rejection != encryptedReasoning {
		if retry.agentTried {
			return nil
		}
		reason := string(rejection)
		if rejection == encryptedAgentOutput {
			reason = "http_encrypted_function_output"
			if kind == "stream_failed" {
				reason = "stream_encrypted_function_output"
			}
		}
		body, changed, err := s.recoverOpenAIAgentEncryptedContent(c, account, retry.body, retry.entryBody, retry.groupID, &retry.sessionHash, status, requestID, kind, reason, usage)
		if err != nil || !changed {
			return err
		}
		retry.agentTried = true
		retry.agentBody = retry.body
		retry.body = body
		return errRetryOpenAIEncryptedContent
	}
	if retry.reasoningTried || !openAIPayloadHasStrippableEncryptedContent(retry.body) {
		return nil
	}
	decoded, err := getOpenAIRequestBodyMap(c, retry.body)
	if err != nil || !trimOpenAIEncryptedReasoningItems(decoded) {
		return err
	}
	body, err := marshalOpenAIUpstreamJSON(decoded)
	if err != nil {
		return fmt.Errorf("serialize invalid_encrypted_content retry body: %w", err)
	}
	if digests := collectOpenAIEncryptedContentDigestsRaw(retry.entryBody); len(digests) > 0 {
		if retry.sessionHash == "" {
			retry.sessionHash = s.GenerateSessionHash(c, retry.entryBody)
		}
		s.markOpenAIWSInvalidEncryptedContentLineage(retry.groupID, retry.sessionHash, digests)
	}
	retry.reasoningTried = true
	retry.body = body
	if kind == "stream_failed" {
		s.recordOpenAIStreamUpstreamError(c, account, false, requestID, kind, payload, encryptedRetryUsageMessage(message, usage))
	} else if openAIUsageHasTokens(usage) {
		appendOpsUpstreamError(c, OpsUpstreamErrorEvent{Platform: account.Platform, AccountID: account.ID, AccountName: account.Name,
			UpstreamStatusCode: status, UpstreamRequestID: requestID, Kind: kind, Message: encryptedRetryUsageMessage(message, usage)})
	}
	logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Retrying request once after invalid_encrypted_content (account: %s)", account.Name)
	return errRetryOpenAIEncryptedContent
}
