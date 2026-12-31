package service

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const GeminiDefaultDecisionModel = "gemini-decision-2"

// GeminiInteractionRequestInfo 描述解析后的 POST /v1beta/interactions 请求元数据。
type GeminiInteractionRequestInfo struct {
	Model                 string
	Agent                 string
	EffectiveModel        string // model 优先，否则 agent
	IsAgentInteraction    bool
	Stream                bool
	Background            bool
	Store                 bool // 未显式指定时 AI Studio 默认 true
	PreviousInteractionID string
	EnvironmentID         string // 仅当 environment 引用已有环境 ID（非 "remote"/"local"）时非空
	CachedContent         string
	CustomVoiceIDs        []string // generation_config.speech_config 中的 voice_* 引用
	FileRefs              []string // 请求体中引用的全部 files/<id>（规范化为裸 ID）
	ImageSize             string   // generation_config.image_config.image_size 或 response_format.image_size
	ThinkingLevel         string   // generation_config.thinking_level，未指定时留空
}

// GeminiInteractionUsage 描述从 Interactions / Decisions API 提取的完整用量。
type GeminiInteractionUsage struct {
	ClaudeUsage
	TotalInputTokens   int
	TotalOutputTokens  int
	TotalThoughtTokens int
	TotalCachedTokens  int
	TotalToolUseTokens int
	TotalTokens        int
	ImageCount         int
	SearchCount        int
}

// GeminiResourceRewritePlan 描述入站请求发往上游前的资源 ID 与模型改写映射。
type GeminiResourceRewritePlan struct {
	UpstreamModel         string            // 非空时覆盖 model 字段
	UpstreamAgent         string            // 非空时覆盖 agent 字段
	PreviousInteractionID string            // 非空时覆盖 previous_interaction_id
	CachedContent         string            // 非空时覆盖 cached_content
	EnvironmentID         string            // 非空时覆盖 environment（字符串或对象中的 id）
	VoiceIDMap            map[string]string // public voice_* -> upstream voice_*
	FileURIMap            map[string]string // public bare file ID -> upstream file URI (https://generativelanguage.googleapis.com/v1beta/files/<upstream>)
}

// GeminiResponseFile distinguishes model-generated media from input and tool echoes.
// Only an output can establish a new upstream binding.
type GeminiResponseFile struct {
	ID, Kind                         string
	Output, Download, DownloadPrefix bool
}

// Files API names may be relative, or hosted by AI Studio or the gateway.
var geminiFileReference = regexp.MustCompile(`^(?:https?://[^/?#]+/|/)?(download/)?(?:v1(?:beta|alpha)?/)?(files|generatedFiles)/([a-zA-Z0-9][a-zA-Z0-9._-]{0,127})((?::[A-Za-z0-9_-]+)?(?:\?[^#]*)?)$`)

// ParseGeminiInteractionRequest 解析 POST /v1beta/interactions 请求体与 Accept 头。
func ParseGeminiInteractionRequest(body []byte, acceptHeader string) (*GeminiInteractionRequestInfo, error) {
	if len(bytes.TrimSpace(body)) == 0 || !gjson.ValidBytes(body) {
		return nil, fmt.Errorf("invalid JSON request body")
	}

	root := gjson.ParseBytes(body)
	if !root.IsObject() {
		return nil, fmt.Errorf("request body must be a JSON object")
	}

	// Make the routing, ownership and upstream parsers agree on a single target.
	seen := make(map[string]bool)
	var invalid bool
	root.ForEach(func(key, value gjson.Result) bool {
		k := strings.ToLower(key.String())
		switch k {
		case "cachedcontent", "previousinteractionid", "environmentid", "environment_id":
			invalid = true
		case "model", "agent", "previous_interaction_id", "cached_content", "environment", "store", "background", "stream", "generation_config", "generationconfig":
			invalid = seen[k] || k != key.String() && key.String() != "generationConfig"
			seen[k] = true
			if k == "model" || k == "agent" || k == "previous_interaction_id" || k == "cached_content" {
				invalid = invalid || value.Type != gjson.String && value.Type != gjson.Null
			}
		}
		return !invalid
	})
	if invalid || root.Get("environment.id").Exists() && root.Get("environment.environment_id").Exists() {
		return nil, fmt.Errorf("invalid or duplicate Gemini routing fields")
	}

	info := &GeminiInteractionRequestInfo{
		Model:                 strings.TrimSpace(root.Get("model").String()),
		Agent:                 strings.TrimSpace(root.Get("agent").String()),
		Background:            root.Get("background").Bool(),
		Store:                 true,
		PreviousInteractionID: strings.TrimSpace(root.Get("previous_interaction_id").String()),
		CachedContent:         strings.TrimSpace(root.Get("cached_content").String()),
	}
	generation := root.Get("generation_config")
	if !generation.Exists() {
		generation = root.Get("generationConfig")
	}
	info.ThinkingLevel = optionalStringValue(geminiExplicitThinkingLevel(generation))

	if storeRes := root.Get("store"); storeRes.Exists() && (storeRes.Type == gjson.True || storeRes.Type == gjson.False) {
		info.Store = storeRes.Bool()
	}

	if streamRes := root.Get("stream"); streamRes.Exists() && (streamRes.Type == gjson.True || streamRes.Type == gjson.False) {
		info.Stream = streamRes.Bool()
	} else if strings.Contains(strings.ToLower(acceptHeader), "text/event-stream") &&
		!strings.Contains(strings.ToLower(acceptHeader), "text/event-stream;q=0") {
		info.Stream = true
	}

	if info.Model != "" {
		info.EffectiveModel = strings.TrimPrefix(info.Model, "models/")
	} else if info.Agent != "" {
		info.EffectiveModel = info.Agent
		info.IsAgentInteraction = true
	}

	// 解析 environment：字符串且非内置关键字（"remote"/"local"）时视为已有环境 ID；
	// 对象里含 id/environment_id 时同样提取。
	if envRes := root.Get("environment"); envRes.Exists() {
		switch envRes.Type {
		case gjson.String:
			envVal := strings.TrimSpace(envRes.String())
			if envVal != "" && !isBuiltinGeminiEnvironmentKeyword(envVal) {
				info.EnvironmentID = envVal
			}
		case gjson.JSON:
			if envRes.IsObject() {
				for _, k := range []string{"id", "environment_id"} {
					if v := strings.TrimSpace(envRes.Get(k).String()); v != "" && !isBuiltinGeminiEnvironmentKeyword(v) {
						info.EnvironmentID = v
						break
					}
				}
			}
		}
	}

	// 解析图片尺寸（用于图片模型按档位计费）。
	for _, path := range []string{
		"generation_config.image_config.image_size",
		"generationConfig.imageConfig.imageSize",
		"response_format.image_size",
		"image_config.image_size",
	} {
		if v := strings.TrimSpace(root.Get(path).String()); v != "" {
			info.ImageSize = v
			break
		}
	}

	if info.ImageSize == "" {
		info.ImageSize = root.Get("response_format.#(type==\"image\").image_size").String()
	}

	// 收集自定义 voice_<id> 引用。
	voiceSeen := make(map[string]struct{})
	collectCustomVoices(root.Get("generation_config.speech_config"), voiceSeen, &info.CustomVoiceIDs)
	collectCustomVoices(root.Get("generationConfig.speechConfig"), voiceSeen, &info.CustomVoiceIDs)

	// 收集所有文件引用（input / steps / contents）。
	info.FileRefs = ExtractGeminiFileRefsFromBody(body)

	return info, nil
}

func isBuiltinGeminiEnvironmentKeyword(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "remote", "local", "default", "managed":
		return true
	default:
		return false
	}
}

func collectCustomVoices(node gjson.Result, seen map[string]struct{}, out *[]string) {
	if !node.Exists() {
		return
	}
	if node.IsArray() {
		node.ForEach(func(_, item gjson.Result) bool {
			collectCustomVoices(item, seen, out)
			return true
		})
		return
	}
	if !node.IsObject() {
		return
	}
	node.ForEach(func(k, v gjson.Result) bool {
		key := strings.ToLower(k.String())
		if v.Type == gjson.String && (key == "voice" || key == "voice_name" || key == "voicename" || key == "voice_id") {
			val := strings.TrimPrefix(strings.TrimSpace(v.String()), "voices/")
			if strings.HasPrefix(val, "voice_") {
				if _, ok := seen[val]; !ok {
					seen[val] = struct{}{}
					*out = append(*out, val)
				}
			}
		} else if v.IsObject() || v.IsArray() {
			collectCustomVoices(v, seen, out)
		}
		return true
	})
}

// ExtractGeminiFileRefsFromBody 扫描 JSON 请求体中引用到的所有 Gemini Files API 文件裸 ID（去重保序）。
// 识别：files/<id>、https://<any>/<ver>/files/<id>（出现在 uri / file_uri / fileUri 字段中）。
func ExtractGeminiFileRefsFromBody(body []byte) []string {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return nil
	}
	root := gjson.ParseBytes(body)
	seen := make(map[string]struct{})
	var refs []string
	var walk func(node gjson.Result)
	walk = func(node gjson.Result) {
		if node.IsArray() {
			node.ForEach(func(_, item gjson.Result) bool {
				walk(item)
				return true
			})
			return
		}
		if !node.IsObject() {
			return
		}
		node.ForEach(func(k, v gjson.Result) bool {
			key := k.String()
			if v.Type == gjson.String && isFileURIJSONKey(key) {
				if bareID, _, ok := ParseGeminiFileReferenceURI(v.String()); ok {
					if _, dup := seen[bareID]; !dup {
						seen[bareID] = struct{}{}
						refs = append(refs, bareID)
					}
				}
			} else if v.IsObject() || v.IsArray() {
				walk(v)
			}
			return true
		})
	}
	walk(root)
	return refs
}

func isFileURIJSONKey(key string) bool {
	switch key {
	case "uri", "file_uri", "fileUri", "download_uri", "downloadUri":
		return true
	default:
		return false
	}
}

// ParseGeminiFileReferenceURI 从 files/<id> 或 https://<host>/<ver>/files/<id>[suffix] 解析裸文件 ID 与可选后缀。
func ParseGeminiFileReferenceURI(raw string) (bareID string, suffix string, ok bool) {
	m := geminiFileReference.FindStringSubmatch(strings.TrimSpace(raw))
	if m == nil {
		return "", "", false
	}
	return m[3], m[4], true
}

func geminiResponseFile(raw, upstreamOrigin string, output bool) (GeminiResponseFile, bool) {
	raw = strings.TrimSpace(raw)
	if strings.Contains(raw, "://") && !strings.HasPrefix(raw, "https://generativelanguage.googleapis.com/") &&
		(upstreamOrigin == "" || !strings.HasPrefix(raw, strings.TrimRight(upstreamOrigin, "/")+"/")) {
		return GeminiResponseFile{}, false
	}
	m := geminiFileReference.FindStringSubmatch(raw)
	if m == nil {
		return GeminiResponseFile{}, false
	}
	kind := GeminiResourceTypeFile
	if m[2] == "generatedFiles" {
		kind = GeminiResourceTypeGeneratedFile
	}
	return GeminiResponseFile{ID: m[3], Kind: kind, Output: output, DownloadPrefix: m[1] != "",
		Download: m[1] != "" || strings.HasPrefix(m[4], ":download") || strings.Contains(m[4], "alt=media")}, true
}

// RewriteGeminiRequestResources 将入站 JSON 请求体中的模型名与网关资源 ID 改写为上游可识别的值。
func RewriteGeminiRequestResources(body []byte, plan GeminiResourceRewritePlan) ([]byte, error) {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return body, nil
	}

	out := body
	var err error
	if plan.UpstreamModel != "" && gjson.GetBytes(out, "model").Exists() {
		out, err = sjson.SetBytes(out, "model", plan.UpstreamModel)
		if err != nil {
			return nil, err
		}
	}
	if plan.UpstreamAgent != "" && gjson.GetBytes(out, "agent").Exists() {
		out, err = sjson.SetBytes(out, "agent", plan.UpstreamAgent)
		if err != nil {
			return nil, err
		}
	}
	if plan.PreviousInteractionID != "" && gjson.GetBytes(out, "previous_interaction_id").Exists() {
		out, err = sjson.SetBytes(out, "previous_interaction_id", plan.PreviousInteractionID)
		if err != nil {
			return nil, err
		}
	}
	if plan.CachedContent != "" && gjson.GetBytes(out, "cached_content").Exists() {
		out, err = sjson.SetBytes(out, "cached_content", plan.CachedContent)
		if err != nil {
			return nil, err
		}
	}
	if plan.EnvironmentID != "" {
		envRes := gjson.GetBytes(out, "environment")
		if envRes.Type == gjson.String {
			out, err = sjson.SetBytes(out, "environment", plan.EnvironmentID)
			if err != nil {
				return nil, err
			}
		} else if envRes.IsObject() {
			for _, k := range []string{"id", "environment_id"} {
				if envRes.Get(k).Exists() {
					out, err = sjson.SetBytes(out, "environment."+k, plan.EnvironmentID)
					if err != nil {
						return nil, err
					}
					break
				}
			}
		}
	}

	if len(plan.FileURIMap) == 0 && len(plan.VoiceIDMap) == 0 {
		return out, nil
	}

	// 深度改写文件 URI 与自定义语音 ID。
	var doc any
	if err := decodeOpenAIJSONUseNumber(out, &doc); err != nil {
		return out, nil
	}
	changed := rewriteRequestMapResources(doc, plan.FileURIMap, plan.VoiceIDMap)
	if !changed {
		return out, nil
	}
	rewritten, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	return rewritten, nil
}

func rewriteRequestMapResources(node any, fileURIMap, voiceIDMap map[string]string) bool {
	changed := false
	switch v := node.(type) {
	case []any:
		for _, item := range v {
			if rewriteRequestMapResources(item, fileURIMap, voiceIDMap) {
				changed = true
			}
		}
	case map[string]any:
		for k, val := range v {
			if s, ok := val.(string); ok {
				if len(fileURIMap) > 0 && isFileURIJSONKey(k) {
					if bareID, suffix, matched := ParseGeminiFileReferenceURI(s); matched {
						if upstreamURI, found := fileURIMap[bareID]; found && upstreamURI != "" {
							v[k] = appendGeminiURISuffix(upstreamURI, suffix)
							changed = true
							continue
						}
					}
				}
				if len(voiceIDMap) > 0 {
					lk := strings.ToLower(k)
					if lk == "voice" || lk == "voice_name" || lk == "voicename" || lk == "voice_id" {
						trimmed := strings.TrimSpace(s)
						hasPrefix := strings.HasPrefix(trimmed, "voices/")
						bare := strings.TrimPrefix(trimmed, "voices/")
						if upstreamVoice, found := voiceIDMap[bare]; found && upstreamVoice != "" {
							if hasPrefix {
								v[k] = "voices/" + upstreamVoice
							} else {
								v[k] = upstreamVoice
							}
							changed = true
							continue
						}
					}
				}
			} else if rewriteRequestMapResources(val, fileURIMap, voiceIDMap) {
				changed = true
			}
		}
	}
	return changed
}

func appendGeminiURISuffix(baseURI, suffix string) string {
	if suffix == "" {
		return baseURI
	}
	// 避免重复拼接已有相同后缀。
	if strings.HasSuffix(baseURI, suffix) {
		return baseURI
	}
	// 若 baseURI 已带 query 且 suffix 也以 ? 开头，则合并为 &。
	if strings.HasPrefix(suffix, "?") && strings.Contains(baseURI, "?") {
		return baseURI + "&" + strings.TrimPrefix(suffix, "?")
	}
	return baseURI + suffix
}

// ExtractGeminiInteractionUsage 从 Interactions / Decisions 响应 JSON 中提取用量与图片输出数。
// 同时支持根级 "usage" 与 SSE 事件内 "interaction.usage"。
func ExtractGeminiInteractionUsage(data []byte) *GeminiInteractionUsage {
	if len(data) == 0 || !gjson.ValidBytes(data) {
		return nil
	}
	root := gjson.ParseBytes(data)
	usageRes := root.Get("usage")
	if !usageRes.Exists() {
		usageRes = root.Get("interaction.usage")
	}

	imageCount := CountGeminiInteractionImageOutputs(data)
	if !usageRes.Exists() && imageCount == 0 {
		return nil
	}

	out := &GeminiInteractionUsage{
		ImageCount: imageCount,
	}
	if usageRes.Exists() {
		out.TotalInputTokens = int(usageRes.Get("total_input_tokens").Int())
		out.TotalOutputTokens = int(usageRes.Get("total_output_tokens").Int())
		out.TotalThoughtTokens = int(usageRes.Get("total_thought_tokens").Int())
		out.TotalCachedTokens = int(usageRes.Get("total_cached_tokens").Int())
		out.TotalToolUseTokens = int(usageRes.Get("total_tool_use_tokens").Int())
		out.TotalTokens = int(usageRes.Get("total_tokens").Int())

		// 提取 IMAGE 输出模态 token 数。
		imageTokens := 0
		usageRes.Get("output_tokens_by_modality").ForEach(func(_, item gjson.Result) bool {
			if strings.EqualFold(strings.TrimSpace(item.Get("modality").String()), "image") {
				imageTokens += int(item.Get("tokens").Int())
			}
			return true
		})

		// 提取 grounding 搜索次数。
		searchCount := 0
		usageRes.Get("grounding_tool_count").ForEach(func(_, item gjson.Result) bool {
			if c := int(item.Get("count").Int()); c > 0 {
				searchCount += c
			}
			return true
		})
		out.SearchCount = searchCount

		// 与 extractGeminiUsage 口径一致：
		// InputTokens 扣除缓存命中部分，下限为 0；
		// OutputTokens 包含推理 thought tokens。
		inputTotal := out.TotalInputTokens + out.TotalToolUseTokens
		out.ClaudeUsage = ClaudeUsage{
			InputTokens:          max(inputTotal-out.TotalCachedTokens, 0),
			OutputTokens:         out.TotalOutputTokens + out.TotalThoughtTokens,
			CacheReadInputTokens: out.TotalCachedTokens,
			ImageOutputTokens:    imageTokens,
		}
	}

	return out
}

// CountGeminiInteractionImageOutputs 统计 Interactions JSON（完整响应或 SSE interaction 对象）中
// 模型实际生成的图片块数量（内联 data 或 uri 交付均计入）。
func CountGeminiInteractionImageOutputs(data []byte) int {
	if len(data) == 0 || !gjson.ValidBytes(data) {
		return 0
	}
	root := gjson.ParseBytes(data)
	target := root
	if nested := root.Get("interaction"); nested.Exists() && nested.IsObject() {
		target = nested
	}

	count := 0
	// 新版 Interactions API: steps[].{type: "model_output", content: [{type: "image", data|uri}]}
	if steps := target.Get("steps"); steps.Exists() && steps.IsArray() {
		steps.ForEach(func(_, step gjson.Result) bool {
			if !strings.EqualFold(strings.TrimSpace(step.Get("type").String()), "model_output") {
				return true
			}
			step.Get("content").ForEach(func(_, block gjson.Result) bool {
				if isInteractionImageBlock(block) {
					count++
				}
				return true
			})
			return true
		})
	}
	// 兼容旧修订版的顶层 outputs[] 形态。
	if count == 0 {
		if outputs := target.Get("outputs"); outputs.Exists() && outputs.IsArray() {
			outputs.ForEach(func(_, block gjson.Result) bool {
				if isInteractionImageBlock(block) {
					count++
				}
				return true
			})
		}
	}
	if count == 0 && isInteractionImageBlock(target.Get("output_image")) {
		count = 1
	}
	return count
}

func isInteractionImageBlock(block gjson.Result) bool {
	if !block.IsObject() {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(block.Get("type").String()), "image") {
		return false
	}
	if strings.TrimSpace(block.Get("data").String()) != "" {
		return true
	}
	if strings.TrimSpace(block.Get("uri").String()) != "" {
		return true
	}
	return false
}

// GeminiInteractionStatusIsTerminal 报告 Interactions API 状态是否已终止（不再继续运行）。
func GeminiInteractionStatusIsTerminal(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "failed", "cancelled", "canceled", "incomplete", "budget_exceeded":
		return true
	default:
		return false
	}
}

// RewriteGeminiInteractionResponseOptions 控制出站 Interaction 响应（同步 JSON 或 SSE data）的 ID/URI 改写。
type RewriteGeminiInteractionResponseOptions struct {
	PublicInteractionID   string
	PublicPreviousID      string
	PublicEnvironmentID   string
	PublicAgentID         string
	PublicModel           string
	PublicCachedContent   string
	UpstreamOrigin        string
	PublicVoiceIDs        map[string]string
	RewriteUpstreamFileFn func(GeminiResponseFile) string
}

// RewriteGeminiInteractionResponse 改写同步 Interaction JSON 响应中的 ID、environment_id 与上游文件 URI。
func RewriteGeminiInteractionResponse(body []byte, opts RewriteGeminiInteractionResponseOptions) []byte {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return body
	}
	var doc map[string]any
	if err := decodeOpenAIJSONUseNumber(body, &doc); err != nil || doc == nil {
		return body
	}
	changed := rewriteInteractionObjectMap(doc, opts)
	if !changed {
		return body
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return body
	}
	return out
}

// RewriteGeminiInteractionSSEData 改写单条 Interactions SSE `data:` JSON 负载。
// 支持 interaction.created / interaction.completed / interaction.status_update / step.* 事件。
func RewriteGeminiInteractionSSEData(data []byte, opts RewriteGeminiInteractionResponseOptions) []byte {
	if len(data) == 0 || !gjson.ValidBytes(data) {
		return data
	}
	var doc map[string]any
	if err := decodeOpenAIJSONUseNumber(data, &doc); err != nil || doc == nil {
		return data
	}
	changed := false
	if opts.PublicInteractionID != "" {
		if _, ok := doc["interaction_id"].(string); ok {
			doc["interaction_id"] = opts.PublicInteractionID
			changed = true
		}
	}
	if inter, ok := doc["interaction"].(map[string]any); ok {
		if rewriteInteractionObjectMap(inter, opts) {
			changed = true
		}
	}
	if delta, ok := doc["delta"].(map[string]any); ok && opts.RewriteUpstreamFileFn != nil {
		if rewriteResponseFileURIs(delta, opts, true) {
			changed = true
		}
	}
	if step, ok := doc["step"].(map[string]any); ok && opts.RewriteUpstreamFileFn != nil {
		if rewriteResponseStep(step, opts) {
			changed = true
		}
	}
	if !changed {
		return data
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return data
	}
	return out
}

func rewriteInteractionObjectMap(doc map[string]any, opts RewriteGeminiInteractionResponseOptions) bool {
	changed := false
	if opts.PublicInteractionID != "" {
		if _, ok := doc["id"].(string); ok {
			doc["id"] = opts.PublicInteractionID
			changed = true
		}
	}
	if opts.PublicModel != "" && doc["model"] != nil {
		doc["model"] = opts.PublicModel
		changed = true
	}
	if opts.PublicCachedContent != "" && doc["cached_content"] != nil {
		doc["cached_content"] = opts.PublicCachedContent
		changed = true
	}
	if opts.PublicPreviousID != "" {
		if _, ok := doc["previous_interaction_id"].(string); ok {
			doc["previous_interaction_id"] = opts.PublicPreviousID
			changed = true
		}
	}
	if opts.PublicEnvironmentID != "" {
		if env, ok := doc["environment"].(map[string]any); ok {
			for _, key := range []string{"environment_id", "id"} {
				if env[key] != nil {
					env[key] = opts.PublicEnvironmentID
					changed = true
				}
			}
		} else if name, ok := doc["environment"].(string); ok && !isBuiltinGeminiEnvironmentKeyword(name) {
			doc["environment"] = opts.PublicEnvironmentID
			changed = true
		}
		if _, ok := doc["environment_id"].(string); ok {
			doc["environment_id"] = opts.PublicEnvironmentID
			changed = true
		}
	}
	if opts.PublicAgentID != "" {
		if _, ok := doc["agent"].(string); ok {
			doc["agent"] = opts.PublicAgentID
			changed = true
		}
	}
	if len(opts.PublicVoiceIDs) != 0 {
		for _, key := range []string{"generation_config", "generationConfig"} {
			if rewriteRequestMapResources(doc[key], nil, opts.PublicVoiceIDs) {
				changed = true
			}
		}
	}
	if opts.RewriteUpstreamFileFn != nil {
		for key, value := range doc {
			switch key {
			case "output_image", "output_audio", "output_video", "outputs":
				changed = rewriteResponseFileURIs(value, opts, true) || changed
			case "steps":
				steps, _ := value.([]any)
				for _, item := range steps {
					step, _ := item.(map[string]any)
					changed = rewriteResponseStep(step, opts) || changed
				}
			case "input":
				changed = rewriteResponseFileURIs(value, opts, false) || changed
			}
		}
	}
	return changed
}

func rewriteResponseStep(step map[string]any, opts RewriteGeminiInteractionResponseOptions) bool {
	if step["type"] == "model_output" {
		return rewriteResponseFileURIs(step["content"], opts, true)
	}
	return rewriteResponseFileURIs(step, opts, false)
}

func rewriteResponseFileURIs(node any, opts RewriteGeminiInteractionResponseOptions, output bool) bool {
	changed := false
	switch v := node.(type) {
	case []any:
		for _, item := range v {
			changed = rewriteResponseFileURIs(item, opts, output) || changed
		}
	case map[string]any:
		for k, val := range v {
			if uri, ok := val.(string); ok && isFileURIJSONKey(k) {
				kind, _ := v["type"].(string)
				media := kind == "image" || kind == "video" || kind == "audio" || kind == "document" || kind == "file"
				ref, matched := geminiResponseFile(uri, opts.UpstreamOrigin, output && media)
				if !matched {
					continue
				}
				if replacement := opts.RewriteUpstreamFileFn(ref); replacement != "" {
					v[k] = replacement
				} else {
					delete(v, k)
				}
				changed = true
			} else {
				// Tool arguments and arbitrary nested JSON are never newly generated media.
				changed = rewriteResponseFileURIs(val, opts, false) || changed
			}
		}
	}
	return changed
}

// GeminiInteractionSSETracker 在流式转发 Interactions SSE 时实时捕获状态、ID、用量与图片数。
type GeminiInteractionSSETracker struct {
	UpstreamInteractionID string
	UpstreamEnvironmentID string
	Status                string
	Usage                 *GeminiInteractionUsage
	ImageCount            int
	SawDataEvent          bool
	SawTextOrMediaDelta   bool
	imageSteps            map[int64]struct{}
}

// ObserveData 解析一条 SSE `data:` JSON 负载，更新跟踪状态。
func (t *GeminiInteractionSSETracker) ObserveData(data []byte) {
	if len(data) == 0 || !gjson.ValidBytes(data) {
		return
	}
	t.SawDataEvent = true
	root := gjson.ParseBytes(data)
	eventType := strings.TrimSpace(root.Get("event_type").String())

	if id := strings.TrimSpace(root.Get("interaction.id").String()); id != "" {
		t.UpstreamInteractionID = id
	} else if id := strings.TrimSpace(root.Get("interaction_id").String()); id != "" {
		t.UpstreamInteractionID = id
	}

	if envID := strings.TrimSpace(root.Get("interaction.environment_id").String()); envID != "" {
		t.UpstreamEnvironmentID = envID
	}

	if status := strings.TrimSpace(root.Get("interaction.status").String()); status != "" {
		t.Status = status
	} else if status := strings.TrimSpace(root.Get("status").String()); status != "" {
		t.Status = status
	}

	if eventType == "interaction.completed" && !GeminiInteractionStatusIsTerminal(t.Status) {
		t.Status = "completed"
	}
	if eventType == "step.delta" {
		if delta := root.Get("delta"); delta.Exists() && delta.IsObject() {
			dt := strings.ToLower(strings.TrimSpace(delta.Get("type").String()))
			if dt == "text" || dt == "image" || dt == "audio" || dt == "video" {
				t.SawTextOrMediaDelta = true
			}
			if isInteractionImageBlock(delta) {
				// A single image can arrive as several chunks of the same step.
				if t.imageSteps == nil {
					t.imageSteps = make(map[int64]struct{})
				}
				t.imageSteps[root.Get("index").Int()] = struct{}{}
				t.ImageCount = max(t.ImageCount, len(t.imageSteps))
			}
		}
	}

	if u := ExtractGeminiInteractionUsage(data); u != nil {
		if u.ImageCount > t.ImageCount {
			t.ImageCount = u.ImageCount
		}
		if u.TotalTokens > 0 || u.TotalInputTokens > 0 || u.TotalOutputTokens > 0 || u.TotalThoughtTokens > 0 || u.TotalCachedTokens > 0 || u.SearchCount > 0 {
			t.Usage = u
		}
	}
}

// FinalUsage 返回流式跟踪期间收集到的最终用量（合并流式计数出的图片数量）。
func (t *GeminiInteractionSSETracker) FinalUsage() *GeminiInteractionUsage {
	if t.Usage == nil && t.ImageCount == 0 {
		return nil
	}
	if t.Usage == nil {
		return &GeminiInteractionUsage{ImageCount: t.ImageCount}
	}
	cp := *t.Usage
	if t.ImageCount > cp.ImageCount {
		cp.ImageCount = t.ImageCount
	}
	return &cp
}

// RewriteGeminiFileObjectJSON 改写单个 Gemini File JSON 对象的 name / uri / downloadUri 字段。
// 同时支持顶层 File 对象和 {"file": {...}} 包装（/upload/v1beta/files finalize 响应）。
func RewriteGeminiFileObjectJSON(body []byte, publicBareID, gatewayOrigin string) []byte {
	if len(body) == 0 || !gjson.ValidBytes(body) || publicBareID == "" {
		return body
	}
	var doc map[string]any
	if err := decodeOpenAIJSONUseNumber(body, &doc); err != nil || doc == nil {
		return body
	}
	origin := strings.TrimRight(strings.TrimSpace(gatewayOrigin), "/")
	target := doc
	if nested, ok := doc["file"].(map[string]any); ok {
		target = nested
	}
	applyFilePublicFields(target, publicBareID, origin)
	out, err := json.Marshal(doc)
	if err != nil {
		return body
	}
	return out
}

func applyFilePublicFields(fileObj map[string]any, publicBareID, origin string) {
	publicName := "files/" + publicBareID
	fileObj["name"] = publicName
	if origin != "" {
		fileObj["uri"] = origin + "/v1beta/" + publicName
		if rawDL, ok := fileObj["downloadUri"].(string); ok && strings.TrimSpace(rawDL) != "" {
			suffix := ":download?alt=media"
			fileObj["downloadUri"] = origin + "/v1beta/" + publicName + suffix
		}
	} else {
		// 无网关 origin 时保持规范 AI Studio URI 形态，gateway 入站会按 publicBareID 反查重写。
		fileObj["uri"] = "https://generativelanguage.googleapis.com/v1beta/" + publicName
	}
}
