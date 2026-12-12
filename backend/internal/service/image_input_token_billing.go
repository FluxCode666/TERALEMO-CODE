package service

import (
	"context"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"go.uber.org/zap"
)

// imageInputTokenCost prices the input side (prompt, reference images and
// conversation history) of an image request at the model's token price, using
// the token rate multiplier. Token pricing configured on the group or channel
// for the model wins; otherwise the model price table is used, upstream model
// first because public aliases rarely carry token prices. Returns nil when no
// token price is known, so the request is still billed per image.
func (s *OpenAIGatewayService) imageInputTokenCost(ctx context.Context, apiKey *APIKey, result *OpenAIForwardResult, billingModels []string, tokens UsageTokens, multiplier float64) *CostBreakdown {
	input := UsageTokens{InputTokens: tokens.InputTokens, CacheReadTokens: tokens.CacheReadTokens}
	if s == nil || s.billingService == nil || result == nil || (input.InputTokens <= 0 && input.CacheReadTokens <= 0) {
		return nil
	}
	candidates := usageBillingModelCandidates(result.UpstreamModel, billingModels...)
	if apiKey != nil && apiKey.Group != nil {
		for _, model := range candidates {
			resolved := s.resolveOpenAIChannelPricing(ctx, model, apiKey)
			if resolved == nil || resolved.Mode != BillingModeToken {
				continue
			}
			gid := apiKey.Group.ID
			cost, err := s.billingService.CalculateCostUnified(CostInput{
				Ctx: ctx, Model: model, GroupID: &gid, Group: apiKey.Group, Tokens: input,
				RateMultiplier: multiplier, Resolver: s.resolver, Resolved: resolved,
			})
			if err == nil {
				return cost
			}
		}
	}
	for _, model := range candidates {
		if cost, err := s.billingService.CalculateCost(model, input, multiplier); err == nil {
			return cost
		}
	}
	logger.L().With(
		zap.String("component", "service.openai_gateway"),
		zap.Strings("billing_models", candidates),
	).Warn("image_input_tokens.pricing_missing_bill_images_only")
	return nil
}

// addImageInputTokenCost adds the token cost to the per-image cost. The
// billing mode stays "image".
func addImageInputTokenCost(cost, tokenCost *CostBreakdown) {
	if cost == nil || tokenCost == nil {
		return
	}
	cost.InputCost += tokenCost.InputCost
	cost.ImageInputCost += tokenCost.ImageInputCost
	cost.CacheReadCost += tokenCost.CacheReadCost
	cost.CacheCreationCost += tokenCost.CacheCreationCost
	cost.TotalCost += tokenCost.TotalCost
	cost.ActualCost += tokenCost.ActualCost
}
