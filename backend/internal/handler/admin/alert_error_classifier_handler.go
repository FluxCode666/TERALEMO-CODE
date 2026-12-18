package admin

import (
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

const invalidAlertErrorClassifierRequest = "invalid alert error classifier request body"

type AlertErrorClassifierHandler struct {
	service *service.OpsAlertErrorClassifierService
}

func NewAlertErrorClassifierHandler(classifiers *service.OpsAlertErrorClassifierService) *AlertErrorClassifierHandler {
	return &AlertErrorClassifierHandler{service: classifiers}
}

func (h *AlertErrorClassifierHandler) List(ctx *gin.Context) {
	classifiers, err := h.service.List(ctx.Request.Context())
	if !response.ErrorFrom(ctx, err) {
		response.Success(ctx, gin.H{"classifiers": classifiers})
	}
}

func (h *AlertErrorClassifierHandler) Create(ctx *gin.Context) {
	var input *service.OpsAlertErrorClassifier
	if !decodeAlertNotifyRequest(ctx, &input, invalidAlertErrorClassifierRequest) {
		return
	}
	if input == nil {
		response.BadRequest(ctx, invalidAlertErrorClassifierRequest)
		return
	}
	classifier, err := h.service.Create(ctx.Request.Context(), *input)
	if !response.ErrorFrom(ctx, err) {
		response.Success(ctx, gin.H{"classifier": classifier})
	}
}

func (h *AlertErrorClassifierHandler) Update(ctx *gin.Context) {
	id, ok := parseAlertErrorClassifierID(ctx)
	if !ok {
		return
	}
	var input *service.OpsAlertErrorClassifier
	if !decodeAlertNotifyRequest(ctx, &input, invalidAlertErrorClassifierRequest) {
		return
	}
	if input == nil {
		response.BadRequest(ctx, invalidAlertErrorClassifierRequest)
		return
	}
	classifier, err := h.service.Update(ctx.Request.Context(), id, *input)
	if !response.ErrorFrom(ctx, err) {
		response.Success(ctx, gin.H{"classifier": classifier})
	}
}

func (h *AlertErrorClassifierHandler) Delete(ctx *gin.Context) {
	id, ok := parseAlertErrorClassifierID(ctx)
	if ok && !response.ErrorFrom(ctx, h.service.Delete(ctx.Request.Context(), id)) {
		response.Success(ctx, gin.H{"success": true})
	}
}

func (h *AlertErrorClassifierHandler) Reorder(ctx *gin.Context) {
	var input struct {
		IDs []int64 `json:"ids"`
	}
	if !decodeAlertNotifyRequest(ctx, &input, invalidAlertErrorClassifierRequest) {
		return
	}
	classifiers, err := h.service.Reorder(ctx.Request.Context(), input.IDs)
	if !response.ErrorFrom(ctx, err) {
		response.Success(ctx, gin.H{"classifiers": classifiers})
	}
}

func (h *AlertErrorClassifierHandler) Test(ctx *gin.Context) {
	var input *service.OpsAlertErrorClassifierTestInput
	if !decodeAlertNotifyRequest(ctx, &input, invalidAlertErrorClassifierRequest) {
		return
	}
	if input == nil {
		response.BadRequest(ctx, invalidAlertErrorClassifierRequest)
		return
	}
	result, err := h.service.Test(ctx.Request.Context(), *input)
	if !response.ErrorFrom(ctx, err) {
		response.Success(ctx, result)
	}
}

func parseAlertErrorClassifierID(ctx *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(ctx.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		response.BadRequest(ctx, "invalid alert error classifier id")
		return 0, false
	}
	return id, true
}
