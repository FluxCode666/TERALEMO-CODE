//go:build unit

package routes

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/pkg/outbound"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type geminiTestKeys struct{ service.APIKeyRepository }

func (geminiTestKeys) GetByKeyForAuth(_ context.Context, token string) (*service.APIKey, error) {
	gid := int64(31)
	id := int64(1)
	if token == "second-key" {
		id++
	} else if token != "local-test-key" {
		return nil, service.ErrAPIKeyNotFound
	}
	return &service.APIKey{ID: id, Key: token, Status: service.StatusActive, UserID: 7, GroupID: &gid,
		User: &service.User{ID: 7, Status: service.StatusActive, Balance: 100},
		Group: &service.Group{ID: gid, Status: service.StatusActive, Platform: service.PlatformGemini, Hydrated: true, RateMultiplier: 1, AllowImageGeneration: true,
			ModelAllowlist: service.GroupModelAllowlist{Enabled: true, Models: []string{"gemini-*", "deep-research-*", "research-assistant", "lyria-*"}}}}, nil
}
func (geminiTestKeys) UpdateLastUsed(context.Context, int64, time.Time) error { return nil }
func (k geminiTestKeys) GetByID(ctx context.Context, id int64) (*service.APIKey, error) {
	if id == 2 {
		return k.GetByKeyForAuth(ctx, "second-key")
	}
	return k.GetByKeyForAuth(ctx, "local-test-key")
}

type geminiTestAccounts struct {
	service.AccountRepository
	url       string
	dedicated *atomic.Bool
	oauth     *atomic.Bool
}

func (a geminiTestAccounts) GetByID(_ context.Context, id int64) (*service.Account, error) {
	account := &service.Account{ID: id, Platform: service.PlatformGemini, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, GroupIDs: []int64{31}, Credentials: map[string]any{"api_key": "test-upstream", "base_url": a.url}}
	if a.dedicated.Load() {
		account.Credentials["gemini_project_owner_key_id"] = "1"
	}
	if a.oauth.Load() {
		account.Type = service.AccountTypeOAuth
		account.Credentials = map[string]any{"access_token": "local-oauth", "oauth_type": "ai_studio", "base_url": a.url}
	}
	return account, nil
}
func (a geminiTestAccounts) ListSchedulableByGroupIDAndPlatforms(ctx context.Context, _ int64, _ []string) ([]service.Account, error) {
	account, _ := a.GetByID(ctx, 44)
	return []service.Account{*account}, nil
}
func (a geminiTestAccounts) ListSchedulableByGroupIDAndPlatform(ctx context.Context, id int64, platform string) ([]service.Account, error) {
	if platform != service.PlatformGemini {
		return nil, nil
	}
	return a.ListSchedulableByGroupIDAndPlatforms(ctx, id, nil)
}

type geminiTestHTTP struct{ service.HTTPUpstream }

func (geminiTestHTTP) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return http.DefaultClient.Do(req)
}

type geminiTestUsage struct {
	service.UsageLogRepository
	mu      sync.Mutex
	ids     map[string]int
	efforts map[string]string
}

func (u *geminiTestUsage) Create(_ context.Context, log *service.UsageLog) (bool, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.ids[log.RequestID]++
	if log.ReasoningEffort != nil {
		u.efforts[log.RequestID] = *log.ReasoningEffort
	}
	return true, nil
}

func (u *geminiTestUsage) interactionCount(id string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.ids[service.GeminiInteractionUsageRequestID(id)]
}

func (u *geminiTestUsage) interactionEffort(id string) string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.efforts[service.GeminiInteractionUsageRequestID(id)]
}

func TestGeminiAPICLIWithPostgres(t *testing.T) {
	dsn, cli := os.Getenv("GEMINI_TEST_POSTGRES_DSN"), os.Getenv("GEMINI_TEST_CLI")
	if dsn == "" || cli == "" {
		t.Skip("set GEMINI_TEST_POSTGRES_DSN and GEMINI_TEST_CLI to exercise the CLI and gateway")
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	db.SetMaxOpenConns(1)
	schema := fmt.Sprintf("gemini_test_%d", time.Now().UnixNano())
	_, err = db.Exec("CREATE SCHEMA " + schema + "; SET search_path TO " + schema)
	require.NoError(t, err)
	defer func() {
		_, err := db.Exec("DROP SCHEMA " + schema + " CASCADE")
		require.NoError(t, err)
	}()
	migration, err := migrations.FS.ReadFile("271_gemini_api_resources.sql")
	require.NoError(t, err)
	for range 2 {
		_, err = db.Exec(string(migration))
		require.NoError(t, err)
	}
	var n atomic.Int64
	var calls atomic.Int64
	var fileBytes atomic.Int64
	var leasedID atomic.Value
	var templateID, videoID atomic.Value
	var dedicated, oauth, inspectedTrigger atomic.Bool
	const trigger = `{"id":"trigger_up","schedule":"0 0 * * *","time_zone":"UTC","interaction":{"agent":"deep-research-preview-04-2026","input":"scheduled question"}}`
	var upstream *httptest.Server
	upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		if req.URL.Path == "/v1beta/files:register" {
			if req.Header.Get("Authorization") != "Bearer local-oauth" || req.Header.Get("x-goog-api-key") != "" {
				t.Error("expected the bound AI Studio OAuth account")
			}
		} else if req.Header.Get("x-goog-api-key") != "test-upstream" || req.URL.Query().Has("key") {
			t.Error("unexpected upstream credentials")
		}
		data, _ := io.ReadAll(req.Body)
		t.Log(req.Method, req.URL.Path, len(data))
		w.Header().Set("Content-Type", "application/json")
		switch req.URL.Path {
		case "/v1beta/agents/templates":
			id := gjson.GetBytes(data, "id").String()
			templateID.Store(id)
			fmt.Fprintf(w, `{"id":%q}`, id+"@v1")
		case "/v1beta/triggers":
			fmt.Fprintf(w, `{"triggers":[%s]}`, trigger)
		case "/v1beta/triggers/trigger_up":
			inspectedTrigger.Store(true)
			fmt.Fprint(w, trigger)
		case "/v1beta/triggers/trigger_up/executions":
			if !inspectedTrigger.Load() || len(data) != 0 {
				t.Error("trigger prompt was not checked before empty-body execution")
			}
			fmt.Fprint(w, `{"id":"exec_1","trigger_id":"trigger_up","interaction_id":"v1_up_trigger","status":"in_progress"}`)
		case "/v1beta/webhooks":
			fmt.Fprint(w, `{"id":"hook_up","uri":"https://example.test/webhook","subscribed_events":["interaction.completed"],"new_signing_secret":"private-hook-secret"}`)
		case "/v1beta/files:register":
			fmt.Fprint(w, `{"files":[{"name":"files/registered","state":"ACTIVE"}]}`)
		case "/download/v1beta/files/uppng:download":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("\x89PNG\r\n\x1a\nfixture"))
		case "/v1beta/models":
			fmt.Fprint(w, `{"models":[{"name":"models/gemini-4-neon"}]}`)
		case "/v1beta/interactions":
			id := fmt.Sprintf("v1_up%d", n.Add(1))
			if input := gjson.GetBytes(data, "input").String(); input == "Say hello" || input == "background xhigh" {
				if got := gjson.GetBytes(data, "generation_config.thinking_level").String(); got != "xhigh" {
					t.Errorf("upstream thinking_level = %q, want xhigh", got)
				}
			}
			if previous := gjson.GetBytes(data, "previous_interaction_id").String(); previous != "" && !strings.HasPrefix(previous, "v1_up") {
				t.Error("previous ID not rewritten")
			}
			if gjson.GetBytes(data, "environment.environment_id").String() == "env_self" {
				leasedID.Store(id)
			}
			switch gjson.GetBytes(data, "response_format.type").String() {
			case "video":
				videoID.Store(id)
			case "audio":
				if strings.HasSuffix(gjson.GetBytes(data, "model").String(), "-tts") {
					if gjson.GetBytes(data, "generation_config.speech_config.0.voice").String() != "voice_up" {
						t.Error("TTS did not resolve the custom voice")
					}
					fmt.Fprintf(w, `{"id":%q,"status":"completed","steps":[{"type":"model_output","content":[{"type":"audio","data":"AAAAAAAA","mime_type":"audio/l16","sample_rate":24000,"channels":1}]}],"usage":{"total_output_tokens":3}}`, id)
				} else {
					fmt.Fprintf(w, `{"id":%q,"status":"completed","steps":[{"type":"model_output","content":[{"type":"audio","data":"Zml4dHVyZQ==","mime_type":"audio/mp3"}]}],"usage":{"total_output_tokens":3}}`, id)
				}
				return
			}
			if gjson.GetBytes(data, "input").String() == "cli media test" {
				fmt.Fprintf(w, `{"id":"%s","status":"completed","steps":[{"type":"model_output","content":[{"type":"image","uri":"https://generativelanguage.googleapis.com/download/v1beta/files/uppng:download?alt=media"}]}]}`, id)
				return
			}
			if gjson.GetBytes(data, "input").String() == "return a file" {
				fmt.Fprintf(w, `{"id":"%s","status":"completed","output_video":{"type":"video","uri":"https://generativelanguage.googleapis.com/v1beta/files/upclip:download?alt=media"},"usage":{"total_output_tokens":2}}`, id)
				return
			}
			if gjson.GetBytes(data, "background").Bool() {
				fmt.Fprintf(w, `{"id":"%s","status":"in_progress"}`, id)
				return
			}
			if val := gjson.GetBytes(data, "input.0.uri").String(); val != "" && !strings.HasSuffix(val, "/files/upfile") {
				t.Error("foreign file URI")
			}
			if gjson.GetBytes(data, "stream").Bool() {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(w, `data: {"event_type":"interaction.created","interaction":{"id":"%s","status":"in_progress"}}

data: {"event_type":"step.delta","index":0,"delta":{"type":"text","text":"hello"}}

data: {"event_type":"interaction.completed","interaction":{"id":"%s","status":"completed","usage":{"total_input_tokens":15,"total_output_tokens":3}}}

`, id, id)
				return
			}
			fmt.Fprintf(w, `{"id":"%s","status":"completed","output_text":"hello","steps":[{"type":"model_output","content":[{"type":"text","text":"hello"}]}],"usage":{"total_input_tokens":15,"total_output_tokens":3}}`, id)
		case "/upload/v1beta/files":
			w.Header().Set("X-Goog-Upload-Url", upstream.URL+"/chunk?upload_id=local-session")
		case "/chunk":
			if req.URL.Query().Get("upload_id") != "local-session" {
				t.Error("lost upload session")
			}
			fileBytes.Add(int64(len(data)))
			if !strings.Contains(req.Header.Get("X-Goog-Upload-Command"), "finalize") {
				w.Header().Set("X-Goog-Upload-Status", "active")
				return
			}
			w.Header().Set("X-Goog-Upload-Status", "final")
			fmt.Fprint(w, `{"file":{"name":"files/upfile","mimeType":"application/pdf","state":"ACTIVE","uri":"https://generativelanguage.googleapis.com/v1beta/files/upfile"}}`)
		case "/v1beta/files/upfile":
			fmt.Fprint(w, `{"name":"files/upfile","mimeType":"application/pdf","state":"ACTIVE","uri":"https://generativelanguage.googleapis.com/v1beta/files/upfile"}`)
		case "/v1beta/decisions":
			fmt.Fprint(w, `{"answers":{},"usage":{"total_input_tokens":4,"total_output_tokens":2}}`)
		case "/v1beta/agents":
			id := gjson.GetBytes(data, "id").String()
			fmt.Fprintf(w, `{"id":%q,"environment_id":%q}`, id, "env_"+id)
		case "/v1beta/voices":
			if req.Method == http.MethodGet {
				fmt.Fprint(w, `{"voices":[{"type":"prebuilt","id":"Kore"},{"type":"prompted","id":"private_other"}]}`)
			} else {
				fmt.Fprint(w, `{"id":"voice_up","type":"prompted","model":"gemini-voice"}`)
			}
		case "/v1beta/credentials":
			fmt.Fprintf(w, `{"id":%q,"type":"environment_variable","value":"not-for-lists"}`, gjson.GetBytes(data, "id").String())
		case "/v1beta/environments":
			fmt.Fprint(w, `{"id":"env_self","mode":"self_hosted","environment_key":"env_test_key"}`)
		case "/v1beta/environments:leaseInteractions":
			if req.Header.Get("X-Goog-Environment-Id") != "env_self" || gjson.GetBytes(data, "environment_id").String() != "env_self" {
				t.Error("environment not bound")
			}
			fmt.Fprintf(w, `{"leases":[{"interaction_id":%q,"environment_id":"env_self","lease_token":"local_lease"}]}`, leasedID.Load())
		case "/v1beta/interactions:streamForEnvironmentRuntime":
			if req.Header.Get("X-Goog-Lease-Token") != "local_lease" {
				t.Error("missing lease")
			}
			ws, err := websocket.Accept(w, req, nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer func() { _ = ws.CloseNow() }()
			_, hello, err := ws.Read(req.Context())
			if err != nil || gjson.GetBytes(hello, "id").String() != leasedID.Load() {
				t.Error("invalid worker handshake")
				return
			}
			msg := fmt.Sprintf(`{"event_type":"interaction.status_update","interaction_id":%q,"status":"in_progress"}`, leasedID.Load())
			if err := ws.Write(req.Context(), websocket.MessageText, []byte(msg)); err != nil {
				t.Error(err)
			}
			_, _, _ = ws.Read(req.Context())
		case "/upload/v1beta/environments/env_self/files/test/测试 数据.txt":
			w.Header().Set("X-Goog-Upload-Url", upstream.URL+"/env-chunk")
		case "/env-chunk":
			w.Header().Set("X-Goog-Upload-Status", "final")
			fmt.Fprintf(w, `{"file":{"name":"environments/env_self/files/test/测试 数据.txt","path":"test/测试 数据.txt","size_bytes":"%d"}}`, len(data))
		case "/v1beta/environments/env_self/files/test/测试 数据.txt":
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, "example file")
		case "/v1beta/files/upclip:download":
			w.Header().Set("Content-Type", "video/mp4")
			fmt.Fprint(w, "example clip")
		default:
			if strings.HasPrefix(req.URL.Path, "/v1beta/agents/templates/") {
				name, ok := templateID.Load().(string)
				if !ok {
					t.Error("template must be created first")
					http.NotFound(w, req)
					return
				}
				path := "/v1beta/agents/templates/" + name
				switch {
				case req.Method == http.MethodPatch && req.URL.Path == path:
					fmt.Fprintf(w, `{"id":%q}`, name+"@v2")
				case req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, path+"@"):
					fmt.Fprintf(w, `{"id":%q}`, strings.TrimPrefix(req.URL.Path, "/v1beta/agents/templates/"))
				case req.Method == http.MethodDelete && req.URL.Path == path:
					w.WriteHeader(204)
				default:
					t.Error("unexpected template version or method")
				}
				return
			}
			if strings.HasPrefix(req.URL.Path, "/v1beta/interactions/v1_up") {
				if req.Method == http.MethodDelete {
					w.WriteHeader(204)
					return
				}
				id := strings.TrimPrefix(req.URL.Path, "/v1beta/interactions/")
				if id == videoID.Load() {
					fmt.Fprintf(w, `{"id":%q,"status":"completed","steps":[{"type":"model_output","content":[{"type":"video","mime_type":"video/mp4","data":"Zml4dHVyZQ=="}]}],"usage":{"total_output_tokens":3}}`, id)
					return
				}
				if base, ok := strings.CutSuffix(id, "/cancel"); ok {
					fmt.Fprintf(w, `{"id":%q,"status":"cancelled","usage":{"total_input_tokens":15}}`, base)
					return
				}
				fmt.Fprintf(w, `{"id":%q,"status":"completed","usage":{"total_input_tokens":15,"total_output_tokens":3}}`, id)
				return
			}
			t.Errorf("unexpected route %s", req.URL.Path)
			http.Error(w, "unexpected", 404)
		}
	}))
	defer upstream.Close()
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.MaxBodySize = 16 << 20
	cfg.Gateway.TextMaxBodySize = 1 << 20
	keys := service.NewAPIKeyService(geminiTestKeys{}, nil, nil, nil, nil, nil, cfg)
	accounts := geminiTestAccounts{url: upstream.URL, dedicated: &dedicated, oauth: &oauth}
	usage := &geminiTestUsage{ids: map[string]int{}, efforts: map[string]string{}}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	defer billing.Stop()
	compat := service.NewGeminiMessagesCompatService(accounts, nil, nil, nil, service.NewGeminiTokenProvider(accounts, nil, nil), nil, geminiTestHTTP{}, nil, cfg)
	gateway := service.NewGatewayService(accounts, nil, usage, nil, nil, nil, nil, nil, cfg, nil, nil, service.NewBillingService(cfg, nil), nil, billing, nil, geminiTestHTTP{}, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	repo := repository.NewGeminiAPIResourceRepository(db)
	resources := service.ProvideGeminiAPIResourceService(repo, compat, gateway, keys)
	defer resources.Stop()
	h := handler.ProvideGatewayHandler(gateway, nil, compat, nil, nil, service.NewConcurrencyService(nil), billing, nil, keys, nil, nil, nil, nil, cfg, nil, nil, nil, resources, nil, nil)
	gin.SetMode(gin.TestMode)
	router := gin.New()
	RegisterGatewayRoutes(router, &handler.Handlers{Gateway: h, OpenAIGateway: &handler.OpenAIGatewayHandler{}, AsyncImage: handler.NewAsyncImageHandler(nil, nil)}, middleware.APIKeyAuthMiddleware(func(c *gin.Context) { c.Next() }), keys, nil, nil, nil, nil, cfg)
	server := httptest.NewServer(router)
	defer server.Close()
	dir := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		auth := "--api-key"
		if oauth.Load() {
			auth = "--access-token"
		}
		args = append(args, "--server-url", server.URL, auth, "local-test-key")
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, cli, args...) //nolint:gosec // Test operator supplies the local CLI executable. Arguments are passed without a shell.
		cmd.Dir = dir
		cmd.Env = []string{"HOME=" + dir, "PATH=" + os.Getenv("PATH"), "NO_COLOR=1"}
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		require.NoError(t, err, "%s %s", out, stderr.String())
		return strings.TrimSpace(string(out))
	}
	require.Contains(t, run("models", "list"), "gemini-4-neon")
	require.Contains(t, run("generate", "Say hello", "--body", `{"generation_config":{"thinking_level":"xhigh"}}`), "hello")
	path := filepath.Join(dir, "test.pdf")
	require.NoError(t, os.WriteFile(path, make([]byte, (8<<20)+12), 0600))
	name := run("files", "upload", path)
	require.Regexp(t, "^files/[a-z0-9]{32}$", name)
	require.EqualValues(t, (8<<20)+12, fileBytes.Load())
	require.Contains(t, run("files", "get", name, "-o", "json"), name)
	require.Contains(t, run("files", "list", "-o", "json"), name)
	require.Contains(t, run("analyze", "Summarize", "--input", name), "hello")
	request := func(method, path, token, body string, status int) string {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("x-goog-api-key", token)
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		require.Equal(t, status, rec.Code, rec.Body.String())
		return rec.Body.String()
	}
	before := calls.Load()
	request("GET", "/v1beta/"+name, "second-key", "", 404)
	request("POST", "/v1beta/interactions", "local-test-key", `{"model":"other","input":"x"}`, 404)
	require.Equal(t, before, calls.Load())
	body := request("POST", "/v1beta/interactions", "local-test-key", `{"model":"gemini-4-neon","background":true,"input":"background xhigh","generation_config":{"thinking_level":"xhigh"}}`, 200)
	id := gjson.Get(body, "id").String()
	require.NotContains(t, id, "v1_up")
	request("GET", "/v1beta/interactions/"+id, "second-key", "", 404)
	for range 2 {
		require.Contains(t, request("GET", "/v1beta/interactions/"+id, "local-test-key", "", 200), id)
	}
	require.Equal(t, 1, usage.interactionCount(id))
	require.Equal(t, "xhigh", usage.interactionEffort(id))
	request("POST", "/v1beta/decisions", "local-test-key", `{"input":"hello","questions":{}}`, 200)
	require.Contains(t, run("agent", "create", "--id", "research-assistant", "-o", "json"), "research-assistant")
	require.Contains(t, run("agent", "list", "-o", "json"), "research-assistant")
	require.Len(t, usage.ids, 4)
	const key = "local-test-key"
	request("POST", "/v1beta/interactions", key, `{"model":"gemini-4-neon","store":false,"background":true}`, 400)
	request("POST", "/v1beta/interactions", key, `{"model":"gemini-4-neon","store":false,"previous_interaction_id":"v1_prev"}`, 400)
	require.Contains(t, run("agent", "status", "--id", id, "-o", "json"), id)
	require.Equal(t, 1, usage.interactionCount(id))
	run("decide", "--body", `{"input":"ok?","questions":{"q":{"type":"noul","instructions":"Ok?"}}}`, "-o", "json")
	run("image", "cli media test", "--out", "example.png")
	png, err := os.ReadFile(filepath.Join(dir, "example.png"))
	require.NoError(t, err)
	require.Equal(t, "\x89PNG\r\n\x1a\nfixture", string(png))
	require.Contains(t, run("files", "generated-files-list", "-o", "json"), "generatedFiles/")
	request("POST", "/v1beta/files:register", key, `{"uris":["gs://bucket/path"]}`, 403)
	oauth.Store(true)
	require.Contains(t, run("files", "register", "--uris", `["gs://bucket/path"]`, "-o", "json"), "files/")
	oauth.Store(false)
	require.Equal(t, "assistant@v1", run("agent", "templates", "create", "--id", "assistant", "--jq", ".id"))
	require.Equal(t, "assistant@v2", run("agent", "templates", "update", "assistant", "--description", "fresh", "--jq", ".id"))
	require.Equal(t, "assistant@v1", run("agent", "templates", "get", "assistant@v1", "--jq", ".id"))
	require.Equal(t, "assistant@v2", run("agent", "templates", "get", "assistant", "--jq", ".id"))
	run("agent", "templates", "delete", "assistant")
	request("GET", "/v1beta/agents/templates/assistant@v1", key, "", 404)
	request("GET", "/v1beta/agents/templates/assistant", key, "", 404)
	request("POST", "/v1beta/agents", "second-key", `{"id":"research-assistant"}`, 200)
	require.Contains(t, run("agent", "run", "Hello", "--agent", "deep-research-preview-04-2026"), "hello")
	require.Contains(t, run("agent", "run", "Continue", "--previous-interaction-id", id, "--stream=false"), "hello")
	request("POST", "/v1beta/interactions", "second-key", fmt.Sprintf(`{"model":"gemini-flash-latest","previous_interaction_id":%q}`, id), 404)
	request("POST", "/v1beta/interactions", key, `{"model":"gemini-4-neon","model":"gemini-4-neon"}`, 400)
	request("POST", "/v1beta/webhooks", key, `{"uri":"https://example.test"}`, 403)
	cred := run("credentials", "create", "--body", `{"id":"local-cred","type":"environment_variable","injection_location":"header","value":"fixture"}`, "-o", "json")
	require.Equal(t, "local-cred", gjson.Get(cred, "id").String())
	require.NotContains(t, cred, "not-for-lists")
	voice := run("voices", "create", "--store=true", "--voice", `{"model":"gemini-voice","type":"prompted","prompted":{"input":"a friendly voice"}}`, "-o", "json")
	voices := run("voices", "list", "-o", "json")
	require.Contains(t, voices, gjson.Get(voice, "id").String())
	require.Contains(t, voices, "Kore")
	require.NotContains(t, voices, "private_other")
	run("tts", "hello", "--voice", gjson.Get(voice, "id").String(), "--out", "voice.wav")
	wav, err := os.ReadFile(filepath.Join(dir, "voice.wav"))
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(string(wav), "RIFF"))
	run("transcribe", "--input", "voice.wav", "--format", "text", "--no-speakers", "--no-timestamps", "--out", "transcript.txt")
	transcript, err := os.ReadFile(filepath.Join(dir, "transcript.txt"))
	require.NoError(t, err)
	require.Equal(t, "hello", strings.TrimSpace(string(transcript)))
	run("music", "test clip", "--out", "test.mp3")
	run("video", "test video", "--poll-interval", "20ms", "--out", "test.mp4")
	for _, filename := range []string{"test.mp3", "test.mp4"} {
		media, err := os.ReadFile(filepath.Join(dir, filename))
		require.NoError(t, err)
		require.Equal(t, "fixture", string(media))
	}
	out := request("POST", "/v1beta/interactions", key, `{"model":"gemini-4-neon","input":"return a file"}`, 200)
	uri := gjson.Get(out, "output_video.uri").String()
	require.NotContains(t, uri, "upclip")
	require.Equal(t, "example clip", request("GET", uri, key, "", 200))
	request("GET", uri, "second-key", "", 404)
	env := run("environments", "create", "--mode", "self_hosted", "--jq", ".id")
	require.True(t, strings.HasPrefix(env, "env_"), env)
	require.NotContains(t, run("environments", "list", "-o", "json"), "env_test_key")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("example file"), 0600))
	require.Contains(t, run("environments", "files", "upload", env, "notes.txt", "--path", "test/测试 数据.txt"), "测试 数据.txt")
	run("environments", "files", "download", env, "test/测试 数据.txt", "--out", "restored.txt")
	content, err := os.ReadFile(filepath.Join(dir, "restored.txt"))
	require.NoError(t, err)
	require.Equal(t, "example file", string(content))
	job := request("POST", "/v1beta/interactions", key, fmt.Sprintf(`{"agent":"research-assistant","environment":{"environment_id":%q},"background":true,"input":"hello"}`, env), 200)
	jobID := gjson.Get(job, "id").String()
	lease := request("POST", "/v1beta/environments:leaseInteractions", key, fmt.Sprintf(`{"environment_id":%q,"max_new_interactions":1}`, env), 200)
	require.Equal(t, jobID, gjson.Get(lease, "leases.0.interaction_id").String())
	require.Equal(t, env, gjson.Get(lease, "leases.0.environment_id").String())
	require.NoError(t, outbound.Configure([]string{upstream.Listener.Addr().String()}))
	defer func() { require.NoError(t, outbound.Configure(nil)) }()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, server.URL+"/v1beta/interactions:streamForEnvironmentRuntime", &websocket.DialOptions{HTTPHeader: http.Header{"X-Goog-Api-Key": {key}, "X-Goog-Lease-Token": {"local_lease"}, "X-Goog-Environment-Key": {"env_test_key"}}})
	require.NoError(t, err)
	defer func() { _ = ws.CloseNow() }()
	require.NoError(t, ws.Write(ctx, websocket.MessageText, fmt.Appendf(nil, `{"event_type":"interaction.connect","id":%q}`, jobID)))
	_, update, err := ws.Read(ctx)
	require.NoError(t, err)
	require.Equal(t, jobID, gjson.GetBytes(update, "interaction_id").String())
	require.NoError(t, ws.Close(websocket.StatusNormalClosure, ""))
	request("DELETE", "/v1beta/interactions/"+jobID, key, "", 200)
	require.Equal(t, 1, usage.interactionCount(jobID))
	request("GET", "/v1beta/interactions/"+jobID, key, "", 404)
	_, err = db.Exec("UPDATE gemini_api_resources SET next_poll_at = NOW() - interval '1 second'")
	require.NoError(t, err)
	records, err := repo.PendingInteractions(t.Context(), 10)
	require.NoError(t, err)
	require.Empty(t, records)

	newBackgroundID := func() string {
		t.Helper()
		response := request("POST", "/v1beta/interactions", key, `{"model":"gemini-4-neon","background":true,"input":"background"}`, 200)
		id := gjson.Get(response, "id").String()
		require.NotEmpty(t, id)
		return id
	}
	cancelID := newBackgroundID()
	cancelled := run("agent", "cancel", "--id", cancelID, "-o", "json")
	require.Equal(t, "cancelled", gjson.Get(cancelled, "status").String())
	require.Equal(t, cancelID, gjson.Get(cancelled, "id").String())
	require.Equal(t, 1, usage.interactionCount(cancelID))

	dedicated.Store(true)
	request("GET", "/v1beta/triggers", "second-key", "", 403)
	hook := run("webhooks", "create", "--uri", "https://example.test/webhook", "--subscribed-events", `["interaction.completed"]`, "--jq", ".id")
	require.True(t, strings.HasPrefix(hook, "whk_"), hook)
	hooks := run("webhooks", "list", "-o", "json")
	require.Contains(t, hooks, hook)
	require.NotContains(t, hooks, "private-hook-secret")
	triggerID := run("triggers", "list", "--jq", ".triggers[0].id")
	require.True(t, strings.HasPrefix(triggerID, "trg_"), triggerID)
	execution := run("triggers", "run", triggerID, "-o", "json")
	require.Equal(t, triggerID, gjson.Get(execution, "trigger_id").String())
	triggerJobID := gjson.Get(execution, "interaction_id").String()
	require.NotEqual(t, "v1_up_trigger", triggerJobID)
	run("agent", "delete-interaction", triggerJobID)
	require.Equal(t, 1, usage.interactionCount(triggerJobID))

	// The worker must settle a job even if the client exits immediately after submission.
	pendingID := newBackgroundID()
	require.Zero(t, usage.interactionCount(pendingID))
	_, err = db.Exec("UPDATE gemini_api_resources SET next_poll_at = NOW() - interval '1 second' WHERE public_id = $1", pendingID)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		var billed bool
		err := db.QueryRow("SELECT usage_billed FROM gemini_api_resources WHERE public_id = $1", pendingID).Scan(&billed)
		return err == nil && billed
	}, 25*time.Second, 150*time.Millisecond)
	require.Equal(t, 1, usage.interactionCount(pendingID))
	request("GET", "/v1beta/interactions/"+pendingID, key, "", 200)
	require.Equal(t, 1, usage.interactionCount(pendingID))
}
