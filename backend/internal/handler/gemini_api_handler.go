package handler

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ip"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

// A request keeps its resource affinity through selection, retries and response rewriting.
type geminiAPIRequest struct {
	h                  *GatewayHandler
	c                  *gin.Context
	key                *service.APIKey
	subject            middleware.AuthSubject
	subscription       *service.UserSubscription
	log                *zap.Logger
	started            time.Time
	boundID            int64
	account            *service.Account
	model              string
	routeModel         string
	mapping            service.ChannelMappingResult
	originalModel      string
	upstreamModel      string
	stream             bool
	body               []byte
	path               string
	query              url.Values
	uploadURL          string
	binary             bool
	agent              bool
	customAgent        string
	publicVoiceIDs     map[string]any
	cachedModel        string
	projectResource    bool
	runtimeEnvironment *service.GeminiAPIResource
	runtimeInteraction *service.GeminiAPIResource
}

func (h *GatewayHandler) geminiAPIRequest(c *gin.Context) *geminiAPIRequest {
	key, ok := middleware.GetAPIKeyFromContext(c)
	if !ok || key == nil {
		googleError(c, 401, "Invalid API key")
		return nil
	}
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok {
		googleError(c, 500, "User context not found")
		return nil
	}
	if key.Group == nil || key.GroupID == nil || effectiveAPIKeyPlatform(c, key) != service.PlatformGemini || (key.Group.Platform != service.PlatformGemini && key.Group.Platform != service.PlatformComposite) {
		googleError(c, 400, "This API requires a Gemini group")
		return nil
	}
	if h.geminiResources == nil || h.geminiCompatService == nil {
		googlePlatformError(c, 503, "Gemini API is unavailable")
		return nil
	}
	sub, _ := middleware.GetSubscriptionFromContext(c)
	return &geminiAPIRequest{h: h, c: c, key: key, subject: subject, subscription: sub, started: time.Now(), query: make(url.Values),
		log: requestLogger(c, "handler.gemini_api", zap.Int64("api_key_id", key.ID), zap.Int64("group_id", *key.GroupID))}
}

func (r *geminiAPIRequest) copyQuery(names ...string) {
	source := r.c.Request.URL.Query()
	for _, name := range names {
		if values, ok := source[name]; ok {
			r.query[name] = values
		}
	}
}

func (r *geminiAPIRequest) bind(id int64) bool {
	if id <= 0 || (r.boundID != 0 && r.boundID != id) {
		googleError(r.c, 400, "Referenced Gemini resources must belong to the same account")
		return false
	}
	r.boundID = id
	return true
}

func (r *geminiAPIRequest) resolve(kind, id string) *service.GeminiAPIResource {
	record, err := r.h.geminiResources.Resolve(r.c.Request.Context(), r.key.ID, r.key.GroupID, kind, id)
	if err != nil {
		r.resourceError(err)
		return nil
	}
	if !r.bind(record.AccountID) {
		return nil
	}
	return record
}

func (r *geminiAPIRequest) resourceError(err error) {
	if r.c.Writer.Written() {
		return
	}
	switch {
	case errors.Is(err, service.ErrGeminiAPIResourceNotFound), errors.Is(err, service.ErrGeminiUploadSessionNotFound):
		googleError(r.c, 404, "Gemini resource not found")
	case errors.Is(err, service.ErrGeminiAPIResourceExists):
		googleError(r.c, 409, "Gemini resource already exists")
	default:
		r.log.Error("gemini.resource_operation_failed", zap.Error(err))
		googleError(r.c, 500, "Failed to process Gemini resource")
	}
}

func (r *geminiAPIRequest) readJSON() bool {
	body, ok := readGeminiJSONBody(r.c)
	if !ok {
		return false
	}
	if !gjson.ValidBytes(body) || !gjson.ParseBytes(body).IsObject() {
		googleError(r.c, 400, "Expected a JSON object")
		return false
	}
	if !geminiFieldsUnique(gjson.ParseBytes(body), 0) {
		googleError(r.c, 400, "Duplicate or deeply nested Gemini JSON fields")
		return false
	}
	r.body = body
	return true
}

// gjson reads the first occurrence, while re-encoding maps uses the last.
// Reject ambiguous resource references before resolving or forwarding them.
func geminiFieldsUnique(value gjson.Result, depth int) bool {
	if depth > 128 {
		return false
	}
	if !value.IsObject() && !value.IsArray() {
		return true
	}
	seen := map[string]struct{}{}
	ok := true
	value.ForEach(func(key, child gjson.Result) bool {
		if key.Type == gjson.String {
			name := key.String()
			if _, exists := seen[name]; exists {
				ok = false
				return false
			}
			seen[name] = struct{}{}
		}
		ok = geminiFieldsUnique(child, depth+1)
		return ok
	})
	return ok
}

// auditModel runs on the original payload, before any resource or account rewrite.
func (r *geminiAPIRequest) auditModel(model string) bool {
	return r.prepareModel(model) && r.auditPrompt(r.body)
}

func (r *geminiAPIRequest) prepareModel(model string) bool {
	c, h := r.c, r.h
	if r.key.Group.ModelAllowlistEnabled() && !r.key.Group.ModelAllowlist.Allows(model) {
		service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalModelConfiguration)
		middleware.MarkIngressRejected(c, middleware.IngressRejectModelNotAllowed)
		googleError(c, 404, "Model is not available for this group")
		return false
	}
	r.originalModel = model
	if mapped, ok := service.ResolvedUpstreamModelFromContext(c.Request.Context()); ok && mapped != "" {
		model = mapped
	}
	ctx, _ := service.WithGatewayTokenRequestPricing(c.Request.Context())
	c.Request = c.Request.WithContext(ctx)
	setOpsRequestContext(c, model, r.stream)
	setOpsEndpointContext(c, "", int16(service.RequestTypeFromLegacy(r.stream, false)))
	r.mapping, _ = h.gatewayService.ResolveChannelMappingAndRestrict(ctx, r.key.GroupID, model)
	r.routeModel, r.model = model, model
	if r.mapping.Mapped {
		r.model = r.mapping.MappedModel
	}
	return true
}

func (r *geminiAPIRequest) auditPrompt(body []byte) bool {
	c, h := r.c, r.h
	if geminiImageGenerationRejected(c, r.key, body, r.originalModel, r.routeModel, r.model) {
		googleError(c, 400, service.ImageGenerationPermissionMessage())
		return false
	}
	if decision := h.checkSecurityAudit(c, r.log, r.key, r.subject, service.ContentModerationProtocolGemini, r.routeModel, body); decision != nil && !decision.AllowNextStage {
		googleSecurityAuditError(c, decision)
		return false
	}
	return true
}

func (r *geminiAPIRequest) forward(consume func(*http.Response)) {
	c, h := r.c, r.h
	helper := NewConcurrencyHelper(h.concurrencyHelper.concurrencyService, SSEPingFormatNone, 0)
	started := false
	release, err := helper.AcquireUserSlotWithWait(c, r.subject.UserID, r.subject.Concurrency, false, &started)
	if err != nil {
		googleConcurrencyError(c, err, "user")
		return
	}
	if done := wrapReleaseOnDone(c.Request.Context(), release); done != nil {
		defer done()
	}
	if r.model != "" || r.path == EndpointGeminiVoices && c.Request.Method == http.MethodPost {
		if !h.checkGeminiBilling(c, r.log, r.key, r.subscription) {
			return
		}
		done, err := reserveInflightBalance(c, h.billingCacheService, h.gatewayService, r.key, r.subscription, tokenInflightEstimate(r.model, r.body))
		if err != nil {
			writeGeminiCachedContentBillingError(c, err)
			return
		}
		defer done()
	}
	ctx := c.Request.Context()
	excluded, err := h.gatewayService.GeminiAIStudioExclusions(ctx, r.key.GroupID, r.boundID)
	if err != nil {
		googleError(c, 503, "Failed to select a Gemini account")
		return
	}
	var lastStatus int
	for attempts := 0; attempts <= h.maxAccountSwitchesGemini; {
		selection, err := h.gatewayService.SelectAccountWithLoadAwareness(ctx, r.key.GroupID, "", r.model, excluded, "", 0)
		if err != nil || selection == nil || selection.Account == nil {
			break
		}
		account := selection.Account
		_, skipped := excluded[account.ID]
		if skipped || !service.IsGeminiAIStudioAccount(account) || r.boundID != 0 && account.ID != r.boundID {
			if selection.Acquired && selection.ReleaseFunc != nil {
				selection.ReleaseFunc()
			}
			if skipped {
				break
			}
			excluded[account.ID] = struct{}{}
			continue
		}
		release, ok := h.acquireGeminiAccountSlot(c, r.log, helper, selection)
		if !ok {
			return
		}
		admission := service.ContextWithSelectionProfitGate(ctx, selection)
		latest, veto, _ := h.gatewayService.GatewayProfitControlVetoLatest(admission, account)
		excluded[account.ID] = struct{}{}
		if veto || !service.IsGeminiAIStudioAccount(latest) || latest.ID != account.ID {
			release()
			continue
		}
		// Project-wide notifications and schedules can see other users' events.
		// Only an explicitly dedicated project may expose them to its owner.
		if !latest.AllowsGeminiProjectKey(r.key.ID, r.projectResource) || r.path == EndpointGeminiFiles+":register" && latest.Type != service.AccountTypeOAuth {
			release()
			continue
		}
		r.account = latest
		setOpsSelectedAccount(c, latest.ID, latest.Platform)
		if r.runtimeInteraction != nil {
			defer release()
			r.streamRuntime(ctx)
			return
		}
		attempts++
		resp, err := r.send(ctx)
		if err != nil {
			release()
			if c.Writer.Written() || failoverClientGone(c) {
				return
			}
			if limit, ok := extractMaxBytesError(err); ok {
				googleError(c, 413, buildBodyTooLargeMessage(limit.Limit))
				return
			}
			googleError(c, 502, "Gemini upstream request failed")
			return
		}
		lastStatus = resp.StatusCode
		// Only replay rejected JSON requests. A network error or a 5xx after a
		// non-idempotent create can already have started a paid operation.
		if r.boundID == 0 && !r.binary && attempts <= h.maxAccountSwitchesGemini && (lastStatus == 401 || lastStatus == 403 || lastStatus == 429) {
			_ = resp.Body.Close()
			release()
			continue
		}
		defer release()
		defer func() { _ = resp.Body.Close() }()
		for _, name := range []string{"Retry-After", "Api-Revision", "X-Request-Id", "X-Goog-Upload-Status", "X-Goog-Upload-Size-Received", "X-Goog-Upload-Chunk-Granularity", "X-Goog-Upload-Control-Url-Expiration"} {
			if value := resp.Header.Get(name); value != "" {
				c.Header(name, value)
			}
		}
		if lastStatus < 200 || lastStatus >= 300 && (lastStatus != 308 || !r.binary) {
			r.upstreamError(resp)
			return
		}
		consume(resp)
		return
	}
	if lastStatus != 0 {
		status, msg := mapGeminiUpstreamError(lastStatus)
		googleError(c, status, msg)
		return
	}
	if r.path == EndpointGeminiFiles+":register" {
		googleError(c, 403, "Registering Cloud Storage files requires an AI Studio OAuth account")
		return
	}
	if r.projectResource {
		googleError(c, 403, "A dedicated AI Studio project is required for webhooks and triggers")
		return
	}
	markOpsRoutingCapacityLimited(c)
	googleError(c, 503, "No available AI Studio account for this Gemini request")
}

func (r *geminiAPIRequest) send(ctx context.Context) (*http.Response, error) {
	c, compat := r.c, r.h.geminiCompatService
	headers := service.ForwardGeminiAIStudioClientHeaders(c.Request.Header)
	if c.Request.Method == http.MethodPost && strings.HasSuffix(r.path, "/executions") && !r.auditTrigger() {
		return nil, errors.New("trigger audit failed")
	}
	if r.path == geminiLeasePath {
		r.setRuntimeHeaders(headers)
	}
	if r.uploadURL != "" {
		target, err := compat.ValidateGeminiUpstreamUploadURL(r.account, r.uploadURL)
		if err != nil {
			return nil, err
		}
		return compat.DoGeminiAIStudioAbsoluteURL(ctx, r.account, c.Request.Method, target, headers, c.Request.Body, c.Request.ContentLength)
	}
	var reader io.Reader
	length := int64(len(r.body))
	if r.binary {
		reader, length = c.Request.Body, c.Request.ContentLength
	} else if length > 0 {
		body := r.body
		if r.model != "" && (r.path == EndpointGeminiDecisions || r.path == EndpointGeminiInteractions || r.path == EndpointGeminiVoices) {
			r.upstreamModel = r.account.GetMappedModel(r.model)
			if geminiImageGenerationRejected(c, r.key, body, r.upstreamModel) {
				googleError(c, 400, service.ImageGenerationPermissionMessage())
				return nil, errors.New("image generation disabled")
			}
			var err error
			body, err = r.rewriteTarget(body)
			if err != nil {
				googleError(c, 400, "Invalid Gemini target")
				return nil, err
			}
		}
		headers.Set("Content-Type", "application/json")
		reader, length = bytes.NewReader(body), int64(len(body))
	}
	return compat.DoGeminiAIStudioHTTP(ctx, r.account, c.Request.Method, r.path, r.query, headers, reader, length)
}

func (r *geminiAPIRequest) upstreamError(resp *http.Response) {
	status := resp.StatusCode
	if status == 401 || status == 403 || status == 429 || status >= 500 || status < 400 {
		status, msg := mapGeminiUpstreamError(status)
		googleError(r.c, status, msg)
		return
	}
	message := http.StatusText(status)
	if r.path == EndpointGeminiCredentials || strings.HasPrefix(r.path, EndpointGeminiCredentials+"/") || r.binary || r.path == geminiLeasePath {
		googleError(r.c, status, message)
		return
	}
	if data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10)); err == nil {
		if msg := extractGoogleErrorMessage(data); msg != "" && !strings.Contains(msg, "upload_id=") && (r.account.GetCredential("api_key") == "" || !strings.Contains(msg, r.account.GetCredential("api_key"))) {
			message = msg
		}
	}
	googleError(r.c, status, message)
}

func (r *geminiAPIRequest) readResponse(resp *http.Response) ([]byte, bool) {
	data, err := service.ReadUpstreamResponseBody(resp.Body, r.h.cfg, r.c, nil)
	if err != nil || len(data) > 0 && !gjson.ValidBytes(data) {
		googleError(r.c, 502, "Invalid Gemini upstream response")
		return nil, false
	}
	return data, true
}

func (r *geminiAPIRequest) resource(kind, upstreamID string) *service.GeminiAPIResource {
	return &service.GeminiAPIResource{ResourceType: kind, UserID: r.subject.UserID, APIKeyID: r.key.ID, GroupID: *r.key.GroupID, AccountID: r.account.ID, UpstreamID: upstreamID}
}

func (r *geminiAPIRequest) usageRecord(record *service.GeminiAPIResource, usage *service.GeminiInteractionUsage, model string, firstToken *int) {
	if record.UsageBilled || usage == nil {
		return
	}
	c, h := r.c, r.h
	input := &service.RecordUsageInput{
		Result: &service.ForwardResult{UpstreamResponseModel: model, Duration: time.Since(r.started), FirstTokenMs: firstToken},
		APIKey: r.key, User: r.key.User, Account: r.account, Subscription: r.subscription, APIKeyService: h.apiKeyService,
		InboundEndpoint: GetInboundEndpoint(c), UpstreamEndpoint: GetUpstreamEndpoint(c, r.account.Platform),
		UserAgent: c.Request.UserAgent(), IPAddress: ip.GetClientIP(c), SessionID: service.ExtractClientSessionID(c),
		QuotaPlatform: service.QuotaPlatform(c.Request.Context(), r.key), PricingAt: r.started,
	}
	log := r.log
	h.submitMandatoryUsageRecordTask(c.Request.Context(), func(ctx context.Context) {
		if err := h.geminiResources.RecordGeminiInteractionUsage(ctx, h.gatewayService, record, usage, input); err != nil {
			log.Error("gemini.record_interaction_usage_failed", zap.Int64("resource_id", record.ID), zap.Error(err))
		}
	})
}

func (r *geminiAPIRequest) billingRecord(publicID, imageSize string) *service.GeminiAPIResource {
	record := r.resource(service.GeminiResourceTypeInteraction, "")
	record.PublicID, record.Model, record.UpstreamModel = publicID, r.model, r.upstreamModel
	record.ChannelUsage = clientRequestedUsageFields(r.c, r.mapping, r.originalModel, r.upstreamModel)
	record.Metadata = map[string]any{"image_size": imageSize, "stream": r.stream, "revision": r.c.GetHeader("Api-Revision"), "payload_hash": service.HashUsageRequestPayload(r.body)}
	if r.subscription != nil {
		record.Metadata["subscription_id"] = strconv.FormatInt(r.subscription.ID, 10)
	}
	return record
}
