package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

type geminiAPIResourceSQLExecutor interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

type geminiAPIResourceRepository struct {
	sql geminiAPIResourceSQLExecutor
}

func NewGeminiAPIResourceRepository(db *sql.DB) service.GeminiAPIResourceRepository {
	return &geminiAPIResourceRepository{sql: db}
}

const geminiAPIResourceColumns = `id, resource_type, public_id, user_id, api_key_id, group_id, account_id, upstream_id,
 upstream_uri, model, upstream_model, display_name, mime_type, size_bytes, channel_usage, metadata, usage_billed,
 expire_time, created_at, updated_at`

func (r *geminiAPIResourceRepository) Create(ctx context.Context, record *service.GeminiAPIResource) error {
	channelUsage, err := json.Marshal(record.ChannelUsage)
	if err != nil {
		return err
	}
	metadata, err := marshalGeminiAPIResourceMetadata(record.Metadata)
	if err != nil {
		return err
	}
	row := r.sql.QueryRowContext(ctx, `
INSERT INTO gemini_api_resources (resource_type, public_id, user_id, api_key_id, group_id, account_id, upstream_id,
 upstream_uri, model, upstream_model, display_name, mime_type, size_bytes, channel_usage, metadata, usage_billed, expire_time, next_poll_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17,
        CASE WHEN $1::varchar = 'interaction' AND NOT $16::boolean THEN NOW() + INTERVAL '30 seconds' END)
RETURNING id, created_at, updated_at`,
		record.ResourceType, record.PublicID, record.UserID, record.APIKeyID, record.GroupID, record.AccountID,
		record.UpstreamID, record.UpstreamURI, record.Model, record.UpstreamModel, record.DisplayName, record.MimeType,
		record.SizeBytes, channelUsage, metadata, record.UsageBilled, geminiAPIResourceExpireTime(record.ExpireTime))
	if err := row.Scan(&record.ID, &record.CreatedAt, &record.UpdatedAt); err != nil {
		return translatePersistenceError(err, nil, service.ErrGeminiAPIResourceExists)
	}
	return nil
}

func (r *geminiAPIResourceRepository) GetForOwner(ctx context.Context, apiKeyID int64, resourceType, publicID string) (*service.GeminiAPIResource, error) {
	record, err := scanGeminiAPIResource(r.sql.QueryRowContext(ctx, `SELECT `+geminiAPIResourceColumns+`
 FROM gemini_api_resources
 WHERE resource_type = $1 AND api_key_id = $2 AND public_id = $3 AND deleted_at IS NULL`, resourceType, apiKeyID, publicID))
	if err != nil {
		return nil, translatePersistenceError(err, service.ErrGeminiAPIResourceNotFound, nil)
	}
	return record, nil
}

func (r *geminiAPIResourceRepository) GetByUpstream(ctx context.Context, apiKeyID, accountID int64, resourceType, upstreamID string) (*service.GeminiAPIResource, error) {
	record, err := scanGeminiAPIResource(r.sql.QueryRowContext(ctx, `SELECT `+geminiAPIResourceColumns+`
 FROM gemini_api_resources
 WHERE resource_type = $1 AND account_id = $2 AND upstream_id = $3 AND api_key_id = $4 AND deleted_at IS NULL`,
		resourceType, accountID, upstreamID, apiKeyID))
	if err != nil {
		return nil, translatePersistenceError(err, service.ErrGeminiAPIResourceNotFound, nil)
	}
	return record, nil
}

func (r *geminiAPIResourceRepository) SetRuntimeTokenHash(ctx context.Context, id int64, tokenHash string) error {
	result, err := r.sql.ExecContext(ctx, `UPDATE gemini_api_resources SET runtime_token_hash = $2, updated_at = NOW()
 WHERE id = $1 AND deleted_at IS NULL`, id, tokenHash)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return service.ErrGeminiAPIResourceNotFound
	}
	return nil
}

func (r *geminiAPIResourceRepository) GetByRuntimeTokenHash(ctx context.Context, apiKeyID int64, resourceType, tokenHash string) (*service.GeminiAPIResource, error) {
	record, err := scanGeminiAPIResource(r.sql.QueryRowContext(ctx, `SELECT `+geminiAPIResourceColumns+`
 FROM gemini_api_resources
 WHERE api_key_id = $1 AND resource_type = $2 AND runtime_token_hash = $3 AND deleted_at IS NULL`,
		apiKeyID, resourceType, tokenHash))
	if err != nil {
		return nil, translatePersistenceError(err, service.ErrGeminiAPIResourceNotFound, nil)
	}
	return record, nil
}

func (r *geminiAPIResourceRepository) ListForOwner(ctx context.Context, apiKeyID, groupID int64, resourceType string, activeAt time.Time, beforeID int64, limit int) ([]*service.GeminiAPIResource, error) {
	if limit <= 0 {
		limit = service.GeminiAPIResourceListDefaultPageSize
	}
	rows, err := r.sql.QueryContext(ctx, `SELECT `+geminiAPIResourceColumns+`
 FROM gemini_api_resources
 WHERE api_key_id = $1 AND group_id = $2 AND resource_type = $3 AND deleted_at IS NULL
 AND (expire_time IS NULL OR expire_time > $4) AND ($5 <= 0 OR id < $5)
 ORDER BY id DESC
 LIMIT $6`, apiKeyID, groupID, resourceType, activeAt, beforeID, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*service.GeminiAPIResource
	for rows.Next() {
		record, err := scanGeminiAPIResource(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, record)
	}
	return out, rows.Err()
}

func (r *geminiAPIResourceRepository) UpdateMetadata(ctx context.Context, id int64, displayName string, metadata map[string]any) error {
	raw, err := marshalGeminiAPIResourceMetadata(metadata)
	if err != nil {
		return err
	}
	result, err := r.sql.ExecContext(ctx, `UPDATE gemini_api_resources
 SET display_name = $2, metadata = $3, updated_at = NOW()
 WHERE id = $1 AND deleted_at IS NULL`, id, displayName, raw)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return service.ErrGeminiAPIResourceNotFound
	}
	return nil
}

func (r *geminiAPIResourceRepository) ClaimInteractionBilling(ctx context.Context, id int64) (bool, error) {
	// 不过滤 deleted_at：删除交互不免除其用量的计费。
	result, err := r.sql.ExecContext(ctx, `UPDATE gemini_api_resources
 SET billing_claimed_at = NOW(), updated_at = NOW()
 WHERE id = $1 AND usage_billed = FALSE
 AND (billing_claimed_at IS NULL OR billing_claimed_at < NOW() - INTERVAL '2 minutes')`, id)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return affected > 0, nil
}

func (r *geminiAPIResourceRepository) FinishInteractionBilling(ctx context.Context, id int64, billed bool) error {
	_, err := r.sql.ExecContext(ctx, `UPDATE gemini_api_resources
 SET usage_billed = $2, billing_claimed_at = NULL, updated_at = NOW(),
 next_poll_at = CASE WHEN $2 THEN NULL ELSE next_poll_at END
 WHERE id = $1 AND NOT usage_billed`, id, billed)
	return err
}

// 用一次 UPDATE 领取到期的任务，多副本网关互不阻塞。老任务降低轮询频率。
func (r *geminiAPIResourceRepository) PendingInteractions(ctx context.Context, limit int) ([]*service.GeminiAPIResource, error) {
	rows, err := r.sql.QueryContext(ctx, `UPDATE gemini_api_resources
 SET next_poll_at = NOW() + CASE WHEN created_at < NOW() - INTERVAL '15 minutes' THEN INTERVAL '5 minutes' ELSE INTERVAL '1 minute' END
 WHERE id IN (SELECT id FROM gemini_api_resources
   WHERE resource_type = 'interaction' AND NOT usage_billed AND next_poll_at <= NOW()
     AND (expire_time IS NULL OR expire_time > NOW()) AND deleted_at IS NULL
     AND (billing_claimed_at IS NULL OR billing_claimed_at < NOW() - INTERVAL '2 minutes')
   ORDER BY next_poll_at LIMIT $1 FOR UPDATE SKIP LOCKED)
 RETURNING `+geminiAPIResourceColumns, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var records []*service.GeminiAPIResource
	for rows.Next() {
		record, err := scanGeminiAPIResource(rows)
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	return records, rows.Err()
}

func (r *geminiAPIResourceRepository) SoftDelete(ctx context.Context, id int64) error {
	_, err := r.sql.ExecContext(ctx, `UPDATE gemini_api_resources
 SET deleted_at = NOW(), updated_at = NOW()
 WHERE id = $1 AND deleted_at IS NULL`, id)
	return err
}

// Deleting an agent template removes all immutable versions on that account.
func (r *geminiAPIResourceRepository) DeleteTemplateVersions(ctx context.Context, record *service.GeminiAPIResource) error {
	_, err := r.sql.ExecContext(ctx, `UPDATE gemini_api_resources
 SET deleted_at = NOW(), updated_at = NOW()
 WHERE resource_type = 'agent_template' AND api_key_id = $1 AND group_id = $2 AND account_id = $3
 AND split_part(upstream_id, '@', 1) = split_part($4, '@', 1) AND deleted_at IS NULL`,
		record.APIKeyID, record.GroupID, record.AccountID, record.UpstreamID)
	return err
}

func (r *geminiAPIResourceRepository) CreateUploadSession(ctx context.Context, session *service.GeminiUploadSession) error {
	return r.sql.QueryRowContext(ctx, `
INSERT INTO gemini_upload_sessions (session_token, resource_type, user_id, api_key_id, group_id, account_id,
 upstream_upload_url, environment_public_id, file_path, mime_type, display_name, expire_time)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
RETURNING created_at`,
		session.SessionToken, session.ResourceType, session.UserID, session.APIKeyID, session.GroupID, session.AccountID,
		session.UpstreamUploadURL, session.EnvironmentPublicID, session.FilePath, session.MimeType, session.DisplayName,
		session.ExpireTime).Scan(&session.CreatedAt)
}

func (r *geminiAPIResourceRepository) GetUploadSession(ctx context.Context, apiKeyID int64, sessionToken string) (*service.GeminiUploadSession, error) {
	var session service.GeminiUploadSession
	err := r.sql.QueryRowContext(ctx, `SELECT session_token, resource_type, user_id, api_key_id, group_id, account_id,
 upstream_upload_url, environment_public_id, file_path, mime_type, display_name, expire_time, created_at
 FROM gemini_upload_sessions
 WHERE session_token = $1 AND api_key_id = $2 AND expire_time > NOW()`, sessionToken, apiKeyID).Scan(
		&session.SessionToken,
		&session.ResourceType,
		&session.UserID,
		&session.APIKeyID,
		&session.GroupID,
		&session.AccountID,
		&session.UpstreamUploadURL,
		&session.EnvironmentPublicID,
		&session.FilePath,
		&session.MimeType,
		&session.DisplayName,
		&session.ExpireTime,
		&session.CreatedAt,
	)
	if err != nil {
		return nil, translatePersistenceError(err, service.ErrGeminiUploadSessionNotFound, nil)
	}
	return &session, nil
}

func (r *geminiAPIResourceRepository) DeleteUploadSession(ctx context.Context, sessionToken string) error {
	_, err := r.sql.ExecContext(ctx, `DELETE FROM gemini_upload_sessions WHERE session_token = $1`, sessionToken)
	return err
}

func (r *geminiAPIResourceRepository) PruneExpiredUploadSessions(ctx context.Context, before time.Time) (int64, error) {
	result, err := r.sql.ExecContext(ctx, `DELETE FROM gemini_upload_sessions WHERE expire_time <= $1`, before)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// marshalGeminiAPIResourceMetadata 把 nil 编码为 {}，与列默认值一致。
func marshalGeminiAPIResourceMetadata(metadata map[string]any) ([]byte, error) {
	if metadata == nil {
		return []byte(`{}`), nil
	}
	return json.Marshal(metadata)
}

func geminiAPIResourceExpireTime(expireTime *time.Time) sql.NullTime {
	if expireTime == nil {
		return sql.NullTime{}
	}
	return sql.NullTime{Time: *expireTime, Valid: true}
}

type geminiAPIResourceScanner interface {
	Scan(dest ...any) error
}

func scanGeminiAPIResource(row geminiAPIResourceScanner) (*service.GeminiAPIResource, error) {
	var record service.GeminiAPIResource
	var channelUsage, metadata []byte
	var expireTime sql.NullTime
	if err := row.Scan(
		&record.ID,
		&record.ResourceType,
		&record.PublicID,
		&record.UserID,
		&record.APIKeyID,
		&record.GroupID,
		&record.AccountID,
		&record.UpstreamID,
		&record.UpstreamURI,
		&record.Model,
		&record.UpstreamModel,
		&record.DisplayName,
		&record.MimeType,
		&record.SizeBytes,
		&channelUsage,
		&metadata,
		&record.UsageBilled,
		&expireTime,
		&record.CreatedAt,
		&record.UpdatedAt,
	); err != nil {
		return nil, err
	}
	if len(channelUsage) > 0 {
		if err := json.Unmarshal(channelUsage, &record.ChannelUsage); err != nil {
			return nil, err
		}
	}
	if len(metadata) > 0 {
		if err := json.Unmarshal(metadata, &record.Metadata); err != nil {
			return nil, err
		}
	}
	if expireTime.Valid {
		record.ExpireTime = &expireTime.Time
	}
	return &record, nil
}
