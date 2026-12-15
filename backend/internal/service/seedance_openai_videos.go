package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
)

// Seedance video accounts speak Ark to downstream clients. The upstream API
// may be native Ark, or an OpenAI-style asynchronous video queue (for example
// dramaya: POST /v1/videos, GET/DELETE /v1/videos/{id}). The gateway converts
// requests and responses so clients, billing and the task catalog only ever
// observe the Ark task shape.
const (
	SeedanceUpstreamAPIArk          = "ark"
	SeedanceUpstreamAPIOpenAIVideos = "openai_videos"

	EndpointOpenAIVideosCreate = "/v1/videos"

	// The upstream accepts at most 50 MiB per uploaded reference file.
	openAIVideosMaxUploadBytes = 50 << 20
)

// SeedanceUpstreamAPI is only configurable on Video platform Seedance accounts.
// OpenAI platform accounts with the Seedance capability always speak Ark.
func (a *Account) SeedanceUpstreamAPI() string {
	if a == nil || a.Platform != PlatformVideo || a.VideoProtocol() != VideoProtocolSeedance {
		return SeedanceUpstreamAPIArk
	}
	if value, _ := a.Credentials["seedance_upstream_api"].(string); strings.TrimSpace(value) == SeedanceUpstreamAPIOpenAIVideos {
		return SeedanceUpstreamAPIOpenAIVideos
	}
	return SeedanceUpstreamAPIArk
}

func (a *Account) SeedanceUsesOpenAIVideos() bool {
	return a.SeedanceUpstreamAPI() == SeedanceUpstreamAPIOpenAIVideos
}

func validateSeedanceUpstreamAPI(account *Account) error {
	raw, exists := account.Credentials["seedance_upstream_api"]
	if !exists {
		return nil
	}
	value, ok := raw.(string)
	if !ok || (value != SeedanceUpstreamAPIArk && value != SeedanceUpstreamAPIOpenAIVideos) {
		return fmt.Errorf("seedance_upstream_api must be ark or openai_videos")
	}
	if value == SeedanceUpstreamAPIOpenAIVideos {
		if account.VideoProtocol() != VideoProtocolSeedance {
			return fmt.Errorf("seedance_upstream_api requires video_protocol seedance")
		}
		// The default base URL is Ark's; an OpenAI-style queue has no default.
		if strings.TrimSpace(account.GetCredential("base_url")) == "" {
			return fmt.Errorf("seedance_upstream_api openai_videos requires base_url")
		}
	}
	return nil
}

func buildOpenAIVideosURL(base, resource, id string) (string, error) {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	for _, suffix := range []string{"/videos/generations", "/videos", "/files"} {
		base = strings.TrimSuffix(base, suffix)
	}
	if !strings.HasSuffix(base, "/v1") {
		base += "/v1"
	}
	target := base + "/" + resource
	if id != "" {
		if err := validateUpstreamPathSegment("video task ID", id); err != nil {
			return "", fmt.Errorf("invalid Seedance task ID")
		}
		target += "/" + id
	}
	return target, nil
}

// Ark weak prompt parameters ("--ratio 16:9 --dur 5"). Timing and resolution
// were already validated and pinned as body fields by the Seedance normalizer.
var arkPromptFlagPattern = regexp.MustCompile(`(?i)(^|\s)--(ratio|rt|resolution|rs|duration|dur|frames|seed|camerafixed|cf|watermark|wm)\s+(\S+)`)

type openAIVideosReference struct {
	Type   string `json:"type"`
	Role   string `json:"role"`
	Source string `json:"source"`
}

type arkMediaItem struct {
	kind string // image, video, audio
	role string
	url  string
}

// parseArkContentForOpenAIVideos validates the Ark content array against the
// subset an OpenAI-style video queue can represent faithfully.
func parseArkContentForOpenAIVideos(body []byte) (prompt string, flags map[string]string, media []arkMediaItem, err error) {
	flags = map[string]string{}
	var texts []string
	for _, item := range gjson.GetBytes(body, "content").Array() {
		role := strings.TrimSpace(item.Get("role").String())
		switch item.Get("type").String() {
		case "text":
			text := item.Get("text").String()
			for _, match := range arkPromptFlagPattern.FindAllStringSubmatch(text, -1) {
				name := strings.ToLower(match[2])
				switch name {
				case "rt":
					name = "ratio"
				case "cf":
					name = "camerafixed"
				case "wm":
					name = "watermark"
				}
				if previous, ok := flags[name]; ok && previous != match[3] {
					return "", nil, nil, fmt.Errorf("conflicting Seedance --%s prompt parameters", name)
				}
				flags[name] = match[3]
			}
			if text = strings.TrimSpace(arkPromptFlagPattern.ReplaceAllString(text, "$1")); text != "" {
				texts = append(texts, text)
			}
		case "image_url":
			switch role {
			case "", "first_frame", "last_frame", "reference_image":
			default:
				return "", nil, nil, fmt.Errorf("unsupported Seedance image role %q for this upstream", role)
			}
			media = append(media, arkMediaItem{kind: "image", role: role, url: strings.TrimSpace(item.Get("image_url.url").String())})
		case "video_url":
			if role != "" && role != "reference_video" {
				return "", nil, nil, fmt.Errorf("unsupported Seedance video role %q for this upstream", role)
			}
			media = append(media, arkMediaItem{kind: "video", role: role, url: strings.TrimSpace(item.Get("video_url.url").String())})
		case "audio_url":
			if role != "" && role != "reference_audio" {
				return "", nil, nil, fmt.Errorf("unsupported Seedance audio role %q for this upstream", role)
			}
			media = append(media, arkMediaItem{kind: "audio", role: role, url: strings.TrimSpace(item.Get("audio_url.url").String())})
		case "draft_task":
			return "", nil, nil, fmt.Errorf("this upstream does not support Seedance draft tasks")
		default:
			return "", nil, nil, fmt.Errorf("unsupported Seedance content type %q for this upstream", item.Get("type").String())
		}
	}
	prompt = strings.Join(texts, "\n")
	if prompt == "" {
		return "", nil, nil, fmt.Errorf("this Seedance upstream requires a non-empty text prompt")
	}
	for _, m := range media {
		if m.url == "" {
			return "", nil, nil, fmt.Errorf("invalid video request: Seedance %s content is missing its url", m.kind)
		}
		if !strings.HasPrefix(m.url, "https://") && !strings.HasPrefix(m.url, "data:") {
			return "", nil, nil, fmt.Errorf("this Seedance upstream only accepts HTTPS or base64 data URL %s references", m.kind)
		}
	}
	return prompt, flags, media, nil
}

// validateSeedanceOpenAIVideosRequest runs before scheduling commits to an
// account, so mixed Ark/OpenAI-style pools can fall back to another account.
func validateSeedanceOpenAIVideosRequest(body []byte, duration, frames int) error {
	if frames > 0 {
		return fmt.Errorf("this upstream does not support Seedance frames")
	}
	if duration == -1 {
		return fmt.Errorf("this upstream does not support Seedance smart duration -1; specify duration in seconds")
	}
	if gjson.GetBytes(body, "draft").Type == gjson.True {
		return fmt.Errorf("this upstream does not support Seedance draft")
	}
	if strings.TrimSpace(gjson.GetBytes(body, "callback_url").String()) != "" {
		return fmt.Errorf("callback_url is not supported by this upstream; poll the task endpoint instead")
	}
	if gjson.GetBytes(body, "return_last_frame").Type == gjson.True {
		return fmt.Errorf("return_last_frame is not supported by this upstream")
	}
	_, _, _, err := parseArkContentForOpenAIVideos(body)
	return err
}

type openAIVideosUploadError struct {
	status  int
	message string
}

func (e *openAIVideosUploadError) Error() string { return e.message }

// buildOpenAIVideosSubmission converts a normalized Ark create body. Field
// names differ per upstream model (duration / seconds / duration_seconds,
// reference_images ...), so the upstream /media/models catalog decides them.
// Without a catalog the documented generic request shape is used.
func (s *OpenAIGatewayService) buildOpenAIVideosSubmission(ctx context.Context, account *Account, base, token string, body []byte, upstreamModel string) ([]byte, error) {
	prompt, flags, media, err := parseArkContentForOpenAIVideos(body)
	if err != nil {
		return nil, err
	}
	spec := s.openAIVideosModelSpec(ctx, account, base, token, upstreamModel)
	payload, references, err := mapArkToOpenAIVideos(body, prompt, flags, media, upstreamModel, spec)
	if err != nil {
		return nil, err
	}
	for i := range references {
		if !strings.HasPrefix(references[i].source, "data:") {
			continue
		}
		if references[i].source, err = s.uploadOpenAIVideosReference(ctx, account, base, token, references[i].kind, references[i].source); err != nil {
			return nil, err
		}
	}
	for _, ref := range references {
		if ref.field != "" {
			list, _ := payload[ref.field].([]string)
			payload[ref.field] = append(list, ref.source)
			continue
		}
		list, _ := payload["references"].([]openAIVideosReference)
		payload["references"] = append(list, openAIVideosReference{Type: ref.kind, Role: ref.role, Source: ref.source})
	}
	return json.Marshal(payload)
}

type openAIVideosMappedReference struct {
	kind, role, source string
	field              string // model-specific URL array field, empty for references[]
}

// mapArkToOpenAIVideos is the pure field mapping; spec may be nil.
func mapArkToOpenAIVideos(body []byte, prompt string, flags map[string]string, media []arkMediaItem, upstreamModel string, spec *openAIVideosModelSpec) (map[string]any, []openAIVideosMappedReference, error) {
	payload := map[string]any{"model": upstreamModel, "prompt": prompt}
	// set writes value under the first declared field name; without a catalog
	// it uses the generic (first) name. Undeclared optional fields are dropped
	// because the upstream rejects unsupported media parameters.
	set := func(value any, names ...string) {
		if spec == nil {
			payload[names[0]] = value
			return
		}
		if input := spec.input(names...); input != nil {
			payload[input.key] = input.value(value)
		}
	}
	duration := gjson.GetBytes(body, "duration")
	if duration.Type != gjson.Number || duration.Int() <= 0 {
		return nil, nil, fmt.Errorf("this Seedance upstream requires a positive duration")
	}
	if spec != nil && spec.input("duration", "seconds", "duration_seconds") == nil {
		payload["duration"] = duration.Int()
	} else {
		set(duration.Int(), "duration", "seconds", "duration_seconds")
	}
	if resolution := strings.TrimSpace(gjson.GetBytes(body, "resolution").String()); resolution != "" {
		set(resolution, "resolution")
	}
	ratio := strings.TrimSpace(gjson.GetBytes(body, "ratio").String())
	if flag := flags["ratio"]; flag != "" {
		if ratio != "" && ratio != flag {
			return nil, nil, fmt.Errorf("conflicting Seedance ratio expressions")
		}
		ratio = flag
	}
	if ratio != "" {
		set(ratio, "aspect_ratio", "ratio")
	}
	if value := gjson.GetBytes(body, "generate_audio"); value.Type == gjson.True || value.Type == gjson.False {
		set(value.Bool(), "generate_audio")
	}
	if value := gjson.GetBytes(body, "seed"); value.Type == gjson.Number {
		set(value.Int(), "seed")
	} else if flag := flags["seed"]; flag != "" {
		seed, parseErr := strconv.ParseInt(flag, 10, 64)
		if parseErr != nil {
			return nil, nil, fmt.Errorf("invalid Seedance --seed prompt parameter")
		}
		set(seed, "seed")
	}
	if spec != nil {
		// Ark-only toggles map onto model inputs only when the model declares them.
		if value, ok := arkBoolField(body, flags, "watermark"); ok {
			set(value, "watermark")
		}
		if value, ok := arkBoolField(body, flags, "camera_fixed"); ok {
			movement := "auto"
			if value {
				movement = "fixed"
			}
			set(movement, "camera_movement")
		}
	}

	images := 0
	for _, m := range media {
		if m.kind == "image" {
			images++
		}
	}
	references := make([]openAIVideosMappedReference, 0, len(media))
	for _, m := range media {
		role := "reference"
		switch m.role {
		case "first_frame", "last_frame":
			role = m.role
		case "":
			// Ark treats a single unlabeled image as the first frame
			// (image-to-video) when the model has a first-frame input.
			if m.kind == "image" && images == 1 && (spec == nil || spec.references["first_frame"] != nil) {
				role = "first_frame"
			}
		}
		ref := openAIVideosMappedReference{kind: m.kind, role: role, source: m.url}
		if spec != nil {
			capability := map[string]string{"image": "images", "video": "videos", "audio": "audios"}[m.kind]
			if role != "reference" {
				capability = role
			}
			declared := spec.references[capability]
			if declared == nil {
				return nil, nil, fmt.Errorf("upstream model %s does not accept %s references", upstreamModel, strings.ReplaceAll(capability, "_", " "))
			}
			if declared.field != "" && role == "reference" {
				ref.field = declared.field
			}
		}
		references = append(references, ref)
	}
	return payload, references, nil
}

func arkBoolField(body []byte, flags map[string]string, name string) (bool, bool) {
	if value := gjson.GetBytes(body, name); value.Type == gjson.True || value.Type == gjson.False {
		return value.Bool(), true
	}
	flagName := strings.ReplaceAll(name, "_", "")
	if flag, ok := flags[flagName]; ok {
		parsed, err := strconv.ParseBool(flag)
		return parsed, err == nil
	}
	return false, false
}

type openAIVideosInput struct {
	key     string
	options []string
}

// value adapts an enum value to the model's spelling, e.g. Ark "adaptive" to
// the A channel's "Auto" or a case-only difference. Unknown values pass
// through for the upstream to validate.
func (in *openAIVideosInput) value(value any) any {
	text, ok := value.(string)
	if !ok || len(in.options) == 0 {
		return value
	}
	for _, option := range in.options {
		if option == text {
			return text
		}
	}
	for _, option := range in.options {
		if strings.EqualFold(option, text) {
			return option
		}
	}
	aliases := map[string][]string{"adaptive": {"auto"}, "auto": {"adaptive"}, "keep_ratio": {"adaptive", "auto"}}
	for _, alias := range aliases[strings.ToLower(text)] {
		for _, option := range in.options {
			if strings.EqualFold(option, alias) {
				return option
			}
		}
	}
	return text
}

type openAIVideosReferenceSpec struct {
	field string
}

type openAIVideosModelSpec struct {
	inputs     map[string]*openAIVideosInput
	references map[string]*openAIVideosReferenceSpec
}

func (spec *openAIVideosModelSpec) input(names ...string) *openAIVideosInput {
	for _, name := range names {
		if input := spec.inputs[name]; input != nil {
			return input
		}
	}
	return nil
}

func parseOpenAIVideosCatalog(body []byte) map[string]*openAIVideosModelSpec {
	if !gjson.ValidBytes(body) {
		return nil
	}
	specs := map[string]*openAIVideosModelSpec{}
	for _, model := range gjson.GetBytes(body, "data").Array() {
		id := strings.TrimSpace(model.Get("id").String())
		if id == "" || (model.Get("type").Exists() && model.Get("type").String() != "video") {
			continue
		}
		spec := &openAIVideosModelSpec{inputs: map[string]*openAIVideosInput{}, references: map[string]*openAIVideosReferenceSpec{}}
		for _, input := range model.Get("inputs").Array() {
			name := strings.TrimSpace(input.Get("name").String())
			if target := input.Get("target").String(); name == "" || name == "prompt" || target != "" && target != "body" {
				continue
			}
			key := firstNonEmptyString(input.Get("runtime_key").String(), name)
			entry := &openAIVideosInput{key: key}
			for _, option := range input.Get("options").Array() {
				if value := option.Get("value"); value.Type == gjson.String {
					entry.options = append(entry.options, value.String())
				}
			}
			spec.inputs[name] = entry
		}
		model.Get("references").ForEach(func(kind, value gjson.Result) bool {
			if value.IsObject() {
				ref := &openAIVideosReferenceSpec{}
				if format := value.Get("item_format").String(); format == "" || format == "url" {
					ref.field = strings.TrimSpace(value.Get("field").String())
				}
				spec.references[kind.String()] = ref
			}
			return true
		})
		specs[id] = spec
	}
	return specs
}

type openAIVideosCatalogEntry struct {
	specs   map[string]*openAIVideosModelSpec
	expires time.Time
}

const openAIVideosCatalogTTL = 5 * time.Minute

var openAIVideosCatalogCache sync.Map

// openAIVideosModelSpec reads the upstream key's catalog (cached briefly). A
// missing catalog or model is not fatal: the generic request shape is used and
// the upstream remains the authority on validation.
func (s *OpenAIGatewayService) openAIVideosModelSpec(ctx context.Context, account *Account, base, token, model string) *openAIVideosModelSpec {
	digest := sha256.Sum256([]byte(token))
	cacheKey := fmt.Sprintf("%d|%s|%x", account.ID, base, digest[:8])
	var specs map[string]*openAIVideosModelSpec
	cached, _ := openAIVideosCatalogCache.Load(cacheKey)
	if entry, ok := cached.(openAIVideosCatalogEntry); ok && time.Now().Before(entry.expires) {
		specs = entry.specs
	} else if specs = s.fetchOpenAIVideosCatalog(ctx, account, base, token); specs != nil {
		openAIVideosCatalogCache.Store(cacheKey, openAIVideosCatalogEntry{specs: specs, expires: time.Now().Add(openAIVideosCatalogTTL)})
	}
	if spec := specs[model]; spec != nil {
		return spec
	}
	for id, spec := range specs {
		if strings.EqualFold(id, model) {
			return spec
		}
	}
	return nil
}

func (s *OpenAIGatewayService) fetchOpenAIVideosCatalog(ctx context.Context, account *Account, base, token string) map[string]*openAIVideosModelSpec {
	target, err := buildOpenAIVideosURL(base, "media/models", "")
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(WithHTTPUpstreamRedirectsDisabled(ctx), http.MethodGet, target, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	account.ApplyHeaderOverrides(req.Header)
	proxy := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxy = account.Proxy.URL()
	}
	resp, err := s.httpUpstream.Do(req, proxy, account.ID, account.Concurrency)
	if err != nil {
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	body, err := ReadUpstreamResponseBody(resp.Body, s.cfg, nil, nil)
	if err != nil {
		return nil
	}
	specs := parseOpenAIVideosCatalog(body)
	if len(specs) == 0 {
		return nil
	}
	return specs
}

// uploadOpenAIVideosReference stores a base64 data URL with the upstream's JSON
// file API. It deliberately bypasses creation write tracking: an upload never
// creates a billable task, so failures still prove the task was not submitted.
func (s *OpenAIGatewayService) uploadOpenAIVideosReference(ctx context.Context, account *Account, base, token, kind, dataURL string) (string, error) {
	header, encoded, ok := strings.Cut(strings.TrimPrefix(dataURL, "data:"), ",")
	mime, isBase64 := strings.CutSuffix(header, ";base64")
	mime = strings.ToLower(strings.TrimSpace(mime))
	if !ok || !isBase64 || !strings.HasPrefix(mime, kind+"/") {
		return "", &openAIVideosUploadError{status: http.StatusBadRequest, message: fmt.Sprintf("Seedance %s data URL must be base64 encoded %s/*", kind, kind)}
	}
	encoded = strings.TrimSpace(encoded)
	decoded, decodeErr := base64.StdEncoding.DecodeString(encoded)
	if decodeErr != nil || len(decoded) == 0 {
		return "", &openAIVideosUploadError{status: http.StatusBadRequest, message: fmt.Sprintf("Seedance %s data URL is not valid base64", kind)}
	}
	if len(decoded) > openAIVideosMaxUploadBytes {
		return "", &openAIVideosUploadError{status: http.StatusRequestEntityTooLarge, message: fmt.Sprintf("Seedance %s reference exceeds the upstream 50 MiB upload limit", kind)}
	}
	target, err := buildOpenAIVideosURL(base, "files", "")
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(map[string]string{"file_b64": encoded, "mime_type": mime})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(WithHTTPUpstreamRedirectsDisabled(ctx), http.MethodPost, target, bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	account.ApplyHeaderOverrides(req.Header)
	proxy := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxy = account.Proxy.URL()
	}
	resp, err := s.httpUpstream.Do(req, proxy, account.ID, account.Concurrency)
	if err != nil {
		return "", &openAIVideosUploadError{status: http.StatusBadGateway, message: "Seedance reference upload to upstream failed"}
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := ReadUpstreamResponseBody(resp.Body, s.cfg, nil, nil)
	if err != nil {
		return "", &openAIVideosUploadError{status: http.StatusBadGateway, message: "Seedance reference upload returned an unreadable response"}
	}
	if resp.StatusCode >= 300 {
		status := http.StatusBadGateway
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusRequestEntityTooLarge || resp.StatusCode == http.StatusBadRequest {
			status = resp.StatusCode
		}
		_, message := openAIVideosErrorDetails(body)
		if message == "" {
			message = fmt.Sprintf("status %d", resp.StatusCode)
		}
		return "", &openAIVideosUploadError{status: status, message: "Seedance reference upload rejected by upstream: " + message}
	}
	link := strings.TrimSpace(gjson.GetBytes(body, "url").String())
	if !strings.HasPrefix(link, "https://") {
		return "", &openAIVideosUploadError{status: http.StatusBadGateway, message: "Seedance reference upload returned no HTTPS url"}
	}
	return link, nil
}

func openAIVideosErrorDetails(body []byte) (code, message string) {
	root := gjson.ParseBytes(body)
	errValue := root.Get("error")
	switch {
	case errValue.IsObject():
		message = errValue.Get("message").String()
		code = firstNonEmptyString(errValue.Get("code").String(), errValue.Get("type").String())
	case errValue.Type == gjson.String:
		message = errValue.String()
	}
	if message == "" {
		message = root.Get("message").String()
	}
	if code == "" {
		code = firstNonEmptyString(root.Get("errorCode").String(), root.Get("code").String())
	}
	return strings.TrimSpace(code), strings.TrimSpace(message)
}

// OpenAIVideosExplicitRejection mirrors the Ark rule for confirmed rejections:
// a complete JSON error without any task identity proves no task was created.
func OpenAIVideosExplicitRejection(body []byte) bool {
	if !gjson.ValidBytes(body) || !gjson.ParseBytes(body).IsObject() {
		return false
	}
	for _, field := range []string{"id", "task_id"} {
		if strings.TrimSpace(gjson.GetBytes(body, field).String()) != "" {
			return false
		}
	}
	if gjson.GetBytes(body, "error").IsObject() {
		return true
	}
	_, message := openAIVideosErrorDetails(body)
	return message != ""
}

func arkErrorBody(status int, code, message string) []byte {
	if code == "" {
		code = "UpstreamError"
		if status >= 400 && status < 500 {
			code = "InvalidParameter"
		}
	}
	if message == "" {
		message = http.StatusText(status)
	}
	body, _ := json.Marshal(map[string]any{"error": map[string]string{"code": code, "message": message, "type": "upstream_error"}})
	return body
}

func arkSeedanceStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "succeeded", "success":
		return "succeeded"
	case "failed", "error":
		return "failed"
	case "cancelled", "canceled":
		return "cancelled"
	case "expired":
		return "expired"
	case "queued", "pending", "submitted":
		return "queued"
	default:
		// running, processing, in_progress, cancel_requested and future states.
		return "running"
	}
}

func openAIVideosNumber(value gjson.Result) (float64, bool) {
	switch value.Type {
	case gjson.Number:
		return value.Float(), validVideoContractNumber(value.Float())
	case gjson.String:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(value.String()), 64)
		return parsed, err == nil && validVideoContractNumber(parsed)
	}
	return 0, false
}

func openAIVideosTimestamp(value gjson.Result) (int64, bool) {
	if value.Type == gjson.Number && value.Int() > 0 {
		return value.Int(), true
	}
	if value.Type == gjson.String {
		if parsed, err := time.Parse(time.RFC3339, value.String()); err == nil {
			return parsed.Unix(), true
		}
	}
	return 0, false
}

// openAIVideosTaskToArk renders an upstream task as an Ark content generation task.
func openAIVideosTaskToArk(body []byte, fallbackID string) ([]byte, error) {
	if !gjson.ValidBytes(body) || !gjson.ParseBytes(body).IsObject() {
		return nil, fmt.Errorf("invalid upstream video task response")
	}
	root := gjson.ParseBytes(body)
	id := firstNonEmptyString(root.Get("id").String(), root.Get("task_id").String(), fallbackID)
	if id == "" {
		return nil, fmt.Errorf("upstream video task response missing task ID")
	}
	status := arkSeedanceStatus(root.Get("status").String())
	task := map[string]any{"id": id, "status": status}
	if model := root.Get("model").String(); model != "" {
		task["model"] = model
	}
	if status == "succeeded" {
		link := root.Get("video_url").String()
		if link == "" {
			link = root.Get("data.0.url").String()
		}
		if strings.HasPrefix(link, "https://") || strings.HasPrefix(link, "http://") {
			task["content"] = map[string]any{"video_url": link}
		}
	}
	if status == "failed" || status == "expired" || status == "cancelled" {
		if code, message := openAIVideosErrorDetails(body); message != "" || code != "" {
			if code == "" {
				code = "UpstreamTaskFailed"
			}
			task["error"] = map[string]string{"code": code, "message": message}
		}
	}
	if resolution := root.Get("resolution").String(); resolution != "" {
		task["resolution"] = resolution
	}
	if ratio := firstNonEmptyString(root.Get("aspect_ratio").String(), root.Get("ratio").String()); ratio != "" {
		task["ratio"] = ratio
	}
	for _, field := range []string{"seconds", "duration"} {
		if value, ok := openAIVideosNumber(root.Get(field)); ok && value > 0 {
			task["duration"] = value
			break
		}
	}
	if seed := root.Get("seed"); seed.Type == gjson.Number {
		task["seed"] = seed.Int()
	}
	for _, field := range []string{"created_at", "createdAt"} {
		if created, ok := openAIVideosTimestamp(root.Get(field)); ok {
			task["created_at"] = created
			break
		}
	}
	for _, field := range []string{"updated_at", "updatedAt", "completedAt"} {
		if updated, ok := openAIVideosTimestamp(root.Get(field)); ok {
			task["updated_at"] = updated
			break
		}
	}
	return json.Marshal(task)
}

func arkResponseFrom(resp *http.Response, status int) *http.Response {
	copy := *resp
	copy.StatusCode = status
	copy.Header = resp.Header.Clone()
	copy.Header.Set("Content-Type", "application/json")
	copy.Header.Del("Content-Length")
	copy.Header.Del("Location")
	return &copy
}

// forwardSeedanceOpenAIVideos serves the Ark task API from an OpenAI-style
// video queue. Creates are never retried; errors keep their HTTP status.
func (s *OpenAIGatewayService) forwardSeedanceOpenAIVideos(ctx context.Context, c *gin.Context, account *Account, endpoint GrokMediaEndpoint, taskID string, body []byte) (*OpenAIForwardResult, error) {
	base, err := s.validateUpstreamBaseURL(account.VideoBaseURL())
	if err != nil {
		return nil, err
	}
	token := strings.TrimSpace(account.GetCredential("api_key"))
	if token == "" {
		return nil, fmt.Errorf("seedance account missing api_key")
	}
	id := strings.TrimPrefix(taskID, "seedance:")
	started := time.Now()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	ctx = WithHTTPUpstreamRedirectsDisabled(ctx)

	model, upstreamModel := "", ""
	var requestInfo GrokMediaRequestInfo
	method, target := http.MethodGet, ""
	var payload []byte
	switch endpoint {
	case SeedanceEndpointCreate:
		if err := rejectPrivateVideoCallback(c, account, body); err != nil {
			return nil, err
		}
		info, parseErr := ParseSeedanceRequest(body)
		if parseErr != nil {
			return nil, parseErr
		}
		model = info.Model
		upstreamModel = account.GetMappedModel(model)
		body, requestInfo, err = s.NormalizeSeedanceSubmissionForAccount(ctx, body, account)
		if err != nil {
			return nil, err
		}
		payload, err = s.buildOpenAIVideosSubmission(ctx, account, base, token, body, upstreamModel)
		if err != nil {
			status, code := http.StatusBadRequest, "InvalidParameter"
			var uploadErr *openAIVideosUploadError
			if errors.As(err, &uploadErr) {
				status = uploadErr.status
				if status >= 500 {
					code = "UpstreamError"
				}
			}
			c.Data(status, "application/json", arkErrorBody(status, code, err.Error()))
			return nil, err
		}
		target, err = buildOpenAIVideosURL(base, "videos", "")
		method = http.MethodPost
	case SeedanceEndpointStatus, SeedanceEndpointDelete:
		if strings.TrimSpace(id) == "" {
			return nil, fmt.Errorf("invalid Seedance task ID")
		}
		target, err = buildOpenAIVideosURL(base, "videos", id)
		if endpoint == SeedanceEndpointDelete {
			method = http.MethodDelete
		}
	default:
		return nil, fmt.Errorf("unsupported Seedance endpoint")
	}
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
		// One key per gateway submission: the gateway never retries creates,
		// and a fresh key prevents replaying another submission's task.
		req.Header.Set("Idempotency-Key", uuid.NewString())
	}
	account.ApplyHeaderOverrides(req.Header)
	proxy := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxy = account.Proxy.URL()
	}
	resp, err := s.doVideoUpstreamRequest(req, proxy, account.ID, account.Concurrency)
	SetOpsLatencyMs(c, OpsUpstreamLatencyMsKey, time.Since(started).Milliseconds())
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	responseBody, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, openAITooLargeError)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		code, message := openAIVideosErrorDetails(responseBody)
		s.writeNativeVideoResponse(c, account, arkResponseFrom(resp, resp.StatusCode), arkErrorBody(resp.StatusCode, code, message), taskID)
		return nil, fmt.Errorf("seedance upstream status %d", resp.StatusCode)
	}

	result := &OpenAIForwardResult{Model: model, BillingModel: model, UpstreamModel: upstreamModel, Duration: time.Since(started), ResponseHeaders: resp.Header.Clone()}
	result.VideoResolution = requestInfo.Resolution
	result.VideoDurationSeconds = requestInfo.DurationSeconds
	result.VideoDurationSecondsExact = requestInfo.DurationSecondsExact
	var arkBody []byte
	switch endpoint {
	case SeedanceEndpointCreate:
		upstreamID := firstNonEmptyString(gjson.GetBytes(responseBody, "id").String(), gjson.GetBytes(responseBody, "task_id").String())
		if upstreamID == "" {
			return nil, fmt.Errorf("seedance create response missing task ID")
		}
		arkBody, _ = json.Marshal(map[string]string{"id": upstreamID})
		result.ResponseID = SeedanceTaskKey(upstreamID)
		result.AsyncTaskStatus = "processing"
	case SeedanceEndpointStatus:
		arkBody, err = openAIVideosTaskToArk(responseBody, "")
		if err != nil {
			return nil, err
		}
		if upstreamID := gjson.GetBytes(arkBody, "id").String(); upstreamID != id {
			return nil, fmt.Errorf("unexpected upstream response: Seedance returned a different task ID")
		}
		result.ResponseID = taskID
		result.UpstreamModel = gjson.GetBytes(arkBody, "model").String()
		result.AsyncTaskStatus, result.AsyncTaskURL, result.AsyncTaskError = videoTaskObservation(VideoProtocolSeedance, arkBody)
		if gjson.GetBytes(arkBody, "status").String() == "succeeded" {
			// No token usage upstream: billing uses the frozen video price and
			// falls back to the reserved duration when no duration is returned.
			if resolution := gjson.GetBytes(arkBody, "resolution").String(); resolution != "" {
				result.VideoResolution = resolution
			}
			if duration := gjson.GetBytes(arkBody, "duration").Float(); duration > 0 {
				result.VideoDurationSecondsExact = duration
				result.VideoDurationSeconds = int(math.Ceil(duration))
			}
		}
	case SeedanceEndpointDelete:
		// Cancellation is best effort: cancel_requested maps to running, and an
		// empty 204 stays empty like Ark. Unparseable bodies collapse to {}.
		result.AsyncTaskStatus = "processing"
		if len(bytes.TrimSpace(responseBody)) > 0 {
			if arkBody, err = openAIVideosTaskToArk(responseBody, id); err != nil {
				arkBody = []byte("{}")
			} else {
				result.AsyncTaskStatus, result.AsyncTaskURL, result.AsyncTaskError = videoTaskObservation(VideoProtocolSeedance, arkBody)
			}
		}
	}
	status := http.StatusOK
	if endpoint == SeedanceEndpointDelete && arkBody == nil {
		status = resp.StatusCode
	}
	s.writeNativeVideoResponse(c, account, arkResponseFrom(resp, status), arkBody, result.ResponseID)
	return result, nil
}
