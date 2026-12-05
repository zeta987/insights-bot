package recap

import (
	"fmt"
	"strings"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nekomeowww/insights-bot/ent"
	"github.com/nekomeowww/insights-bot/pkg/i18n"
	"github.com/nekomeowww/insights-bot/pkg/types/bot/handlers/recap"
	"github.com/nekomeowww/insights-bot/pkg/types/tgchat"
)

// assignedData is one call of a fake callbackDataAssigner.
type assignedData struct {
	route string
	data  any
}

// fakeAssigner records the action data of every button and returns a
// callback data string that names its index.
type fakeAssigner struct {
	assigned []assignedData
}

func (f *fakeAssigner) assign(route string, data any) (string, error) {
	f.assigned = append(f.assigned, assignedData{route: route, data: data})
	return fmt.Sprintf("%s#%d", route, len(f.assigned)-1), nil
}

// dataOf returns the action data behind a button built with the assigner.
func (f *fakeAssigner) dataOf(t *testing.T, button tgbotapi.InlineKeyboardButton) assignedData {
	t.Helper()
	require.NotNil(t, button.CallbackData)

	var index int

	_, err := fmt.Sscanf((*button.CallbackData)[strings.LastIndex(*button.CallbackData, "#"):], "#%d", &index)
	require.NoError(t, err)

	return f.assigned[index]
}

func buttonTexts(row []tgbotapi.InlineKeyboardButton) []string {
	return lo.Map(row, func(button tgbotapi.InlineKeyboardButton, _ int) string { return button.Text })
}

func TestNewLanguageButtonsMarksCurrentChoice(t *testing.T) {
	assert.Equal(t, []languageButton{
		{Language: i18n.LanguageEnglish, Label: "English"},
		{Language: i18n.LanguageTraditionalChinese, Label: "🔘 繁體中文"},
		{Language: i18n.LanguageSimplifiedChinese, Label: "简体中文"},
	}, newLanguageButtons(i18n.LanguageTraditionalChinese))

	assert.Equal(t, []string{"🔘 English", "繁體中文", "简体中文"}, lo.Map(newLanguageButtons(i18n.LanguageEnglish), func(button languageButton, _ int) string {
		return button.Label
	}))

	// An unknown current language marks nothing.
	assert.Equal(t, []string{"English", "繁體中文", "简体中文"}, lo.Map(newLanguageButtons("fr"), func(button languageButton, _ int) string {
		return button.Label
	}))
}

func TestNewLanguageKeyboardRows(t *testing.T) {
	assigner := &fakeAssigner{}

	rows, err := newLanguageKeyboardRows(assigner.assign, languagePanelStandalone, -100, 42, i18n.LanguageSimplifiedChinese)
	require.NoError(t, err)
	require.Len(t, rows, 2)

	require.Equal(t, []string{"🌐 Language / 語言 / 语言"}, buttonTexts(rows[0]))
	assert.Equal(t, nopRoute, assigner.dataOf(t, rows[0][0]).route)

	require.Equal(t, []string{"English", "繁體中文", "🔘 简体中文"}, buttonTexts(rows[1]))

	for index, language := range i18n.SupportedUILanguages() {
		assigned := assigner.dataOf(t, rows[1][index])
		assert.Equal(t, configureLanguageRoute, assigned.route)
		assert.Equal(t, recap.ConfigureRecapLanguageActionData{
			Language: language,
			ChatID:   -100,
			FromID:   42,
			Panel:    languagePanelStandalone,
		}, assigned.data)
	}
}

func TestNewRecapMenuStateDefaults(t *testing.T) {
	assert.Equal(t, recapMenuState{
		Mode:        tgchat.AutoRecapSendModePublicly,
		RatesPerDay: defaultAutoRecapRatesPerDay,
		Language:    i18n.LanguageEnglish,
	}, newRecapMenuState(false, nil, i18n.LanguageEnglish))

	assert.Equal(t, recapMenuState{
		RecapOn:     true,
		Mode:        tgchat.AutoRecapSendModeOnlyPrivateSubscriptions,
		RatesPerDay: 2,
		PinOn:       true,
		Language:    i18n.LanguageTraditionalChinese,
	}, newRecapMenuState(true, &ent.TelegramChatRecapsOptions{
		AutoRecapSendMode:    int(tgchat.AutoRecapSendModeOnlyPrivateSubscriptions),
		AutoRecapRatesPerDay: 2,
		PinAutoRecapMessage:  true,
	}, i18n.LanguageTraditionalChinese))

	// A stored rate of zero means no choice yet.
	assert.Equal(t, defaultAutoRecapRatesPerDay, newRecapMenuState(true, &ent.TelegramChatRecapsOptions{}, i18n.LanguageEnglish).RatesPerDay)
}

func TestNewRecapInlineKeyboardMarkupHasLanguageRowInBothLayouts(t *testing.T) {
	tests := []struct {
		name     string
		language string
		state    recapMenuState
		rows     [][]string
	}{
		{
			name:     "recap off in English",
			language: i18n.LanguageEnglish,
			state:    newRecapMenuState(false, nil, i18n.LanguageEnglish),
			rows: [][]string{
				{"🔈 Chat recaps"},
				{"On", "🔘 Off"},
				{"📩 Recap delivery"},
				{"🔘 Public", "Private"},
				{"🌐 Language / 語言 / 语言"},
				{"🔘 English", "繁體中文", "简体中文"},
				{"✅ Done"},
			},
		},
		{
			name:     "recap on in Traditional Chinese",
			language: i18n.LanguageTraditionalChinese,
			state: newRecapMenuState(true, &ent.TelegramChatRecapsOptions{
				AutoRecapSendMode:    int(tgchat.AutoRecapSendModeOnlyPrivateSubscriptions),
				AutoRecapRatesPerDay: 3,
			}, i18n.LanguageTraditionalChinese),
			rows: [][]string{
				{"🔈 聊天回顧"},
				{"🔘 開啟", "關閉"},
				{"📩 聊天回顧傳送方式"},
				{"公開", "🔘 私訊"},
				{"🛎️ 每天自動建立回顧次數"},
				{"2 次", "🔘 3 次", "4 次"},
				{"🪧 釘選自動聊天回顧"},
				{"開啟", "🔘 關閉"},
				{"🌐 Language / 語言 / 语言"},
				{"English", "🔘 繁體中文", "简体中文"},
				{"✅ 完成"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newGroupContext(t, -100, map[int64]string{-100: tt.language})
			assigner := &fakeAssigner{}

			markup, err := newRecapInlineKeyboardMarkup(c, assigner.assign, -100, 42, tt.state)
			require.NoError(t, err)

			rows := lo.Map(markup.InlineKeyboard, func(row []tgbotapi.InlineKeyboardButton, _ int) []string { return buttonTexts(row) })
			require.Equal(t, tt.rows, rows)

			languageRow := markup.InlineKeyboard[len(markup.InlineKeyboard)-2]
			for _, button := range languageRow {
				data, ok := assigner.dataOf(t, button).data.(recap.ConfigureRecapLanguageActionData)
				require.True(t, ok)
				assert.Equal(t, languagePanelConfigure, data.Panel)
				assert.Equal(t, int64(-100), data.ChatID)
				assert.Equal(t, int64(42), data.FromID)
			}

			done := assigner.dataOf(t, markup.InlineKeyboard[len(markup.InlineKeyboard)-1][0])
			assert.Equal(t, configureCompleteRoute, done.route)
		})
	}
}

func TestRenderLanguagePanelUsesGroupLanguage(t *testing.T) {
	languages := map[int64]string{-100: i18n.LanguageEnglish}
	c := newGroupContext(t, -100, languages)
	assigner := &fakeAssigner{}

	text, markup, err := renderLanguagePanel(c, assigner.assign, -100, 42, "")
	require.NoError(t, err)
	assert.Equal(t, "Choose the language for this group. This setting controls both the bot's buttons and messages and the language of generated chat recaps.", text)
	require.Len(t, markup.InlineKeyboard, 3)
	assert.Equal(t, []string{"🔘 English", "繁體中文", "简体中文"}, buttonTexts(markup.InlineKeyboard[1]))
	assert.Equal(t, []string{"✅ Done"}, buttonTexts(markup.InlineKeyboard[2]))
	assert.Equal(t, recap.ConfigureRecapCompleteActionData{ChatID: -100, FromID: 42}, assigner.dataOf(t, markup.InlineKeyboard[2][0]).data)

	// After the group switches and the context forgets the memoized
	// language, the panel renders in the new language.
	languages[-100] = i18n.LanguageSimplifiedChinese

	c.InvalidateLanguage(-100)

	statusLine := c.T("commands.groups.recap.commands.language.changed", i18n.M{"Language": i18n.UILanguageNativeName(i18n.LanguageSimplifiedChinese)})
	text, markup, err = renderLanguagePanel(c, assigner.assign, -100, 42, statusLine)
	require.NoError(t, err)
	assert.Equal(t, "请选择本群组的语言。此设置会同时控制 Bot 的按钮与消息界面，以及生成的聊天回顾语言。\n\nBot 语言已切换为 简体中文。", text)
	assert.Equal(t, []string{"English", "繁體中文", "🔘 简体中文"}, buttonTexts(markup.InlineKeyboard[1]))
	assert.Equal(t, []string{"✅ 完成"}, buttonTexts(markup.InlineKeyboard[2]))
}

func TestConfigureRecapTextAppendsStatusLine(t *testing.T) {
	c := newGroupContext(t, -100, map[int64]string{-100: i18n.LanguageEnglish})

	assert.Equal(t, "Sure. Tap the options below to configure chat recaps.", configureRecapText(c, ""))
	assert.Equal(t, "Sure. Tap the options below to configure chat recaps.\n\nDone.", configureRecapText(c, "Done."))
}
