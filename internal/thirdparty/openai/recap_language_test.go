package openai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"text/template"

	"github.com/nekomeowww/insights-bot/pkg/i18n"
	goopenai "github.com/sashabaranov/go-openai"
	"github.com/stretchr/testify/require"
	"go.uber.org/ratelimit"
)

func TestRecapPromptsMapCanonicalLanguages(t *testing.T) {
	tests := []struct {
		name     string
		code     string
		expected string
	}{
		{name: "english", code: i18n.LanguageEnglish, expected: "English"},
		{name: "traditional chinese", code: i18n.LanguageTraditionalChinese, expected: "Traditional Chinese (Taiwan)"},
		{name: "simplified chinese", code: i18n.LanguageSimplifiedChinese, expected: "Simplified Chinese"},
		{name: "empty defaults to english", code: "", expected: "English"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var (
				mu       sync.Mutex
				requests []goopenai.ChatCompletionRequest
			)

			server := httptest.NewServer(streamChatCompletions(func(writer http.ResponseWriter, request *http.Request) {
				var payload goopenai.ChatCompletionRequest

				require.NoError(t, json.NewDecoder(request.Body).Decode(&payload))

				mu.Lock()
				requests = append(requests, payload)
				mu.Unlock()

				content := "## Topic\n\n- Summary {{tg-ref:1}}"
				if payload.Model == "condensed-model" {
					content = "**Topic**: single-line overview."
				}

				writer.Header().Set("Content-Type", "application/json")
				_, err := writer.Write(condensedCompletionBody(payload.Model, content))
				require.NoError(t, err)
			}))
			t.Cleanup(server.Close)

			config := goopenai.DefaultConfig("test-secret")
			config.BaseURL = server.URL + "/v1"
			testClient := &OpenAIClient{
				modelName:                    "recap-model",
				modelNameBackup:              "recap-model",
				sarcasticCondensedModelName:  "condensed-model",
				defaultSummarizationLanguage: "Simplified Chinese",
				recapFactCheckEnabled:        false,
				client:                       goopenai.NewClientWithConfig(config),
				logger:                       client.logger,
				limiter:                      ratelimit.New(1000),
			}

			ctx := context.Background()
			_, err := testClient.SummarizeChatHistories(ctx, "msgId:1: Alice sent: hi", tt.code)
			require.NoError(t, err)

			_, err = testClient.MergeChatHistoriesRecaps(ctx, []string{"## A\n\n- a {{tg-ref:1}}"}, tt.code)
			require.NoError(t, err)

			_, err = testClient.SarcasticCondense(ctx, "[1] Alice: hi", tt.code)
			require.NoError(t, err)

			mu.Lock()
			defer mu.Unlock()
			require.Len(t, requests, 3)

			// Detailed recap uses mapped language name.
			detailed := requests[0]
			require.Len(t, detailed.Messages, 3)
			require.Contains(t, detailed.Messages[1].Content, "The output language should be "+tt.expected+".")
			require.NotRegexp(t, gatewayWebTriggers, detailed.Messages[2].Content)
			require.NotRegexp(t, gatewayCodeTriggers, detailed.Messages[2].Content)

			// Merge recap uses mapped language name.
			merged := requests[1]
			require.Len(t, merged.Messages, 3)
			require.Contains(t, merged.Messages[1].Content, "The output language should be "+tt.expected+".")
			require.NotRegexp(t, gatewayWebTriggers, merged.Messages[2].Content)
			require.NotRegexp(t, gatewayCodeTriggers, merged.Messages[2].Content)

			// Condensed recap enforces mapped language in system and final turns without web triggers.
			condensed := requests[2]
			require.Len(t, condensed.Messages, 3)
			require.Contains(t, condensed.Messages[0].Content, tt.expected)
			require.Contains(t, condensed.Messages[2].Content, tt.expected)
			require.NotRegexp(t, gatewayWebTriggers, condensed.Messages[2].Content)
			require.NotRegexp(t, gatewayCodeTriggers, condensed.Messages[2].Content)
		})
	}
}

func TestSarcasticCondenseEnforcesLanguageAcrossCustomPromptOverrides(t *testing.T) {
	origSystemPrompt := SarcasticCondensedSystemPrompt
	origUserPrompt := SarcasticCondensedUserPrompt

	t.Cleanup(func() {
		SarcasticCondensedSystemPrompt = origSystemPrompt
		SarcasticCondensedUserPrompt = origUserPrompt
	})

	SetSarcasticCondensedSystemPrompt("Custom condensed editor. Always write in Japanese.")
	SetSarcasticCondensedUserPrompt("Custom chat input:\n{{ .ChatHistory }}")
	require.IsType(t, &template.Template{}, SarcasticCondensedUserPrompt)

	var (
		mu       sync.Mutex
		requests []goopenai.ChatCompletionRequest
	)

	server := httptest.NewServer(streamChatCompletions(func(writer http.ResponseWriter, request *http.Request) {
		var payload goopenai.ChatCompletionRequest

		require.NoError(t, json.NewDecoder(request.Body).Decode(&payload))

		mu.Lock()
		requests = append(requests, payload)
		mu.Unlock()

		writer.Header().Set("Content-Type", "application/json")
		_, err := writer.Write(condensedCompletionBody(payload.Model, "**Overview**: single paragraph."))
		require.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	config := goopenai.DefaultConfig("test-secret")
	config.BaseURL = server.URL + "/v1"
	testClient := &OpenAIClient{
		sarcasticCondensedModelName: "condensed-model",
		recapFactCheckEnabled:       false,
		client:                      goopenai.NewClientWithConfig(config),
		logger:                      client.logger,
		limiter:                     ratelimit.New(1000),
	}

	_, err := testClient.SarcasticCondense(context.Background(), "[1] Alice: hello", i18n.LanguageTraditionalChinese)
	require.NoError(t, err)

	_, err = testClient.SarcasticCondense(context.Background(), "[1] Alice: hello", i18n.LanguageEnglish)
	require.NoError(t, err)

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, requests, 2)

	for idx, expected := range []string{"Traditional Chinese (Taiwan)", "English"} {
		req := requests[idx]
		require.Len(t, req.Messages, 3)
		require.Contains(t, req.Messages[0].Content, "Custom condensed editor.")
		require.Contains(t, req.Messages[0].Content, expected)
		require.Contains(t, req.Messages[1].Content, "Custom chat input:")
		require.Contains(t, req.Messages[2].Content, expected)
		require.NotRegexp(t, gatewayWebTriggers, req.Messages[2].Content)
		require.NotRegexp(t, gatewayCodeTriggers, req.Messages[2].Content)
	}
}

func TestSarcasticCondenseCheckRepairPreservesTargetLanguage(t *testing.T) {
	tests := []struct {
		code     string
		expected string
	}{
		{code: i18n.LanguageEnglish, expected: "English"},
		{code: i18n.LanguageTraditionalChinese, expected: "Traditional Chinese (Taiwan)"},
		{code: i18n.LanguageSimplifiedChinese, expected: "Simplified Chinese"},
	}

	for _, tt := range tests {
		t.Run(tt.code, func(t *testing.T) {
			var (
				mu           sync.Mutex
				checkRequest *goopenai.ChatCompletionRequest
			)

			server := httptest.NewServer(streamChatCompletions(func(writer http.ResponseWriter, request *http.Request) {
				var payload goopenai.ChatCompletionRequest

				require.NoError(t, json.NewDecoder(request.Body).Decode(&payload))

				content := "Line 1\nLine 2"
				if payload.Model == "check-model" {
					mu.Lock()
					copied := payload
					checkRequest = &copied
					mu.Unlock()

					content = "**Repaired**: single-line overview."
				}

				writer.Header().Set("Content-Type", "application/json")
				_, err := writer.Write(condensedCompletionBody(payload.Model, content))
				require.NoError(t, err)
			}))
			t.Cleanup(server.Close)

			config := goopenai.DefaultConfig("test-secret")
			config.BaseURL = server.URL + "/v1"
			testClient := &OpenAIClient{
				sarcasticCondensedModelName: "condensed-model",
				checkModelName:              "check-model",
				client:                      goopenai.NewClientWithConfig(config),
				logger:                      client.logger,
				limiter:                     ratelimit.New(1000),
			}

			repaired, err := testClient.SarcasticCondense(context.Background(), "[1] Alice: hello", tt.code)
			require.NoError(t, err)
			require.Equal(t, "**Repaired**: single-line overview.", repaired)

			mu.Lock()
			defer mu.Unlock()
			require.NotNil(t, checkRequest)
			require.Len(t, checkRequest.Messages, 3)
			require.NotContains(t, checkRequest.Messages[0].Content, "Simplified Chinese stays Simplified Chinese")
			require.Contains(t, checkRequest.Messages[1].Content, tt.expected)
			require.Contains(t, checkRequest.Messages[2].Content, tt.expected)
			require.NotRegexp(t, gatewayWebTriggers, checkRequest.Messages[2].Content)
			require.NotRegexp(t, gatewayCodeTriggers, checkRequest.Messages[2].Content)
		})
	}
}
