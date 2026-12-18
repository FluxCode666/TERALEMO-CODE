//go:build unit

package repository

import (
	"database/sql"
	"database/sql/driver"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestOpsAlertErrorClassifierRepositoryCRUD(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	repo := &opsRepository{db: db}
	stamp := time.Date(2026, 12, 18, 6, 34, 0, 0, time.UTC)
	rule := &service.OpsAlertErrorClassifier{
		Name: "classify", Description: "explain", Severity: "P2", IsIntercept: true, Priority: 15, Enabled: true,
		MatchMessagePattern: `blocked|refused`, MatchErrTypes: []string{"policy", "guard"},
		MatchStatusCodes: []int{403, 429}, MatchPhases: []string{"upstream"},
	}
	args := []driver.Value{"classify", "explain", "P2", true, 15, true, `blocked|refused`, `{"policy","guard"}`, `{403,429}`, `{"upstream"}`}
	result := classifierTestRows().AddRow(10, "classify", "explain", "P2", true, 15, true,
		`blocked|refused`, `{"policy","guard"}`, `{403,429}`, `{"upstream"}`, stamp, stamp)

	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta(lockOpsAlertClassifiersSQL)).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM ops_alert_error_classifiers")).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
	mock.ExpectQuery(`INSERT INTO ops_alert_error_classifiers .*VALUES \(\$1,\$2,\$3,\$4,\$5,\$6,\$7,\$8,\$9,\$10\) RETURNING ` + opsAlertClassifierColumnsPattern()).
		WithArgs(args...).WillReturnRows(result)
	mock.ExpectCommit()
	created, err := repo.CreateAlertErrorClassifier(t.Context(), rule)
	require.NoError(t, err)
	expected := *rule
	expected.ID, expected.CreatedAt, expected.UpdatedAt = 10, stamp, stamp
	require.Equal(t, &expected, created)

	mock.ExpectQuery(`SELECT ` + opsAlertClassifierColumnsPattern() + ` FROM ops_alert_error_classifiers ORDER BY priority ASC, id ASC`).
		WillReturnRows(classifierTestRows().AddRow(10, "classify", "explain", "P2", true, 15, true,
			`blocked|refused`, `{"policy","guard"}`, `{403,429}`, `{"upstream"}`, stamp, stamp)).RowsWillBeClosed()
	listed, err := repo.ListAlertErrorClassifiers(t.Context())
	require.NoError(t, err)
	require.Equal(t, []*service.OpsAlertErrorClassifier{&expected}, listed)

	created.MatchErrTypes, created.MatchStatusCodes, created.MatchPhases = nil, nil, nil
	args[7], args[8], args[9] = `{}`, `{}`, `{}`
	updatePattern := `UPDATE ops_alert_error_classifiers SET .*WHERE id = \$11 RETURNING ` + opsAlertClassifierColumnsPattern()
	mock.ExpectQuery(updatePattern).WithArgs(append(args, int64(10))...).
		WillReturnRows(classifierTestRows().AddRow(10, "classify", "explain", "P2", true, 15, true,
			`blocked|refused`, `{}`, `{}`, `{}`, stamp, stamp.Add(time.Second)))
	updated, err := repo.UpdateAlertErrorClassifier(t.Context(), created)
	require.NoError(t, err)
	expected.MatchErrTypes, expected.MatchStatusCodes, expected.MatchPhases = []string{}, []int{}, []string{}
	expected.UpdatedAt = stamp.Add(time.Second)
	require.Equal(t, &expected, updated)

	mock.ExpectQuery(updatePattern).WithArgs(append(args, int64(10))...).WillReturnError(sql.ErrNoRows)
	_, err = repo.UpdateAlertErrorClassifier(t.Context(), created)
	require.ErrorIs(t, err, errOpsAlertClassifierNotFound)

	deletePattern := regexp.QuoteMeta("DELETE FROM ops_alert_error_classifiers WHERE id = $1")
	mock.ExpectExec(deletePattern).WithArgs(int64(10)).WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, repo.DeleteAlertErrorClassifier(t.Context(), 10))
	mock.ExpectExec(deletePattern).WithArgs(int64(10)).WillReturnResult(sqlmock.NewResult(0, 0))
	require.ErrorIs(t, repo.DeleteAlertErrorClassifier(t.Context(), 10), errOpsAlertClassifierNotFound)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestOpsAlertErrorClassifierRepositoryCreateLimit(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	repo := &opsRepository{db: db}
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta(lockOpsAlertClassifiersSQL)).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM ops_alert_error_classifiers")).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(100))
	mock.ExpectRollback()
	result, err := repo.CreateAlertErrorClassifier(t.Context(), &service.OpsAlertErrorClassifier{})
	require.ErrorIs(t, err, service.ErrOpsAlertErrorClassifierLimit)
	require.Nil(t, result)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestOpsAlertErrorClassifierRepositoryReorder(t *testing.T) {
	for _, test := range []struct {
		name      string
		ids       []int64
		invalid   bool
		duplicate bool
	}{
		{name: "permutation", ids: []int64{3, 1, 2}},
		{name: "duplicate", ids: []int64{3, 1, 1}, invalid: true, duplicate: true},
		{name: "missing", ids: []int64{3, 1}, invalid: true},
		{name: "foreign", ids: []int64{3, 1, 9}, invalid: true},
		{name: "extra", ids: []int64{3, 1, 2, 9}, invalid: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer func() { _ = db.Close() }()
			repo := &opsRepository{db: db}
			if !test.duplicate {
				mock.ExpectBegin()
				mock.ExpectExec(regexp.QuoteMeta(lockOpsAlertClassifiersSQL)).WillReturnResult(sqlmock.NewResult(0, 0))
				mock.ExpectQuery(regexp.QuoteMeta("SELECT id FROM ops_alert_error_classifiers")).
					WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1).AddRow(2).AddRow(3)).RowsWillBeClosed()
				if test.invalid {
					mock.ExpectRollback()
				} else {
					mock.ExpectExec(regexp.QuoteMeta(`UPDATE ops_alert_error_classifiers AS classifier
						SET priority = (desired.position - 1) * 10, updated_at = NOW()
						FROM unnest($1::bigint[]) WITH ORDINALITY AS desired(id, position) WHERE classifier.id = desired.id`)).
						WithArgs(`{3,1,2}`).WillReturnResult(sqlmock.NewResult(0, 3))
					mock.ExpectCommit()
				}
			}
			err = repo.ReorderAlertErrorClassifiers(t.Context(), test.ids)
			if test.invalid {
				require.ErrorIs(t, err, errOpsAlertClassifierOrder)
			} else {
				require.NoError(t, err)
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func classifierTestRows() *sqlmock.Rows {
	return sqlmock.NewRows([]string{"id", "name", "description", "severity", "is_intercept", "priority", "enabled",
		"match_message_pattern", "match_err_types", "match_status_codes", "match_phases", "created_at", "updated_at"})
}

func opsAlertClassifierColumnsPattern() string {
	return regexp.QuoteMeta(strings.Join(strings.Fields(opsAlertClassifierColumns), " "))
}
