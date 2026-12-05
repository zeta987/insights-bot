package chathistories

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/nekomeowww/insights-bot/internal/thirdparty/openai"
	"github.com/nekomeowww/insights-bot/pkg/i18n"
)

var condensedSummaryLabelPattern = regexp.MustCompile(`(?i)^\s*(?:\*\*)?(?:濃縮總結|浓缩总结)(?:\*\*)?\s*[：:]?\s*(?:🤖(?:️)?\s*)?`)

type RichRecapSummaryConfig struct {
	// Locale is the UI language of the application-written parts of the
	// recap. The model-written condensed and detailed summaries are not
	// translated.
	Locale                RecapLocale
	Title                 string
	Hours                 int
	Automatic             bool
	InitiatorName         string
	InitiatorUserID       int64
	CondensedSummary      string
	GeneralGroupNotice    bool
	SubscriptionChatTitle string
	CondensedTrace        *openai.CondensedExecutionTrace
	RecapTrace            *openai.RecapExecutionTrace
	TranslationTraces     []*openai.TranslationExecutionTrace
	// RecapReuse adds a model-info line when earlier recaps were merged.
	RecapReuse *RecapReuse
}

// unwrapLenticularTitle returns the text inside title, trimmed, when title is
// exactly one 【】 pair, so that locales whose heading adds the brackets do
// not wrap it twice. A blank pair unwraps to an empty title. Any other
// title, such as two pairs or an unclosed pair, is returned unchanged.
func unwrapLenticularTitle(title string) string {
	inner, ok := strings.CutPrefix(title, "【")
	if !ok {
		return title
	}

	inner, ok = strings.CutSuffix(inner, "】")
	if !ok || strings.ContainsAny(inner, "【】") {
		return title
	}

	return strings.TrimSpace(inner)
}

func richRecapHeading(locale RecapLocale, title string) string {
	title = unwrapLenticularTitle(strings.TrimSpace(title))
	if title == "" {
		return "# " + locale.T("modules.telegram.recap.richRecap.headingUntitled")
	}

	return "# " + locale.T("modules.telegram.recap.richRecap.heading", i18n.M{"Title": EscapeRichMarkdownText(title)})
}

func richRecapUserMention(locale RecapLocale, name string, userID int64) string {
	name = strings.TrimSpace(name)
	if name == "" {
		name = locale.T("modules.telegram.recap.richRecap.unknownUser")
	}
	escapedName := EscapeRichMarkdownText(name)
	if userID <= 0 {
		return escapedName
	}
	return fmt.Sprintf("[%s](tg://user?id=%d)", escapedName, userID)
}

func richRecapMetadata(config RichRecapSummaryConfig) string {
	locale := config.Locale

	if config.Automatic {
		if config.Hours > 0 {
			return "_" + locale.T("modules.telegram.recap.richRecap.automaticWithHours", i18n.M{"Hours": config.Hours}) + "_"
		}

		return "_" + locale.T("modules.telegram.recap.richRecap.automatic") + "_"
	}

	if strings.TrimSpace(config.InitiatorName) == "" && config.InitiatorUserID <= 0 {
		return ""
	}

	initiator := richRecapUserMention(locale, config.InitiatorName, config.InitiatorUserID)
	if config.Hours > 0 {
		return "_" + locale.T("modules.telegram.recap.richRecap.requestedByWithHours", i18n.M{"Initiator": initiator, "Hours": config.Hours}) + "_"
	}

	return "_" + locale.T("modules.telegram.recap.richRecap.requestedBy", i18n.M{"Initiator": initiator}) + "_"
}

func cleanCondensedSummaryForDisplay(summary string) string {
	summary = strings.TrimSpace(summary)
	cleaned := strings.TrimSpace(condensedSummaryLabelPattern.ReplaceAllString(summary, ""))
	if cleaned == "" {
		return summary
	}
	return cleaned
}

// condensedSummaryFallbackUnitLimit caps the derived condensed summary,
// measured in UTF-16 code units like every Telegram-facing length limit.
const condensedSummaryFallbackUnitLimit = 120

// FallbackCondensedSummary derives a condensed summary from the detailed
// summarizations when sarcastic condensed generation fails. The joined text is
// truncated without splitting citation links or emphasis spans, and
// defaultSummary is used when nothing readable remains.
func FallbackCondensedSummary(summarizations []string, defaultSummary string) string {
	joined := strings.TrimSpace(strings.Join(summarizations, " "))
	head, _ := splitFragmentAtPreferredCut(joined, condensedSummaryFallbackUnitLimit, utf16UnitBudget, richMarkdownProtectedSpanPatterns)

	head = strings.TrimSpace(head)
	if head == "" {
		return strings.TrimSpace(defaultSummary)
	}

	return head
}

// RichRecapSummary holds the Rich Markdown parts shared by manual, automatic,
// subscribed, and forwarded recaps before they are laid out. Only
// ComposeRichRecapMessages decides their order and which of them are folded.
type RichRecapSummary struct {
	// intro is the visible heading, metadata, and subscription notice.
	intro string
	// condensed is the sanitized condensed summary.
	condensed string
	// notice is the visible general-group notice, empty when not needed.
	notice string
	// modelInfo lists the models behind the recap and any reused recaps.
	modelInfo string
	// labels are the localized summary lines of the folds.
	labels richRecapFoldLabels
}

// BuildRichRecapSummary renders the parts of a recap that surround the
// detailed summary in config.Locale. Model-authored text is sanitized here,
// before ComposeRichRecapMessages wraps it in folds.
func BuildRichRecapSummary(config RichRecapSummaryConfig) RichRecapSummary {
	locale := config.Locale

	intro := []string{richRecapHeading(locale, config.Title)}
	if metadata := richRecapMetadata(config); metadata != "" {
		intro = append(intro, metadata)
	}
	if strings.TrimSpace(config.SubscriptionChatTitle) != "" {
		intro = append(intro, "> 📬 "+locale.T("modules.telegram.recap.richRecap.subscriptionNotice", i18n.M{
			"ChatTitle": EscapeRichMarkdownText(config.SubscriptionChatTitle),
		}))
	}

	summary := RichRecapSummary{
		intro:     strings.Join(intro, "\n\n"),
		condensed: SanitizeCondensedRecapMarkdown(cleanCondensedSummaryForDisplay(config.CondensedSummary)),
		modelInfo: BuildRichRecapModelInfoWithTranslations(locale, config.CondensedTrace, config.RecapTrace, config.TranslationTraces),
		labels:    newRichRecapFoldLabels(locale),
	}
	if config.GeneralGroupNotice {
		summary.notice = "> 💡 " + locale.T("modules.telegram.recap.richRecap.generalGroupNotice")
	}
	if reuseLine := richRecapReuseLine(locale, config.RecapReuse); reuseLine != "" {
		summary.modelInfo += "\n" + reuseLine
	}

	return summary
}

// richRecapReuseLine reports how many earlier recaps were merged, how long
// ago the newest of them ended, and how many messages were summarized anew.
func richRecapReuseLine(locale RecapLocale, reuse *RecapReuse) string {
	if reuse == nil || reuse.ReusedRecaps <= 0 {
		return ""
	}

	summarized := locale.T("modules.telegram.recap.richRecap.reuse.nothingToSummarize")
	if reuse.SummarizedMessages > 0 {
		summarized = locale.T("modules.telegram.recap.richRecap.reuse.summarized", i18n.M{"Count": reuse.SummarizedMessages})
	}

	return "- " + locale.T("modules.telegram.recap.richRecap.reuse.line", i18n.M{
		"Count":      reuse.ReusedRecaps,
		"Age":        formatRecapReuseAge(locale, reuse.LastReusedMessageAge),
		"Summarized": summarized,
	})
}

func formatRecapReuseAge(locale RecapLocale, age time.Duration) string {
	minutes := int(age / time.Minute)

	switch {
	case minutes < 1:
		return locale.T("modules.telegram.recap.richRecap.reuse.justNow")
	case minutes < 60:
		return locale.T("modules.telegram.recap.richRecap.reuse.minutesAgo", i18n.M{"Minutes": minutes})
	case minutes%60 == 0:
		return locale.T("modules.telegram.recap.richRecap.reuse.hoursAgo", i18n.M{"Hours": minutes / 60})
	default:
		return locale.T("modules.telegram.recap.richRecap.reuse.hoursMinutesAgo", i18n.M{"Hours": minutes / 60, "Minutes": minutes % 60})
	}
}
