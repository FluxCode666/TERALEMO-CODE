//go:build unit

package service

import (
	"context"
	"slices"
	"strings"
	"testing"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

func TestClassifyOpsError(t *testing.T) {
	rule := &OpsAlertErrorClassifier{
		ID: 1, Enabled: true, MatchMessagePattern: `^blocked \d+$`, MatchErrTypes: []string{"Policy"},
		MatchStatusCodes: []int{429}, MatchPhases: []string{"Upstream"},
	}
	for _, test := range []struct {
		name, errType, message, phase string
		statusCode                    int
		matched                       bool
	}{
		{name: "regex", message: "BLOCKED 12", matched: true},
		{name: "type", errType: "policy", matched: true},
		{name: "phase", phase: "UPSTREAM", matched: true},
		{name: "status", statusCode: 429, matched: true},
		{name: "exact comparisons", errType: "policy_violation", message: "not blocked 12", phase: "upstream_retry", statusCode: 428},
		{name: "empty input"},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := ClassifyOpsError([]*OpsAlertErrorClassifier{rule}, test.errType, test.message, test.statusCode, test.phase)
			if test.matched {
				require.Same(t, rule, result)
			} else {
				require.Nil(t, result)
			}
		})
	}
}

func TestClassifyOpsErrorPriorityAndInvalidRules(t *testing.T) {
	winner := &OpsAlertErrorClassifier{ID: 6, Priority: 10, Enabled: true, MatchStatusCodes: []int{500}}
	rules := []*OpsAlertErrorClassifier{
		{ID: 1, Priority: 20, Enabled: true, MatchStatusCodes: []int{500}},
		{ID: 7, Priority: 10, Enabled: true, MatchStatusCodes: []int{500}},
		{ID: 2, Priority: 0, Enabled: false, MatchStatusCodes: []int{500}},
		{ID: 3, Priority: 0, Enabled: true, MatchMessagePattern: "[", MatchStatusCodes: []int{500}},
		{ID: 4, Priority: 0, Enabled: true},
		nil,
		winner,
	}
	original := slices.Clone(rules)
	require.Same(t, winner, ClassifyOpsError(rules, "", "", 500, ""))
	require.Equal(t, original, rules)
}

func TestValidateOpsAlertErrorClassifier(t *testing.T) {
	valid := OpsAlertErrorClassifier{Name: "  拦截  ", Severity: "p1", MatchStatusCodes: []int{100, 599}}
	for _, test := range []struct {
		field  string
		change func(*OpsAlertErrorClassifier)
	}{
		{"name is blank", func(rule *OpsAlertErrorClassifier) { rule.Name = "  " }},
		{"name is too long", func(rule *OpsAlertErrorClassifier) { rule.Name = strings.Repeat("名", 101) }},
		{"description", func(rule *OpsAlertErrorClassifier) { rule.Description = strings.Repeat("文", 501) }},
		{"severity", func(rule *OpsAlertErrorClassifier) { rule.Severity = "critical" }},
		{"priority", func(rule *OpsAlertErrorClassifier) { rule.Priority = -1 }},
		{"pattern length", func(rule *OpsAlertErrorClassifier) { rule.MatchMessagePattern = strings.Repeat("文", 1001) }},
		{"pattern syntax", func(rule *OpsAlertErrorClassifier) { rule.MatchMessagePattern = `(?=unsupported)` }},
		{"type count", func(rule *OpsAlertErrorClassifier) { rule.MatchErrTypes = make([]string, 21) }},
		{"type length", func(rule *OpsAlertErrorClassifier) { rule.MatchErrTypes = []string{strings.Repeat("文", 65)} }},
		{"status count", func(rule *OpsAlertErrorClassifier) { rule.MatchStatusCodes = slices.Repeat([]int{500}, 21) }},
		{"status low", func(rule *OpsAlertErrorClassifier) { rule.MatchStatusCodes = []int{99} }},
		{"status high", func(rule *OpsAlertErrorClassifier) { rule.MatchStatusCodes = []int{600} }},
		{"phase count", func(rule *OpsAlertErrorClassifier) { rule.MatchPhases = make([]string, 21) }},
		{"phase length", func(rule *OpsAlertErrorClassifier) { rule.MatchPhases = []string{strings.Repeat("文", 33)} }},
		{"all empty", func(rule *OpsAlertErrorClassifier) { rule.MatchStatusCodes = nil }},
	} {
		t.Run(test.field, func(t *testing.T) {
			rule := valid
			test.change(&rule)
			require.True(t, infraerrors.IsBadRequest(validateOpsAlertErrorClassifier(&rule)))
		})
	}
	require.NoError(t, validateOpsAlertErrorClassifier(&valid))
	require.Equal(t, "拦截", valid.Name)
	require.Equal(t, "P1", valid.Severity)
}

func TestOpsAlertErrorClassifierServiceTestsSavedRules(t *testing.T) {
	enabled := &OpsAlertErrorClassifier{ID: 2, Enabled: true, MatchStatusCodes: []int{429}}
	svc := NewOpsAlertErrorClassifierService(&opsRepoMock{
		ListAlertErrorClassifiersFn: func(context.Context) ([]*OpsAlertErrorClassifier, error) {
			return []*OpsAlertErrorClassifier{
				{ID: 1, Enabled: false, MatchStatusCodes: []int{429}},
				enabled,
				{ID: 3, Enabled: true, MatchPhases: []string{"upstream"}},
			}, nil
		},
	})
	result, err := svc.Test(t.Context(), OpsAlertErrorClassifierTestInput{StatusCode: 429})
	require.NoError(t, err)
	require.Equal(t, OpsAlertErrorClassifierTestResult{Matched: true, Classifier: enabled, Checked: 2}, result)
	result, err = svc.Test(t.Context(), OpsAlertErrorClassifierTestInput{StatusCode: 500})
	require.NoError(t, err)
	require.Equal(t, OpsAlertErrorClassifierTestResult{Checked: 2}, result)
}

func TestOpsAlertErrorClassifierServiceCreateLimit(t *testing.T) {
	svc := NewOpsAlertErrorClassifierService(&opsRepoMock{
		ListAlertErrorClassifiersFn: func(context.Context) ([]*OpsAlertErrorClassifier, error) {
			return make([]*OpsAlertErrorClassifier, 100), nil
		},
		CreateAlertErrorClassifierFn: func(context.Context, *OpsAlertErrorClassifier) (*OpsAlertErrorClassifier, error) {
			t.Fatal("should not create a rule at the limit")
			return nil, nil
		},
	})
	created, err := svc.Create(t.Context(), OpsAlertErrorClassifier{Name: "rate limit", Severity: "P2", MatchStatusCodes: []int{429}})
	require.ErrorIs(t, err, ErrOpsAlertErrorClassifierLimit)
	require.True(t, infraerrors.IsBadRequest(err))
	require.Nil(t, created)
}

func TestOpsAlertErrorClassifierServiceCreateAppendsAfterLastPriority(t *testing.T) {
	var stored *OpsAlertErrorClassifier
	svc := NewOpsAlertErrorClassifierService(&opsRepoMock{
		ListAlertErrorClassifiersFn: func(context.Context) ([]*OpsAlertErrorClassifier, error) {
			return []*OpsAlertErrorClassifier{
				{ID: 1, Name: "内容拦截", Priority: 10},
				{ID: 2, Name: "上游欠费", Priority: 20},
			}, nil
		},
		CreateAlertErrorClassifierFn: func(_ context.Context, classifier *OpsAlertErrorClassifier) (*OpsAlertErrorClassifier, error) {
			stored = classifier
			created := *classifier
			created.ID = 3
			return &created, nil
		},
	})
	// A client-supplied priority must not let a new rule jump ahead of existing ones.
	created, err := svc.Create(t.Context(), OpsAlertErrorClassifier{Name: "协议拦截", Severity: "P1", Priority: 0, MatchStatusCodes: []int{400}})
	require.NoError(t, err)
	require.Equal(t, 30, stored.Priority)
	require.Equal(t, 30, created.Priority)
}

func TestOpsAlertErrorClassifierServiceUpdatePreservesStoredPriority(t *testing.T) {
	var updated *OpsAlertErrorClassifier
	svc := NewOpsAlertErrorClassifierService(&opsRepoMock{
		ListAlertErrorClassifiersFn: func(context.Context) ([]*OpsAlertErrorClassifier, error) {
			return []*OpsAlertErrorClassifier{
				{ID: 1, Name: "内容拦截", Priority: 10},
				{ID: 2, Name: "上游欠费", Priority: 20, Enabled: true},
			}, nil
		},
		UpdateAlertErrorClassifierFn: func(_ context.Context, classifier *OpsAlertErrorClassifier) (*OpsAlertErrorClassifier, error) {
			updated = classifier
			return classifier, nil
		},
	})
	// Toggling "enabled" must not reset the rule to the front of the match order.
	_, err := svc.Update(t.Context(), 2, OpsAlertErrorClassifier{Name: "上游欠费", Severity: "P0", Enabled: false, MatchStatusCodes: []int{403}})
	require.NoError(t, err)
	require.Equal(t, 20, updated.Priority)
	require.EqualValues(t, 2, updated.ID)

	_, err = svc.Update(t.Context(), 99, OpsAlertErrorClassifier{Name: "missing", Severity: "P1", MatchStatusCodes: []int{403}})
	require.ErrorIs(t, err, ErrOpsAlertErrorClassifierNotFound)
	updated = nil
	_, err = svc.Update(t.Context(), 99, OpsAlertErrorClassifier{Name: "missing", Severity: "P1", MatchStatusCodes: []int{403}})
	require.Nil(t, updated, "unknown id must not reach the repository")
	require.ErrorIs(t, err, ErrOpsAlertErrorClassifierNotFound)
}

func TestClassifyOpsErrorIgnoresBlankArrayEntries(t *testing.T) {
	rule := &OpsAlertErrorClassifier{ID: 1, Enabled: true, MatchErrTypes: []string{""}, MatchPhases: []string{"  "}}
	for _, input := range []OpsAlertErrorClassifierTestInput{
		{Message: "no matching words", StatusCode: 418, Phase: "", ErrType: ""},
		{Message: "no matching words", StatusCode: 418, Phase: "upstream", ErrType: "api_error"},
	} {
		require.Nil(t, ClassifyOpsError([]*OpsAlertErrorClassifier{rule}, input.ErrType, input.Message, input.StatusCode, input.Phase))
	}
}

func TestValidateOpsAlertErrorClassifierRejectsBlankArrayEntries(t *testing.T) {
	for _, field := range []string{"match_err_types", "match_phases"} {
		rule := &OpsAlertErrorClassifier{Name: "blank", Severity: "P2", MatchStatusCodes: []int{400}}
		if field == "match_err_types" {
			rule.MatchErrTypes = []string{""}
		} else {
			rule.MatchPhases = []string{"  "}
		}
		require.ErrorContains(t, validateOpsAlertErrorClassifier(rule), "must not be blank", field)
	}
}
