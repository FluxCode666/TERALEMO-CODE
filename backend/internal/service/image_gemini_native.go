package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/googleapi"
	"github.com/Wei-Shaw/sub2api/internal/pkg/imagecompat"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// Image groups also accept Google's native Gemini protocol. The client body is
// forwarded (not converted) to a Gemini-protocol image account; the gateway
// only validates the billed tier, counts the returned images and bills them
// together with the input tokens.

const (
	GeminiNativeImageActionGenerate = "generateContent"
	GeminiNativeImageActionStream   = "streamGenerateContent"
	GeminiNativeImageActionPredict  = "predict"

	// GoogleErrorFormatContextKey makes shared OpenAI-handler error paths write
	// Google-style error bodies for requests that entered through /v1beta.
	GoogleErrorFormatContextKey = "gemini_video_error_format"

	// Imagen generates 4 images when sampleCount is omitted; 1–4 are accepted.
	geminiNativeImagenDefaultSamples = 4
	geminiNativeImagenMaxSamples     = 4
	geminiNativeImageMaxCandidates   = 8
)

// GeminiNativeImageRequest carries the native-protocol details of an image
// request. Body (the canonical JSON sent upstream) lives on OpenAIImagesRequest.
type GeminiNativeImageRequest struct {
	// Action is the upstream action: generateContent or predict.
	Action string
	// Stream is true when the client called streamGenerateContent. The upstream
	// is still called without streaming and the full response is framed once.
	Stream bool
	// SSE selects text/event-stream framing (alt=sse) for Stream requests.
	SSE bool
	// ImageSize is the client-requested tier ("" = model default); it is checked
	// against the account-mapped model before forwarding.
	ImageSize string
}

func imageRequestErrorCode(param, code, message string) *imagecompat.Error {
	err := imageRequestError(param, message)
	err.Code = code
	return err
}

// ParseGeminiNativeImageRequest validates a native Gemini image request and
// returns it as an images request for the shared Images pipeline.
//
// The body is decoded once and re-encoded, so the fields the gateway reads for
// billing are exactly the fields sent upstream (duplicate JSON keys cannot be
// read one way here and another way by Google). Both proto JSON spellings
// (camelCase and snake_case) are accepted, but not both for the same field.
func ParseGeminiNativeImageRequest(model, action, alt string, body []byte) (*OpenAIImagesRequest, error) {
	native := &GeminiNativeImageRequest{}
	switch action {
	case GeminiNativeImageActionGenerate:
		native.Action = GeminiNativeImageActionGenerate
	case GeminiNativeImageActionStream:
		native.Action, native.Stream = GeminiNativeImageActionGenerate, true
		native.SSE = strings.EqualFold(strings.TrimSpace(alt), "sse")
	case GeminiNativeImageActionPredict:
		native.Action = GeminiNativeImageActionPredict
	default:
		return nil, &imagecompat.Error{HTTPStatus: http.StatusNotFound, Type: "not_found_error", Code: "unsupported_action",
			Message: "Image groups support generateContent, streamGenerateContent and predict", CallIndex: -1}
	}
	normalizedModel, modelErr := imagecompat.NormalizeGeminiModelName(model)
	if modelErr != nil {
		return nil, modelErr
	}

	payload, err := decodeGeminiNativeObject(body)
	if err != nil {
		return nil, err
	}
	// The resource path is authoritative for the model.
	delete(payload, "model")
	if value, _, err := geminiNativeField(payload, "cachedContent", "cached_content"); err != nil {
		return nil, err
	} else if value != nil {
		return nil, imageRequestErrorCode("cachedContent", "unsupported_parameter",
			"cachedContent is not supported for image groups; send the content inline")
	}

	req := &OpenAIImagesRequest{
		Endpoint:           "/v1beta/models/" + normalizedModel + ":" + action,
		ContentType:        "application/json",
		Model:              normalizedModel,
		ExplicitModel:      true,
		N:                  1,
		RequiredCapability: OpenAIImagesCapabilityGeminiNative,
		GeminiNative:       native,
	}
	if native.Action == GeminiNativeImageActionPredict {
		err = parseGeminiNativePredict(payload, req)
	} else {
		err = parseGeminiNativeGenerateContent(payload, req)
	}
	if err != nil {
		return nil, err
	}

	tier := ImageBillingSize1K
	if raw := strings.TrimSpace(native.ImageSize); raw != "" {
		normalized, ok := ClassifyImageBillingTier(raw)
		if !ok || !strings.EqualFold(normalized, raw) {
			return nil, imageRequestErrorCode("imageSize", "invalid_value", "imageSize must be one of 1K, 2K or 4K")
		}
		tier = normalized
		req.ExplicitSize = true
	}
	req.Size, req.SizeTier = tier, tier

	canonical, err := json.Marshal(payload)
	if err != nil {
		return nil, imageRequestError("body", "Invalid request body")
	}
	req.Body = canonical
	sum := sha256.Sum256(canonical)
	req.bodyHash = hex.EncodeToString(sum[:8])
	return req, nil
}

func decodeGeminiNativeObject(body []byte) (map[string]any, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var payload map[string]any
	if err := decoder.Decode(&payload); err != nil || payload == nil {
		return nil, imageRequestError("body", "Request body must be a JSON object")
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, imageRequestError("body", "Request body must contain a single JSON object")
	}
	return payload, nil
}

// geminiNativeField reads a proto JSON field that may be spelled in camelCase
// or snake_case. Setting both spellings is rejected because Google's parser and
// ours could pick different values.
func geminiNativeField(object map[string]any, camel, snake string) (any, string, error) {
	camelValue, hasCamel := object[camel]
	snakeValue, hasSnake := object[snake]
	switch {
	case hasCamel && hasSnake:
		return nil, "", imageRequestErrorCode(camel, "invalid_value", fmt.Sprintf("%s and %s must not both be set", camel, snake))
	case hasCamel:
		return camelValue, camel, nil
	case hasSnake:
		return snakeValue, snake, nil
	default:
		return nil, "", nil
	}
}

func geminiNativeObjectField(object map[string]any, camel, snake string) (map[string]any, error) {
	value, _, err := geminiNativeField(object, camel, snake)
	if err != nil || value == nil {
		return nil, err
	}
	typed, ok := value.(map[string]any)
	if !ok {
		return nil, imageRequestErrorCode(camel, "invalid_value", camel+" must be an object")
	}
	return typed, nil
}

func geminiNativeStringField(object map[string]any, camel, snake string) (string, error) {
	value, _, err := geminiNativeField(object, camel, snake)
	if err != nil || value == nil {
		return "", err
	}
	typed, ok := value.(string)
	if !ok {
		return "", imageRequestErrorCode(camel, "invalid_value", camel+" must be a string")
	}
	return typed, nil
}

// geminiNativeCountField returns 0 when the field is absent.
func geminiNativeCountField(object map[string]any, camel, snake string, limit int) (int, error) {
	value, _, err := geminiNativeField(object, camel, snake)
	if err != nil || value == nil {
		return 0, err
	}
	number, ok := value.(json.Number)
	count, convErr := number.Int64()
	if !ok || convErr != nil || count < 1 || count > int64(limit) {
		return 0, imageRequestErrorCode(camel, "invalid_value", fmt.Sprintf("%s must be an integer between 1 and %d", camel, limit))
	}
	return int(count), nil
}

func parseGeminiNativeGenerateContent(payload map[string]any, req *OpenAIImagesRequest) error {
	generationConfig, err := geminiNativeObjectField(payload, "generationConfig", "generation_config")
	if err != nil {
		return err
	}
	if generationConfig != nil {
		imageConfig, err := geminiNativeObjectField(generationConfig, "imageConfig", "image_config")
		if err != nil {
			return err
		}
		if imageConfig != nil {
			if req.GeminiNative.ImageSize, err = geminiNativeStringField(imageConfig, "imageSize", "image_size"); err != nil {
				return err
			}
		}
		count, err := geminiNativeCountField(generationConfig, "candidateCount", "candidate_count", geminiNativeImageMaxCandidates)
		if err != nil {
			return err
		}
		if count > 0 {
			req.N = count
		}
	}

	var prompts []string
	collect := func(content any, moderate bool) error {
		object, ok := content.(map[string]any)
		if !ok {
			return nil
		}
		parts, _ := object["parts"].([]any)
		for _, raw := range parts {
			part, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if value, _, err := geminiNativeField(part, "fileData", "file_data"); err != nil {
				return err
			} else if value != nil {
				// File API resources belong to one upstream key and would fail on
				// (and could cool down) any other account.
				return imageRequestErrorCode("fileData", "unsupported_parameter",
					"fileData is not supported for image groups; send images as inlineData")
			}
			if !moderate {
				continue
			}
			if text, ok := part["text"].(string); ok && strings.TrimSpace(text) != "" {
				prompts = append(prompts, strings.TrimSpace(text))
			}
			inline, err := geminiNativeObjectField(part, "inlineData", "inline_data")
			if err != nil {
				return err
			}
			if inline != nil {
				mimeType, _ := inline["mimeType"].(string)
				if mimeType == "" {
					mimeType, _ = inline["mime_type"].(string)
				}
				data, _ := inline["data"].(string)
				if strings.HasPrefix(strings.ToLower(mimeType), "image/") && data != "" {
					req.moderationImageURLs = append(req.moderationImageURLs, "data:"+mimeType+";base64,"+data)
				}
			}
		}
		return nil
	}
	systemInstruction, _, err := geminiNativeField(payload, "systemInstruction", "system_instruction")
	if err != nil {
		return err
	}
	if err := collect(systemInstruction, true); err != nil {
		return err
	}
	contents, _ := payload["contents"].([]any)
	if len(contents) == 0 {
		return imageRequestErrorCode("contents", "missing_required_parameter", "contents is required")
	}
	for _, content := range contents {
		role := ""
		if object, ok := content.(map[string]any); ok {
			role, _ = object["role"].(string)
		}
		// Earlier model turns are the gateway's own outputs; only client input is moderated.
		if err := collect(content, !strings.EqualFold(strings.TrimSpace(role), "model")); err != nil {
			return err
		}
	}
	req.Prompt = strings.Join(prompts, "\n")
	return nil
}

func parseGeminiNativePredict(payload map[string]any, req *OpenAIImagesRequest) error {
	instances, _ := payload["instances"].([]any)
	if len(instances) == 0 {
		return imageRequestErrorCode("instances", "missing_required_parameter", "instances is required")
	}
	var prompts []string
	for _, raw := range instances {
		if instance, ok := raw.(map[string]any); ok {
			if prompt, ok := instance["prompt"].(string); ok && strings.TrimSpace(prompt) != "" {
				prompts = append(prompts, strings.TrimSpace(prompt))
			}
		}
	}
	req.Prompt = strings.Join(prompts, "\n")
	req.N = geminiNativeImagenDefaultSamples
	parameters, ok := payload["parameters"].(map[string]any)
	if !ok {
		if payload["parameters"] != nil {
			return imageRequestErrorCode("parameters", "invalid_value", "parameters must be an object")
		}
		return nil
	}
	count, err := geminiNativeCountField(parameters, "sampleCount", "sample_count", geminiNativeImagenMaxSamples)
	if err != nil {
		return err
	}
	if count > 0 {
		req.N = count
	}
	req.GeminiNative.ImageSize, err = geminiNativeStringField(parameters, "sampleImageSize", "sample_image_size")
	return err
}

func (s *OpenAIGatewayService) forwardImagePlatformGeminiNative(ctx context.Context, c *gin.Context, account *Account, parsed *OpenAIImagesRequest, channelModel string) (*OpenAIForwardResult, error) {
	started := time.Now()
	native := parsed.GeminiNative
	c.Set("image_platform_account", account)
	if account.Platform != PlatformImage || account.Type != AccountTypeAPIKey || account.ImageProtocol() != ImageProtocolGemini {
		return nil, s.writeImagePlatformError(c, imageRequestError("model", "Gemini native requests require a Gemini image account"))
	}
	model := parsed.Model
	if strings.TrimSpace(channelModel) != "" {
		model = strings.TrimSpace(channelModel)
	}
	upstreamModel, modelErr := imagecompat.NormalizeGeminiModelName(account.GetMappedModel(model))
	if modelErr != nil {
		return nil, s.writeImagePlatformError(c, modelErr)
	}
	SetOpsUpstreamModel(c, upstreamModel)

	var tier string
	var tierErr *imagecompat.Error
	if native.Action == GeminiNativeImageActionPredict {
		if !imagecompat.IsImagenModel(upstreamModel) {
			return nil, s.writeImagePlatformError(c, imageRequestErrorCode("model", "unsupported_parameter",
				"predict is only available for Imagen models; use generateContent for Gemini image models"))
		}
		tier, tierErr = imagecompat.NativeImagenTier(upstreamModel, native.ImageSize)
	} else {
		if imagecompat.IsImagenModel(upstreamModel) {
			return nil, s.writeImagePlatformError(c, imageRequestErrorCode("model", "unsupported_parameter",
				"Imagen models are served by predict; use :predict for this model"))
		}
		tier, tierErr = imagecompat.NativeGeminiImageTier(upstreamModel, native.ImageSize)
	}
	if tierErr != nil {
		return nil, s.writeImagePlatformError(c, tierErr)
	}

	path := "/v1beta/models/" + upstreamModel + ":" + native.Action
	SetActualOpenAIUpstreamEndpoint(c, path)
	base, err := s.validateUpstreamBaseURL(account.ImageBaseURL())
	if err != nil {
		return nil, s.writeImagePlatformError(c, errors.New("invalid upstream configuration"))
	}
	base = strings.TrimSuffix(strings.TrimSuffix(strings.TrimRight(base, "/"), "/v1beta"), "/v1")
	proxy := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxy = account.Proxy.URL()
	}
	upstreamCtx, release := detachUpstreamContext(ctx)
	defer release()
	upstreamTimeout := 10 * time.Minute
	if deadline, ok := ctx.Deadline(); ok {
		upstreamTimeout = min(upstreamTimeout, time.Until(deadline))
	}
	upstreamCtx, cancel := context.WithTimeout(WithHTTPUpstreamRedirectsDisabled(upstreamCtx), upstreamTimeout)
	defer cancel()

	upstreamReq, err := http.NewRequestWithContext(upstreamCtx, http.MethodPost, base+path, bytes.NewReader(parsed.Body))
	if err != nil {
		return nil, s.writeImagePlatformError(c, errors.New("invalid upstream request"))
	}
	upstreamReq.Header.Set("Content-Type", "application/json")
	upstreamReq.Header.Set("Accept", "application/json")
	upstreamReq.Header.Set("x-goog-api-key", account.GetCredential("api_key"))
	resp, err := s.httpUpstream.Do(upstreamReq, proxy, account.ID, account.Concurrency)
	if err != nil {
		SetOpsLatencyMs(c, OpsUpstreamLatencyMsKey, time.Since(started).Milliseconds())
		return nil, imagePlatformFailoverError(sanitizeImageAccountError(account, imagecompat.ConvertUpstreamError(imagecompat.ProtocolGemini, 0, nil)), http.Header{})
	}
	body, readErr := readUpstreamResponseBodyLimited(resp.Body, resolveUpstreamResponseReadLimit(s.cfg))
	_ = resp.Body.Close()
	SetOpsLatencyMs(c, OpsUpstreamLatencyMsKey, time.Since(started).Milliseconds())
	if readErr != nil {
		return nil, imagePlatformFailoverError(sanitizeImageAccountError(account, imagecompat.ConvertUpstreamError(imagecompat.ProtocolGemini, 0, nil)), resp.Header)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		typed := sanitizeImageAccountError(account, imagecompat.ConvertNativeUpstreamError(resp.StatusCode, body))
		s.imagePlatformFailureSideEffects(upstreamCtx, resp, account, typed)
		if typed.Retryable {
			return nil, imagePlatformFailoverError(typed, resp.Header)
		}
		return nil, s.writeImagePlatformError(c, typed)
	}

	var count int
	var countErr *imagecompat.Error
	if native.Action == GeminiNativeImageActionPredict {
		count, countErr = imagecompat.CountNativePredictImages(resp.StatusCode, body)
	} else {
		count, countErr = imagecompat.CountNativeGenerateContentImages(resp.StatusCode, body)
	}
	if countErr != nil {
		typed := sanitizeImageAccountError(account, countErr)
		if typed.Retryable {
			return nil, imagePlatformFailoverError(typed, resp.Header)
		}
		return nil, s.writeImagePlatformError(c, typed)
	}

	// The account mapping is not part of the public contract.
	if model != upstreamModel && gjson.GetBytes(body, "modelVersion").Exists() {
		if rewritten, err := sjson.SetBytes(body, "modelVersion", model); err == nil {
			body = rewritten
		}
	}
	if err := writeGeminiNativeImageResponse(c, native, body); err != nil {
		return nil, s.writeImagePlatformError(c, err)
	}

	usage := OpenAIUsage{
		InputTokens:          int(gjson.GetBytes(body, "usageMetadata.promptTokenCount").Int()),
		CacheReadInputTokens: int(gjson.GetBytes(body, "usageMetadata.cachedContentTokenCount").Int()),
		OutputTokens: int(gjson.GetBytes(body, "usageMetadata.candidatesTokenCount").Int() +
			gjson.GetBytes(body, "usageMetadata.thoughtsTokenCount").Int()),
	}
	result := &OpenAIForwardResult{
		Model: model, UpstreamModel: upstreamModel, Usage: usage,
		ImageCount: count, ImageSize: tier, ImageInputSize: tier, ImagePlanSizeTier: tier,
		BillImageInputTokens: true, Duration: time.Since(started),
		RequestID:       geminiNativeRequestID(resp.Header),
		ResponseHeaders: resp.Header.Clone(), UpstreamHeaders: resp.Header.Clone(),
	}
	ApplyOpenAIImageBillingResolution(result)
	return result, nil
}

// writeGeminiNativeImageResponse returns the upstream body as-is. Stream
// requests receive it as a single chunk: one SSE event for alt=sse, otherwise
// the JSON array that streamGenerateContent returns without alt=sse.
func writeGeminiNativeImageResponse(c *gin.Context, native *GeminiNativeImageRequest, body []byte) error {
	if !native.Stream {
		c.Data(http.StatusOK, "application/json", body)
		return nil
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, body); err != nil {
		return &imagecompat.Error{HTTPStatus: http.StatusBadGateway, Type: imagecompat.ErrorTypeUpstream, Code: "upstream_invalid_response",
			Message: "Gemini upstream returned an invalid response", CallIndex: -1}
	}
	if native.SSE {
		c.Header("Cache-Control", "no-cache")
		c.Header("X-Accel-Buffering", "no")
		payload := make([]byte, 0, compact.Len()+10)
		payload = append(payload, "data: "...)
		payload = append(payload, compact.Bytes()...)
		payload = append(payload, "\r\n\r\n"...)
		c.Data(http.StatusOK, "text/event-stream", payload)
		return nil
	}
	payload := make([]byte, 0, compact.Len()+2)
	payload = append(payload, '[')
	payload = append(payload, compact.Bytes()...)
	payload = append(payload, ']')
	c.Data(http.StatusOK, "application/json", payload)
	return nil
}

func geminiNativeRequestID(header http.Header) string {
	if id := strings.TrimSpace(header.Get("x-goog-request-id")); id != "" {
		return id
	}
	return strings.TrimSpace(header.Get("x-request-id"))
}

func writeGoogleImageError(c *gin.Context, typed *imagecompat.Error) {
	SetOpsLocalErrorType(c, typed.Type, typed.Code)
	c.JSON(typed.HTTPStatus, gin.H{"error": gin.H{
		"code":    typed.HTTPStatus,
		"message": typed.Message,
		"status":  googleapi.HTTPStatusToGoogleStatus(typed.HTTPStatus),
	}})
	MarkResponseCommitted(c)
}

// GeminiNativeImageModel is one model advertised on /v1beta/models for image groups.
type GeminiNativeImageModel struct {
	ID      string
	Methods []string
}

// GeminiNativeImageModels lists the models the group's Gemini-protocol image
// accounts serve, with the native methods of each account-mapped model.
func (s *OpenAIGatewayService) GeminiNativeImageModels(ctx context.Context, apiKey *APIKey) []GeminiNativeImageModel {
	seen := map[string]bool{}
	var models []GeminiNativeImageModel
	for _, account := range imagePricingAccounts(ctx, apiKey, s.schedulerSnapshot, s.accountRepo) {
		if account.Platform != PlatformImage || account.Type != AccountTypeAPIKey || account.ImageProtocol() != ImageProtocolGemini {
			continue
		}
		for _, id := range account.ImageModelIDs() {
			if seen[id] {
				continue
			}
			if _, err := imagecompat.NormalizeGeminiModelName(id); err != nil {
				continue
			}
			seen[id] = true
			methods := []string{GeminiNativeImageActionGenerate, GeminiNativeImageActionStream}
			if imagecompat.IsImagenModel(account.GetMappedModel(id)) {
				methods = []string{GeminiNativeImageActionPredict}
			}
			models = append(models, GeminiNativeImageModel{ID: id, Methods: methods})
		}
	}
	return models
}
