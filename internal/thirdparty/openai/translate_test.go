package openai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nekomeowww/insights-bot/internal/configs"
	"github.com/nekomeowww/insights-bot/pkg/i18n"
	goopenai "github.com/sashabaranov/go-openai"
	"github.com/stretchr/testify/require"
)

type decodedTranslationPayload struct {
	Model    string                           `json:"model"`
	Messages []goopenai.ChatCompletionMessage `json:"messages"`
}

type capturedTranslationRequest struct {
	Raw     map[string]any
	Decoded decodedTranslationPayload
}

func decodeCapturedRequest(t *testing.T, request *http.Request) capturedTranslationRequest {
	t.Helper()

	body, err := io.ReadAll(request.Body)
	require.NoError(t, err)

	var raw map[string]any

	require.NoError(t, json.Unmarshal(body, &raw))

	var decoded decodedTranslationPayload

	require.NoError(t, json.Unmarshal(body, &decoded))

	return capturedTranslationRequest{
		Raw:     raw,
		Decoded: decoded,
	}
}

func mustMarshalTranslationJSON(t *testing.T, condensed string, detailedParts []string) string {
	t.Helper()

	encoded, err := json.Marshal(map[string]any{
		"condensed":      condensed,
		"detailed_parts": detailedParts,
	})
	require.NoError(t, err)

	return string(encoded)
}

func assertGemini35WireContract(t *testing.T, captured capturedTranslationRequest, label string) {
	t.Helper()

	require.Equal(t, true, captured.Raw["stream"], "%s must stream", label)

	streamOptions, ok := captured.Raw["stream_options"].(map[string]any)
	require.True(t, ok, "%s must include stream_options", label)
	require.Equal(t, true, streamOptions["include_usage"], "%s must request stream usage", label)

	for _, forbidden := range []string{"temperature", "top_p", "top_k", "reasoning_effort"} {
		_, present := captured.Raw[forbidden]
		require.False(t, present, "%s must omit %s on wire JSON", label, forbidden)
	}

	require.Len(t, captured.Decoded.Messages, 3, "%s must use system + content user + final user turn", label)
	require.Equal(t, goopenai.ChatMessageRoleSystem, captured.Decoded.Messages[0].Role, label)
	require.Equal(t, goopenai.ChatMessageRoleUser, captured.Decoded.Messages[1].Role, label)
	require.Equal(t, goopenai.ChatMessageRoleUser, captured.Decoded.Messages[2].Role, label)

	finalTurn := captured.Decoded.Messages[2].Content
	require.NotRegexp(t, gatewayWebTriggers, finalTurn, "%s final turn must not trigger gateway web search", label)
	require.NotRegexp(t, gatewayCodeTriggers, finalTurn, "%s final turn must not trigger gateway code tools", label)
}

func TestTranslateRecapStreamsStructuredPayloadAndVerifiesWithCheckModel(t *testing.T) {
	var mutex sync.Mutex

	captured := make([]capturedTranslationRequest, 0, 2)

	translatedCondensed := "**部署與測試**方面，@alice 在討論 `go test` 時提到 " + chatWithEveryTrigger + "，大家確認上線沒問題。"
	translatedPart1 := "## 部署進度\n\n- @alice 執行了 `go test` 並整理伺服器資料 {{tg-ref:1,2}}\n- 團隊確認功能已上線 {{tg-ref:5}}"
	translatedPart2 := "## 後續規劃\n\n- @bob 負責下週影片介面調整 {{tg-ref:8}}"

	server := httptest.NewServer(streamChatCompletions(func(writer http.ResponseWriter, request *http.Request) {
		require.Equal(t, "/v1/chat/completions", request.URL.Path)

		req := decodeCapturedRequest(t, request)

		mutex.Lock()
		captured = append(captured, req)
		mutex.Unlock()

		var responseModel string

		switch req.Decoded.Model {
		case configs.DefaultRecapTranslationModelName:
			responseModel = "resolved-gemini-3.5-flash-lite"
		case "check-model":
			responseModel = "resolved-check-model"
		default:
			t.Fatalf("unexpected model requested: %s", req.Decoded.Model)
		}

		writer.Header().Set("Content-Type", "application/json")
		_, err := writer.Write(condensedCompletionBody(
			responseModel,
			mustMarshalTranslationJSON(t, translatedCondensed, []string{translatedPart1, translatedPart2}),
		))
		require.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	cli, err := NewClient(false)(NewClientParams{
		Config: &configs.Config{
			OpenAI: configs.SectionOpenAI{
				Host:           server.URL,
				Secret:         "test-secret",
				ModelName:      "recap-primary",
				CheckModelName: "check-model",
			},
		},
		Logger: client.logger,
	})
	require.NoError(t, err)
	require.Equal(t, "gemini-3.5-flash-lite", cli.GetRecapTranslationModelName())

	trace := &TranslationExecutionTrace{}
	ctx, cancel := context.WithTimeout(WithTranslationExecutionTrace(context.Background(), trace), 10*time.Second)
	t.Cleanup(cancel)

	result, err := cli.TranslateRecap(ctx, RecapTranslationRequest{
		SourceLanguage: i18n.LanguageEnglish,
		TargetLanguage: i18n.LanguageTraditionalChinese,
		Condensed:      "**Deployment and tests**: @alice mentioned " + chatWithEveryTrigger + " while running `go test`, and everyone agreed the release looks good.",
		DetailedParts: []string{
			"## Deployment\n\n- @alice ran `go test` and organized server data {{tg-ref:1,2}}\n- The team confirmed the rollout {{tg-ref:5}}",
			"## Next steps\n\n- @bob will adjust the video interface next week {{tg-ref:8}}",
		},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, i18n.LanguageTraditionalChinese, result.TargetLanguage)
	require.Equal(t, translatedCondensed, result.Condensed)
	require.Equal(t, []string{translatedPart1, translatedPart2}, result.DetailedParts)

	mutex.Lock()
	defer mutex.Unlock()

	require.Len(t, captured, 2)

	genReq := captured[0]
	checkReq := captured[1]

	assertGemini35WireContract(t, genReq, "translation generation")
	assertGemini35WireContract(t, checkReq, "translation check")

	require.Equal(t, "gemini-3.5-flash-lite", genReq.Decoded.Model)
	require.Contains(t, genReq.Decoded.Messages[1].Content, chatWithEveryTrigger)
	require.NotContains(t, genReq.Decoded.Messages[2].Content, chatWithEveryTrigger)
	require.Contains(t, genReq.Decoded.Messages[0].Content, "Taiwan")
	require.Contains(t, genReq.Decoded.Messages[0].Content, "{{tg-ref:...}}")

	responseFormat, ok := genReq.Raw["response_format"].(map[string]any)
	require.True(t, ok, "translation generation must request structured json_schema output")
	require.Equal(t, "json_schema", responseFormat["type"])

	require.Equal(t, "check-model", checkReq.Decoded.Model)
	require.Contains(t, checkReq.Decoded.Messages[1].Content, chatWithEveryTrigger)
	require.NotContains(t, checkReq.Decoded.Messages[2].Content, chatWithEveryTrigger)
	require.Contains(t, checkReq.Decoded.Messages[1].Content, "{{tg-ref:1,2}}")

	require.Equal(t, "gemini-3.5-flash-lite", trace.Generation.PrimaryModel)
	require.Equal(t, "resolved-gemini-3.5-flash-lite", trace.Generation.PrimaryUsedModel)
	require.False(t, trace.Generation.PrimaryFailed)
	require.False(t, trace.Generation.BackupUsed)
	require.True(t, trace.Check.Attempted)
	require.True(t, trace.Check.Succeeded)
	require.Empty(t, trace.Check.FailureReason)
	require.Equal(t, "check-model", trace.Check.Generation.PrimaryModel)
	require.Equal(t, "resolved-check-model", trace.Check.Generation.PrimaryUsedModel)
	require.False(t, trace.Check.Generation.PrimaryFailed)
	require.False(t, trace.Check.Generation.BackupUsed)
}

func TestTranslateRecapSelectsIdiomaticGuidancePerTargetLanguage(t *testing.T) {
	cases := []struct {
		name              string
		sourceLanguage    string
		targetLanguage    string
		expectedFragments []string
		translatedSummary string
		translatedDetail  string
	}{
		{
			name:              "Taiwanese Traditional Chinese",
			sourceLanguage:    i18n.LanguageEnglish,
			targetLanguage:    i18n.LanguageTraditionalChinese,
			expectedFragments: []string{"zh-TW", "Taiwan"},
			translatedSummary: "**版本更新**：團隊確認今晚部署。",
			translatedDetail:  "## 更新\n\n- 確認今晚部署 {{tg-ref:1}}",
		},
		{
			name:              "Mainland Simplified Chinese",
			sourceLanguage:    i18n.LanguageEnglish,
			targetLanguage:    i18n.LanguageSimplifiedChinese,
			expectedFragments: []string{"zh-CN", "Mainland"},
			translatedSummary: "**版本更新**：团队确认今晚部署。",
			translatedDetail:  "## 更新\n\n- 确认今晚部署 {{tg-ref:1}}",
		},
		{
			name:              "Fluent English",
			sourceLanguage:    i18n.LanguageTraditionalChinese,
			targetLanguage:    i18n.LanguageEnglish,
			expectedFragments: []string{"en", "English"},
			translatedSummary: "**Release update**: the team confirmed tonight's deployment.",
			translatedDetail:  "## Release\n\n- Confirmed tonight's deployment {{tg-ref:1}}",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var generationSystemPrompt string

			server := httptest.NewServer(streamChatCompletions(func(writer http.ResponseWriter, request *http.Request) {
				req := decodeCapturedRequest(t, request)
				if req.Decoded.Model == "gemini-3.5-flash-lite" {
					generationSystemPrompt = req.Decoded.Messages[0].Content
				}

				writer.Header().Set("Content-Type", "application/json")
				_, err := writer.Write(condensedCompletionBody(
					req.Decoded.Model,
					mustMarshalTranslationJSON(t, tc.translatedSummary, []string{tc.translatedDetail}),
				))
				require.NoError(t, err)
			}))
			t.Cleanup(server.Close)

			cli, err := NewClient(false)(NewClientParams{
				Config: &configs.Config{
					OpenAI: configs.SectionOpenAI{
						Host:           server.URL,
						Secret:         "test-secret",
						CheckModelName: "check-model",
					},
				},
				Logger: client.logger,
			})
			require.NoError(t, err)

			result, err := cli.TranslateRecap(context.Background(), RecapTranslationRequest{
				SourceLanguage: tc.sourceLanguage,
				TargetLanguage: tc.targetLanguage,
				Condensed:      "**Release**: confirmed tonight.",
				DetailedParts:  []string{"## Release\n\n- Confirmed tonight {{tg-ref:1}}"},
			})
			require.NoError(t, err)
			require.Equal(t, tc.targetLanguage, result.TargetLanguage)
			require.Equal(t, tc.translatedSummary, result.Condensed)
			require.Equal(t, []string{tc.translatedDetail}, result.DetailedParts)

			for _, fragment := range tc.expectedFragments {
				require.Contains(t, generationSystemPrompt, fragment)
			}
		})
	}
}

func newTranslationTestClient(serverURL string, configure func(*OpenAIClient)) *OpenAIClient {
	config := goopenai.DefaultConfig("test-secret")
	config.BaseURL = serverURL + "/v1"

	cli := &OpenAIClient{
		modelName:                 "recap-primary",
		recapTranslationModelName: "trans-primary",
		checkModelName:            "check-model",
		client:                    goopenai.NewClientWithConfig(config),
		logger:                    client.logger,
	}
	if configure != nil {
		configure(cli)
	}

	return cli
}

func TestTranslateRecapFallsBackThroughBackupModelsSequentially(t *testing.T) {
	var mutex sync.Mutex

	requestedModels := make([]string, 0, 4)

	translatedCondensed := "**部署確認**：備援翻譯模型完成摘要。"
	translatedDetail := "## 部署\n\n- 備援翻譯保留連結 {{tg-ref:3}}"

	server := httptest.NewServer(streamChatCompletions(func(writer http.ResponseWriter, request *http.Request) {
		req := decodeCapturedRequest(t, request)

		mutex.Lock()
		requestedModels = append(requestedModels, req.Decoded.Model)
		mutex.Unlock()

		switch req.Decoded.Model {
		case "trans-primary":
			writeCondensedError(t, writer, http.StatusTooManyRequests, "primary rate limited")
		case "trans-backup-1":
			writer.Header().Set("Content-Type", "application/json")
			_, err := writer.Write(condensedCompletionBody("resolved-backup-1", "not valid json"))
			require.NoError(t, err)
		case "trans-backup-2":
			writer.Header().Set("Content-Type", "application/json")
			_, err := writer.Write(condensedCompletionBody(
				"resolved-trans-backup-2",
				mustMarshalTranslationJSON(t, translatedCondensed, []string{translatedDetail}),
			))
			require.NoError(t, err)
		case "check-model":
			writer.Header().Set("Content-Type", "application/json")
			_, err := writer.Write(condensedCompletionBody(
				"resolved-check-model",
				mustMarshalTranslationJSON(t, translatedCondensed, []string{translatedDetail}),
			))
			require.NoError(t, err)
		default:
			t.Fatalf("unexpected model requested: %s", req.Decoded.Model)
		}
	}))
	t.Cleanup(server.Close)

	cli := newTranslationTestClient(server.URL, func(c *OpenAIClient) {
		c.recapTranslationModelBackup = normalizeModelList("trans-primary, trans-backup-1, trans-backup-2, trans-backup-3")
	})

	trace := &TranslationExecutionTrace{}
	result, err := cli.TranslateRecap(
		WithTranslationExecutionTrace(context.Background(), trace),
		RecapTranslationRequest{
			SourceLanguage: i18n.LanguageEnglish,
			TargetLanguage: i18n.LanguageTraditionalChinese,
			Condensed:      "**Deployment**: confirmed by the team.",
			DetailedParts:  []string{"## Deployment\n\n- Confirmed with link {{tg-ref:3}}"},
		},
	)
	require.NoError(t, err)
	require.Equal(t, translatedCondensed, result.Condensed)
	require.Equal(t, []string{translatedDetail}, result.DetailedParts)

	mutex.Lock()
	defer mutex.Unlock()

	require.Equal(t, []string{"trans-primary", "trans-backup-1", "trans-backup-2", "check-model"}, requestedModels)
	require.True(t, trace.Generation.PrimaryFailed)
	require.Contains(t, trace.Generation.PrimaryFailureReason, "429")
	require.Empty(t, trace.Generation.PrimaryUsedModel)
	require.True(t, trace.Generation.BackupUsed)
	require.True(t, trace.Generation.BackupSucceeded)
	require.Empty(t, trace.Generation.BackupFailureReason)
	require.Equal(t, "trans-backup-2", trace.Generation.BackupRequestedModel)
	require.Equal(t, "resolved-trans-backup-2", trace.Generation.BackupUsedModel)
	require.True(t, trace.Check.Attempted)
	require.True(t, trace.Check.Succeeded)
	require.Equal(t, "resolved-check-model", trace.Check.Generation.PrimaryUsedModel)
}

func TestTranslateRecapEnforcesBoundedTimeoutAndFallsBackToBackup(t *testing.T) {
	var mutex sync.Mutex

	requestedModels := make([]string, 0, 3)

	translatedCondensed := "**逾時切換**：主模型逾時後由備援接手。"
	translatedDetail := "## 備援\n\n- 備援模型快速回應 {{tg-ref:2}}"

	server := httptest.NewServer(streamChatCompletions(func(writer http.ResponseWriter, request *http.Request) {
		req := decodeCapturedRequest(t, request)

		mutex.Lock()
		requestedModels = append(requestedModels, req.Decoded.Model)
		mutex.Unlock()

		if req.Decoded.Model == "trans-primary" {
			<-request.Context().Done()
			return
		}

		writer.Header().Set("Content-Type", "application/json")
		_, err := writer.Write(condensedCompletionBody(
			"resolved-"+req.Decoded.Model,
			mustMarshalTranslationJSON(t, translatedCondensed, []string{translatedDetail}),
		))
		require.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	cli := newTranslationTestClient(server.URL, func(c *OpenAIClient) {
		c.recapTranslationModelBackup = "trans-backup"
		c.translationRequestTimeout = 120 * time.Millisecond
	})

	trace := &TranslationExecutionTrace{}
	// Deliberately pass context.Background() without a caller deadline so the
	// client's bounded per-attempt timeout must bound the hung primary call.
	result, err := cli.TranslateRecap(
		WithTranslationExecutionTrace(context.Background(), trace),
		RecapTranslationRequest{
			SourceLanguage: i18n.LanguageEnglish,
			TargetLanguage: i18n.LanguageTraditionalChinese,
			Condensed:      "**Timeout fallback**: backup took over.",
			DetailedParts:  []string{"## Fallback\n\n- Backup replied promptly {{tg-ref:2}}"},
		},
	)
	require.NoError(t, err)
	require.Equal(t, translatedCondensed, result.Condensed)
	require.Equal(t, []string{translatedDetail}, result.DetailedParts)

	mutex.Lock()
	defer mutex.Unlock()

	require.Equal(t, []string{"trans-primary", "trans-backup", "check-model"}, requestedModels)
	require.True(t, trace.Generation.PrimaryFailed)
	require.Contains(t, trace.Generation.PrimaryFailureReason, context.DeadlineExceeded.Error())
	require.True(t, trace.Generation.BackupUsed)
	require.True(t, trace.Generation.BackupSucceeded)
	require.Equal(t, "trans-backup", trace.Generation.BackupRequestedModel)
	require.Equal(t, "resolved-trans-backup", trace.Generation.BackupUsedModel)
}

func TestRecapTranslationCheckRequestTimeoutDefaultsToTenMinutes(t *testing.T) {
	require.Equal(t, 10*time.Minute, (&OpenAIClient{}).recapTranslationCheckRequestTimeout())
	require.Equal(t, 90*time.Second, (&OpenAIClient{}).recapTranslationRequestTimeout())
}

func TestTranslateRecapCheckUsesItsOwnTimeout(t *testing.T) {
	translatedCondensed := "**校對耗時**：校對模型思考較久仍由主模型完成。"
	translatedDetail := "## 校對\n\n- 校對模型慢慢回應 {{tg-ref:4}}"

	newServer := func(t *testing.T, requestedModels *[]string, mutex *sync.Mutex) *httptest.Server {
		server := httptest.NewServer(streamChatCompletions(func(writer http.ResponseWriter, request *http.Request) {
			req := decodeCapturedRequest(t, request)

			mutex.Lock()
			*requestedModels = append(*requestedModels, req.Decoded.Model)
			mutex.Unlock()

			if req.Decoded.Model == "check-model" {
				select {
				case <-time.After(300 * time.Millisecond):
				case <-request.Context().Done():
					return
				}
			}

			writer.Header().Set("Content-Type", "application/json")
			_, err := writer.Write(condensedCompletionBody(
				"resolved-"+req.Decoded.Model,
				mustMarshalTranslationJSON(t, translatedCondensed, []string{translatedDetail}),
			))
			require.NoError(t, err)
		}))
		t.Cleanup(server.Close)

		return server
	}

	request := RecapTranslationRequest{
		SourceLanguage: i18n.LanguageEnglish,
		TargetLanguage: i18n.LanguageTraditionalChinese,
		Condensed:      "**Slow check**: the check model thinks for a while.",
		DetailedParts:  []string{"## Check\n\n- The check model answers slowly {{tg-ref:4}}"},
	}

	t.Run("slow check outlives the generation timeout", func(t *testing.T) {
		var mutex sync.Mutex

		requestedModels := make([]string, 0, 2)
		server := newServer(t, &requestedModels, &mutex)

		cli := newTranslationTestClient(server.URL, func(c *OpenAIClient) {
			c.checkModelNameBackup = "check-backup"
			c.translationRequestTimeout = 100 * time.Millisecond
			c.translationCheckRequestTimeout = 5 * time.Second
		})

		trace := &TranslationExecutionTrace{}
		result, err := cli.TranslateRecap(WithTranslationExecutionTrace(context.Background(), trace), request)
		require.NoError(t, err)
		require.Equal(t, []string{translatedDetail}, result.DetailedParts)

		mutex.Lock()
		defer mutex.Unlock()

		require.Equal(t, []string{"trans-primary", "check-model"}, requestedModels)
		require.False(t, trace.Check.Generation.PrimaryFailed)
		require.False(t, trace.Check.Generation.BackupUsed)
		require.Equal(t, "resolved-check-model", trace.Check.Generation.PrimaryUsedModel)
	})

	t.Run("check timeout still bounds a hung check", func(t *testing.T) {
		var mutex sync.Mutex

		requestedModels := make([]string, 0, 3)
		server := newServer(t, &requestedModels, &mutex)

		cli := newTranslationTestClient(server.URL, func(c *OpenAIClient) {
			c.checkModelNameBackup = "check-backup"
			c.translationRequestTimeout = 5 * time.Second
			c.translationCheckRequestTimeout = 100 * time.Millisecond
		})

		trace := &TranslationExecutionTrace{}
		result, err := cli.TranslateRecap(WithTranslationExecutionTrace(context.Background(), trace), request)
		require.NoError(t, err)
		require.Equal(t, []string{translatedDetail}, result.DetailedParts)

		mutex.Lock()
		defer mutex.Unlock()

		require.Equal(t, []string{"trans-primary", "check-model", "check-backup"}, requestedModels)
		require.True(t, trace.Check.Generation.PrimaryFailed)
		require.Contains(t, trace.Check.Generation.PrimaryFailureReason, context.DeadlineExceeded.Error())
		require.True(t, trace.Check.Generation.BackupSucceeded)
		require.Equal(t, "check-backup", trace.Check.Generation.BackupRequestedModel)
	})
}

func TestTranslateRecapStopsWithoutBackupWhenParentContextCanceled(t *testing.T) {
	var mutex sync.Mutex

	requestedModels := make([]string, 0, 1)

	ctx, cancel := context.WithCancel(context.Background())

	server := httptest.NewServer(streamChatCompletions(func(writer http.ResponseWriter, request *http.Request) {
		req := decodeCapturedRequest(t, request)

		mutex.Lock()
		requestedModels = append(requestedModels, req.Decoded.Model)
		mutex.Unlock()

		cancel()
		<-request.Context().Done()
	}))
	t.Cleanup(server.Close)

	cli := newTranslationTestClient(server.URL, func(c *OpenAIClient) {
		c.recapTranslationModelBackup = "trans-backup"
		c.translationRequestTimeout = 5 * time.Second
	})

	trace := &TranslationExecutionTrace{}
	result, err := cli.TranslateRecap(
		WithTranslationExecutionTrace(ctx, trace),
		RecapTranslationRequest{
			SourceLanguage: i18n.LanguageEnglish,
			TargetLanguage: i18n.LanguageTraditionalChinese,
			Condensed:      "**Cancel test**: stop immediately.",
			DetailedParts:  []string{"## Cancel\n\n- Stop {{tg-ref:1}}"},
		},
	)
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, result)

	mutex.Lock()
	defer mutex.Unlock()

	require.Equal(t, []string{"trans-primary"}, requestedModels)
	require.True(t, trace.Generation.PrimaryFailed)
	require.False(t, trace.Generation.BackupUsed)
	require.False(t, trace.Check.Attempted)
}

func TestTranslateRecapFailsCleanlyWhenAllTranslationModelsFail(t *testing.T) {
	var mutex sync.Mutex

	requestedModels := make([]string, 0, 3)

	server := httptest.NewServer(streamChatCompletions(func(writer http.ResponseWriter, request *http.Request) {
		req := decodeCapturedRequest(t, request)

		mutex.Lock()
		requestedModels = append(requestedModels, req.Decoded.Model)
		mutex.Unlock()

		switch req.Decoded.Model {
		case "trans-primary":
			writeCondensedError(t, writer, http.StatusInternalServerError, "primary crashed")
		case "trans-backup-1":
			writer.Header().Set("Content-Type", "application/json")
			_, err := writer.Write(condensedCompletionBody("resolved-backup-1", "   "))
			require.NoError(t, err)
		case "trans-backup-2":
			writer.Header().Set("Content-Type", "application/json")
			_, err := writer.Write([]byte(`{"id":"chatcmpl-test","object":"chat.completion","created":1730000000,"model":"resolved-backup-2","choices":[{"index":0,"message":{"role":"assistant","content":"{\"condensed\":\"cut off\","},"finish_reason":"length"}],"usage":{"prompt_tokens":4,"completion_tokens":5,"total_tokens":9}}`))
			require.NoError(t, err)
		default:
			t.Fatalf("unexpected model requested: %s", req.Decoded.Model)
		}
	}))
	t.Cleanup(server.Close)

	cli := newTranslationTestClient(server.URL, func(c *OpenAIClient) {
		c.recapTranslationModelBackup = "trans-backup-1, trans-backup-2"
	})

	trace := &TranslationExecutionTrace{}
	result, err := cli.TranslateRecap(
		WithTranslationExecutionTrace(context.Background(), trace),
		RecapTranslationRequest{
			SourceLanguage: i18n.LanguageEnglish,
			TargetLanguage: i18n.LanguageTraditionalChinese,
			Condensed:      "**Failure path**: all translation models fail.",
			DetailedParts:  []string{"## Failure\n\n- Every model failed {{tg-ref:1}}"},
		},
	)
	require.ErrorContains(t, err, "cut off by output limit")
	require.Nil(t, result)

	mutex.Lock()
	defer mutex.Unlock()

	require.Equal(t, []string{"trans-primary", "trans-backup-1", "trans-backup-2"}, requestedModels)
	require.True(t, trace.Generation.PrimaryFailed)
	require.True(t, trace.Generation.BackupUsed)
	require.False(t, trace.Generation.BackupSucceeded)
	require.Contains(t, trace.Generation.BackupFailureReason, "cut off by output limit")
	require.False(t, trace.Check.Attempted)
}

func TestTranslateRecapCheckModelRepairsBrokenMarkdownAndRestoresMarkers(t *testing.T) {
	var checkUserContent string

	repairedCondensed := "**系統升級**：@alice 確認 API 與資料庫測試都已通過。"
	repairedPart := "## 系統升級\n\n- @alice 跑完 `go test` 並確認沒問題 {{tg-ref:1,2}}\n- 群友同意今晚發布 {{tg-ref:4}}"

	server := httptest.NewServer(streamChatCompletions(func(writer http.ResponseWriter, request *http.Request) {
		req := decodeCapturedRequest(t, request)

		writer.Header().Set("Content-Type", "application/json")

		switch req.Decoded.Model {
		case "trans-primary":
			// Deliberately broken draft: multiline + HTML in condensed, raw HTML +
			// code fence + dropped {{tg-ref:4}} in detailed part.
			brokenDraft := mustMarshalTranslationJSON(
				t,
				"<b>系統升級</b>\n@alice 確認測試通過。",
				[]string{"<details><summary>升級</summary>\n\n```go\nfmt.Println()\n```\n- @alice 跑完 `go test` {{tg-ref:1,2}}\n- 群友同意今晚發布\n</details>"},
			)
			_, err := writer.Write(condensedCompletionBody("resolved-trans-primary", brokenDraft))
			require.NoError(t, err)
		case "check-model":
			checkUserContent = req.Decoded.Messages[1].Content
			// Also verify outer ```json fencing on the check model's JSON envelope is tolerated.
			repairedEnvelope := "```json\n" + mustMarshalTranslationJSON(t, repairedCondensed, []string{repairedPart}) + "\n```"
			_, err := writer.Write(condensedCompletionBody("resolved-check-model", repairedEnvelope))
			require.NoError(t, err)
		default:
			t.Fatalf("unexpected model requested: %s", req.Decoded.Model)
		}
	}))
	t.Cleanup(server.Close)

	cli := newTranslationTestClient(server.URL, nil)
	trace := &TranslationExecutionTrace{}

	result, err := cli.TranslateRecap(
		WithTranslationExecutionTrace(context.Background(), trace),
		RecapTranslationRequest{
			SourceLanguage: i18n.LanguageEnglish,
			TargetLanguage: i18n.LanguageTraditionalChinese,
			Condensed:      "**Upgrade**: @alice confirmed API and DB tests passed.",
			DetailedParts: []string{
				"## Upgrade\n\n- @alice ran `go test` cleanly {{tg-ref:1,2}}\n- Members agreed to ship tonight {{tg-ref:4}}",
			},
		},
	)
	require.NoError(t, err)
	require.Equal(t, repairedCondensed, result.Condensed)
	require.Equal(t, []string{repairedPart}, result.DetailedParts)

	// Confirm the check model received both the source recap and detected issue hints.
	var checkInput struct {
		DetectedIssues []string `json:"detected_issues"`
	}

	require.NoError(t, json.Unmarshal([]byte(checkUserContent), &checkInput))
	require.NotEmpty(t, checkInput.DetectedIssues)

	joinedIssues := ""
	for _, issue := range checkInput.DetectedIssues {
		joinedIssues += issue + "\n"
	}

	require.Contains(t, joinedIssues, "not a single line")
	require.Contains(t, joinedIssues, "disallowed raw HTML")
	require.Contains(t, joinedIssues, "code fence")
	require.Contains(t, joinedIssues, "{{tg-ref:4}}")

	require.False(t, trace.Generation.PrimaryFailed)
	require.Equal(t, "resolved-trans-primary", trace.Generation.PrimaryUsedModel)
	require.True(t, trace.Check.Attempted)
	require.True(t, trace.Check.Succeeded)
	require.Equal(t, "resolved-check-model", trace.Check.Generation.PrimaryUsedModel)
}

func TestTranslateRecapFallsBackThroughCheckModelBackupOnInvalidOutput(t *testing.T) {
	var mutex sync.Mutex

	requestedModels := make([]string, 0, 3)

	validCondensed := "**上線進度**：備援檢查模型修復了格式。"
	validDetail := "## 上線\n\n- 確認資料表與索引完成 {{tg-ref:7}}"

	server := httptest.NewServer(streamChatCompletions(func(writer http.ResponseWriter, request *http.Request) {
		req := decodeCapturedRequest(t, request)

		mutex.Lock()
		requestedModels = append(requestedModels, req.Decoded.Model)
		mutex.Unlock()

		writer.Header().Set("Content-Type", "application/json")

		switch req.Decoded.Model {
		case "trans-primary":
			_, err := writer.Write(condensedCompletionBody(
				"resolved-trans-primary",
				mustMarshalTranslationJSON(t, validCondensed, []string{"## 上線\n\n- 確認資料表完成"}),
			))
			require.NoError(t, err)
		case "check-primary":
			// Primary check still dropped {{tg-ref:7}}.
			_, err := writer.Write(condensedCompletionBody(
				"resolved-check-primary",
				mustMarshalTranslationJSON(t, validCondensed, []string{"## 上線\n\n- 確認資料表與索引完成"}),
			))
			require.NoError(t, err)
		case "check-backup":
			_, err := writer.Write(condensedCompletionBody(
				"resolved-check-backup",
				mustMarshalTranslationJSON(t, validCondensed, []string{validDetail}),
			))
			require.NoError(t, err)
		default:
			t.Fatalf("unexpected model requested: %s", req.Decoded.Model)
		}
	}))
	t.Cleanup(server.Close)

	cli := newTranslationTestClient(server.URL, func(c *OpenAIClient) {
		c.checkModelName = "check-primary"
		c.checkModelNameBackup = "check-backup"
	})

	trace := &TranslationExecutionTrace{}
	result, err := cli.TranslateRecap(
		WithTranslationExecutionTrace(context.Background(), trace),
		RecapTranslationRequest{
			SourceLanguage: i18n.LanguageEnglish,
			TargetLanguage: i18n.LanguageTraditionalChinese,
			Condensed:      "**Rollout**: backup check repaired format.",
			DetailedParts:  []string{"## Rollout\n\n- Confirmed tables and indexes {{tg-ref:7}}"},
		},
	)
	require.NoError(t, err)
	require.Equal(t, validCondensed, result.Condensed)
	require.Equal(t, []string{validDetail}, result.DetailedParts)

	mutex.Lock()
	defer mutex.Unlock()

	require.Equal(t, []string{"trans-primary", "check-primary", "check-backup"}, requestedModels)
	require.True(t, trace.Check.Attempted)
	require.True(t, trace.Check.Succeeded)
	require.True(t, trace.Check.Generation.PrimaryFailed)
	require.Contains(t, trace.Check.Generation.PrimaryFailureReason, "{{tg-ref:7}}")
	require.Empty(t, trace.Check.Generation.PrimaryUsedModel)
	require.True(t, trace.Check.Generation.BackupUsed)
	require.True(t, trace.Check.Generation.BackupSucceeded)
	require.Equal(t, "check-backup", trace.Check.Generation.BackupRequestedModel)
	require.Equal(t, "resolved-check-backup", trace.Check.Generation.BackupUsedModel)
}

func TestTranslateRecapHonorsForceCheckModelFailure(t *testing.T) {
	var mutex sync.Mutex

	requestedModels := make([]string, 0, 2)

	validCondensed := "**強制備援**：直接切換至備援檢查模型。"
	validDetail := "## 驗證\n\n- 確認備援檢查生效 {{tg-ref:9}}"

	server := httptest.NewServer(streamChatCompletions(func(writer http.ResponseWriter, request *http.Request) {
		req := decodeCapturedRequest(t, request)

		mutex.Lock()
		requestedModels = append(requestedModels, req.Decoded.Model)
		mutex.Unlock()

		writer.Header().Set("Content-Type", "application/json")
		_, err := writer.Write(condensedCompletionBody(
			"resolved-"+req.Decoded.Model,
			mustMarshalTranslationJSON(t, validCondensed, []string{validDetail}),
		))
		require.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	cli := newTranslationTestClient(server.URL, func(c *OpenAIClient) {
		c.checkModelName = "check-primary"
		c.checkModelNameBackup = "check-backup"
		c.forceCheckModelFailure = true
	})

	trace := &TranslationExecutionTrace{}
	result, err := cli.TranslateRecap(
		WithTranslationExecutionTrace(context.Background(), trace),
		RecapTranslationRequest{
			SourceLanguage: i18n.LanguageEnglish,
			TargetLanguage: i18n.LanguageTraditionalChinese,
			Condensed:      "**Forced check fallback**: switched directly to backup.",
			DetailedParts:  []string{"## Verification\n\n- Confirmed backup check works {{tg-ref:9}}"},
		},
	)
	require.NoError(t, err)
	require.Equal(t, validCondensed, result.Condensed)
	require.Equal(t, []string{validDetail}, result.DetailedParts)

	mutex.Lock()
	defer mutex.Unlock()

	require.Equal(t, []string{"trans-primary", "check-backup"}, requestedModels)
	require.True(t, trace.Check.Attempted)
	require.True(t, trace.Check.Succeeded)
	require.True(t, trace.Check.Generation.PrimaryFailed)
	require.Contains(t, trace.Check.Generation.PrimaryFailureReason, "forced failure")
	require.True(t, trace.Check.Generation.BackupUsed)
	require.True(t, trace.Check.Generation.BackupSucceeded)
	require.Equal(t, "check-backup", trace.Check.Generation.BackupRequestedModel)
	require.Equal(t, "resolved-check-backup", trace.Check.Generation.BackupUsedModel)
}

func TestTranslateRecapFailsCleanlyWhenCheckModelUnconfigured(t *testing.T) {
	called := false

	server := httptest.NewServer(streamChatCompletions(func(writer http.ResponseWriter, _ *http.Request) {
		called = true

		writeCondensedError(t, writer, http.StatusInternalServerError, "should not be called")
	}))
	t.Cleanup(server.Close)

	cli := newTranslationTestClient(server.URL, func(c *OpenAIClient) {
		c.checkModelName = ""
		c.checkModelNameBackup = "orphan-backup"
	})

	trace := &TranslationExecutionTrace{}
	result, err := cli.TranslateRecap(
		WithTranslationExecutionTrace(context.Background(), trace),
		RecapTranslationRequest{
			SourceLanguage: i18n.LanguageEnglish,
			TargetLanguage: i18n.LanguageTraditionalChinese,
			Condensed:      "**Summary**: short text.",
			DetailedParts:  []string{"## Topic\n\n- Point {{tg-ref:1}}"},
		},
	)
	require.ErrorIs(t, err, ErrCheckModelNotConfigured)
	require.Nil(t, result)
	require.False(t, called, "should fail fast without calling translation model when CHECK_MODEL is unconfigured")
	require.True(t, trace.Check.Attempted)
	require.False(t, trace.Check.Succeeded)
	require.Contains(t, trace.Check.FailureReason, "check model is not configured")
}

func TestTranslateRecapRejectsUnrepairableOutputFromCheckModel(t *testing.T) {
	cases := []struct {
		name           string
		sourceReq      RecapTranslationRequest
		checkCondensed string
		checkParts     []string
		wantErrPart    string
	}{
		{
			name: "multiline condensed",
			sourceReq: RecapTranslationRequest{
				SourceLanguage: i18n.LanguageEnglish,
				TargetLanguage: i18n.LanguageTraditionalChinese,
				Condensed:      "One line.",
				DetailedParts:  []string{"## A\n\n- B {{tg-ref:1}}"},
			},
			checkCondensed: "第一行。\n第二行。",
			checkParts:     []string{"## A\n\n- B {{tg-ref:1}}"},
			wantErrPart:    "not a single line",
		},
		{
			name: "raw HTML in detailed part",
			sourceReq: RecapTranslationRequest{
				SourceLanguage: i18n.LanguageEnglish,
				TargetLanguage: i18n.LanguageTraditionalChinese,
				Condensed:      "One line.",
				DetailedParts:  []string{"## A\n\n- B {{tg-ref:1}}"},
			},
			checkCondensed: "單行摘要。",
			checkParts:     []string{"## A\n\n- B <br> C {{tg-ref:1}}"},
			wantErrPart:    "disallowed raw HTML",
		},
		{
			name: "code fence in detailed part",
			sourceReq: RecapTranslationRequest{
				SourceLanguage: i18n.LanguageEnglish,
				TargetLanguage: i18n.LanguageTraditionalChinese,
				Condensed:      "One line.",
				DetailedParts:  []string{"## A\n\n- B {{tg-ref:1}}"},
			},
			checkCondensed: "單行摘要。",
			checkParts:     []string{"## A\n\n```text\nB\n```\n{{tg-ref:1}}"},
			wantErrPart:    "code fence",
		},
		{
			name: "missing tg-ref marker",
			sourceReq: RecapTranslationRequest{
				SourceLanguage: i18n.LanguageEnglish,
				TargetLanguage: i18n.LanguageTraditionalChinese,
				Condensed:      "One line.",
				DetailedParts:  []string{"## A\n\n- B {{tg-ref:1,2}}"},
			},
			checkCondensed: "單行摘要。",
			checkParts:     []string{"## A\n\n- B {{tg-ref:1}}"},
			wantErrPart:    "{{tg-ref:1,2}}",
		},
		{
			name: "malformed tg-ref marker",
			sourceReq: RecapTranslationRequest{
				SourceLanguage: i18n.LanguageEnglish,
				TargetLanguage: i18n.LanguageTraditionalChinese,
				Condensed:      "One line.",
				DetailedParts:  []string{"## A\n\n- B {{tg-ref:1}}"},
			},
			checkCondensed: "單行摘要。",
			checkParts:     []string{"## A\n\n- B {{tg-ref:1}} {tg-ref:2}"},
			wantErrPart:    "malformed tg-ref",
		},
		{
			name: "part count mismatch",
			sourceReq: RecapTranslationRequest{
				SourceLanguage: i18n.LanguageEnglish,
				TargetLanguage: i18n.LanguageTraditionalChinese,
				Condensed:      "One line.",
				DetailedParts:  []string{"## A\n\n- P1 {{tg-ref:1}}", "## B\n\n- P2 {{tg-ref:2}}"},
			},
			checkCondensed: "單行摘要。",
			checkParts:     []string{"## A\n\n- P1 {{tg-ref:1}}\n\n## B\n\n- P2 {{tg-ref:2}}"},
			wantErrPart:    "count mismatch",
		},
		{
			name: "invented telegram url",
			sourceReq: RecapTranslationRequest{
				SourceLanguage: i18n.LanguageEnglish,
				TargetLanguage: i18n.LanguageTraditionalChinese,
				Condensed:      "One line.",
				DetailedParts:  []string{"## A\n\n- B {{tg-ref:1}}"},
			},
			checkCondensed: "單行摘要。",
			checkParts:     []string{"## A\n\n- B [1](https://t.me/c/123/1) {{tg-ref:1}}"},
			wantErrPart:    "unexpected Telegram URL",
		},
		{
			name: "code-like working notes in detailed part",
			sourceReq: RecapTranslationRequest{
				SourceLanguage: i18n.LanguageEnglish,
				TargetLanguage: i18n.LanguageTraditionalChinese,
				Condensed:      "One line.",
				DetailedParts:  []string{"## A\n\n- B {{tg-ref:1}}"},
			},
			checkCondensed: "單行摘要。",
			checkParts:     []string{"import re\n## A\n\n- B {{tg-ref:1}}"},
			wantErrPart:    "working notes",
		},
		{
			name: "empty translated detailed part",
			sourceReq: RecapTranslationRequest{
				SourceLanguage: i18n.LanguageEnglish,
				TargetLanguage: i18n.LanguageTraditionalChinese,
				Condensed:      "One line.",
				DetailedParts:  []string{"## A\n\n- B {{tg-ref:1}}"},
			},
			checkCondensed: "單行摘要。",
			checkParts:     []string{"   "},
			wantErrPart:    "detailed_parts[0] is empty",
		},
		{
			name: "empty detailed_parts array for single-part source",
			sourceReq: RecapTranslationRequest{
				SourceLanguage: i18n.LanguageEnglish,
				TargetLanguage: i18n.LanguageTraditionalChinese,
				Condensed:      "One line.",
				DetailedParts:  []string{"## A\n\n- B {{tg-ref:1}}"},
			},
			checkCondensed: "單行摘要。",
			checkParts:     []string{},
			wantErrPart:    "detailed_parts count mismatch: got 0, want 1",
		},
		{
			name: "whitespace-only split detailed_parts for single-part source",
			sourceReq: RecapTranslationRequest{
				SourceLanguage: i18n.LanguageEnglish,
				TargetLanguage: i18n.LanguageTraditionalChinese,
				Condensed:      "One line.",
				DetailedParts:  []string{"## A\n\n- B {{tg-ref:1}}"},
			},
			checkCondensed: "單行摘要。",
			checkParts:     []string{"   ", "\n"},
			wantErrPart:    "detailed_parts[0] is empty",
		},
		{
			name: "multi-part source with extra candidate parts",
			sourceReq: RecapTranslationRequest{
				SourceLanguage: i18n.LanguageEnglish,
				TargetLanguage: i18n.LanguageTraditionalChinese,
				Condensed:      "One line.",
				DetailedParts:  []string{"## A\n\n- P1 {{tg-ref:1}}", "## B\n\n- P2 {{tg-ref:2}}"},
			},
			checkCondensed: "單行摘要。",
			checkParts:     []string{"## A\n\n- P1 {{tg-ref:1}}", "## B\n\n- P2 {{tg-ref:2}}", "## C\n\n- P3"},
			wantErrPart:    "detailed_parts count mismatch: got 3, want 2",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(streamChatCompletions(func(writer http.ResponseWriter, request *http.Request) {
				req := decodeCapturedRequest(t, request)

				writer.Header().Set("Content-Type", "application/json")
				_, err := writer.Write(condensedCompletionBody(
					req.Decoded.Model,
					mustMarshalTranslationJSON(t, tc.checkCondensed, tc.checkParts),
				))
				require.NoError(t, err)
			}))
			t.Cleanup(server.Close)

			cli := newTranslationTestClient(server.URL, nil)
			trace := &TranslationExecutionTrace{}

			result, err := cli.TranslateRecap(
				WithTranslationExecutionTrace(context.Background(), trace),
				tc.sourceReq,
			)
			require.ErrorContains(t, err, tc.wantErrPart)
			require.Nil(t, result)
			require.True(t, trace.Check.Attempted)
			require.False(t, trace.Check.Succeeded)
			require.Contains(t, trace.Check.FailureReason, tc.wantErrPart)
		})
	}
}

type testStubLimiter struct {
	takes atomic.Int32
	block <-chan struct{}
}

func (l *testStubLimiter) Take() time.Time {
	l.takes.Add(1)

	if l.block != nil {
		<-l.block
	}

	return time.Now()
}

func TestTranslateRecapUsesDedicatedTranslationLimiterIndependentOfMainLimiter(t *testing.T) {
	translatedCondensed := "**限流隔離**：翻譯走獨立限流器。"
	translatedDetail := "## 限流\n\n- 不受主限流器阻塞 {{tg-ref:1}}"

	server := httptest.NewServer(streamChatCompletions(func(writer http.ResponseWriter, request *http.Request) {
		req := decodeCapturedRequest(t, request)

		writer.Header().Set("Content-Type", "application/json")
		_, err := writer.Write(condensedCompletionBody(
			req.Decoded.Model,
			mustMarshalTranslationJSON(t, translatedCondensed, []string{translatedDetail}),
		))
		require.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	blockedMain := make(chan struct{})

	t.Cleanup(func() {
		close(blockedMain)
	})

	mainLimiter := &testStubLimiter{block: blockedMain}
	translationLimiter := &testStubLimiter{}

	cli := newTranslationTestClient(server.URL, func(c *OpenAIClient) {
		c.limiter = mainLimiter
		c.translationLimiter = translationLimiter
	})

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	t.Cleanup(cancel)

	result, err := cli.TranslateRecap(ctx, RecapTranslationRequest{
		SourceLanguage: i18n.LanguageEnglish,
		TargetLanguage: i18n.LanguageTraditionalChinese,
		Condensed:      "**Limiter isolation**: translation uses its own limiter.",
		DetailedParts:  []string{"## Limiter\n\n- Independent of main limiter {{tg-ref:1}}"},
	})
	require.NoError(t, err)
	require.Equal(t, translatedCondensed, result.Condensed)
	require.Equal(t, []string{translatedDetail}, result.DetailedParts)
	require.Zero(t, mainLimiter.takes.Load(), "TranslateRecap must never touch the main recap limiter")
	require.Equal(t, int32(2), translationLimiter.takes.Load(), "TranslateRecap must use translationLimiter for both translation and check calls")
}

func TestTranslateRecapValidatesLanguagesAndSupportsPartialInputs(t *testing.T) {
	t.Run("rejects unsupported target language", func(t *testing.T) {
		cli := newTranslationTestClient("http://127.0.0.1:1", nil)

		result, err := cli.TranslateRecap(context.Background(), RecapTranslationRequest{
			SourceLanguage: i18n.LanguageEnglish,
			TargetLanguage: "ja",
			Condensed:      "Summary.",
		})
		require.ErrorContains(t, err, "unsupported target translation language")
		require.Nil(t, result)
	})

	t.Run("rejects unsupported source language", func(t *testing.T) {
		cli := newTranslationTestClient("http://127.0.0.1:1", nil)

		result, err := cli.TranslateRecap(context.Background(), RecapTranslationRequest{
			SourceLanguage: "fr",
			TargetLanguage: i18n.LanguageEnglish,
			Condensed:      "Summary.",
		})
		require.ErrorContains(t, err, "unsupported source translation language")
		require.Nil(t, result)
	})

	t.Run("rejects empty recap input", func(t *testing.T) {
		cli := newTranslationTestClient("http://127.0.0.1:1", nil)

		result, err := cli.TranslateRecap(context.Background(), RecapTranslationRequest{
			SourceLanguage: i18n.LanguageEnglish,
			TargetLanguage: i18n.LanguageTraditionalChinese,
			Condensed:      "   ",
			DetailedParts:  []string{"  "},
		})
		require.ErrorContains(t, err, "empty")
		require.Nil(t, result)
	})

	t.Run("supports detailed-only recap without condensed", func(t *testing.T) {
		translatedDetail := "## 細節\n\n- 只有詳細段落 {{tg-ref:2}}"

		server := httptest.NewServer(streamChatCompletions(func(writer http.ResponseWriter, request *http.Request) {
			req := decodeCapturedRequest(t, request)

			writer.Header().Set("Content-Type", "application/json")
			_, err := writer.Write(condensedCompletionBody(
				req.Decoded.Model,
				mustMarshalTranslationJSON(t, "", []string{translatedDetail}),
			))
			require.NoError(t, err)
		}))
		t.Cleanup(server.Close)

		cli := newTranslationTestClient(server.URL, nil)
		result, err := cli.TranslateRecap(context.Background(), RecapTranslationRequest{
			TargetLanguage: i18n.LanguageTraditionalChinese,
			DetailedParts:  []string{"## Details\n\n- Detailed only {{tg-ref:2}}"},
		})
		require.NoError(t, err)
		require.Empty(t, result.Condensed)
		require.Equal(t, []string{translatedDetail}, result.DetailedParts)
	})

	t.Run("rejects raw HTML and markdown links inside condensed output", func(t *testing.T) {
		for _, badCondensed := range []string{
			"<b>粗體</b>摘要。",
			"查看 [連結](https://example.com) 摘要。",
			"~~~text\n摘要\n~~~",
		} {
			server := httptest.NewServer(streamChatCompletions(func(writer http.ResponseWriter, request *http.Request) {
				req := decodeCapturedRequest(t, request)

				writer.Header().Set("Content-Type", "application/json")
				_, err := writer.Write(condensedCompletionBody(
					req.Decoded.Model,
					mustMarshalTranslationJSON(t, badCondensed, []string{}),
				))
				require.NoError(t, err)
			}))

			cli := newTranslationTestClient(server.URL, nil)
			result, err := cli.TranslateRecap(context.Background(), RecapTranslationRequest{
				SourceLanguage: i18n.LanguageEnglish,
				TargetLanguage: i18n.LanguageTraditionalChinese,
				Condensed:      "Summary.",
			})

			server.Close()

			require.Error(t, err, badCondensed)
			require.Nil(t, result)
		}
	})
}

func TestTranslateRecapFailsCleanlyWhenAllCheckModelsFail(t *testing.T) {
	var mutex sync.Mutex

	requestedModels := make([]string, 0, 4)

	server := httptest.NewServer(streamChatCompletions(func(writer http.ResponseWriter, request *http.Request) {
		req := decodeCapturedRequest(t, request)

		mutex.Lock()
		requestedModels = append(requestedModels, req.Decoded.Model)
		mutex.Unlock()

		switch req.Decoded.Model {
		case "trans-primary":
			writer.Header().Set("Content-Type", "application/json")
			_, err := writer.Write(condensedCompletionBody(
				"resolved-trans",
				mustMarshalTranslationJSON(t, "單行摘要。", []string{"## 主題\n\n- 內容 {{tg-ref:1}}"}),
			))
			require.NoError(t, err)
		case "check-primary":
			writeCondensedError(t, writer, http.StatusServiceUnavailable, "check primary down")
		case "check-backup-1":
			writer.Header().Set("Content-Type", "application/json")
			_, err := writer.Write(condensedCompletionBody("resolved-check-backup-1", `{"condensed":"缺少 detailed_parts"}`))
			require.NoError(t, err)
		case "check-backup-2":
			writer.Header().Set("Content-Type", "application/json")
			_, err := writer.Write(condensedCompletionBody(
				"resolved-check-backup-2",
				mustMarshalTranslationJSON(t, "單行摘要。", []string{"## 主題\n\n- 掉了引用"}),
			))
			require.NoError(t, err)
		default:
			t.Fatalf("unexpected model requested: %s", req.Decoded.Model)
		}
	}))
	t.Cleanup(server.Close)

	cli := newTranslationTestClient(server.URL, func(c *OpenAIClient) {
		c.checkModelName = "check-primary"
		c.checkModelNameBackup = "check-backup-1, check-backup-2"
	})

	trace := &TranslationExecutionTrace{}
	result, err := cli.TranslateRecap(
		WithTranslationExecutionTrace(context.Background(), trace),
		RecapTranslationRequest{
			SourceLanguage: i18n.LanguageEnglish,
			TargetLanguage: i18n.LanguageTraditionalChinese,
			Condensed:      "Summary.",
			DetailedParts:  []string{"## Topic\n\n- Body {{tg-ref:1}}"},
		},
	)
	require.ErrorContains(t, err, "{{tg-ref:1}}")
	require.Nil(t, result)

	mutex.Lock()
	defer mutex.Unlock()

	require.Equal(t, []string{"trans-primary", "check-primary", "check-backup-1", "check-backup-2"}, requestedModels)
	require.True(t, trace.Check.Attempted)
	require.False(t, trace.Check.Succeeded)
	require.True(t, trace.Check.Generation.PrimaryFailed)
	require.True(t, trace.Check.Generation.BackupUsed)
	require.False(t, trace.Check.Generation.BackupSucceeded)
	require.Contains(t, trace.Check.Generation.BackupFailureReason, "{{tg-ref:1}}")
	require.Contains(t, trace.Check.FailureReason, "{{tg-ref:1}}")
}

func TestTranslateRecapFinalInstructionsCarryNoGatewayTriggers(t *testing.T) {
	for _, instruction := range []string{
		translateRecapFinalInstruction,
		checkRecapTranslationFinalInstruction,
	} {
		require.NotRegexp(t, gatewayWebTriggers, instruction)
		require.NotRegexp(t, gatewayCodeTriggers, instruction)
	}
}

func TestTranslateRecapMergesSplitSinglePartDraftBeforeCheckModel(t *testing.T) {
	var mutex sync.Mutex

	requestedModels := make([]string, 0, 2)

	var (
		checkEnvelopeRaw  string
		genSystemPrompt   string
		checkSystemPrompt string
	)

	sourceDetail := "## Topic 1\n\n- Build fix {{tg-ref:1,2}}\n\n" +
		"## Topic 2\n\n- Cache tuning {{tg-ref:3}}\n\n" +
		"## Topic 3\n\n- DB migration {{tg-ref:4,5}}\n\n" +
		"## Topic 4\n\n- Alert cleanup {{tg-ref:6}}\n\n" +
		"## Topic 5\n\n- Docs update {{tg-ref:7}}\n\n" +
		"## Topic 6\n\n- Release sign-off {{tg-ref:8,9}}"

	translatedCondensed := "**今日摘要**：涵蓋六項主要討論。"
	splitDraftParts := []string{
		"## 主題一\r\n\r\n- 修正建置問題 {{tg-ref:1,2}}  ",
		"## 主題二\n\n- 調整快取設定 {{tg-ref:3}}",
		"## 主題三\n\n- 資料庫遷移完成 {{tg-ref:4,5}}",
		"## 主題四\n\n- 清理舊告警規則 {{tg-ref:6}}",
		"## 主題五\n\n- 更新操作文件 {{tg-ref:7}}",
		"  ## 主題六\n\n- 確認版本上線 {{tg-ref:8,9}}",
	}
	expectedMergedDetail := "## 主題一\n\n- 修正建置問題 {{tg-ref:1,2}}\n\n" +
		"## 主題二\n\n- 調整快取設定 {{tg-ref:3}}\n\n" +
		"## 主題三\n\n- 資料庫遷移完成 {{tg-ref:4,5}}\n\n" +
		"## 主題四\n\n- 清理舊告警規則 {{tg-ref:6}}\n\n" +
		"## 主題五\n\n- 更新操作文件 {{tg-ref:7}}\n\n" +
		"## 主題六\n\n- 確認版本上線 {{tg-ref:8,9}}"

	server := httptest.NewServer(streamChatCompletions(func(writer http.ResponseWriter, request *http.Request) {
		req := decodeCapturedRequest(t, request)

		mutex.Lock()
		requestedModels = append(requestedModels, req.Decoded.Model)
		mutex.Unlock()

		writer.Header().Set("Content-Type", "application/json")

		switch req.Decoded.Model {
		case "trans-primary":
			mutex.Lock()
			genSystemPrompt = req.Decoded.Messages[0].Content
			mutex.Unlock()

			_, err := writer.Write(condensedCompletionBody(
				"resolved-trans-primary",
				mustMarshalTranslationJSON(t, translatedCondensed, splitDraftParts),
			))
			require.NoError(t, err)
		case "check-primary":
			envelopeRaw := req.Decoded.Messages[1].Content

			mutex.Lock()
			checkSystemPrompt = req.Decoded.Messages[0].Content
			checkEnvelopeRaw = envelopeRaw
			mutex.Unlock()

			var envelope recapTranslationCheckEnvelope

			require.NoError(t, json.Unmarshal([]byte(envelopeRaw), &envelope))

			// Primary check model echoes the draft it received when no issues exist.
			_, err := writer.Write(condensedCompletionBody(
				"resolved-check-primary",
				mustMarshalTranslationJSON(t, envelope.Draft.Condensed, envelope.Draft.DetailedParts),
			))
			require.NoError(t, err)
		default:
			t.Fatalf("unexpected model requested: %s", req.Decoded.Model)
		}
	}))
	t.Cleanup(server.Close)

	cli := newTranslationTestClient(server.URL, func(c *OpenAIClient) {
		c.checkModelName = "check-primary"
		c.checkModelNameBackup = "check-backup"
	})

	trace := &TranslationExecutionTrace{}
	result, err := cli.TranslateRecap(
		WithTranslationExecutionTrace(context.Background(), trace),
		RecapTranslationRequest{
			SourceLanguage: i18n.LanguageEnglish,
			TargetLanguage: i18n.LanguageTraditionalChinese,
			Condensed:      "**Summary**: six main topics covered.",
			DetailedParts:  []string{sourceDetail},
		},
	)
	require.NoError(t, err)
	require.Equal(t, translatedCondensed, result.Condensed)
	require.Equal(t, []string{expectedMergedDetail}, result.DetailedParts)

	mutex.Lock()
	defer mutex.Unlock()

	var checkInput recapTranslationCheckEnvelope

	require.NoError(t, json.Unmarshal([]byte(checkEnvelopeRaw), &checkInput))
	require.Len(t, checkInput.Draft.DetailedParts, 1)
	require.Equal(t, expectedMergedDetail, checkInput.Draft.DetailedParts[0])
	require.NotNil(t, checkInput.DetectedIssues)
	require.Empty(t, checkInput.DetectedIssues)

	for _, systemPrompt := range []string{genSystemPrompt, checkSystemPrompt} {
		require.Contains(t, systemPrompt, "##")
		require.Contains(t, systemPrompt, "single string")
		require.Contains(t, systemPrompt, "separate array elements")
	}

	require.Equal(t, []string{"trans-primary", "check-primary"}, requestedModels)
	require.True(t, trace.Check.Attempted)
	require.True(t, trace.Check.Succeeded)
	require.False(t, trace.Check.Generation.PrimaryFailed)
	require.False(t, trace.Check.Generation.BackupUsed)
}

func TestTranslateRecapMergesAndValidatesSplitSinglePartFromCheckModel(t *testing.T) {
	sourceDetail := "## Topic 1\n\n- Build fix {{tg-ref:1,2}}\n\n" +
		"## Topic 2\n\n- Cache tuning {{tg-ref:3}}\n\n" +
		"## Topic 3\n\n- DB migration {{tg-ref:4}}\n\n" +
		"## Topic 4\n\n- Release sign-off {{tg-ref:5,6}}"

	translatedCondensed := "**重點整理**：四項討論皆已整理完畢。"
	validMergedDetail := "## 主題一\n\n- 修正建置問題 {{tg-ref:1,2}}\n\n" +
		"## 主題二\n\n- 調整快取設定 {{tg-ref:3}}\n\n" +
		"## 主題三\n\n- 資料庫遷移完成 {{tg-ref:4}}\n\n" +
		"## 主題四\n\n- 確認版本上線 {{tg-ref:5,6}}"

	t.Run("valid 4-part split collapses to single part without backup", func(t *testing.T) {
		var mutex sync.Mutex

		requestedModels := make([]string, 0, 2)

		splitCheckParts := []string{
			"## 主題一\r\n\r\n- 修正建置問題 {{tg-ref:1,2}}",
			"  ## 主題二\n\n- 調整快取設定 {{tg-ref:3}}  ",
			"## 主題三\n\n- 資料庫遷移完成 {{tg-ref:4}}",
			"## 主題四\n\n- 確認版本上線 {{tg-ref:5,6}}\n",
		}

		server := httptest.NewServer(streamChatCompletions(func(writer http.ResponseWriter, request *http.Request) {
			req := decodeCapturedRequest(t, request)

			mutex.Lock()
			requestedModels = append(requestedModels, req.Decoded.Model)
			mutex.Unlock()

			writer.Header().Set("Content-Type", "application/json")

			switch req.Decoded.Model {
			case "trans-primary":
				_, err := writer.Write(condensedCompletionBody(
					"resolved-trans-primary",
					mustMarshalTranslationJSON(t, translatedCondensed, []string{validMergedDetail}),
				))
				require.NoError(t, err)
			case "check-primary":
				_, err := writer.Write(condensedCompletionBody(
					"resolved-check-primary",
					mustMarshalTranslationJSON(t, translatedCondensed, splitCheckParts),
				))
				require.NoError(t, err)
			default:
				t.Fatalf("unexpected model requested: %s", req.Decoded.Model)
			}
		}))
		t.Cleanup(server.Close)

		cli := newTranslationTestClient(server.URL, func(c *OpenAIClient) {
			c.checkModelName = "check-primary"
			c.checkModelNameBackup = "check-backup"
		})

		trace := &TranslationExecutionTrace{}
		result, err := cli.TranslateRecap(
			WithTranslationExecutionTrace(context.Background(), trace),
			RecapTranslationRequest{
				SourceLanguage: i18n.LanguageEnglish,
				TargetLanguage: i18n.LanguageTraditionalChinese,
				Condensed:      "**Highlights**: all four topics covered.",
				DetailedParts:  []string{sourceDetail},
			},
		)
		require.NoError(t, err)
		require.Equal(t, translatedCondensed, result.Condensed)
		require.Equal(t, []string{validMergedDetail}, result.DetailedParts)

		mutex.Lock()
		defer mutex.Unlock()

		require.Equal(t, []string{"trans-primary", "check-primary"}, requestedModels)
		require.True(t, trace.Check.Attempted)
		require.True(t, trace.Check.Succeeded)
		require.False(t, trace.Check.Generation.PrimaryFailed)
		require.False(t, trace.Check.Generation.BackupUsed)
	})

	invalidCases := []struct {
		name           string
		splitCheckPart []string
		wantErrPart    string
	}{
		{
			name: "dropped tg-ref marker inside split element triggers backup",
			splitCheckPart: []string{
				"## 主題一\n\n- 修正建置問題 {{tg-ref:1,2}}",
				"## 主題二\n\n- 調整快取設定 {{tg-ref:3}}",
				"## 主題三\n\n- 資料庫遷移完成",
				"## 主題四\n\n- 確認版本上線 {{tg-ref:5,6}}",
			},
			wantErrPart: "{{tg-ref:4}}",
		},
		{
			name: "disallowed raw HTML inside split element triggers backup",
			splitCheckPart: []string{
				"## 主題一\n\n- 修正建置問題 {{tg-ref:1,2}}",
				"## 主題二\n\n- 調整快取設定<br>完成 {{tg-ref:3}}",
				"## 主題三\n\n- 資料庫遷移完成 {{tg-ref:4}}",
				"## 主題四\n\n- 確認版本上線 {{tg-ref:5,6}}",
			},
			wantErrPart: "disallowed raw HTML",
		},
		{
			name: "code fence inside split element triggers backup",
			splitCheckPart: []string{
				"## 主題一\n\n- 修正建置問題 {{tg-ref:1,2}}",
				"## 主題二\n\n- 調整快取設定 {{tg-ref:3}}",
				"## 主題三\n\n```sql\nALTER TABLE t;\n```\n- 資料庫遷移完成 {{tg-ref:4}}",
				"## 主題四\n\n- 確認版本上線 {{tg-ref:5,6}}",
			},
			wantErrPart: "code fence",
		},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			var mutex sync.Mutex

			requestedModels := make([]string, 0, 3)

			server := httptest.NewServer(streamChatCompletions(func(writer http.ResponseWriter, request *http.Request) {
				req := decodeCapturedRequest(t, request)

				mutex.Lock()
				requestedModels = append(requestedModels, req.Decoded.Model)
				mutex.Unlock()

				writer.Header().Set("Content-Type", "application/json")

				switch req.Decoded.Model {
				case "trans-primary":
					_, err := writer.Write(condensedCompletionBody(
						"resolved-trans-primary",
						mustMarshalTranslationJSON(t, translatedCondensed, []string{validMergedDetail}),
					))
					require.NoError(t, err)
				case "check-primary":
					_, err := writer.Write(condensedCompletionBody(
						"resolved-check-primary",
						mustMarshalTranslationJSON(t, translatedCondensed, tc.splitCheckPart),
					))
					require.NoError(t, err)
				case "check-backup":
					_, err := writer.Write(condensedCompletionBody(
						"resolved-check-backup",
						mustMarshalTranslationJSON(t, translatedCondensed, []string{validMergedDetail}),
					))
					require.NoError(t, err)
				default:
					t.Fatalf("unexpected model requested: %s", req.Decoded.Model)
				}
			}))
			t.Cleanup(server.Close)

			cli := newTranslationTestClient(server.URL, func(c *OpenAIClient) {
				c.checkModelName = "check-primary"
				c.checkModelNameBackup = "check-backup"
			})

			trace := &TranslationExecutionTrace{}
			result, err := cli.TranslateRecap(
				WithTranslationExecutionTrace(context.Background(), trace),
				RecapTranslationRequest{
					SourceLanguage: i18n.LanguageEnglish,
					TargetLanguage: i18n.LanguageTraditionalChinese,
					Condensed:      "**Highlights**: all four topics covered.",
					DetailedParts:  []string{sourceDetail},
				},
			)
			require.NoError(t, err)
			require.Equal(t, translatedCondensed, result.Condensed)
			require.Equal(t, []string{validMergedDetail}, result.DetailedParts)

			mutex.Lock()
			defer mutex.Unlock()

			require.Equal(t, []string{"trans-primary", "check-primary", "check-backup"}, requestedModels)
			require.True(t, trace.Check.Attempted)
			require.True(t, trace.Check.Succeeded)
			require.True(t, trace.Check.Generation.PrimaryFailed)
			require.Contains(t, trace.Check.Generation.PrimaryFailureReason, tc.wantErrPart)
			require.NotContains(t, trace.Check.Generation.PrimaryFailureReason, "count mismatch")
			require.True(t, trace.Check.Generation.BackupUsed)
			require.True(t, trace.Check.Generation.BackupSucceeded)
		})
	}
}
