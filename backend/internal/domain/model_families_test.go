package domain

import (
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestModelFamilyPattern(t *testing.T) {
	tests := map[string]string{
		"claude-opus-4-6":                 "claude",
		"us.anthropic.claude-opus-4-6-v1": "claude",
		"anthropic/claude-sonnet-5":       "claude",
		"gpt-5.4":                         "gpt",
		"o3":                              "gpt",
		"o1-mini":                         "gpt",
		"codex-auto-review":               "gpt",
		"gemini-2.5-pro":                  "gemini",
		"veo-3.0-generate-001":            "gemini",
		"grok-4.5":                        "grok",
		"k3-256k":                         "kimi",
		"moonshot-v1-8k":                  "kimi",
		"glm-5":                           "glm",
		"deepseek-r1-distill-qwen-32b":    "deepseek",
		"MiniMax-M3":                      "minimax",
		"qwen3-235b-a22b":                 "qwen",
		"doubao-seedance-1-0-pro":         "doubao",
		"meta/llama-3.3-70b-instruct":     "llama",
		"open-mixtral-8x7b":               "mistral",
		"jev-latest":                      "jev",
		"tab_flash_lite_preview":          "other",
		"my-gpt-clone":                    "other",
		"":                                "other",
	}
	ids := []string{ModelFamilyOther}
	for _, spec := range ModelFamilies() {
		ids = append(ids, spec.ID)
	}
	for model, want := range tests {
		var got []string
		for _, id := range ids {
			pattern, negate, ok := ModelFamilyPattern(id)
			require.True(t, ok, id)
			if regexp.MustCompile(pattern).MatchString(strings.ToLower(model)) != negate {
				got = append(got, id)
			}
		}
		require.Equal(t, []string{want}, got, model)
	}

	require.False(t, IsModelFamily("unknown"))
	require.False(t, IsModelFamily(""))
}

func TestFrontendModelFamiliesInSync(t *testing.T) {
	got, err := os.ReadFile("../../../frontend/src/constants/modelFamilies.json")
	if errors.Is(err, os.ErrNotExist) {
		t.Skip("frontend sources not available")
	}
	require.NoError(t, err)
	want, err := json.Marshal(ModelFamilies())
	require.NoError(t, err)
	require.JSONEq(t, string(want), string(got))
}
