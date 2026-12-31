package service

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"go.uber.org/zap"
)

const (
	// GeminiAPIResourceListMaxPageSize 限制网关自管资源的单页最大返回条数。
	GeminiAPIResourceListMaxPageSize = 200

	// GeminiUploadSessionDefaultTTL 是断点续传上传会话在网关侧的有效期。
	GeminiUploadSessionDefaultTTL = 6 * time.Hour

	geminiUploadSessionPruneInterval = 30 * time.Minute
	geminiUploadSessionPruneTimeout  = 15 * time.Second
)

// GeminiAPIResourceService 管理 gemini-api CLI（Interactions / Files / Voices / Agents / Environments /
// Credentials / Triggers / Webhooks）的网关资源绑定与断点续传会话。
//
// 所有资源按 API Key + Group 隔离；引用资源的请求必须路由到记录上的 AccountID。
type GeminiAPIResourceService struct {
	repo   GeminiAPIResourceRepository
	compat *GeminiMessagesCompatService
	now    func() time.Time

	startOnce     sync.Once
	stopOnce      sync.Once
	cancel        context.CancelFunc
	workerContext context.Context
	wg            sync.WaitGroup
	gateway       *GatewayService
	keys          *APIKeyService
}

// NewGeminiAPIResourceService 创建 GeminiAPIResourceService。
func NewGeminiAPIResourceService(repo GeminiAPIResourceRepository, compat *GeminiMessagesCompatService) *GeminiAPIResourceService {
	ctx, cancel := context.WithCancel(context.Background())
	return &GeminiAPIResourceService{
		repo:          repo,
		compat:        compat,
		now:           time.Now,
		workerContext: ctx, cancel: cancel,
	}
}

// Start 启动上传会话清理和交互计费补偿。
func (s *GeminiAPIResourceService) Start() {
	if s == nil || s.repo == nil {
		return
	}
	s.startOnce.Do(func() {
		s.wg.Add(1)
		go s.runMaintenance()
	})
}

// Stop 停止后台任务并等待退出。
func (s *GeminiAPIResourceService) Stop() {
	if s == nil {
		return
	}
	s.stopOnce.Do(func() {
		if s.cancel != nil {
			s.cancel()
		}
		s.wg.Wait()
	})
}

func (s *GeminiAPIResourceService) runMaintenance() {
	defer s.wg.Done()
	defer func() {
		if recovered := recover(); recovered != nil {
			logger.L().Error("gemini.api_resource.maintenance_panic", zap.Any("panic", recovered))
		}
	}()
	billing := time.NewTicker(15 * time.Second)
	defer billing.Stop()
	ticker := time.NewTicker(geminiUploadSessionPruneInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.workerContext.Done():
			return
		case <-billing.C:
			s.pollInteractions(s.workerContext)
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(s.workerContext, geminiUploadSessionPruneTimeout)
			n, err := s.repo.PruneExpiredUploadSessions(ctx, s.Now())
			cancel()
			if err != nil {
				logger.L().Warn("gemini.api_resource.prune_upload_sessions_failed", zap.Error(err))
			} else if n > 0 {
				logger.L().Debug("gemini.api_resource.pruned_upload_sessions", zap.Int64("count", n))
			}
		}
	}
}

// Now 返回当前时间（便于单元测试注入时钟）。
func (s *GeminiAPIResourceService) Now() time.Time {
	if s == nil || s.now == nil {
		return time.Now()
	}
	return s.now()
}

// IsExpired 报告资源记录在当前时刻是否已过期。
func (s *GeminiAPIResourceService) IsExpired(record *GeminiAPIResource) bool {
	if record == nil || record.ExpireTime == nil {
		return false
	}
	return !record.ExpireTime.After(s.Now())
}

// Save 创建资源绑定；若 PublicID 为空自动生成。
func (s *GeminiAPIResourceService) Save(ctx context.Context, record *GeminiAPIResource) error {
	if s == nil || s.repo == nil {
		return errors.New("gemini api resource repository not configured")
	}
	if record == nil {
		return errors.New("gemini api resource record is nil")
	}
	if strings.TrimSpace(record.PublicID) == "" {
		id, err := NewGeminiAPIResourcePublicID(record.ResourceType)
		if err != nil {
			return err
		}
		record.PublicID = id
	}
	return s.repo.Create(ctx, record)
}

// EnsureUpstreamBinding 返回指定上游资源在该 API Key + Account 下的网关绑定；
// 若尚未登记则创建一条新的公开 ID 绑定（如服务端自动创建的文件或环境）。
func (s *GeminiAPIResourceService) EnsureUpstreamBinding(
	ctx context.Context,
	resourceType string,
	userID, apiKeyID, groupID, accountID int64,
	upstreamID, upstreamURI string,
	expireTime *time.Time,
) (*GeminiAPIResource, error) {
	if s == nil || s.repo == nil {
		return nil, errors.New("gemini api resource repository not configured")
	}
	upstreamID = strings.TrimSpace(upstreamID)
	if upstreamID == "" {
		return nil, errors.New("upstream id is required")
	}
	existing, err := s.repo.GetByUpstream(ctx, apiKeyID, accountID, resourceType, upstreamID)
	if err == nil {
		if existing.GroupID != groupID || existing.UserID != userID {
			return nil, ErrGeminiAPIResourceNotFound
		}
		if !s.IsExpired(existing) {
			return existing, nil
		}
		// 已过期记录软删后再重建绑定。
		if err := s.repo.SoftDelete(ctx, existing.ID); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, ErrGeminiAPIResourceNotFound) {
		return nil, err
	}

	publicID, err := NewGeminiAPIResourcePublicID(resourceType)
	if err != nil {
		return nil, err
	}
	record := &GeminiAPIResource{
		ResourceType: resourceType,
		PublicID:     publicID,
		UserID:       userID,
		APIKeyID:     apiKeyID,
		GroupID:      groupID,
		AccountID:    accountID,
		UpstreamID:   upstreamID,
		UpstreamURI:  strings.TrimSpace(upstreamURI),
		ExpireTime:   expireTime,
	}
	if err := s.repo.Create(ctx, record); err != nil {
		if errors.Is(err, ErrGeminiAPIResourceExists) {
			// 并发请求刚写完同一条绑定时回查。
			if again, lookupErr := s.ResolveByUpstream(ctx, apiKeyID, accountID, resourceType, upstreamID); lookupErr == nil && again.GroupID == groupID && again.UserID == userID {
				return again, nil
			}
		}
		return nil, err
	}
	return record, nil
}

// Resolve 校验资源归属（API Key、分组与有效期），不匹配或过期均返回 ErrGeminiAPIResourceNotFound。
func (s *GeminiAPIResourceService) Resolve(
	ctx context.Context,
	apiKeyID int64,
	groupID *int64,
	resourceType string,
	rawID string,
) (*GeminiAPIResource, error) {
	if s == nil || s.repo == nil || groupID == nil {
		return nil, ErrGeminiAPIResourceNotFound
	}
	publicID, ok := normalizeGeminiAPIResourcePublicID(resourceType, rawID)
	if !ok {
		return nil, ErrGeminiAPIResourceNotFound
	}
	if resourceType == GeminiResourceTypeAgentTemplate && (!strings.Contains(publicID, "@") || strings.HasSuffix(publicID, "@latest")) {
		name := strings.TrimSuffix(publicID, "@latest")
		var cursor int64
		for {
			rows, err := s.List(ctx, apiKeyID, *groupID, resourceType, cursor, GeminiAPIResourceListMaxPageSize)
			if err != nil {
				return nil, err
			}
			for _, row := range rows {
				if row.PublicID == name || strings.HasPrefix(row.PublicID, name+"@") {
					return row, nil
				}
				cursor = row.ID
			}
			if len(rows) < GeminiAPIResourceListMaxPageSize {
				return nil, ErrGeminiAPIResourceNotFound
			}
		}
	}
	record, err := s.repo.GetForOwner(ctx, apiKeyID, resourceType, publicID)
	if err != nil {
		return nil, err
	}
	if record.GroupID != *groupID {
		return nil, ErrGeminiAPIResourceNotFound
	}
	if s.IsExpired(record) {
		return nil, ErrGeminiAPIResourceNotFound
	}
	return record, nil
}

// ResolveByUpstream 按 Key 与上游账号查询有效的本地绑定。
func (s *GeminiAPIResourceService) ResolveByUpstream(
	ctx context.Context,
	apiKeyID, accountID int64,
	resourceType, upstreamID string,
) (*GeminiAPIResource, error) {
	if s == nil || s.repo == nil {
		return nil, ErrGeminiAPIResourceNotFound
	}
	record, err := s.repo.GetByUpstream(ctx, apiKeyID, accountID, resourceType, strings.TrimSpace(upstreamID))
	if err != nil {
		return nil, err
	}
	if s.IsExpired(record) {
		return nil, ErrGeminiAPIResourceNotFound
	}
	return record, nil
}

// BindRuntimeToken stores only a fingerprint. The client supplies the original
// environment key or lease token on every request that requires it upstream.
func (s *GeminiAPIResourceService) BindRuntimeToken(ctx context.Context, record *GeminiAPIResource, token string) error {
	if record == nil || record.ID == 0 || token == "" || (record.ResourceType != GeminiResourceTypeEnvironment && record.ResourceType != GeminiResourceTypeInteraction) {
		return ErrGeminiAPIResourceNotFound
	}
	return s.repo.SetRuntimeTokenHash(ctx, record.ID, HashUsageRequestPayload([]byte(token)))
}

func (s *GeminiAPIResourceService) ResolveRuntimeToken(ctx context.Context, key *APIKey, kind, token string) (*GeminiAPIResource, error) {
	if key == nil || key.GroupID == nil || token == "" {
		return nil, ErrGeminiAPIResourceNotFound
	}
	record, err := s.repo.GetByRuntimeTokenHash(ctx, key.ID, kind, HashUsageRequestPayload([]byte(token)))
	if err != nil {
		return nil, err
	}
	if record.UserID != key.UserID || record.GroupID != *key.GroupID || s.IsExpired(record) {
		return nil, ErrGeminiAPIResourceNotFound
	}
	return record, nil
}

// List 返回当前 API Key 在当前分组下指定类型的有效资源列表。
func (s *GeminiAPIResourceService) List(
	ctx context.Context,
	apiKeyID, groupID int64,
	resourceType string,
	beforeID int64,
	limit int,
) ([]*GeminiAPIResource, error) {
	if s == nil || s.repo == nil {
		return nil, nil
	}
	return s.repo.ListForOwner(ctx, apiKeyID, groupID, resourceType, s.Now(), beforeID, limit)
}

// UpdateMetadata 更新本地记录的显示名与元数据。
func (s *GeminiAPIResourceService) UpdateMetadata(ctx context.Context, id int64, displayName string, metadata map[string]any) error {
	if s == nil || s.repo == nil {
		return nil
	}
	return s.repo.UpdateMetadata(ctx, id, displayName, metadata)
}

// ClaimInteractionBilling 原子认领一次交互的计费权，防止同步/SSE/轮询重复扣费。
func (s *GeminiAPIResourceService) ClaimInteractionBilling(ctx context.Context, id int64) (bool, error) {
	if s == nil || s.repo == nil || id <= 0 {
		return false, nil
	}
	return s.repo.ClaimInteractionBilling(ctx, id)
}

// Forget 软删除本地资源绑定。
func (s *GeminiAPIResourceService) Forget(ctx context.Context, record *GeminiAPIResource) error {
	if s == nil || s.repo == nil || record == nil {
		return nil
	}
	if record.ResourceType == GeminiResourceTypeAgentTemplate {
		return s.repo.DeleteTemplateVersions(ctx, record)
	}
	return s.repo.SoftDelete(ctx, record.ID)
}

// CreateUploadSession 持久化一条断点续传会话，返回带生成的 SessionToken 的会话对象。
func (s *GeminiAPIResourceService) CreateUploadSession(ctx context.Context, session *GeminiUploadSession) error {
	if s == nil || s.repo == nil {
		return errors.New("gemini api resource repository not configured")
	}
	if session == nil {
		return errors.New("upload session is nil")
	}
	if strings.TrimSpace(session.SessionToken) == "" {
		token, err := NewGeminiUploadSessionToken()
		if err != nil {
			return err
		}
		session.SessionToken = token
	}
	if session.ExpireTime.IsZero() {
		session.ExpireTime = s.Now().Add(GeminiUploadSessionDefaultTTL)
	}
	return s.repo.CreateUploadSession(ctx, session)
}

// ResolveUploadSession 按 API Key + token 校验断点续传会话归属、类型与分组。
func (s *GeminiAPIResourceService) ResolveUploadSession(
	ctx context.Context,
	apiKeyID int64,
	groupID *int64,
	resourceType string,
	sessionToken string,
) (*GeminiUploadSession, error) {
	if s == nil || s.repo == nil || groupID == nil {
		return nil, ErrGeminiUploadSessionNotFound
	}
	token := strings.TrimSpace(sessionToken)
	if !IsValidGeminiResourceID(token) {
		return nil, ErrGeminiUploadSessionNotFound
	}
	session, err := s.repo.GetUploadSession(ctx, apiKeyID, token)
	if err != nil {
		return nil, err
	}
	if session.GroupID != *groupID {
		return nil, ErrGeminiUploadSessionNotFound
	}
	if resourceType != "" && session.ResourceType != resourceType {
		return nil, ErrGeminiUploadSessionNotFound
	}
	if !session.ExpireTime.After(s.Now()) {
		return nil, ErrGeminiUploadSessionNotFound
	}
	return session, nil
}

// DeleteUploadSession 删除已完结或取消的上传会话。
func (s *GeminiAPIResourceService) DeleteUploadSession(ctx context.Context, sessionToken string) error {
	if s == nil || s.repo == nil || strings.TrimSpace(sessionToken) == "" {
		return nil
	}
	return s.repo.DeleteUploadSession(ctx, sessionToken)
}

// settlementAccount 只查询已有交互用量，账号暂停调度后仍需要结算。
func (s *GeminiAPIResourceService) settlementAccount(ctx context.Context, accountID int64) (*Account, error) {
	if s == nil || s.compat == nil || s.compat.accountRepo == nil || accountID <= 0 {
		return nil, nil
	}
	account, err := s.compat.accountRepo.GetByID(ctx, accountID)
	if err != nil {
		if errors.Is(err, ErrAccountNotFound) {
			return nil, nil
		}
		return nil, err
	}
	if account == nil || !IsGeminiAIStudioAccount(account) {
		return nil, nil
	}
	return account, nil
}

// normalizeGeminiAPIResourcePublicID 根据资源类型清洗并校验客户端传入的公开 ID。
func normalizeGeminiAPIResourcePublicID(resourceType, raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	switch resourceType {
	case GeminiResourceTypeFile:
		return NormalizeGeminiFileID(trimmed)
	case GeminiResourceTypeGeneratedFile:
		trimmed = strings.TrimPrefix(trimmed, "generatedFiles/")
	case GeminiResourceTypeVoice:
		return NormalizeGeminiVoiceID(trimmed)
	case GeminiResourceTypeAgent:
		trimmed = strings.TrimPrefix(trimmed, "agents/")
	case GeminiResourceTypeAgentTemplate:
		trimmed = strings.TrimPrefix(trimmed, "agentTemplates/")
		trimmed = strings.TrimPrefix(trimmed, "templates/")
		if name, version, ok := strings.Cut(trimmed, "@"); ok {
			return trimmed, len(trimmed) <= 128 && isSafeUpstreamPathSegment(name) && isSafeUpstreamPathSegment(version)
		}
	case GeminiResourceTypeEnvironment:
		trimmed = strings.TrimPrefix(trimmed, "environments/")
	case GeminiResourceTypeCredential:
		trimmed = strings.TrimPrefix(trimmed, "credentials/")
	case GeminiResourceTypeTrigger:
		trimmed = strings.TrimPrefix(trimmed, "triggers/")
	case GeminiResourceTypeWebhook:
		trimmed = strings.TrimPrefix(trimmed, "webhooks/")
	case GeminiResourceTypeInteraction:
		trimmed = strings.TrimPrefix(trimmed, "interactions/")
	}
	if !IsValidGeminiResourceID(trimmed) {
		return "", false
	}
	return trimmed, true
}

// EncodeGeminiAPIResourcePageToken 将数据库游标 ID 编码为不透明分页令牌。
func EncodeGeminiAPIResourcePageToken(id int64) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(id, 10)))
}

// DecodeGeminiAPIResourcePageToken 解码分页令牌。
func DecodeGeminiAPIResourcePageToken(raw string) (int64, bool) {
	decoded, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(raw))
	if err != nil {
		return 0, false
	}
	id, err := strconv.ParseInt(string(decoded), 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// ParseGeminiAPIResourcePageParams 解析 list 接口的 pageSize / page_size 与 pageToken / page_token。
func ParseGeminiAPIResourcePageParams(rawSize, rawToken string) (pageSize int, beforeID int64, err error) {
	pageSize = GeminiAPIResourceListDefaultPageSize
	if s := strings.TrimSpace(rawSize); s != "" {
		n, parseErr := strconv.Atoi(s)
		if parseErr != nil || n < 0 {
			return 0, 0, fmt.Errorf("pageSize must be a non-negative integer")
		}
		if n > 0 {
			pageSize = min(n, GeminiAPIResourceListMaxPageSize)
		}
	}
	if tok := strings.TrimSpace(rawToken); tok != "" {
		id, ok := DecodeGeminiAPIResourcePageToken(tok)
		if !ok {
			return 0, 0, fmt.Errorf("invalid pageToken")
		}
		beforeID = id
	}
	return pageSize, beforeID, nil
}
