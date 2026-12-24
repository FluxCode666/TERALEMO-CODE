package domain

import "strings"

// ModelFamilyOther 匹配不属于任何已登记家族的模型。
const ModelFamilyOther = "other"

// ModelFamilySpec 描述一个模型家族。
type ModelFamilySpec struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	// names 是家族模型名的正则分支，匹配小写模型名的开头或供应商前缀之后的位置。
	names string
}

// modelFamilyList 的顺序即家族的展示顺序。前端清单 modelFamilies.json 由
// TestFrontendModelFamiliesInSync 校验与此一致。
var modelFamilyList = []ModelFamilySpec{
	{ID: "claude", Label: "Claude", names: `claude`},
	{ID: "gpt", Label: "GPT", names: `gpt|chatgpt|codex|o[1-9]([^a-z0-9]|$)|sora|dall-e|text-embedding-|whisper|tts-`},
	{ID: "gemini", Label: "Gemini", names: `gemini|gemma|imagen|veo|nano-banana`},
	{ID: "grok", Label: "Grok", names: `grok|composer`},
	{ID: "kimi", Label: "Kimi", names: `kimi|moonshot|k[1-9]([^a-z0-9]|$)`},
	{ID: "glm", Label: "GLM", names: `glm|chatglm|cogview|cogvideo`},
	{ID: "deepseek", Label: "DeepSeek", names: `deepseek`},
	{ID: "minimax", Label: "MiniMax", names: `minimax|abab|hailuo`},
	{ID: "qwen", Label: "Qwen", names: `qwen|qwq|qvq`},
	{ID: "doubao", Label: "Doubao", names: `doubao|seedance|seedream`},
	{ID: "hunyuan", Label: "Hunyuan", names: `hunyuan`},
	{ID: "mimo", Label: "MiMo", names: `mimo`},
	{ID: "llama", Label: "Llama", names: `llama|codellama`},
	{ID: "mistral", Label: "Mistral", names: `mistral|open-mistral|open-mixtral|mixtral|codestral|pixtral`},
	{ID: "jev", Label: "Jev", names: `jev`},
}

// ModelFamilies 返回全部已登记家族（副本，不含 other），按展示顺序。
func ModelFamilies() []ModelFamilySpec {
	out := make([]ModelFamilySpec, len(modelFamilyList))
	copy(out, modelFamilyList)
	return out
}

// IsModelFamily 报告 id 是否为可筛选的模型家族（含 other）。
func IsModelFamily(id string) bool {
	_, _, ok := ModelFamilyPattern(id)
	return ok
}

// ModelFamilyPattern 返回匹配小写模型名的正则，语法同时兼容 Go 与 PostgreSQL。
// negate 为 true 时表示应取不匹配该正则的模型；未知家族 ok 为 false。
func ModelFamilyPattern(id string) (pattern string, negate bool, ok bool) {
	if id == ModelFamilyOther {
		names := make([]string, 0, len(modelFamilyList))
		for _, spec := range modelFamilyList {
			names = append(names, spec.names)
		}
		return modelFamilyRegex(strings.Join(names, "|")), true, true
	}
	for _, spec := range modelFamilyList {
		if spec.ID == id {
			return modelFamilyRegex(spec.names), false, true
		}
	}
	return "", false, false
}

func modelFamilyRegex(names string) string {
	return `(^|[/.:@])(` + names + `)`
}
