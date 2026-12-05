package openai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/nekomeowww/insights-bot/internal/configs"
	"github.com/nekomeowww/insights-bot/pkg/i18n"
	"github.com/sashabaranov/go-openai"
	"go.uber.org/zap"
)

const defaultRecapTranslationRequestTimeout = 90 * time.Second

// ErrCheckModelNotConfigured is returned when recap translation verification
// cannot run because CHECK_MODEL is not configured.
var ErrCheckModelNotConfigured = errors.New("check model is not configured")

var (
	translationRefMarkerPattern  = regexp.MustCompile(`\{\{tg-ref:[^{}\r\n]*\}\}`)
	translationHTMLTagPattern    = regexp.MustCompile(`(?i)</?[a-z][^>\r\n]*>`)
	translationInlineLinkPattern = regexp.MustCompile(`!?\[([^\]\r\n]+)\]\([^)\r\n]+\)`)
)

// RecapTranslationRequest holds the structured recap content to translate
// before Telegram message-reference placeholders are expanded.
type RecapTranslationRequest struct {
	SourceLanguage string
	TargetLanguage string
	Condensed      string
	DetailedParts  []string
}

// RecapTranslationResult holds the translated and CHECK_MODEL-verified recap
// content ready for deterministic sanitization and reference resolution.
type RecapTranslationResult struct {
	TargetLanguage string
	Condensed      string
	DetailedParts  []string
}

type recapTranslationPayload struct {
	Condensed     string   `json:"condensed"`
	DetailedParts []string `json:"detailed_parts"`
}

type recapTranslationInputEnvelope struct {
	SourceLanguage string   `json:"source_language,omitempty"`
	TargetLanguage string   `json:"target_language"`
	Condensed      string   `json:"condensed"`
	DetailedParts  []string `json:"detailed_parts"`
}

type recapTranslationCheckEnvelope struct {
	SourceLanguage string                  `json:"source_language,omitempty"`
	TargetLanguage string                  `json:"target_language"`
	Source         recapTranslationPayload `json:"source"`
	Draft          recapTranslationPayload `json:"draft"`
	DetectedIssues []string                `json:"detected_issues"`
}

// GetRecapTranslationModelName returns the primary model configured for recap
// translation, defaulting to configs.DefaultRecapTranslationModelName.
func (c *OpenAIClient) GetRecapTranslationModelName() string {
	return c.recapTranslationModel()
}

func (c *OpenAIClient) recapTranslationModel() string {
	if model := strings.TrimSpace(c.recapTranslationModelName); model != "" {
		return model
	}

	return configs.DefaultRecapTranslationModelName
}

func (c *OpenAIClient) recapTranslationBackupModels() []string {
	return filterBackupModels(c.recapTranslationModelBackup, c.recapTranslationModel())
}

func (c *OpenAIClient) recapTranslationRequestTimeout() time.Duration {
	if c.translationRequestTimeout > 0 {
		return c.translationRequestTimeout
	}

	return defaultRecapTranslationRequestTimeout
}

func (c *OpenAIClient) takeTranslationRateLimit() {
	if c.translationLimiter != nil {
		c.translationLimiter.Take()
	}
}

func (c *OpenAIClient) logError(message string, fields ...zap.Field) {
	if c.logger == nil {
		return
	}

	c.logger.Error(message, fields...)
}

// TranslateRecap translates condensed and detailed recap parts into the
// requested canonical target language and verifies/repairs every translated
// output with CHECK_MODEL (falling back through CHECK_MODEL_backup).
func (c *OpenAIClient) TranslateRecap(ctx context.Context, req RecapTranslationRequest) (*RecapTranslationResult, error) {
	primaryModel := c.recapTranslationModel()

	trace := translationExecutionTraceFromContext(ctx)
	if trace != nil {
		trace.Generation.PrimaryModel = primaryModel
		trace.Generation.BackupModel = c.recapTranslationModelBackup
		trace.Check.Generation.PrimaryModel = c.checkModelName
		trace.Check.Generation.BackupModel = c.checkModelNameBackup
	}

	targetGuidance, err := validateRecapTranslationRequest(req)
	if err != nil {
		return nil, err
	}

	if strings.TrimSpace(c.checkModelName) == "" {
		if trace != nil {
			trace.Check.Attempted = true
			trace.Check.FailureReason = ErrCheckModelNotConfigured.Error()
		}

		return nil, ErrCheckModelNotConfigured
	}

	draft, err := c.generateRecapTranslation(ctx, req, targetGuidance, trace)
	if err != nil {
		return nil, err
	}

	verified, err := c.verifyRecapTranslationWithCheckModel(ctx, req, targetGuidance, draft, trace)
	if err != nil {
		return nil, err
	}

	return verified, nil
}

func validateRecapTranslationRequest(req RecapTranslationRequest) (string, error) {
	targetGuidance, err := translationTargetGuidance(req.TargetLanguage)
	if err != nil {
		return "", err
	}

	if req.SourceLanguage != "" && !i18n.IsSupportedUILanguage(req.SourceLanguage) {
		return "", fmt.Errorf("unsupported source translation language %q", req.SourceLanguage)
	}

	hasContent := strings.TrimSpace(req.Condensed) != ""

	for _, part := range req.DetailedParts {
		if strings.TrimSpace(part) != "" {
			hasContent = true

			break
		}
	}

	if !hasContent {
		return "", errors.New("recap translation input is empty")
	}

	return targetGuidance, nil
}

func (c *OpenAIClient) generateRecapTranslation(
	ctx context.Context,
	req RecapTranslationRequest,
	targetGuidance string,
	trace *TranslationExecutionTrace,
) (recapTranslationPayload, error) {
	detailedParts := req.DetailedParts
	if detailedParts == nil {
		detailedParts = []string{}
	}

	inputJSON, err := json.Marshal(recapTranslationInputEnvelope{
		SourceLanguage: req.SourceLanguage,
		TargetLanguage: req.TargetLanguage,
		Condensed:      req.Condensed,
		DetailedParts:  detailedParts,
	})
	if err != nil {
		return recapTranslationPayload{}, fmt.Errorf("marshal recap translation input: %w", err)
	}

	messages := chatDerivedMessages(
		buildRecapTranslationSystemPrompt(targetGuidance),
		string(inputJSON),
		translateRecapFinalInstruction,
		false,
	)

	primaryModel := c.recapTranslationModel()

	draft, usedModel, usage, primaryErr := c.callTranslationGenerationOnce(ctx, primaryModel, messages, "translate_recap_primary")
	if primaryErr == nil {
		if trace != nil {
			trace.Generation.PrimaryUsedModel = usedModel
		}

		c.recordTranslationTokenUsage(ctx, "Translate Recap", usedModel, usage)

		return draft, nil
	}

	if trace != nil {
		trace.Generation.PrimaryFailed = true
		trace.Generation.PrimaryFailureReason = primaryErr.Error()
	}

	backups := c.recapTranslationBackupModels()
	if ctx.Err() != nil || !shouldFallbackByError(primaryErr) || len(backups) == 0 {
		return recapTranslationPayload{}, primaryErr
	}

	if trace != nil {
		trace.Generation.BackupUsed = true
	}

	c.logWarn("primary translation model failed, switching to backup models",
		zap.String("primary_model", primaryModel),
		zap.String("backup_models", c.recapTranslationModelBackup),
		zap.String("target_language", req.TargetLanguage),
		zap.Error(primaryErr),
	)

	lastErr := primaryErr

	for idx, backupModel := range backups {
		if ctx.Err() != nil {
			lastErr = ctx.Err()

			break
		}

		backupDraft, backupUsedModel, backupUsage, backupErr := c.callTranslationGenerationOnce(
			ctx,
			backupModel,
			messages,
			fmt.Sprintf("translate_recap_backup_%d", idx+1),
		)
		if backupErr != nil {
			lastErr = backupErr
			if trace != nil {
				trace.Generation.BackupFailureReason = backupErr.Error()
			}

			c.logWarn("backup translation model failed",
				zap.String("backup_model", backupModel),
				zap.String("target_language", req.TargetLanguage),
				zap.Error(backupErr),
			)

			continue
		}

		if trace != nil {
			trace.Generation.PrimaryUsedModel = ""
			trace.Generation.BackupRequestedModel = backupModel
			trace.Generation.BackupUsedModel = backupUsedModel
			trace.Generation.BackupSucceeded = true
			trace.Generation.BackupFailureReason = ""
		}

		c.recordTranslationTokenUsage(ctx, "Translate Recap", backupUsedModel, backupUsage)

		return backupDraft, nil
	}

	if trace != nil {
		trace.Generation.BackupSucceeded = false
		trace.Generation.BackupFailureReason = lastErr.Error()
	}

	return recapTranslationPayload{}, lastErr
}

func (c *OpenAIClient) callTranslationCompletion(
	ctx context.Context,
	operation string,
	model string,
	messages []openai.ChatCompletionMessage,
	responseFormat *openai.ChatCompletionResponseFormat,
) (openai.ChatCompletionResponse, error) {
	if err := ctx.Err(); err != nil {
		return openai.ChatCompletionResponse{}, err
	}

	c.takeTranslationRateLimit()

	callCtx, cancel := context.WithTimeout(ctx, c.recapTranslationRequestTimeout())
	defer cancel()

	// Gemini 3.5+ rejects deprecated sampling parameters and unsupported
	// reasoning_effort values; leave Temperature and TopP at their zero values
	// so go-openai omits them from wire JSON.
	request := openai.ChatCompletionRequest{
		Model:          model,
		Messages:       messages,
		ResponseFormat: responseFormat,
	}

	c.logChatCompletionPayload("request", operation, model, request)

	resp, err := c.createChatCompletion(callCtx, request)
	if err != nil {
		c.logWarn("openai translation completion call failed",
			zap.String("operation", operation),
			zap.String("model", model),
			zap.Error(err),
		)

		return resp, err
	}

	c.logChatCompletionPayload("response", operation, model, resp)

	return resp, nil
}

func (c *OpenAIClient) callTranslationGenerationOnce(
	ctx context.Context,
	model string,
	messages []openai.ChatCompletionMessage,
	operation string,
) (recapTranslationPayload, string, openai.Usage, error) {
	resp, err := c.callTranslationCompletion(ctx, operation, model, messages, recapTranslationResponseFormat())
	if err != nil {
		return recapTranslationPayload{}, "", openai.Usage{}, err
	}

	if len(resp.Choices) == 0 {
		return recapTranslationPayload{}, "", openai.Usage{}, errors.New("translation model returned empty choices")
	}

	if resp.Choices[0].FinishReason == openai.FinishReasonLength {
		return recapTranslationPayload{}, "", openai.Usage{}, errors.New("translation output cut off by output limit")
	}

	rawContent := strings.TrimSpace(resp.Choices[0].Message.Content)
	if rawContent == "" {
		return recapTranslationPayload{}, "", openai.Usage{}, errors.New("translation model returned empty content")
	}

	payload, err := parseRecapTranslationPayload(rawContent)
	if err != nil {
		return recapTranslationPayload{}, "", openai.Usage{}, fmt.Errorf("parse translation output: %w", err)
	}

	usedModel := strings.TrimSpace(resp.Model)
	if usedModel == "" {
		usedModel = model
	}

	return payload, usedModel, resp.Usage, nil
}

func (c *OpenAIClient) verifyRecapTranslationWithCheckModel(
	ctx context.Context,
	req RecapTranslationRequest,
	targetGuidance string,
	draft recapTranslationPayload,
	trace *TranslationExecutionTrace,
) (*RecapTranslationResult, error) {
	var checkTrace *ConditionalModelExecutionTrace
	if trace != nil {
		checkTrace = &trace.Check
		checkTrace.Attempted = true
	}

	sourceDetailed := req.DetailedParts
	if sourceDetailed == nil {
		sourceDetailed = []string{}
	}

	draftDetailed := draft.DetailedParts
	if draftDetailed == nil {
		draftDetailed = []string{}
	}

	detectedIssues, _ := validateTranslatedRecap(req, draft)
	if detectedIssues == nil {
		detectedIssues = []string{}
	}

	envelopeJSON, err := json.Marshal(recapTranslationCheckEnvelope{
		SourceLanguage: req.SourceLanguage,
		TargetLanguage: req.TargetLanguage,
		Source: recapTranslationPayload{
			Condensed:     req.Condensed,
			DetailedParts: sourceDetailed,
		},
		Draft: recapTranslationPayload{
			Condensed:     draft.Condensed,
			DetailedParts: draftDetailed,
		},
		DetectedIssues: detectedIssues,
	})
	if err != nil {
		if checkTrace != nil {
			checkTrace.FailureReason = err.Error()
		}

		return nil, fmt.Errorf("marshal recap translation check input: %w", err)
	}

	messages := chatDerivedMessages(
		buildCheckRecapTranslationSystemPrompt(targetGuidance),
		string(envelopeJSON),
		checkRecapTranslationFinalInstruction,
		false,
	)

	var (
		verified       *RecapTranslationResult
		checkUsedModel string
		checkUsage     openai.Usage
		primaryErr     error
	)

	if c.forceCheckModelFailure {
		primaryErr = errors.New("check model forced failure via env switch")

		c.logWarn("translation check model forced to fail for local validation",
			zap.String("check_model", c.checkModelName),
			zap.String("target_language", req.TargetLanguage),
		)
	} else {
		verified, checkUsedModel, checkUsage, primaryErr = c.callTranslationCheckOnce(
			ctx,
			c.checkModelName,
			messages,
			req,
			"check_model_translation_primary",
		)
	}

	if primaryErr == nil {
		if checkTrace != nil {
			checkTrace.Generation.PrimaryUsedModel = checkUsedModel
			checkTrace.Succeeded = true
			checkTrace.FailureReason = ""
		}

		c.recordTranslationTokenUsage(ctx, "Check Recap Translation", checkUsedModel, checkUsage)

		return verified, nil
	}

	if checkTrace != nil {
		checkTrace.Generation.PrimaryFailed = true
		checkTrace.Generation.PrimaryFailureReason = primaryErr.Error()
	}

	backupModels := c.checkBackupModels()
	if ctx.Err() != nil || !shouldFallbackByError(primaryErr) || len(backupModels) == 0 {
		if checkTrace != nil {
			checkTrace.FailureReason = primaryErr.Error()
		}

		return nil, fmt.Errorf("recap translation check failed: %w", primaryErr)
	}

	if checkTrace != nil {
		checkTrace.Generation.BackupUsed = true
	}

	lastErr := primaryErr

	for idx, backupModel := range backupModels {
		if ctx.Err() != nil {
			lastErr = ctx.Err()

			break
		}

		backupResult, backupUsedModel, backupUsage, backupErr := c.callTranslationCheckOnce(
			ctx,
			backupModel,
			messages,
			req,
			fmt.Sprintf("check_model_translation_backup_%d", idx+1),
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
			checkTrace.Generation.BackupRequestedModel = backupModel
			checkTrace.Generation.BackupUsedModel = backupUsedModel
			checkTrace.Generation.BackupSucceeded = true
			checkTrace.Generation.BackupFailureReason = ""
			checkTrace.Succeeded = true
			checkTrace.FailureReason = ""
		}

		c.recordTranslationTokenUsage(ctx, "Check Recap Translation", backupUsedModel, backupUsage)

		return backupResult, nil
	}

	if checkTrace != nil {
		checkTrace.Generation.BackupSucceeded = false
		checkTrace.Generation.BackupFailureReason = lastErr.Error()
		checkTrace.FailureReason = lastErr.Error()
	}

	return nil, fmt.Errorf("recap translation check failed: %w", lastErr)
}

func (c *OpenAIClient) callTranslationCheckOnce(
	ctx context.Context,
	model string,
	messages []openai.ChatCompletionMessage,
	source RecapTranslationRequest,
	operation string,
) (*RecapTranslationResult, string, openai.Usage, error) {
	resp, err := c.callTranslationCompletion(ctx, operation, model, messages, nil)
	if err != nil {
		return nil, "", openai.Usage{}, err
	}

	if len(resp.Choices) == 0 {
		return nil, "", openai.Usage{}, errors.New("check model returned empty choices")
	}

	if resp.Choices[0].FinishReason == openai.FinishReasonLength {
		return nil, "", openai.Usage{}, errors.New("check model output cut off by output limit")
	}

	rawContent := strings.TrimSpace(resp.Choices[0].Message.Content)
	if rawContent == "" {
		return nil, "", openai.Usage{}, errors.New("check model returned empty content")
	}

	payload, err := parseRecapTranslationPayload(rawContent)
	if err != nil {
		return nil, "", openai.Usage{}, fmt.Errorf("parse check model translation output: %w", err)
	}

	issues, validated := validateTranslatedRecap(source, payload)
	if len(issues) > 0 {
		c.logWarn("check model returned invalid translated recap",
			zap.String("operation", operation),
			zap.String("check_model", model),
			zap.Strings("issues", issues),
		)

		return nil, "", openai.Usage{}, fmt.Errorf("invalid translated recap: %s", strings.Join(issues, "; "))
	}

	usedModel := strings.TrimSpace(resp.Model)
	if usedModel == "" {
		usedModel = model
	}

	return &validated, usedModel, resp.Usage, nil
}

func (c *OpenAIClient) recordTranslationTokenUsage(
	ctx context.Context,
	operation string,
	model string,
	usage openai.Usage,
) {
	if !c.enableMetricRecordForTokens || c.ent == nil {
		return
	}

	err := c.ent.MetricOpenAIChatCompletionTokenUsage.
		Create().
		SetPromptOperation(operation).
		SetPromptTokenUsage(usage.PromptTokens).
		SetCompletionTokenUsage(usage.CompletionTokens).
		SetTotalTokenUsage(usage.TotalTokens).
		SetModelName(model).
		Exec(ctx)
	if err != nil {
		c.logError("failed to record translation token usage",
			zap.Error(err),
			zap.String("prompt_operation", operation),
			zap.String("model_name", model),
		)
	}
}

func stripOuterJSONFence(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "```") || !strings.HasSuffix(trimmed, "```") {
		return trimmed
	}

	firstNewline := strings.IndexByte(trimmed, '\n')
	if firstNewline < 0 {
		return trimmed
	}

	inner := strings.TrimSuffix(trimmed[firstNewline+1:], "```")

	return strings.TrimSpace(inner)
}

func parseRecapTranslationPayload(raw string) (recapTranslationPayload, error) {
	candidate := stripOuterJSONFence(raw)
	start := strings.IndexByte(candidate, '{')
	end := strings.LastIndexByte(candidate, '}')

	if start < 0 || end <= start {
		return recapTranslationPayload{}, errors.New("response has no JSON object")
	}

	var decoded struct {
		Condensed     *string   `json:"condensed"`
		DetailedParts *[]string `json:"detailed_parts"`
	}

	decoder := json.NewDecoder(strings.NewReader(candidate[start : end+1]))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&decoded); err != nil {
		return recapTranslationPayload{}, fmt.Errorf("response is not expected JSON: %w", err)
	}

	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return recapTranslationPayload{}, errors.New("response contains trailing content after JSON object")
	}

	if decoded.Condensed == nil {
		return recapTranslationPayload{}, errors.New("missing required field \"condensed\"")
	}

	if decoded.DetailedParts == nil {
		return recapTranslationPayload{}, errors.New("missing required field \"detailed_parts\"")
	}

	return recapTranslationPayload{
		Condensed:     *decoded.Condensed,
		DetailedParts: *decoded.DetailedParts,
	}, nil
}

func validateTranslatedRecap(source RecapTranslationRequest, candidate recapTranslationPayload) ([]string, RecapTranslationResult) {
	normalizedCondensed, condensedIssues := validateTranslatedCondensed(source.Condensed, candidate.Condensed)
	normalizedParts, detailedIssues := validateTranslatedDetailedParts(source.DetailedParts, candidate.DetailedParts)

	issues := make([]string, 0, len(condensedIssues)+len(detailedIssues))
	issues = append(issues, condensedIssues...)
	issues = append(issues, detailedIssues...)

	result := RecapTranslationResult{
		TargetLanguage: source.TargetLanguage,
		Condensed:      normalizedCondensed,
		DetailedParts:  normalizedParts,
	}

	return issues, result
}

func validateTranslatedCondensed(sourceCondensed string, candidateCondensed string) (string, []string) {
	if strings.TrimSpace(sourceCondensed) == "" {
		if strings.TrimSpace(candidateCondensed) != "" {
			return "", []string{"condensed output must be empty when source condensed is empty"}
		}

		return "", nil
	}

	issues := make([]string, 0)

	normalized, err := normalizeStructuredCondensedOutputContent(candidateCondensed)
	if err != nil {
		issues = append(issues, err.Error())
		normalized = strings.TrimSpace(candidateCondensed)
	}

	if strings.Contains(normalized, "~~~") {
		issues = append(issues, "condensed output contains code fence")
	}

	if translationHTMLTagPattern.MatchString(normalized) {
		issues = append(issues, "condensed output contains disallowed raw HTML")
	}

	if translationInlineLinkPattern.MatchString(normalized) {
		issues = append(issues, "condensed output contains markdown link")
	}

	issues = append(issues, checkRefMarkerPreservation("condensed", sourceCondensed, normalized)...)

	if len(issues) > 0 {
		return "", issues
	}

	return normalized, nil
}

func validateTranslatedDetailedParts(sourceParts []string, candidateParts []string) ([]string, []string) {
	if len(candidateParts) != len(sourceParts) {
		return nil, []string{fmt.Sprintf("detailed_parts count mismatch: got %d, want %d", len(candidateParts), len(sourceParts))}
	}

	issues := make([]string, 0)
	normalizedParts := make([]string, len(sourceParts))

	for idx, sourcePart := range sourceParts {
		normalized := normalizeDetailedMarkdown(candidateParts[idx])
		normalizedParts[idx] = normalized

		partLabel := fmt.Sprintf("detailed_parts[%d]", idx)
		issues = append(issues, validateTranslatedDetailedPart(partLabel, sourcePart, normalized)...)
	}

	return normalizedParts, issues
}

func validateTranslatedDetailedPart(label string, sourcePart string, candidatePart string) []string {
	if strings.TrimSpace(sourcePart) == "" {
		if candidatePart != "" {
			return []string{label + " must be empty when source part is empty"}
		}

		return nil
	}

	if candidatePart == "" {
		return []string{label + " is empty"}
	}

	issues := make([]string, 0)

	if strings.Contains(candidatePart, "```") || strings.Contains(candidatePart, "~~~") {
		issues = append(issues, label+" contains code fence")
	}

	if translationHTMLTagPattern.MatchString(candidatePart) {
		issues = append(issues, label+" contains disallowed raw HTML")
	}

	if recapScratchLinePattern.MatchString(candidatePart) {
		issues = append(issues, label+" contains code-like working notes")
	}

	if !strings.Contains(sourcePart, "https://t.me/") && strings.Contains(candidatePart, "https://t.me/") {
		issues = append(issues, label+" contains unexpected Telegram URL")
	}

	issues = append(issues, checkRefMarkerPreservation(label, sourcePart, candidatePart)...)

	return issues
}

func normalizeDetailedMarkdown(content string) string {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")

	return strings.TrimSpace(normalized)
}

func countRefMarkers(text string) map[string]int {
	matches := translationRefMarkerPattern.FindAllString(text, -1)
	counts := make(map[string]int, len(matches))

	for _, marker := range matches {
		counts[marker]++
	}

	return counts
}

func checkRefMarkerPreservation(label string, source string, candidate string) []string {
	sourceCounts := countRefMarkers(source)
	candidateCounts := countRefMarkers(candidate)

	allMarkers := make([]string, 0, len(sourceCounts)+len(candidateCounts))
	seen := make(map[string]struct{}, len(sourceCounts)+len(candidateCounts))

	for marker := range sourceCounts {
		seen[marker] = struct{}{}
		allMarkers = append(allMarkers, marker)
	}

	for marker := range candidateCounts {
		if _, ok := seen[marker]; !ok {
			allMarkers = append(allMarkers, marker)
		}
	}

	sort.Strings(allMarkers)

	issues := make([]string, 0)

	for _, marker := range allMarkers {
		want := sourceCounts[marker]
		got := candidateCounts[marker]

		if got < want {
			issues = append(issues, fmt.Sprintf("%s is missing source marker %s (got %d, want %d)", label, marker, got, want))
		} else if got > want {
			issues = append(issues, fmt.Sprintf("%s has unexpected marker %s (got %d, want %d)", label, marker, got, want))
		}
	}

	sourceStripped := translationRefMarkerPattern.ReplaceAllString(source, "")
	candidateStripped := translationRefMarkerPattern.ReplaceAllString(candidate, "")

	if !strings.Contains(sourceStripped, "tg-ref") && strings.Contains(candidateStripped, "tg-ref") {
		issues = append(issues, label+" contains malformed tg-ref marker")
	}

	return issues
}
