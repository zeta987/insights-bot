package i18n

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNormalizeUILanguage(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{input: "zh-hant", want: LanguageTraditionalChinese},
		{input: "zh-Hant", want: LanguageTraditionalChinese},
		{input: "zh-tw", want: LanguageTraditionalChinese},
		{input: "zh-TW", want: LanguageTraditionalChinese},
		{input: "zh_TW", want: LanguageTraditionalChinese},
		{input: "zh-hk", want: LanguageTraditionalChinese},
		{input: "zh-HK", want: LanguageTraditionalChinese},
		{input: "zh-mo", want: LanguageTraditionalChinese},
		{input: "zh-hant-tw", want: LanguageTraditionalChinese},
		{input: " zh-hant ", want: LanguageTraditionalChinese},
		{input: "zh", want: LanguageSimplifiedChinese},
		{input: "ZH", want: LanguageSimplifiedChinese},
		{input: "zh-hans", want: LanguageSimplifiedChinese},
		{input: "zh-Hans", want: LanguageSimplifiedChinese},
		{input: "zh-cn", want: LanguageSimplifiedChinese},
		{input: "zh-CN", want: LanguageSimplifiedChinese},
		{input: "zh-sg", want: LanguageSimplifiedChinese},
		{input: "zh-hans-cn", want: LanguageSimplifiedChinese},
		{input: "", want: LanguageEnglish},
		{input: "en", want: LanguageEnglish},
		{input: "en-US", want: LanguageEnglish},
		{input: "ru", want: LanguageEnglish},
		{input: "ja", want: LanguageEnglish},
		{input: "zh-my", want: LanguageEnglish},
		{input: "zhx", want: LanguageEnglish},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			assert.Equal(t, tt.want, NormalizeUILanguage(tt.input))
		})
	}
}

func TestIsSupportedUILanguage(t *testing.T) {
	for _, code := range []string{"en", "zh-TW", "zh-CN"} {
		assert.True(t, IsSupportedUILanguage(code), code)
	}

	for _, code := range []string{"", "EN", "zh-tw", "zh-cn", "zh-hans", "zh-hant", "zh", "ru", "en-US"} {
		assert.False(t, IsSupportedUILanguage(code), code)
	}

	assert.Equal(t, []string{"en", "zh-TW", "zh-CN"}, SupportedUILanguages())
	assert.Equal(t, LanguageEnglish, DefaultUILanguage)
}

func TestUILanguageNativeName(t *testing.T) {
	assert.Equal(t, "English", UILanguageNativeName(LanguageEnglish))
	assert.Equal(t, "繁體中文", UILanguageNativeName(LanguageTraditionalChinese))
	assert.Equal(t, "简体中文", UILanguageNativeName(LanguageSimplifiedChinese))
	assert.Equal(t, "fr", UILanguageNativeName("fr"))

	for _, lang := range SupportedUILanguages() {
		assert.NotEqual(t, lang, UILanguageNativeName(lang), "%s has no native name", lang)
	}
}

func TestPromptLanguageName(t *testing.T) {
	tests := []struct {
		code string
		want string
	}{
		{code: LanguageEnglish, want: "English"},
		{code: LanguageTraditionalChinese, want: "Traditional Chinese (Taiwan)"},
		{code: LanguageSimplifiedChinese, want: "Simplified Chinese"},
		{code: "", want: "English"},
		{code: "fr", want: "English"},
		{code: "zh-tw", want: "English"},
		{code: "zh-hans", want: "English"},
	}

	for _, tt := range tests {
		t.Run(tt.code, func(t *testing.T) {
			assert.Equal(t, tt.want, PromptLanguageName(tt.code))
		})
	}

	for _, lang := range SupportedUILanguages() {
		assert.NotEmpty(t, PromptLanguageName(lang), "%s has no prompt language name", lang)
		assert.NotEqual(t, lang, PromptLanguageName(lang), "%s prompt language name should be explicit", lang)
	}
}
