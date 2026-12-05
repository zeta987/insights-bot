package chathistories

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"

	"go.uber.org/zap"

	"github.com/nekomeowww/insights-bot/internal/thirdparty/openai"
	"github.com/nekomeowww/insights-bot/pkg/i18n"
	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
)

// PrepareGroupMultilingualRecapParams configures pre-translation, localized
// Rich Markdown assembly, and permanent Postgres persistence for a group or
// supergroup recap.
type PrepareGroupMultilingualRecapParams struct {
	ChatID          int64
	ChatType        telegram.ChatType
	DefaultLanguage string
	I18n            *i18n.I18n

	// SummaryTemplate holds the language-independent metadata and traces shared
	// across every localized variant. Locale, CondensedSummary,
	// SubscriptionChatTitle, and TranslationTraces are set per language by
	// PrepareGroupMultilingualRecap.
	SummaryTemplate RichRecapSummaryConfig

	// CondensedSummary is the default-language condensed recap text before
	// translation.
	CondensedSummary string
	// DetailedSummaries holds the default-language detailed recap parts BEFORE
	// {{tg-ref:...}} reference expansion.
	DetailedSummaries []string
	// VirtualToReal maps virtual message IDs in DetailedSummaries to real
	// Telegram message IDs for ResolveRichRecapReferences.
	VirtualToReal map[int64]int64
}

// PreparedGroupMultilingualRecap holds the default-language Rich Markdown parts
// ready for delivery to the group along with persisted part variants and
// translation execution traces.
type PreparedGroupMultilingualRecap struct {
	DefaultLanguage    string
	AvailableLanguages []string
	Parts              []string
	PartVariants       []RichRecapPartVariants
	TranslationTraces  []*openai.TranslationExecutionTrace
}

type recapTranslationOutcome struct {
	language string
	result   *openai.RecapTranslationResult
	trace    *openai.TranslationExecutionTrace
	err      error
}

func resolveDetailedSummariesForLanguage(
	rawParts []string,
	chatID int64,
	chatType telegram.ChatType,
	virtualToReal map[int64]int64,
) []string {
	resolved := make([]string, 0, len(rawParts))

	for _, part := range rawParts {
		sanitized := SanitizeDetailedRecapMarkdown(part)

		expanded := strings.TrimSpace(ResolveRichRecapReferences(sanitized, chatID, chatType, virtualToReal))
		if expanded != "" {
			resolved = append(resolved, expanded)
		}
	}

	return resolved
}

func filterNonEmptySummaries(parts []string) []string {
	filtered := make([]string, 0, len(parts))

	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			filtered = append(filtered, trimmed)
		}
	}

	return filtered
}

func (m *Model) logWarn(msg string, fields ...zap.Field) {
	if m == nil || m.logger == nil {
		return
	}

	m.logger.Warn(msg, fields...)
}

func (m *Model) logError(msg string, fields ...zap.Field) {
	if m == nil || m.logger == nil {
		return
	}

	m.logger.Error(msg, fields...)
}

// PrepareGroupMultilingualRecap concurrently pre-translates a group recap into
// the other supported languages before {{tg-ref:...}} placeholder expansion,
// deterministically renders every verified localized Rich Markdown variant with
// per-part cycling buttons, and persists each part's variant set in Postgres
// before returning the default-language messages to send.
//
// Any translation, verification, composition, or persistence failure degrades
// gracefully so default-language delivery is never blocked and no dead button
// is ever attached. Non-group chat types skip translation and persistence.
func (m *Model) PrepareGroupMultilingualRecap(
	ctx context.Context,
	params PrepareGroupMultilingualRecapParams,
) *PreparedGroupMultilingualRecap {
	if ctx == nil {
		ctx = context.Background()
	}

	defaultLanguage := canonicalRecapLanguage(params.DefaultLanguage)
	sourceDetailed := filterNonEmptySummaries(params.DetailedSummaries)
	defaultResolvedDetailed := resolveDetailedSummariesForLanguage(
		sourceDetailed,
		params.ChatID,
		params.ChatType,
		params.VirtualToReal,
	)

	buildSummary := func(lang, condensed string, traces []*openai.TranslationExecutionTrace) RichRecapSummary {
		cfg := params.SummaryTemplate
		cfg.Locale = NewRecapLocale(params.I18n, lang)
		cfg.CondensedSummary = condensed
		cfg.SubscriptionChatTitle = ""
		cfg.TranslationTraces = traces

		return BuildRichRecapSummary(cfg)
	}

	sourceCondensed := SanitizeCondensedRecapMarkdown(cleanCondensedSummaryForDisplay(params.CondensedSummary))
	if !params.ChatType.IsGroup() || m == nil || m.openAI == nil || (sourceCondensed == "" && len(sourceDetailed) == 0) {
		defaultParts := ComposeRichRecapMessages(buildSummary(defaultLanguage, params.CondensedSummary, nil), defaultResolvedDetailed)

		return &PreparedGroupMultilingualRecap{
			DefaultLanguage:    defaultLanguage,
			AvailableLanguages: []string{defaultLanguage},
			Parts:              defaultParts,
		}
	}

	verifiedResults, traces := m.preTranslateRecapVariants(ctx, params.ChatID, defaultLanguage, sourceCondensed, sourceDetailed)

	inputs := make(map[string]RichRecapLanguageVariantInput, len(verifiedResults)+1)
	inputs[defaultLanguage] = RichRecapLanguageVariantInput{
		Summary:           buildSummary(defaultLanguage, params.CondensedSummary, traces),
		DetailedSummaries: defaultResolvedDetailed,
	}

	for _, lang := range i18n.SupportedUILanguages() {
		if lang == defaultLanguage {
			continue
		}

		res, ok := verifiedResults[lang]
		if !ok || res == nil {
			continue
		}

		if sourceCondensed != "" && strings.TrimSpace(res.Condensed) == "" {
			m.logWarn("translated recap missing condensed summary, skipping language",
				zap.Int64("chat_id", params.ChatID),
				zap.String("target_language", lang),
			)

			continue
		}

		resolvedDetailed := resolveDetailedSummariesForLanguage(
			res.DetailedParts,
			params.ChatID,
			params.ChatType,
			params.VirtualToReal,
		)
		if len(defaultResolvedDetailed) > 0 && len(resolvedDetailed) == 0 {
			m.logWarn("translated recap detailed sections empty after sanitization, skipping language",
				zap.Int64("chat_id", params.ChatID),
				zap.String("target_language", lang),
			)

			continue
		}

		inputs[lang] = RichRecapLanguageVariantInput{
			Summary:           buildSummary(lang, res.Condensed, traces),
			DetailedSummaries: resolvedDetailed,
		}
	}

	defaultButtonless := func() *PreparedGroupMultilingualRecap {
		defaultInput := inputs[defaultLanguage]
		defaultParts := ComposeRichRecapMessages(defaultInput.Summary, defaultInput.DetailedSummaries)

		return &PreparedGroupMultilingualRecap{
			DefaultLanguage:    defaultLanguage,
			AvailableLanguages: []string{defaultLanguage},
			Parts:              defaultParts,
			TranslationTraces:  traces,
		}
	}

	if len(inputs) < 2 {
		return defaultButtonless()
	}

	partVariants, err := ComposeMultilingualRichRecapParts(defaultLanguage, inputs, func(_ int) (string, error) {
		return NewRecapLanguageVariantToken()
	})
	if err != nil {
		m.logError("failed to compose multilingual rich recap parts, falling back to default language",
			zap.Int64("chat_id", params.ChatID),
			zap.String("default_language", defaultLanguage),
			zap.Error(err),
		)

		return defaultButtonless()
	}

	if !m.persistRecapPartVariants(ctx, params.ChatID, defaultLanguage, partVariants) {
		return defaultButtonless()
	}

	parts := make([]string, len(partVariants))
	for idx, pv := range partVariants {
		parts[idx] = pv.DefaultMessage
	}

	rawLanguages := make([]string, 0, len(inputs))
	for lang := range inputs {
		rawLanguages = append(rawLanguages, lang)
	}

	return &PreparedGroupMultilingualRecap{
		DefaultLanguage:    defaultLanguage,
		AvailableLanguages: normalizeAvailableRecapLanguages(rawLanguages),
		Parts:              parts,
		PartVariants:       partVariants,
		TranslationTraces:  traces,
	}
}

func (m *Model) preTranslateRecapVariants(
	ctx context.Context,
	chatID int64,
	defaultLanguage string,
	sourceCondensed string,
	sourceDetailed []string,
) (map[string]*openai.RecapTranslationResult, []*openai.TranslationExecutionTrace) {
	supported := i18n.SupportedUILanguages()
	targetLanguages := make([]string, 0, len(supported)-1)

	for _, lang := range supported {
		if lang != defaultLanguage {
			targetLanguages = append(targetLanguages, lang)
		}
	}

	outcomes := make([]recapTranslationOutcome, len(targetLanguages))

	var wg sync.WaitGroup

	for idx, targetLang := range targetLanguages {
		wg.Add(1)

		go func(slot int, lang string) {
			defer wg.Done()

			trace := &openai.TranslationExecutionTrace{}
			langCtx := openai.WithTranslationExecutionTrace(ctx, trace)

			res, err := m.openAI.TranslateRecap(langCtx, openai.RecapTranslationRequest{
				SourceLanguage: defaultLanguage,
				TargetLanguage: lang,
				Condensed:      sourceCondensed,
				DetailedParts:  append([]string(nil), sourceDetailed...),
			})

			outcomes[slot] = recapTranslationOutcome{
				language: lang,
				result:   res,
				trace:    trace,
				err:      err,
			}
		}(idx, targetLang)
	}

	wg.Wait()

	verified := make(map[string]*openai.RecapTranslationResult, len(outcomes))
	traces := make([]*openai.TranslationExecutionTrace, 0, len(outcomes))

	for _, outcome := range outcomes {
		trace := outcome.trace
		if outcome.err != nil || outcome.result == nil {
			m.logWarn("failed to pre-translate group recap language variant, skipping language",
				zap.Int64("chat_id", chatID),
				zap.String("source_language", defaultLanguage),
				zap.String("target_language", outcome.language),
				zap.Error(outcome.err),
			)

			if trace != nil && !trace.Generation.PrimaryFailed &&
				strings.TrimSpace(trace.Generation.PrimaryUsedModel) == "" &&
				!trace.Generation.BackupUsed {
				trace.Generation.PrimaryFailed = true
				if outcome.err != nil {
					trace.Generation.PrimaryFailureReason = outcome.err.Error()
				}
			}

			if trace != nil {
				traces = append(traces, trace)
			}

			continue
		}

		if trace != nil &&
			strings.TrimSpace(trace.Generation.PrimaryModel) == "" &&
			strings.TrimSpace(trace.Generation.PrimaryUsedModel) == "" &&
			!trace.Generation.BackupUsed {
			trace.Generation.PrimaryModel = strings.TrimSpace(m.openAI.GetRecapTranslationModelName())
		}

		if trace != nil {
			traces = append(traces, trace)
		}

		verified[outcome.language] = outcome.result
	}

	return verified, traces
}

func (m *Model) persistRecapPartVariants(
	ctx context.Context,
	chatID int64,
	defaultLanguage string,
	partVariants []RichRecapPartVariants,
) bool {
	if m == nil || m.ent == nil {
		m.logError("failed to persist recap language variants: datastore client is not initialized",
			zap.Int64("chat_id", chatID),
		)

		return false
	}

	tx, err := m.ent.Tx(ctx)
	if err != nil {
		m.logError("failed to begin transaction for recap language variants, falling back to buttonless default recap",
			zap.Int64("chat_id", chatID),
			zap.Error(err),
		)

		return false
	}

	for idx, pv := range partVariants {
		_, err := saveRecapLanguageVariantsWithClient(ctx, tx.RecapLanguageVariants, SaveRecapLanguageVariantsParams{
			Token:           pv.Token,
			ChatID:          chatID,
			DefaultLanguage: defaultLanguage,
			Variants:        pv.Variants,
		})
		if err != nil {
			m.logError("failed to persist recap language variants, falling back to buttonless default recap",
				zap.Int64("chat_id", chatID),
				zap.Int("part_index", idx),
				zap.String("token", pv.Token),
				zap.Error(err),
			)

			if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
				m.logError("failed to roll back recap language variants transaction",
					zap.Int64("chat_id", chatID),
					zap.Error(rollbackErr),
				)
			}

			return false
		}
	}

	if err := tx.Commit(); err != nil {
		m.logError("failed to commit recap language variants transaction, falling back to buttonless default recap",
			zap.Int64("chat_id", chatID),
			zap.Error(err),
		)

		return false
	}

	return true
}
