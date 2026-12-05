package welcome

import (
	"context"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/nekomeowww/insights-bot/internal/configs"
	"github.com/nekomeowww/insights-bot/internal/datastore"
	"github.com/nekomeowww/insights-bot/internal/lib"
	"github.com/nekomeowww/insights-bot/internal/models/chathistories"
	"github.com/nekomeowww/insights-bot/internal/models/logs"
	"github.com/nekomeowww/insights-bot/internal/models/tgchats"
	"github.com/nekomeowww/insights-bot/pkg/bots/tgbot"
	"github.com/nekomeowww/insights-bot/pkg/i18n"
	"github.com/nekomeowww/insights-bot/pkg/logger"
	"github.com/nekomeowww/insights-bot/pkg/tutils"
	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
	"github.com/nekomeowww/xo"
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

func TestHandleChatMemberDeletesRecapLanguageVariantsOnBotLeft(t *testing.T) {
	ctx := context.Background()
	config := configs.NewTestConfig()()

	testLogger, err := lib.NewLogger()(lib.NewLoggerParams{Configs: config})
	require.NoError(t, err)

	entClient, err := datastore.NewEnt()(datastore.NewEntParams{
		Lifecycle: tutils.NewEmtpyLifecycle(),
		Configs:   config,
	})
	require.NoError(t, err)

	t.Cleanup(func() {
		_ = entClient.Close()
	})

	tgChatsModel, err := tgchats.NewModel()(tgchats.NewModelParams{
		Config: config,
		Ent:    entClient,
		Logger: testLogger,
	})
	require.NoError(t, err)

	chatHistoriesModel, err := chathistories.NewModel()(chathistories.NewModelParams{
		Config: config,
		Ent:    entClient,
		Logger: testLogger,
	})
	require.NoError(t, err)

	logsModel, err := logs.NewModel()(logs.NewModelParams{
		Config: config,
		Ent:    entClient,
		Logger: testLogger,
	})
	require.NoError(t, err)

	departedChatID := -1000000000000 - (xo.RandomInt64() & 0x7fffffff)
	otherChatID := -1000000000000 - (xo.RandomInt64() & 0x7fffffff)

	t.Cleanup(func() {
		_ = chatHistoriesModel.DeleteAllRecapLanguageVariantsByChatID(departedChatID)
		_ = chatHistoriesModel.DeleteAllRecapLanguageVariantsByChatID(otherChatID)
	})

	departedFirst, err := chatHistoriesModel.SaveRecapLanguageVariants(ctx, chathistories.SaveRecapLanguageVariantsParams{
		ChatID:          departedChatID,
		DefaultLanguage: i18n.LanguageEnglish,
		Variants: map[string]string{
			i18n.LanguageEnglish:            "departed en 1",
			i18n.LanguageTraditionalChinese: "departed zh-TW 1",
		},
	})
	require.NoError(t, err)

	departedSecond, err := chatHistoriesModel.SaveRecapLanguageVariants(ctx, chathistories.SaveRecapLanguageVariantsParams{
		ChatID:          departedChatID,
		DefaultLanguage: i18n.LanguageEnglish,
		Variants: map[string]string{
			i18n.LanguageEnglish: "departed en 2",
		},
	})
	require.NoError(t, err)

	otherVariant, err := chatHistoriesModel.SaveRecapLanguageVariants(ctx, chathistories.SaveRecapLanguageVariantsParams{
		ChatID:          otherChatID,
		DefaultLanguage: i18n.LanguageSimplifiedChinese,
		Variants: map[string]string{
			i18n.LanguageSimplifiedChinese: "other group zh-CN",
		},
	})
	require.NoError(t, err)

	handlers := NewHandlers()(NewHandlersParams{
		TgChats:       tgChatsModel,
		ChatHistories: chatHistoriesModel,
		Logs:          logsModel,
		Logger:        testLogger,
	})

	leftUpdate := tgbotapi.Update{
		MyChatMember: &tgbotapi.ChatMemberUpdated{
			Chat:          tgbotapi.Chat{ID: departedChatID, Type: string(telegram.ChatTypeSuperGroup)},
			From:          tgbotapi.User{ID: 42, LanguageCode: "en"},
			OldChatMember: tgbotapi.ChatMember{Status: string(telegram.MemberStatusMember)},
			NewChatMember: tgbotapi.ChatMember{Status: string(telegram.MemberStatusLeft)},
		},
	}

	c := tgbot.NewContext(nil, leftUpdate, testLogger, nil, nil)
	_, err = handlers.handleChatMember(c)
	require.NoError(t, err)

	for _, token := range []string{departedFirst.Token, departedSecond.Token} {
		loaded, found, err := chatHistoriesModel.FindRecapLanguageVariantsByToken(ctx, token)
		require.NoError(t, err)
		assert.False(t, found)
		assert.Nil(t, loaded)
	}

	remaining, found, err := chatHistoriesModel.FindRecapLanguageVariantsByToken(ctx, otherVariant.Token)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, otherVariant, remaining)
}
