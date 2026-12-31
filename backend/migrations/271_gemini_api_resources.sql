-- gemini-api CLI（Interactions / Files / AI Studio 有状态资源）的网关资源绑定。
-- public_id 是网关对客户端暴露的资源 ID；upstream_id / upstream_uri 是上游资源标识，
-- 引用资源的请求只能路由到 account_id 对应的账号。
-- resource_type 取值：interaction、file、generated_file、voice、agent、agent_template、environment、credential、trigger、webhook。
CREATE TABLE IF NOT EXISTS gemini_api_resources (
    id             BIGSERIAL PRIMARY KEY,
    resource_type  VARCHAR(32)   NOT NULL,
    public_id      VARCHAR(128)  NOT NULL,
    user_id        BIGINT        NOT NULL,
    api_key_id     BIGINT        NOT NULL,
    group_id       BIGINT        NOT NULL,
    account_id     BIGINT        NOT NULL,
    upstream_id    VARCHAR(512)  NOT NULL,
    upstream_uri   VARCHAR(1024) NOT NULL DEFAULT '',
    model          VARCHAR(255)  NOT NULL DEFAULT '',
    upstream_model VARCHAR(512)  NOT NULL DEFAULT '',
    display_name   VARCHAR(512)  NOT NULL DEFAULT '',
    mime_type      VARCHAR(255)  NOT NULL DEFAULT '',
    size_bytes     BIGINT        NOT NULL DEFAULT 0,
    channel_usage  JSONB         NOT NULL DEFAULT '{}'::jsonb,
    metadata       JSONB         NOT NULL DEFAULT '{}'::jsonb,
    usage_billed   BOOLEAN       NOT NULL DEFAULT FALSE,
    runtime_token_hash VARCHAR(64) NULL,
    billing_claimed_at TIMESTAMPTZ NULL,
    next_poll_at   TIMESTAMPTZ   NULL,
    expire_time    TIMESTAMPTZ   NULL,
    created_at     TIMESTAMPTZ   NOT NULL DEFAULT NOW(),
    updated_at     TIMESTAMPTZ   NOT NULL DEFAULT NOW(),
    deleted_at     TIMESTAMPTZ   NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_gemini_api_resources_owner_public
    ON gemini_api_resources (resource_type, api_key_id, public_id)
    WHERE deleted_at IS NULL;

-- 网关生成的 ID 跨 API Key 唯一，用户指定的名字只在自己的 Key 内唯一。
CREATE UNIQUE INDEX IF NOT EXISTS idx_gemini_api_resources_public_global
    ON gemini_api_resources (resource_type, public_id)
    WHERE deleted_at IS NULL AND resource_type NOT IN ('agent', 'agent_template', 'credential');

-- 上游响应里出现资源标识时反查网关资源。
CREATE UNIQUE INDEX IF NOT EXISTS idx_gemini_api_resources_account_upstream
    ON gemini_api_resources (resource_type, account_id, upstream_id)
    WHERE deleted_at IS NULL;

CREATE INDEX IF NOT EXISTS idx_gemini_api_resources_owner_list
    ON gemini_api_resources (api_key_id, group_id, resource_type, id DESC)
    WHERE deleted_at IS NULL;

CREATE INDEX IF NOT EXISTS idx_gemini_api_resources_account
    ON gemini_api_resources (account_id);

-- 保存环境密钥或当前租约的摘要，运行时仍须通过网关 Key 认证。
CREATE UNIQUE INDEX IF NOT EXISTS idx_gemini_api_runtime_token
    ON gemini_api_resources (api_key_id, resource_type, runtime_token_hash)
    WHERE runtime_token_hash IS NOT NULL AND deleted_at IS NULL;

-- 未完成的交互按下次查询时间调度，即使客户端停止轮询也能结算。
CREATE INDEX IF NOT EXISTS idx_gemini_api_pending_interactions
    ON gemini_api_resources (next_poll_at)
    WHERE resource_type = 'interaction' AND NOT usage_billed AND next_poll_at IS NOT NULL;

-- 断点续传（X-Goog-Upload-*）会话：网关只向客户端暴露 session_token，上游上传地址不出网关。
-- resource_type 取值：file、environment_file。
CREATE TABLE IF NOT EXISTS gemini_upload_sessions (
    session_token         VARCHAR(64)  PRIMARY KEY,
    resource_type         VARCHAR(32)  NOT NULL,
    user_id               BIGINT       NOT NULL,
    api_key_id            BIGINT       NOT NULL,
    group_id              BIGINT       NOT NULL,
    account_id            BIGINT       NOT NULL,
    upstream_upload_url   TEXT         NOT NULL,
    environment_public_id VARCHAR(128) NOT NULL DEFAULT '',
    file_path             TEXT         NOT NULL DEFAULT '',
    mime_type             VARCHAR(255) NOT NULL DEFAULT '',
    display_name          VARCHAR(512) NOT NULL DEFAULT '',
    expire_time           TIMESTAMPTZ  NOT NULL,
    created_at            TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_gemini_upload_sessions_expire_time
    ON gemini_upload_sessions (expire_time);
