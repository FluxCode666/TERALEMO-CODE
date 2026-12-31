//go:build unit

package service

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
)

type stubGeminiAPIResourceRepo struct {
	GeminiAPIResourceRepository
	mu       sync.Mutex
	nextID   int64
	records  map[int64]*GeminiAPIResource
	sessions map[string]*GeminiUploadSession
	claimed  map[int64]bool
}

func newStubGeminiAPIResourceRepo() *stubGeminiAPIResourceRepo {
	return &stubGeminiAPIResourceRepo{
		nextID:   1,
		claimed:  make(map[int64]bool),
		records:  make(map[int64]*GeminiAPIResource),
		sessions: make(map[string]*GeminiUploadSession),
	}
}

func (r *stubGeminiAPIResourceRepo) Create(_ context.Context, record *GeminiAPIResource) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, existing := range r.records {
		if existing.ResourceType == record.ResourceType && existing.PublicID == record.PublicID {
			return ErrGeminiAPIResourceExists
		}
		if existing.ResourceType == record.ResourceType && existing.AccountID == record.AccountID && existing.UpstreamID == record.UpstreamID {
			return ErrGeminiAPIResourceExists
		}
	}
	cp := *record
	cp.ID = r.nextID
	r.nextID++
	cp.CreatedAt = time.Now().UTC()
	cp.UpdatedAt = cp.CreatedAt
	r.records[cp.ID] = &cp
	record.ID = cp.ID
	record.CreatedAt = cp.CreatedAt
	record.UpdatedAt = cp.UpdatedAt
	return nil
}

func (r *stubGeminiAPIResourceRepo) GetForOwner(_ context.Context, apiKeyID int64, resourceType, publicID string) (*GeminiAPIResource, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, rec := range r.records {
		if rec.APIKeyID == apiKeyID && rec.ResourceType == resourceType && rec.PublicID == publicID {
			cp := *rec
			return &cp, nil
		}
	}
	return nil, ErrGeminiAPIResourceNotFound
}

func (r *stubGeminiAPIResourceRepo) GetByUpstream(_ context.Context, apiKeyID, accountID int64, resourceType, upstreamID string) (*GeminiAPIResource, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, rec := range r.records {
		if rec.APIKeyID == apiKeyID && rec.AccountID == accountID && rec.ResourceType == resourceType && rec.UpstreamID == upstreamID {
			cp := *rec
			return &cp, nil
		}
	}
	return nil, ErrGeminiAPIResourceNotFound
}

func (r *stubGeminiAPIResourceRepo) ListForOwner(_ context.Context, apiKeyID, groupID int64, resourceType string, activeAt time.Time, beforeID int64, limit int) ([]*GeminiAPIResource, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []*GeminiAPIResource
	for id := r.nextID - 1; id >= 1; id-- {
		rec, ok := r.records[id]
		if !ok {
			continue
		}
		if rec.APIKeyID != apiKeyID || rec.GroupID != groupID || rec.ResourceType != resourceType {
			continue
		}
		if rec.ExpireTime != nil && !rec.ExpireTime.After(activeAt) {
			continue
		}
		if beforeID > 0 && rec.ID >= beforeID {
			continue
		}
		cp := *rec
		out = append(out, &cp)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (r *stubGeminiAPIResourceRepo) UpdateMetadata(_ context.Context, id int64, displayName string, metadata map[string]any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.records[id]
	if !ok {
		return ErrGeminiAPIResourceNotFound
	}
	rec.DisplayName = displayName
	rec.Metadata = metadata
	return nil
}

func (r *stubGeminiAPIResourceRepo) ClaimInteractionBilling(_ context.Context, id int64) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.records[id]
	if !ok || rec.UsageBilled || r.claimed[id] {
		return false, nil
	}
	r.claimed[id] = true
	return true, nil
}

func (r *stubGeminiAPIResourceRepo) FinishInteractionBilling(_ context.Context, id int64, billed bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.claimed, id)
	if rec := r.records[id]; rec != nil && billed {
		rec.UsageBilled = true
	}
	return nil
}

func (r *stubGeminiAPIResourceRepo) SoftDelete(_ context.Context, id int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.records, id)
	return nil
}

func (r *stubGeminiAPIResourceRepo) CreateUploadSession(_ context.Context, session *GeminiUploadSession) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := *session
	cp.CreatedAt = time.Now().UTC()
	r.sessions[cp.SessionToken] = &cp
	session.CreatedAt = cp.CreatedAt
	return nil
}

func (r *stubGeminiAPIResourceRepo) GetUploadSession(_ context.Context, apiKeyID int64, sessionToken string) (*GeminiUploadSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[sessionToken]
	if !ok || s.APIKeyID != apiKeyID {
		return nil, ErrGeminiUploadSessionNotFound
	}
	cp := *s
	return &cp, nil
}

func (r *stubGeminiAPIResourceRepo) DeleteUploadSession(_ context.Context, sessionToken string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.sessions, sessionToken)
	return nil
}

func (r *stubGeminiAPIResourceRepo) PruneExpiredUploadSessions(_ context.Context, before time.Time) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var n int64
	for tok, s := range r.sessions {
		if !s.ExpireTime.After(before) {
			delete(r.sessions, tok)
			n++
		}
	}
	return n, nil
}

func TestGeminiAPIResourceService_LifecycleAndIsolation(t *testing.T) {
	repo := newStubGeminiAPIResourceRepo()
	svc := NewGeminiAPIResourceService(repo, nil)
	now := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return now }

	gid := int64(3)
	otherGid := int64(9)
	exp := now.Add(time.Hour)
	rec := &GeminiAPIResource{
		ResourceType: GeminiResourceTypeFile,
		UserID:       1,
		APIKeyID:     2,
		GroupID:      gid,
		AccountID:    4,
		UpstreamID:   "upfile1",
		UpstreamURI:  "https://generativelanguage.googleapis.com/v1beta/files/upfile1",
		ExpireTime:   &exp,
	}
	require.NoError(t, svc.Save(context.Background(), rec))
	require.NotEmpty(t, rec.PublicID)

	// 归属与前缀解析
	got, err := svc.Resolve(context.Background(), 2, &gid, GeminiResourceTypeFile, "files/"+rec.PublicID)
	require.NoError(t, err)
	require.Equal(t, rec.UpstreamID, got.UpstreamID)

	// 跨 Key 与跨 Group 拒绝
	_, err = svc.Resolve(context.Background(), 99, &gid, GeminiResourceTypeFile, rec.PublicID)
	require.ErrorIs(t, err, ErrGeminiAPIResourceNotFound)
	_, err = svc.Resolve(context.Background(), 2, &otherGid, GeminiResourceTypeFile, rec.PublicID)
	require.ErrorIs(t, err, ErrGeminiAPIResourceNotFound)

	// EnsureUpstreamBinding 复用未过期记录
	same, err := svc.EnsureUpstreamBinding(context.Background(), GeminiResourceTypeFile, 1, 2, gid, 4, "upfile1", rec.UpstreamURI, &exp)
	require.NoError(t, err)
	require.Equal(t, rec.PublicID, same.PublicID)

	// 过期后 Resolve 返回 NotFound
	svc.now = func() time.Time { return now.Add(2 * time.Hour) }
	_, err = svc.Resolve(context.Background(), 2, &gid, GeminiResourceTypeFile, rec.PublicID)
	require.ErrorIs(t, err, ErrGeminiAPIResourceNotFound)

	// EnsureUpstreamBinding 对已过期记录自动重建
	newExp := now.Add(4 * time.Hour)
	rebuilt, err := svc.EnsureUpstreamBinding(context.Background(), GeminiResourceTypeFile, 1, 2, gid, 4, "upfile1", rec.UpstreamURI, &newExp)
	require.NoError(t, err)
	require.NotEqual(t, rec.PublicID, rebuilt.PublicID)
}

func TestGeminiAPIResourceService_UploadSessionAndPaging(t *testing.T) {
	repo := newStubGeminiAPIResourceRepo()
	svc := NewGeminiAPIResourceService(repo, nil)
	now := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return now }

	gid := int64(3)
	session := &GeminiUploadSession{
		ResourceType:      GeminiUploadSessionTypeFile,
		UserID:            1,
		APIKeyID:          2,
		GroupID:           gid,
		AccountID:         4,
		UpstreamUploadURL: "https://generativelanguage.googleapis.com/upload/v1beta/files?upload_id=abc",
	}
	require.NoError(t, svc.CreateUploadSession(context.Background(), session))
	require.Len(t, session.SessionToken, 40)

	got, err := svc.ResolveUploadSession(context.Background(), 2, &gid, GeminiUploadSessionTypeFile, session.SessionToken)
	require.NoError(t, err)
	require.Equal(t, session.UpstreamUploadURL, got.UpstreamUploadURL)

	// 类型不匹配拒绝
	_, err = svc.ResolveUploadSession(context.Background(), 2, &gid, GeminiUploadSessionTypeEnvironmentFile, session.SessionToken)
	require.ErrorIs(t, err, ErrGeminiUploadSessionNotFound)

	// 分页编解码
	tok := EncodeGeminiAPIResourcePageToken(42)
	pageSize, beforeID, err := ParseGeminiAPIResourcePageParams("500", tok)
	require.NoError(t, err)
	require.Equal(t, GeminiAPIResourceListMaxPageSize, pageSize)
	require.Equal(t, int64(42), beforeID)

	_, _, err = ParseGeminiAPIResourcePageParams("-1", "")
	require.Error(t, err)
	_, _, err = ParseGeminiAPIResourcePageParams("10", "!!!bad!!!")
	require.Error(t, err)
}

func TestGeminiInteractionBillingDurableIDAndPrice(t *testing.T) {
	ctx := context.WithValue(t.Context(), ctxkey.ClientRequestID, "shared-client-id")
	gateway, logs := newGeminiCacheBillingGatewayForTest(t)
	repo := newStubGeminiAPIResourceRepo()
	resources := NewGeminiAPIResourceService(repo, nil)
	defer resources.Stop()
	groupID := int64(33)
	key := &APIKey{ID: 821, GroupID: &groupID, User: &User{ID: 621}, Group: &Group{ID: groupID, Platform: PlatformGemini, RateMultiplier: 2, Hydrated: true}}
	rec := &GeminiAPIResource{ResourceType: GeminiResourceTypeInteraction, UserID: key.User.ID, APIKeyID: key.ID, AccountID: 713, GroupID: groupID, UpstreamID: "upstream", Model: "gemini-2.5-pro", UpstreamModel: "gemini-3.8-flash"}
	rec.Metadata = map[string]any{"thinking_level": "medium"}
	require.NoError(t, resources.Save(ctx, rec))
	usage := ExtractGeminiInteractionUsage([]byte(`{"usage":{"total_input_tokens":1000,"total_output_tokens":100,"total_thought_tokens":50}}`))
	for range 2 {
		input := &RecordUsageInput{Result: &ForwardResult{}, User: key.User, APIKey: key, Account: &Account{ID: rec.AccountID, Platform: PlatformGemini}}
		require.NoError(t, resources.RecordGeminiInteractionUsage(ctx, gateway, rec, usage, input))
	}
	require.Equal(t, 1, logs.calls)
	require.Equal(t, GeminiInteractionUsageRequestID(rec.PublicID), logs.lastLog.RequestID)
	require.Equal(t, "medium", optionalStringValue(logs.lastLog.ReasoningEffort))
	require.InDelta(t, (1000*0.00000125+150*0.00001)*2, logs.lastLog.ActualCost, 1e-12)
}
