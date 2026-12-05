package chathistories

import (
	"github.com/nekomeowww/insights-bot/pkg/i18n"
)

// RecapLocale selects the language of the text the application writes around
// a recap: the heading, metadata, notices, fold labels, model information and
// buttons. Callers pass the same resolved canonical language code to recap
// generation so both the surrounding UI and the model-written recap follow the
// group's configured language (or the private sender's language).
//
// Callers resolve the language themselves (a group's setting from
// tgchats.ResolveUILanguage, or a private sender's language), so this
// package never looks it up.
type RecapLocale struct {
	I18n *i18n.I18n
	// Language is a canonical UI language code, see
	// i18n.SupportedUILanguages.
	Language string
}

// canonicalRecapLanguage normalizes a recap language to a canonical supported
// code ("en", "zh-TW", "zh-CN"), defaulting to i18n.DefaultUILanguage ("en").
func canonicalRecapLanguage(language string) string {
	if i18n.IsSupportedUILanguage(language) {
		return language
	}

	return i18n.DefaultUILanguage
}

// NewRecapLocale returns the locale for language.
func NewRecapLocale(localizer *i18n.I18n, language string) RecapLocale {
	return RecapLocale{I18n: localizer, Language: language}
}

// T localizes key in the locale's language. Without an I18n it returns the
// key, so a missing dependency stays visible instead of guessing a language.
func (l RecapLocale) T(key string, args ...any) string {
	if l.I18n == nil {
		return key
	}

	return l.I18n.TWithLanguage(l.Language, key, args...)
}

// HourCount renders a number of hours, such as "1 hour" or "6 hours".
func (l RecapLocale) HourCount(hours int64) string {
	if hours == 1 {
		return l.T("modules.telegram.recap.hourCount.singular", i18n.M{"Count": hours})
	}

	return l.T("modules.telegram.recap.hourCount.plural", i18n.M{"Count": hours})
}

// MinuteCount renders a number of minutes, such as "1 minute" or "5
// minutes".
func (l RecapLocale) MinuteCount(minutes int64) string {
	if minutes == 1 {
		return l.T("modules.telegram.recap.minuteCount.singular", i18n.M{"Count": minutes})
	}

	return l.T("modules.telegram.recap.minuteCount.plural", i18n.M{"Count": minutes})
}

// FallbackCondensedText is the condensed summary used when neither the
// model nor the detailed summaries yield one, for a recap of the past hours.
func (l RecapLocale) FallbackCondensedText(hours int64) string {
	return l.T("modules.telegram.recap.fallbackCondensed", i18n.M{"Duration": l.HourCount(hours)})
}
