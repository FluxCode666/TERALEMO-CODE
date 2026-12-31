//go:build unit

package migrations

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGeminiAPIResourcesMigration(t *testing.T) {
	content, err := FS.ReadFile("271_gemini_api_resources.sql")
	require.NoError(t, err)
	sql := strings.Join(strings.Fields(string(content)), " ")

	resources, sessions, found := strings.Cut(sql, "CREATE TABLE IF NOT EXISTS gemini_upload_sessions (")
	require.True(t, found)
	require.Contains(t, resources, "CREATE TABLE IF NOT EXISTS gemini_api_resources (")

	for _, fragment := range []string{
		"id BIGSERIAL PRIMARY KEY,",
		"resource_type VARCHAR(32) NOT NULL,",
		"public_id VARCHAR(128) NOT NULL,",
		"user_id BIGINT NOT NULL,",
		"api_key_id BIGINT NOT NULL,",
		"group_id BIGINT NOT NULL,",
		"account_id BIGINT NOT NULL,",
		"upstream_id VARCHAR(512) NOT NULL,",
		"upstream_uri VARCHAR(1024) NOT NULL DEFAULT '',",
		" model VARCHAR(255) NOT NULL DEFAULT '',",
		"upstream_model VARCHAR(512) NOT NULL DEFAULT '',",
		"display_name VARCHAR(512) NOT NULL DEFAULT '',",
		"mime_type VARCHAR(255) NOT NULL DEFAULT '',",
		"size_bytes BIGINT NOT NULL DEFAULT 0,",
		"channel_usage JSONB NOT NULL DEFAULT '{}'::jsonb,",
		"metadata JSONB NOT NULL DEFAULT '{}'::jsonb,",
		"usage_billed BOOLEAN NOT NULL DEFAULT FALSE,",
		"expire_time TIMESTAMPTZ NULL,",
		"created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),",
		"updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),",
		"deleted_at TIMESTAMPTZ NULL );",
		"CREATE UNIQUE INDEX IF NOT EXISTS idx_gemini_api_resources_owner_public ON gemini_api_resources (resource_type, api_key_id, public_id) WHERE deleted_at IS NULL;",
		"CREATE UNIQUE INDEX IF NOT EXISTS idx_gemini_api_resources_public_global ON gemini_api_resources (resource_type, public_id) WHERE deleted_at IS NULL AND resource_type NOT IN ('agent', 'agent_template', 'credential');",
		"CREATE UNIQUE INDEX IF NOT EXISTS idx_gemini_api_resources_account_upstream ON gemini_api_resources (resource_type, account_id, upstream_id) WHERE deleted_at IS NULL;",
		"CREATE INDEX IF NOT EXISTS idx_gemini_api_resources_owner_list ON gemini_api_resources (api_key_id, group_id, resource_type, id DESC) WHERE deleted_at IS NULL;",
		"CREATE INDEX IF NOT EXISTS idx_gemini_api_resources_account ON gemini_api_resources (account_id);",
	} {
		require.Contains(t, resources, fragment)
	}

	for _, fragment := range []string{
		"session_token VARCHAR(64) PRIMARY KEY,",
		"resource_type VARCHAR(32) NOT NULL,",
		"user_id BIGINT NOT NULL,",
		"api_key_id BIGINT NOT NULL,",
		"group_id BIGINT NOT NULL,",
		"account_id BIGINT NOT NULL,",
		"upstream_upload_url TEXT NOT NULL,",
		"environment_public_id VARCHAR(128) NOT NULL DEFAULT '',",
		"file_path TEXT NOT NULL DEFAULT '',",
		"mime_type VARCHAR(255) NOT NULL DEFAULT '',",
		"display_name VARCHAR(512) NOT NULL DEFAULT '',",
		"expire_time TIMESTAMPTZ NOT NULL,",
		"created_at TIMESTAMPTZ NOT NULL DEFAULT NOW() );",
		"CREATE INDEX IF NOT EXISTS idx_gemini_upload_sessions_expire_time ON gemini_upload_sessions (expire_time);",
	} {
		require.Contains(t, sessions, fragment)
	}

	for _, resourceType := range []string{
		"interaction", "file", "voice", "agent", "agent_template", "environment", "credential", "trigger", "webhook",
	} {
		require.Contains(t, resources, resourceType)
	}
}

func TestGeminiAPIResourcesMigrationIsIdempotent(t *testing.T) {
	content, err := FS.ReadFile("271_gemini_api_resources.sql")
	require.NoError(t, err)
	sql := strings.ToUpper(strings.Join(strings.Fields(string(content)), " "))

	require.Equal(t, 2, strings.Count(sql, "CREATE TABLE "))
	require.Equal(t, 2, strings.Count(sql, "CREATE TABLE IF NOT EXISTS "))
	indexes := strings.Count(sql, "CREATE INDEX ") + strings.Count(sql, "CREATE UNIQUE INDEX ")
	require.Equal(t, 8, indexes)
	require.Equal(t, indexes, strings.Count(sql, "INDEX IF NOT EXISTS "))

	// 迁移执行器自己管事务；资源行须在用户、账号删除后保留，不建外键。
	for _, forbidden := range []string{"BEGIN;", "COMMIT;", "DROP ", "REFERENCES "} {
		require.NotContains(t, sql, forbidden)
	}
}
