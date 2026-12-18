package repository

import (
	"context"
	"database/sql"
	"errors"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

const opsAlertClassifierColumns = `id, name, description, severity, is_intercept, priority, enabled,
	match_message_pattern, match_err_types, match_status_codes, match_phases, created_at, updated_at`

const lockOpsAlertClassifiersSQL = `LOCK TABLE ops_alert_error_classifiers IN SHARE ROW EXCLUSIVE MODE`

var errOpsAlertClassifierNotFound = infraerrors.NotFound("ALERT_ERROR_CLASSIFIER_NOT_FOUND", "alert error classifier not found")

var errOpsAlertClassifierOrder = infraerrors.BadRequest("ALERT_ERROR_CLASSIFIER_INVALID", "ids must contain each current classifier id exactly once")

func scanOpsAlertClassifier(row interface{ Scan(...any) error }) (*service.OpsAlertErrorClassifier, error) {
	classifier := &service.OpsAlertErrorClassifier{}
	var statusCodes []int64
	err := row.Scan(&classifier.ID, &classifier.Name, &classifier.Description, &classifier.Severity, &classifier.IsIntercept,
		&classifier.Priority, &classifier.Enabled, &classifier.MatchMessagePattern,
		pq.Array(&classifier.MatchErrTypes), pq.Array(&statusCodes), pq.Array(&classifier.MatchPhases), &classifier.CreatedAt, &classifier.UpdatedAt)
	if err != nil {
		return nil, err
	}
	classifier.MatchStatusCodes = make([]int, len(statusCodes))
	for index, code := range statusCodes {
		classifier.MatchStatusCodes[index] = int(code)
	}
	return classifier, nil
}

func opsAlertClassifierArgs(classifier *service.OpsAlertErrorClassifier) []any {
	return []any{
		classifier.Name, classifier.Description, classifier.Severity, classifier.IsIntercept, classifier.Priority, classifier.Enabled,
		classifier.MatchMessagePattern, pq.Array(append([]string{}, classifier.MatchErrTypes...)),
		pq.Array(append([]int{}, classifier.MatchStatusCodes...)), pq.Array(append([]string{}, classifier.MatchPhases...)),
	}
}

func (r *opsRepository) ListAlertErrorClassifiers(ctx context.Context) ([]*service.OpsAlertErrorClassifier, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+opsAlertClassifierColumns+`
		FROM ops_alert_error_classifiers ORDER BY priority ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	classifiers := make([]*service.OpsAlertErrorClassifier, 0)
	for rows.Next() {
		classifier, err := scanOpsAlertClassifier(rows)
		if err != nil {
			return nil, err
		}
		classifiers = append(classifiers, classifier)
	}
	return classifiers, rows.Err()
}

func (r *opsRepository) CreateAlertErrorClassifier(ctx context.Context, classifier *service.OpsAlertErrorClassifier) (*service.OpsAlertErrorClassifier, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.ExecContext(ctx, lockOpsAlertClassifiersSQL); err != nil {
		return nil, err
	}
	var count int
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM ops_alert_error_classifiers`).Scan(&count); err != nil {
		return nil, err
	}
	if count >= service.OpsAlertErrorClassifierLimit {
		return nil, service.ErrOpsAlertErrorClassifierLimit
	}
	created, err := scanOpsAlertClassifier(tx.QueryRowContext(ctx, `INSERT INTO ops_alert_error_classifiers
		(name, description, severity, is_intercept, priority, enabled, match_message_pattern, match_err_types, match_status_codes, match_phases)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING `+opsAlertClassifierColumns, opsAlertClassifierArgs(classifier)...))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return created, nil
}

func (r *opsRepository) UpdateAlertErrorClassifier(ctx context.Context, classifier *service.OpsAlertErrorClassifier) (*service.OpsAlertErrorClassifier, error) {
	args := append(opsAlertClassifierArgs(classifier), classifier.ID)
	updated, err := scanOpsAlertClassifier(r.db.QueryRowContext(ctx, `UPDATE ops_alert_error_classifiers SET
		name = $1, description = $2, severity = $3, is_intercept = $4, priority = $5, enabled = $6,
		match_message_pattern = $7, match_err_types = $8, match_status_codes = $9, match_phases = $10, updated_at = NOW()
		WHERE id = $11 RETURNING `+opsAlertClassifierColumns, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errOpsAlertClassifierNotFound
	}
	return updated, err
}

func (r *opsRepository) DeleteAlertErrorClassifier(ctx context.Context, id int64) error {
	result, err := r.db.ExecContext(ctx, `DELETE FROM ops_alert_error_classifiers WHERE id = $1`, id)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err == nil && affected == 0 {
		return errOpsAlertClassifierNotFound
	}
	return err
}

func (r *opsRepository) ReorderAlertErrorClassifiers(ctx context.Context, ids []int64) error {
	remaining := make(map[int64]struct{}, len(ids))
	for _, id := range ids {
		if _, exists := remaining[id]; exists {
			return errOpsAlertClassifierOrder
		}
		remaining[id] = struct{}{}
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.ExecContext(ctx, lockOpsAlertClassifiersSQL); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id FROM ops_alert_error_classifiers`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return err
		}
		if _, exists := remaining[id]; !exists {
			return errOpsAlertClassifierOrder
		}
		delete(remaining, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(remaining) != 0 {
		return errOpsAlertClassifierOrder
	}
	if len(ids) != 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE ops_alert_error_classifiers AS classifier
			SET priority = (desired.position - 1) * 10, updated_at = NOW()
			FROM unnest($1::bigint[]) WITH ORDINALITY AS desired(id, position) WHERE classifier.id = desired.id`, pq.Array(ids)); err != nil {
			return err
		}
	}
	return tx.Commit()
}
