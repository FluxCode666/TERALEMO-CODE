package handler

import (
	"errors"
	"net/http"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/gemini"
	"github.com/Wei-Shaw/sub2api/internal/pkg/imagecompat"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *OpenAIGatewayHandler) ImagePlatformImages(c *gin.Context) {
	c.Request = c.Request.WithContext(service.WithResolvedTargetPlatform(c.Request.Context(), service.PlatformImage))
	h.Images(c)
}

// ImagePlatformGeminiNative serves the native Gemini protocol for image groups:
// POST /v1beta/models/{model}:generateContent
// POST /v1beta/models/{model}:streamGenerateContent
// POST /v1beta/models/{model}:predict (Imagen)
// Only Gemini-protocol image accounts of the group are scheduled.
func (h *OpenAIGatewayHandler) ImagePlatformGeminiNative(c *gin.Context) {
	c.Set(geminiVideoErrorFormatKey, true)
	c.Request = c.Request.WithContext(service.WithResolvedTargetPlatform(c.Request.Context(), service.PlatformImage))
	model, action, err := parseGeminiModelAction(strings.TrimPrefix(c.Param("modelAction"), "/"))
	if err != nil {
		googleError(c, http.StatusNotFound, err.Error())
		return
	}
	// The model is placed in the upstream URL path.
	if !service.IsSafeGeminiModelPathSegment(model) {
		googleError(c, http.StatusBadRequest, "Invalid model in URL")
		return
	}
	alt := c.Query("alt")
	h.handleImagesRequest(c, func(body []byte) (*service.OpenAIImagesRequest, error) {
		return service.ParseGeminiNativeImageRequest(model, action, alt, body)
	})
}

// ImagePlatformGeminiModels lists the models of the group's Gemini-protocol
// image accounts in Gemini format: GET /v1beta/models
func (h *OpenAIGatewayHandler) ImagePlatformGeminiModels(c *gin.Context) {
	apiKey, ok := middleware.GetAPIKeyFromContext(c)
	if !ok || apiKey == nil {
		googleError(c, http.StatusUnauthorized, "Invalid API key")
		return
	}
	c.JSON(http.StatusOK, gemini.ModelsListResponse{Models: h.imagePlatformGeminiModels(c, apiKey)})
}

// ImagePlatformGeminiModel returns one model: GET /v1beta/models/{model}
func (h *OpenAIGatewayHandler) ImagePlatformGeminiModel(c *gin.Context) {
	apiKey, ok := middleware.GetAPIKeyFromContext(c)
	if !ok || apiKey == nil {
		googleError(c, http.StatusUnauthorized, "Invalid API key")
		return
	}
	name := "models/" + strings.TrimPrefix(strings.TrimSpace(c.Param("model")), "models/")
	for _, model := range h.imagePlatformGeminiModels(c, apiKey) {
		if model.Name == name {
			c.JSON(http.StatusOK, model)
			return
		}
	}
	googleError(c, http.StatusNotFound, "Model not found for this image group")
}

func (h *OpenAIGatewayHandler) imagePlatformGeminiModels(c *gin.Context, apiKey *service.APIKey) []gemini.Model {
	models := make([]gemini.Model, 0)
	for _, model := range h.gatewayService.GeminiNativeImageModels(c.Request.Context(), apiKey) {
		if apiKey.Group != nil && apiKey.Group.ModelAllowlistEnabled() && !apiKey.Group.ModelAllowlist.Allows(model.ID) {
			continue
		}
		models = append(models, gemini.Model{
			Name:                       "models/" + model.ID,
			DisplayName:                model.ID,
			SupportedGenerationMethods: model.Methods,
		})
	}
	return models
}

func writeImageCompatErrorResponse(c *gin.Context, err error) bool {
	var typed *imagecompat.Error
	if !errors.As(err, &typed) || typed == nil {
		return false
	}
	if c.GetBool(geminiVideoErrorFormatKey) {
		googleErrorWithType(c, typed.HTTPStatus, typed.Type, typed.Code, typed.Message)
		service.MarkResponseCommitted(c)
		return true
	}
	c.Header("Content-Type", "application/json")
	c.Data(typed.HTTPStatus, "application/json", typed.OpenAIErrorBody())
	service.MarkResponseCommitted(c)
	return true
}
