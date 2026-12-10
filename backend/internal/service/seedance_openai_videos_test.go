//go:build unit

package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func seedanceOpenAIVideosTestAccount() *Account {
	return &Account{ID: 11, Platform: PlatformVideo, Type: AccountTypeAPIKey, Credentials: map[string]any{
		"api_key": "dramaya-secret", "base_url": "https://video.dramaya.example/v1",
		"video_protocol": VideoProtocolSeedance, "seedance_upstream_api": SeedanceUpstreamAPIOpenAIVideos,
		"model_mapping": map[string]any{"video": "seedance2.0-A", "video25": "sd11-seedance-2.5"},
	}}
}

func readStubRequestBody(t *testing.T, req *http.Request) []byte {
	t.Helper()
	body, err := io.ReadAll(req.Body)
	require.NoError(t, err)
	return body
}

// openAIVideosRouteStub answers by URL path suffix, so catalog, upload and
// create calls can be asserted independently of their order.
type openAIVideosRouteStub struct {
	routes   map[string][]*http.Response
	requests []*http.Request
}

func (s *openAIVideosRouteStub) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	s.requests = append(s.requests, req)
	for suffix, queue := range s.routes {
		if strings.HasSuffix(req.URL.Path, suffix) && len(queue) > 0 {
			s.routes[suffix] = queue[1:]
			return queue[0], nil
		}
	}
	missing := grokMediaContentStatusResponse(`{"error":"not found"}`)
	missing.StatusCode = http.StatusNotFound
	return missing, nil
}

func (s *openAIVideosRouteStub) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return s.Do(req, proxyURL, accountID, accountConcurrency)
}

func (s *openAIVideosRouteStub) request(t *testing.T, method, suffix string) *http.Request {
	t.Helper()
	for _, req := range s.requests {
		if req.Method == method && strings.HasSuffix(req.URL.Path, suffix) {
			return req
		}
	}
	t.Fatalf("no %s %s request", method, suffix)
	return nil
}

func (s *openAIVideosRouteStub) count(method, suffix string) int {
	n := 0
	for _, req := range s.requests {
		if req.Method == method && strings.HasSuffix(req.URL.Path, suffix) {
			n++
		}
	}
	return n
}

func resetOpenAIVideosCatalogCache() {
	openAIVideosCatalogCache.Range(func(key, _ any) bool {
		openAIVideosCatalogCache.Delete(key)
		return true
	})
}

func acceptedOpenAIVideosTask(id string) *http.Response {
	accepted := grokMediaContentStatusResponse(`{"id":"` + id + `","task_id":"` + id + `","object":"video.generation.task","status":"queued","status_url":"https://video.dramaya.example/v1/videos/` + id + `","replayed":false}`)
	accepted.StatusCode = http.StatusAccepted
	return accepted
}

// Catalog shapes copied from the live dramaya /v1/media/models response.
const openAIVideosTestCatalog = `{"object":"list","data":[
	{"id":"seedance2.0-a","type":"video","inputs":[
		{"name":"duration","runtime_key":"duration","target":"body","min":4,"max":15},
		{"name":"resolution","runtime_key":"resolution","target":"body","options":[{"value":"480p"},{"value":"720p"},{"value":"1080p"}]},
		{"name":"aspect_ratio","runtime_key":"aspect_ratio","target":"body","options":[{"value":"16:9"},{"value":"9:16"},{"value":"Auto"}]}],
	 "references":{"images":{"max":9},"first_frame":{"max":1},"last_frame":{"max":1},"videos":{"max":3},"audios":{"max":3}}},
	{"id":"seedance-2-0-hc","type":"video","inputs":[
		{"name":"duration_seconds","runtime_key":"duration_seconds","target":"body"},
		{"name":"aspect_ratio","runtime_key":"aspect_ratio","target":"body","options":[{"value":"16:9"}]},
		{"name":"resolution","runtime_key":"resolution","target":"body","options":[{"value":"480p"}]},
		{"name":"generate_audio","runtime_key":"generate_audio","target":"body"},
		{"name":"watermark","runtime_key":"watermark","target":"body"}],
	 "references":{"images":{"max":9},"videos":{"max":3},"audios":{"max":3}}},
	{"id":"sd-2.5-480p-pro","type":"video","inputs":[
		{"type":"string","required":true,"name":"prompt"},
		{"type":"string","name":"resolution","options":[{"value":"480p"}]},
		{"type":"integer","name":"duration","min":4,"max":30}],
	 "references":{"images":{"field":"reference_images","item_format":"url","max":30},"audios":{"field":"reference_audios","item_format":"url","max":10}}},
	{"id":"seedance2.5-720-stable","type":"video","inputs":[
		{"name":"seconds","runtime_key":"seconds","target":"body"},
		{"name":"resolution","runtime_key":"resolution","target":"body","options":[{"value":"720p"}]}],
	 "references":{}}
]}`

func openAIVideosTestAccountMapped(upstreamModel string) *Account {
	account := seedanceOpenAIVideosTestAccount()
	account.Credentials["model_mapping"] = map[string]any{"video": upstreamModel}
	return account
}

func forwardOpenAIVideosCreate(t *testing.T, account *Account, body string, routes map[string][]*http.Response) (*openAIVideosRouteStub, *OpenAIForwardResult, *httptest.ResponseRecorder, error) {
	t.Helper()
	resetOpenAIVideosCatalogCache()
	t.Cleanup(resetOpenAIVideosCatalogCache)
	upstream := &openAIVideosRouteStub{routes: routes}
	svc := &OpenAIGatewayService{httpUpstream: upstream}
	c, w := grokMediaContentTestContext(http.MethodPost, "/api/v3/contents/generations/tasks", nil)
	result, err := svc.ForwardSeedance(context.Background(), c, account, SeedanceEndpointCreate, "", []byte(body))
	return upstream, result, w, err
}

func catalogRoute() []*http.Response {
	return []*http.Response{grokMediaContentStatusResponse(openAIVideosTestCatalog)}
}

func TestSeedanceOpenAIVideosCreateConvertsArkRequest(t *testing.T) {
	body := `{"model":"video","content":[
		{"type":"text","text":"cup rotates slowly --ratio adaptive --wm false"},
		{"type":"image_url","image_url":{"url":"https://cdn.example/first.png"},"role":"first_frame"},
		{"type":"image_url","image_url":{"url":"https://cdn.example/last.png"},"role":"last_frame"},
		{"type":"image_url","image_url":{"url":"https://cdn.example/ref.png"},"role":"reference_image"},
		{"type":"video_url","video_url":{"url":"https://cdn.example/motion.mp4"},"role":"reference_video"},
		{"type":"audio_url","audio_url":{"url":"https://cdn.example/voice.mp3"},"role":"reference_audio"}
	],"duration":6,"resolution":"480p","generate_audio":false,"seed":42,"watermark":true}`
	upstream, result, w, err := forwardOpenAIVideosCreate(t, openAIVideosTestAccountMapped("seedance2.0-a"), body, map[string][]*http.Response{
		"/v1/media/models": catalogRoute(), "/v1/videos": {acceptedOpenAIVideosTask("vt_1")},
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, w.Code)
	require.JSONEq(t, `{"id":"vt_1"}`, w.Body.String(), "clients only see the Ark create shape")
	require.Equal(t, "seedance:vt_1", result.ResponseID)
	require.Equal(t, "video", result.BillingModel)
	require.Equal(t, "seedance2.0-a", result.UpstreamModel)
	require.Equal(t, 6, result.VideoDurationSeconds)
	require.Equal(t, "480p", result.VideoResolution)

	catalog := upstream.request(t, http.MethodGet, "/v1/media/models")
	require.Equal(t, "Bearer dramaya-secret", catalog.Header.Get("Authorization"))
	req := upstream.request(t, http.MethodPost, "/v1/videos")
	require.Equal(t, "https://video.dramaya.example/v1/videos", req.URL.String())
	require.Equal(t, "Bearer dramaya-secret", req.Header.Get("Authorization"))
	require.NotEmpty(t, req.Header.Get("Idempotency-Key"))
	// duration uses the model's declared field; Ark "adaptive" becomes the A
	// channel's "Auto"; undeclared generate_audio/seed/watermark are dropped
	// because the upstream rejects unsupported media parameters.
	require.JSONEq(t, `{
		"model":"seedance2.0-a","prompt":"cup rotates slowly","duration":6,"resolution":"480p","aspect_ratio":"Auto",
		"references":[
			{"type":"image","role":"first_frame","source":"https://cdn.example/first.png"},
			{"type":"image","role":"last_frame","source":"https://cdn.example/last.png"},
			{"type":"image","role":"reference","source":"https://cdn.example/ref.png"},
			{"type":"video","role":"reference","source":"https://cdn.example/motion.mp4"},
			{"type":"audio","role":"reference","source":"https://cdn.example/voice.mp3"}
		]}`, string(readStubRequestBody(t, req)))
}

func TestSeedanceOpenAIVideosUsesDeclaredFieldNames(t *testing.T) {
	body := `{"model":"video","content":[{"type":"text","text":"waves"},{"type":"image_url","image_url":{"url":"https://cdn.example/a.png"}}],"duration":5,"resolution":"480p","ratio":"16:9","generate_audio":false,"watermark":false,"seed":7}`
	upstream, _, _, err := forwardOpenAIVideosCreate(t, openAIVideosTestAccountMapped("seedance-2-0-hc"), body, map[string][]*http.Response{
		"/v1/media/models": catalogRoute(), "/v1/videos": {acceptedOpenAIVideosTask("vt_hc")},
	})
	require.NoError(t, err)
	require.JSONEq(t, `{"model":"seedance-2-0-hc","prompt":"waves","duration_seconds":5,"resolution":"480p","aspect_ratio":"16:9",
		"generate_audio":false,"watermark":false,
		"references":[{"type":"image","role":"reference","source":"https://cdn.example/a.png"}]}`,
		string(readStubRequestBody(t, upstream.request(t, http.MethodPost, "/v1/videos"))),
		"a model without a first-frame input receives an unlabeled image as a reference")

	upstream, _, _, err = forwardOpenAIVideosCreate(t, openAIVideosTestAccountMapped("seedance2.5-720-stable"), `{"model":"video","content":[{"type":"text","text":"waves"}],"duration":5,"resolution":"720p"}`, map[string][]*http.Response{
		"/v1/media/models": catalogRoute(), "/v1/videos": {acceptedOpenAIVideosTask("vt_s")},
	})
	require.NoError(t, err)
	require.JSONEq(t, `{"model":"seedance2.5-720-stable","prompt":"waves","seconds":5,"resolution":"720p"}`,
		string(readStubRequestBody(t, upstream.request(t, http.MethodPost, "/v1/videos"))))
}

func TestSeedanceOpenAIVideosModelSpecificReferenceFieldAndUpload(t *testing.T) {
	body := `{"model":"video","content":[{"type":"text","text":"waves"},{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBORw0KGgo="}},{"type":"audio_url","audio_url":{"url":"https://cdn.example/a.mp3"}}],"duration":4,"resolution":"480p","ratio":"16:9"}`
	uploaded := grokMediaContentStatusResponse(`{"image_id":"in_1.png","file_id":"in_1.png","url":"https://playground.dramaya.example/media-inputs/in_1.png","mime_type":"image/png"}`)
	upstream, _, w, err := forwardOpenAIVideosCreate(t, openAIVideosTestAccountMapped("sd-2.5-480p-pro"), body, map[string][]*http.Response{
		"/v1/media/models": catalogRoute(), "/v1/files": {uploaded}, "/v1/videos": {acceptedOpenAIVideosTask("vt_2")},
	})
	require.NoError(t, err)
	require.JSONEq(t, `{"id":"vt_2"}`, w.Body.String())
	require.JSONEq(t, `{"file_b64":"iVBORw0KGgo=","mime_type":"image/png"}`, string(readStubRequestBody(t, upstream.request(t, http.MethodPost, "/v1/files"))))
	require.JSONEq(t, `{"model":"sd-2.5-480p-pro","prompt":"waves","duration":4,"resolution":"480p",
		"reference_images":["https://playground.dramaya.example/media-inputs/in_1.png"],
		"reference_audios":["https://cdn.example/a.mp3"]}`,
		string(readStubRequestBody(t, upstream.request(t, http.MethodPost, "/v1/videos"))),
		"declared URL-array fields replace references[]; undeclared aspect_ratio is dropped")
}

func TestSeedanceOpenAIVideosRejectsReferencesTheModelDoesNotDeclare(t *testing.T) {
	for name, tc := range map[string]struct{ model, body string }{
		"explicit first frame":  {"seedance-2-0-hc", `{"model":"video","content":[{"type":"text","text":"x"},{"type":"image_url","image_url":{"url":"https://cdn.example/a.png"},"role":"first_frame"}],"duration":5}`},
		"image on no-ref model": {"seedance2.5-720-stable", `{"model":"video","content":[{"type":"text","text":"x"},{"type":"image_url","image_url":{"url":"https://cdn.example/a.png"},"role":"reference_image"}],"duration":5}`},
		"video on pro model":    {"sd-2.5-480p-pro", `{"model":"video","content":[{"type":"text","text":"x"},{"type":"video_url","video_url":{"url":"https://cdn.example/a.mp4"}}],"duration":5}`},
	} {
		t.Run(name, func(t *testing.T) {
			upstream, _, w, err := forwardOpenAIVideosCreate(t, openAIVideosTestAccountMapped(tc.model), tc.body, map[string][]*http.Response{
				"/v1/media/models": catalogRoute(), "/v1/videos": {acceptedOpenAIVideosTask("never")},
			})
			require.Error(t, err)
			require.Equal(t, http.StatusBadRequest, w.Code)
			require.Contains(t, gjson.Get(w.Body.String(), "error.message").String(), "does not accept")
			require.Zero(t, upstream.count(http.MethodPost, "/v1/videos"), "no task is created")
		})
	}
}

func TestSeedanceOpenAIVideosFallsBackToGenericShapeWithoutCatalog(t *testing.T) {
	body := `{"model":"video","content":[{"type":"text","text":"waves"},{"type":"image_url","image_url":{"url":"https://cdn.example/a.png"}}],"duration":5,"resolution":"720p","ratio":"16:9","generate_audio":true,"seed":3}`
	upstream, _, _, err := forwardOpenAIVideosCreate(t, openAIVideosTestAccountMapped("unknown-model"), body, map[string][]*http.Response{
		"/v1/videos": {acceptedOpenAIVideosTask("vt_g")},
	})
	require.NoError(t, err)
	require.JSONEq(t, `{"model":"unknown-model","prompt":"waves","duration":5,"resolution":"720p","aspect_ratio":"16:9","generate_audio":true,"seed":3,
		"references":[{"type":"image","role":"first_frame","source":"https://cdn.example/a.png"}]}`,
		string(readStubRequestBody(t, upstream.request(t, http.MethodPost, "/v1/videos"))))
}

func TestSeedanceOpenAIVideosCatalogIsCached(t *testing.T) {
	resetOpenAIVideosCatalogCache()
	t.Cleanup(resetOpenAIVideosCatalogCache)
	upstream := &openAIVideosRouteStub{routes: map[string][]*http.Response{
		"/v1/media/models": catalogRoute(), "/v1/videos": {acceptedOpenAIVideosTask("a"), acceptedOpenAIVideosTask("b")},
	}}
	svc := &OpenAIGatewayService{httpUpstream: upstream}
	account := openAIVideosTestAccountMapped("seedance2.0-a")
	for range 2 {
		c, _ := grokMediaContentTestContext(http.MethodPost, "/api/v3/contents/generations/tasks", nil)
		_, err := svc.ForwardSeedance(context.Background(), c, account, SeedanceEndpointCreate, "", []byte(`{"model":"video","content":[{"type":"text","text":"x"}],"duration":4}`))
		require.NoError(t, err)
	}
	require.Equal(t, 1, upstream.count(http.MethodGet, "/v1/media/models"))
	require.Equal(t, 2, upstream.count(http.MethodPost, "/v1/videos"))
}

func TestSeedanceOpenAIVideosUploadRejectionIsNotACreateAttempt(t *testing.T) {
	resetOpenAIVideosCatalogCache()
	t.Cleanup(resetOpenAIVideosCatalogCache)
	body := []byte(`{"model":"video","content":[{"type":"text","text":"waves"},{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBORw0KGgo="}}],"duration":5}`)
	rejected := grokMediaContentStatusResponse(`{"error":"input_storage_capacity_reached"}`)
	rejected.StatusCode = http.StatusTooManyRequests
	upstream := &openAIVideosRouteStub{routes: map[string][]*http.Response{"/v1/media/models": catalogRoute(), "/v1/files": {rejected}}}
	svc := &OpenAIGatewayService{httpUpstream: upstream}
	c, w := grokMediaContentTestContext(http.MethodPost, "/api/v3/contents/generations/tasks", nil)
	ctx, writes := WithVideoSubmissionWrites(context.Background())

	_, err := svc.ForwardSeedance(ctx, c, openAIVideosTestAccountMapped("seedance2.0-a"), SeedanceEndpointCreate, "", body)
	require.Error(t, err)
	require.Zero(t, upstream.count(http.MethodPost, "/v1/videos"), "the video task is never submitted after a failed upload")
	require.True(t, writes.DefinitelyNotSent(), "catalog reads and uploads are not billable creation attempts")
	require.Equal(t, http.StatusTooManyRequests, w.Code)
	require.Contains(t, gjson.Get(w.Body.String(), "error.message").String(), "input_storage_capacity_reached")
}

func TestSeedanceOpenAIVideosStatusConvertsToArkTask(t *testing.T) {
	cases := []struct {
		name, upstream, arkStatus, observed, videoURL, errorMessage string
		duration                                                    int
	}{
		{name: "queued", upstream: `{"id":"vt_1","status":"queued"}`, arkStatus: "queued", observed: "processing"},
		{name: "processing", upstream: `{"id":"vt_1","status":"processing","progress":40}`, arkStatus: "running", observed: "processing"},
		{name: "cancel requested", upstream: `{"id":"vt_1","status":"cancel_requested"}`, arkStatus: "running", observed: "processing"},
		{name: "completed video_url", upstream: `{"id":"vt_1","status":"completed","progress":100,"video_url":"https://r2.example/out.mp4","data":[{"url":"https://r2.example/out.mp4","mime_type":"video/mp4"}],"seconds":"8","resolution":"720p"}`, arkStatus: "succeeded", observed: "completed", videoURL: "https://r2.example/out.mp4", duration: 8},
		{name: "completed data only", upstream: `{"id":"vt_1","status":"completed","data":[{"url":"https://r2.example/data.mp4"}]}`, arkStatus: "succeeded", observed: "completed", videoURL: "https://r2.example/data.mp4", duration: 5},
		{name: "failed string error", upstream: `{"id":"vt_1","status":"failed","error":"content moderation","errorCode":"MODERATION"}`, arkStatus: "failed", observed: "failed", errorMessage: "content moderation"},
		{name: "expired", upstream: `{"id":"vt_1","status":"expired"}`, arkStatus: "expired", observed: "failed"},
		{name: "cancelled", upstream: `{"id":"vt_1","status":"cancelled"}`, arkStatus: "cancelled", observed: "cancelled"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &grokMediaContentUpstreamStub{response: grokMediaContentStatusResponse(tc.upstream)}
			svc := &OpenAIGatewayService{httpUpstream: upstream}
			c, w := grokMediaContentTestContext(http.MethodGet, "/api/v3/contents/generations/tasks/vt_1", nil)
			result, err := svc.ForwardSeedance(context.Background(), c, seedanceOpenAIVideosTestAccount(), SeedanceEndpointStatus, "seedance:vt_1", nil)
			require.NoError(t, err)
			require.Equal(t, "https://video.dramaya.example/v1/videos/vt_1", upstream.request.URL.String())
			require.Equal(t, http.StatusOK, w.Code)
			body := w.Body.Bytes()
			require.Equal(t, "vt_1", gjson.GetBytes(body, "id").String())
			require.Equal(t, tc.arkStatus, gjson.GetBytes(body, "status").String())
			require.Equal(t, tc.videoURL, gjson.GetBytes(body, "content.video_url").String())
			require.Equal(t, tc.errorMessage, gjson.GetBytes(body, "error.message").String())
			require.False(t, gjson.GetBytes(body, "progress").Exists(), "only Ark fields are exposed")
			require.Equal(t, tc.observed, result.AsyncTaskStatus)
			require.Equal(t, tc.videoURL, result.AsyncTaskURL)
			require.Zero(t, result.Usage.OutputTokens)
			if tc.duration > 0 && tc.name == "completed video_url" {
				require.Equal(t, tc.duration, result.VideoDurationSeconds)
				require.Equal(t, "720p", result.VideoResolution)
			}
		})
	}
}

func TestSeedanceOpenAIVideosStatusRejectsDifferentTaskID(t *testing.T) {
	upstream := &grokMediaContentUpstreamStub{response: grokMediaContentStatusResponse(`{"id":"other","status":"completed","video_url":"https://r2.example/out.mp4"}`)}
	svc := &OpenAIGatewayService{httpUpstream: upstream}
	c, _ := grokMediaContentTestContext(http.MethodGet, "/api/v3/contents/generations/tasks/vt_1", nil)
	_, err := svc.ForwardSeedance(context.Background(), c, seedanceOpenAIVideosTestAccount(), SeedanceEndpointStatus, "seedance:vt_1", nil)
	require.Error(t, err)
}

func TestSeedanceOpenAIVideosHidesUpstreamURL(t *testing.T) {
	account := seedanceOpenAIVideosTestAccount()
	account.Credentials["hide_video_upstream_url"] = true
	upstream := &grokMediaContentUpstreamStub{response: grokMediaContentStatusResponse(`{"id":"vt_1","status":"completed","video_url":"https://r2.example/out.mp4","status_url":"https://video.dramaya.example/v1/videos/vt_1"}`)}
	svc := &OpenAIGatewayService{httpUpstream: upstream}
	c, w := grokMediaContentTestContext(http.MethodGet, "/api/v3/contents/generations/tasks/vt_1", nil)
	_, err := svc.ForwardSeedance(context.Background(), c, account, SeedanceEndpointStatus, "seedance:vt_1", nil)
	require.NoError(t, err)
	require.NotContains(t, w.Body.String(), "r2.example")
	require.NotContains(t, w.Body.String(), "dramaya")
	require.Contains(t, gjson.Get(w.Body.String(), "content.video_url").String(), "/v1/video-tasks/")
}

func TestSeedanceOpenAIVideosErrorsUseArkShape(t *testing.T) {
	rejected := grokMediaContentStatusResponse(`{"error":"model is required"}`)
	rejected.StatusCode = http.StatusBadRequest
	upstream := &grokMediaContentUpstreamStub{response: rejected}
	svc := &OpenAIGatewayService{httpUpstream: upstream}
	c, w := grokMediaContentTestContext(http.MethodPost, "/api/v3/contents/generations/tasks", nil)
	body := []byte(`{"model":"video","content":[{"type":"text","text":"waves"}],"duration":5}`)
	_, err := svc.ForwardSeedance(context.Background(), c, seedanceOpenAIVideosTestAccount(), SeedanceEndpointCreate, "", body)
	require.Error(t, err)
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.Equal(t, "model is required", gjson.Get(w.Body.String(), "error.message").String())
	require.Equal(t, "InvalidParameter", gjson.Get(w.Body.String(), "error.code").String())

	require.True(t, OpenAIVideosExplicitRejection([]byte(`{"error":"model is required"}`)))
	require.True(t, OpenAIVideosExplicitRejection([]byte(`{"error":{"message":"bad"},"code":"x"}`)))
	require.True(t, OpenAIVideosExplicitRejection([]byte(`{"code":"media_queue_limit","message":"busy"}`)))
	require.False(t, OpenAIVideosExplicitRejection([]byte(`{"id":"vt_1","error":"late failure"}`)), "a task identity means a task may exist")
	require.False(t, OpenAIVideosExplicitRejection([]byte(`{"task_id":"vt_1","error":"x"}`)))
	require.False(t, OpenAIVideosExplicitRejection([]byte(`{}`)))
	require.False(t, OpenAIVideosExplicitRejection([]byte(`<html>bad gateway</html>`)))
}

func TestSeedanceOpenAIVideosDelete(t *testing.T) {
	upstream := &grokMediaContentUpstreamStub{response: grokMediaContentStatusResponse(`{"id":"vt_1","status":"cancel_requested"}`)}
	svc := &OpenAIGatewayService{httpUpstream: upstream}
	c, w := grokMediaContentTestContext(http.MethodDelete, "/api/v3/contents/generations/tasks/vt_1", nil)
	result, err := svc.ForwardSeedance(context.Background(), c, seedanceOpenAIVideosTestAccount(), SeedanceEndpointDelete, "seedance:vt_1", nil)
	require.NoError(t, err)
	require.Equal(t, http.MethodDelete, upstream.request.Method)
	require.Equal(t, "https://video.dramaya.example/v1/videos/vt_1", upstream.request.URL.String())
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "running", gjson.Get(w.Body.String(), "status").String())
	require.Equal(t, "processing", result.AsyncTaskStatus)

	empty := grokMediaContentStatusResponse("")
	empty.StatusCode = http.StatusNoContent
	upstream = &grokMediaContentUpstreamStub{response: empty}
	svc = &OpenAIGatewayService{httpUpstream: upstream}
	c, w = grokMediaContentTestContext(http.MethodDelete, "/api/v3/contents/generations/tasks/vt_1", nil)
	_, err = svc.ForwardSeedance(context.Background(), c, seedanceOpenAIVideosTestAccount(), SeedanceEndpointDelete, "seedance:vt_1", nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusNoContent, w.Code)
	require.Empty(t, w.Body.String())
}

func TestSeedanceOpenAIVideosNormalizationRejectsUnsupportedArkFeatures(t *testing.T) {
	account := seedanceOpenAIVideosTestAccount()
	for name, body := range map[string]string{
		"smart duration":    `{"model":"video","content":[{"type":"text","text":"x"}],"duration":-1}`,
		"draft":             `{"model":"video","content":[{"type":"text","text":"x"}],"duration":5,"draft":true}`,
		"callback":          `{"model":"video","content":[{"type":"text","text":"x"}],"duration":5,"callback_url":"https://hook.example"}`,
		"last frame return": `{"model":"video","content":[{"type":"text","text":"x"}],"duration":5,"return_last_frame":true}`,
		"no prompt":         `{"model":"video","content":[{"type":"image_url","image_url":{"url":"https://cdn.example/a.png"}}],"duration":5}`,
		"only flags":        `{"model":"video","content":[{"type":"text","text":"--ratio 16:9"}],"duration":5}`,
		"http image":        `{"model":"video","content":[{"type":"text","text":"x"},{"type":"image_url","image_url":{"url":"http://cdn.example/a.png"}}],"duration":5}`,
		"unknown role":      `{"model":"video","content":[{"type":"text","text":"x"},{"type":"video_url","video_url":{"url":"https://cdn.example/a.mp4"},"role":"first_frame"}],"duration":5}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := NormalizeSeedanceSubmissionWithAccount([]byte(body), account)
			require.Error(t, err)
			require.True(t, errors.Is(err, ErrVideoAccountCapabilityIncompatible), "mixed pools may fall back to an Ark account: %v", err)
		})
	}

	normalized, info, err := NormalizeSeedanceSubmissionWithAccount([]byte(`{"model":"video25","content":[{"type":"text","text":"x"}]}`), account)
	require.NoError(t, err)
	require.Equal(t, int64(SeedanceDefaultDurationSeconds), gjson.GetBytes(normalized, "duration").Int(), "2.5 names default to fixed seconds, not smart -1")
	require.Equal(t, SeedanceDefaultDurationSeconds, info.DurationSeconds)

	ark := seedanceOpenAIVideosTestAccount()
	delete(ark.Credentials, "seedance_upstream_api")
	_, _, err = NormalizeSeedanceSubmissionWithAccount([]byte(`{"model":"video","content":[{"type":"text","text":"x"}],"duration":5,"callback_url":"https://hook.example"}`), ark)
	require.NoError(t, err, "native Ark accounts keep accepting Ark-only fields")
}

func TestSeedanceUpstreamAPIAccountValidation(t *testing.T) {
	account := seedanceOpenAIVideosTestAccount()
	require.NoError(t, ValidateVideoAccount(account))
	require.True(t, account.SeedanceUsesOpenAIVideos())

	missingBase := seedanceOpenAIVideosTestAccount()
	delete(missingBase.Credentials, "base_url")
	require.Error(t, ValidateVideoAccount(missingBase))

	invalid := seedanceOpenAIVideosTestAccount()
	invalid.Credentials["seedance_upstream_api"] = "dramaya"
	require.Error(t, ValidateVideoAccount(invalid))

	gemini := seedanceOpenAIVideosTestAccount()
	gemini.Credentials["video_protocol"] = VideoProtocolGemini
	require.Error(t, ValidateVideoAccount(gemini))
	require.False(t, gemini.SeedanceUsesOpenAIVideos())

	explicitArk := seedanceOpenAIVideosTestAccount()
	explicitArk.Credentials["seedance_upstream_api"] = SeedanceUpstreamAPIArk
	require.NoError(t, ValidateVideoAccount(explicitArk))
	require.False(t, explicitArk.SeedanceUsesOpenAIVideos())

	legacy := seedanceTestAccount()
	legacy.Credentials["seedance_upstream_api"] = SeedanceUpstreamAPIOpenAIVideos
	require.False(t, legacy.SeedanceUsesOpenAIVideos(), "OpenAI platform Seedance capability stays Ark")
}

func TestBuildOpenAIVideosURL(t *testing.T) {
	for _, base := range []string{"https://video.dramaya.example", "https://video.dramaya.example/v1", "https://video.dramaya.example/v1/", "https://video.dramaya.example/v1/videos"} {
		target, err := buildOpenAIVideosURL(base, "videos", "")
		require.NoError(t, err)
		require.Equal(t, "https://video.dramaya.example/v1/videos", target, base)
	}
	for _, id := range []string{"..", "a/b", "a?b", "%2e%2e"} {
		_, err := buildOpenAIVideosURL("https://video.dramaya.example/v1", "videos", id)
		require.Error(t, err, id)
	}
}

func seedanceOpenAIVideosBillingFixture(t *testing.T) (*OpenAIGatewayService, *videoTaskBillingFake, ReserveVideoTaskInput) {
	t.Helper()
	svc, repo, input := videoTaskServiceFixture(t)
	account := seedanceOpenAIVideosTestAccount()
	account.ID = input.Account.ID
	input.Account = account
	input.UpstreamEndpoint = EndpointOpenAIVideosCreate
	return svc, repo, input
}

func TestSeedanceOpenAIVideosSettlesAtFrozenVideoPriceWithoutUpstreamDuration(t *testing.T) {
	svc, repo, input := seedanceOpenAIVideosBillingFixture(t)
	v := acceptVideoFixture(t, svc, input)
	upstream := &grokMediaContentUpstreamStub{response: grokMediaContentStatusResponse(`{"id":"task-test","status":"completed","video_url":"https://r2.example/out.mp4"}`)}
	svc.httpUpstream, svc.accountRepo = upstream, &videoBoundAccountFake{account: input.Account}

	svc.reconcileVideoTask(context.Background(), "test-worker", v)

	require.Equal(t, "https://video.dramaya.example/v1/videos/task-test", upstream.request.URL.String())
	require.Len(t, repo.settlements, 1)
	require.InDelta(t, .6, repo.settlements[0].Usage.ActualCost, 1e-12, "6 reserved seconds x 0.1/s when the upstream omits duration")
	require.Zero(t, repo.settlements[0].Usage.OutputTokens)
	require.Equal(t, EndpointOpenAIVideosCreate, *repo.settlements[0].Usage.UpstreamEndpoint)
	stored, err := repo.Get(context.Background(), v.ID)
	require.NoError(t, err)
	require.Equal(t, VideoReservationSettled, stored.State)
}

func TestSeedanceOpenAIVideosReleasesOnUpstreamFailure(t *testing.T) {
	svc, repo, input := seedanceOpenAIVideosBillingFixture(t)
	v := acceptVideoFixture(t, svc, input)
	upstream := &grokMediaContentUpstreamStub{response: grokMediaContentStatusResponse(`{"id":"task-test","status":"failed","error":"moderation"}`)}
	svc.httpUpstream, svc.accountRepo = upstream, &videoBoundAccountFake{account: input.Account}

	svc.reconcileVideoTask(context.Background(), "test-worker", v)

	require.Empty(t, repo.settlements)
	stored, err := repo.Get(context.Background(), v.ID)
	require.NoError(t, err)
	require.Equal(t, VideoReservationReleased, stored.State)
}

func TestSeedanceOpenAIVideosRequiresExplicitVideoPrice(t *testing.T) {
	svc, repo, input := seedanceOpenAIVideosBillingFixture(t)
	input.APIKey.Group.VideoPrice720P = nil
	_, err := svc.ReserveVideoTask(context.Background(), input)
	require.ErrorIs(t, err, ErrModelPricingUnavailable, "no token usage upstream: token fallback would bill zero")
	require.Contains(t, err.Error(), "explicit video tariff required", "must not fall through to token pricing")
	require.Empty(t, repo.tasks)
}

func TestSeedanceOpenAIVideosLiveStatusShape(t *testing.T) {
	// Shape observed from the live upstream while running.
	live := `{"completedAt":null,"createdAt":"2026-12-10T17:30:27.504Z","elapsedMs":42284,"id":"vt_1","object":"video.generation.task","progress":22.2,"status":"running","taskId":"vt_1","task_id":"vt_1","updatedAt":"2026-12-10T17:31:07.733Z","upstream_task_id":"task_internal"}`
	ark, err := openAIVideosTaskToArk([]byte(live), "")
	require.NoError(t, err)
	require.JSONEq(t, `{"id":"vt_1","status":"running","created_at":1796923827,"updated_at":1796923867}`, string(ark), "internal upstream IDs and progress are not exposed")
}
