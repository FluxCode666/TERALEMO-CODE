package service

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

// RecordGeminiInteractionUsage is shared by create, SSE, polling and recovery. The
// claim expires after a worker crash. The durable billing ID also covers a crash
// between applying the charge and marking the resource as billed.
func (s *GeminiAPIResourceService) RecordGeminiInteractionUsage(ctx context.Context, gateway *GatewayService, record *GeminiAPIResource, usage *GeminiInteractionUsage, input *RecordUsageInput) error {
	if record.UsageBilled || usage == nil {
		return nil
	}
	result := input.Result
	result.RequestID = GeminiInteractionUsageRequestID(record.PublicID)
	result.Model, result.UpstreamModel = record.Model, record.UpstreamModel
	result.Usage = usage.ClaudeUsage
	result.ImageCount, result.SearchCount = usage.ImageCount, usage.SearchCount
	result.ImageSize, _ = record.Metadata["image_size"].(string)
	result.ImageInputSize = result.ImageSize
	result.Stream, _ = record.Metadata["stream"].(bool)
	if level, _ := record.Metadata["thinking_level"].(string); level != "" {
		result.ReasoningEffort = &level
	}
	input.ChannelUsageFields = record.ChannelUsage
	input.RequestPayloadHash, _ = record.Metadata["payload_hash"].(string)
	if !record.CreatedAt.IsZero() {
		input.PricingAt = record.CreatedAt
	}
	if subID, _ := record.Metadata["subscription_id"].(string); subID != "" && (input.Subscription == nil || strconv.FormatInt(input.Subscription.ID, 10) != subID) {
		id, err := strconv.ParseInt(subID, 10, 64)
		if err != nil || gateway.userSubRepo == nil {
			return errors.New("cannot load original Gemini subscription")
		}
		input.Subscription, err = gateway.userSubRepo.GetByIDIncludeDeleted(ctx, id)
		if err != nil {
			return err
		}
	} else if subID == "" {
		input.Subscription = nil
	}
	if record.ID > 0 {
		claimed, err := s.ClaimInteractionBilling(ctx, record.ID)
		if err != nil || !claimed {
			return err
		}
	}
	err := gateway.RecordUsage(ctx, input)
	if record.ID == 0 {
		return err
	}
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return errors.Join(err, s.repo.FinishInteractionBilling(finishCtx, record.ID, err == nil))
}

// Pending rows survive restarts and clients that never fetch a background result.
func (s *GeminiAPIResourceService) pollInteractions(ctx context.Context) {
	if s.gateway == nil || s.keys == nil {
		return
	}
	batchCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	records, err := s.repo.PendingInteractions(batchCtx, 32)
	if err != nil {
		if ctx.Err() == nil {
			logger.L().Warn("gemini.pending_interactions_failed", zap.Error(err))
		}
		return
	}
	for _, record := range records {
		if batchCtx.Err() != nil {
			return
		}
		if err := s.pollInteraction(batchCtx, record); err != nil && ctx.Err() == nil {
			logger.L().Warn("gemini.interaction_settlement_failed", zap.Int64("resource_id", record.ID), zap.Error(err))
		}
	}
}

func (s *GeminiAPIResourceService) pollInteraction(parent context.Context, record *GeminiAPIResource) error {
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	account, err := s.settlementAccount(ctx, record.AccountID)
	if err != nil || account == nil {
		return err
	}
	headers := http.Header{"Accept": {"application/json"}}
	if revision, _ := record.Metadata["revision"].(string); revision != "" {
		headers.Set("Api-Revision", revision)
	}
	resp, err := s.compat.DoGeminiAIStudioHTTP(ctx, account, http.MethodGet, "/v1beta/interactions/"+record.UpstreamID, nil, headers, nil, 0)
	if err != nil {
		return errors.New("could not retrieve upstream interaction")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone {
		return s.Forget(ctx, record)
	}
	if resp.StatusCode != http.StatusOK {
		return errors.New("upstream interaction polling failed")
	}
	data, err := readUpstreamResponseBodyLimited(resp.Body, resolveUpstreamResponseReadLimit(s.compat.cfg))
	if err != nil {
		return err
	}
	status := gjson.GetBytes(data, "status").String()
	if !GeminiInteractionUsageReady(status) {
		return nil
	}
	if id := gjson.GetBytes(data, "id").String(); id != record.UpstreamID {
		return errors.New("upstream interaction id mismatch")
	}
	key, err := s.keys.GetByIDForAuth(ctx, record.APIKeyID)
	if err != nil {
		return err
	}
	if key == nil || key.ID != record.APIKeyID || key.User == nil || key.User.ID != record.UserID || key.GroupID == nil || *key.GroupID != record.GroupID {
		return errors.New("interaction owner changed")
	}
	usage := ExtractGeminiInteractionUsage(data)
	if usage == nil {
		if status != "completed" {
			return s.repo.FinishInteractionBilling(ctx, record.ID, true)
		}
		usage = &GeminiInteractionUsage{}
	}
	return s.RecordGeminiInteractionUsage(ctx, s.gateway, record, usage, &RecordUsageInput{
		Result: &ForwardResult{UpstreamResponseModel: gjson.GetBytes(data, "model").String(), Duration: time.Since(record.CreatedAt)},
		APIKey: key, User: key.User, Account: account, APIKeyService: s.keys, QuotaPlatform: PlatformGemini,
		InboundEndpoint: "/v1beta/interactions", UpstreamEndpoint: "/v1beta/interactions",
	})
}

// GeminiInteractionUsageReady includes a paused turn whose continuation creates a new interaction.
func GeminiInteractionUsageReady(status string) bool {
	return GeminiInteractionStatusIsTerminal(status) || status == "requires_action" || status == "requires_continuation"
}

// SettleBeforeDelete retrieves the final usage while the upstream interaction still exists.
// A live interaction or a concurrent billing claim must be retried before deleting.
func (s *GeminiAPIResourceService) SettleBeforeDelete(ctx context.Context, record *GeminiAPIResource) (bool, error) {
	if record.UsageBilled {
		return true, nil
	}
	if s.keys == nil || s.gateway == nil {
		return false, errors.New("gemini settlement unavailable")
	}
	if err := s.pollInteraction(ctx, record); err != nil {
		return false, err
	}
	current, err := s.repo.GetForOwner(ctx, record.APIKeyID, record.ResourceType, record.PublicID)
	if err != nil {
		return false, err
	}
	return current.ID == record.ID && current.UsageBilled, nil
}
