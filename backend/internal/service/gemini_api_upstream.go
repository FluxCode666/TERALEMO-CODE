package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/geminicli"
	"github.com/gin-gonic/gin"
)

// IsGeminiAIStudioAccount 判断 Gemini 分组内的账号是否可直接访问 AI Studio 端点
// （generativelanguage.googleapis.com / 兼容中转），从而支持 Interactions、Decisions、Files 及各资源 API。
//
// 支持的账号类型：
//   - API Key 账号（配置了非空 api_key）
//   - AI Studio OAuth 账号（无 project_id，或显式标记 oauth_type == "ai_studio"）
//
// 排除的账号类型：
//   - Code Assist OAuth（仅支持 cloudcode-pa.googleapis.com/v1internal）
//   - Vertex Service Account / Vertex API Key（Vertex 协议不含 AI Studio Interactions / Files 等端点）
//   - 非 Gemini 平台账号（如 Antigravity）
func IsGeminiAIStudioAccount(account *Account) bool {
	if account == nil || account.Platform != PlatformGemini {
		return false
	}
	switch account.Type {
	case AccountTypeAPIKey:
		return strings.TrimSpace(account.GetCredential("api_key")) != ""
	case AccountTypeOAuth:
		kind := account.GeminiOAuthType()
		return kind == "" || strings.EqualFold(kind, "ai_studio")
	default:
		return false
	}
}

type geminiProjectKeyContext struct{}

// WithGeminiProjectKey makes dedicated AI Studio projects exclusive across gateway schedulers.
func WithGeminiProjectKey(ctx context.Context, keyID int64) context.Context {
	return context.WithValue(ctx, geminiProjectKeyContext{}, keyID)
}

const geminiProjectOwnerCredential = "gemini_project_owner_key_id"

// Only a missing field denotes a shared project. An invalid owner must never
// turn a dedicated project into a shared one, including on cached accounts.
func geminiProjectOwnerID(credentials map[string]any) (int64, error) {
	value, present := credentials[geminiProjectOwnerCredential]
	if !present {
		return 0, nil
	}
	invalid := func() (int64, error) {
		return 0, infraerrors.BadRequest("INVALID_GEMINI_PROJECT_OWNER", "gemini_project_owner_key_id must be a positive integer ID")
	}
	if number, ok := value.(float64); ok && (number > 1<<53-1 || float64(int64(number)) != number) {
		return invalid()
	}
	account := Account{Credentials: credentials}
	raw := account.GetCredential(geminiProjectOwnerCredential)
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != raw {
		return invalid()
	}
	return id, nil
}

func (a *Account) AllowsGeminiProjectKey(keyID int64, requireDedicated bool) bool {
	owner, err := geminiProjectOwnerID(a.Credentials)
	if err != nil {
		return false
	}
	if owner == 0 {
		return !requireDedicated
	}
	return owner == keyID
}

func geminiProjectAllowsKey(ctx context.Context, account *Account) bool {
	if account.Platform != PlatformGemini {
		return true
	}
	keyID, _ := ctx.Value(geminiProjectKeyContext{}).(int64)
	return account.AllowsGeminiProjectKey(keyID, false)
}

// GeminiAIStudioExclusions 返回在 Gemini 分组内需要排除的非 AI Studio 账号集合。
// boundAccountID > 0 时只保留该绑定账号，其余全部排除。
func (s *GatewayService) GeminiAIStudioExclusions(ctx context.Context, groupID *int64, boundAccountID int64) (map[int64]struct{}, error) {
	accounts, _, err := s.listSchedulableAccounts(ctx, groupID, PlatformGemini, false)
	if err != nil {
		return nil, err
	}
	excluded := make(map[int64]struct{}, len(accounts))
	for i := range accounts {
		account := &accounts[i]
		keep := IsGeminiAIStudioAccount(account)
		if boundAccountID > 0 {
			keep = keep && account.ID == boundAccountID
		}
		if !keep {
			excluded[account.ID] = struct{}{}
		}
	}
	return excluded, nil
}

// BuildGeminiAIStudioPathURL 校验并拼接 AI Studio 上游路径（支持 /v1beta/... 与 /upload/v1beta/...）。
// 对每个路径片段执行闭集允许清单校验，允许 Google REST 标准 `:action` 尾缀（如 :register / :download / :ping / :rotateSigningSecret）。
func BuildGeminiAIStudioPathURL(baseURL, apiPath string, query url.Values) (string, error) {
	trimmedBase := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if trimmedBase == "" {
		return "", errors.New("gemini base url is required")
	}
	cleanPath := apiPath
	if !strings.HasPrefix(cleanPath, "/v1beta/") && !strings.HasPrefix(cleanPath, "/upload/v1beta/") &&
		!strings.HasPrefix(cleanPath, "/download/v1beta/files/") && !strings.HasPrefix(cleanPath, "/download/v1beta/generatedFiles/") {
		return "", errors.New("invalid gemini ai studio path prefix")
	}
	segments := strings.Split(strings.TrimPrefix(cleanPath, "/"), "/")
	if len(segments) > 21 {
		return "", errors.New("gemini ai studio path has too many segments")
	}
	// Only the file portion may contain spaces and non-ASCII characters.
	env := 1
	if segments[0] == "upload" {
		env++
	}
	fileStart := env + 3
	if len(segments) > fileStart && segments[env] == "environments" && segments[env+2] == "files" {
		if !IsSafeGeminiRelativeFilePath(strings.Join(segments[fileStart:], "/")) || segments[fileStart] == "" {
			return "", errors.New("invalid environment file path")
		}
		for i := fileStart; i < len(segments); i++ {
			segments[i] = url.PathEscape(segments[i])
		}
		cleanPath = "/" + strings.Join(segments, "/")
		segments = segments[:fileStart]
	}
	for i, seg := range segments {
		if i == 3 && len(segments) == 4 && segments[1] == "agents" && segments[2] == "templates" {
			if name, version, ok := strings.Cut(seg, "@"); ok && isSafeUpstreamPathSegment(name) && isSafeUpstreamPathSegment(version) {
				continue
			}
		}
		if !isSafeGeminiAIStudioSegment(seg, i == len(segments)-1) {
			return "", errors.New("invalid segment in gemini ai studio path")
		}
	}
	fullURL := trimmedBase + cleanPath
	if len(query) > 0 {
		fullURL += "?" + query.Encode()
	}
	return fullURL, nil
}

// isSafeGeminiAIStudioSegment 校验路径片段。尾段允许一个 Google custom method 后缀（如 files:register、id:ping）。
func isSafeGeminiAIStudioSegment(segment string, allowActionSuffix bool) bool {
	if allowActionSuffix {
		if left, right, hasColon := strings.Cut(segment, ":"); hasColon {
			return isSafeUpstreamPathSegment(left) && isSafeUpstreamPathSegment(right)
		}
	}
	return isSafeUpstreamPathSegment(segment)
}

// IsSafeGeminiRelativeFilePath 校验环境文件路径（如 "results.csv" 或 "dir/sub/file.txt"）。
// 禁止空段、`.`、`..`、反斜杠与控制字符。
func IsSafeGeminiRelativeFilePath(raw string) bool {
	p := strings.TrimPrefix(raw, "/")
	if p == "" || len(p) > 512 || strings.Contains(p, "\\") {
		return false
	}
	parts := strings.Split(p, "/")
	if len(parts) > 16 {
		return false
	}
	for _, part := range parts {
		if len(part) > 255 || strings.Trim(strings.TrimSpace(part), ".") == "" || !utf8.ValidString(part) {
			return false
		}
		for _, char := range part {
			if !unicode.IsLetter(char) && !unicode.IsDigit(char) && !unicode.IsMark(char) && !strings.ContainsRune(" ._-()", char) {
				return false
			}
		}
	}
	return true
}

// ApplyGeminiAIStudioAuth 向发往 AI Studio 上游的请求注入账号认证头（x-goog-api-key 或 Bearer token）。
func (s *GeminiMessagesCompatService) ApplyGeminiAIStudioAuth(ctx context.Context, req *http.Request, account *Account) error {
	if account == nil {
		return errors.New("account is nil")
	}
	switch account.Type {
	case AccountTypeAPIKey:
		apiKey := strings.TrimSpace(account.GetCredential("api_key"))
		if apiKey == "" {
			return errors.New("gemini api_key not configured")
		}
		req.Header.Set("x-goog-api-key", apiKey)
		return nil
	case AccountTypeOAuth:
		if !IsGeminiAIStudioAccount(account) {
			return errors.New("oauth account is not an ai studio account")
		}
		if s.tokenProvider == nil {
			return errors.New("gemini token provider not configured")
		}
		accessToken, err := s.tokenProvider.GetAccessToken(ctx, account)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+accessToken)
		return nil
	default:
		return fmt.Errorf("account type %s does not support gemini ai studio api", account.Type)
	}
}

// ResolveGeminiAIStudioBaseURL 返回校验后的账号 AI Studio 上游根地址。
func (s *GeminiMessagesCompatService) ResolveGeminiAIStudioBaseURL(account *Account) (string, error) {
	if account == nil {
		return "", errors.New("account is nil")
	}
	baseURL := account.GetGeminiBaseURL(geminicli.AIStudioBaseURL)
	return s.validateUpstreamBaseURL(baseURL)
}

// DoGeminiAIStudioHTTP 向 AI Studio 账号发起原始 HTTP 请求并返回未关闭的 *http.Response（调用方负责 Close）。
func (s *GeminiMessagesCompatService) DoGeminiAIStudioHTTP(
	ctx context.Context,
	account *Account,
	method string,
	apiPath string,
	query url.Values,
	headers http.Header,
	body io.Reader,
	contentLength int64,
) (*http.Response, error) {
	if s.httpUpstream == nil {
		return nil, errors.New("gemini upstream client not configured")
	}
	baseURL, err := s.ResolveGeminiAIStudioBaseURL(account)
	if err != nil {
		return nil, err
	}
	fullURL, err := BuildGeminiAIStudioPathURL(baseURL, apiPath, query)
	if err != nil {
		return nil, err
	}
	return s.DoGeminiAIStudioAbsoluteURL(ctx, account, method, fullURL, headers, body, contentLength)
}

// DoGeminiAIStudioAbsoluteURL 向已校验的绝对 URL（如上游 resumable upload session URL）发起请求。
func (s *GeminiMessagesCompatService) DoGeminiAIStudioAbsoluteURL(
	ctx context.Context,
	account *Account,
	method string,
	targetURL string,
	headers http.Header,
	body io.Reader,
	contentLength int64,
) (*http.Response, error) {
	if s.httpUpstream == nil {
		return nil, errors.New("gemini upstream client not configured")
	}
	normalizedTarget, err := s.validateUpstreamBaseURL(targetURL)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, normalizedTarget, body)
	if err != nil {
		return nil, err
	}
	if contentLength >= 0 {
		req.ContentLength = contentLength
	}
	for k, vv := range headers {
		if isBlockedUpstreamClientHeader(k) {
			continue
		}
		for _, v := range vv {
			req.Header.Add(k, v)
		}
	}
	if err := s.ApplyGeminiAIStudioAuth(ctx, req, account); err != nil {
		return nil, err
	}
	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	return s.httpUpstream.Do(req, proxyURL, account.ID, account.Concurrency)
}

func isBlockedUpstreamClientHeader(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "authorization", "x-goog-api-key", "x-api-key", "x-goog-user-project",
		"host", "connection", "transfer-encoding", "keep-alive",
		"proxy-authenticate", "proxy-authorization", "te", "trailers", "upgrade",
		"cookie", "x-forwarded-for", "x-forwarded-host", "x-forwarded-proto", "x-real-ip":
		return true
	default:
		return false
	}
}

// ForwardGeminiAIStudioClientHeaders 提取允许透传到 AI Studio 上游的客户端头（如 Api-Revision、Content-Type、Accept、X-Goog-Upload-*）。
func ForwardGeminiAIStudioClientHeaders(src http.Header) http.Header {
	out := make(http.Header)
	if src == nil {
		return out
	}
	for k, vv := range src {
		lk := strings.ToLower(strings.TrimSpace(k))
		if lk == "api-revision" || lk == "content-type" || lk == "accept" || lk == "range" ||
			lk == "x-goog-upload-protocol" || lk == "x-goog-upload-command" || lk == "x-goog-upload-offset" ||
			lk == "x-goog-upload-header-content-length" || lk == "x-goog-upload-header-content-type" {
			for _, v := range vv {
				out.Add(k, v)
			}
		}
	}
	return out
}

// ValidateGeminiUpstreamUploadURL 校验上游返回的 X-Goog-Upload-Url，防止被恶意外链引导发送凭据与文件字节。
// 必须与账号配置的上游地址同源（scheme + host），或者是 HTTPS 的 *.googleapis.com。
func (s *GeminiMessagesCompatService) ValidateGeminiUpstreamUploadURL(account *Account, rawUploadURL string) (string, error) {
	trimmed := strings.TrimSpace(rawUploadURL)
	if trimmed == "" {
		return "", errors.New("upstream returned empty X-Goog-Upload-Url")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || !parsed.IsAbs() || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" {
		return "", errors.New("upstream returned invalid X-Goog-Upload-Url")
	}
	baseURL, err := s.ResolveGeminiAIStudioBaseURL(account)
	if err != nil {
		return "", err
	}
	baseParsed, err := url.Parse(baseURL)
	if err != nil {
		return "", err
	}
	sameOrigin := strings.EqualFold(parsed.Scheme, baseParsed.Scheme) && strings.EqualFold(parsed.Host, baseParsed.Host)
	googleHost := strings.ToLower(parsed.Hostname())
	isGoogleHTTPS := strings.EqualFold(parsed.Scheme, "https") &&
		(googleHost == "googleapis.com" || strings.HasSuffix(googleHost, ".googleapis.com"))
	if !sameOrigin && !isGoogleHTTPS {
		return "", errors.New("upstream X-Goog-Upload-Url host is not allowed")
	}
	return s.validateUpstreamBaseURL(trimmed)
}

func validGeminiHost(host string) bool {
	u, err := url.Parse("https://" + host)
	return err == nil && u.Hostname() != "" && u.User == nil && u.Host == host
}

// ResolveGatewayPublicOrigin 从客户端请求推导网关对外 origin（scheme://host），
// 用于改写 X-Goog-Upload-Url 与文件下载 URI，确保 gemini-api CLI 识别为同源并携带 API Key。
func ResolveGatewayPublicOrigin(c *gin.Context) string {
	if c == nil || c.Request == nil {
		return ""
	}
	host := strings.TrimSpace(c.GetHeader("X-Forwarded-Host"))
	if idx := strings.Index(host, ","); idx >= 0 {
		host = strings.TrimSpace(host[:idx])
	}
	if host == "" {
		host = strings.TrimSpace(c.Request.Host)
	}
	if !validGeminiHost(host) {
		host = c.Request.Host
		if !validGeminiHost(host) {
			return ""
		}
	}
	scheme := strings.TrimSpace(c.GetHeader("X-Forwarded-Proto"))
	if idx := strings.Index(scheme, ","); idx >= 0 {
		scheme = strings.TrimSpace(scheme[:idx])
	}
	if scheme == "" {
		if c.Request.TLS != nil {
			scheme = "https"
		} else {
			scheme = "http"
		}
	}
	scheme = strings.ToLower(scheme)
	if scheme != "http" && scheme != "https" {
		scheme = "https"
	}
	return scheme + "://" + host
}
