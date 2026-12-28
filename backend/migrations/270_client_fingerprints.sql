-- 下游客户端指纹字典：同一指纹只存一行，usage_logs 仅保存 8 字节 ID，
-- 避免 anthropic-beta 等长文本撑大用量热表。
-- id 由指纹内容哈希派生（见 service.ClientFingerprint.Encode），因此写用量行无需先查字典。
CREATE TABLE IF NOT EXISTS client_fingerprints (
    id          BIGINT PRIMARY KEY,
    fingerprint JSONB NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- NULL 表示历史行，或客户端没有上报任何指纹信息。
-- 不建外键：指纹是尽力写入的分析数据，不能阻塞已扣费的用量落库。
ALTER TABLE usage_logs
    ADD COLUMN IF NOT EXISTS client_fingerprint_id BIGINT;
