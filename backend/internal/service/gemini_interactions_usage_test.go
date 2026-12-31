//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseGeminiInteractionRequest(t *testing.T) {
	body := []byte(`{
		"model": "gemini-4-neon",
		"stream": true,
		"previous_interaction_id": "v1_prev123",
		"environment": "env_abc123",
		"cached_content": "cachedContents/cache123",
		"generation_config": {
			"thinking_level": "xhigh",
			"image_config": {"image_size": "2K"},
			"speech_config": [{"voice": "voice_custom123"}]
		},
		"input": [
			{"type": "image", "uri": "files/abc12345"},
			{"type": "document", "uri": "https://generativelanguage.googleapis.com/v1beta/files/def67890"}
		]
	}`)

	info, err := ParseGeminiInteractionRequest(body, "")
	require.NoError(t, err)
	require.Equal(t, "gemini-4-neon", info.Model)
	require.Equal(t, "gemini-4-neon", info.EffectiveModel)
	require.False(t, info.IsAgentInteraction)
	require.True(t, info.Stream)
	require.True(t, info.Store)
	require.Equal(t, "v1_prev123", info.PreviousInteractionID)
	require.Equal(t, "env_abc123", info.EnvironmentID)
	require.Equal(t, "cachedContents/cache123", info.CachedContent)
	require.Equal(t, "2K", info.ImageSize)
	require.Equal(t, "xhigh", info.ThinkingLevel)
	require.Equal(t, []string{"voice_custom123"}, info.CustomVoiceIDs)
	require.Equal(t, []string{"abc12345", "def67890"}, info.FileRefs)
}

func TestParseGeminiInteractionRequestThinkingLevel(t *testing.T) {
	for _, tt := range []struct{ body, want string }{
		{`{"generationConfig":{"thinkingLevel":"XHIGH"}}`, "xhigh"},
		{`{"generation_config":{"thinking_level":"medium"}}`, "medium"},
		{`{"generation_config":{"thinking_level":"unknown"}}`, ""},
		{`{"generation_config":{"thinking_budget":4096}}`, ""},
		{`{"input":"hi"}`, ""},
	} {
		info, err := ParseGeminiInteractionRequest([]byte(tt.body), "")
		require.NoError(t, err)
		require.Equal(t, tt.want, info.ThinkingLevel, tt.body)
	}
}

func TestParseGeminiInteractionRequest_AgentAndBuiltinEnvAndAcceptHeader(t *testing.T) {
	body := []byte(`{
		"agent": "deep-research-preview-04-2026",
		"background": true,
		"store": false,
		"environment": "remote",
		"input": "Compare WebRTC SFUs"
	}`)

	info, err := ParseGeminiInteractionRequest(body, "application/json;q=1, text/event-stream;q=0")
	require.NoError(t, err)
	require.True(t, info.IsAgentInteraction)
	require.Equal(t, "deep-research-preview-04-2026", info.EffectiveModel)
	require.True(t, info.Background)
	require.False(t, info.Store)
	require.False(t, info.Stream)
	require.Empty(t, info.EnvironmentID)

	infoSSE, err := ParseGeminiInteractionRequest(body, "text/event-stream")
	require.NoError(t, err)
	require.True(t, infoSSE.Stream)
}

func TestRewriteGeminiRequestResources(t *testing.T) {
	body := []byte(`{
		"model": "gemini-4-neon",
		"previous_interaction_id": "v1_pubprev",
		"environment": "env_pub",
		"cached_content": "cachedContents/pubcache",
		"generation_config": {
			"speech_config": {"speakers": [{"voice": "voice_pub1"}, {"voice": "Kore"}]}
		},
		"input": [
			{"type": "document", "uri": "files/pubfile1"},
			{"type": "image", "uri": "https://gateway.example.com/v1beta/files/pubfile2"}
		]
	}`)

	rewritten, err := RewriteGeminiRequestResources(body, GeminiResourceRewritePlan{
		UpstreamModel:         "gemini-4-neon-001",
		PreviousInteractionID: "v1_upprev",
		EnvironmentID:         "env_up",
		CachedContent:         "cachedContents/upcache",
		VoiceIDMap:            map[string]string{"voice_pub1": "voice_up1"},
		FileURIMap: map[string]string{
			"pubfile1": "https://generativelanguage.googleapis.com/v1beta/files/upfile1",
			"pubfile2": "https://generativelanguage.googleapis.com/v1beta/files/upfile2",
		},
	})
	require.NoError(t, err)

	s := string(rewritten)
	require.Contains(t, s, `"model":"gemini-4-neon-001"`)
	require.Contains(t, s, `"previous_interaction_id":"v1_upprev"`)
	require.Contains(t, s, `"environment":"env_up"`)
	require.Contains(t, s, `"cached_content":"cachedContents/upcache"`)
	require.Contains(t, s, `"voice":"voice_up1"`)
	require.Contains(t, s, `"voice":"Kore"`)
	require.Contains(t, s, `"https://generativelanguage.googleapis.com/v1beta/files/upfile1"`)
	require.Contains(t, s, `"https://generativelanguage.googleapis.com/v1beta/files/upfile2"`)
}

func TestExtractGeminiInteractionUsage(t *testing.T) {
	payload := []byte(`{
		"id": "v1_abc",
		"status": "completed",
		"steps": [
			{
				"type": "model_output",
				"content": [
					{"type": "text", "text": "Here is your image"},
					{"type": "image", "mime_type": "image/png", "data": "iVBORw0KGgo="},
					{"type": "image", "mime_type": "image/jpeg", "uri": "https://generativelanguage.googleapis.com/v1beta/files/out1:download?alt=media"}
				]
			}
		],
		"usage": {
			"total_input_tokens": 1000,
			"total_cached_tokens": 200,
			"total_tool_use_tokens": 50,
			"total_output_tokens": 300,
			"total_thought_tokens": 120,
			"total_tokens": 1470,
			"output_tokens_by_modality": [
				{"modality": "text", "tokens": 50},
				{"modality": "image", "tokens": 250}
			],
			"grounding_tool_count": [
				{"type": "google_search", "count": 2}
			]
		}
	}`)

	u := ExtractGeminiInteractionUsage(payload)
	require.NotNil(t, u)
	require.Equal(t, 850, u.InputTokens)  // (1000 + 50) - 200
	require.Equal(t, 420, u.OutputTokens) // 300 + 120
	require.Equal(t, 200, u.CacheReadInputTokens)
	require.Equal(t, 250, u.ImageOutputTokens)
	require.Equal(t, 2, u.ImageCount)
	require.Equal(t, 2, u.SearchCount)
}

func TestRewriteGeminiInteractionResponseAndSSE(t *testing.T) {
	raw := []byte(`{
		"id": "v1_upstream",
		"status": "completed",
		"environment_id": "env_up",
		"steps": [{
			"type": "model_output",
			"content": [
				{"type": "image", "uri": "https://generativelanguage.googleapis.com/v1beta/files/upimg1:download?alt=media"},
				{"type": "text", "uri": "https://example.com/other"}
			]
		}]
	}`)

	rewritten := RewriteGeminiInteractionResponse(raw, RewriteGeminiInteractionResponseOptions{
		PublicInteractionID: "v1_public",
		PublicEnvironmentID: "env_pub",
		RewriteUpstreamFileFn: func(ref GeminiResponseFile) string {
			require.Equal(t, GeminiResponseFile{ID: "upimg1", Kind: GeminiResourceTypeFile, Output: true, Download: true}, ref)
			return "https://gw.example.com/v1beta/files/pubimg1:download?alt=media"
		},
	})
	require.Contains(t, string(rewritten), `"id":"v1_public"`)
	require.Contains(t, string(rewritten), `"environment_id":"env_pub"`)
	require.Contains(t, string(rewritten), `"https://gw.example.com/v1beta/files/pubimg1:download?alt=media"`)
	require.Contains(t, string(rewritten), `"https://example.com/other"`)

	tracker := &GeminiInteractionSSETracker{}
	ev1 := []byte(`{"event_type":"interaction.created","interaction":{"id":"v1_up_sse","status":"in_progress"}}`)
	ev2 := []byte(`{"event_type":"step.delta","delta":{"type":"text","text":"Hi"}}`)
	ev3 := []byte(`{"event_type":"interaction.completed","interaction":{"id":"v1_up_sse","status":"completed","usage":{"total_input_tokens":10,"total_output_tokens":5,"total_tokens":15}}}`)
	tracker.ObserveData(ev1)
	tracker.ObserveData(ev2)
	tracker.ObserveData(ev3)

	require.Equal(t, "v1_up_sse", tracker.UpstreamInteractionID)
	require.Equal(t, "completed", tracker.Status)
	require.True(t, tracker.SawTextOrMediaDelta)
	require.True(t, GeminiInteractionStatusIsTerminal(tracker.Status))
	finalUsage := tracker.FinalUsage()
	require.NotNil(t, finalUsage)
	require.Equal(t, 10, finalUsage.InputTokens)
	require.Equal(t, 5, finalUsage.OutputTokens)

	sseRewritten := RewriteGeminiInteractionSSEData(ev3, RewriteGeminiInteractionResponseOptions{
		PublicInteractionID: "v1_pub_sse",
	})
	require.Contains(t, string(sseRewritten), `"id":"v1_pub_sse"`)
}

func TestGeminiResponseOnlyBindsGeneratedMedia(t *testing.T) {
	body := []byte(`{
		"input":[{"type":"image","uri":"files/input"}],
		"generation_config":{"speech_config":[{"voice":"voices/voice_remote"}]},
		"steps":[
			{"type":"user_input","content":[{"type":"image","uri":"files/echo"}]},
			{"type":"function_call","arguments":{"type":"model_output","content":[{"type":"image","uri":"files/tool"}]}},
			{"type":"model_output","content":[{"type":"image","uri":"https://generativelanguage.googleapis.com/download/v1beta/files/media:download?alt=media"}]}
		],
		"output_video":{"type":"video","uri":"https://generativelanguage.googleapis.com/v1beta/generatedFiles/clip:download"},
		"output_audio":{"type":"audio","uri":"https://example.org/v1beta/files/external"},
		"sequence":9007199254740993
	}`)
	var outputs, echoes []string
	out := RewriteGeminiInteractionResponse(body, RewriteGeminiInteractionResponseOptions{
		PublicVoiceIDs: map[string]string{"voice_remote": "voice_public"},
		RewriteUpstreamFileFn: func(ref GeminiResponseFile) string {
			if !ref.Output {
				echoes = append(echoes, ref.ID)
				return ""
			}
			outputs = append(outputs, ref.ID)
			require.True(t, ref.Download)
			require.Equal(t, ref.ID == "media", ref.DownloadPrefix)
			require.Equal(t, ref.ID == "clip", ref.Kind == GeminiResourceTypeGeneratedFile)
			return "files/public-" + ref.ID
		},
	})
	require.ElementsMatch(t, []string{"input", "echo", "tool"}, echoes)
	require.ElementsMatch(t, []string{"media", "clip"}, outputs)
	require.Contains(t, string(out), "9007199254740993")
	require.Contains(t, string(out), "voices/voice_public")
	require.Contains(t, string(out), "https://example.org/v1beta/files/external")
	require.NotContains(t, string(out), "files/echo")
	require.NotContains(t, string(out), "files/tool")
}

func TestGeminiImageDeltasCountOncePerStep(t *testing.T) {
	var tracker GeminiInteractionSSETracker
	chunk := []byte(`{"event_type":"step.delta","index":0,"delta":{"type":"image","data":"chunk"}}`)
	tracker.ObserveData(chunk)
	tracker.ObserveData(chunk)
	tracker.ObserveData([]byte(`{"event_type":"step.delta","index":1,"delta":{"type":"image","data":"chunk"}}`))
	require.Equal(t, 2, tracker.FinalUsage().ImageCount)
}

func TestRewriteGeminiFileObjectJSON(t *testing.T) {
	wrapped := []byte(`{"file":{"name":"files/up123","uri":"https://generativelanguage.googleapis.com/v1beta/files/up123","downloadUri":"https://generativelanguage.googleapis.com/v1beta/files/up123:download?alt=media","mimeType":"video/mp4"}}`)
	out := RewriteGeminiFileObjectJSON(wrapped, "pubfile1234567890", "https://api.example.com")
	require.Contains(t, string(out), `"name":"files/pubfile1234567890"`)
	require.Contains(t, string(out), `"uri":"https://api.example.com/v1beta/files/pubfile1234567890"`)
	require.Contains(t, string(out), `"downloadUri":"https://api.example.com/v1beta/files/pubfile1234567890:download?alt=media"`)
}
