package service

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// gemini_api_resources.resource_type 与 gemini_upload_sessions.resource_type 的取值。
const (
	GeminiResourceTypeInteraction   = "interaction"
	GeminiResourceTypeFile          = "file"
	GeminiResourceTypeGeneratedFile = "generated_file"
	GeminiResourceTypeVoice         = "voice"
	GeminiResourceTypeAgent         = "agent"
	GeminiResourceTypeAgentTemplate = "agent_template"
	GeminiResourceTypeEnvironment   = "environment"
	GeminiResourceTypeCredential    = "credential"
	GeminiResourceTypeTrigger       = "trigger"
	GeminiResourceTypeWebhook       = "webhook"

	GeminiUploadSessionTypeFile            = "file"
	GeminiUploadSessionTypeEnvironmentFile = "environment_file"
)

const (
	// GeminiAPIResourceListDefaultPageSize 是 ListForOwner 未指定 limit 时的条数。
	GeminiAPIResourceListDefaultPageSize = 50

	geminiFileNamePrefix  = "files/"
	geminiVoiceNamePrefix = "voices/"

	// 随机字节数取 5 的倍数，base32 编码后无填充：20 → 32 位，15 → 24 位，25 → 40 位。
	geminiResourceLongIDBytes     = 20
	geminiResourceShortIDBytes    = 15
	geminiUploadSessionTokenBytes = 25
)

var (
	ErrGeminiAPIResourceNotFound   = infraerrors.New(http.StatusNotFound, "GEMINI_API_RESOURCE_NOT_FOUND", "gemini api resource not found")
	ErrGeminiAPIResourceExists     = infraerrors.New(http.StatusConflict, "GEMINI_API_RESOURCE_EXISTS", "gemini api resource already exists")
	ErrGeminiUploadSessionNotFound = infraerrors.New(http.StatusNotFound, "GEMINI_UPLOAD_SESSION_NOT_FOUND", "gemini upload session not found")

	// geminiFileIDPattern 与 gemini-api CLI 对 files/{id} 的校验一致：至多 40 位，不含下划线。
	geminiFileIDPattern     = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$`)
	geminiVoiceIDPattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	geminiResourceIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
)

// GeminiAPIResource 是网关对外暴露的 Gemini 资源与上游资源、账号、归属的绑定。
type GeminiAPIResource struct {
	ID           int64
	ResourceType string
	// PublicID 是客户端可见的资源 ID，不含 files/、voices/ 等集合前缀。
	PublicID string
	UserID   int64
	APIKeyID int64
	GroupID  int64
	// AccountID 是持有上游资源的账号；引用资源的请求只能发往该账号。
	AccountID     int64
	UpstreamID    string
	UpstreamURI   string
	Model         string
	UpstreamModel string
	DisplayName   string
	MimeType      string
	SizeBytes     int64
	// ChannelUsage 是创建时的渠道计费口径，异步完成的交互按同一口径计费。
	ChannelUsage ChannelUsageFields
	Metadata     map[string]any
	// UsageBilled 表示该交互的用量已完成计费，见 ClaimInteractionBilling。
	UsageBilled bool
	// ExpireTime 为 nil 表示资源不过期。
	ExpireTime *time.Time
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// GeminiUploadSession 是断点续传会话：客户端只持有 SessionToken，上游上传地址不出网关。
type GeminiUploadSession struct {
	SessionToken      string
	ResourceType      string
	UserID            int64
	APIKeyID          int64
	GroupID           int64
	AccountID         int64
	UpstreamUploadURL string
	// EnvironmentPublicID 与 FilePath 只用于 environment_file 会话。
	EnvironmentPublicID string
	FilePath            string
	MimeType            string
	DisplayName         string
	ExpireTime          time.Time
	CreatedAt           time.Time
}

// GeminiAPIResourceRepository 持久化 Gemini 资源绑定与上传会话。资源的读取都过滤已软删除的记录。
type GeminiAPIResourceRepository interface {
	// Create 写入记录并回填 ID、CreatedAt、UpdatedAt；ID 或上游资源已被绑定时返回 ErrGeminiAPIResourceExists。
	Create(ctx context.Context, record *GeminiAPIResource) error
	// GetForOwner 与 GetByUpstream 不判断是否过期，找不到时返回 ErrGeminiAPIResourceNotFound。
	GetForOwner(ctx context.Context, apiKeyID int64, resourceType, publicID string) (*GeminiAPIResource, error)
	GetByUpstream(ctx context.Context, apiKeyID, accountID int64, resourceType, upstreamID string) (*GeminiAPIResource, error)
	SetRuntimeTokenHash(ctx context.Context, id int64, tokenHash string) error
	GetByRuntimeTokenHash(ctx context.Context, apiKeyID int64, resourceType, tokenHash string) (*GeminiAPIResource, error)
	// ListForOwner 按 id 倒序返回分组内在 activeAt 时未过期的记录；beforeID>0 时只返回 id 更小的记录。
	ListForOwner(ctx context.Context, apiKeyID, groupID int64, resourceType string, activeAt time.Time, beforeID int64, limit int) ([]*GeminiAPIResource, error)
	// UpdateMetadata 整体覆盖显示名与元数据；记录不存在或已删除时返回 ErrGeminiAPIResourceNotFound。
	UpdateMetadata(ctx context.Context, id int64, displayName string, metadata map[string]any) error
	// ClaimInteractionBilling 持有短期计费租约，成功落账后再标记完成。
	// 已软删除的记录同样可以认领：删除交互不免除其用量的计费。
	ClaimInteractionBilling(ctx context.Context, id int64) (bool, error)
	FinishInteractionBilling(ctx context.Context, id int64, billed bool) error
	PendingInteractions(ctx context.Context, limit int) ([]*GeminiAPIResource, error)
	SoftDelete(ctx context.Context, id int64) error
	DeleteTemplateVersions(ctx context.Context, record *GeminiAPIResource) error

	CreateUploadSession(ctx context.Context, session *GeminiUploadSession) error
	// GetUploadSession 返回 API Key 名下未过期的会话，否则返回 ErrGeminiUploadSessionNotFound。
	GetUploadSession(ctx context.Context, apiKeyID int64, sessionToken string) (*GeminiUploadSession, error)
	DeleteUploadSession(ctx context.Context, sessionToken string) error
	// PruneExpiredUploadSessions 删除 before 时已过期的会话，返回删除条数。
	PruneExpiredUploadSessions(ctx context.Context, before time.Time) (int64, error)
}

// NewGeminiAPIResourcePublicID 生成 resourceType 对应格式的资源 ID；类型未知时返回错误。
func NewGeminiAPIResourcePublicID(resourceType string) (string, error) {
	switch resourceType {
	case GeminiResourceTypeFile, GeminiResourceTypeGeneratedFile:
		// 文件 ID 不能带下划线前缀，见 geminiFileIDPattern。
		return newGeminiRandomID("", geminiResourceLongIDBytes)
	case GeminiResourceTypeInteraction:
		return newGeminiRandomID("v1_", geminiResourceLongIDBytes)
	case GeminiResourceTypeVoice:
		return newGeminiRandomID("voice_", geminiResourceShortIDBytes)
	case GeminiResourceTypeAgent:
		return newGeminiRandomID("agt_", geminiResourceShortIDBytes)
	case GeminiResourceTypeAgentTemplate:
		return newGeminiRandomID("tpl_", geminiResourceShortIDBytes)
	case GeminiResourceTypeEnvironment:
		return newGeminiRandomID("env_", geminiResourceShortIDBytes)
	case GeminiResourceTypeCredential:
		return newGeminiRandomID("cred_", geminiResourceShortIDBytes)
	case GeminiResourceTypeTrigger:
		return newGeminiRandomID("trg_", geminiResourceShortIDBytes)
	case GeminiResourceTypeWebhook:
		return newGeminiRandomID("whk_", geminiResourceShortIDBytes)
	default:
		return "", fmt.Errorf("unknown gemini resource type %q", resourceType)
	}
}

// NewGeminiUploadSessionToken 生成 40 位小写字母数字的上传会话令牌。
func NewGeminiUploadSessionToken() (string, error) {
	return newGeminiRandomID("", geminiUploadSessionTokenBytes)
}

func newGeminiRandomID(prefix string, size int) (string, error) {
	b := make([]byte, size)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return prefix + strings.ToLower(geminiCachedContentPublicIDEncoding.EncodeToString(b)), nil
}

// NormalizeGeminiFileID 从 "files/{id}" 或裸 id 中解析文件 ID。
func NormalizeGeminiFileID(raw string) (bareID string, ok bool) {
	return normalizeGeminiResourceName(raw, geminiFileNamePrefix, geminiFileIDPattern)
}

// NormalizeGeminiVoiceID 从 "voices/{id}" 或裸 id 中解析声音 ID。
func NormalizeGeminiVoiceID(raw string) (bareID string, ok bool) {
	return normalizeGeminiResourceName(raw, geminiVoiceNamePrefix, geminiVoiceIDPattern)
}

func normalizeGeminiResourceName(raw, prefix string, pattern *regexp.Regexp) (string, bool) {
	id := strings.TrimPrefix(strings.TrimSpace(raw), prefix)
	if !pattern.MatchString(id) {
		return "", false
	}
	return id, true
}

// IsValidGeminiResourceID 判断 id 能否作为单个路径片段使用：1–128 位字母、数字、点、下划线或连字符，且不是 . 或 ..。
func IsValidGeminiResourceID(id string) bool {
	return id != "." && id != ".." && geminiResourceIDPattern.MatchString(id)
}

const GeminiInteractionUsageRequestIDPrefix = "ginter:"

// GeminiInteractionUsageRequestID 返回交互用量在 usage_logs.request_id 中的固定值（"ginter:{id}"）。
// 一次交互只计费一次；网关生成的交互 ID 为 35 位，合计 42 位，不超过该列的 64 字符。
func GeminiInteractionUsageRequestID(publicID string) string {
	return GeminiInteractionUsageRequestIDPrefix + publicID
}
