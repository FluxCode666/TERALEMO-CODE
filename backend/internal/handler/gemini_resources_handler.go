package handler

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

var geminiCollections = map[string]string{
	EndpointGeminiAgents:                service.GeminiResourceTypeAgent,
	EndpointGeminiAgents + "/templates": service.GeminiResourceTypeAgentTemplate,
	EndpointGeminiCredentials:           service.GeminiResourceTypeCredential,
	EndpointGeminiVoices:                service.GeminiResourceTypeVoice,
	EndpointGeminiEnvironments:          service.GeminiResourceTypeEnvironment,
	EndpointGeminiTriggers:              service.GeminiResourceTypeTrigger,
	EndpointGeminiWebhooks:              service.GeminiResourceTypeWebhook,
}

// GeminiResource routes only the registered resource collections and RPC actions.
func (h *GatewayHandler) GeminiResource(c *gin.Context) {
	r := h.geminiAPIRequest(c)
	if r == nil {
		return
	}
	collection, _, _ := strings.Cut(c.FullPath(), "/:id")
	kind := geminiCollections[collection]
	if kind == "" {
		googleError(c, 404, "Unknown Gemini resource")
		return
	}
	r.projectResource = kind == service.GeminiResourceTypeWebhook || kind == service.GeminiResourceTypeTrigger
	r.path = collection
	method := c.Request.Method
	id, action, hasAction := strings.Cut(c.Param("id"), ":")
	executions := strings.HasSuffix(c.FullPath(), "/executions")
	if hasAction && (kind != service.GeminiResourceTypeWebhook || method != http.MethodPost || id == "" || action != "ping" && action != "rotateSigningSecret") {
		googleError(c, 404, "Unknown Gemini resource action")
		return
	}
	if id == "" && method == http.MethodGet {
		switch kind {
		case service.GeminiResourceTypeTrigger:
			r.copyQuery("page_size", "page_token", "filter")
			r.forward(r.importTriggers)
		case service.GeminiResourceTypeVoice:
			r.listVoices()
		default:
			r.listResources(kind)
		}
		return
	}
	var record *service.GeminiAPIResource
	if id != "" {
		if method == http.MethodPost && !hasAction && !executions {
			googleError(c, 404, "Unknown Gemini action")
			return
		}
		if kind == service.GeminiResourceTypeVoice && method == http.MethodGet && !strings.HasPrefix(id, "voice_") {
			name, ok := service.NormalizeGeminiVoiceID(id)
			if !ok {
				googleError(c, 400, "Invalid voice ID")
				return
			}
			r.path += "/" + name
			r.forward(func(resp *http.Response) {
				data, ok := r.readResponse(resp)
				if !ok {
					return
				}
				if gjson.GetBytes(data, "type").String() != "prebuilt" {
					googleError(c, 404, "Voice not found")
					return
				}
				c.Data(resp.StatusCode, "application/json", data)
			})
			return
		}
		record = r.resolve(kind, id)
		if record == nil {
			return
		}
		upstreamID := record.UpstreamID
		if kind == service.GeminiResourceTypeAgentTemplate && method != http.MethodGet {
			if strings.Contains(id, "@") {
				googleError(c, 400, "Use the unversioned template ID to update or delete a template")
				return
			}
			upstreamID, _, _ = strings.Cut(upstreamID, "@")
		}
		r.path += "/" + upstreamID
		if hasAction {
			r.path += ":" + action
		}
		if executions {
			r.path += "/executions"
			r.copyQuery("page_size", "page_token")
			if method == http.MethodPost {
				model, _ := record.Metadata["agent"].(string)
				if model == "" {
					googleError(c, 400, "Missing trigger agent")
					return
				}
				if !r.prepareModel(model) {
					return
				}
			}
			r.forward(func(resp *http.Response) { r.triggerExecutions(resp, record) })
			return
		}
	}
	var suppliedID string
	if method == http.MethodPatch || method == http.MethodPost && (!hasAction || c.Request.ContentLength != 0) {
		if !r.readJSON() {
			return
		}
		if method == http.MethodPatch {
			r.copyQuery("update_mask", "updateMask")
		}
		if !hasAction {
			var ok bool
			suppliedID, ok = r.prepareResource(kind, record)
			if !ok {
				return
			}
		}
	}
	r.forward(func(resp *http.Response) {
		if method == http.MethodDelete {
			if err := h.geminiResources.Forget(c.Request.Context(), record); err != nil {
				r.resourceError(err)
				return
			}
			// gemini-api decodes successful deletes as a Google Empty response.
			c.JSON(http.StatusOK, gin.H{})
			return
		}
		data, ok := r.readResponse(resp)
		if !ok {
			return
		}
		if kind == service.GeminiResourceTypeVoice && method == http.MethodPost {
			if !r.billVoice(data) {
				return
			}
			if gjson.GetBytes(data, "id").String() == "" {
				c.Data(resp.StatusCode, "application/json", data)
				return
			}
		}
		if hasAction && !gjson.GetBytes(data, "id").Exists() {
			c.Data(resp.StatusCode, "application/json", data)
			return
		}
		out, err := r.resourceResponse(kind, record, suppliedID, data)
		if err != nil {
			r.resourceError(err)
			return
		}
		c.Data(resp.StatusCode, "application/json", out)
	})
}

func (r *geminiAPIRequest) prepareResource(kind string, existing *service.GeminiAPIResource) (string, bool) {
	c := r.c
	if kind == service.GeminiResourceTypeVoice {
		model := gjson.GetBytes(r.body, "voice.model").String()
		if model == "" {
			if r.key.Group.ModelAllowlistEnabled() {
				googleError(c, 400, "Specify voice.model for this group")
				return "", false
			}
			if decision := r.h.checkSecurityAudit(c, r.log, r.key, r.subject, service.ContentModerationProtocolGemini, "", r.body); decision != nil && !decision.AllowNextStage {
				googleSecurityAuditError(c, decision)
				return "", false
			}
		} else if !r.auditModel(model) {
			return "", false
		}
		return "", true
	}
	if kind == service.GeminiResourceTypeTrigger {
		if existing == nil {
			googleError(c, 405, "Triggers are provisioned by managed agents")
			return "", false
		}
		if gjson.GetBytes(r.body, "interaction").Exists() {
			googleError(c, 400, "Trigger interactions cannot be replaced")
			return "", false
		}
	}
	if kind == service.GeminiResourceTypeAgent || kind == service.GeminiResourceTypeAgentTemplate || kind == service.GeminiResourceTypeEnvironment {
		if decision := r.h.checkSecurityAudit(c, r.log, r.key, r.subject, service.ContentModerationProtocolGemini, "", r.body); decision != nil && !decision.AllowNextStage {
			googleSecurityAuditError(c, decision)
			return "", false
		}
		if !r.rewriteResourceReferences() || !r.rewriteEnvironmentCredentials() {
			return "", false
		}
	}
	if kind != service.GeminiResourceTypeAgent && kind != service.GeminiResourceTypeAgentTemplate && kind != service.GeminiResourceTypeCredential {
		return "", true
	}
	supplied := strings.TrimSpace(gjson.GetBytes(r.body, "id").String())
	if existing != nil {
		if supplied != "" {
			upstream, _, _ := strings.Cut(existing.UpstreamID, "@")
			r.body, _ = sjson.SetBytes(r.body, "id", upstream)
		}
		return "", true
	}
	if supplied == "" && kind == service.GeminiResourceTypeAgentTemplate {
		// The API accepts an omitted template ID and supplies a name and version.
		return "", true
	}
	if !service.IsValidGeminiResourceID(supplied) || len(supplied) > 110 || geminiBuiltinAgent(supplied) || supplied == "templates" {
		googleError(c, 400, "A valid resource id is required")
		return "", false
	}
	if kind != service.GeminiResourceTypeAgentTemplate {
		_, err := r.h.geminiResources.Resolve(c.Request.Context(), r.key.ID, r.key.GroupID, kind, supplied)
		if err == nil {
			r.resourceError(service.ErrGeminiAPIResourceExists)
			return "", false
		}
		if !errors.Is(err, service.ErrGeminiAPIResourceNotFound) {
			r.resourceError(err)
			return "", false
		}
	}
	// The CLI lets users name resources. Namespace the upstream name so that
	// two keys can safely choose the same name within a shared project.
	upstream, err := service.NewGeminiAPIResourcePublicID(kind)
	if err != nil {
		r.resourceError(err)
		return "", false
	}
	upstream = strings.ReplaceAll(upstream, "_", "-")
	if kind == service.GeminiResourceTypeAgentTemplate {
		if prev, err := r.h.geminiResources.Resolve(c.Request.Context(), r.key.ID, r.key.GroupID, kind, supplied+"@latest"); err == nil {
			if !r.bind(prev.AccountID) {
				return "", false
			}
			upstream, _, _ = strings.Cut(prev.UpstreamID, "@")
		} else if !errors.Is(err, service.ErrGeminiAPIResourceNotFound) {
			r.resourceError(err)
			return "", false
		}
	}
	r.body, err = sjson.SetBytes(r.body, "id", upstream)
	if err != nil {
		googleError(c, 400, "Invalid Gemini resource ID")
		return "", false
	}
	return supplied, true
}

func (r *geminiAPIRequest) rewriteResourceReferences() bool {
	for _, field := range []struct{ path, kind string }{
		{"environment", service.GeminiResourceTypeEnvironment}, {"environment.environment_id", service.GeminiResourceTypeEnvironment},
		{"environment_id", service.GeminiResourceTypeEnvironment}, {"base_environment", service.GeminiResourceTypeEnvironment},
		{"base_environment.environment_id", service.GeminiResourceTypeEnvironment},
		{"from_environment", service.GeminiResourceTypeEnvironment}, {"from_agent", service.GeminiResourceTypeAgent},
		{"template", service.GeminiResourceTypeAgentTemplate}, {"base_agent", service.GeminiResourceTypeAgent},
	} {
		value := gjson.GetBytes(r.body, field.path)
		if value.Type != gjson.String || value.String() == "" || field.path == "base_agent" && geminiBuiltinAgent(value.String()) {
			continue
		}
		record := r.resolve(field.kind, value.String())
		if record == nil {
			return false
		}
		r.body, _ = sjson.SetBytes(r.body, field.path, record.UpstreamID)
	}
	return true
}

// Credentials are legal inside environment variables and network allowlists.
// Restrict traversal to environment configuration, away from user input and tool schemas.
func (r *geminiAPIRequest) rewriteEnvironmentCredentials() bool {
	if !bytes.Contains(r.body, []byte("credential")) && !bytes.Contains(r.body, []byte("\\u")) {
		return true
	}
	var doc map[string]any
	decoder := json.NewDecoder(bytes.NewReader(r.body))
	decoder.UseNumber()
	if err := decoder.Decode(&doc); err != nil {
		googleError(r.c, 400, "Invalid environment")
		return false
	}
	var walk func(any) bool
	walk = func(node any) bool {
		switch object := node.(type) {
		case []any:
			for _, v := range object {
				if !walk(v) {
					return false
				}
			}
		case map[string]any:
			for k, v := range object {
				if id, ok := v.(string); ok && k == "credential" {
					record := r.resolve(service.GeminiResourceTypeCredential, id)
					if record == nil {
						return false
					}
					object[k] = record.UpstreamID
				} else if !walk(v) {
					return false
				}
			}
		}
		return true
	}
	if !walk(doc["environment"]) || !walk(doc["base_environment"]) || !walk(doc["env"]) || !walk(doc["network"]) {
		return false
	}
	body, err := json.Marshal(doc)
	if err != nil {
		googleError(r.c, 400, "Invalid environment")
		return false
	}
	r.body = body
	return true
}

func (r *geminiAPIRequest) billVoice(data []byte) bool {
	usage := service.ExtractGeminiInteractionUsage(data)
	if usage == nil {
		return true
	}
	id, err := service.NewGeminiAPIResourcePublicID(service.GeminiResourceTypeInteraction)
	if err != nil {
		r.resourceError(err)
		return false
	}
	model := gjson.GetBytes(data, "model").String()
	if r.model == "" {
		r.model, r.originalModel, r.upstreamModel = model, model, model
	}
	r.usageRecord(r.billingRecord(id, ""), usage, model, nil)
	return true
}

func (r *geminiAPIRequest) resourceResponse(kind string, record *service.GeminiAPIResource, supplied string, data []byte) ([]byte, error) {
	root := gjson.ParseBytes(data)
	upstream := root.Get("id").String()
	if upstream == "" {
		return nil, errors.New("upstream resource id is missing")
	}
	if kind == service.GeminiResourceTypeAgentTemplate {
		name, version, versioned := strings.Cut(upstream, "@")
		if !service.IsValidGeminiResourceID(name) || versioned && !service.IsValidGeminiResourceID(version) {
			return nil, errors.New("invalid template identifier")
		}
		if record != nil && r.c.Request.Method == http.MethodPatch && record.UpstreamID != upstream {
			base, _, _ := strings.Cut(record.UpstreamID, "@")
			if name != base || !versioned {
				return nil, errors.New("unexpected template version")
			}
			supplied, _, _ = strings.Cut(record.PublicID, "@")
			record = nil
		}
		if record == nil && supplied == "" {
			generated, err := service.NewGeminiAPIResourcePublicID(kind)
			if err != nil {
				return nil, err
			}
			supplied = strings.ReplaceAll(generated, "_", "-")
		}
	}
	if record != nil && record.UpstreamID != upstream {
		return nil, errors.New("upstream resource id mismatch")
	}
	if record == nil {
		var expiry *time.Time
		if t, err := time.Parse(time.RFC3339Nano, root.Get("expire_time").String()); err == nil {
			expiry = &t
		}
		if supplied == "" {
			var err error
			record, err = r.ensureBinding(kind, upstream, "", expiry)
			if err != nil {
				return nil, err
			}
		} else {
			record = r.resource(kind, upstream)
			record.PublicID = supplied
			if kind == service.GeminiResourceTypeAgentTemplate {
				if _, version, ok := strings.Cut(upstream, "@"); ok {
					record.PublicID += "@" + version
				}
			}
			if err := r.h.geminiResources.Save(r.c.Request.Context(), record); err != nil {
				return nil, err
			}
		}
	}
	if token := root.Get("environment_key").String(); kind == service.GeminiResourceTypeEnvironment && token != "" {
		if err := r.h.geminiResources.BindRuntimeToken(r.c.Request.Context(), record, token); err != nil {
			return nil, err
		}
	}
	out, err := sjson.SetBytes(data, "id", record.PublicID)
	if err != nil {
		return nil, err
	}
	if envID := root.Get("environment_id").String(); envID != "" {
		env, err := r.ensureBinding(service.GeminiResourceTypeEnvironment, envID, "", nil)
		if err != nil {
			return nil, err
		}
		out, _ = sjson.SetBytes(out, "environment_id", env.PublicID)
	}
	for _, ref := range []struct{ field, kind string }{{"template", service.GeminiResourceTypeAgentTemplate}, {"base_agent", service.GeminiResourceTypeAgent}, {"previous_interaction_id", service.GeminiResourceTypeInteraction}, {"interaction.agent", service.GeminiResourceTypeAgent}} {
		id := root.Get(ref.field).String()
		if id == "" || geminiBuiltinAgent(id) {
			continue
		}
		related, err := r.h.geminiResources.ResolveByUpstream(r.c.Request.Context(), r.key.ID, r.account.ID, ref.kind, id)
		if errors.Is(err, service.ErrGeminiAPIResourceNotFound) {
			out, _ = sjson.DeleteBytes(out, ref.field)
			continue
		}
		if err != nil || related.GroupID != *r.key.GroupID {
			return nil, service.ErrGeminiAPIResourceNotFound
		}
		out, _ = sjson.SetBytes(out, ref.field, related.PublicID)
	}
	if kind == service.GeminiResourceTypeCredential {
		// Credential responses contain status only. Never echo provider-specific secrets.
		fields := map[string]any{"id": record.PublicID}
		for _, k := range []string{"type", "status", "create_time", "update_time"} {
			if value := root.Get(k); value.Type == gjson.String {
				fields[k] = value.String()
			}
		}
		out, err = json.Marshal(fields)
		if err != nil {
			return nil, err
		}
	}
	if err := r.saveSummary(record, gjson.ParseBytes(out)); err != nil {
		return nil, err
	}
	return out, nil
}

// Only persist list-safe scalar fields. Exclude credential material, signing
// secrets, environment keys, sample audio, prompts and interaction inputs.
func (r *geminiAPIRequest) saveSummary(record *service.GeminiAPIResource, root gjson.Result) error {
	metadata := make(map[string]any)
	for _, field := range []string{"displayName", "mimeType", "sizeBytes", "state", "expirationTime", "createTime", "updateTime", "source", "sha256Hash", "display_name", "model", "type", "mode", "status", "created", "updated", "create_time", "update_time", "expire_time", "language_code", "gender", "accent", "context", "pitch", "region_code", "persona", "base_agent", "template", "environment_id", "schedule", "time_zone", "file_count", "size_bytes", "uri", "name"} {
		v := root.Get(field)
		if v.Type == gjson.String && len(v.Str) <= 1024 {
			metadata[field] = v.Str
		}
	}
	if record.ResourceType == service.GeminiResourceTypeFile {
		delete(metadata, "uri")
		delete(metadata, "name")
	}
	if record.ResourceType == service.GeminiResourceTypeTrigger {
		metadata["agent"] = root.Get("interaction.agent").String()
	}
	if record.ResourceType == service.GeminiResourceTypeWebhook {
		metadata["subscribed_events"] = root.Get("subscribed_events").Value()
	}
	name := cmp.Or(root.Get("display_name").String(), root.Get("displayName").String(), root.Get("name").String())
	return r.h.geminiResources.UpdateMetadata(r.c.Request.Context(), record.ID, name, metadata)
}

func (r *geminiAPIRequest) listResources(kind string) {
	c := r.c
	size, before, err := service.ParseGeminiAPIResourcePageParams(cmp.Or(c.Query("page_size"), c.Query("pageSize")), cmp.Or(c.Query("page_token"), c.Query("pageToken")))
	if err != nil {
		googleError(c, 400, err.Error())
		return
	}
	items, next, err := r.localResourcePage(kind, size, before)
	if err != nil {
		r.resourceError(err)
		return
	}
	collection, tokenKey := kind+"s", "next_page_token"
	if kind == service.GeminiResourceTypeFile || kind == service.GeminiResourceTypeGeneratedFile {
		tokenKey = "nextPageToken"
	}
	if kind == service.GeminiResourceTypeGeneratedFile {
		collection = "generatedFiles"
	}
	page := gin.H{collection: items}
	if next != "" {
		page[tokenKey] = next
	}
	c.JSON(200, page)
}

// Look ahead to the next matching record, including across filtered pages.
func (r *geminiAPIRequest) localResourcePage(kind string, size int, before int64) ([]gin.H, string, error) {
	items := make([]gin.H, 0, size)
	var last int64
	batch := max(size+1, service.GeminiAPIResourceListDefaultPageSize)
	for {
		records, err := r.h.geminiResources.List(r.c.Request.Context(), r.key.ID, *r.key.GroupID, kind, before, batch)
		if err != nil {
			return nil, "", err
		}
		for _, rec := range records {
			before = rec.ID
			if !r.matchesFilter(rec) {
				continue
			}
			if len(items) == size {
				return items, service.EncodeGeminiAPIResourcePageToken(last), nil
			}
			obj := gin.H(maps.Clone(rec.Metadata))
			if obj == nil {
				obj = gin.H{}
			}
			switch kind {
			case service.GeminiResourceTypeFile:
				obj["name"] = "files/" + rec.PublicID
				obj["uri"] = service.ResolveGatewayPublicOrigin(r.c) + EndpointGeminiFiles + "/" + rec.PublicID
			case service.GeminiResourceTypeGeneratedFile:
				obj["name"] = "generatedFiles/" + rec.PublicID
			default:
				obj["id"] = rec.PublicID
			}
			items = append(items, obj)
			last = rec.ID
		}
		if len(records) < batch {
			return items, "", nil
		}
	}
}

func (r *geminiAPIRequest) matchesFilter(record *service.GeminiAPIResource) bool {
	query := r.c.Request.URL.Query()
	for _, key := range []string{"mode", "template", "type", "language_code", "gender", "accent", "context", "pitch", "region_code", "persona"} {
		if len(query[key]) == 0 {
			continue
		}
		value, _ := record.Metadata[key].(string)
		if !slices.Contains(query[key], value) {
			return false
		}
	}
	return strings.Contains(strings.ToLower(record.DisplayName), strings.ToLower(query.Get("search")))
}

func (r *geminiAPIRequest) listVoices() {
	// Merge the caller's voices with the public catalog without ever returning
	// another key's custom voices. Only catalog cursors are sent to Google.
	c := r.c
	types := c.QueryArray("type")
	if len(types) > 0 && !slices.Contains(types, "prebuilt") {
		r.listResources(service.GeminiResourceTypeVoice)
		return
	}
	const prefix = "prebuilt."
	token, catalog := strings.CutPrefix(c.Query("page_token"), prefix)
	localToken := ""
	if !catalog {
		localToken = token
	}
	size, before, err := service.ParseGeminiAPIResourcePageParams(c.Query("page_size"), localToken)
	if err != nil {
		googleError(c, 400, err.Error())
		return
	}
	voices := make([]gin.H, 0, size)
	if !catalog && (len(types) == 0 || len(types) > 1) {
		var next string
		voices, next, err = r.localResourcePage(service.GeminiResourceTypeVoice, size, before)
		if err != nil {
			r.resourceError(err)
			return
		}
		if len(voices) == size {
			c.JSON(200, gin.H{"voices": voices, "next_page_token": cmp.Or(next, prefix)})
			return
		}
	}
	r.copyQuery("language_code", "gender", "accent", "context", "pitch", "region_code", "persona", "search")
	if catalog && token != "" {
		r.query.Set("page_token", token)
	}
	r.query.Set("page_size", strconv.Itoa(size-len(voices)))
	r.query.Set("type", "prebuilt")
	r.forward(func(resp *http.Response) {
		data, ok := r.readResponse(resp)
		if !ok {
			return
		}
		for _, v := range gjson.GetBytes(data, "voices").Array() {
			if v.Get("type").String() == "prebuilt" {
				if voice, ok := v.Value().(map[string]any); ok {
					voices = append(voices, voice)
				}
			}
		}
		result := gin.H{"voices": voices}
		if token := gjson.GetBytes(data, "next_page_token").String(); token != "" {
			result["next_page_token"] = prefix + token
		}
		c.JSON(200, result)
	})
}

func (r *geminiAPIRequest) importTriggers(resp *http.Response) {
	data, ok := r.readResponse(resp)
	if !ok {
		return
	}
	items := make([]json.RawMessage, 0)
	for _, item := range gjson.GetBytes(data, "triggers").Array() {
		out, err := r.resourceResponse(service.GeminiResourceTypeTrigger, nil, "", []byte(item.Raw))
		if err != nil {
			r.resourceError(err)
			return
		}
		items = append(items, out)
	}
	result := gin.H{"triggers": items}
	if token := gjson.GetBytes(data, "next_page_token").String(); token != "" {
		result["next_page_token"] = token
	}
	r.c.JSON(200, result)
}

// RunTrigger posts an empty body. Inspect the current prompt on the bound
// dedicated account, without copying it into the local trigger metadata.
func (r *geminiAPIRequest) auditTrigger() bool {
	path := strings.TrimSuffix(r.path, "/executions")
	headers := http.Header{"Accept": {"application/json"}}
	if rev := r.c.GetHeader("Api-Revision"); rev != "" {
		headers.Set("Api-Revision", rev)
	}
	resp, err := r.h.geminiCompatService.DoGeminiAIStudioHTTP(r.c.Request.Context(), r.account, http.MethodGet, path, nil, headers, nil, 0)
	if err != nil {
		googleError(r.c, 502, "Failed to retrieve the trigger")
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		r.upstreamError(resp)
		return false
	}
	data, ok := r.readResponse(resp)
	if !ok {
		return false
	}
	interaction := gjson.GetBytes(data, "interaction")
	agent := r.originalModel
	if !geminiBuiltinAgent(agent) {
		record := r.resolve(service.GeminiResourceTypeAgent, agent)
		if record == nil {
			return false
		}
		agent = record.UpstreamID
	}
	if EndpointGeminiTriggers+"/"+gjson.GetBytes(data, "id").String() != path || interaction.Get("agent").String() != agent {
		googleError(r.c, 409, "Trigger has changed. Refresh the trigger before running it.")
		return false
	}
	return r.auditPrompt([]byte(interaction.Raw))
}

func (r *geminiAPIRequest) triggerExecutions(resp *http.Response, trigger *service.GeminiAPIResource) {
	data, ok := r.readResponse(resp)
	if !ok {
		return
	}
	var doc map[string]any
	if err := decodeGeminiObject(data, &doc); err != nil {
		googleError(r.c, 502, "Invalid trigger response")
		return
	}
	items, ok := doc["trigger_executions"].([]any)
	if !ok {
		items = []any{doc}
	}
	for _, item := range items {
		execution, ok := item.(map[string]any)
		if !ok {
			continue
		}
		execution["trigger_id"] = trigger.PublicID
		if id, _ := execution["environment_id"].(string); id != "" {
			env, err := r.ensureBinding(service.GeminiResourceTypeEnvironment, id, "", nil)
			if err != nil {
				r.resourceError(err)
				return
			}
			execution["environment_id"] = env.PublicID
		}
		if id, _ := execution["interaction_id"].(string); id != "" {
			if !service.IsValidGeminiResourceID(id) {
				googleError(r.c, 502, "Invalid interaction ID")
				return
			}
			rec, err := r.h.geminiResources.ResolveByUpstream(r.c.Request.Context(), r.key.ID, r.account.ID, service.GeminiResourceTypeInteraction, id)
			if errors.Is(err, service.ErrGeminiAPIResourceNotFound) {
				agent, _ := trigger.Metadata["agent"].(string)
				rec = r.billingRecord("", "")
				rec.Model, rec.UpstreamModel, rec.UpstreamID = agent, agent, id
				// Importing historical executions is a list operation. Only the
				// explicit run request creates new billable work for this gateway.
				rec.UsageBilled = r.c.Request.Method != http.MethodPost
				rec.Metadata["agent"] = agent
				err = r.h.geminiResources.Save(r.c.Request.Context(), rec)
			}
			if err != nil {
				r.resourceError(err)
				return
			}
			if rec.GroupID != *r.key.GroupID {
				r.resourceError(service.ErrGeminiAPIResourceNotFound)
				return
			}
			execution["interaction_id"] = rec.PublicID
		}
	}
	r.c.JSON(resp.StatusCode, doc)
}
