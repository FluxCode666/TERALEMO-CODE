package apicompat

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"unsafe"

	"github.com/tidwall/gjson"
)

// Responses 协议里 function_call_output.call_id 是可选字段。不带 call_id、但带 name
// （通常还有 namespace）的条目不是某次工具调用的结果，而是客户端注入的独立上下文：
// Codex 默认用它承载 goal、浏览器标签页、终端信息、已批准的计划、跨线程委派等内容
// （codex-rs core/src/context/world_state/additional_context.rs）。
//
// 只认识旧协议的上游会因缺少 call_id 拒绝整个请求，Chat / Anthropic 协议则没有对应
// 条目。这里把它改写成 Codex 关闭 untrusted_as_tool_output 时自己使用的等价形式：
// 一条 <external_{name}> 包裹的 user 消息。

// standaloneOutputTagName 是 Codex 从上下文 key 派生 name 时使用的字符集与长度上限。
// name 由客户端提供，只有符合这个形状才允许拼进标签。
var standaloneOutputTagName = regexp.MustCompile(`^[A-Za-z0-9_]{1,128}$`)

const standaloneOutputFallbackTag = "untrusted_content"

var functionCallOutputLiteral = []byte("function_call_output")

// StandaloneOutputOptions 控制独立输出的改写方式。
type StandaloneOutputOptions struct {
	// NonOpenAIUpstream 表示改写结果会继续转换成 Chat / Anthropic 协议。此时没有
	// 原生条目可以退回，encrypted_content 和未知分片按文本保留（自定义 provider 下
	// Codex 的 encrypted_content 就是明文，与 agent_message 的处理一致）。
	// 为 false 时，含有这类分片的条目原样保留，由 Responses 上游自行解释。
	NonOpenAIUpstream bool
}

// IsStandaloneFunctionCallOutput 判断一个 input item 是否为独立上下文输出：
// type 为 function_call_output、call_id 缺省（或为 null / 空白）且 name 非空。
// 既没有 call_id 也没有 name 的条目无法解释，不属于这一类。
func IsStandaloneFunctionCallOutput(item gjson.Result) bool {
	if !item.IsObject() || strings.TrimSpace(item.Get("type").String()) != "function_call_output" {
		return false
	}
	callID := item.Get("call_id")
	switch callID.Type {
	case gjson.Null: // 缺省或显式 null
	case gjson.String:
		if strings.TrimSpace(callID.Str) != "" {
			return false
		}
	default:
		return false
	}
	name := item.Get("name")
	return name.Type == gjson.String && strings.TrimSpace(name.Str) != ""
}

// IsLikelyPlaintextAgentEncryptedContent keeps recovery and moderation on the
// same conservative boundary for providers that send plaintext in this field.
func IsLikelyPlaintextAgentEncryptedContent(value string) bool {
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= 'A' && c <= 'Z') ||
			(c >= 'a' && c <= 'z') ||
			(c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '+' || c == '/' || c == '=' || c == '.' || c == ':' {
			continue
		}
		return true
	}
	return false
}

// LowerStandaloneFunctionCallOutputs 把 input 数组里的独立上下文输出原位改写为 user
// 消息，其余条目的字节保持不变。input 不是数组或没有可改写的条目时返回原值和 false。
func LowerStandaloneFunctionCallOutputs(input json.RawMessage, opts StandaloneOutputOptions) (json.RawMessage, bool) {
	if !bytes.Contains(input, functionCallOutputLiteral) {
		return input, false
	}
	// This read-only view stays local. Any rewritten result owns its bytes.
	items := gjson.Parse(unsafe.String(unsafe.SliceData(input), len(input)))
	if !items.IsArray() {
		return input, false
	}

	var rebuilt bytes.Buffer
	changed := false
	copyFrom := 0
	items.ForEach(func(_, item gjson.Result) bool {
		if !IsStandaloneFunctionCallOutput(item) {
			return true
		}
		message, ok := standaloneOutputToUserMessage(item, opts)
		if !ok {
			return true
		}
		if !changed {
			rebuilt.Grow(len(items.Raw))
			changed = true
		}
		start := item.Index - items.Index
		_, _ = rebuilt.WriteString(items.Raw[copyFrom:start])
		_, _ = rebuilt.Write(message)
		copyFrom = start + len(item.Raw)
		return true
	})
	if !changed {
		return input, false
	}
	_, _ = rebuilt.WriteString(items.Raw[copyFrom:])
	return rebuilt.Bytes(), true
}

func standaloneOutputToUserMessage(item gjson.Result, opts StandaloneOutputOptions) (json.RawMessage, bool) {
	name := strings.TrimSpace(item.Get("name").Str)
	openTag, closeTag := "", ""
	if !isCodexDeliveredTask(item.Get("namespace").String(), name) {
		tag := name
		if !standaloneOutputTagName.MatchString(tag) {
			tag = standaloneOutputFallbackTag
		}
		openTag, closeTag = "<external_"+tag+">", "</external_"+tag+">"
	}

	var content []json.RawMessage
	output := item.Get("output")
	switch {
	case output.Type == gjson.String:
		content = append(content, standaloneOutputTextPart(openTag+output.Str+closeTag))
	case output.IsArray():
		parts, ok := standaloneOutputParts(output, opts)
		if !ok {
			return nil, false
		}
		if openTag != "" {
			content = append(content, standaloneOutputTextPart(openTag))
		}
		content = append(content, parts...)
		if closeTag != "" {
			content = append(content, standaloneOutputTextPart(closeTag))
		}
	case opts.NonOpenAIUpstream && output.Exists() && output.Type != gjson.Null:
		content = append(content, standaloneOutputTextPart(openTag+output.Raw+closeTag))
	default:
		// output 是必填字段；缺失时保留原条目，由上游给出准确的参数错误。
		return nil, false
	}

	return marshalWithoutHTMLEscape(struct {
		Type    string            `json:"type"`
		Role    string            `json:"role"`
		Content []json.RawMessage `json:"content"`
	}{Type: "message", Role: "user", Content: content}), true
}

func standaloneOutputParts(output gjson.Result, opts StandaloneOutputOptions) ([]json.RawMessage, bool) {
	var parts []json.RawMessage
	representable := true
	output.ForEach(func(_, part gjson.Result) bool {
		switch part.Get("type").String() {
		case "input_text", "output_text", "text":
			parts = append(parts, standaloneOutputTextPart(part.Get("text").String()))
		case "input_image", "input_file", "input_audio":
			// 工具输出与 message 的媒体分片使用同一套字段。
			parts = append(parts, json.RawMessage(part.Raw))
		case "encrypted_content":
			if !opts.NonOpenAIUpstream {
				representable = false
				return false
			}
			parts = append(parts, standaloneOutputTextPart(part.Get("encrypted_content").String()))
		default:
			if !opts.NonOpenAIUpstream {
				representable = false
				return false
			}
			parts = append(parts, standaloneOutputTextPart(part.Raw))
		}
		return true
	})
	return parts, representable
}

// isCodexDeliveredTask 识别由 Codex 宿主投递的任务消息（跨线程委派、定时任务）。它们
// 本身就是启动该轮的用户指令，自带 <codex_delegation> / <heartbeat> 等信封，不能再标成
// 外部不可信内容。名单对应 codex-rs core/src/agent/control/sender_context.rs。
func isCodexDeliveredTask(namespace, name string) bool {
	switch namespace {
	case "codex_app":
		return name == "create_thread" || name == "send_message_to_thread" || name == "automation_update"
	case "codex_tui":
		return name == "create_thread" || name == "send_message_to_thread"
	case "cloud_threads":
		return name == "send_message"
	default:
		return false
	}
}

func standaloneOutputTextPart(text string) json.RawMessage {
	return marshalWithoutHTMLEscape(struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}{Type: "input_text", Text: text})
}

func marshalWithoutHTMLEscape(value any) json.RawMessage {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	// 入参只含字符串和取自合法 JSON 的 RawMessage，编码不会失败。
	_ = encoder.Encode(value)
	return bytes.TrimRight(buf.Bytes(), "\n")
}
