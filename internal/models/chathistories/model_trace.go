package chathistories

import (
	"strings"

	"github.com/nekomeowww/insights-bot/internal/thirdparty/openai"
	"github.com/nekomeowww/insights-bot/pkg/i18n"
)

func pickModelName(candidates ...string) string {
	for _, candidate := range candidates {
		if strings.TrimSpace(candidate) != "" {
			return candidate
		}
	}

	return "unknown-model"
}

func appendUniqueModelName(models []string, candidate string) []string {
	candidate = strings.TrimSpace(candidate)
	if candidate == "" || candidate == "unknown-model" {
		return models
	}
	for _, model := range models {
		if model == candidate {
			return models
		}
	}
	return append(models, candidate)
}

func splitModelNames(names string) []string {
	parts := strings.Split(names, ",")
	models := make([]string, 0, len(parts))

	for _, part := range parts {
		if model := strings.TrimSpace(part); model != "" {
			models = append(models, model)
		}
	}

	return models
}

// displayModelName shows the configured name when the gateway answered with
// that name minus a suffix, such as a reasoning-effort tag: a request for
// "gpt-6.1-sol-xhigh" answered as "gpt-6.1-sol" is shown as the request.
// Any other answer, such as an alias mapped to a different model, is shown as
// the gateway reported it, and so is a name that more than one configured
// entry could have produced.
func displayModelName(resolved string, configured string) string {
	resolved = strings.TrimSpace(resolved)
	if resolved == "" {
		return ""
	}

	match := ""

	for _, candidate := range splitModelNames(configured) {
		if !strings.HasPrefix(candidate, resolved+"-") {
			continue
		}
		if match != "" && match != candidate {
			return resolved
		}

		match = candidate
	}
	if match == "" {
		return resolved
	}

	return match
}

// appendDisplayedModelNames adds each resolved name, which may be a merged
// comma-separated list, as it should be displayed.
func appendDisplayedModelNames(models []string, resolved string, configured string) []string {
	for _, model := range splitModelNames(resolved) {
		models = appendUniqueModelName(models, displayModelName(model, configured))
	}

	return models
}

// generationModelNames returns the display names of the models that produced
// a generation, in order. It returns nil when the information is unavailable:
// no trace, or a failed primary model without a successful backup.
func generationModelNames(trace *openai.GenerationModelExecutionTrace) []string {
	if trace == nil {
		return nil
	}

	usedModels := make([]string, 0, 2)
	usedModels = appendDisplayedModelNames(usedModels, trace.PrimaryUsedModel, trace.PrimaryModel)
	if trace.BackupUsed && trace.BackupSucceeded {
		backupConfigured := pickModelName(trace.BackupRequestedModel, trace.BackupModel)
		if strings.TrimSpace(trace.BackupUsedModel) != "" {
			usedModels = appendDisplayedModelNames(usedModels, trace.BackupUsedModel, backupConfigured)
		} else {
			usedModels = appendUniqueModelName(usedModels, backupConfigured)
		}
	}
	if len(usedModels) > 0 {
		return usedModels
	}

	if trace.PrimaryFailed {
		return nil
	}

	return []string{pickModelName(trace.PrimaryUsedModel, trace.PrimaryModel)}
}

// formatModelNames joins model names with the locale's list separator, or
// returns the localized "unavailable" text when there are none.
func formatModelNames(locale RecapLocale, names []string) string {
	if len(names) == 0 {
		return locale.T("modules.telegram.recap.richRecap.modelInfo.unavailable")
	}

	return strings.Join(names, locale.T("modules.telegram.recap.richRecap.modelInfo.separator"))
}

// BuildRichRecapModelInfo renders model provenance in locale as a Rich
// Markdown list for the model information fold, whose summary line carries
// the title. The conditional Check repair remains visible without implying
// that it ran for every recap.
func BuildRichRecapModelInfo(locale RecapLocale, condensedTrace *openai.CondensedExecutionTrace, recapTrace *openai.RecapExecutionTrace) string {
	return BuildRichRecapModelInfoWithTranslations(locale, condensedTrace, recapTrace, nil)
}

// BuildRichRecapModelInfoWithTranslations renders model provenance in locale
// including optional translation execution traces. When at least one non-nil
// translation trace is provided, a localized translation model line is added
// and used CHECK_MODEL executions from condensed and translation checks are
// merged into the check model line.
func BuildRichRecapModelInfoWithTranslations(
	locale RecapLocale,
	condensedTrace *openai.CondensedExecutionTrace,
	recapTrace *openai.RecapExecutionTrace,
	translationTraces []*openai.TranslationExecutionTrace,
) string {
	unavailable := locale.T("modules.telegram.recap.richRecap.modelInfo.unavailable")

	condensedModel := unavailable
	if condensedTrace != nil {
		generation := condensedTrace.Generation
		if condensedTrace.Check.Succeeded && generation.BackupUsed && strings.TrimSpace(generation.BackupUsedModel) != "" {
			generation.BackupSucceeded = true
		}

		condensedModel = formatModelNames(locale, generationModelNames(&generation))
	}

	detailModel := unavailable
	if recapTrace != nil {
		detailModel = formatModelNames(locale, generationModelNames(&recapTrace.Generation))
	}

	nonNilTranslations := make([]*openai.TranslationExecutionTrace, 0, len(translationTraces))

	for _, trace := range translationTraces {
		if trace != nil {
			nonNilTranslations = append(nonNilTranslations, trace)
		}
	}

	checks := make([]*openai.ConditionalModelExecutionTrace, 0, len(nonNilTranslations)+1)
	if condensedTrace != nil {
		checks = append(checks, &condensedTrace.Check)
	}

	for _, trace := range nonNilTranslations {
		checks = append(checks, &trace.Check)
	}

	checkModel := formatCheckModelInfo(locale, checks)

	lines := make([]string, 0, 4)
	lines = append(lines,
		"- "+locale.T("modules.telegram.recap.richRecap.modelInfo.condensedLine", i18n.M{"Model": EscapeRichMarkdownText(condensedModel)}),
		"- "+locale.T("modules.telegram.recap.richRecap.modelInfo.detailedLine", i18n.M{"Model": EscapeRichMarkdownText(detailModel)}),
	)

	if len(nonNilTranslations) > 0 {
		translationModel := formatTranslationModelInfo(locale, nonNilTranslations)
		lines = append(lines, "- "+locale.T("modules.telegram.recap.richRecap.modelInfo.translationLine", i18n.M{"Model": EscapeRichMarkdownText(translationModel)}))
	}

	lines = append(lines, "- "+locale.T("modules.telegram.recap.richRecap.modelInfo.checkLine", i18n.M{"Model": EscapeRichMarkdownText(checkModel)}))

	return strings.Join(lines, "\n")
}

func formatTranslationModelInfo(locale RecapLocale, traces []*openai.TranslationExecutionTrace) string {
	usedModels := make([]string, 0, len(traces))

	for _, trace := range traces {
		for _, name := range translationGenerationModelNames(trace) {
			usedModels = appendUniqueModelName(usedModels, name)
		}
	}

	return formatModelNames(locale, usedModels)
}

func translationGenerationModelNames(trace *openai.TranslationExecutionTrace) []string {
	if trace == nil {
		return nil
	}

	if trace.Check.Attempted && !trace.Check.Succeeded &&
		strings.TrimSpace(trace.Generation.PrimaryUsedModel) == "" &&
		(!trace.Generation.BackupUsed || !trace.Generation.BackupSucceeded) {
		return nil
	}

	return generationModelNames(&trace.Generation)
}

func formatCheckModelInfo(locale RecapLocale, checks []*openai.ConditionalModelExecutionTrace) string {
	if len(checks) == 0 {
		return locale.T("modules.telegram.recap.richRecap.modelInfo.unavailable")
	}

	configuredPrimaries := make([]string, 0, len(checks))
	usedModels := make([]string, 0, len(checks))
	anyAttempted := false

	for _, check := range checks {
		if check == nil {
			continue
		}

		if primary := strings.TrimSpace(check.Generation.PrimaryModel); primary != "" {
			configuredPrimaries = appendUniqueModelName(configuredPrimaries, primary)
		}

		if !check.Attempted {
			continue
		}

		// A check trace with no primary model configured (for example,
		// ErrCheckModelNotConfigured before any request) has no execution to
		// merge unless a resolved model was recorded.
		if strings.TrimSpace(check.Generation.PrimaryModel) == "" &&
			strings.TrimSpace(check.Generation.PrimaryUsedModel) == "" &&
			(!check.Generation.BackupUsed || !check.Generation.BackupSucceeded) {
			continue
		}

		anyAttempted = true

		for _, name := range generationModelNames(&check.Generation) {
			usedModels = appendUniqueModelName(usedModels, name)
		}
	}

	if anyAttempted {
		return formatModelNames(locale, usedModels)
	}

	if len(configuredPrimaries) == 0 {
		return locale.T("modules.telegram.recap.richRecap.modelInfo.notConfigured")
	}

	return formatModelNames(locale, configuredPrimaries)
}
