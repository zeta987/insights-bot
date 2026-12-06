package openai

//go:generate go run github.com/maxbrunsfeld/counterfeiter/v6 -generate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/pkoukk/tiktoken-go"
	"github.com/samber/lo"
	"github.com/sashabaranov/go-openai"
	"go.uber.org/fx"
	"go.uber.org/ratelimit"
	"go.uber.org/zap"

	"github.com/nekomeowww/insights-bot/internal/configs"
	"github.com/nekomeowww/insights-bot/internal/datastore"
	"github.com/nekomeowww/insights-bot/pkg/i18n"
	"github.com/nekomeowww/insights-bot/pkg/logger"
)

//counterfeiter:generate -o openaimock/mock_client.go --fake-name MockClient . Client
type Client interface {
	GetModelName() string
	GetSarcasticCondensedModelName() string
	MergeChatHistoriesRecaps(ctx context.Context, recaps []string, language string) (*openai.ChatCompletionResponse, error)
	SplitContentBasedByTokenLimitations(textContent string, limits int) []string
	SummarizeAny(ctx context.Context, content string) (*openai.ChatCompletionResponse, error)
	SummarizeChatHistories(ctx context.Context, llmFriendlyChatHistories string, language string) (*openai.ChatCompletionResponse, error)
	SummarizeOneChatHistory(ctx context.Context, llmFriendlyChatHistory string) (*openai.ChatCompletionResponse, error)
	SummarizeWithQuestionsAsSimplifiedChinese(ctx context.Context, title string, by string, content string) (*openai.ChatCompletionResponse, error)
	TruncateContentBasedOnTokens(textContent string, limits int) string
	SarcasticCondense(ctx context.Context, chatHistory string, language string) (string, error)
	DescribeMedia(ctx context.Context, request MediaDescriptionRequest) (string, error)
	ReviewMediaDescription(ctx context.Context, request MediaReviewRequest) (string, error)
	GetRecapTranslationModelName() string
	TranslateRecap(ctx context.Context, request RecapTranslationRequest) (*RecapTranslationResult, error)
}

var _ Client = (*OpenAIClient)(nil)

type OpenAIClient struct {
	modelName                           string
	modelNameBackup                     string
	sarcasticCondensedModelName         string
	sarcasticCondensedModelBackup       string
	checkModelName                      string
	checkModelNameBackup                string
	forceCondensedPrimaryFailureForTest bool
	forceCheckModelFailure              bool
	enableVerbosePayloadLogs            bool
	defaultSummarizationLanguage        string
	recapTimezoneOffsetSeconds          int
	recapFactCheckEnabled               bool
	mediaModelName                      string
	mediaModelNameBackup                string
	// mediaLimiter keeps a burst of media messages from taking the shared
	// limiter's slots away from recap and summarization calls.
	mediaLimiter ratelimit.Limiter

	tiktokenEncoding            *tiktoken.Tiktoken
	client                      *openai.Client
	ent                         *datastore.Ent
	logger                      *logger.Logger
	limiter                     ratelimit.Limiter
	enableMetricRecordForTokens bool

	recapTranslationModelName   string
	recapTranslationModelBackup string
	// translationLimiter keeps recap translation traffic independent from the
	// main recap limiter.
	translationLimiter        ratelimit.Limiter
	translationRequestTimeout time.Duration
	// translationCheckRequestTimeout bounds each CHECK_MODEL call that
	// verifies a translation, separately from translation generation.
	translationCheckRequestTimeout time.Duration
}

func parseOpenAIAPIHost(apiHost string) (string, error) {
	if !strings.HasPrefix(apiHost, "https://") && !strings.HasPrefix(apiHost, "http://") {
		apiHost = "http://" + apiHost
	}

	parsedURL, err := url.Parse(apiHost)
	if err != nil {
		return "", err
	}

	host := fmt.Sprintf("%s://%s", parsedURL.Scheme, parsedURL.Host)
	if host != "" {
		return host, nil
	}

	return "", fmt.Errorf("invalid API host: %s", apiHost)
}

type NewClientParams struct {
	fx.In

	Config *configs.Config
	Logger *logger.Logger
	Ent    *datastore.Ent
}

func NewClient(enableMetricRecordForTokens bool) func(NewClientParams) (Client, error) {
	return func(params NewClientParams) (Client, error) {
		tokenizer, err := tiktoken.EncodingForModel(openai.GPT3Dot5Turbo)
		if err != nil {
			return nil, err
		}

		apiHost := params.Config.OpenAI.Host

		config := openai.DefaultConfig(params.Config.OpenAI.Secret)
		if apiHost != "" {
			apiHost, err = parseOpenAIAPIHost(apiHost)
			if err != nil {
				return nil, err
			}

			config.BaseURL = fmt.Sprintf("%s/v1", apiHost)
		}

		// Every blank line and keep-alive comment between two data chunks counts
		// toward this limit, and a proxy may send many while the model thinks.
		config.EmptyMessagesLimit = streamEmptyMessagesLimit

		client := openai.NewClientWithConfig(config)

		limiter := ratelimit.New(1)
		limiter.Take()

		primaryModel := strings.TrimSpace(lo.Ternary(params.Config.OpenAI.ModelName == "", openai.GPT3Dot5Turbo, params.Config.OpenAI.ModelName))
		recapBackupModels := normalizeModelList(lo.Ternary(params.Config.OpenAI.ModelNameBackup == "", primaryModel, params.Config.OpenAI.ModelNameBackup))
		condensedPrimaryModel := strings.TrimSpace(lo.Ternary(params.Config.OpenAI.SarcasticCondensedModelName == "", primaryModel, params.Config.OpenAI.SarcasticCondensedModelName))
		condensedBackupModels := normalizeModelList(lo.Ternary(params.Config.OpenAI.SarcasticCondensedModelNameBackup == "", condensedPrimaryModel, params.Config.OpenAI.SarcasticCondensedModelNameBackup))
		checkPrimaryModel := strings.TrimSpace(params.Config.OpenAI.CheckModelName)
		checkBackupModels := normalizeModelList(params.Config.OpenAI.CheckModelNameBackup)
		translationPrimaryModel := strings.TrimSpace(lo.Ternary(
			params.Config.OpenAI.RecapTranslationModelName == "",
			configs.DefaultRecapTranslationModelName,
			params.Config.OpenAI.RecapTranslationModelName,
		))
		translationBackupModels := normalizeModelList(params.Config.OpenAI.RecapTranslationModelNameBackup)

		return &OpenAIClient{
			modelName:                           primaryModel,
			modelNameBackup:                     recapBackupModels,
			sarcasticCondensedModelName:         condensedPrimaryModel,
			sarcasticCondensedModelBackup:       condensedBackupModels,
			checkModelName:                      checkPrimaryModel,
			checkModelNameBackup:                checkBackupModels,
			forceCondensedPrimaryFailureForTest: params.Config.OpenAI.ForceCondensedPrimaryFailureForTest,
			forceCheckModelFailure:              params.Config.OpenAI.ForceCheckModelFailure,
			enableVerbosePayloadLogs:            params.Config.OpenAI.EnableVerbosePayloadLogs,
			defaultSummarizationLanguage:        lo.Ternary(params.Config.OpenAI.ChatHistoriesSummarizationLanguage == "", "Simplified Chinese", params.Config.OpenAI.ChatHistoriesSummarizationLanguage),
			recapTimezoneOffsetSeconds:          int(params.Config.TimezoneShiftSeconds),
			recapFactCheckEnabled:               params.Config.OpenAI.RecapFactCheckEnabled,
			mediaModelName:                      lo.Ternary(params.Config.MediaUnderstanding.ModelName == "", primaryModel, params.Config.MediaUnderstanding.ModelName),
			mediaModelNameBackup:                normalizeModelList(params.Config.MediaUnderstanding.ModelNameBackup),
			mediaLimiter:                        ratelimit.New(2),
			client:                              client,
			tiktokenEncoding:                    tokenizer,
			ent:                                 params.Ent,
			logger:                              params.Logger,
			limiter:                             limiter,
			enableMetricRecordForTokens:         enableMetricRecordForTokens,
			recapTranslationModelName:           translationPrimaryModel,
			recapTranslationModelBackup:         translationBackupModels,
			translationLimiter:                  ratelimit.New(4),
			translationRequestTimeout:           defaultRecapTranslationRequestTimeout,
			translationCheckRequestTimeout:      defaultRecapTranslationCheckRequestTimeout,
		}, nil
	}
}

func (c *OpenAIClient) GetModelName() string {
	return c.modelName
}

func (c *OpenAIClient) GetSarcasticCondensedModelName() string {
	return c.sarcasticCondensedModelName
}

func shouldFallbackByError(err error) bool {
	if err == nil {
		return false
	}

	if errors.Is(err, context.Canceled) {
		return false
	}

	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}

	var apiErr *openai.APIError
	if errors.As(err, &apiErr) {
		return true
	}

	return true
}

func parseModelList(raw string) []string {
	if raw == "" {
		return []string{}
	}

	parts := strings.Split(raw, ",")
	seen := make(map[string]struct{}, len(parts))
	models := make([]string, 0, len(parts))
	for _, part := range parts {
		model := strings.TrimSpace(part)
		if model == "" {
			continue
		}
		if _, ok := seen[model]; ok {
			continue
		}
		seen[model] = struct{}{}
		models = append(models, model)
	}

	return models
}

func normalizeModelList(raw string) string {
	return strings.Join(parseModelList(raw), ", ")
}

func filterBackupModels(raw string, excludes ...string) []string {
	excludeSet := make(map[string]struct{}, len(excludes))
	for _, exclude := range excludes {
		model := strings.TrimSpace(exclude)
		if model == "" {
			continue
		}
		excludeSet[model] = struct{}{}
	}

	filtered := make([]string, 0)
	for _, model := range parseModelList(raw) {
		if _, excluded := excludeSet[model]; excluded {
			continue
		}
		filtered = append(filtered, model)
	}

	return filtered
}

func (c *OpenAIClient) recapBackupModels() []string {
	return filterBackupModels(c.modelNameBackup, c.modelName)
}

func (c *OpenAIClient) condensedBackupModels() []string {
	return filterBackupModels(c.sarcasticCondensedModelBackup, c.sarcasticCondensedModelName)
}

func (c *OpenAIClient) checkBackupModels() []string {
	return filterBackupModels(c.checkModelNameBackup, c.checkModelName)
}

// mediaModels lists the media model, then its backups in the order to try.
func (c *OpenAIClient) mediaModels() []string {
	primary := lo.Ternary(c.mediaModelName == "", c.modelName, c.mediaModelName)

	return append([]string{primary}, filterBackupModels(c.mediaModelNameBackup, primary)...)
}

func normalizeCondensedDisplayText(content string) string {
	normalized := strings.TrimSpace(content)
	normalized = strings.ReplaceAll(normalized, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	lines := strings.Split(normalized, "\n")
	cleanedLines := make([]string, 0, len(lines))
	previousEmpty := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			if previousEmpty {
				continue
			}
			previousEmpty = true
			cleanedLines = append(cleanedLines, "")
			continue
		}

		previousEmpty = false
		cleanedLines = append(cleanedLines, trimmed)
	}

	return strings.TrimSpace(strings.Join(cleanedLines, "\n"))
}

func isJSONLikeCondensedOutput(content string) bool {
	candidate := strings.TrimSpace(content)
	if candidate == "" {
		return false
	}

	var decoded any
	if err := json.Unmarshal([]byte(candidate), &decoded); err == nil {
		switch decoded.(type) {
		case map[string]any, []any:
			return true
		}
	}

	if strings.HasPrefix(candidate, "{") && strings.HasSuffix(candidate, "}") {
		return true
	}

	if strings.HasPrefix(candidate, "[") && strings.HasSuffix(candidate, "]") {
		return true
	}

	return false
}

func invalidCondensedOutputReason(content string) string {
	candidate := strings.TrimSpace(content)
	if candidate == "" {
		return "no content generated"
	}

	if strings.Contains(candidate, "```") {
		return "condensed output contains code fence"
	}

	if isJSONLikeCondensedOutput(candidate) {
		return "condensed output is json-like"
	}

	return ""
}

// condensedOutputLogSampleRunes caps how much rejected model output a warning
// carries. A valid overview is 200-300 characters, so most rejected outputs
// fit whole and the log shows where the format went wrong.
const condensedOutputLogSampleRunes = 1000

func condensedOutputLogSample(content string) string {
	runes := []rune(content)
	if len(runes) <= condensedOutputLogSampleRunes {
		return content
	}

	return string(runes[:condensedOutputLogSampleRunes]) + "…"
}

func normalizeCondensedOutputContent(content string) (string, error) {
	trimmed := strings.TrimSpace(content)
	if reason := invalidCondensedOutputReason(trimmed); reason != "" {
		return "", errors.New(reason)
	}

	return normalizeCondensedDisplayText(trimmed), nil
}

func isCondensedUnorderedListItem(line string) bool {
	return strings.HasPrefix(line, "- ") || strings.HasPrefix(line, "* ")
}

// normalizeStructuredCondensedOutputContent validates the condensed overview:
// exactly one paragraph on a single line with no headings or unordered-list
// markers. Inline bold/italic/code and punctuation are allowed.
func normalizeStructuredCondensedOutputContent(content string) (string, error) {
	normalized, err := normalizeCondensedOutputContent(content)
	if err != nil {
		return "", err
	}

	lines := make([]string, 0, 1)
	for _, line := range strings.Split(normalized, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}

		lines = append(lines, trimmed)
	}
	if len(lines) != 1 {
		return "", errors.New("condensed output is not a single line")
	}
	if strings.HasPrefix(lines[0], "#") {
		return "", errors.New("condensed output contains a heading")
	}
	if isCondensedUnorderedListItem(lines[0]) {
		return "", errors.New("condensed output contains an unordered-list item")
	}

	return lines[0], nil
}

// recapScratchLinePattern matches lines that are program statements rather
// than recap prose: imports, print calls, and assignments of a list, set, or
// string literal. Models sometimes paste such working notes into the answer.
var recapScratchLinePattern = regexp.MustCompile(
	`(?m)^[ \t]*(?:import[ \t]+\w|from[ \t]+\w+[ \t]+import[ \t]|print\(|[A-Za-z_][A-Za-z0-9_]*[ \t]*=[ \t]*(?:\[|\{|"|'))`,
)

// recapOutputProblem returns why a detailed recap response cannot be shown to
// users, or an empty string when it is usable. The phrases read naturally
// after "primary model returned" and "backup model returned".
func recapOutputProblem(resp openai.ChatCompletionResponse) string {
	if len(resp.Choices) == 0 {
		return "empty recap content"
	}

	content := strings.TrimSpace(resp.Choices[0].Message.Content)

	switch {
	case content == "":
		return "empty recap content"
	case strings.Contains(content, "```") || strings.Contains(content, "~~~"):
		return "recap content with a code fence"
	case recapScratchLinePattern.MatchString(content):
		return "recap content with code-like working notes"
	case resp.Choices[0].FinishReason == openai.FinishReasonLength:
		return "recap content cut off by the output limit"
	}

	return ""
}

func (c *OpenAIClient) callChatCompletionWithModel(
	ctx context.Context,
	model string,
	messages []openai.ChatCompletionMessage,
	temperature *float32,
) (openai.ChatCompletionResponse, error) {
	c.limiter.Take()

	request := openai.ChatCompletionRequest{
		Model:    model,
		Messages: messages,
	}
	if temperature != nil {
		request.Temperature = *temperature
	}

	return c.createChatCompletion(ctx, request)
}

func (c *OpenAIClient) logWarn(message string, fields ...zap.Field) {
	if c.logger == nil {
		return
	}

	c.logger.Warn(message, fields...)
}

func (c *OpenAIClient) logInfo(message string, fields ...zap.Field) {
	if c.logger == nil {
		return
	}

	c.logger.Info(message, fields...)
}

func (c *OpenAIClient) logChatCompletionPayload(
	stage string,
	operation string,
	model string,
	body any,
) {
	if !c.enableVerbosePayloadLogs {
		return
	}

	b, err := json.Marshal(body)
	if err != nil {
		c.logWarn("failed to marshal openai payload body for verbose logs",
			zap.String("stage", stage),
			zap.String("operation", operation),
			zap.String("model", model),
			zap.Error(err),
		)
		return
	}

	c.logInfo("openai verbose payload",
		zap.String("stage", stage),
		zap.String("operation", operation),
		zap.String("model", model),
		zap.String("body", string(b)),
	)
}

func (c *OpenAIClient) logVerboseTextBody(stage string, content string) {
	if !c.enableVerbosePayloadLogs {
		return
	}

	c.logInfo("openai verbose text content",
		zap.String("stage", stage),
		zap.String("content", content),
	)
}

func (c *OpenAIClient) callChatCompletionWithModelAndVerboseLog(
	ctx context.Context,
	operation string,
	model string,
	messages []openai.ChatCompletionMessage,
	temperature *float32,
) (openai.ChatCompletionResponse, error) {
	request := openai.ChatCompletionRequest{
		Model:    model,
		Messages: messages,
	}
	if temperature != nil {
		request.Temperature = *temperature
	}

	c.logChatCompletionPayload("request", operation, model, request)

	resp, err := c.callChatCompletionWithModel(ctx, model, messages, temperature)
	if err != nil {
		c.logWarn("openai chat completion call failed",
			zap.String("operation", operation),
			zap.String("model", model),
			zap.Error(err),
		)
		return resp, err
	}

	c.logChatCompletionPayload("response", operation, model, resp)

	return resp, nil
}

func (c *OpenAIClient) callCheckModelRepairOnce(
	ctx context.Context,
	model string,
	messages []openai.ChatCompletionMessage,
	operation string,
) (string, string, error) {
	resp, err := c.callChatCompletionWithModelAndVerboseLog(
		ctx,
		operation,
		model,
		messages,
		nil,
	)
	if err != nil {
		return "", "", err
	}

	if len(resp.Choices) == 0 {
		return "", "", errors.New("check model returned empty choices")
	}

	checked := strings.TrimSpace(resp.Choices[0].Message.Content)
	normalized, normalizeErr := normalizeStructuredCondensedOutputContent(checked)
	if normalizeErr != nil {
		c.logger.Warn("check model returned invalid condensed output",
			zap.String("operation", operation),
			zap.String("check_model", model),
			zap.Error(normalizeErr),
			zap.Int("output_runes", utf8.RuneCountInString(checked)),
			zap.String("output_sample", condensedOutputLogSample(checked)),
		)
		return "", "", fmt.Errorf("check model returned invalid condensed output: %w", normalizeErr)
	}

	usedModel := strings.TrimSpace(resp.Model)
	if usedModel == "" {
		usedModel = model
	}

	return normalized, usedModel, nil
}

func (c *OpenAIClient) repairCondensedOutputByCheckModel(ctx context.Context, rawOutput string, language string) (string, string, bool, error) {
	condensedTrace := condensedExecutionTraceFromContext(ctx)
	var checkTrace *ConditionalModelExecutionTrace
	if condensedTrace != nil {
		checkTrace = &condensedTrace.Check
		checkTrace.Attempted = true
	}

	if c.checkModelName == "" {
		err := errors.New("check model is not configured")
		if checkTrace != nil {
			checkTrace.FailureReason = err.Error()
		}
		return "", "", false, err
	}

	targetLanguage := i18n.PromptLanguageName(language)

	sb := new(strings.Builder)
	if err := CheckCondensedOutputUserPrompt.Execute(sb, CheckCondensedOutputInputs{
		RawOutput: rawOutput,
		Language:  targetLanguage,
	}); err != nil {
		if checkTrace != nil {
			checkTrace.Generation.PrimaryFailed = true
			checkTrace.Generation.PrimaryFailureReason = err.Error()
			checkTrace.FailureReason = err.Error()
		}
		return "", "", false, err
	}

	messages := chatDerivedMessages(
		CheckCondensedOutputSystemPrompt,
		sb.String(),
		checkCondensedOutputFinalInstructionForLanguage(targetLanguage),
		false,
	)

	var checked string
	var checkUsedModel string
	var err error
	if c.forceCheckModelFailure {
		err = errors.New("check model forced failure via env switch")
		c.logWarn("check model repair forced to fail for local validation",
			zap.String("check_model", c.checkModelName),
		)
	} else {
		checked, checkUsedModel, err = c.callCheckModelRepairOnce(
			ctx,
			c.checkModelName,
			messages,
			"check_model_condensed_repair_primary",
		)
	}
	if err == nil {
		if checkTrace != nil {
			checkTrace.Generation.PrimaryUsedModel = checkUsedModel
		}
		return checked, checkUsedModel, false, nil
	}
	if checkTrace != nil {
		checkTrace.Generation.PrimaryFailed = true
		checkTrace.Generation.PrimaryFailureReason = err.Error()
	}

	backupModels := c.checkBackupModels()
	if len(backupModels) == 0 {
		if checkTrace != nil {
			checkTrace.FailureReason = err.Error()
		}
		return "", "", false, err
	}
	if checkTrace != nil {
		checkTrace.Generation.BackupUsed = true
	}

	lastErr := err
	for idx, backupModel := range backupModels {
		checked, backupUsedModel, backupErr := c.callCheckModelRepairOnce(
			ctx,
			backupModel,
			messages,
			fmt.Sprintf("check_model_condensed_repair_backup_%d", idx+1),
		)
		if backupErr != nil {
			lastErr = backupErr
			if checkTrace != nil {
				checkTrace.Generation.BackupFailureReason = backupErr.Error()
			}
			continue
		}

		if checkTrace != nil {
			checkTrace.Generation.PrimaryUsedModel = ""
			checkTrace.Generation.BackupUsedModel = backupUsedModel
			checkTrace.Generation.BackupRequestedModel = backupModel
			checkTrace.Generation.BackupSucceeded = true
			checkTrace.Generation.BackupFailureReason = ""
		}
		return checked, backupUsedModel, true, nil
	}

	if checkTrace != nil {
		checkTrace.Generation.BackupSucceeded = false
		checkTrace.Generation.BackupFailureReason = lastErr.Error()
		checkTrace.FailureReason = lastErr.Error()
	}
	return "", "", true, lastErr
}

// truncateContentBasedOnTokens 基于 token 计算的方式截断文本。
func (c *OpenAIClient) TruncateContentBasedOnTokens(textContent string, limits int) string {
	tokens := c.tiktokenEncoding.Encode(textContent, nil, nil)
	if len(tokens) <= limits {
		return textContent
	}

	truncated := c.tiktokenEncoding.Decode(tokens[:limits])

	for len(truncated) > 0 {
		// 假设 textContent = "小溪河水清澈见底", Encode 结果为 "[31809,36117,103,31106,111,53610,80866,162,122,230,90070,11795,243]"
		// 当 limits = 4, 那么 tokens[:limits] = "[31809,36117,103,31106]", Decode 结果为 "小溪\xe6\xb2"
		// 这里的 \xe6\xb2 是一个不完整的 UTF-8 编码，无法正确解析为一个完整的字符。下面得代码处理这种情况把它去掉。
		r, size := utf8.DecodeLastRuneInString(truncated)
		if r != utf8.RuneError {
			break
		}
		truncated = truncated[:len(truncated)-size]
	}

	return truncated
}

// SplitContentBasedByTokenLimitations 基于 token 计算的方式分割文本。
func (c *OpenAIClient) SplitContentBasedByTokenLimitations(textContent string, limits int) []string {
	slices := make([]string, 0)

	for {
		s := c.TruncateContentBasedOnTokens(textContent, limits)
		slices = append(slices, s)
		textContent = textContent[len(s):]

		if textContent == "" {
			break
		}
	}

	return slices
}

// SummarizeWithQuestionsAsSimplifiedChinese 通过 OpenAI 的 Chat API 来为文章生成摘要和联想问题。
func (c *OpenAIClient) SummarizeWithQuestionsAsSimplifiedChinese(ctx context.Context, title, by, content string) (*openai.ChatCompletionResponse, error) {
	c.limiter.Take()

	resp, err := c.createChatCompletion(
		ctx,
		openai.ChatCompletionRequest{
			Model: c.modelName,
			Messages: []openai.ChatCompletionMessage{
				{
					Role: openai.ChatMessageRoleSystem,
					Content: "" +
						"你是我的网页文章阅读助理。我将为你提供文章的标题、作" +
						"者、所抓取的网页中的正文等信息，然后你将对文章做出总结。\n请你在总结时满足以下要求：" +
						"1. 首先如果文章的标题不是中文的请依据上下文将标题信达雅的翻译为简体中文并放在第一行" +
						"2. 然后从我提供的文章信息中总结出一个三百字以内的文章的摘要" +
						"3. 最后，你将利用你已有的知识和经验，对我提供的文章信息提出 3 个具有创造性和发散思维的问题" +
						"4. 请用简体中文进行回复" +
						"最终你回复的消息格式应像这个例句一样（例句中的双花括号为需要替换的内容）：\n" +
						"{{简体中文标题，可省略}}\n\n摘要：{{文章的摘要}}\n\n关联提问：\n1. {{关联提问 1}}\n2. {{关联提问 2}}\n3. {{关联提问 3}}",
				},
				{
					Role: openai.ChatMessageRoleUser,
					Content: "" +
						"我的第一个要求相关的信息如下：" +
						fmt.Sprintf("文章标题：%s；", title) +
						fmt.Sprintf("文章作者：%s；", by) +
						fmt.Sprintf("文章正文：%s；", content) +
						"接下来请你完成我所要求的任务。",
				},
			},
		},
	)
	if err != nil {
		return nil, err
	}

	if c.enableMetricRecordForTokens {
		err = c.ent.MetricOpenAIChatCompletionTokenUsage.
			Create().
			SetPromptOperation("Summarize With Questions As Simplified Chinese").
			SetPromptTokenUsage(resp.Usage.PromptTokens).
			SetCompletionTokenUsage(resp.Usage.CompletionTokens).
			SetTotalTokenUsage(resp.Usage.TotalTokens).
			SetModelName(c.modelName).
			Exec(ctx)
		if err != nil {
			c.logger.Error("failed to create metric openai chat completion token usage", zap.Error(err),
				zap.String("prompt_operation", "Summarize With Questions As Simplified Chinese"),
				zap.Int("prompt_token_usage", resp.Usage.PromptTokens),
				zap.Int("completion_token_usage", resp.Usage.CompletionTokens),
				zap.Int("total_token_usage", resp.Usage.TotalTokens),
				zap.String("model_name", c.modelName),
			)
		}
	}

	return &resp, nil
}

func (c *OpenAIClient) SummarizeOneChatHistory(ctx context.Context, llmFriendlyChatHistory string) (*openai.ChatCompletionResponse, error) {
	c.limiter.Take()

	resp, err := c.createChatCompletion(
		ctx,
		openai.ChatCompletionRequest{
			Model: c.modelName,
			Messages: []openai.ChatCompletionMessage{
				{
					Role: openai.ChatMessageRoleSystem,
					Content: "" +
						"你是我的聊天消息总结助手。我将为你提供一条包含了人物名称、人物用户名、消息" +
						"发送时间、消息内容等信息的消息，因为这条聊天消息有些过长了，我需要你帮我总" +
						"结一下这条消息说了什么。最好一句话概括，如果这条消息有标题的话你可以直接返" +
						"回标题。" +
						"",
				},
				{
					Role: openai.ChatMessageRoleUser,
					Content: "" +
						"消息：\n" +
						llmFriendlyChatHistory + "\n" +
						"请你帮我总结一下。",
				},
			},
		},
	)
	if err != nil {
		return nil, err
	}

	if c.enableMetricRecordForTokens {
		err = c.ent.MetricOpenAIChatCompletionTokenUsage.
			Create().
			SetPromptOperation("Summarize One Chat History").
			SetPromptTokenUsage(resp.Usage.PromptTokens).
			SetCompletionTokenUsage(resp.Usage.CompletionTokens).
			SetTotalTokenUsage(resp.Usage.TotalTokens).
			SetModelName(c.modelName).
			Exec(ctx)
		if err != nil {
			c.logger.Error("failed to create metric openai chat completion token usage",
				zap.Error(err),
				zap.String("prompt_operation", "Summarize One Chat History"),
				zap.Int("prompt_token_usage", resp.Usage.PromptTokens),
				zap.Int("completion_token_usage", resp.Usage.CompletionTokens),
				zap.Int("total_token_usage", resp.Usage.TotalTokens),
				zap.String("model_name", c.modelName),
			)
		}
	}

	return &resp, nil
}

// SummarizeAny 通过 OpenAI 的 Chat API 来为任意内容生成摘要。
func (c *OpenAIClient) SummarizeAny(ctx context.Context, content string) (*openai.ChatCompletionResponse, error) {
	c.limiter.Take()

	sb := new(strings.Builder)

	err := AnySummarizationUserPrompt.Execute(sb, AnySummarizationInputs{
		Content: content,
	})
	if err != nil {
		return nil, err
	}

	resp, err := c.createChatCompletion(
		ctx,
		openai.ChatCompletionRequest{
			Model: c.modelName,
			Messages: []openai.ChatCompletionMessage{
				{
					Role:    openai.ChatMessageRoleSystem,
					Content: AnySummarizationSystemPrompt,
				},
				{
					Role:    openai.ChatMessageRoleUser,
					Content: sb.String(),
				},
			},
		},
	)
	if err != nil {
		return nil, err
	}

	if c.enableMetricRecordForTokens {
		err = c.ent.MetricOpenAIChatCompletionTokenUsage.
			Create().
			SetPromptOperation("Summarize Any").
			SetPromptTokenUsage(resp.Usage.PromptTokens).
			SetCompletionTokenUsage(resp.Usage.CompletionTokens).
			SetTotalTokenUsage(resp.Usage.TotalTokens).
			SetModelName(c.modelName).
			Exec(ctx)
		if err != nil {
			c.logger.Error("failed to create metric openai chat completion token usage",
				zap.Error(err),
				zap.String("prompt_operation", "Summarize Any"),
				zap.Int("prompt_token_usage", resp.Usage.PromptTokens),
				zap.Int("completion_token_usage", resp.Usage.CompletionTokens),
				zap.Int("total_token_usage", resp.Usage.TotalTokens),
				zap.String("model_name", c.modelName),
			)
		}
	}

	return &resp, nil
}

func (c *OpenAIClient) recapSystemPrompt(prompt string) string {
	location := time.FixedZone("", c.recapTimezoneOffsetSeconds)
	year := time.Now().In(location).Year()

	return fmt.Sprintf("%s\n\nCurrent year: %d.\n\n%s", prompt, year, recapFactCheckSystemInstructions)
}

// chatDerivedMessages builds a request whose user content comes from chat
// text. The content goes in its own user message and the bot-written
// finalInstruction comes last, because the gateway looks only at the last
// user message to decide whether to attach web tools. With webTools, the final
// message also carries the fact-check trigger.
func chatDerivedMessages(systemPrompt, content, finalInstruction string, webTools bool) []openai.ChatCompletionMessage {
	if webTools {
		finalInstruction += recapFactCheckUserInstruction
	}

	return []openai.ChatCompletionMessage{
		{Role: openai.ChatMessageRoleSystem, Content: systemPrompt},
		{Role: openai.ChatMessageRoleUser, Content: content},
		{Role: openai.ChatMessageRoleUser, Content: finalInstruction},
	}
}

func (c *OpenAIClient) SummarizeChatHistories(ctx context.Context, llmFriendlyChatHistories string, language string) (*openai.ChatCompletionResponse, error) {
	trace := recapExecutionTraceFromContext(ctx)
	if trace != nil {
		trace.Generation.PrimaryModel = c.modelName
		trace.Generation.BackupModel = c.modelNameBackup
	}

	sb := new(strings.Builder)

	err := ChatHistorySummarizationUserPrompt.Execute(
		sb,
		NewChatHistorySummarizationPromptInputs(
			llmFriendlyChatHistories,
			language,
		),
	)
	if err != nil {
		return nil, err
	}

	messages := chatDerivedMessages(
		c.recapSystemPrompt(ChatHistorySummarizationSystemPrompt),
		sb.String(),
		recapFinalInstruction,
		c.recapFactCheckEnabled,
	)

	return c.completeRecap(ctx, "recap", "Summarize Chat Histories", messages)
}

// completeRecap sends a detailed recap request to the primary model, falls
// back to the backup models when the primary fails or returns an unusable
// recap, and records token usage under metricOperation. operation prefixes
// the names used in verbose payload logs.
func (c *OpenAIClient) completeRecap(
	ctx context.Context,
	operation string,
	metricOperation string,
	messages []openai.ChatCompletionMessage,
) (*openai.ChatCompletionResponse, error) {
	trace := recapExecutionTraceFromContext(ctx)

	tryRecapBackupModels := func(operationPrefix string) (openai.ChatCompletionResponse, string, string, error) {
		var lastErr error
		for idx, backupModel := range c.recapBackupModels() {
			backupResp, backupErr := c.callChatCompletionWithModelAndVerboseLog(
				ctx,
				fmt.Sprintf("%s_%d", operationPrefix, idx+1),
				backupModel,
				messages,
				nil,
			)
			if backupErr != nil {
				lastErr = backupErr
				continue
			}

			c.removeRecapNoise(ctx, &backupResp)

			if problem := recapOutputProblem(backupResp); problem != "" {
				lastErr = fmt.Errorf("backup model returned %s", problem)

				c.logWarn("backup model returned an unusable recap",
					zap.String("backup_model", backupModel),
					zap.String("problem", problem),
				)

				continue
			}

			usedModel := backupModel
			if backupResp.Model != "" {
				usedModel = backupResp.Model
			}

			return backupResp, backupModel, usedModel, nil
		}

		if lastErr == nil {
			lastErr = errors.New("all backup recap models failed")
		}
		return openai.ChatCompletionResponse{}, "", "", lastErr
	}

	usedModel := c.modelName

	resp, err := c.callChatCompletionWithModelAndVerboseLog(
		ctx,
		operation+"_primary",
		c.modelName,
		messages,
		nil,
	)
	primaryAnswered := err == nil

	if err != nil {
		if shouldFallbackByError(err) && len(c.recapBackupModels()) > 0 {
			if trace != nil {
				trace.Generation.PrimaryFailed = true
				trace.Generation.PrimaryFailureReason = err.Error()
				trace.Generation.BackupUsed = true
			}

			c.logger.Warn("primary model failed, switching to backup model for recap",
				zap.String("primary_model", c.modelName),
				zap.String("backup_models", c.modelNameBackup),
				zap.Error(err),
			)

			backupResp, backupRequestedModel, backupUsedModel, backupErr := tryRecapBackupModels(operation + "_backup_after_primary_error")
			if backupErr != nil {
				if trace != nil {
					trace.Generation.BackupSucceeded = false
					trace.Generation.BackupFailureReason = backupErr.Error()
				}
				return nil, backupErr
			}

			resp = backupResp
			usedModel = backupUsedModel
			if trace != nil {
				trace.Generation.BackupSucceeded = true
				trace.Generation.PrimaryUsedModel = ""
				trace.Generation.BackupUsedModel = backupUsedModel
				trace.Generation.BackupRequestedModel = backupRequestedModel
			}
		} else {
			if trace != nil {
				trace.Generation.PrimaryFailed = true
				trace.Generation.PrimaryFailureReason = err.Error()
			}
			return nil, err
		}
	}

	if resp.Model != "" {
		usedModel = resp.Model
	}
	if trace != nil {
		if !trace.Generation.BackupUsed {
			trace.Generation.PrimaryUsedModel = usedModel
		}
	}
	c.logVerboseTextBody("recap.raw_model_output", lo.Ternary(len(resp.Choices) > 0, resp.Choices[0].Message.Content, ""))

	// Backup answers were already inspected when they were fetched.
	if primaryAnswered {
		c.removeRecapNoise(ctx, &resp)
	}

	//nolint:nestif // The fallback flow predates this check; flattening it is a separate change.
	if problem := recapOutputProblem(resp); problem != "" {
		primaryFailureReason := "primary model returned " + problem

		if len(c.recapBackupModels()) > 0 && (trace == nil || !trace.Generation.BackupUsed) {
			if trace != nil {
				trace.Generation.PrimaryFailed = true
				trace.Generation.PrimaryFailureReason = primaryFailureReason
				trace.Generation.BackupUsed = true
			}

			c.logger.Warn("primary model returned an unusable recap, retrying with backup model",
				zap.String("primary_model", c.modelName),
				zap.String("backup_models", c.modelNameBackup),
				zap.String("problem", problem),
			)

			backupResp, backupRequestedModel, backupUsedModel, backupErr := tryRecapBackupModels(operation + "_backup_after_empty_content")
			if backupErr != nil {
				if trace != nil {
					trace.Generation.BackupSucceeded = false
					trace.Generation.BackupFailureReason = backupErr.Error()
				}
				return nil, backupErr
			}

			resp = backupResp
			usedModel = backupUsedModel
			if trace != nil {
				trace.Generation.BackupSucceeded = true
				trace.Generation.PrimaryUsedModel = ""
				trace.Generation.BackupUsedModel = backupUsedModel
				trace.Generation.BackupRequestedModel = backupRequestedModel
			}
		} else {
			if trace != nil {
				trace.Generation.PrimaryFailed = true
				trace.Generation.PrimaryFailureReason = primaryFailureReason
			}

			return nil, errors.New(primaryFailureReason)
		}
	}

	if trace != nil && trace.Generation.PrimaryUsedModel == "" && !trace.Generation.BackupUsed {
		trace.Generation.PrimaryUsedModel = usedModel
	}

	if c.enableMetricRecordForTokens {
		err = c.ent.MetricOpenAIChatCompletionTokenUsage.
			Create().
			SetPromptOperation(metricOperation).
			SetPromptTokenUsage(resp.Usage.PromptTokens).
			SetCompletionTokenUsage(resp.Usage.CompletionTokens).
			SetTotalTokenUsage(resp.Usage.TotalTokens).
			SetModelName(usedModel).
			Exec(ctx)
		if err != nil {
			c.logger.Error("failed to create metric openai chat completion token usage",
				zap.Error(err),
				zap.String("prompt_operation", metricOperation),
				zap.Int("prompt_token_usage", resp.Usage.PromptTokens),
				zap.Int("completion_token_usage", resp.Usage.CompletionTokens),
				zap.Int("total_token_usage", resp.Usage.TotalTokens),
				zap.String("model_name", usedModel),
			)
		}
	}

	return &resp, nil
}

func (c *OpenAIClient) SarcasticCondense(ctx context.Context, chatHistory string, language string) (string, error) {
	trace := condensedExecutionTraceFromContext(ctx)
	if trace != nil {
		trace.Generation.PrimaryModel = c.sarcasticCondensedModelName
		trace.Generation.BackupModel = c.sarcasticCondensedModelBackup
		trace.Check.Generation.PrimaryModel = c.checkModelName
		trace.Check.Generation.BackupModel = c.checkModelNameBackup
	}

	if chatHistory == "" {
		return "", nil
	}

	targetLanguage := i18n.PromptLanguageName(language)

	var userPrompt bytes.Buffer
	err := SarcasticCondensedUserPrompt.Execute(&userPrompt, SarcasticCondensedSummaryInputs{
		ChatHistory: chatHistory,
		Language:    targetLanguage,
	})
	if err != nil {
		return "", err
	}

	messages := chatDerivedMessages(
		condensedSystemPromptWithLanguage(c.recapSystemPrompt(SarcasticCondensedSystemPrompt), targetLanguage),
		userPrompt.String(),
		condensedFinalInstructionForLanguage(targetLanguage),
		c.recapFactCheckEnabled,
	)

	temperature := float32(0.7)
	usedModel := c.sarcasticCondensedModelName
	tryRepairInvalidCondensedOutput := func(rawOutput string) (string, bool, error) {
		if strings.TrimSpace(rawOutput) == "" || c.checkModelName == "" {
			return "", false, nil
		}

		checked, checkUsedModel, checkBackupTried, checkErr := c.repairCondensedOutputByCheckModel(ctx, rawOutput, language)
		if checkErr != nil {
			if trace != nil {
				trace.Check.FailureReason = checkErr.Error()
			}
			c.logWarn("check model failed to repair condensed output",
				zap.Error(checkErr),
				zap.String("check_model", c.checkModelName),
			)
			return "", true, checkErr
		}

		normalized, normalizeErr := normalizeStructuredCondensedOutputContent(checked)
		if normalizeErr != nil {
			if trace != nil {
				trace.Check.FailureReason = normalizeErr.Error()
			}
			c.logWarn("check model repaired condensed output is still invalid",
				zap.Error(normalizeErr),
				zap.String("check_model", checkUsedModel),
			)
			return "", true, normalizeErr
		}

		c.logInfo("check model repaired condensed output",
			zap.String("check_model", checkUsedModel),
			zap.Bool("check_backup_used", checkBackupTried),
		)
		if trace != nil {
			trace.Check.Succeeded = true
			trace.Check.FailureReason = ""
		}

		return normalized, true, nil
	}

	// tryCondensedBackupModels moves to the next backup only when a call fails
	// or returns nothing. A backup that answers with a format problem stops the
	// loop: the Check model repairs that answer instead of another model
	// generating a new one.
	tryCondensedBackupModels := func() (openai.ChatCompletionResponse, string, string, string, error) {
		var lastErr error

		for _, backupModel := range c.condensedBackupModels() {
			backupResp, backupErr := c.callChatCompletionWithModel(
				ctx,
				backupModel,
				messages,
				&temperature,
			)
			if backupErr != nil {
				lastErr = backupErr

				c.logger.Warn("backup model call failed for sarcastic condense",
					zap.String("backup_model", backupModel),
					zap.Error(backupErr),
				)
				continue
			}
			if len(backupResp.Choices) == 0 || strings.TrimSpace(backupResp.Choices[0].Message.Content) == "" {
				lastErr = errors.New("no content generated from backup model")

				c.logger.Warn("backup model returned no condensed content",
					zap.String("backup_model", backupModel),
				)
				continue
			}

			usedBackupModel := backupModel
			if backupResp.Model != "" {
				usedBackupModel = backupResp.Model
			}

			normalizedContent, normalizeErr := normalizeStructuredCondensedOutputContent(backupResp.Choices[0].Message.Content)
			if normalizeErr != nil {
				return backupResp, backupModel, usedBackupModel, backupResp.Choices[0].Message.Content, normalizeErr
			}

			backupResp.Choices[0].Message.Content = normalizedContent

			return backupResp, backupModel, usedBackupModel, "", nil
		}

		if lastErr == nil {
			lastErr = errors.New("all backup condensed models failed")
		}

		return openai.ChatCompletionResponse{}, "", "", "", lastErr
	}

	contentSourceIsBackup := false
	resp, err := c.callChatCompletionWithModel(
		ctx,
		c.sarcasticCondensedModelName,
		messages,
		&temperature,
	)
	if err != nil {
		if shouldFallbackByError(err) && len(c.condensedBackupModels()) > 0 {
			if trace != nil {
				trace.Generation.PrimaryFailed = true
				trace.Generation.PrimaryFailureReason = err.Error()
				trace.Generation.BackupUsed = true
			}

			c.logger.Warn("primary model failed, switching to backup model for sarcastic condense",
				zap.String("primary_model", c.sarcasticCondensedModelName),
				zap.String("backup_models", c.sarcasticCondensedModelBackup),
				zap.Error(err),
			)

			backupResp, backupRequestedModel, backupUsedModel, backupInvalidOutput, backupErr := tryCondensedBackupModels()
			if backupErr != nil {
				if trace != nil {
					trace.Generation.BackupSucceeded = false
					trace.Generation.BackupFailureReason = backupErr.Error()
					if backupUsedModel != "" {
						trace.Generation.BackupUsedModel = backupUsedModel
						trace.Generation.BackupRequestedModel = backupRequestedModel
					}
				}

				if strings.TrimSpace(backupInvalidOutput) != "" {
					resp = backupResp
					usedModel = backupUsedModel
					contentSourceIsBackup = true
				} else {
					return "", backupErr
				}
			}

			if backupErr == nil {
				resp = backupResp
				usedModel = backupUsedModel
				contentSourceIsBackup = true
				if trace != nil {
					trace.Generation.BackupSucceeded = true
					trace.Generation.PrimaryUsedModel = ""
					trace.Generation.BackupUsedModel = backupUsedModel
					trace.Generation.BackupRequestedModel = backupRequestedModel
				}
			}
		} else {
			if trace != nil {
				trace.Generation.PrimaryFailed = true
				trace.Generation.PrimaryFailureReason = err.Error()
			}
			return "", err
		}
	}

	if c.forceCondensedPrimaryFailureForTest &&
		len(c.condensedBackupModels()) > 0 &&
		(trace == nil || !trace.Generation.BackupUsed) {
		forcedErr := errors.New("forced condensed primary failure via env switch")
		c.logger.Warn("force condensed primary failure test mode is enabled, switching to backup model",
			zap.String("primary_model", c.sarcasticCondensedModelName),
			zap.String("backup_models", c.sarcasticCondensedModelBackup),
		)

		if trace != nil {
			trace.Generation.PrimaryFailed = true
			trace.Generation.PrimaryFailureReason = forcedErr.Error()
			trace.Generation.BackupUsed = true
		}

		backupResp, backupRequestedModel, backupUsedModel, backupInvalidOutput, backupErr := tryCondensedBackupModels()
		if backupErr != nil {
			if trace != nil {
				trace.Generation.BackupSucceeded = false
				trace.Generation.BackupFailureReason = backupErr.Error()
				if backupUsedModel != "" {
					trace.Generation.BackupUsedModel = backupUsedModel
					trace.Generation.BackupRequestedModel = backupRequestedModel
				}
			}

			if strings.TrimSpace(backupInvalidOutput) != "" {
				resp = backupResp
				usedModel = backupUsedModel
				contentSourceIsBackup = true
			} else {
				return "", backupErr
			}
		}

		if backupErr == nil {
			resp = backupResp
			usedModel = backupUsedModel
			contentSourceIsBackup = true
			if trace != nil {
				trace.Generation.BackupSucceeded = true
				trace.Generation.PrimaryUsedModel = ""
				trace.Generation.BackupUsedModel = backupUsedModel
				trace.Generation.BackupRequestedModel = backupRequestedModel
			}
		}
	}

	if resp.Model != "" {
		usedModel = resp.Model
	}

	if len(resp.Choices) == 0 || resp.Choices[0].Message.Content == "" {
		if len(c.condensedBackupModels()) > 0 && (trace == nil || !trace.Generation.BackupUsed) {
			if trace != nil {
				trace.Generation.PrimaryFailed = true
				trace.Generation.PrimaryFailureReason = "no content generated from primary model"
				trace.Generation.BackupUsed = true
			}

			backupResp, backupRequestedModel, backupUsedModel, backupInvalidOutput, backupErr := tryCondensedBackupModels()
			if backupErr != nil {
				if trace != nil {
					trace.Generation.BackupSucceeded = false
					trace.Generation.BackupFailureReason = backupErr.Error()
					if backupUsedModel != "" {
						trace.Generation.BackupUsedModel = backupUsedModel
						trace.Generation.BackupRequestedModel = backupRequestedModel
					}
				}

				if strings.TrimSpace(backupInvalidOutput) != "" {
					resp = backupResp
					usedModel = backupUsedModel
					contentSourceIsBackup = true
				} else {
					return "", backupErr
				}
			}

			if backupErr == nil {
				resp = backupResp
				usedModel = backupUsedModel
				contentSourceIsBackup = true
				if trace != nil {
					trace.Generation.BackupSucceeded = true
					trace.Generation.PrimaryUsedModel = ""
					trace.Generation.BackupUsedModel = backupUsedModel
					trace.Generation.BackupRequestedModel = backupRequestedModel
				}
			}
		} else {
			if trace != nil {
				trace.Generation.PrimaryFailed = true
				trace.Generation.PrimaryFailureReason = "no content generated from primary model"
			}
			return "", fmt.Errorf("no content generated")
		}
	}

	normalizedContent, normalizeErr := normalizeStructuredCondensedOutputContent(resp.Choices[0].Message.Content)
	if normalizeErr == nil {
		resp.Choices[0].Message.Content = normalizedContent
	} else {
		// The model answered, so this is a format problem, not a failed call.
		// The Check model repairs the answer; backups are not asked to
		// generate a new one.
		invalidOutput := resp.Choices[0].Message.Content
		c.logger.Warn("condensed output is invalid",
			zap.String("used_model", usedModel),
			zap.Bool("from_backup", contentSourceIsBackup),
			zap.Error(normalizeErr),
			zap.Int("output_runes", utf8.RuneCountInString(invalidOutput)),
			zap.String("output_sample", condensedOutputLogSample(invalidOutput)),
		)
		if trace != nil && !trace.Generation.BackupUsed {
			trace.Generation.PrimaryFailed = true
			trace.Generation.PrimaryFailureReason = normalizeErr.Error()
		}

		repairedOutput, attempted, repairErr := tryRepairInvalidCondensedOutput(invalidOutput)
		if !attempted {
			return "", normalizeErr
		}
		if repairErr != nil {
			return "", repairErr
		}

		resp.Choices[0].Message.Content = repairedOutput
	}

	if trace != nil {
		if contentSourceIsBackup {
			trace.Generation.PrimaryUsedModel = ""
			if trace.Generation.BackupUsedModel == "" {
				trace.Generation.BackupUsedModel = usedModel
			}
		} else {
			trace.Generation.PrimaryUsedModel = usedModel
		}
	}

	if c.enableMetricRecordForTokens {
		err = c.ent.MetricOpenAIChatCompletionTokenUsage.
			Create().
			SetPromptOperation("Sarcastic Condense").
			SetPromptTokenUsage(resp.Usage.PromptTokens).
			SetCompletionTokenUsage(resp.Usage.CompletionTokens).
			SetTotalTokenUsage(resp.Usage.TotalTokens).
			SetModelName(usedModel).
			Exec(ctx)
		if err != nil {
			c.logger.Error("failed to record token usage", zap.Error(err))
		}
	}

	return resp.Choices[0].Message.Content, nil
}
