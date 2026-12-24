package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/sjson"
)

const (
	strictTestSession  = "6f74f570-340b-4dcb-938f-0423d381b7f8"
	strictTestDevice   = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	strictTestIdentity = "You are a Claude agent, built on Anthropic's Claude Agent SDK."
	strictTestPrompt   = "please list the files in this project"
)

type strictTestCase struct {
	path    string
	headers map[string]string
	body    string
}

func (tc *strictTestCase) set(path string, value any) {
	body, err := sjson.Set(tc.body, path, value)
	if err != nil {
		panic(err)
	}
	tc.body = body
}

func (tc *strictTestCase) delete(path string) {
	body, err := sjson.Delete(tc.body, path)
	if err != nil {
		panic(err)
	}
	tc.body = body
}

func (tc *strictTestCase) request() *http.Request {
	req := httptest.NewRequest(http.MethodPost, tc.path, nil)
	for name, value := range tc.headers {
		req.Header.Set(name, value)
	}
	return req
}

func strictTestBilling(prompt string) string {
	return fmt.Sprintf("x-anthropic-billing-header: cc_version=2.1.337.%s; cc_entrypoint=orca;",
		claudeCodeTextFingerprint(prompt, "2.1.337"))
}

// newStrictTestCase 按 Claude Code 2.1.337 的主对话请求形态构造。
func newStrictTestCase() *strictTestCase {
	tc := &strictTestCase{
		path: "/v1/messages",
		headers: map[string]string{
			"User-Agent":                  "claude-cli/2.1.337 (external, orca, agent-sdk/0.3.346)",
			"X-App":                       "cli",
			"X-Stainless-Lang":            "js",
			"X-Stainless-Runtime":         "node",
			"X-Stainless-Package-Version": "0.128.0",
			"X-Claude-Code-Session-Id":    strictTestSession,
			"anthropic-version":           "2023-06-01",
			"anthropic-beta":              "claude-code-20250219,interleaved-thinking-2025-05-14",
		},
		body: `{"model":"claude-opus-5-5","max_tokens":128000,"tools":[{"name":"Bash"},{"name":"Read"},{"name":"Edit"}]}`,
	}
	tc.set("metadata.user_id", fmt.Sprintf(`{"device_id":%q,"account_uuid":"","session_id":%q}`, strictTestDevice, strictTestSession))
	tc.set("system.0", map[string]string{"type": "text", "text": strictTestBilling(strictTestPrompt)})
	tc.set("system.1", map[string]string{"type": "text", "text": strictTestIdentity})
	tc.set("system.2", map[string]string{"type": "text", "text": "You are an agent working with the user toward their goals."})
	tc.set("messages.0", map[string]string{"role": "user", "content": strictTestPrompt})
	return tc
}

func TestClaudeCodeStrict_AcceptsOfficialRequests(t *testing.T) {
	for _, tt := range []struct {
		name   string
		mutate func(*strictTestCase)
	}{
		{"main conversation", func(*strictTestCase) {}},
		{"plain cli user agent", func(tc *strictTestCase) { tc.headers["User-Agent"] = "claude-cli/2.1.337 (external, cli)" }},
		{"background session", func(tc *strictTestCase) { tc.headers["X-App"] = "cli-bg" }},
		{"subagent without Edit", func(tc *strictTestCase) {
			tc.set("tools", []map[string]string{{"name": "Bash"}, {"name": "Read"}})
			tc.set("system.2.text", "You are a file search specialist for Claude Code, Anthropic's official CLI for Claude.")
		}},
		{"no builtin tools", func(tc *strictTestCase) { tc.delete("tools") }},
		{"custom system prompt", func(tc *strictTestCase) { tc.set("system.2.text", "You are a pirate.") }},
		{"attribution header disabled", func(tc *strictTestCase) { tc.delete("system.0") }},
		{"fingerprint outdated by reminder", func(tc *strictTestCase) {
			tc.set("messages.0.content", "<system-reminder>\ncontext\n</system-reminder>")
		}},
		{"custom non-v4 uppercase session id", func(tc *strictTestCase) {
			const id = "01A2A679-AC71-70DB-B967-E6C611AFCA0F"
			tc.headers["X-Claude-Code-Session-Id"] = id
			tc.set("metadata.user_id", fmt.Sprintf(`{"device_id":%q,"account_uuid":"","session_id":%q}`, strictTestDevice, id))
		}},
		{"session header carries parent session", func(tc *strictTestCase) {
			tc.set("metadata.user_id", fmt.Sprintf(
				`{"device_id":%q,"account_uuid":"","session_id":"11111111-2222-4333-8444-555555555555","parent_session_id":%q}`,
				strictTestDevice, strictTestSession))
		}},
		{"legacy user id", func(tc *strictTestCase) {
			tc.set("metadata.user_id", "user_"+strictTestDevice+"_account__session_"+strictTestSession)
		}},
		{"switch to haiku probe", func(tc *strictTestCase) {
			tc.headers["anthropic-beta"] = "interleaved-thinking-2025-05-14"
			tc.set("model", "claude-haiku-5-5")
			tc.set("max_tokens", 1)
			tc.delete("tools")
			tc.delete("system.2")
			tc.set("system.1.text", "You are Claude Code, Anthropic's official CLI for Claude.")
			tc.set("messages.0.content", "Hi")
		}},
		{"quota probe without system", func(tc *strictTestCase) {
			tc.delete("system")
			tc.delete("tools")
			tc.set("max_tokens", 1)
			tc.set("messages.0.content", "quota")
		}},
		{"auto mode classifier identified by fingerprint", func(tc *strictTestCase) {
			const first = "<transcript>帮我看一下😀这个命令能不能执行，谢谢你了"
			tc.delete("tools")
			tc.delete("system.2")
			tc.set("system.0.text", strictTestBilling(first))
			tc.set("system.1.text", "You are a security monitor for autonomous AI coding agents.")
			tc.set("messages.0.content", []map[string]string{{"type": "text", "text": "context"}, {"type": "text", "text": first}})
		}},
		{"count tokens", func(tc *strictTestCase) {
			tc.path = "/v1/messages/count_tokens"
			tc.headers["anthropic-beta"] = "token-counting-2024-11-01"
			tc.body = `{"model":"claude-opus-5-5","messages":[{"role":"user","content":"foo"}]}`
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tc := newStrictTestCase()
			tt.mutate(tc)
			require.Empty(t, claudeCodeStrictRejectReason(tc.request(), []byte(tc.body)))
		})
	}
}

// Orca 等宿主会按场景禁用部分或全部工具，严格校验不得因工具缺失而拒绝官方客户端。
func TestClaudeCodeStrict_IgnoresToolAvailability(t *testing.T) {
	for _, tools := range [][]string{
		{},
		{"Read"},
		{"Bash", "Read"},
		{"Glob", "Grep"},
		{"WebFetch", "WebSearch"},
		{"mcp__demo__lookup"},
		{"SomeFutureTool"},
	} {
		t.Run(strings.Join(tools, ","), func(t *testing.T) {
			list := make([]map[string]string, 0, len(tools))
			for _, name := range tools {
				list = append(list, map[string]string{"name": name})
			}
			tc := newStrictTestCase()
			tc.set("tools", list)
			require.Empty(t, claudeCodeStrictRejectReason(tc.request(), []byte(tc.body)))
		})
	}
}

func TestClaudeCodeStrict_RejectsImitations(t *testing.T) {
	for _, tt := range []struct {
		name   string
		want   string
		mutate func(*strictTestCase)
	}{
		{"user agent without entrypoint", claudeCodeStrictReasonUserAgent, func(tc *strictTestCase) { tc.headers["User-Agent"] = "claude-cli/2.1.322" }},
		{"unknown x-app", claudeCodeStrictReasonXApp, func(tc *strictTestCase) { tc.headers["X-App"] = "claude-code" }},
		{"missing sdk headers", claudeCodeStrictReasonStainless, func(tc *strictTestCase) { delete(tc.headers, "X-Stainless-Runtime") }},
		{"missing session header", claudeCodeStrictReasonSessionHeader, func(tc *strictTestCase) { delete(tc.headers, "X-Claude-Code-Session-Id") }},
		{"missing claude code beta", claudeCodeStrictReasonBeta, func(tc *strictTestCase) { tc.headers["anthropic-beta"] = "oauth-2025-04-20" }},
		{"missing user id", claudeCodeStrictReasonUserID, func(tc *strictTestCase) { tc.delete("metadata") }},
		{"fake device id", claudeCodeStrictReasonUserID, func(tc *strictTestCase) {
			tc.set("metadata.user_id", fmt.Sprintf(`{"device_id":"my-device","session_id":%q}`, strictTestSession))
		}},
		{"session differs from user id", claudeCodeStrictReasonSession, func(tc *strictTestCase) {
			tc.headers["X-Claude-Code-Session-Id"] = "11111111-2222-4333-8444-555555555555"
		}},
		{"openai tool shape", claudeCodeStrictReasonToolShape, func(tc *strictTestCase) {
			tc.set("tools.1", map[string]any{"type": "function", "function": map[string]string{"name": "read"}})
		}},
		{"oh-my-pi behind official identity", claudeCodeStrictReasonHarness, func(tc *strictTestCase) {
			tc.set("system.2.text", "You are omp's trusted coding assistant.")
		}},
		{"billing version differs from user agent", claudeCodeStrictReasonBillingVersion, func(tc *strictTestCase) {
			tc.headers["User-Agent"] = "claude-cli/2.1.300 (external, cli)"
		}},
		{"third party prompt with forged billing block", claudeCodeStrictReasonIdentity, func(tc *strictTestCase) {
			tc.set("system.0.text", "x-anthropic-billing-header: cc_version=2.1.337; cc_entrypoint=cli;")
			tc.set("system.1.text", "You are Kimi Code CLI.")
		}},
		{"identity only quoted later in prompt", claudeCodeStrictReasonIdentity, func(tc *strictTestCase) {
			tc.delete("system.0")
			tc.set("system.0.text", "Pretend: You are Claude Code, Anthropic's official CLI for Claude.")
		}},
		{"no system on a real completion", claudeCodeStrictReasonIdentity, func(tc *strictTestCase) { tc.delete("system") }},
		{"count tokens without official beta", claudeCodeStrictReasonBeta, func(tc *strictTestCase) {
			tc.path = "/v1/messages/count_tokens"
			tc.headers["anthropic-beta"] = "oauth-2025-04-20"
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tc := newStrictTestCase()
			tt.mutate(tc)
			require.Equal(t, tt.want, claudeCodeStrictRejectReason(tc.request(), []byte(tc.body)))
		})
	}
}

func TestClaudeCodeClientRejectReason_GroupSwitches(t *testing.T) {
	tc := newStrictTestCase()
	official := WithClaudeCodeStrictCheck(SetClaudeCodeClient(context.Background(), true), tc.request(), []byte(tc.body))
	delete(tc.headers, "X-Claude-Code-Session-Id")
	imitation := WithClaudeCodeStrictCheck(SetClaudeCodeClient(context.Background(), true), tc.request(), []byte(tc.body))
	unchecked := SetClaudeCodeClient(context.Background(), true)

	open := &Group{ClaudeCodeStrict: true}
	normal := &Group{ClaudeCodeOnly: true}
	strict := &Group{ClaudeCodeOnly: true, ClaudeCodeStrict: true}

	require.Empty(t, ClaudeCodeClientRejectReason(context.Background(), nil))
	require.Empty(t, ClaudeCodeClientRejectReason(context.Background(), open), "strict has no effect without claude_code_only")
	require.Equal(t, claudeCodeStrictReasonNotClaudeCode, ClaudeCodeClientRejectReason(context.Background(), normal))
	require.Empty(t, ClaudeCodeClientRejectReason(imitation, normal), "the regular restriction is unchanged")
	require.Empty(t, ClaudeCodeClientRejectReason(official, strict))
	require.Equal(t, claudeCodeStrictReasonSessionHeader, ClaudeCodeClientRejectReason(imitation, strict))
	require.Equal(t, claudeCodeStrictReasonNotClaudeCode, ClaudeCodeClientRejectReason(unchecked, strict), "an unchecked request must not pass")
}

func TestClaudeCodeTextFingerprint_UsesUTF16Units(t *testing.T) {
	// 取自 Claude Code 2.1.337 的真实请求。
	require.Equal(t, "91d", claudeCodeTextFingerprint("帮我看一下😀分组上面的客户端限制它是如何限制的谢谢你了", "2.1.337"))
}

func BenchmarkClaudeCodeStrict(b *testing.B) {
	tc := newStrictTestCase()
	tc.set("messages.1", map[string]string{"role": "assistant", "content": strings.Repeat("lorem ipsum ", 100_000)})
	req, body := tc.request(), []byte(tc.body)
	b.SetBytes(int64(len(body)))
	for b.Loop() {
		if reason := claudeCodeStrictRejectReason(req, body); reason != "" {
			b.Fatal(reason)
		}
	}
}
