package i18n

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/nicksnyder/go-i18n/v2/i18n"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"golang.org/x/text/language"
	yaml "gopkg.in/yaml.v3"

	"github.com/nekomeowww/insights-bot/pkg/logger"
)

// localesDir returns LOCALES_DIR when set, otherwise the repository locales
// directory relative to this package.
func localesDir() string {
	if dir := os.Getenv("LOCALES_DIR"); dir != "" {
		return dir
	}

	return filepath.Join("..", "..", "locales")
}

func newTestI18n(t *testing.T, dir string) *I18n {
	t.Helper()

	l, err := logger.NewLogger(zap.DebugLevel, "i18n-test", "", nil)
	require.NoError(t, err)

	i, err := NewI18n(WithLocalesDir(dir), WithLogger(l))
	require.NoError(t, err)

	return i
}

func readMessageIDs(t *testing.T, path string) map[string]struct{} {
	t.Helper()

	buf, err := os.ReadFile(path)
	require.NoError(t, err)

	// Use go-i18n's own parser so lists flatten exactly as they do at runtime.
	file, err := i18n.ParseMessageFileBytes(buf, path, map[string]i18n.UnmarshalFunc{"yaml": yaml.Unmarshal})
	require.NoError(t, err)

	ids := make(map[string]struct{}, len(file.Messages))
	for _, m := range file.Messages {
		ids[m.ID] = struct{}{}
	}

	return ids
}

func sortedKeys(m map[string]struct{}) []string {
	keys := lo.Keys(m)
	sort.Strings(keys)

	return keys
}

func TestLocaleFilesMatchSupportedUILanguages(t *testing.T) {
	entries, err := os.ReadDir(localesDir())
	require.NoError(t, err)

	files := make([]string, 0, len(entries))

	for _, e := range entries {
		if !e.IsDir() {
			files = append(files, e.Name())
		}
	}

	expected := lo.Map(SupportedUILanguages(), func(lang string, _ int) string { return lang + ".yaml" })
	assert.ElementsMatch(t, expected, files)
}

func TestLocaleKeyParity(t *testing.T) {
	dir := localesDir()

	english := readMessageIDs(t, filepath.Join(dir, LanguageEnglish+".yaml"))
	require.NotEmpty(t, english)

	for _, lang := range SupportedUILanguages() {
		t.Run(lang, func(t *testing.T) {
			ids := readMessageIDs(t, filepath.Join(dir, lang+".yaml"))

			missing, extra := lo.Difference(sortedKeys(english), sortedKeys(ids))
			assert.Empty(t, missing, "keys in en.yaml but missing in %s.yaml", lang)
			assert.Empty(t, extra, "keys in %s.yaml but missing in en.yaml", lang)
		})
	}
}

// go-i18n treats any map holding one of these keys as a single message and
// silently drops its sibling keys, so they must never be used as key names.
var goI18nReservedKeys = []string{"id", "description", "hash", "leftdelim", "rightdelim", "zero", "one", "two", "few", "many", "other"}

func findReservedKeys(path string, node any) []string {
	found := make([]string, 0)

	switch v := node.(type) {
	case map[string]any:
		for key, child := range v {
			childPath := lo.Ternary(path == "", key, path+"."+key)
			if lo.Contains(goI18nReservedKeys, strings.ToLower(key)) {
				found = append(found, childPath)
			}

			found = append(found, findReservedKeys(childPath, child)...)
		}
	case []any:
		for i, child := range v {
			found = append(found, findReservedKeys(fmt.Sprintf("%s[%d]", path, i), child)...)
		}
	}

	return found
}

func TestLocaleKeysAvoidGoI18nReservedWords(t *testing.T) {
	dir := localesDir()

	for _, lang := range SupportedUILanguages() {
		t.Run(lang, func(t *testing.T) {
			buf, err := os.ReadFile(filepath.Join(dir, lang+".yaml"))
			require.NoError(t, err)

			var root any

			require.NoError(t, yaml.Unmarshal(buf, &root))

			assert.Empty(t, findReservedKeys("", root))
		})
	}
}

func TestLocaleKeysUsedByCode(t *testing.T) {
	i := newTestI18n(t, localesDir())

	keys := []string{
		"system.commands.groups.basic.name",
		"system.commands.groups.basic.commands.start.help",
		"system.commands.groups.basic.commands.help.help",
		"system.commands.groups.basic.commands.help.message",
		"system.commands.groups.basic.commands.cancel.help",
		"system.commands.groups.basic.commands.cancel.alreadyCancelledAll",
		"system.errors.invalidCallbackAction",
		"system.errors.unexpected",
		"commands.groups.summarization.name",
		"commands.groups.summarization.commands.smr.help",
		"commands.groups.summarization.commands.smr.noLinksFound.telegram",
		"commands.groups.summarization.commands.smr.noLinksFound.slackOrDiscord",
		"commands.groups.summarization.commands.smr.invalidLink.telegram",
		"commands.groups.summarization.commands.smr.invalidLink.slackOrDiscord",
		"commands.groups.summarization.commands.smr.reading",
		"commands.groups.summarization.commands.smr.rateLimitExceeded",
		"commands.groups.summarization.commands.smr.failedToRead",
		"commands.groups.summarization.commands.smr.failedToReadDueToFailedToFetch",
		"commands.groups.summarization.commands.smr.contentNotSupported",
		"commands.groups.summarization.commands.smr.permissionDenied",
		"commands.groups.summarization.commands.smr.retry",
		"modules.telegram.chatMigration.notification",
		"modules.telegram.welcome.messageSuperGroup",
		"modules.telegram.welcome.messageNormalGroup",
	}

	args := M{"Commands": "/help", "Name": "Insights Bot", "Username": "insights_bot", "Seconds": 30, "SecondsToBeWaited": 5}

	for _, lang := range SupportedUILanguages() {
		for _, key := range keys {
			message := i.TWithLanguage(lang, key, args)
			assert.NotEqual(t, key, message, "%s: %s is not localized", lang, key)
			assert.NotContains(t, message, "<no value>", "%s: %s has a missing template value", lang, key)
		}
	}

	assert.Contains(t, i.TWithLanguage(LanguageEnglish, "commands.groups.summarization.commands.smr.rateLimitExceeded", args), "once every 30 seconds")
	assert.Contains(t, i.TWithLanguage(LanguageTraditionalChinese, "commands.groups.summarization.commands.smr.rateLimitExceeded", args), "等候 5 秒")
}

func TestTWithLanguageSelectsLocale(t *testing.T) {
	i := newTestI18n(t, localesDir())

	const key = "system.commands.groups.basic.commands.help.help"

	expected := map[string]string{
		LanguageEnglish:            "Obtain assistance",
		LanguageTraditionalChinese: "取得說明",
		LanguageSimplifiedChinese:  "获取帮助",
	}

	tests := []struct {
		input string
		want  string
	}{
		{input: "zh-TW", want: LanguageTraditionalChinese},
		{input: "zh-tw", want: LanguageTraditionalChinese},
		{input: "zh-Hant", want: LanguageTraditionalChinese},
		{input: "zh-hant", want: LanguageTraditionalChinese},
		{input: "zh-HK", want: LanguageTraditionalChinese},
		{input: "zh-hk", want: LanguageTraditionalChinese},
		{input: "zh-MO", want: LanguageTraditionalChinese},
		{input: "zh-Hant-TW", want: LanguageTraditionalChinese},
		{input: "zh-CN", want: LanguageSimplifiedChinese},
		{input: "zh-cn", want: LanguageSimplifiedChinese},
		{input: "zh-Hans", want: LanguageSimplifiedChinese},
		{input: "zh-hans", want: LanguageSimplifiedChinese},
		{input: "zh", want: LanguageSimplifiedChinese},
		{input: "zh-SG", want: LanguageSimplifiedChinese},
		{input: "en", want: LanguageEnglish},
		{input: "en-US", want: LanguageEnglish},
		{input: "ru", want: LanguageEnglish},
		{input: "fr", want: LanguageEnglish},
		{input: "", want: LanguageEnglish},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			assert.Equal(t, expected[tt.want], i.TWithLanguage(tt.input, key))
		})
	}

	assert.Equal(t, expected[LanguageTraditionalChinese], i.TWithTag(language.TraditionalChinese, key))
	assert.Equal(t, expected[LanguageSimplifiedChinese], i.TWithTag(language.SimplifiedChinese, key))
}

func writeLocaleFixture(t *testing.T, dir, name, content string) {
	t.Helper()

	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
}

func TestTWithLanguageFallsBackToEnglish(t *testing.T) {
	dir := t.TempDir()

	writeLocaleFixture(t, dir, "en.yaml", "greeting: Hello\nonlyEnglish: Only in English\nnamed: Hello {{ .Name }}\n")
	writeLocaleFixture(t, dir, "zh-CN.yaml", "greeting: 你好（简体）\n")
	writeLocaleFixture(t, dir, "zh-TW.yaml", "greeting: 你好（正體）\nnamed: 哈囉 {{ .Name }}\n")

	i := newTestI18n(t, dir)

	// Every file keeps its own language, so zh-TW.yaml, loaded last, does
	// not overwrite Simplified Chinese.
	assert.Equal(t, "你好（简体）", i.TWithLanguage("zh-CN", "greeting"))
	assert.Equal(t, "你好（简体）", i.TWithLanguage("zh-hans", "greeting"))
	assert.Equal(t, "你好（正體）", i.TWithLanguage("zh-TW", "greeting"))
	assert.Equal(t, "Hello", i.TWithLanguage("en", "greeting"))

	// A key missing in the matched language falls back to English instead
	// of returning the raw key.
	assert.Equal(t, "Only in English", i.TWithLanguage("zh-TW", "onlyEnglish"))
	assert.Equal(t, "Only in English", i.TWithLanguage("zh-CN", "onlyEnglish"))
	assert.Equal(t, "Hello Ann", i.TWithLanguage("zh-CN", "named", M{"Name": "Ann"}))
	assert.Equal(t, "哈囉 Ann", i.TWithLanguage("zh-TW", "named", M{"Name": "Ann"}))

	// The raw key is returned only when nothing could be localized.
	assert.Equal(t, "missing.everywhere", i.TWithLanguage("zh-TW", "missing.everywhere"))
	assert.Equal(t, "missing.everywhere", i.TWithLanguage("en", "missing.everywhere"))
}
