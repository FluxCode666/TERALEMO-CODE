package imagecompat

import (
	"net/http"
	"strings"
)

// Native Gemini requests are sent by clients in Google's own request shape
// (generateContent / Imagen predict). The gateway forwards the body instead of
// converting it, so this file only validates the billed resolution tier, counts
// the returned images and classifies upstream errors.

const (
	nativeGeminiLabel = "the Gemini generateContent API"
	nativeImagenLabel = "the Gemini Imagen predict API"
)

// NormalizeGeminiModelName strips a leading "models/" and validates the name
// so it can be placed in /v1beta/models/{model}:{action}.
func NormalizeGeminiModelName(model string) (string, *Error) {
	return validateGeminiModel(model)
}

// IsImagenModel reports whether model is served by Imagen :predict.
func IsImagenModel(model string) bool {
	return isImagenModel(model)
}

// NativeGeminiImageTier returns the resolution tier a native generateContent
// request produces on model. imageSize is generationConfig.imageConfig.imageSize
// ("" means the model default, 1K). A tier the model cannot produce returns 400,
// matching the explicit-tier rule of the OpenAI-compatible entry.
func NativeGeminiImageTier(model, imageSize string) (string, *Error) {
	return nativeTier(nativeGeminiLabel, "generationConfig.imageConfig.imageSize", imageSize, geminiCapsForModel(normalizeGeminiModel(model)).imageSizes)
}

// NativeImagenTier is NativeGeminiImageTier for Imagen parameters.sampleImageSize.
func NativeImagenTier(model, sampleImageSize string) (string, *Error) {
	return nativeTier(nativeImagenLabel, "parameters.sampleImageSize", sampleImageSize, imagenImageSizes(normalizeGeminiModel(model)))
}

func nativeTier(label, param, value string, supported []string) (string, *Error) {
	if len(supported) == 0 {
		supported = []string{tier1K}
	}
	var tier string
	switch strings.ToUpper(strings.TrimSpace(value)) {
	case "":
		return tier1K, nil
	case tier1K:
		tier = tier1K
	case tier2K:
		tier = tier2K
	case tier4K:
		tier = tier4K
	default:
		return "", invalidParam(param, errorCodeInvalidValue, "%s must be one of 1K, 2K or 4K, got %q", param, strings.TrimSpace(value))
	}
	if !containsString(supported, tier) {
		return "", invalidParam(param, errorCodeUnsupportedParam,
			"%s %s is not supported by the selected model on %s (supported: %s)", param, tier, label, strings.Join(supported, ", "))
	}
	return tier, nil
}

// CountNativeGenerateContentImages counts the final (non-thought) images of a
// successful generateContent response. A response without images returns the
// same content-policy / no-image errors as the OpenAI-compatible entry, so it is
// never billed.
func CountNativeGenerateContentImages(statusCode int, body []byte) (int, *Error) {
	images, _, err := parseGeminiGenerateContent(statusCode, body)
	if err != nil {
		return 0, err
	}
	return len(images), nil
}

// CountNativePredictImages counts the unfiltered images of an Imagen response.
func CountNativePredictImages(statusCode int, body []byte) (int, *Error) {
	images, err := parseImagenPredict(statusCode, body)
	if err != nil {
		return 0, err
	}
	return len(images), nil
}

// ConvertNativeUpstreamError classifies an upstream error for a request whose
// body was written by the client. Gemini 400 INVALID_ARGUMENT messages echo
// client-supplied field names, so their text must never mark the account as
// failed (a client could otherwise send {"api_key":1} to cool accounts down).
// Only Google's structured reason identifies an invalid key; other 400s are
// client errors. Every other status keeps the normal classification.
func ConvertNativeUpstreamError(statusCode int, body []byte) *Error {
	if statusCode != http.StatusBadRequest {
		return ConvertUpstreamError(ProtocolGemini, statusCode, body)
	}
	info := parseUpstreamErrorBody(body)
	for _, reason := range info.reasons {
		switch strings.ToUpper(strings.TrimSpace(reason)) {
		case "API_KEY_INVALID", "API_KEY_EXPIRED", "API_KEY_SERVICE_BLOCKED":
			return upstreamError(http.StatusBadGateway, "upstream_auth_failed",
				"Gemini upstream account is unavailable (authentication or permission failure); please retry later or contact the administrator",
				true, statusCode)
		}
	}
	// FAILED_PRECONDITION is set by Google for account-level conditions such as
	// unsupported regions or missing billing; clients cannot choose it.
	if strings.EqualFold(strings.TrimSpace(info.status), "FAILED_PRECONDITION") {
		return upstreamError(http.StatusBadGateway, "upstream_account_unavailable",
			"Gemini upstream account is unavailable (region, billing or quota restriction); please retry later or contact the administrator",
			true, statusCode)
	}
	detail := sanitizeMessage(info.message)
	message := "Gemini upstream rejected the request"
	if detail != "" {
		message += ": " + detail
	}
	return invalidUpstreamRequest(statusCode, "upstream_invalid_request", message)
}
