package chathistories

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	yaml "gopkg.in/yaml.v3"

	"github.com/nekomeowww/insights-bot/pkg/i18n"
	"github.com/nekomeowww/insights-bot/pkg/logger"
)

var (
	testLocalizerOnce sync.Once
	testLocalizer     *i18n.I18n
	errTestLocalizer  error
)

// testLocalesDir is the repository locales directory.
func testLocalesDir() string {
	return filepath.Join("..", "..", "..", "locales")
}

// testRecapLocale returns a locale backed by the repository locales.
func testRecapLocale(t *testing.T, language string) RecapLocale {
	t.Helper()

	testLocalizerOnce.Do(func() {
		l, err := logger.NewLogger(zap.WarnLevel, "chathistories-i18n-test", "", nil)
		if err != nil {
			errTestLocalizer = err
			return
		}

		testLocalizer, errTestLocalizer = i18n.NewI18n(i18n.WithLocalesDir(testLocalesDir()), i18n.WithLogger(l))
	})
	require.NoError(t, errTestLocalizer)

	return NewRecapLocale(testLocalizer, language)
}

// testedRecapLanguages are the UI languages the rich recap tests render.
var testedRecapLanguages = []string{i18n.LanguageEnglish, i18n.LanguageTraditionalChinese}

// recapTestLabels are the localized fragments the rich recap tests expect.
type recapTestLabels struct {
	condensedFold string
	detailedFold  string
	modelInfoFold string
	condensedLine string
	detailedLine  string
	checkLine     string
	unavailable   string
	notConfigured string
	separator     string
}

var recapTestLabelsByLanguage = map[string]recapTestLabels{
	i18n.LanguageEnglish: {
		condensedFold: "Condensed summary",
		detailedFold:  "Detailed summary",
		modelInfoFold: "Model info",
		condensedLine: "- Condensed summary: ",
		detailedLine:  "- Detailed summary: ",
		checkLine:     "- Check model: ",
		unavailable:   "Unavailable",
		notConfigured: "Not configured",
		separator:     ", ",
	},
	i18n.LanguageTraditionalChinese: {
		condensedFold: "濃縮總結",
		detailedFold:  "詳細總結",
		modelInfoFold: "模型資訊",
		condensedLine: "- 濃縮總結：",
		detailedLine:  "- 詳細總結：",
		checkLine:     "- 校對模型：",
		unavailable:   "資訊不可用",
		notConfigured: "未設定",
		separator:     "、",
	},
}

func TestRecapLocaleWithoutI18nReturnsKeys(t *testing.T) {
	locale := RecapLocale{Language: i18n.LanguageTraditionalChinese}

	require.Equal(t, "modules.telegram.recap.richRecap.headingUntitled", locale.T("modules.telegram.recap.richRecap.headingUntitled"))
}

func TestRecapLocaleCounts(t *testing.T) {
	english := testRecapLocale(t, i18n.LanguageEnglish)
	require.Equal(t, "1 hour", english.HourCount(1))
	require.Equal(t, "6 hours", english.HourCount(6))
	require.Equal(t, "1 minute", english.MinuteCount(1))
	require.Equal(t, "5 minutes", english.MinuteCount(5))
	require.Equal(t, "Group chat recap of the past 4 hours", english.FallbackCondensedText(4))
	require.Equal(t, "Group chat recap of the past 1 hour", english.FallbackCondensedText(1))

	traditional := testRecapLocale(t, i18n.LanguageTraditionalChinese)
	require.Equal(t, "1 小時", traditional.HourCount(1))
	require.Equal(t, "6 小時", traditional.HourCount(6))
	require.Equal(t, "過去 4 小時的群組聊天回顧", traditional.FallbackCondensedText(4))

	simplified := testRecapLocale(t, i18n.LanguageSimplifiedChinese)
	require.Equal(t, "过去 4 小时的群组聊天回顾", simplified.FallbackCondensedText(4))
}

// TestDefaultFoldLabelsMatchEnglishLocale keeps the Go-side fallback labels
// in step with en.yaml.
func TestDefaultFoldLabelsMatchEnglishLocale(t *testing.T) {
	buf, err := os.ReadFile(filepath.Join(testLocalesDir(), "en.yaml"))
	require.NoError(t, err)

	var root struct {
		Modules struct {
			Telegram struct {
				Recap struct {
					RichRecap struct {
						Folds struct {
							Condensed string `yaml:"condensed"`
							Detailed  string `yaml:"detailed"`
							ModelInfo string `yaml:"modelInfo"`
						} `yaml:"folds"`
					} `yaml:"richRecap"`
				} `yaml:"recap"`
			} `yaml:"telegram"`
		} `yaml:"modules"`
	}

	require.NoError(t, yaml.Unmarshal(buf, &root))

	folds := root.Modules.Telegram.Recap.RichRecap.Folds
	require.Equal(t, folds.Condensed, richRecapCondensedFoldLabel)
	require.Equal(t, folds.Detailed, richRecapDetailedFoldLabel)
	require.Equal(t, folds.ModelInfo, richRecapModelInfoFoldLabel)
	require.Equal(t, newRichRecapFoldLabels(testRecapLocale(t, i18n.LanguageEnglish)), richRecapFoldLabels{}.withDefaults())
}
