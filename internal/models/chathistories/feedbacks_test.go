package chathistories

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/stretchr/testify/require"

	"github.com/nekomeowww/insights-bot/pkg/bots/tgbot"
)

func TestNewUnsubscribeRecapInlineKeyboardMarkupHasOnlyUnsubscribeButton(t *testing.T) {
	bot := tgbot.NewContext(nil, tgbotapi.Update{}, model.logger, nil, model.redis).Bot

	markup, err := model.NewUnsubscribeRecapInlineKeyboardMarkup(bot, -100123, "測試群", 42)
	require.NoError(t, err)

	require.Len(t, markup.InlineKeyboard, 1)
	require.Len(t, markup.InlineKeyboard[0], 1)

	button := markup.InlineKeyboard[0][0]
	require.Equal(t, "取消订阅", button.Text)
	require.NotNil(t, button.CallbackData)

	routeHash := fmt.Sprintf("%x", sha256.Sum256([]byte("recap/unsubscribe_recap")))[0:16]
	require.True(t, strings.HasPrefix(*button.CallbackData, routeHash+";"), *button.CallbackData)
}
