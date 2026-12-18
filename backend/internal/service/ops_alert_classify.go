package service

import (
	"cmp"
	"regexp"
	"slices"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
)

type compiledOpsAlertErrorClassifier struct {
	rule           *OpsAlertErrorClassifier
	messagePattern *regexp.Regexp
}

func ClassifyOpsError(classifiers []*OpsAlertErrorClassifier, errType, message string, statusCode int, phase string) *OpsAlertErrorClassifier {
	return matchOpsAlertError(compileOpsAlertErrorClassifiers(classifiers), errType, message, statusCode, phase)
}

func compileOpsAlertErrorPattern(pattern string) (*regexp.Regexp, error) {
	return regexp.Compile("(?i)" + pattern)
}

func compileOpsAlertErrorClassifiers(classifiers []*OpsAlertErrorClassifier) []compiledOpsAlertErrorClassifier {
	compiled := make([]compiledOpsAlertErrorClassifier, 0, len(classifiers))
	for _, rule := range classifiers {
		if rule == nil || !rule.Enabled {
			continue
		}
		entry := compiledOpsAlertErrorClassifier{rule: rule}
		if rule.MatchMessagePattern != "" {
			pattern, err := compileOpsAlertErrorPattern(rule.MatchMessagePattern)
			if err != nil {
				logger.LegacyPrintf("service.ops_alert_classifier", "skipping classifier %d with invalid message pattern: %v", rule.ID, err)
				continue
			}
			entry.messagePattern = pattern
		}
		compiled = append(compiled, entry)
	}
	slices.SortStableFunc(compiled, func(first, second compiledOpsAlertErrorClassifier) int {
		if order := cmp.Compare(first.rule.Priority, second.rule.Priority); order != 0 {
			return order
		}
		return cmp.Compare(first.rule.ID, second.rule.ID)
	})
	return compiled
}

// matchOpsAlertError returns the first rule whose conditions match. Blank array
// entries never match: an empty error type or phase is not a real value, and a
// rule with only blank entries must behave as if it had no condition at all.
func matchOpsAlertError(classifiers []compiledOpsAlertErrorClassifier, errType, message string, statusCode int, phase string) *OpsAlertErrorClassifier {
	for _, classifier := range classifiers {
		rule := classifier.rule
		if slices.Contains(rule.MatchStatusCodes, statusCode) ||
			matchesOpsAlertClassifierValue(rule.MatchErrTypes, errType) ||
			matchesOpsAlertClassifierValue(rule.MatchPhases, phase) ||
			(classifier.messagePattern != nil && classifier.messagePattern.MatchString(message)) {
			return rule
		}
	}
	return nil
}

func matchesOpsAlertClassifierValue(values []string, actual string) bool {
	return slices.ContainsFunc(values, func(value string) bool {
		return strings.TrimSpace(value) != "" && strings.EqualFold(value, actual)
	})
}
