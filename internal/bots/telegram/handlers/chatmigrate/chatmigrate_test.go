package chatmigrate

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nekomeowww/insights-bot/internal/configs"
	"github.com/nekomeowww/insights-bot/internal/datastore"
	"github.com/nekomeowww/insights-bot/internal/lib"
	"github.com/nekomeowww/insights-bot/internal/models/chathistories"
	"github.com/nekomeowww/insights-bot/internal/models/logs"
	"github.com/nekomeowww/insights-bot/internal/models/tgchats"
	"github.com/nekomeowww/insights-bot/pkg/bots/tgbot"
	"github.com/nekomeowww/insights-bot/pkg/i18n"
	"github.com/nekomeowww/insights-bot/pkg/tutils"
	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
	"github.com/nekomeowww/xo"
)

func TestMigratedAt(t *testing.T) {
	assert.Equal(t, time.Unix(1_700_000_000, 0), migratedAt(&tgbotapi.Message{Date: 1_700_000_000}),
		"the date of the migration message, so a redelivered update records the same time")

	before := time.Now()
	fallback := migratedAt(&tgbotapi.Message{})
	assert.False(t, fallback.Before(before))
	assert.False(t, fallback.After(time.Now()))
}

func TestHandleChatMigrationFromMigratesRecapLanguageVariants(t *testing.T) {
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

	localizer, err := i18n.NewI18n(
		i18n.WithLocalesDir(filepath.Join("..", "..", "..", "..", "..", "locales")),
		i18n.WithLogger(testLogger),
	)
	require.NoError(t, err)

	fromChatID := -(xo.RandomInt64() & 0x7fffffff)
	toChatID := -1000000000000 - (xo.RandomInt64() & 0x7fffffff)
	otherChatID := -1000000000000 - (xo.RandomInt64() & 0x7fffffff)

	t.Cleanup(func() {
		_ = chatHistoriesModel.DeleteAllRecapLanguageVariantsByChatID(fromChatID)
		_ = chatHistoriesModel.DeleteAllRecapLanguageVariantsByChatID(toChatID)
		_ = chatHistoriesModel.DeleteAllRecapLanguageVariantsByChatID(otherChatID)
	})

	first, err := chatHistoriesModel.SaveRecapLanguageVariants(ctx, chathistories.SaveRecapLanguageVariantsParams{
		ChatID:          fromChatID,
		DefaultLanguage: i18n.LanguageEnglish,
		Variants: map[string]string{
			i18n.LanguageEnglish:            "basic group en 1",
			i18n.LanguageTraditionalChinese: "basic group zh-TW 1",
		},
	})
	require.NoError(t, err)

	second, err := chatHistoriesModel.SaveRecapLanguageVariants(ctx, chathistories.SaveRecapLanguageVariantsParams{
		ChatID:          fromChatID,
		DefaultLanguage: i18n.LanguageSimplifiedChinese,
		Variants: map[string]string{
			i18n.LanguageSimplifiedChinese: "basic group zh-CN 2",
		},
	})
	require.NoError(t, err)

	unrelated, err := chatHistoriesModel.SaveRecapLanguageVariants(ctx, chathistories.SaveRecapLanguageVariantsParams{
		ChatID:          otherChatID,
		DefaultLanguage: i18n.LanguageEnglish,
		Variants: map[string]string{
			i18n.LanguageEnglish: "unrelated group en",
		},
	})
	require.NoError(t, err)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1,"chat":{"id":1,"type":"supergroup"}}}`))
	}))
	t.Cleanup(server.Close)

	botAPI := &tgbotapi.BotAPI{
		Token:  "test-token",
		Self:   tgbotapi.User{FirstName: "Insights", UserName: "insights_bot"},
		Client: server.Client(),
	}
	botAPI.SetAPIEndpoint(server.URL + "/bot%s/%s")

	handlers := NewHandlers()(NewHandlersParams{
		TgChats:       tgChatsModel,
		ChatHistories: chatHistoriesModel,
		Logs:          logsModel,
		Logger:        testLogger,
		I18n:          localizer,
	})

	migrationUpdate := tgbotapi.Update{
		Message: &tgbotapi.Message{
			Date:              int(time.Now().Unix()),
			Chat:              &tgbotapi.Chat{ID: toChatID, Type: string(telegram.ChatTypeSuperGroup)},
			MigrateFromChatID: fromChatID,
		},
	}

	c := tgbot.NewContext(botAPI, migrationUpdate, testLogger, localizer, nil)
	_, err = handlers.handleChatMigrationFrom(c)
	require.NoError(t, err)

	loadedFirst, found, err := chatHistoriesModel.FindRecapLanguageVariantsByToken(ctx, first.Token)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, toChatID, loadedFirst.ChatID)
	assert.Equal(t, first.Variants, loadedFirst.Variants)

	loadedSecond, found, err := chatHistoriesModel.FindRecapLanguageVariantsByToken(ctx, second.Token)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, toChatID, loadedSecond.ChatID)
	assert.Equal(t, second.Variants, loadedSecond.Variants)

	loadedUnrelated, found, err := chatHistoriesModel.FindRecapLanguageVariantsByToken(ctx, unrelated.Token)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, otherChatID, loadedUnrelated.ChatID)
}
