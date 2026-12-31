//go:build unit

package handler

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

func TestGeminiInteractionStreamTermination(t *testing.T) {
	const created = `event: open
id: 1
data: {"event_type":"interaction.created",
data: "interaction":{"id":"v1_up","status":"in_progress"}}

`
	const completed = `data: {"event_type":"interaction.completed","interaction":{"id":"v1_up","status":"completed"}}

`
	for _, tc := range []struct {
		name, tail string
		want       int
	}{
		{"synthesize missing sentinel", completed, 1},
		{"keep one upstream sentinel", completed + "data: [DONE]\n\n", 1},
		{"incomplete stream", "", 0},
		{"malformed tail", completed + "data: {\n\n", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/interactions", nil)
			state := geminiInteractionResponse{request: &geminiAPIRequest{c: c, h: &GatewayHandler{}, started: time.Now(), log: zap.NewNop()}, record: &service.GeminiAPIResource{UsageBilled: true, PublicID: "v1_visible"}, opts: service.RewriteGeminiInteractionResponseOptions{PublicInteractionID: "v1_visible"}}
			state.stream(&http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(created + tc.tail))})
			require.Equal(t, tc.want, strings.Count(w.Body.String(), "data: [DONE]"))
			require.Contains(t, w.Body.String(), "event: open\nid: 1")
			require.Contains(t, w.Body.String(), "v1_visible")
			require.NotContains(t, w.Body.String(), "v1_up")
			require.True(t, w.Flushed)
		})
	}
}

func TestGeminiAPIResourceGuards(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	req := geminiAPIRequest{c: c}
	require.True(t, req.bind(5))
	require.True(t, req.bind(5))
	require.False(t, req.bind(6))
	require.Equal(t, 400, w.Code)
	require.False(t, geminiFieldsUnique(gjson.Parse(`{"environment":{"environment_id":"one","environment_id":"two"}}`), 0))
	require.True(t, geminiFieldsUnique(gjson.Parse(`{"input":[{"text":"one"},{"text":"two"}]}`), 0))
}

func TestGeminiRuntimeLeaseBoundFrames(t *testing.T) {
	rec := &service.GeminiAPIResource{PublicID: "visible", UpstreamID: "remote"}
	batch := []byte(`{"events":[{"event_type":"interaction.status_update","interaction_id":"remote"},{"event_type":"yield","next_input_seq_num":9007199254740993}]}`)
	out, err := rewriteGeminiRuntimeFrame(batch, rec, false)
	require.NoError(t, err)
	require.Contains(t, string(out), "visible")
	require.Contains(t, string(out), "9007199254740993")
	_, err = rewriteGeminiRuntimeFrame([]byte(`{"event_type":"interaction.connect","id":"unrelated"}`), rec, true)
	require.Error(t, err)
	_, err = rewriteGeminiRuntimeFrame([]byte(`{"event_type":"interaction.status_update","interaction_id":"other"}`), rec, false)
	require.Error(t, err)
	_, err = rewriteGeminiRuntimeFrame([]byte(`{}`), rec, true)
	require.NoError(t, err)
}
