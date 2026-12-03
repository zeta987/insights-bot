package tgchats

import (
	"context"
	"testing"

	"github.com/nekomeowww/xo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nekomeowww/insights-bot/ent/telegramchatfeatureflags"
	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
)

func createFeatureFlagsWithLanguage(t *testing.T, chatType telegram.ChatType, language string) int64 {
	t.Helper()

	chatID := xo.RandomInt64()

	_, err := model.ent.TelegramChatFeatureFlags.
		Create().
		SetChatID(chatID).
		SetChatTitle(xo.RandomHashString(6)).
		SetChatType(string(chatType)).
		SetFeatureChatHistoriesRecap(false).
		SetFeatureLanguage(language).
		Save(context.Background())
	require.NoError(t, err)

	t.Cleanup(func() {
		_ = model.DeleteOneFeatureFlagByChatID(chatID)
	})

	return chatID
}

func TestResolveUILanguage(t *testing.T) {
	t.Run("MissingRow", func(t *testing.T) {
		assert.Equal(t, "en", model.ResolveUILanguage(xo.RandomInt64()))
	})

	t.Run("CanonicalValues", func(t *testing.T) {
		for _, language := range []string{"en", "zh-TW", "zh-CN"} {
			chatID := createFeatureFlagsWithLanguage(t, telegram.ChatTypeSuperGroup, language)
			assert.Equal(t, language, model.ResolveUILanguage(chatID))
		}
	})

	t.Run("LegacyAndUnknownValues", func(t *testing.T) {
		for _, language := range []string{"", "zh-hans", "zh-hant", "zh-tw", "zh-cn", "ZH-TW", "en-US", "ru"} {
			chatID := createFeatureFlagsWithLanguage(t, telegram.ChatTypeGroup, language)
			assert.Equal(t, "en", model.ResolveUILanguage(chatID), language)
		}
	})

	t.Run("NonGroupRowsAreIgnored", func(t *testing.T) {
		chatID := createFeatureFlagsWithLanguage(t, telegram.ChatTypeChannel, "zh-TW")
		assert.Equal(t, "en", model.ResolveUILanguage(chatID))
	})
}

func TestSetUILanguage(t *testing.T) {
	t.Run("CreatesAndUpdatesGroupRow", func(t *testing.T) {
		chatID := xo.RandomInt64()
		chatTitle := xo.RandomHashString(6)

		t.Cleanup(func() {
			_ = model.DeleteOneFeatureFlagByChatID(chatID)
		})

		require.NoError(t, model.SetUILanguage(chatID, telegram.ChatTypeGroup, chatTitle, "zh-TW"))
		assert.Equal(t, "zh-TW", model.ResolveUILanguage(chatID))

		joined, err := model.HasJoinedGroupsBefore(chatID, chatTitle)
		require.NoError(t, err)
		assert.True(t, joined)

		require.NoError(t, model.SetUILanguage(chatID, telegram.ChatTypeGroup, chatTitle, "zh-CN"))
		assert.Equal(t, "zh-CN", model.ResolveUILanguage(chatID))

		require.NoError(t, model.SetUILanguage(chatID, telegram.ChatTypeGroup, chatTitle, "en"))
		assert.Equal(t, "en", model.ResolveUILanguage(chatID))
	})

	t.Run("RejectsUnsupportedCodes", func(t *testing.T) {
		chatID := xo.RandomInt64()
		chatTitle := xo.RandomHashString(6)

		t.Cleanup(func() {
			_ = model.DeleteOneFeatureFlagByChatID(chatID)
		})

		require.NoError(t, model.SetUILanguage(chatID, telegram.ChatTypeSuperGroup, chatTitle, "zh-CN"))

		for _, language := range []string{"", "zh-hans", "zh-tw", "ZH-TW", "ru", "en-US"} {
			err := model.SetUILanguage(chatID, telegram.ChatTypeSuperGroup, chatTitle, language)
			require.ErrorIs(t, err, ErrUnsupportedUILanguage, language)
		}

		stored, err := model.FindLanguageForGroups(chatID, "")
		require.NoError(t, err)
		assert.Equal(t, "zh-CN", stored)
	})

	t.Run("RejectedCodeCreatesNoRow", func(t *testing.T) {
		chatID := xo.RandomInt64()

		err := model.SetUILanguage(chatID, telegram.ChatTypeGroup, xo.RandomHashString(6), "zh-hans")
		require.ErrorIs(t, err, ErrUnsupportedUILanguage)

		count, err := model.ent.TelegramChatFeatureFlags.
			Query().
			Where(telegramchatfeatureflags.ChatID(chatID)).
			Count(context.Background())
		require.NoError(t, err)
		assert.Zero(t, count)
	})

	t.Run("NonGroupChatIsNoop", func(t *testing.T) {
		chatID := xo.RandomInt64()

		require.NoError(t, model.SetUILanguage(chatID, telegram.ChatTypePrivate, "", "zh-TW"))

		count, err := model.ent.TelegramChatFeatureFlags.
			Query().
			Where(telegramchatfeatureflags.ChatID(chatID)).
			Count(context.Background())
		require.NoError(t, err)
		assert.Zero(t, count)
	})
}
