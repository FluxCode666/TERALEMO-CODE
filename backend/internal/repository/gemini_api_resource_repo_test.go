//go:build unit

package repository

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func newGeminiAPIResourceMock(t *testing.T) (service.GeminiAPIResourceRepository, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, mock.ExpectationsWereMet())
		_ = db.Close()
	})
	return NewGeminiAPIResourceRepository(db), mock
}

func geminiAPIResourceRows() *sqlmock.Rows {
	columns := strings.Split(geminiAPIResourceColumns, ",")
	for i := range columns {
		columns[i] = strings.TrimSpace(columns[i])
	}
	return sqlmock.NewRows(columns)
}

func geminiAPIResourceFixture(now time.Time) *service.GeminiAPIResource {
	expire := now.Add(48 * time.Hour)
	return &service.GeminiAPIResource{
		ResourceType: service.GeminiResourceTypeFile, PublicID: "file1", UserID: 1, APIKeyID: 2, GroupID: 3, AccountID: 4,
		UpstreamID: "files/up1", UpstreamURI: "https://generativelanguage.googleapis.com/v1beta/files/up1",
		Model: "gemini-pro", UpstreamModel: "gemini-3.8-flash", DisplayName: "report", MimeType: "application/pdf", SizeBytes: 99,
		ChannelUsage: service.ChannelUsageFields{ChannelID: 7, OriginalModel: "gemini-pro", BillingModelSource: "requested"},
		Metadata:     map[string]any{"state": "ACTIVE"},
		ExpireTime:   &expire,
	}
}

const (
	geminiAPIResourceChannelUsageJSON = `{"ChannelID":7,"OriginalModel":"gemini-pro","ChannelMappedModel":"","BillingModelSource":"requested","ModelMappingChain":""}`
	geminiAPIResourceMetadataJSON     = `{"state":"ACTIVE"}`
)

func addGeminiAPIResourceRow(rows *sqlmock.Rows, id int64, record *service.GeminiAPIResource, expire any, now time.Time) *sqlmock.Rows {
	return rows.AddRow(id, record.ResourceType, record.PublicID, record.UserID, record.APIKeyID, record.GroupID, record.AccountID,
		record.UpstreamID, record.UpstreamURI, record.Model, record.UpstreamModel, record.DisplayName, record.MimeType, record.SizeBytes,
		[]byte(geminiAPIResourceChannelUsageJSON), []byte(geminiAPIResourceMetadataJSON), true, expire, now, now)
}

func TestGeminiAPIResourceRepository_Create(t *testing.T) {
	now := time.Now().UTC()

	t.Run("persists every field", func(t *testing.T) {
		repo, mock := newGeminiAPIResourceMock(t)
		record := geminiAPIResourceFixture(now)
		mock.ExpectQuery(`INSERT INTO gemini_api_resources`).
			WithArgs("file", "file1", int64(1), int64(2), int64(3), int64(4), "files/up1", record.UpstreamURI, "gemini-pro",
				"gemini-3.8-flash", "report", "application/pdf", int64(99), []byte(geminiAPIResourceChannelUsageJSON),
				[]byte(geminiAPIResourceMetadataJSON), false, *record.ExpireTime).
			WillReturnRows(sqlmock.NewRows([]string{"id", "created_at", "updated_at"}).AddRow(int64(11), now, now))

		require.NoError(t, repo.Create(context.Background(), record))
		require.Equal(t, int64(11), record.ID)
		require.Equal(t, now, record.CreatedAt)
		require.Equal(t, now, record.UpdatedAt)
	})

	t.Run("nil expire time and metadata", func(t *testing.T) {
		repo, mock := newGeminiAPIResourceMock(t)
		record := geminiAPIResourceFixture(now)
		record.ExpireTime, record.Metadata = nil, nil
		mock.ExpectQuery(`INSERT INTO gemini_api_resources`).
			WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(),
				sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(),
				sqlmock.AnyArg(), sqlmock.AnyArg(), []byte(`{}`), false, nil).
			WillReturnRows(sqlmock.NewRows([]string{"id", "created_at", "updated_at"}).AddRow(int64(12), now, now))

		require.NoError(t, repo.Create(context.Background(), record))
	})

	t.Run("unique violation", func(t *testing.T) {
		repo, mock := newGeminiAPIResourceMock(t)
		mock.ExpectQuery(`INSERT INTO gemini_api_resources`).WillReturnError(&pq.Error{Code: "23505"})

		require.ErrorIs(t, repo.Create(context.Background(), geminiAPIResourceFixture(now)), service.ErrGeminiAPIResourceExists)
	})
}

func TestGeminiAPIResourceRepository_GetForOwner(t *testing.T) {
	now := time.Now().UTC()
	query := `FROM gemini_api_resources\s+WHERE resource_type = \$1 AND api_key_id = \$2 AND public_id = \$3 AND deleted_at IS NULL`

	t.Run("found", func(t *testing.T) {
		repo, mock := newGeminiAPIResourceMock(t)
		want := geminiAPIResourceFixture(now)
		mock.ExpectQuery(query).WithArgs("file", int64(2), "file1").
			WillReturnRows(addGeminiAPIResourceRow(geminiAPIResourceRows(), 11, want, *want.ExpireTime, now))

		got, err := repo.GetForOwner(context.Background(), 2, service.GeminiResourceTypeFile, "file1")
		require.NoError(t, err)
		want.ID, want.UsageBilled, want.CreatedAt, want.UpdatedAt = 11, true, now, now
		require.Equal(t, want, got)
	})

	t.Run("null expire time", func(t *testing.T) {
		repo, mock := newGeminiAPIResourceMock(t)
		mock.ExpectQuery(query).WillReturnRows(addGeminiAPIResourceRow(geminiAPIResourceRows(), 11, geminiAPIResourceFixture(now), nil, now))

		got, err := repo.GetForOwner(context.Background(), 2, service.GeminiResourceTypeFile, "file1")
		require.NoError(t, err)
		require.Nil(t, got.ExpireTime)
	})

	t.Run("not found", func(t *testing.T) {
		repo, mock := newGeminiAPIResourceMock(t)
		mock.ExpectQuery(query).WillReturnError(sql.ErrNoRows)

		_, err := repo.GetForOwner(context.Background(), 2, service.GeminiResourceTypeFile, "missing")
		require.ErrorIs(t, err, service.ErrGeminiAPIResourceNotFound)
	})
}

func TestGeminiAPIResourceRepository_GetByUpstream(t *testing.T) {
	now := time.Now().UTC()
	query := `WHERE resource_type = \$1 AND account_id = \$2 AND upstream_id = \$3 AND api_key_id = \$4 AND deleted_at IS NULL`

	repo, mock := newGeminiAPIResourceMock(t)
	mock.ExpectQuery(query).WithArgs("file", int64(4), "files/up1", int64(2)).
		WillReturnRows(addGeminiAPIResourceRow(geminiAPIResourceRows(), 11, geminiAPIResourceFixture(now), nil, now))
	mock.ExpectQuery(query).WithArgs("file", int64(4), "files/up1", int64(5)).WillReturnError(sql.ErrNoRows)

	got, err := repo.GetByUpstream(context.Background(), 2, 4, service.GeminiResourceTypeFile, "files/up1")
	require.NoError(t, err)
	require.Equal(t, "file1", got.PublicID)

	_, err = repo.GetByUpstream(context.Background(), 5, 4, service.GeminiResourceTypeFile, "files/up1")
	require.ErrorIs(t, err, service.ErrGeminiAPIResourceNotFound, "其他 API Key 的资源不可见")
}

func TestGeminiAPIResourceRepository_ListForOwner(t *testing.T) {
	now := time.Now().UTC()
	query := `WHERE api_key_id = \$1 AND group_id = \$2 AND resource_type = \$3 AND deleted_at IS NULL\s+` +
		`AND \(expire_time IS NULL OR expire_time > \$4\) AND \(\$5 <= 0 OR id < \$5\)\s+ORDER BY id DESC\s+LIMIT \$6`

	repo, mock := newGeminiAPIResourceMock(t)
	fixture := geminiAPIResourceFixture(now)
	rows := geminiAPIResourceRows()
	addGeminiAPIResourceRow(rows, 12, fixture, nil, now)
	addGeminiAPIResourceRow(rows, 11, fixture, *fixture.ExpireTime, now)
	mock.ExpectQuery(query).WithArgs(int64(2), int64(3), "file", now, int64(20), 2).WillReturnRows(rows)
	mock.ExpectQuery(query).WithArgs(int64(2), int64(3), "voice", now, int64(0), service.GeminiAPIResourceListDefaultPageSize).
		WillReturnRows(geminiAPIResourceRows())
	mock.ExpectQuery(query).WillReturnError(errors.New("db down"))

	list, err := repo.ListForOwner(context.Background(), 2, 3, service.GeminiResourceTypeFile, now, 20, 2)
	require.NoError(t, err)
	require.Len(t, list, 2)
	require.Equal(t, int64(12), list[0].ID)
	require.Nil(t, list[0].ExpireTime)
	require.Equal(t, int64(11), list[1].ID)
	require.NotNil(t, list[1].ExpireTime)

	list, err = repo.ListForOwner(context.Background(), 2, 3, service.GeminiResourceTypeVoice, now, 0, 0)
	require.NoError(t, err)
	require.Empty(t, list)

	_, err = repo.ListForOwner(context.Background(), 2, 3, service.GeminiResourceTypeFile, now, 0, 10)
	require.EqualError(t, err, "db down")
}

func TestGeminiAPIResourceRepository_UpdateMetadata(t *testing.T) {
	query := `UPDATE gemini_api_resources\s+SET display_name = \$2, metadata = \$3, updated_at = NOW\(\)\s+WHERE id = \$1 AND deleted_at IS NULL`

	repo, mock := newGeminiAPIResourceMock(t)
	mock.ExpectExec(query).WithArgs(int64(11), "new", []byte(`{"a":1}`)).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(query).WithArgs(int64(12), "", []byte(`{}`)).WillReturnResult(sqlmock.NewResult(0, 0))

	require.NoError(t, repo.UpdateMetadata(context.Background(), 11, "new", map[string]any{"a": 1}))
	require.ErrorIs(t, repo.UpdateMetadata(context.Background(), 12, "", nil), service.ErrGeminiAPIResourceNotFound)
	require.Error(t, repo.UpdateMetadata(context.Background(), 11, "new", map[string]any{"bad": make(chan int)}))
}

func TestGeminiAPIResourceRepository_ClaimInteractionBilling(t *testing.T) {
	// 以 $ 结尾：认领条件不包含 deleted_at，已删除的交互仍可计费。
	query := `UPDATE gemini_api_resources\s+SET billing_claimed_at = NOW\(\), updated_at = NOW\(\)\s+WHERE id = \$1 AND usage_billed = FALSE\s+AND \(billing_claimed_at IS NULL OR billing_claimed_at < NOW\(\) - INTERVAL '2 minutes'\)$`

	repo, mock := newGeminiAPIResourceMock(t)
	mock.ExpectExec(query).WithArgs(int64(11)).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(query).WithArgs(int64(11)).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(query).WithArgs(int64(11)).WillReturnError(errors.New("db down"))

	claimed, err := repo.ClaimInteractionBilling(context.Background(), 11)
	require.NoError(t, err)
	require.True(t, claimed)
	claimed, err = repo.ClaimInteractionBilling(context.Background(), 11)
	require.NoError(t, err)
	require.False(t, claimed)
	claimed, err = repo.ClaimInteractionBilling(context.Background(), 11)
	require.EqualError(t, err, "db down")
	require.False(t, claimed)
}

func TestGeminiAPIResourceRepository_SoftDelete(t *testing.T) {
	repo, mock := newGeminiAPIResourceMock(t)
	mock.ExpectExec(`UPDATE gemini_api_resources\s+SET deleted_at = NOW\(\), updated_at = NOW\(\)\s+WHERE id = \$1 AND deleted_at IS NULL`).
		WithArgs(int64(11)).WillReturnResult(sqlmock.NewResult(0, 1))

	require.NoError(t, repo.SoftDelete(context.Background(), 11))
}

func TestGeminiAPIResourceRepository_UploadSessions(t *testing.T) {
	now := time.Now().UTC()
	want := &service.GeminiUploadSession{
		SessionToken: "token", ResourceType: service.GeminiUploadSessionTypeEnvironmentFile, UserID: 1, APIKeyID: 2, GroupID: 3,
		AccountID: 4, UpstreamUploadURL: "https://upload.example.com/x?upload_id=1", EnvironmentPublicID: "env_a", FilePath: "/w/a.txt",
		MimeType: "text/plain", DisplayName: "a.txt", ExpireTime: now.Add(time.Hour),
	}
	getQuery := `FROM gemini_upload_sessions\s+WHERE session_token = \$1 AND api_key_id = \$2 AND expire_time > NOW\(\)`

	repo, mock := newGeminiAPIResourceMock(t)
	mock.ExpectQuery(`INSERT INTO gemini_upload_sessions`).
		WithArgs("token", "environment_file", int64(1), int64(2), int64(3), int64(4), want.UpstreamUploadURL, "env_a", "/w/a.txt",
			"text/plain", "a.txt", want.ExpireTime).
		WillReturnRows(sqlmock.NewRows([]string{"created_at"}).AddRow(now))
	mock.ExpectQuery(getQuery).WithArgs("token", int64(2)).
		WillReturnRows(sqlmock.NewRows([]string{"session_token", "resource_type", "user_id", "api_key_id", "group_id", "account_id",
			"upstream_upload_url", "environment_public_id", "file_path", "mime_type", "display_name", "expire_time", "created_at"}).
			AddRow("token", "environment_file", int64(1), int64(2), int64(3), int64(4), want.UpstreamUploadURL, "env_a", "/w/a.txt",
				"text/plain", "a.txt", want.ExpireTime, now))
	mock.ExpectQuery(getQuery).WithArgs("token", int64(9)).WillReturnError(sql.ErrNoRows)
	mock.ExpectExec(regexp.QuoteMeta(`DELETE FROM gemini_upload_sessions WHERE session_token = $1`)).
		WithArgs("token").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta(`DELETE FROM gemini_upload_sessions WHERE expire_time <= $1`)).
		WithArgs(now).WillReturnResult(sqlmock.NewResult(0, 3))

	ctx := context.Background()
	require.NoError(t, repo.CreateUploadSession(ctx, want))
	require.Equal(t, now, want.CreatedAt)

	got, err := repo.GetUploadSession(ctx, 2, "token")
	require.NoError(t, err)
	require.Equal(t, want, got)
	_, err = repo.GetUploadSession(ctx, 9, "token")
	require.ErrorIs(t, err, service.ErrGeminiUploadSessionNotFound)

	require.NoError(t, repo.DeleteUploadSession(ctx, "token"))
	pruned, err := repo.PruneExpiredUploadSessions(ctx, now)
	require.NoError(t, err)
	require.Equal(t, int64(3), pruned)
}
