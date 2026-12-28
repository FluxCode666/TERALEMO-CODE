package repository

import (
	"context"
	"encoding/json"
	"log/slog"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

const (
	clientFingerprintKnownTTL     = 10 * time.Minute
	clientFingerprintWriteTimeout = time.Second
)

// ensureClientFingerprint 派生 log.ClientFingerprintID，并尽力把指纹写入去重字典。
//
// 字典写入始终走独立连接，不加入调用方事务：PostgreSQL 事务内任一语句失败都会使整个
// 事务作废，分析数据不能连累扣费。写入失败只记日志；ID 由内容派生，下一次出现同一指纹
// 时会重试，已落库的用量行随之自动可关联。
func (r *usageLogRepository) ensureClientFingerprint(ctx context.Context, log *service.UsageLog) {
	if log == nil || log.ClientFingerprint == nil {
		return
	}
	id, payload, err := log.ClientFingerprint.Encode()
	if err != nil {
		return
	}
	log.ClientFingerprintID = &id

	key := strconv.FormatInt(id, 10)
	if r.knownFingerprints != nil {
		if _, ok := r.knownFingerprints.Get(key); ok {
			return
		}
	}
	writeCtx, cancel := context.WithTimeout(ctx, clientFingerprintWriteTimeout)
	defer cancel()
	if _, err := r.sql.ExecContext(writeCtx,
		"INSERT INTO client_fingerprints (id, fingerprint) VALUES ($1, $2::jsonb) ON CONFLICT (id) DO NOTHING",
		id, string(payload)); err != nil {
		slog.Warn("client_fingerprint_write_failed", "fingerprint_id", id, "error", err)
		return
	}
	if r.knownFingerprints != nil {
		r.knownFingerprints.SetDefault(key, struct{}{})
	}
}

// loadClientFingerprints 批量加载用量行引用的指纹字典。
func (r *usageLogRepository) loadClientFingerprints(ctx context.Context, logs []service.UsageLog) (out map[int64]*service.ClientFingerprint, err error) {
	idSet := make(map[int64]struct{})
	for i := range logs {
		if logs[i].ClientFingerprintID != nil {
			idSet[*logs[i].ClientFingerprintID] = struct{}{}
		}
	}
	out = make(map[int64]*service.ClientFingerprint, len(idSet))
	if len(idSet) == 0 {
		return out, nil
	}
	rows, err := r.sql.QueryContext(ctx, "SELECT id, fingerprint FROM client_fingerprints WHERE id = ANY($1)", pq.Array(setToSlice(idSet)))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		var fp service.ClientFingerprint
		if err := json.Unmarshal(raw, &fp); err != nil {
			return nil, err
		}
		out[id] = &fp
	}
	return out, rows.Err()
}
