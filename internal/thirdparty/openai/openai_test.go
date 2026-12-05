package openai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nekomeowww/insights-bot/internal/configs"
	"github.com/nekomeowww/insights-bot/internal/datastore"
	"github.com/nekomeowww/insights-bot/internal/lib"
	"github.com/nekomeowww/insights-bot/pkg/i18n"
	"github.com/nekomeowww/insights-bot/pkg/tutils"
	goopenai "github.com/sashabaranov/go-openai"
	"github.com/stretchr/testify/require"
	"go.uber.org/ratelimit"
)

var client *OpenAIClient

func TestDefaultCondensedPromptsRequestSingleParagraphOverview(t *testing.T) {
	require.Contains(t, SarcasticCondensedSystemPrompt, "一个自然段")
	require.Contains(t, SarcasticCondensedSystemPrompt, "200-300 字")
	require.Contains(t, SarcasticCondensedSystemPrompt, "不允许分行")
	require.Contains(t, SarcasticCondensedSystemPrompt, "不编造")
	require.NotContains(t, SarcasticCondensedSystemPrompt, "锐评")

	var userPrompt strings.Builder
	require.NoError(t, SarcasticCondensedUserPrompt.Execute(&userPrompt, SarcasticCondensedSummaryInputs{ChatHistory: "msgId:1: A sent: hi"}))
	require.Contains(t, userPrompt.String(), "200-300 字")
	require.Contains(t, userPrompt.String(), "msgId:1: A sent: hi")

	require.Contains(t, CheckCondensedOutputSystemPrompt, "ONE line")
	require.Contains(t, CheckCondensedOutputSystemPrompt, "200-300 characters")
}

func TestNormalizeStructuredCondensedOutputAcceptsOverviewParagraph(t *testing.T) {
	overview := "**Droid 与 Claude 官方订阅**之争占了大半篇幅：有人推荐 Droid 来避开封号，多数人认为它额度太少，不如多开几个 Claude Pro；**写作模型**方面，jacobz 觉得 `MiniMax 3.1 Flash` 文字最好，Nikola 说它最烂。"

	normalized, err := normalizeStructuredCondensedOutputContent(overview)

	require.NoError(t, err)
	require.Equal(t, overview, normalized)
}

func TestNormalizeStructuredCondensedOutputAcceptsSingleRoastLine(t *testing.T) {
	roast := "**群友**在*深夜*把部署聊成了玄學——`CHECK_MODEL` 都看不下去了。"

	normalized, err := normalizeStructuredCondensedOutputContent(roast)

	require.NoError(t, err)
	require.Equal(t, roast, normalized)
}

func TestNormalizeStructuredCondensedOutputRejectsHeadingsListsAndMultiline(t *testing.T) {
	_, err := normalizeStructuredCondensedOutputContent("### 主題\n\n* **重點**：內容")
	require.Error(t, err)

	_, err = normalizeStructuredCondensedOutputContent("- 只有一個清單項")
	require.Error(t, err)

	_, err = normalizeStructuredCondensedOutputContent("第一句。\n第二句。")
	require.Error(t, err)
}

func TestMain(m *testing.M) {
	logger, err := lib.NewLogger()(lib.NewLoggerParams{
		Configs: configs.NewTestConfig()(),
	})
	if err != nil {
		panic(err)
	}

	ent, err := datastore.NewEnt()(datastore.NewEntParams{
		Lifecycle: tutils.NewEmtpyLifecycle(),
		Configs:   configs.NewTestConfig()(),
	})
	if err != nil {
		panic(err)
	}

	c, err := NewClient(false)(NewClientParams{
		Logger: logger,
		Config: &configs.Config{
			OpenAI: configs.SectionOpenAI{
				Host:   "",
				Secret: "",
			},
		},
		Ent: ent,
	})
	if err != nil {
		panic(err)
	}

	var ok bool

	client, ok = c.(*OpenAIClient)
	if !ok {
		panic("failed to cast to OpenAIClient")
	}

	os.Exit(m.Run())
}

func TestTruncateContentBasedOnTokens(t *testing.T) {
	tables := []struct {
		textContent string
		limits      int
		expected    string
	}{
		{
			textContent: "小溪河水清澈见底",
			limits:      3,
			expected:    "小溪",
		},
		{
			textContent: "小溪河水清澈见底",
			limits:      4,
			expected:    "小溪",
		},
		{
			textContent: "小溪河水清澈见底",
			limits:      5,
			expected:    "小溪河",
		},
	}

	for _, table := range tables {
		t.Run(table.textContent, func(t *testing.T) {
			actual := client.TruncateContentBasedOnTokens(table.textContent, table.limits)
			require.Equal(t, table.expected, actual)
		})
	}
}

func TestSplitContentBasedOnTokenLimitations(t *testing.T) {
	tables := []struct {
		textContent string
		limits      int
		expected    []string
	}{
		{
			textContent: strings.Repeat("a", 40000),
			limits:      3900,
			expected:    []string{strings.Repeat("a", 31200), strings.Repeat("a", 8800)},
		},
		{
			textContent: "小溪河水清澈见底，沿岸芦苇丛生。远处山峰耸立，白云飘渺。一只黄鹂停在枝头，唱起了优美的歌曲，引来了不少路人驻足欣赏。",
			limits:      20,
			expected:    []string{"小溪河水清澈见底，沿岸芦", "苇丛生。远处山峰耸立，白", "云飘渺。一只黄鹂停在枝头，", "唱起了优美的歌曲，引来了不少路人", "驻足欣赏。"},
		},
	}

	for i, table := range tables {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			actual := client.SplitContentBasedByTokenLimitations(table.textContent, table.limits)
			require.Equal(t, table.expected, actual)
		})
	}
}

func TestShouldFallbackByError(t *testing.T) {
	require.True(t, shouldFallbackByError(errors.New("mock error")))
	require.False(t, shouldFallbackByError(context.Canceled))
}

func TestNewClientBackupModelDefaults(t *testing.T) {
	logger, err := lib.NewLogger()(lib.NewLoggerParams{
		Configs: configs.NewTestConfig()(),
	})
	require.NoError(t, err)

	ent, err := datastore.NewEnt()(datastore.NewEntParams{
		Lifecycle: tutils.NewEmtpyLifecycle(),
		Configs:   configs.NewTestConfig()(),
	})
	require.NoError(t, err)

	c, err := NewClient(false)(NewClientParams{
		Logger: logger,
		Config: &configs.Config{
			OpenAI: configs.SectionOpenAI{
				ModelName:                   "primary-model",
				ModelNameBackup:             "",
				SarcasticCondensedModelName: "",
			},
		},
		Ent: ent,
	})
	require.NoError(t, err)

	impl, ok := c.(*OpenAIClient)
	require.True(t, ok)
	require.Equal(t, "primary-model", impl.modelName)
	require.Equal(t, "primary-model", impl.modelNameBackup)
	require.Equal(t, "primary-model", impl.sarcasticCondensedModelName)
	require.Equal(t, "primary-model", impl.sarcasticCondensedModelBackup)
}

func TestChatHistorySummarizationPromptRequestsRichMarkdown(t *testing.T) {
	var userPrompt strings.Builder
	err := ChatHistorySummarizationUserPrompt.Execute(&userPrompt, NewChatHistorySummarizationPromptInputs(
		"msgId:1: Zeta sent: hello",
		i18n.LanguageTraditionalChinese,
	))
	require.NoError(t, err)

	require.Contains(t, ChatHistorySummarizationSystemPrompt, "Rich Markdown")
	require.Contains(t, ChatHistorySummarizationSystemPrompt, "{{tg-ref:1,2}}")
	require.Contains(t, ChatHistorySummarizationSystemPrompt, "Do not output JSON")
	require.NotContains(t, ChatHistorySummarizationSystemPrompt, "JSON Schema")
	require.Contains(t, userPrompt.String(), "Traditional Chinese (Taiwan)")
	require.Contains(t, userPrompt.String(), "msgId:1")
}

func TestRecapGenerationSendsCurrentYearAndWebSearchTrigger(t *testing.T) {
	requests := make(chan goopenai.ChatCompletionRequest, 2)
	server := httptest.NewServer(streamChatCompletions(func(writer http.ResponseWriter, request *http.Request) {
		var payload goopenai.ChatCompletionRequest
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			http.Error(writer, err.Error(), http.StatusBadRequest)
			return
		}
		select {
		case requests <- payload:
		case <-request.Context().Done():
			return
		}
		_, _ = io.WriteString(writer, `{"choices":[{"message":{"role":"assistant","content":"部署已完成，成員同意稍後驗證。"},"finish_reason":"stop"}]}`)
	}))
	t.Cleanup(server.Close)

	recapClient, err := NewClient(false)(NewClientParams{
		Config: &configs.Config{
			TimezoneShiftSeconds: 8 * 60 * 60,
			OpenAI: configs.SectionOpenAI{
				Host:                  server.URL,
				ModelName:             "recap-model",
				RecapFactCheckEnabled: true,
			},
		},
		Logger: client.logger,
	})
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	history := "msgId:1: Zeta sent: 昨天完成部署。"
	location := time.FixedZone("UTC+8", 8*60*60)
	startedYear := time.Now().In(location).Year()
	_, err = recapClient.SummarizeChatHistories(ctx, history, i18n.LanguageTraditionalChinese)
	require.NoError(t, err)
	_, err = recapClient.SarcasticCondense(ctx, history, i18n.LanguageTraditionalChinese)
	require.NoError(t, err)
	finishedYear := time.Now().In(location).Year()

	require.Len(t, requests, 2)

	for _, name := range []string{"detailed", "condensed"} {
		request := <-requests

		t.Run(name, func(t *testing.T) {
			require.Len(t, request.Messages, 3)
			system, chat, final := request.Messages[0], request.Messages[1], request.Messages[2]
			require.Equal(t, goopenai.ChatMessageRoleSystem, system.Role)
			require.Equal(t, goopenai.ChatMessageRoleUser, chat.Role)
			require.Equal(t, goopenai.ChatMessageRoleUser, final.Role)
			require.Contains(t, chat.Content, history)
			require.NotContains(t, final.Content, history)
			require.Contains(t, final.Content, "上網")

			year := regexp.MustCompile(`(?m)^Current year: (\d{4})\.$`).FindStringSubmatch(system.Content)
			require.Len(t, year, 2)
			require.Contains(t, []string{strconv.Itoa(startedYear), strconv.Itoa(finishedYear)}, year[1])
			require.NotRegexp(t, `\d{4}-\d\d-\d\d`, system.Content)
			require.NotContains(t, chat.Content, "Current year:")
			require.NotContains(t, final.Content, "Current year:")
		})
	}
}

func TestSummarizeChatHistoriesReturnsRawRichMarkdown(t *testing.T) {
	expected := "## Topic\n\n- Decision reached {{tg-ref:1,2}}"
	server := httptest.NewServer(streamChatCompletions(func(writer http.ResponseWriter, request *http.Request) {
		require.Equal(t, "/v1/chat/completions", request.URL.Path)
		body, err := io.ReadAll(request.Body)
		require.NoError(t, err)
		require.Contains(t, string(body), "Rich Markdown")
		require.NotContains(t, string(body), "JSON Schema")

		writer.Header().Set("Content-Type", "application/json")
		_, err = writer.Write([]byte(fmt.Sprintf(
			`{"id":"chatcmpl-test","object":"chat.completion","created":1730000000,"model":"resolved-primary-model","choices":[{"index":0,"message":{"role":"assistant","content":%q},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":5,"total_tokens":9}}`,
			expected,
		)))
		require.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	config := goopenai.DefaultConfig("test-secret")
	config.BaseURL = server.URL + "/v1"
	richClient := &OpenAIClient{
		modelName:                    "primary-model",
		modelNameBackup:              "primary-model",
		defaultSummarizationLanguage: "Traditional Chinese",
		client:                       goopenai.NewClientWithConfig(config),
		limiter:                      ratelimit.New(1000),
	}

	trace := &RecapExecutionTrace{}
	response, err := richClient.SummarizeChatHistories(
		WithRecapExecutionTrace(context.Background(), trace),
		"msgId:1: Zeta sent: hello",
		i18n.LanguageTraditionalChinese,
	)
	require.NoError(t, err)
	require.Len(t, response.Choices, 1)
	require.Equal(t, expected, response.Choices[0].Message.Content)
	require.Equal(t, 9, response.Usage.TotalTokens)
	require.Equal(t, "primary-model", trace.Generation.PrimaryModel)
	require.Equal(t, "resolved-primary-model", trace.Generation.PrimaryUsedModel)
}

func TestSummarizeChatHistoriesRecordsResolvedBackupModel(t *testing.T) {
	requestedModels := make([]string, 0, 2)
	server := httptest.NewServer(streamChatCompletions(func(writer http.ResponseWriter, request *http.Request) {
		var payload struct {
			Model string `json:"model"`
		}
		require.NoError(t, json.NewDecoder(request.Body).Decode(&payload))
		requestedModels = append(requestedModels, payload.Model)

		content := ""
		responseModel := "resolved-detail-primary"
		if payload.Model == "detailBackup" {
			content = "## 主題\n\n- 備援詳細摘要"
			responseModel = "resolved-detail-backup"
		}
		writer.Header().Set("Content-Type", "application/json")
		_, err := writer.Write([]byte(fmt.Sprintf(
			`{"id":"chatcmpl-test","object":"chat.completion","created":1730000000,"model":%q,"choices":[{"index":0,"message":{"role":"assistant","content":%q},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":5,"total_tokens":9}}`,
			responseModel,
			content,
		)))
		require.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	config := goopenai.DefaultConfig("test-secret")
	config.BaseURL = server.URL + "/v1"
	richClient := &OpenAIClient{
		modelName:                    "detailPrimary",
		modelNameBackup:              "detailBackup",
		defaultSummarizationLanguage: "Traditional Chinese",
		client:                       goopenai.NewClientWithConfig(config),
		logger:                       client.logger,
		limiter:                      ratelimit.New(1000),
	}
	trace := &RecapExecutionTrace{}

	response, err := richClient.SummarizeChatHistories(
		WithRecapExecutionTrace(context.Background(), trace),
		"msgId:1: Zeta sent: hello",
		i18n.LanguageTraditionalChinese,
	)

	require.NoError(t, err)
	require.Equal(t, "## 主題\n\n- 備援詳細摘要", response.Choices[0].Message.Content)
	require.Equal(t, []string{"detailPrimary", "detailBackup"}, requestedModels)
	require.True(t, trace.Generation.BackupUsed)
	require.True(t, trace.Generation.BackupSucceeded)
	require.Empty(t, trace.Generation.PrimaryUsedModel)
	require.Equal(t, "resolved-detail-backup", trace.Generation.BackupUsedModel)
	require.Equal(t, "detailBackup", trace.Generation.BackupRequestedModel)
}

func TestSarcasticCondenseRecordsConfiguredCheckModelWithoutCallingIt(t *testing.T) {
	requestedModels := make([]string, 0, 1)
	server := httptest.NewServer(streamChatCompletions(func(writer http.ResponseWriter, request *http.Request) {
		var payload struct {
			Model string `json:"model"`
		}
		require.NoError(t, json.NewDecoder(request.Body).Decode(&payload))
		requestedModels = append(requestedModels, payload.Model)
		writer.Header().Set("Content-Type", "application/json")
		content := "**正常濃縮摘要**——一句話銳評把 Rich Markdown 玩明白了。"
		_, err := writer.Write([]byte(fmt.Sprintf(
			`{"id":"chatcmpl-test","object":"chat.completion","created":1730000000,"model":%q,"choices":[{"index":0,"message":{"role":"assistant","content":%q},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":5,"total_tokens":9}}`,
			"resolved-condensed-model",
			content,
		)))
		require.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	config := goopenai.DefaultConfig("test-secret")
	config.BaseURL = server.URL + "/v1"
	richClient := &OpenAIClient{
		sarcasticCondensedModelName:   "condensedModel",
		sarcasticCondensedModelBackup: "condensedModel",
		checkModelName:                "checkModel",
		checkModelNameBackup:          "checkBackup",
		client:                        goopenai.NewClientWithConfig(config),
		logger:                        client.logger,
		limiter:                       ratelimit.New(1000),
	}
	trace := &CondensedExecutionTrace{}

	result, err := richClient.SarcasticCondense(WithCondensedExecutionTrace(context.Background(), trace), "TestUser: 測試", i18n.LanguageTraditionalChinese)

	require.NoError(t, err)
	require.Contains(t, result, "正常濃縮摘要")
	require.Equal(t, []string{"condensedModel"}, requestedModels)
	require.Equal(t, "resolved-condensed-model", trace.Generation.PrimaryUsedModel)
	require.Equal(t, "checkModel", trace.Check.Generation.PrimaryModel)
	require.Equal(t, "checkBackup", trace.Check.Generation.BackupModel)
	require.False(t, trace.Check.Attempted)
}

func TestSarcasticCondenseRecordsSuccessfulCheckRepair(t *testing.T) {
	requestedModels := make([]string, 0, 2)
	server := httptest.NewServer(streamChatCompletions(func(writer http.ResponseWriter, request *http.Request) {
		var payload struct {
			Model string `json:"model"`
		}
		require.NoError(t, json.NewDecoder(request.Body).Decode(&payload))
		requestedModels = append(requestedModels, payload.Model)
		content := `{"summary":"invalid"}`
		if payload.Model == "checkModel" {
			content = "**修復後摘要**——Check 出手把爛攤子縫成一句話。"
		}
		writer.Header().Set("Content-Type", "application/json")
		responseModel := payload.Model
		if payload.Model == "checkModel" {
			responseModel = "resolved-check-model"
		}
		_, err := writer.Write([]byte(fmt.Sprintf(
			`{"id":"chatcmpl-test","object":"chat.completion","created":1730000000,"model":%q,"choices":[{"index":0,"message":{"role":"assistant","content":%q},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":5,"total_tokens":9}}`,
			responseModel,
			content,
		)))
		require.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	config := goopenai.DefaultConfig("test-secret")
	config.BaseURL = server.URL + "/v1"
	richClient := &OpenAIClient{
		sarcasticCondensedModelName:   "condensedModel",
		sarcasticCondensedModelBackup: "condensedModel",
		checkModelName:                "checkModel",
		client:                        goopenai.NewClientWithConfig(config),
		logger:                        client.logger,
		limiter:                       ratelimit.New(1000),
	}
	trace := &CondensedExecutionTrace{}

	result, err := richClient.SarcasticCondense(WithCondensedExecutionTrace(context.Background(), trace), "TestUser: 測試", i18n.LanguageTraditionalChinese)

	require.NoError(t, err)
	require.Contains(t, result, "修復後摘要")
	require.Equal(t, []string{"condensedModel", "checkModel"}, requestedModels)
	require.True(t, trace.Generation.PrimaryFailed)
	require.True(t, trace.Check.Attempted)
	require.True(t, trace.Check.Succeeded)
	require.Equal(t, "resolved-check-model", trace.Check.Generation.PrimaryUsedModel)
}

func TestSarcasticCondenseRecordsResolvedBackupModel(t *testing.T) {
	requestedModels := make([]string, 0, 2)
	server := httptest.NewServer(streamChatCompletions(func(writer http.ResponseWriter, request *http.Request) {
		var payload struct {
			Model string `json:"model"`
		}
		require.NoError(t, json.NewDecoder(request.Body).Decode(&payload))
		requestedModels = append(requestedModels, payload.Model)

		responseModel := "resolved-condensed-primary"
		content := "**主摘要**——主模型一句話全包。"
		if payload.Model == "condensedBackup" {
			responseModel = "resolved-condensed-backup"
			content = "**備援摘要**——備援模型接鍋成功，一句話收工。"
		}
		writer.Header().Set("Content-Type", "application/json")
		_, err := writer.Write([]byte(fmt.Sprintf(
			`{"id":"chatcmpl-test","object":"chat.completion","created":1730000000,"model":%q,"choices":[{"index":0,"message":{"role":"assistant","content":%q},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":5,"total_tokens":9}}`,
			responseModel,
			content,
		)))
		require.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	config := goopenai.DefaultConfig("test-secret")
	config.BaseURL = server.URL + "/v1"
	richClient := &OpenAIClient{
		sarcasticCondensedModelName:         "condensedPrimary",
		sarcasticCondensedModelBackup:       "condensedBackup",
		forceCondensedPrimaryFailureForTest: true,
		client:                              goopenai.NewClientWithConfig(config),
		logger:                              client.logger,
		limiter:                             ratelimit.New(1000),
	}
	trace := &CondensedExecutionTrace{}

	result, err := richClient.SarcasticCondense(WithCondensedExecutionTrace(context.Background(), trace), "TestUser: 測試", i18n.LanguageTraditionalChinese)

	require.NoError(t, err)
	require.Contains(t, result, "備援摘要")
	require.Equal(t, []string{"condensedPrimary", "condensedBackup"}, requestedModels)
	require.True(t, trace.Generation.BackupUsed)
	require.True(t, trace.Generation.BackupSucceeded)
	require.Empty(t, trace.Generation.PrimaryUsedModel)
	require.Equal(t, "resolved-condensed-backup", trace.Generation.BackupUsedModel)
	require.Equal(t, "condensedBackup", trace.Generation.BackupRequestedModel)
}

func TestSarcasticCondenseDoesNotRecordStructurallyInvalidPrimaryAsUsed(t *testing.T) {
	server := httptest.NewServer(streamChatCompletions(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, err := writer.Write([]byte(`{"id":"chatcmpl-test","object":"chat.completion","created":1730000000,"model":"resolved-invalid-primary","choices":[{"index":0,"message":{"role":"assistant","content":"### 主題\n- 這仍是舊的清單結構"},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":5,"total_tokens":9}}`))
		require.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	config := goopenai.DefaultConfig("test-secret")
	config.BaseURL = server.URL + "/v1"
	richClient := &OpenAIClient{
		sarcasticCondensedModelName: "condensedPrimary",
		client:                      goopenai.NewClientWithConfig(config),
		logger:                      client.logger,
		limiter:                     ratelimit.New(1000),
	}
	trace := &CondensedExecutionTrace{}

	result, err := richClient.SarcasticCondense(WithCondensedExecutionTrace(context.Background(), trace), "TestUser: 測試", i18n.LanguageTraditionalChinese)

	require.Error(t, err)
	require.Empty(t, result)
	require.True(t, trace.Generation.PrimaryFailed)
	require.Empty(t, trace.Generation.PrimaryUsedModel)
}

// condensedCompletionBody builds a non-streaming chat completion body that
// streamChatCompletions turns into a stream.
func condensedCompletionBody(model string, content string) []byte {
	return fmt.Appendf(nil,
		`{"id":"chatcmpl-test","object":"chat.completion","created":1730000000,"model":%q,"choices":[{"index":0,"message":{"role":"assistant","content":%q},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":5,"total_tokens":9}}`,
		model,
		content,
	)
}

func writeCondensedError(t *testing.T, writer http.ResponseWriter, status int, message string) {
	t.Helper()

	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(status)
	_, err := writer.Write(fmt.Appendf(nil, `{"error":{"message":%q,"type":"server_error"}}`, message))
	require.NoError(t, err)
}

func TestSarcasticCondenseRepairsInvalidPrimaryWithoutCallingBackup(t *testing.T) {
	requestedModels := make([]string, 0, 2)
	server := httptest.NewServer(streamChatCompletions(func(writer http.ResponseWriter, request *http.Request) {
		var payload struct {
			Model string `json:"model"`
		}

		require.NoError(t, json.NewDecoder(request.Body).Decode(&payload))
		requestedModels = append(requestedModels, payload.Model)

		responseModel := "resolved-condensed-primary"
		content := "```markdown\n**主題**：主模型把整段包進了程式碼區塊。\n```"

		if payload.Model == "checkModel" {
			responseModel = "resolved-check-model"
			content = "**修復後摘要**：Check 拿掉了外層的程式碼區塊。"
		}

		writer.Header().Set("Content-Type", "application/json")
		_, err := writer.Write(condensedCompletionBody(responseModel, content))
		require.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	config := goopenai.DefaultConfig("test-secret")
	config.BaseURL = server.URL + "/v1"
	richClient := &OpenAIClient{
		sarcasticCondensedModelName:   "condensedPrimary",
		sarcasticCondensedModelBackup: "condensedBackup",
		checkModelName:                "checkModel",
		client:                        goopenai.NewClientWithConfig(config),
		logger:                        client.logger,
		limiter:                       ratelimit.New(1000),
	}
	trace := &CondensedExecutionTrace{}

	result, err := richClient.SarcasticCondense(WithCondensedExecutionTrace(context.Background(), trace), "TestUser: 測試", i18n.LanguageTraditionalChinese)

	require.NoError(t, err)
	require.Equal(t, "**修復後摘要**：Check 拿掉了外層的程式碼區塊。", result)
	require.Equal(t, []string{"condensedPrimary", "checkModel"}, requestedModels)
	require.Equal(t, "resolved-condensed-primary", trace.Generation.PrimaryUsedModel)
	require.True(t, trace.Generation.PrimaryFailed)
	require.Contains(t, trace.Generation.PrimaryFailureReason, "code fence")
	require.False(t, trace.Generation.BackupUsed)
	require.Empty(t, trace.Generation.BackupUsedModel)
	require.True(t, trace.Check.Attempted)
	require.True(t, trace.Check.Succeeded)
	require.Equal(t, "resolved-check-model", trace.Check.Generation.PrimaryUsedModel)
}

func TestSarcasticCondenseFailsInvalidPrimaryWithoutCheckModelOrBackup(t *testing.T) {
	requestedModels := make([]string, 0, 1)
	server := httptest.NewServer(streamChatCompletions(func(writer http.ResponseWriter, request *http.Request) {
		var payload struct {
			Model string `json:"model"`
		}

		require.NoError(t, json.NewDecoder(request.Body).Decode(&payload))
		requestedModels = append(requestedModels, payload.Model)

		writer.Header().Set("Content-Type", "application/json")
		_, err := writer.Write(condensedCompletionBody(payload.Model, "```\n主模型把整段包進了程式碼區塊。\n```"))
		require.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	config := goopenai.DefaultConfig("test-secret")
	config.BaseURL = server.URL + "/v1"
	richClient := &OpenAIClient{
		sarcasticCondensedModelName:   "condensedPrimary",
		sarcasticCondensedModelBackup: "condensedBackup",
		client:                        goopenai.NewClientWithConfig(config),
		logger:                        client.logger,
		limiter:                       ratelimit.New(1000),
	}
	trace := &CondensedExecutionTrace{}

	result, err := richClient.SarcasticCondense(WithCondensedExecutionTrace(context.Background(), trace), "TestUser: 測試", i18n.LanguageTraditionalChinese)

	require.ErrorContains(t, err, "code fence")
	require.Empty(t, result)
	require.Equal(t, []string{"condensedPrimary"}, requestedModels)
	require.False(t, trace.Generation.BackupUsed)
}

func TestSarcasticCondenseCheckRepairsBackupAnswerWithoutTryingNextBackup(t *testing.T) {
	requestedModels := make([]string, 0, 4)
	server := httptest.NewServer(streamChatCompletions(func(writer http.ResponseWriter, request *http.Request) {
		var payload struct {
			Model string `json:"model"`
		}

		require.NoError(t, json.NewDecoder(request.Body).Decode(&payload))
		requestedModels = append(requestedModels, payload.Model)

		switch payload.Model {
		case "condensedPrimary":
			writeCondensedError(t, writer, http.StatusTooManyRequests, "primary rate limited")
			return
		case "condensedBackup1":
			writeCondensedError(t, writer, http.StatusBadGateway, "backup unavailable")
			return
		}

		responseModel := "resolved-condensed-backup2"
		content := "- 第二個備援只回了一個清單項"

		switch payload.Model {
		case "condensedBackup3":
			responseModel = "resolved-condensed-backup3"
			content = "**不該出現**：格式問題不該再換下一個備援。"
		case "checkModel":
			responseModel = "resolved-check-model"
			content = "**修復後摘要**：Check 把備援內容縫成一句話。"
		}

		writer.Header().Set("Content-Type", "application/json")
		_, err := writer.Write(condensedCompletionBody(responseModel, content))
		require.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	config := goopenai.DefaultConfig("test-secret")
	config.BaseURL = server.URL + "/v1"
	richClient := &OpenAIClient{
		sarcasticCondensedModelName:   "condensedPrimary",
		sarcasticCondensedModelBackup: "condensedBackup1, condensedBackup2, condensedBackup3",
		checkModelName:                "checkModel",
		client:                        goopenai.NewClientWithConfig(config),
		logger:                        client.logger,
		limiter:                       ratelimit.New(1000),
	}
	trace := &CondensedExecutionTrace{}

	result, err := richClient.SarcasticCondense(WithCondensedExecutionTrace(context.Background(), trace), "TestUser: 測試", i18n.LanguageTraditionalChinese)

	require.NoError(t, err)
	require.Equal(t, "**修復後摘要**：Check 把備援內容縫成一句話。", result)
	require.Equal(t, []string{"condensedPrimary", "condensedBackup1", "condensedBackup2", "checkModel"}, requestedModels)
	require.True(t, trace.Generation.PrimaryFailed)
	require.Contains(t, trace.Generation.PrimaryFailureReason, "429")
	require.Empty(t, trace.Generation.PrimaryUsedModel)
	require.True(t, trace.Generation.BackupUsed)
	require.Equal(t, "resolved-condensed-backup2", trace.Generation.BackupUsedModel)
	require.Equal(t, "condensedBackup2", trace.Generation.BackupRequestedModel)
	require.True(t, trace.Check.Succeeded)
	require.Equal(t, "resolved-check-model", trace.Check.Generation.PrimaryUsedModel)
}

func TestCondensedOutputLogSampleCapsLongOutput(t *testing.T) {
	short := "```\n短輸出\n```"
	require.Equal(t, short, condensedOutputLogSample(short))

	long := strings.Repeat("字", condensedOutputLogSampleRunes+5)
	sample := condensedOutputLogSample(long)
	require.Equal(t, strings.Repeat("字", condensedOutputLogSampleRunes)+"…", sample)
}

func TestSarcasticCondenseUsesCheckBackupWhenPrimaryCheckOutputIsInvalid(t *testing.T) {
	requestedModels := make([]string, 0, 3)
	server := httptest.NewServer(streamChatCompletions(func(writer http.ResponseWriter, request *http.Request) {
		var payload map[string]any
		require.NoError(t, json.NewDecoder(request.Body).Decode(&payload))
		model, _ := payload["model"].(string)
		requestedModels = append(requestedModels, model)

		content := "{\"summary\":\"invalid\"}"
		if model == "checkPrimary" {
			content = "### 修復標題\n\n- 主 Check 仍回舊的清單結構"
		}
		if model == "checkBackup" {
			content = "**修復後摘要**——備援 Check 出手就是一句話。"
		}
		responseModel := model
		if model == "checkBackup" {
			responseModel = "resolved-check-backup"
		}
		writer.Header().Set("Content-Type", "application/json")
		_, err := writer.Write([]byte(fmt.Sprintf(
			"{\"id\":\"chatcmpl-test\",\"object\":\"chat.completion\",\"created\":1730000000,\"model\":%q,\"choices\":[{\"index\":0,\"message\":{\"role\":\"assistant\",\"content\":%q},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":4,\"completion_tokens\":5,\"total_tokens\":9}}",
			responseModel,
			content,
		)))
		require.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	config := goopenai.DefaultConfig("test-secret")
	config.BaseURL = server.URL + "/v1"
	richClient := &OpenAIClient{
		sarcasticCondensedModelName:   "condensedModel",
		sarcasticCondensedModelBackup: "condensedModel",
		checkModelName:                "checkPrimary",
		checkModelNameBackup:          "checkBackup",
		client:                        goopenai.NewClientWithConfig(config),
		logger:                        client.logger,
		limiter:                       ratelimit.New(1000),
	}
	trace := &CondensedExecutionTrace{}

	result, err := richClient.SarcasticCondense(WithCondensedExecutionTrace(context.Background(), trace), "TestUser: 測試", i18n.LanguageTraditionalChinese)

	require.NoError(t, err)
	require.Contains(t, result, "修復後摘要")
	require.Equal(t, []string{"condensedModel", "checkPrimary", "checkBackup"}, requestedModels)
	require.True(t, trace.Check.Attempted)
	require.True(t, trace.Check.Succeeded)
	require.True(t, trace.Check.Generation.PrimaryFailed)
	require.Contains(t, trace.Check.Generation.PrimaryFailureReason, "not a single line")
	require.True(t, trace.Check.Generation.BackupUsed)
	require.True(t, trace.Check.Generation.BackupSucceeded)
	require.Equal(t, "resolved-check-backup", trace.Check.Generation.BackupUsedModel)
	require.Equal(t, "checkBackup", trace.Check.Generation.BackupRequestedModel)
}

func TestSarcasticCondenseForcedCheckFailureSwitchesToCheckBackup(t *testing.T) {
	requestedModels := make([]string, 0, 2)
	server := httptest.NewServer(streamChatCompletions(func(writer http.ResponseWriter, request *http.Request) {
		var payload map[string]any
		require.NoError(t, json.NewDecoder(request.Body).Decode(&payload))
		model, _ := payload["model"].(string)
		requestedModels = append(requestedModels, model)

		content := "{\"summary\":\"invalid\"}"
		if model == "checkBackup" {
			content = "**強制切換後摘要**——備援 Check 順利接管全場。"
		}
		responseModel := model
		if model == "checkBackup" {
			responseModel = "resolved-forced-check-backup"
		}
		writer.Header().Set("Content-Type", "application/json")
		_, err := writer.Write([]byte(fmt.Sprintf(
			"{\"id\":\"chatcmpl-test\",\"object\":\"chat.completion\",\"created\":1730000000,\"model\":%q,\"choices\":[{\"index\":0,\"message\":{\"role\":\"assistant\",\"content\":%q},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":4,\"completion_tokens\":5,\"total_tokens\":9}}",
			responseModel,
			content,
		)))
		require.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	config := goopenai.DefaultConfig("test-secret")
	config.BaseURL = server.URL + "/v1"
	richClient := &OpenAIClient{
		sarcasticCondensedModelName:   "condensedModel",
		sarcasticCondensedModelBackup: "condensedModel",
		checkModelName:                "checkPrimary",
		checkModelNameBackup:          "checkBackup",
		forceCheckModelFailure:        true,
		client:                        goopenai.NewClientWithConfig(config),
		logger:                        client.logger,
		limiter:                       ratelimit.New(1000),
	}
	trace := &CondensedExecutionTrace{}

	result, err := richClient.SarcasticCondense(WithCondensedExecutionTrace(context.Background(), trace), "TestUser: 測試", i18n.LanguageTraditionalChinese)

	require.NoError(t, err)
	require.Contains(t, result, "強制切換後摘要")
	require.Equal(t, []string{"condensedModel", "checkBackup"}, requestedModels)
	require.True(t, trace.Check.Succeeded)
	require.True(t, trace.Check.Generation.PrimaryFailed)
	require.Contains(t, trace.Check.Generation.PrimaryFailureReason, "forced failure")
	require.True(t, trace.Check.Generation.BackupUsed)
	require.True(t, trace.Check.Generation.BackupSucceeded)
	require.Equal(t, "resolved-forced-check-backup", trace.Check.Generation.BackupUsedModel)
}
