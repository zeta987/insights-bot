package recap

import (
	"errors"
	"fmt"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/nekomeowww/insights-bot/ent"
	"github.com/nekomeowww/insights-bot/pkg/bots/tgbot"
	"github.com/nekomeowww/insights-bot/pkg/i18n"
	"github.com/nekomeowww/insights-bot/pkg/logger"
	"github.com/nekomeowww/insights-bot/pkg/types/bot/handlers/recap"
	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
)

const tapChatID int64 = -100

// fakeLanguageStore stores languages in the map that the language resolver
// of the test context reads.
type fakeLanguageStore struct {
	languages map[int64]string
	calls     int
	err       error
}

func (s *fakeLanguageStore) SetUILanguage(chatID int64, _ telegram.ChatType, _ string, lang string) error {
	s.calls++
	if s.err != nil {
		return s.err
	}

	s.languages[chatID] = lang

	return nil
}

// fakeRecapSettings returns fixed recap settings.
type fakeRecapSettings struct {
	enabled bool
	options *ent.TelegramChatRecapsOptions
}

func (f fakeRecapSettings) HasChatHistoriesRecapEnabledForGroups(int64, string) (bool, error) {
	return f.enabled, nil
}

func (f fakeRecapSettings) FindOneRecapsOption(int64) (*ent.TelegramChatRecapsOptions, error) {
	return f.options, nil
}

// newCallbackContext returns a context for a tap by from on msg, in a
// supergroup whose UI language is resolved by languages.
func newCallbackContext(t *testing.T, msg *tgbotapi.Message, from *tgbotapi.User, languages map[int64]string) *tgbot.Context {
	t.Helper()

	l, err := logger.NewLogger(zap.WarnLevel, "recap-handler-test", "", nil)
	require.NoError(t, err)

	c := tgbot.NewContext(nil, tgbotapi.Update{
		CallbackQuery: &tgbotapi.CallbackQuery{ID: "query", From: from, Message: msg},
	}, l, newTestLocalizer(t), nil)
	c.SetLanguageResolver(func(chatID int64) string { return languages[chatID] })

	return c
}

// panelMessage returns a message carrying markup that replies to a command
// sent by opener.
func panelMessage(markup tgbotapi.InlineKeyboardMarkup, opener *tgbotapi.User) *tgbotapi.Message {
	return &tgbotapi.Message{
		MessageID:      9,
		Chat:           &tgbotapi.Chat{ID: tapChatID, Type: string(telegram.ChatTypeSuperGroup), Title: "Test group"},
		ReplyMarkup:    &markup,
		ReplyToMessage: &tgbotapi.Message{MessageID: 8, From: opener},
	}
}

// languagePanelMessage returns the /language panel rendered in language for
// the administrator opener.
func languagePanelMessage(t *testing.T, language string, opener *tgbotapi.User) *tgbotapi.Message {
	t.Helper()

	c := newGroupContext(t, tapChatID, map[int64]string{tapChatID: language})

	_, markup, err := renderLanguagePanel(c, (&fakeAssigner{}).assign, tapChatID, opener.ID, "")
	require.NoError(t, err)

	return panelMessage(markup, opener)
}

func newTestLanguageTap(languages map[int64]string) (languageTap, *fakeLanguageStore) {
	store := &fakeLanguageStore{languages: languages}

	return languageTap{
		checker:  newFakeChecker(),
		store:    store,
		settings: fakeRecapSettings{enabled: true},
		assign:   (&fakeAssigner{}).assign,
	}, store
}

func tapData(language, panel string, opener *tgbotapi.User) recap.ConfigureRecapLanguageActionData {
	return recap.ConfigureRecapLanguageActionData{Language: language, ChatID: tapChatID, FromID: opener.ID, Panel: panel}
}

func rowTexts(markup tgbotapi.InlineKeyboardMarkup) [][]string {
	return lo.Map(markup.InlineKeyboard, func(row []tgbotapi.InlineKeyboardButton, _ int) []string { return buttonTexts(row) })
}

func TestLanguageTapAlertsMembers(t *testing.T) {
	languages := map[int64]string{tapChatID: i18n.LanguageEnglish}
	tap, store := newTestLanguageTap(languages)
	msg := languagePanelMessage(t, i18n.LanguageEnglish, creator)
	c := newCallbackContext(t, msg, member, languages)

	outcome := tap.decide(c, msg, member, tapData(i18n.LanguageTraditionalChinese, languagePanelStandalone, creator))
	assert.Equal(t, languageTapOutcome{answer: "Only group admins can change the language.", alert: true}, outcome)
	assert.Zero(t, store.calls)
}

func TestLanguageTapToastsAdminsOfOtherPanels(t *testing.T) {
	languages := map[int64]string{tapChatID: i18n.LanguageEnglish}
	tap, store := newTestLanguageTap(languages)
	msg := languagePanelMessage(t, i18n.LanguageEnglish, creator)
	c := newCallbackContext(t, msg, admin, languages)

	outcome := tap.decide(c, msg, admin, tapData(i18n.LanguageTraditionalChinese, languagePanelStandalone, creator))
	assert.Equal(t, languageTapOutcome{answer: "This panel belongs to another admin. Send /language to open your own."}, outcome)
	assert.Zero(t, store.calls)
	assert.Equal(t, i18n.LanguageEnglish, languages[tapChatID])
}

func TestLanguageTapIgnoresOtherChats(t *testing.T) {
	languages := map[int64]string{tapChatID: i18n.LanguageEnglish}
	tap, store := newTestLanguageTap(languages)
	msg := languagePanelMessage(t, i18n.LanguageEnglish, creator)
	c := newCallbackContext(t, msg, creator, languages)

	data := tapData(i18n.LanguageTraditionalChinese, languagePanelStandalone, creator)
	data.ChatID = -200

	assert.Equal(t, languageTapOutcome{}, tap.decide(c, msg, creator, data))
	assert.Zero(t, store.calls)
}

func TestLanguageTapLetsAdminsUsePanelsOfAnonymousAdmins(t *testing.T) {
	languages := map[int64]string{tapChatID: i18n.LanguageEnglish}
	tap, store := newTestLanguageTap(languages)
	msg := languagePanelMessage(t, i18n.LanguageEnglish, anonymous)
	c := newCallbackContext(t, msg, admin, languages)

	outcome := tap.decide(c, msg, admin, tapData(i18n.LanguageTraditionalChinese, languagePanelStandalone, anonymous))
	assert.False(t, outcome.alert)
	assert.Equal(t, "已切換為 繁體中文", outcome.answer)
	require.NotNil(t, outcome.edit)
	assert.Equal(t, 1, store.calls)
	assert.Equal(t, i18n.LanguageTraditionalChinese, languages[tapChatID])
}

func TestLanguageTapRejectsUnsupportedLanguage(t *testing.T) {
	languages := map[int64]string{tapChatID: i18n.LanguageEnglish}
	tap, store := newTestLanguageTap(languages)
	msg := languagePanelMessage(t, i18n.LanguageEnglish, creator)
	c := newCallbackContext(t, msg, creator, languages)

	outcome := tap.decide(c, msg, creator, tapData("fr", languagePanelStandalone, creator))
	assert.True(t, outcome.alert)
	assert.Equal(t, c.T("system.errors.invalidCallbackAction"), outcome.answer)
	assert.Nil(t, outcome.edit)
	assert.Zero(t, store.calls)
}

func TestLanguageTapUnchangedWithMatchingPanelOnlyToasts(t *testing.T) {
	languages := map[int64]string{tapChatID: i18n.LanguageEnglish}
	tap, store := newTestLanguageTap(languages)
	msg := languagePanelMessage(t, i18n.LanguageEnglish, creator)
	c := newCallbackContext(t, msg, creator, languages)

	outcome := tap.decide(c, msg, creator, tapData(i18n.LanguageEnglish, languagePanelStandalone, creator))
	assert.Equal(t, languageTapOutcome{answer: "English is already selected"}, outcome)
	assert.Zero(t, store.calls)
}

func TestLanguageTapUnchangedWithStalePanelRerenders(t *testing.T) {
	// The group switched to Traditional Chinese elsewhere while this panel
	// still shows English.
	languages := map[int64]string{tapChatID: i18n.LanguageTraditionalChinese}
	tap, store := newTestLanguageTap(languages)
	msg := languagePanelMessage(t, i18n.LanguageEnglish, creator)
	c := newCallbackContext(t, msg, creator, languages)

	outcome := tap.decide(c, msg, creator, tapData(i18n.LanguageTraditionalChinese, languagePanelStandalone, creator))
	assert.False(t, outcome.alert)
	assert.Equal(t, "目前已經是 繁體中文", outcome.answer)
	assert.Zero(t, store.calls)

	require.NotNil(t, outcome.edit)
	assert.Equal(t, "請選擇 Bot 在本群組使用的按鈕與訊息語言。由模型撰寫的回顧內容會繼續使用已設定的摘要語言。", outcome.edit.text)
	assert.Equal(t, [][]string{
		{"🌐 Language / 語言 / 语言"},
		{"English", "🔘 繁體中文", "简体中文"},
		{"✅ 完成"},
	}, rowTexts(outcome.edit.markup))
}

func TestLanguageTapUnchangedWithStaleMarkerRerenders(t *testing.T) {
	// Both Chinese panels share the done label, so only the marker tells
	// them apart.
	languages := map[int64]string{tapChatID: i18n.LanguageSimplifiedChinese}
	tap, _ := newTestLanguageTap(languages)
	msg := languagePanelMessage(t, i18n.LanguageTraditionalChinese, creator)
	c := newCallbackContext(t, msg, creator, languages)

	outcome := tap.decide(c, msg, creator, tapData(i18n.LanguageSimplifiedChinese, languagePanelStandalone, creator))
	require.NotNil(t, outcome.edit)
	assert.Equal(t, []string{"English", "繁體中文", "🔘 简体中文"}, buttonTexts(outcome.edit.markup.InlineKeyboard[1]))
}

func TestLanguageTapChangedStoresAndRendersStandalonePanelInNewLanguage(t *testing.T) {
	languages := map[int64]string{tapChatID: i18n.LanguageEnglish}
	tap, store := newTestLanguageTap(languages)
	msg := languagePanelMessage(t, i18n.LanguageEnglish, creator)
	c := newCallbackContext(t, msg, creator, languages)

	outcome := tap.decide(c, msg, creator, tapData(i18n.LanguageSimplifiedChinese, languagePanelStandalone, creator))

	assert.Equal(t, 1, store.calls)
	assert.Equal(t, i18n.LanguageSimplifiedChinese, languages[tapChatID])

	// The context forgot the memoized English, so everything after the
	// change is in Simplified Chinese.
	assert.False(t, outcome.alert)
	assert.Equal(t, "已切换为 简体中文", outcome.answer)
	require.NotNil(t, outcome.edit)
	assert.Equal(t, "请选择 Bot 在本群组中使用的按钮与消息语言。由模型撰写的回顾内容会继续使用已配置的总结语言。\n\nBot 语言已切换为 简体中文。", outcome.edit.text)
	assert.Equal(t, [][]string{
		{"🌐 Language / 語言 / 语言"},
		{"English", "繁體中文", "🔘 简体中文"},
		{"✅ 完成"},
	}, rowTexts(outcome.edit.markup))
}

func TestLanguageTapChangedRendersConfigureMenuInNewLanguage(t *testing.T) {
	languages := map[int64]string{tapChatID: i18n.LanguageEnglish}
	tap, store := newTestLanguageTap(languages)

	c := newGroupContext(t, tapChatID, languages)
	markup, err := newRecapInlineKeyboardMarkup(c, (&fakeAssigner{}).assign, tapChatID, creator.ID, newRecapMenuState(true, nil, i18n.LanguageEnglish))
	require.NoError(t, err)

	msg := panelMessage(markup, creator)
	c = newCallbackContext(t, msg, creator, languages)

	outcome := tap.decide(c, msg, creator, tapData(i18n.LanguageSimplifiedChinese, languagePanelConfigure, creator))

	assert.Equal(t, 1, store.calls)
	require.NotNil(t, outcome.edit)
	assert.Equal(t, "好的。请在下面点击你想配置的选项进行操作吧。\n\nBot 语言已切换为 简体中文。", outcome.edit.text)
	assert.Equal(t, [][]string{
		{"🔈 聊天记录回顾"},
		{"🔘 开启", "关闭"},
		{"📩 聊天记录回顾投递方式"},
		{"🔘 公开", "私聊"},
		{"🛎️ 每天自动创建回顾次数"},
		{"2 次", "3 次", "🔘 4 次"},
		{"🪧 置顶聊天记录回顾"},
		{"开启", "🔘 关闭"},
		{"🌐 Language / 語言 / 语言"},
		{"English", "繁體中文", "🔘 简体中文"},
		{"✅ 完成"},
	}, rowTexts(outcome.edit.markup))
}

func TestLanguageTapAlertsWhenSavingFails(t *testing.T) {
	languages := map[int64]string{tapChatID: i18n.LanguageEnglish}
	tap, store := newTestLanguageTap(languages)
	store.err = errors.New("database down")
	msg := languagePanelMessage(t, i18n.LanguageEnglish, creator)
	c := newCallbackContext(t, msg, creator, languages)

	outcome := tap.decide(c, msg, creator, tapData(i18n.LanguageTraditionalChinese, languagePanelStandalone, creator))
	assert.Equal(t, languageTapOutcome{answer: "Failed to change the language. Please try again later.", alert: true}, outcome)
	assert.Equal(t, i18n.LanguageEnglish, languages[tapChatID])
}

func TestIsMessageNotModifiedErr(t *testing.T) {
	notModified := &tgbotapi.Error{
		Code:    400,
		Message: "Bad Request: message is not modified: specified new message content and reply markup are exactly the same as a current content and reply markup of the message",
	}

	assert.True(t, isMessageNotModifiedErr(notModified))
	assert.True(t, isMessageNotModifiedErr(fmt.Errorf("edit panel: %w", notModified)))
	assert.False(t, isMessageNotModifiedErr(&tgbotapi.Error{Code: 400, Message: "Bad Request: message to edit not found"}))
	assert.False(t, isMessageNotModifiedErr(errors.New("message is not modified")))
	assert.False(t, isMessageNotModifiedErr(nil))
}

func TestNewRecapInlineKeyboardMarkupKeepsRecapOnLayoutWithPinOff(t *testing.T) {
	c := newGroupContext(t, tapChatID, map[int64]string{tapChatID: i18n.LanguageEnglish})

	state := newRecapMenuState(true, &ent.TelegramChatRecapsOptions{AutoRecapRatesPerDay: 2}, i18n.LanguageEnglish)
	require.False(t, state.PinOn)

	markup, err := newRecapInlineKeyboardMarkup(c, (&fakeAssigner{}).assign, tapChatID, creator.ID, state)
	require.NoError(t, err)
	assert.Equal(t, [][]string{
		{"🔈 Chat recaps"},
		{"🔘 On", "Off"},
		{"📩 Recap delivery"},
		{"🔘 Public", "Private"},
		{"🛎️ Automatic recaps per day"},
		{"🔘 2 times", "3 times", "4 times"},
		{"🪧 Pin automatic recaps"},
		{"On", "🔘 Off"},
		{"🌐 Language / 語言 / 语言"},
		{"🔘 English", "繁體中文", "简体中文"},
		{"✅ Done"},
	}, rowTexts(markup))
}
