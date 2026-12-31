package handler

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"go.uber.org/zap"
)

// GeminiInteractionCreate handles both Interactions and the synchronous Decisions API.
func (h *GatewayHandler) GeminiInteractionCreate(c *gin.Context) {
	r := h.geminiAPIRequest(c)
	if r == nil || !r.readJSON() {
		return
	}
	info, err := service.ParseGeminiInteractionRequest(r.body, c.GetHeader("Accept"))
	if err != nil {
		googleError(c, 400, err.Error())
		return
	}
	r.path = c.Request.URL.Path
	decision := r.path == EndpointGeminiDecisions
	if decision && info.Model == "" {
		info.EffectiveModel = service.GeminiDefaultDecisionModel
	}
	if info.EffectiveModel == "" || info.Agent != "" && (info.Model != "" || decision) {
		googleError(c, 400, "Specify exactly one Gemini model or agent")
		return
	}
	if !info.Store && (info.Background || info.PreviousInteractionID != "") {
		googleError(c, 400, "Background and previous_interaction_id require store=true")
		return
	}
	r.agent = info.IsAgentInteraction
	r.stream = !decision && info.Stream
	if !r.auditModel(info.EffectiveModel) || !r.resolveReferences(info) {
		return
	}
	id, err := service.NewGeminiAPIResourcePublicID(service.GeminiResourceTypeInteraction)
	if err != nil {
		r.resourceError(err)
		return
	}
	r.forward(func(resp *http.Response) {
		record := r.billingRecord(id, info.ImageSize)
		if info.ThinkingLevel != "" {
			record.Metadata["thinking_level"] = info.ThinkingLevel
		}
		if decision {
			data, ok := r.readResponse(resp)
			if !ok {
				return
			}
			r.usageRecord(record, service.ExtractGeminiInteractionUsage(data), gjson.GetBytes(data, "model").String(), nil)
			c.Data(resp.StatusCode, "application/json", data)
			return
		}
		if len(r.publicVoiceIDs) != 0 {
			record.Metadata["voices"] = r.publicVoiceIDs
		}
		record.Metadata["previous"] = info.PreviousInteractionID
		record.Metadata["environment"] = info.EnvironmentID
		record.Metadata["cache"] = info.CachedContent
		record.Metadata["agent"] = info.Agent
		record.Metadata["public_model"] = info.Model
		state := geminiInteractionResponse{request: r, record: record, store: info.Store}
		state.consume(resp)
	})
}

func (r *geminiAPIRequest) rewriteTarget(body []byte) ([]byte, error) {
	if r.cachedModel != "" && r.cachedModel != r.upstreamModel {
		return nil, errors.New("cached content model mismatch")
	}
	switch {
	case r.path == EndpointGeminiVoices:
		return sjson.SetBytes(body, "voice.model", r.upstreamModel)
	case r.agent:
		target := r.upstreamModel
		if r.customAgent != "" {
			target = r.customAgent
		}
		return sjson.SetBytes(body, "agent", target)
	default:
		return sjson.SetBytes(body, "model", r.upstreamModel)
	}
}

func (r *geminiAPIRequest) resolveReferences(info *service.GeminiInteractionRequestInfo) bool {
	plan := service.GeminiResourceRewritePlan{FileURIMap: map[string]string{}, VoiceIDMap: map[string]string{}}
	if info.PreviousInteractionID != "" {
		prev := r.resolve(service.GeminiResourceTypeInteraction, info.PreviousInteractionID)
		if prev == nil {
			return false
		}
		plan.PreviousInteractionID = prev.UpstreamID
	}
	if info.CachedContent != "" {
		if r.h.geminiCachedContentService == nil || r.key.Group.Platform != service.PlatformGemini {
			googleError(r.c, 400, "Explicit caching is unavailable")
			return false
		}
		cache, ok := r.h.resolveGeminiCachedContentOrWrite(r.c, r.log, r.key, info.CachedContent)
		if !ok || !r.bind(cache.AccountID) {
			return false
		}
		if cache.Model != r.model {
			googleError(r.c, 400, "Cached content model mismatch")
			return false
		}
		plan.CachedContent = cache.UpstreamName
		r.cachedModel = cache.UpstreamModelID()
	}
	if info.EnvironmentID != "" {
		env := r.resolve(service.GeminiResourceTypeEnvironment, info.EnvironmentID)
		if env == nil {
			return false
		}
		plan.EnvironmentID = env.UpstreamID
	}
	if info.Agent != "" && !geminiBuiltinAgent(r.model) {
		agent := r.resolve(service.GeminiResourceTypeAgent, info.Agent)
		if agent == nil {
			return false
		}
		r.customAgent = agent.UpstreamID
	}
	for _, id := range info.CustomVoiceIDs {
		voice := r.resolve(service.GeminiResourceTypeVoice, id)
		if voice == nil {
			return false
		}
		plan.VoiceIDMap[id] = voice.UpstreamID
		if r.publicVoiceIDs == nil {
			r.publicVoiceIDs = make(map[string]any)
		}
		r.publicVoiceIDs[voice.UpstreamID] = voice.PublicID
	}
	for _, id := range info.FileRefs {
		file := r.resolve(service.GeminiResourceTypeFile, id)
		if file == nil {
			return false
		}
		plan.FileURIMap[id] = file.UpstreamURI
		if file.UpstreamURI == "" {
			plan.FileURIMap[id] = "files/" + file.UpstreamID
		}
	}
	data, err := service.RewriteGeminiRequestResources(r.body, plan)
	if err != nil {
		googleError(r.c, 400, "Invalid Gemini resource references")
		return false
	}
	r.body = data
	return r.rewriteEnvironmentCredentials()
}

func geminiBuiltinAgent(name string) bool {
	switch name {
	case "deep-research-preview-04-2026", "deep-research-max-preview-04-2026", "antigravity-preview-05-2026", "antigravity-preview-09-2026":
		return true
	}
	return false
}

// GeminiInteractionByID only contacts the account on the creating key's binding.
func (h *GatewayHandler) GeminiInteractionByID(c *gin.Context) {
	r := h.geminiAPIRequest(c)
	if r == nil {
		return
	}
	record := r.resolve(service.GeminiResourceTypeInteraction, c.Param("id"))
	if record == nil {
		return
	}
	r.path = EndpointGeminiInteractions + "/" + record.UpstreamID
	switch c.Request.Method {
	case http.MethodGet:
		r.copyQuery("stream", "include_input", "last_event_id")
	case http.MethodPost:
		r.path += "/cancel"
	case http.MethodDelete:
		settled, err := h.geminiResources.SettleBeforeDelete(c.Request.Context(), record)
		if err != nil {
			r.resourceError(err)
			return
		}
		if !settled {
			googleError(c, http.StatusConflict, "Interaction is still running or settling. Cancel it or retry deletion later.")
			return
		}
	}
	r.forward(func(resp *http.Response) {
		if c.Request.Method == http.MethodDelete {
			if err := h.geminiResources.Forget(c.Request.Context(), record); err != nil {
				r.resourceError(err)
				return
			}
			// gemini-api decodes successful deletes as a Google Empty response.
			c.JSON(http.StatusOK, gin.H{})
			return
		}
		state := geminiInteractionResponse{request: r, record: record, store: true}
		state.consume(resp)
	})
}

type geminiInteractionResponse struct {
	request       *geminiAPIRequest
	record        *service.GeminiAPIResource
	store         bool
	tracker       service.GeminiInteractionSSETracker
	opts          service.RewriteGeminiInteractionResponseOptions
	rewriteErr    error
	firstToken    *int
	responseModel string
}

func (s *geminiInteractionResponse) consume(resp *http.Response) {
	r := s.request
	s.opts.PublicInteractionID = s.record.PublicID
	s.opts.PublicPreviousID, _ = s.record.Metadata["previous"].(string)
	s.opts.PublicEnvironmentID, _ = s.record.Metadata["environment"].(string)
	s.opts.PublicAgentID, _ = s.record.Metadata["agent"].(string)
	s.opts.PublicModel, _ = s.record.Metadata["public_model"].(string)
	s.opts.PublicCachedContent, _ = s.record.Metadata["cache"].(string)
	s.opts.UpstreamOrigin, _ = r.h.geminiCompatService.ResolveGeminiAIStudioBaseURL(r.account)
	s.opts.RewriteUpstreamFileFn = s.rewriteFile
	if voices, ok := s.record.Metadata["voices"].(map[string]any); ok {
		s.opts.PublicVoiceIDs = make(map[string]string, len(voices))
		for id, value := range voices {
			s.opts.PublicVoiceIDs[id], _ = value.(string)
		}
	}
	if strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
		s.stream(resp)
		return
	}
	data, ok := r.readResponse(resp)
	if !ok {
		return
	}
	if len(data) == 0 && resp.StatusCode == 204 {
		r.c.Status(204)
		return
	}
	doc := gjson.ParseBytes(data)
	if !doc.IsObject() {
		googleError(r.c, 502, "Invalid interaction response")
		return
	}
	s.responseModel = doc.Get("model").String()
	status := doc.Get("status").String()
	usage := service.ExtractGeminiInteractionUsage(data)
	if err := s.bindResponse(doc.Get("id").String(), doc.Get("environment_id").String()); err != nil {
		r.resourceError(err)
		return
	}
	s.settle(status, usage)
	out := service.RewriteGeminiInteractionResponse(data, s.opts)
	if s.rewriteErr != nil {
		r.resourceError(s.rewriteErr)
		return
	}
	r.c.Data(resp.StatusCode, "application/json", out)
}

func (s *geminiInteractionResponse) bindResponse(id, environment string) error {
	r, record := s.request, s.record
	if id != "" && record.UpstreamID != "" && id != record.UpstreamID {
		return errors.New("upstream interaction id mismatch")
	}
	if id != "" && record.UpstreamID == "" {
		if !service.IsValidGeminiResourceID(id) {
			return errors.New("invalid upstream interaction id")
		}
		record.UpstreamID = id
		if s.store {
			expiry := time.Now().Add(60 * 24 * time.Hour)
			record.ExpireTime = &expiry
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.c.Request.Context()), 15*time.Second)
			defer cancel()
			if err := r.h.geminiResources.Save(ctx, record); err != nil {
				if !errors.Is(err, service.ErrGeminiAPIResourceExists) {
					return err
				}
				existing, err := r.h.geminiResources.ResolveByUpstream(ctx, r.key.ID, r.account.ID, record.ResourceType, id)
				if err != nil || existing.GroupID != record.GroupID {
					return service.ErrGeminiAPIResourceExists
				}
				s.record = existing
				s.opts.PublicInteractionID = existing.PublicID
			}
		}
	}
	if environment != "" && s.opts.PublicEnvironmentID == "" {
		env, err := r.ensureBinding(service.GeminiResourceTypeEnvironment, environment, "", nil)
		if err != nil {
			return err
		}
		s.opts.PublicEnvironmentID = env.PublicID
	}
	return nil
}

func (s *geminiInteractionResponse) settle(status string, usage *service.GeminiInteractionUsage) {
	if status != "" && !service.GeminiInteractionUsageReady(status) {
		return
	}
	if usage == nil && status == "completed" {
		usage = &service.GeminiInteractionUsage{}
	}
	s.request.usageRecord(s.record, usage, s.responseModel, s.firstToken)
}

func (s *geminiInteractionResponse) rewriteFile(ref service.GeminiResponseFile) string {
	r := s.request
	if s.rewriteErr != nil {
		return ""
	}
	collection := EndpointGeminiFiles
	if ref.Kind == service.GeminiResourceTypeGeneratedFile {
		collection = EndpointGeminiGeneratedFiles
	}
	var file *service.GeminiAPIResource
	var err error
	if ref.Output {
		expiry := time.Now().Add(48 * time.Hour)
		base := "https://generativelanguage.googleapis.com"
		if ref.DownloadPrefix {
			base += "/download"
		}
		uri := base + collection + "/" + ref.ID
		file, err = r.ensureBinding(ref.Kind, ref.ID, uri, &expiry)
		if err == nil && ref.Kind == service.GeminiResourceTypeFile && ref.Download {
			_, err = r.ensureBinding(service.GeminiResourceTypeGeneratedFile, ref.ID, uri, &expiry)
		}
	} else {
		file, err = r.h.geminiResources.ResolveByUpstream(r.c.Request.Context(), r.key.ID, r.account.ID, ref.Kind, ref.ID)
		if errors.Is(err, service.ErrGeminiAPIResourceNotFound) || err == nil && (file.GroupID != *r.key.GroupID || file.UserID != r.subject.UserID) {
			return ""
		}
	}
	if err != nil {
		s.rewriteErr = err
		return ""
	}
	uri := service.ResolveGatewayPublicOrigin(r.c) + collection + "/" + file.PublicID
	if ref.Download || ref.Output {
		uri += ":download?alt=media"
	}
	return uri
}

// Buffer one SSE event, including multi-line data fields. Flush complete events
// immediately, preserving event names, comments, IDs and retry hints.
func (s *geminiInteractionResponse) stream(resp *http.Response) {
	r := s.request
	c := r.c
	limit := int(config.DefaultUpstreamResponseReadMaxBytes)
	if r.h.cfg != nil && r.h.cfg.Gateway.MaxLineSize > 0 {
		limit = r.h.cfg.Gateway.MaxLineSize
	}
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64<<10), limit)
	var data, fields bytes.Buffer
	sawDone := false
	emit := func() bool {
		if fields.Len() == 0 && data.Len() == 0 {
			return true
		}
		payload := bytes.TrimSuffix(data.Bytes(), []byte("\n"))
		if bytes.Equal(bytes.TrimSpace(payload), []byte("[DONE]")) {
			sawDone = true
		} else if len(payload) > 0 {
			if !gjson.ValidBytes(payload) {
				return false
			}
			s.tracker.ObserveData(payload)
			if model := gjson.GetBytes(payload, "interaction.model").String(); model != "" {
				s.responseModel = model
			}
			if s.firstToken == nil && s.tracker.SawTextOrMediaDelta {
				ms := int(time.Since(r.started).Milliseconds())
				s.firstToken = &ms
			}
			if err := s.bindResponse(s.tracker.UpstreamInteractionID, s.tracker.UpstreamEnvironmentID); err != nil {
				s.rewriteErr = err
				return false
			}
			payload = service.RewriteGeminiInteractionSSEData(payload, s.opts)
			if s.rewriteErr != nil {
				return false
			}
		}
		if data.Len() > 0 {
			for _, line := range bytes.Split(payload, []byte("\n")) {
				_, _ = fields.WriteString("data: ")
				_, _ = fields.Write(line)
				_ = fields.WriteByte('\n')
			}
		}
		_ = fields.WriteByte('\n')
		if !c.Writer.Written() {
			c.Header("Content-Type", "text/event-stream")
			c.Header("Cache-Control", "no-cache")
			c.Header("X-Accel-Buffering", "no")
			c.Status(resp.StatusCode)
		}
		_, err := c.Writer.Write(fields.Bytes())
		c.Writer.Flush()
		data.Reset()
		fields.Reset()
		return err == nil
	}
	defer func() { s.settle(s.tracker.Status, s.tracker.FinalUsage()) }()
	ok := true
	for scanner.Scan() {
		line := scanner.Bytes()
		switch {
		case len(line) == 0:
			ok = emit()
		case bytes.HasPrefix(line, []byte("data:")):
			_, _ = data.Write(bytes.TrimPrefix(line[5:], []byte(" ")))
			_ = data.WriteByte('\n')
		default:
			_, _ = fields.Write(line)
			_ = fields.WriteByte('\n')
		}
		if !ok || data.Len()+fields.Len() > limit {
			ok = false
			break
		}
	}
	if ok && scanner.Err() == nil && emit() && s.tracker.SawDataEvent {
		// The CLI requires the sentinel even when the server closes the stream
		// immediately after a terminal interaction event.
		if !sawDone && service.GeminiInteractionUsageReady(s.tracker.Status) {
			_, _ = c.Writer.WriteString("data: [DONE]\n\n")
			c.Writer.Flush()
		}
		return
	}
	if c.Request.Context().Err() != nil {
		return
	}
	r.log.Warn("gemini.interaction_stream_interrupted", zap.Error(scanner.Err()), zap.NamedError("rewrite_error", s.rewriteErr))
	if !c.Writer.Written() {
		googleError(c, 502, "Invalid interaction stream")
		return
	}
	_, _ = c.Writer.WriteString("event: error\ndata: {\"event_type\":\"error\",\"error\":{\"code\":502,\"message\":\"Interaction stream interrupted\"}}\n\n")
	c.Writer.Flush()
}
