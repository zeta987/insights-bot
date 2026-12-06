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

const (
	defaultRecapTranslationRequestTimeout = 90 * time.Second
	// Checking a long recap with many topics ran past 90 seconds on
	// reasoning check models, so check calls get their own, longer limit.
	defaultRecapTranslationCheckRequestTimeout = 10 * time.Minute
)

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

func (c *OpenAIClient) recapTranslationCheckRequestTimeout() time.Duration {
	if c.translationCheckRequestTimeout > 0 {
		return c.translationCheckRequestTimeout
	}

	return defaultRecapTranslationCheckRequestTimeout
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

type translationFallbackRun[T any] struct {
	client          *OpenAIClient
	genTrace        *GenerationModelExecutionTrace
	usageOperation  string
	backups         []string
	callPrimary     func() (T, string, openai.Usage, error)
	callBackup      func(idx int, model string) (T, string, openai.Usage, error)
	onPrimaryFailed func(err error)
	onBackupFailed  func(model string, err error)
}

func executeTranslationWithFallback[T any](ctx context.Context, run translationFallbackRun[T]) (T, error) {
	var zero T

	result, usedModel, usage, primaryErr := run.callPrimary()
	if primaryErr == nil {
		if run.genTrace != nil {
			run.genTrace.PrimaryUsedModel = usedModel
		}

		run.client.recordTranslationTokenUsage(ctx, run.usageOperation, usedModel, usage)

		return result, nil
	}

	if run.genTrace != nil {
		run.genTrace.PrimaryFailed = true
		run.genTrace.PrimaryFailureReason = primaryErr.Error()
	}

	if ctx.Err() != nil || !shouldFallbackByError(primaryErr) || len(run.backups) == 0 {
		return zero, primaryErr
	}

	if run.genTrace != nil {
		run.genTrace.BackupUsed = true
	}

	if run.onPrimaryFailed != nil {
		run.onPrimaryFailed(primaryErr)
	}

	lastErr := primaryErr

	for idx, backupModel := range run.backups {
		if ctx.Err() != nil {
			lastErr = ctx.Err()

			break
		}

		backupResult, backupUsedModel, backupUsage, backupErr := run.callBackup(idx, backupModel)
		if backupErr != nil {
			lastErr = backupErr
			if run.genTrace != nil {
				run.genTrace.BackupFailureReason = backupErr.Error()
			}

			if run.onBackupFailed != nil {
				run.onBackupFailed(backupModel, backupErr)
			}

			continue
		}

		if run.genTrace != nil {
			run.genTrace.PrimaryUsedModel = ""
			run.genTrace.BackupRequestedModel = backupModel
			run.genTrace.BackupUsedModel = backupUsedModel
			run.genTrace.BackupSucceeded = true
			run.genTrace.BackupFailureReason = ""
		}

		run.client.recordTranslationTokenUsage(ctx, run.usageOperation, backupUsedModel, backupUsage)

		return backupResult, nil
	}

	if run.genTrace != nil {
		run.genTrace.BackupSucceeded = false
		run.genTrace.BackupFailureReason = lastErr.Error()
	}

	return zero, lastErr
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

	var genTrace *GenerationModelExecutionTrace
	if trace != nil {
		genTrace = &trace.Generation
	}

	return executeTranslationWithFallback(ctx, translationFallbackRun[recapTranslationPayload]{
		client:         c,
		genTrace:       genTrace,
		usageOperation: "Translate Recap",
		backups:        c.recapTranslationBackupModels(),
		callPrimary: func() (recapTranslationPayload, string, openai.Usage, error) {
			return c.callTranslationGenerationOnce(ctx, primaryModel, messages, "translate_recap_primary")
		},
		callBackup: func(idx int, backupModel string) (recapTranslationPayload, string, openai.Usage, error) {
			return c.callTranslationGenerationOnce(ctx, backupModel, messages, fmt.Sprintf("translate_recap_backup_%d", idx+1))
		},
		onPrimaryFailed: func(primaryErr error) {
			c.logWarn("primary translation model failed, switching to backup models",
				zap.String("primary_model", primaryModel),
				zap.String("backup_models", c.recapTranslationModelBackup),
				zap.String("target_language", req.TargetLanguage),
				zap.Error(primaryErr),
			)
		},
		onBackupFailed: func(backupModel string, backupErr error) {
			c.logWarn("backup translation model failed",
				zap.String("backup_model", backupModel),
				zap.String("target_language", req.TargetLanguage),
				zap.Error(backupErr),
			)
		},
	})
}

func (c *OpenAIClient) callTranslationCompletion(
	ctx context.Context,
	operation string,
	model string,
	messages []openai.ChatCompletionMessage,
	responseFormat *openai.ChatCompletionResponseFormat,
	timeout time.Duration,
) (openai.ChatCompletionResponse, error) {
	if err := ctx.Err(); err != nil {
		return openai.ChatCompletionResponse{}, err
	}

	c.takeTranslationRateLimit()

	callCtx, cancel := context.WithTimeout(ctx, timeout)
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
	resp, err := c.callTranslationCompletion(ctx, operation, model, messages, recapTranslationResponseFormat(), c.recapTranslationRequestTimeout())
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

	draftDetailed := normalizeCandidateDetailedParts(sourceDetailed, draft.DetailedParts)
	if draftDetailed == nil {
		draftDetailed = []string{}
	}

	normalizedDraft := recapTranslationPayload{
		Condensed:     draft.Condensed,
		DetailedParts: draftDetailed,
	}

	detectedIssues, _ := validateTranslatedRecap(req, normalizedDraft)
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
		Draft:          normalizedDraft,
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

	var checkGenTrace *GenerationModelExecutionTrace
	if checkTrace != nil {
		checkGenTrace = &checkTrace.Generation
	}

	verified, checkErr := executeTranslationWithFallback(ctx, translationFallbackRun[*RecapTranslationResult]{
		client:         c,
		genTrace:       checkGenTrace,
		usageOperation: "Check Recap Translation",
		backups:        c.checkBackupModels(),
		callPrimary: func() (*RecapTranslationResult, string, openai.Usage, error) {
			if c.forceCheckModelFailure {
				c.logWarn("translation check model forced to fail for local validation",
					zap.String("check_model", c.checkModelName),
					zap.String("target_language", req.TargetLanguage),
				)

				return nil, "", openai.Usage{}, errors.New("check model forced failure via env switch")
			}

			return c.callTranslationCheckOnce(
				ctx,
				c.checkModelName,
				messages,
				req,
				"check_model_translation_primary",
			)
		},
		callBackup: func(idx int, backupModel string) (*RecapTranslationResult, string, openai.Usage, error) {
			return c.callTranslationCheckOnce(
				ctx,
				backupModel,
				messages,
				req,
				fmt.Sprintf("check_model_translation_backup_%d", idx+1),
			)
		},
	})
	if checkErr != nil {
		if checkTrace != nil {
			checkTrace.FailureReason = checkErr.Error()
		}

		return nil, fmt.Errorf("recap translation check failed: %w", checkErr)
	}

	if checkTrace != nil {
		checkTrace.Succeeded = true
		checkTrace.FailureReason = ""
	}

	return verified, nil
}

func (c *OpenAIClient) callTranslationCheckOnce(
	ctx context.Context,
	model string,
	messages []openai.ChatCompletionMessage,
	source RecapTranslationRequest,
	operation string,
) (*RecapTranslationResult, string, openai.Usage, error) {
	resp, err := c.callTranslationCompletion(ctx, operation, model, messages, nil, c.recapTranslationCheckRequestTimeout())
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

func normalizeCandidateDetailedParts(sourceParts []string, candidateParts []string) []string {
	if len(sourceParts) != 1 || len(candidateParts) <= 1 {
		return candidateParts
	}

	nonEmpty := make([]string, 0, len(candidateParts))

	for _, part := range candidateParts {
		normalized := normalizeDetailedMarkdown(part)
		if normalized != "" {
			nonEmpty = append(nonEmpty, normalized)
		}
	}

	if len(nonEmpty) == 0 {
		return []string{""}
	}

	return []string{strings.Join(nonEmpty, "\n\n")}
}

func validateTranslatedDetailedParts(sourceParts []string, candidateParts []string) ([]string, []string) {
	normalizedCandidates := normalizeCandidateDetailedParts(sourceParts, candidateParts)

	if len(normalizedCandidates) != len(sourceParts) {
		return nil, []string{fmt.Sprintf("detailed_parts count mismatch: got %d, want %d", len(normalizedCandidates), len(sourceParts))}
	}

	issues := make([]string, 0)
	normalizedParts := make([]string, len(sourceParts))

	for idx, sourcePart := range sourceParts {
		normalized := normalizeDetailedMarkdown(normalizedCandidates[idx])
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
