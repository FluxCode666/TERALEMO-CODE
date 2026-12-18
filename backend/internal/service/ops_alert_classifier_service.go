package service

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const OpsAlertErrorClassifierLimit = 100

var ErrOpsAlertErrorClassifierLimit = alertErrorClassifierBadRequest("at most 100 alert error classifiers are allowed")

var ErrOpsAlertErrorClassifierNotFound = infraerrors.NotFound("ALERT_ERROR_CLASSIFIER_NOT_FOUND", "alert error classifier not found")

type OpsAlertErrorClassifier struct {
	ID                  int64     `json:"id"`
	Name                string    `json:"name"`
	Description         string    `json:"description"`
	Severity            string    `json:"severity"`
	IsIntercept         bool      `json:"is_intercept"`
	Priority            int       `json:"priority"`
	Enabled             bool      `json:"enabled"`
	MatchMessagePattern string    `json:"match_message_pattern"`
	MatchErrTypes       []string  `json:"match_err_types"`
	MatchStatusCodes    []int     `json:"match_status_codes"`
	MatchPhases         []string  `json:"match_phases"`
	CreatedAt           time.Time `json:"created_at"`
	UpdatedAt           time.Time `json:"updated_at"`
}

type OpsAlertErrorClassifierTestInput struct {
	ErrType    string `json:"err_type"`
	Message    string `json:"message"`
	StatusCode int    `json:"status_code"`
	Phase      string `json:"phase"`
}

type OpsAlertErrorClassifierTestResult struct {
	Matched    bool                     `json:"matched"`
	Classifier *OpsAlertErrorClassifier `json:"classifier"`
	Checked    int                      `json:"checked"`
}

type OpsAlertErrorClassifierService struct {
	opsRepo OpsRepository
}

func NewOpsAlertErrorClassifierService(opsRepo OpsRepository) *OpsAlertErrorClassifierService {
	return &OpsAlertErrorClassifierService{opsRepo: opsRepo}
}

func (svc *OpsAlertErrorClassifierService) List(ctx context.Context) ([]*OpsAlertErrorClassifier, error) {
	return svc.opsRepo.ListAlertErrorClassifiers(ctx)
}

// Create ignores any client-supplied priority: a new rule always goes last in
// match order, so it can never shadow the rules the operator already ordered.
func (svc *OpsAlertErrorClassifierService) Create(ctx context.Context, classifier OpsAlertErrorClassifier) (*OpsAlertErrorClassifier, error) {
	classifier.Priority = 0
	if err := validateOpsAlertErrorClassifier(&classifier); err != nil {
		return nil, err
	}
	classifiers, err := svc.List(ctx)
	if err != nil {
		return nil, err
	}
	if len(classifiers) >= OpsAlertErrorClassifierLimit {
		return nil, ErrOpsAlertErrorClassifierLimit
	}
	if len(classifiers) > 0 {
		// List is ordered by priority ASC, so the tail carries the highest priority.
		if last := classifiers[len(classifiers)-1]; last != nil && last.Priority > 0 {
			classifier.Priority = last.Priority + 10
		}
	}
	return svc.opsRepo.CreateAlertErrorClassifier(ctx, &classifier)
}

// Update preserves the stored priority. Ordering is owned by Reorder, so a
// payload that omits priority (e.g. a toggle of the enabled switch) must not
// silently reset the rule to the front of the match order.
func (svc *OpsAlertErrorClassifierService) Update(ctx context.Context, id int64, classifier OpsAlertErrorClassifier) (*OpsAlertErrorClassifier, error) {
	classifier.ID = id
	if err := validateOpsAlertErrorClassifier(&classifier); err != nil {
		return nil, err
	}
	stored, err := svc.List(ctx)
	if err != nil {
		return nil, err
	}
	current := findOpsAlertErrorClassifier(stored, id)
	if current == nil {
		return nil, ErrOpsAlertErrorClassifierNotFound
	}
	classifier.Priority = current.Priority
	return svc.opsRepo.UpdateAlertErrorClassifier(ctx, &classifier)
}

func findOpsAlertErrorClassifier(classifiers []*OpsAlertErrorClassifier, id int64) *OpsAlertErrorClassifier {
	for _, classifier := range classifiers {
		if classifier != nil && classifier.ID == id {
			return classifier
		}
	}
	return nil
}

func (svc *OpsAlertErrorClassifierService) Delete(ctx context.Context, id int64) error {
	return svc.opsRepo.DeleteAlertErrorClassifier(ctx, id)
}

func (svc *OpsAlertErrorClassifierService) Reorder(ctx context.Context, ids []int64) ([]*OpsAlertErrorClassifier, error) {
	if ids == nil || len(ids) > OpsAlertErrorClassifierLimit {
		return nil, alertErrorClassifierBadRequest("ids must be an array of at most 100 classifier ids")
	}
	if err := svc.opsRepo.ReorderAlertErrorClassifiers(ctx, ids); err != nil {
		return nil, err
	}
	return svc.List(ctx)
}

func (svc *OpsAlertErrorClassifierService) Test(ctx context.Context, input OpsAlertErrorClassifierTestInput) (OpsAlertErrorClassifierTestResult, error) {
	rules, err := svc.List(ctx)
	if err != nil {
		return OpsAlertErrorClassifierTestResult{}, err
	}
	compiled := compileOpsAlertErrorClassifiers(rules)
	matched := matchOpsAlertError(compiled, input.ErrType, input.Message, input.StatusCode, input.Phase)
	return OpsAlertErrorClassifierTestResult{Matched: matched != nil, Classifier: matched, Checked: len(compiled)}, nil
}

func alertErrorClassifierBadRequest(message string) error {
	return infraerrors.BadRequest("ALERT_ERROR_CLASSIFIER_INVALID", message)
}

func validateOpsAlertErrorClassifier(classifier *OpsAlertErrorClassifier) error {
	classifier.Name = strings.TrimSpace(classifier.Name)
	if classifier.Name == "" || utf8.RuneCountInString(classifier.Name) > 100 {
		return alertErrorClassifierBadRequest("name must contain 1 to 100 characters")
	}
	if utf8.RuneCountInString(classifier.Description) > 500 {
		return alertErrorClassifierBadRequest("description must contain at most 500 characters")
	}
	classifier.Severity = strings.ToUpper(classifier.Severity)
	switch classifier.Severity {
	case "P0", "P1", "P2":
	default:
		return alertErrorClassifierBadRequest("severity must be P0, P1, or P2")
	}
	if classifier.Priority < 0 {
		return alertErrorClassifierBadRequest("priority must not be negative")
	}
	if utf8.RuneCountInString(classifier.MatchMessagePattern) > 1000 {
		return alertErrorClassifierBadRequest("match_message_pattern must contain at most 1000 characters")
	}
	if classifier.MatchMessagePattern != "" {
		if _, err := compileOpsAlertErrorPattern(classifier.MatchMessagePattern); err != nil {
			return alertErrorClassifierBadRequest("match_message_pattern must be a valid RE2 expression")
		}
	}
	if err := validateOpsAlertClassifierStrings("match_err_types", classifier.MatchErrTypes, 64); err != nil {
		return err
	}
	if len(classifier.MatchStatusCodes) > 20 {
		return alertErrorClassifierBadRequest("match_status_codes must contain at most 20 items")
	}
	for _, code := range classifier.MatchStatusCodes {
		if code < 100 || code > 599 {
			return alertErrorClassifierBadRequest("match_status_codes items must be between 100 and 599")
		}
	}
	if err := validateOpsAlertClassifierStrings("match_phases", classifier.MatchPhases, 32); err != nil {
		return err
	}
	if len(classifier.MatchMessagePattern) == 0 && len(classifier.MatchErrTypes) == 0 && len(classifier.MatchStatusCodes) == 0 && len(classifier.MatchPhases) == 0 {
		return alertErrorClassifierBadRequest("at least one match condition is required")
	}
	return nil
}

func validateOpsAlertClassifierStrings(field string, values []string, maxChars int) error {
	if len(values) > 20 {
		return alertErrorClassifierBadRequest(field + " must contain at most 20 items")
	}
	for _, value := range values {
		if strings.TrimSpace(value) == "" {
			return alertErrorClassifierBadRequest(field + " items must not be blank")
		}
		if utf8.RuneCountInString(value) > maxChars {
			return alertErrorClassifierBadRequest(fmt.Sprintf("%s items must contain at most %d characters", field, maxChars))
		}
	}
	return nil
}
