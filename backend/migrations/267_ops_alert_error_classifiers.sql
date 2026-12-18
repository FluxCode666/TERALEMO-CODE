CREATE TABLE IF NOT EXISTS ops_alert_error_classifiers (
    id BIGSERIAL PRIMARY KEY,
    name VARCHAR(100) NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    severity VARCHAR(10) NOT NULL DEFAULT 'P1',
    is_intercept BOOLEAN NOT NULL DEFAULT FALSE,
    priority INT NOT NULL DEFAULT 0,
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    match_message_pattern TEXT NOT NULL DEFAULT '',
    match_err_types TEXT[] NOT NULL DEFAULT '{}',
    match_status_codes INT[] NOT NULL DEFAULT '{}',
    match_phases TEXT[] NOT NULL DEFAULT '{}',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_ops_alert_error_classifiers_priority
    ON ops_alert_error_classifiers (priority, id);

INSERT INTO ops_alert_error_classifiers (
    name, description, severity, is_intercept, priority, enabled,
    match_message_pattern, match_err_types
)
SELECT '内容拦截', '请求被上游或协议策略拦截，通常不是服务故障', 'P1', TRUE, 10, TRUE,
       '协议拦截|cyb 已锁定|上游策略违规|unable to respond|设备已封禁|不允许蒸馏|refusal guard|content safety policy|内容安全策略|blocked by our safety systems|被上游拒绝回答|网关已停止转发',
       ARRAY['cyber_policy', 'content_policy']
WHERE NOT EXISTS (SELECT 1 FROM ops_alert_error_classifiers WHERE name = '内容拦截');
