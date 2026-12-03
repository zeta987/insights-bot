package welcome

import (
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/nekomeowww/insights-bot/pkg/bots/tgbot"
	"github.com/nekomeowww/insights-bot/pkg/logger"
	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
)

func memberUpdate(chatType string) tgbotapi.Update {
	return tgbotapi.Update{
		MyChatMember: &tgbotapi.ChatMemberUpdated{
			Chat:          tgbotapi.Chat{ID: 42, Type: chatType},
			From:          tgbotapi.User{ID: 42, LanguageCode: "en"},
			OldChatMember: tgbotapi.ChatMember{Status: string(telegram.MemberStatusKicked)},
			NewChatMember: tgbotapi.ChatMember{Status: string(telegram.MemberStatusMember)},
		},
	}
}

// TestHandleChatMemberSkipsWelcomeOutsideGroups: unblocking the bot in a
// private chat reports a member status change too. The handler has no
// models here, so reaching the welcome path would panic.
func TestHandleChatMemberSkipsWelcomeOutsideGroups(t *testing.T) {
	l, err := logger.NewLogger(zap.WarnLevel, "welcome-test", "", nil)
	require.NoError(t, err)

	h := &Handlers{logger: l}

	for _, chatType := range []string{string(telegram.ChatTypePrivate), string(telegram.ChatTypeChannel)} {
		c := tgbot.NewContext(nil, memberUpdate(chatType), l, nil, nil)

		assert.NotPanics(t, func() {
			_, err := h.handleChatMember(c)
			assert.NoError(t, err)
		}, chatType)
	}
}

func TestIsGroupChat(t *testing.T) {
	assert.True(t, isGroupChat(telegram.ChatTypeGroup))
	assert.True(t, isGroupChat(telegram.ChatTypeSuperGroup))
	assert.False(t, isGroupChat(telegram.ChatTypePrivate))
	assert.False(t, isGroupChat(telegram.ChatTypeChannel))
}
