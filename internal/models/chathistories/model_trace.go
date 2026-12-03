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

	checkModel := unavailable
	if condensedTrace != nil {
		checkModel = strings.TrimSpace(condensedTrace.Check.Generation.PrimaryModel)
		if checkModel == "" {
			checkModel = locale.T("modules.telegram.recap.richRecap.modelInfo.notConfigured")
		} else if condensedTrace.Check.Attempted {
			checkModel = formatModelNames(locale, generationModelNames(&condensedTrace.Check.Generation))
		}
	}

	return strings.Join([]string{
		"- " + locale.T("modules.telegram.recap.richRecap.modelInfo.condensedLine", i18n.M{"Model": EscapeRichMarkdownText(condensedModel)}),
		"- " + locale.T("modules.telegram.recap.richRecap.modelInfo.detailedLine", i18n.M{"Model": EscapeRichMarkdownText(detailModel)}),
		"- " + locale.T("modules.telegram.recap.richRecap.modelInfo.checkLine", i18n.M{"Model": EscapeRichMarkdownText(checkModel)}),
	}, "\n")
}
