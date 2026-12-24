package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/sjson"
)

const desktopTestUA = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Claude/4.4212.0 Chrome/152.0.7977.167 Electron/44.9.3 Safari/537.36"

func desktopTestContext(userAgent, body string) context.Context {
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("anthropic-version", "2023-06-01")
	return WithClaudeDesktopDirectCheck(SetClaudeCodeClient(context.Background(), false), req, []byte(body))
}

func TestClaudeDesktopDirectRequest(t *testing.T) {
	const probe = `{"model":"claude-haiku-4-5","max_tokens":1,"messages":[{"role":"user","content":"."}]}`
	title := `{"model":"claude-haiku-4-5","max_tokens":200,"messages":[{"role":"user","content":"You are coming up with a succinct title and git branch name for a coding session"}]}`
	title, err := sjson.Set(title, "system", claudeDesktopTitleSystem)
	require.NoError(t, err)
	with := func(body, path string, value any) string {
		body, err := sjson.Set(body, path, value)
		require.NoError(t, err)
		return body
	}

	for _, tt := range []struct {
		name      string
		userAgent string
		body      string
		want      bool
	}{
		{"connection test", desktopTestUA, probe, true},
		{"session title", desktopTestUA, title, true},
		{"windows store build", desktopTestUA + " MSIX", title, true},
		{"other electron app", "Mozilla/5.0 (Macintosh) AppleWebKit/537.36 Other/4.4212.0 Chrome/152.0.0.0 Electron/44.9.3 Safari/537.36", probe, false},
		{"browser", "Mozilla/5.0 (Macintosh) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/152.0.0.0 Safari/537.36", probe, false},
		{"arbitrary prompt", desktopTestUA, with(with(probe, "max_tokens", 1024), "messages.0.content", "write code"), false},
		{"title with custom system", desktopTestUA, with(title, "system", "You are a coding assistant."), false},
		{"title with custom prompt", desktopTestUA, with(title, "messages.0.content", "write code"), false},
		{"title with large output", desktopTestUA, with(title, "max_tokens", 32000), false},
		{"title with tools", desktopTestUA, with(title, "tools", []map[string]string{{"name": "Bash"}}), false},
		{"title with history", desktopTestUA, with(title, "messages.1", map[string]string{"role": "user", "content": "x"}), false},
		{"invalid body", desktopTestUA, `[]`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := desktopTestContext(tt.userAgent, tt.body)
			for _, group := range []*Group{{ClaudeCodeOnly: true}, {ClaudeCodeOnly: true, ClaudeCodeStrict: true}} {
				if tt.want {
					require.Empty(t, ClaudeCodeClientRejectReason(ctx, group))
				} else {
					require.Equal(t, claudeCodeStrictReasonNotClaudeCode, ClaudeCodeClientRejectReason(ctx, group))
				}
			}
			require.False(t, IsClaudeCodeClient(ctx), "OAuth forwarding must keep treating it as a non Claude Code request")
		})
	}
}
