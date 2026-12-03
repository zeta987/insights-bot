package recap

import (
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nekomeowww/insights-bot/pkg/i18n"
)

func TestIsStandaloneLanguagePanel(t *testing.T) {
	c := newGroupContext(t, -100, map[int64]string{-100: i18n.LanguageTraditionalChinese})
	assigner := &fakeAssigner{}

	_, panel, err := renderLanguagePanel(c, assigner.assign, -100, 42, "")
	require.NoError(t, err)
	assert.True(t, isStandaloneLanguagePanel(&tgbotapi.Message{ReplyMarkup: &panel}))

	// The /configure_recap menu shares the complete route and the language
	// rows, but starts with the recap header.
	menu, err := newRecapInlineKeyboardMarkup(c, assigner.assign, -100, 42, newRecapMenuState(false, nil, i18n.LanguageTraditionalChinese))
	require.NoError(t, err)
	assert.False(t, isStandaloneLanguagePanel(&tgbotapi.Message{ReplyMarkup: &menu}))

	assert.False(t, isStandaloneLanguagePanel(nil))
	assert.False(t, isStandaloneLanguagePanel(&tgbotapi.Message{}))
	assert.False(t, isStandaloneLanguagePanel(&tgbotapi.Message{ReplyMarkup: &tgbotapi.InlineKeyboardMarkup{}}))
}
