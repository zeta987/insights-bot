package i18n

import (
	"strings"

	"github.com/samber/lo"
)

// Canonical UI language codes. A group stores one of these as its UI
// language, and every locale file under the locales directory is named
// after one of them.
const (
	LanguageEnglish            = "en"
	LanguageTraditionalChinese = "zh-TW"
	LanguageSimplifiedChinese  = "zh-CN"

	// DefaultUILanguage is used whenever no supported language is known.
	DefaultUILanguage = LanguageEnglish
)

var supportedUILanguages = []string{
	LanguageEnglish,
	LanguageTraditionalChinese,
	LanguageSimplifiedChinese,
}

// SupportedUILanguages returns the canonical UI language codes in display
// order. The returned slice is a copy.
func SupportedUILanguages() []string {
	return append([]string(nil), supportedUILanguages...)
}

// uiLanguageNativeNames are the names of the UI languages written in the
// languages themselves, so a reader can find their own language whatever
// the current UI language is.
var uiLanguageNativeNames = map[string]string{
	LanguageEnglish:            "English",
	LanguageTraditionalChinese: "繁體中文",
	LanguageSimplifiedChinese:  "简体中文",
}

// UILanguageNativeName returns the native name of a canonical UI language
// code, such as "繁體中文" for zh-TW. Unsupported codes return the code
// unchanged.
func UILanguageNativeName(code string) string {
	if name, ok := uiLanguageNativeNames[code]; ok {
		return name
	}

	return code
}

// promptLanguageNames maps canonical language codes to explicit language
// names for LLM prompts.
var promptLanguageNames = map[string]string{
	LanguageEnglish:            "English",
	LanguageTraditionalChinese: "Traditional Chinese (Taiwan)",
	LanguageSimplifiedChinese:  "Simplified Chinese",
}

// PromptLanguageName returns the explicit language name used in LLM prompts
// for a canonical language code ("en", "zh-TW", "zh-CN"). Empty or unsupported
// codes fall back to the default language ("English").
func PromptLanguageName(code string) string {
	if name, ok := promptLanguageNames[code]; ok {
		return name
	}

	return promptLanguageNames[DefaultUILanguage]
}

// IsSupportedUILanguage reports whether code is exactly one of the
// canonical UI language codes. The comparison is case-sensitive so that
// only values written by this package are accepted.
func IsSupportedUILanguage(code string) bool {
	return lo.Contains(supportedUILanguages, code)
}

var (
	traditionalChineseCodes = []string{"zh-hant", "zh-tw", "zh-hk", "zh-mo"}
	simplifiedChineseCodes  = []string{"zh", "zh-hans", "zh-cn", "zh-sg"}
)

// NormalizeUILanguage maps a Telegram user language_code (an IETF tag such
// as "zh-hans" or "en-US") to a canonical UI language code. Traditional
// Chinese variants map to zh-TW, Simplified Chinese variants map to zh-CN,
// and everything else, including an empty code, maps to en.
func NormalizeUILanguage(telegramLanguageCode string) string {
	code := strings.ToLower(strings.TrimSpace(telegramLanguageCode))
	code = strings.ReplaceAll(code, "_", "-")

	switch {
	case lo.Contains(traditionalChineseCodes, code), strings.HasPrefix(code, "zh-hant-"):
		return LanguageTraditionalChinese
	case lo.Contains(simplifiedChineseCodes, code), strings.HasPrefix(code, "zh-hans-"):
		return LanguageSimplifiedChinese
	default:
		return LanguageEnglish
	}
}
