package tgbot

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/nekomeowww/insights-bot/pkg/i18n"
	"github.com/nekomeowww/insights-bot/pkg/logger"
)

func newLanguageTestDeps(t *testing.T) (*logger.Logger, *i18n.I18n) {
	t.Helper()

	l, err := logger.NewLogger(zap.DebugLevel, "tgbot-test", "", nil)
	require.NoError(t, err)

	dir := t.TempDir()
	files := map[string]string{
		"en.yaml":    "hello: Hello\nsystem:\n  errors:\n    unexpected: Something went wrong\n",
		"zh-TW.yaml": "hello: 哈囉\nsystem:\n  errors:\n    unexpected: 發生錯誤\n",
		"zh-CN.yaml": "hello: 你好\nsystem:\n  errors:\n    unexpected: 发生错误\n",
	}

	for name, content := range files {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
	}

	i, err := i18n.NewI18n(i18n.WithLocalesDir(dir), i18n.WithLogger(l))
	require.NoError(t, err)

	return l, i
}

// fakeResolver returns fixed languages per chat and counts lookups.
type fakeResolver struct {
	languages map[int64]string
	calls     map[int64]int
}

func newFakeResolver(languages map[int64]string) *fakeResolver {
	return &fakeResolver{languages: languages, calls: make(map[int64]int)}
}

func (r *fakeResolver) resolve(chatID int64) string {
	r.calls[chatID]++

	return r.languages[chatID]
}

func messageUpdate(chatID int64, chatType string, languageCode string) tgbotapi.Update {
	return tgbotapi.Update{
		Message: &tgbotapi.Message{
			MessageID: 1,
			From:      &tgbotapi.User{ID: 42, LanguageCode: languageCode},
			Chat:      &tgbotapi.Chat{ID: chatID, Type: chatType},
		},
	}
}

func TestContextLanguage(t *testing.T) {
	l, i := newLanguageTestDeps(t)

	const (
		groupID      int64 = -100
		superGroupID int64 = -1001
		channelID    int64 = -1002
		legacyID     int64 = -1003
		privateID    int64 = 42
	)

	newResolver := func() *fakeResolver {
		return newFakeResolver(map[int64]string{
			groupID:      "zh-TW",
			superGroupID: "zh-CN",
			channelID:    "zh-TW",
			legacyID:     "zh-hans",
			privateID:    "zh-CN",
		})
	}

	t.Run("GroupUsesResolverOnce", func(t *testing.T) {
		resolver := newResolver()
		c := NewContext(nil, messageUpdate(groupID, "group", "ru"), l, i, nil)
		c.SetLanguageResolver(resolver.resolve)

		assert.Equal(t, "zh-TW", c.Language())
		assert.Equal(t, "zh-TW", c.Language())
		assert.Equal(t, "哈囉", c.T("hello"))
		assert.Equal(t, 1, resolver.calls[groupID])
	})

	t.Run("SuperGroupCallbackQueryUsesResolver", func(t *testing.T) {
		resolver := newResolver()
		update := tgbotapi.Update{
			CallbackQuery: &tgbotapi.CallbackQuery{
				From:    &tgbotapi.User{ID: 42, LanguageCode: "en"},
				Message: &tgbotapi.Message{Chat: &tgbotapi.Chat{ID: superGroupID, Type: "supergroup"}},
			},
		}

		c := NewContext(nil, update, l, i, nil)
		c.SetLanguageResolver(resolver.resolve)

		assert.Equal(t, "zh-CN", c.Language())
	})

	t.Run("GroupMemberUpdateUsesResolver", func(t *testing.T) {
		resolver := newResolver()
		update := tgbotapi.Update{
			MyChatMember: &tgbotapi.ChatMemberUpdated{
				Chat: tgbotapi.Chat{ID: groupID, Type: "group"},
				From: tgbotapi.User{ID: 42, LanguageCode: "zh-hans"},
			},
		}

		c := NewContext(nil, update, l, i, nil)
		c.SetLanguageResolver(resolver.resolve)

		assert.Equal(t, "zh-TW", c.Language())
	})

	t.Run("ChannelUsesResolver", func(t *testing.T) {
		resolver := newResolver()
		update := tgbotapi.Update{
			ChannelPost: &tgbotapi.Message{Chat: &tgbotapi.Chat{ID: channelID, Type: "channel"}},
		}

		c := NewContext(nil, update, l, i, nil)
		c.SetLanguageResolver(resolver.resolve)

		assert.Equal(t, "zh-TW", c.Language())
	})

	t.Run("UnsupportedResolverValueFallsBackToEnglish", func(t *testing.T) {
		resolver := newResolver()
		c := NewContext(nil, messageUpdate(legacyID, "supergroup", "zh-hans"), l, i, nil)
		c.SetLanguageResolver(resolver.resolve)

		assert.Equal(t, "en", c.Language())
	})

	t.Run("PrivateUsesSenderLanguage", func(t *testing.T) {
		for input, expected := range map[string]string{
			"zh-hant": "zh-TW",
			"zh-HK":   "zh-TW",
			"zh-hans": "zh-CN",
			"zh":      "zh-CN",
			"en":      "en",
			"ru":      "en",
			"":        "en",
		} {
			resolver := newResolver()
			c := NewContext(nil, messageUpdate(privateID, "private", input), l, i, nil)
			c.SetLanguageResolver(resolver.resolve)

			assert.Equal(t, expected, c.Language(), input)
			assert.Zero(t, resolver.calls[privateID], "private chats must not use the group resolver")
		}
	})

	t.Run("PrivateMemberUpdateUsesSenderLanguage", func(t *testing.T) {
		update := tgbotapi.Update{
			MyChatMember: &tgbotapi.ChatMemberUpdated{
				Chat: tgbotapi.Chat{ID: privateID, Type: "private"},
				From: tgbotapi.User{ID: 42, LanguageCode: "zh-hant"},
			},
		}

		c := NewContext(nil, update, l, i, nil)

		assert.Equal(t, "zh-TW", c.Language())
	})

	t.Run("NoResolver", func(t *testing.T) {
		assert.Equal(t, "en", NewContext(nil, messageUpdate(groupID, "group", "zh-hant"), l, i, nil).Language())
		assert.Equal(t, "en", NewContext(nil, messageUpdate(superGroupID, "supergroup", "zh-hans"), l, i, nil).Language())
		assert.Equal(t, "zh-TW", NewContext(nil, messageUpdate(privateID, "private", "zh-hant"), l, i, nil).Language())
		assert.Equal(t, "en", NewContext(nil, tgbotapi.Update{
			ChannelPost: &tgbotapi.Message{Chat: &tgbotapi.Chat{ID: channelID, Type: "channel"}},
		}, l, i, nil).Language())
	})

	t.Run("NoChat", func(t *testing.T) {
		resolver := newResolver()

		c := NewContext(nil, tgbotapi.Update{}, l, i, nil)
		c.SetLanguageResolver(resolver.resolve)
		assert.Equal(t, "en", c.Language())

		// Callback queries from inline messages carry no message.
		c = NewContext(nil, tgbotapi.Update{
			CallbackQuery: &tgbotapi.CallbackQuery{From: &tgbotapi.User{ID: 42, LanguageCode: "zh-hant"}},
		}, l, i, nil)
		c.SetLanguageResolver(resolver.resolve)
		assert.Equal(t, "en", c.Language())
	})
}

func TestContextTForChat(t *testing.T) {
	l, i := newLanguageTestDeps(t)

	resolver := newFakeResolver(map[int64]string{-100: "zh-TW", -200: "zh-CN"})

	// A private chat with an admin, localizing messages about two groups.
	c := NewContext(nil, messageUpdate(42, "private", "en"), l, i, nil)
	c.SetLanguageResolver(resolver.resolve)

	assert.Equal(t, "Hello", c.T("hello"))
	assert.Equal(t, "哈囉", c.TForChat(-100, "hello"))
	assert.Equal(t, "你好", c.TForChat(-200, "hello"))
	assert.Equal(t, "哈囉", c.TForChat(-100, "hello"))
	assert.Equal(t, 1, resolver.calls[-100])
	assert.Equal(t, "Hello", c.TForChat(-300, "hello"))

	withoutResolver := NewContext(nil, messageUpdate(42, "private", "zh-hant"), l, i, nil)
	assert.Equal(t, "Hello", withoutResolver.TForChat(-100, "hello"))
}

func TestContextInvalidateLanguage(t *testing.T) {
	l, i := newLanguageTestDeps(t)

	resolver := newFakeResolver(map[int64]string{-100: "zh-TW", -200: "zh-CN"})

	c := NewContext(nil, messageUpdate(-100, "supergroup", "en"), l, i, nil)
	c.SetLanguageResolver(resolver.resolve)

	assert.Equal(t, "哈囉", c.T("hello"))
	assert.Equal(t, "你好", c.TForChat(-200, "hello"))

	// The group switches to Simplified Chinese: the memoized value stays
	// until it is invalidated.
	resolver.languages[-100] = "zh-CN"

	assert.Equal(t, "哈囉", c.T("hello"))
	assert.Equal(t, 1, resolver.calls[-100])

	c.InvalidateLanguage(-100)
	assert.Equal(t, "你好", c.T("hello"))
	assert.Equal(t, "zh-CN", c.Language())
	assert.Equal(t, 2, resolver.calls[-100])

	// Other chats keep their memoized language.
	assert.Equal(t, "你好", c.TForChat(-200, "hello"))
	assert.Equal(t, 1, resolver.calls[-200])

	// Invalidating an unknown chat, or a context without a resolver, is a
	// no-op.
	c.InvalidateLanguage(-999)
	withoutResolver := NewContext(nil, messageUpdate(-100, "group", "en"), l, i, nil)
	withoutResolver.InvalidateLanguage(-100)
	assert.Equal(t, "en", withoutResolver.Language())
}

func TestDispatcherPassesLanguageResolver(t *testing.T) {
	l, i := newLanguageTestDeps(t)

	resolver := newFakeResolver(map[int64]string{-100: "zh-CN"})

	d := NewDispatcher()(l, i)
	d.SetLanguageResolver(resolver.resolve)

	c := d.newContext(nil, messageUpdate(-100, "supergroup", "en"), nil)
	assert.Equal(t, "zh-CN", c.Language())
	assert.Equal(t, "你好", c.T("hello"))
}

func TestProcessErrorLocalizesDefaultMessage(t *testing.T) {
	l, i := newLanguageTestDeps(t)

	resolver := newFakeResolver(map[int64]string{-100: "zh-TW"})

	c := NewContext(nil, messageUpdate(-100, "group", "en"), l, i, nil)
	c.SetLanguageResolver(resolver.resolve)

	resp := processError(c, errors.New("boom"))
	message, ok := resp.(MessageResponse)
	require.True(t, ok)
	assert.Equal(t, "發生錯誤", message.messageConfig.Text)

	resp = processError(c, NewExceptionError(errors.New("boom")))
	message, ok = resp.(MessageResponse)
	require.True(t, ok)
	assert.Equal(t, "發生錯誤", message.messageConfig.Text)
}
