package recap

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	goopenai "github.com/sashabaranov/go-openai"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/nekomeowww/insights-bot/ent/logchathistoriesrecap"
	"github.com/nekomeowww/insights-bot/ent/recaplanguagevariants"
	"github.com/nekomeowww/insights-bot/internal/configs"
	"github.com/nekomeowww/insights-bot/internal/datastore"
	"github.com/nekomeowww/insights-bot/internal/lib"
	"github.com/nekomeowww/insights-bot/internal/models/chathistories"
	"github.com/nekomeowww/insights-bot/internal/thirdparty/openai"
	"github.com/nekomeowww/insights-bot/internal/thirdparty/openai/openaimock"
	"github.com/nekomeowww/insights-bot/pkg/bots/tgbot"
	"github.com/nekomeowww/insights-bot/pkg/i18n"
	"github.com/nekomeowww/insights-bot/pkg/logger"
	"github.com/nekomeowww/insights-bot/pkg/tutils"
	"github.com/nekomeowww/insights-bot/pkg/types/bot/handlers/recap"
	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
	"github.com/nekomeowww/insights-bot/pkg/types/tgchat"
	"github.com/nekomeowww/xo"
)

func newSwitchTestModel(t *testing.T, openAI *openaimock.MockClient) (*chathistories.Model, *logger.Logger) {
	t.Helper()

	config := configs.NewTestConfig()()
	testLogger, err := lib.NewLogger()(lib.NewLoggerParams{Configs: config})
	require.NoError(t, err)

	entClient, err := datastore.NewEnt()(datastore.NewEntParams{
		Lifecycle: tutils.NewEmtpyLifecycle(),
		Configs:   config,
	})
	require.NoError(t, err)

	chatHistoriesModel, err := chathistories.NewModel()(chathistories.NewModelParams{
		Config: config,
		Logger: testLogger,
		Ent:    entClient,
		OpenAI: openAI,
	})
	require.NoError(t, err)

	return chatHistoriesModel, testLogger
}

func waitForTelegramCalls(t *testing.T, fake *fakeTelegram, wantCount int) []telegramCall {
	t.Helper()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		calls := fake.recorded()
		if len(calls) >= wantCount {
			return calls
		}

		time.Sleep(10 * time.Millisecond)
	}

	t.Fatalf("timed out waiting for %d telegram calls, got %d (%v)", wantCount, len(fake.recorded()), fake.methods())

	return nil
}

func TestRecapLanguageSwitchFullEphemeralCycleAndNonAdminAccess(t *testing.T) {
	openAI := &openaimock.MockClient{}
	chatHistoriesModel, testLogger := newSwitchTestModel(t, openAI)

	groupChatID := -1000000000000 - (xo.RandomInt64() & 0x7fffffff)

	t.Cleanup(func() {
		_ = chatHistoriesModel.DeleteAllRecapLanguageVariantsByChatID(groupChatID)
	})

	token, err := chathistories.NewRecapLanguageVariantToken()
	require.NoError(t, err)

	variants := map[string]string{
		i18n.LanguageEnglish: fmt.Sprintf(
			"# Chat recap: Squad\n\n<details><summary>Condensed summary</summary>\n\nEnglish overview.\n\n</details>\n\n<tg-button-row align=\"left\">\n<tg-button type=\"callback_data\" data=\"rl:%s:zh-TW\">🔄 繁體中文</tg-button>\n</tg-button-row>",
			token,
		),
		i18n.LanguageTraditionalChinese: fmt.Sprintf(
			"# 【Squad】聊天回顧\n\n<details><summary>濃縮總結</summary>\n\n台灣繁體總覽。\n\n</details>\n\n<tg-button-row align=\"left\">\n<tg-button type=\"callback_data\" data=\"rl:%s:zh-CN\">🔄 简体中文</tg-button>\n</tg-button-row>",
			token,
		),
		i18n.LanguageSimplifiedChinese: fmt.Sprintf(
			"# 【Squad】聊天回顾\n\n<details><summary>浓缩总结</summary>\n\n简体中文总览。\n\n</details>\n\n<tg-button-row align=\"left\">\n<tg-button type=\"callback_data\" data=\"rl:%s:en\">🔄 English</tg-button>\n</tg-button-row>",
			token,
		),
	}

	_, err = chatHistoriesModel.SaveRecapLanguageVariants(context.Background(), chathistories.SaveRecapLanguageVariantsParams{
		Token:           token,
		ChatID:          groupChatID,
		DefaultLanguage: i18n.LanguageEnglish,
		Variants:        variants,
	})
	require.NoError(t, err)

	fake := &fakeTelegram{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		method := path.Base(r.URL.Path)
		fake.record(telegramCall{method: method, values: r.PostForm})

		w.Header().Set("Content-Type", "application/json")

		switch method {
		case "sendRichMessage":
			_, _ = fmt.Fprintf(w, `{"ok":true,"result":{"message_id":0,"ephemeral_message_id":9001,"receiver_user":{"id":888,"first_name":"NonAdmin"},"chat":{"id":%d,"type":"supergroup","title":"Squad"}}}`, groupChatID)
		default:
			_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
		}
	}))
	t.Cleanup(server.Close)

	botAPI := &tgbotapi.BotAPI{Token: "test-token", Client: server.Client()}
	botAPI.SetAPIEndpoint(server.URL + "/bot%s/%s")

	handlerLogger, err := logger.NewLogger(zap.WarnLevel, "recap-switch-test", "", nil)
	require.NoError(t, err)

	dispatcher := tgbot.NewDispatcher()(handlerLogger, newTestLocalizer(t))
	dispatcher.SetLanguageResolver(func(int64) string { return i18n.LanguageEnglish })

	handlers := NewHandlers()(NewHandlersParams{
		Command: &CommandHandler{logger: testLogger, chathistories: chatHistoriesModel},
		CallbackQuery: &CallbackQueryHandler{
			logger:        testLogger,
			chatHistories: chatHistoriesModel,
		},
	})
	handlers.Install(dispatcher)

	dispatchRaw := func(rawJSON string) {
		decoded, decodeErr := tgbot.DecodeUpdate([]byte(rawJSON))
		require.NoError(t, decodeErr)

		dispatcher.DispatchWithExtras(botAPI, decoded.Update, decoded.Extras, nil)
	}

	// Tap 1: non-admin member taps public group message (en -> zh-TW).
	dispatchRaw(fmt.Sprintf(`{
		"update_id": 1001,
		"callback_query": {
			"id": "cb-1",
			"from": {"id": 888, "is_bot": false, "first_name": "NonAdmin"},
			"message": {"message_id": 701, "chat": {"id": %d, "type": "supergroup", "title": "Squad"}},
			"data": "rl:%s:zh-TW"
		}
	}`, groupChatID, token))

	calls := waitForTelegramCalls(t, fake, 2)
	require.Equal(t, []string{"sendRichMessage", "answerCallbackQuery"}, []string{calls[0].method, calls[1].method})

	// Bot API 10.4: chat_id omitted when replying ephemerally to a callback query.
	assert.Empty(t, calls[0].values.Get("chat_id"))

	var rich1 struct {
		Markdown string `json:"markdown"`
	}

	require.NoError(t, json.Unmarshal([]byte(calls[0].values.Get("rich_message")), &rich1))
	assert.Equal(t, variants[i18n.LanguageTraditionalChinese], rich1.Markdown)

	var ephem1 map[string]any

	require.NoError(t, json.Unmarshal([]byte(calls[0].values.Get("ephemeral_message_parameters")), &ephem1))
	assert.Equal(t, "cb-1", ephem1["callback_query_id"])
	assert.Equal(t, true, ephem1["replace_callback_query_message"])
	assert.NotContains(t, ephem1, "receiver_user_id")

	assert.Equal(t, "cb-1", calls[1].values.Get("callback_query_id"))
	assert.Empty(t, calls[1].values.Get("text"))
	assert.NotEqual(t, "true", calls[1].values.Get("show_alert"))

	// Tap 2: member taps ephemeral message (zh-TW -> zh-CN).
	dispatchRaw(fmt.Sprintf(`{
		"update_id": 1002,
		"callback_query": {
			"id": "cb-2",
			"from": {"id": 888, "is_bot": false, "first_name": "NonAdmin"},
			"message": {
				"message_id": 0,
				"ephemeral_message_id": 9001,
				"receiver_user": {"id": 888, "is_bot": false, "first_name": "NonAdmin"},
				"chat": {"id": %d, "type": "supergroup", "title": "Squad"}
			},
			"data": "rl:%s:zh-CN"
		}
	}`, groupChatID, token))

	calls = waitForTelegramCalls(t, fake, 4)
	require.Equal(t, []string{"editEphemeralMessageText", "answerCallbackQuery"}, []string{calls[2].method, calls[3].method})
	assert.Equal(t, strconv.FormatInt(groupChatID, 10), calls[2].values.Get("chat_id"))
	assert.Equal(t, "888", calls[2].values.Get("receiver_user_id"))
	assert.Equal(t, "9001", calls[2].values.Get("ephemeral_message_id"))

	var rich2 struct {
		Markdown string `json:"markdown"`
	}

	require.NoError(t, json.Unmarshal([]byte(calls[2].values.Get("rich_message")), &rich2))
	assert.Equal(t, variants[i18n.LanguageSimplifiedChinese], rich2.Markdown)
	assert.Equal(t, "cb-2", calls[3].values.Get("callback_query_id"))

	// Tap 3: cycling BACK to default language (zh-CN -> en) still uses editEphemeralMessageText uniformly.
	dispatchRaw(fmt.Sprintf(`{
		"update_id": 1003,
		"callback_query": {
			"id": "cb-3",
			"from": {"id": 888, "is_bot": false, "first_name": "NonAdmin"},
			"message": {
				"message_id": 0,
				"ephemeral_message_id": 9001,
				"receiver_user": {"id": 888, "is_bot": false, "first_name": "NonAdmin"},
				"chat": {"id": %d, "type": "supergroup", "title": "Squad"}
			},
			"data": "rl:%s:en"
		}
	}`, groupChatID, token))

	calls = waitForTelegramCalls(t, fake, 6)
	require.Equal(t, []string{"editEphemeralMessageText", "answerCallbackQuery"}, []string{calls[4].method, calls[5].method})

	var rich3 struct {
		Markdown string `json:"markdown"`
	}

	require.NoError(t, json.Unmarshal([]byte(calls[4].values.Get("rich_message")), &rich3))
	assert.Equal(t, variants[i18n.LanguageEnglish], rich3.Markdown)
	assert.Equal(t, "cb-3", calls[5].values.Get("callback_query_id"))

	// Tap 4: cycling en -> zh-TW again when receiver_user is omitted falls back to cb.From.ID.
	dispatchRaw(fmt.Sprintf(`{
		"update_id": 1004,
		"callback_query": {
			"id": "cb-4",
			"from": {"id": 888, "is_bot": false, "first_name": "NonAdmin"},
			"message": {
				"message_id": 0,
				"ephemeral_message_id": 9001,
				"chat": {"id": %d, "type": "supergroup", "title": "Squad"}
			},
			"data": "rl:%s:zh-TW"
		}
	}`, groupChatID, token))

	calls = waitForTelegramCalls(t, fake, 8)
	require.Equal(t, []string{"editEphemeralMessageText", "answerCallbackQuery"}, []string{calls[6].method, calls[7].method})
	assert.Equal(t, "888", calls[6].values.Get("receiver_user_id"))

	var rich4 struct {
		Markdown string `json:"markdown"`
	}

	require.NoError(t, json.Unmarshal([]byte(calls[6].values.Get("rich_message")), &rich4))
	assert.Equal(t, variants[i18n.LanguageTraditionalChinese], rich4.Markdown)

	// Confirm zero admin lookups, zero destructive edits, zero public message leaks, and zero LLM calls.
	for _, m := range fake.methods() {
		assert.NotEqual(t, "getChatMember", m)
		assert.NotEqual(t, "editMessageText", m)
		assert.NotEqual(t, "sendMessage", m)
		assert.NotEqual(t, "deleteEphemeralMessage", m)
	}

	assert.Zero(t, openAI.TranslateRecapCallCount())
	assert.Zero(t, openAI.SummarizeChatHistoriesCallCount())
	assert.Zero(t, openAI.SarcasticCondenseCallCount())
}

func TestRecapLanguageSwitchErrorCasesAlertWithoutPublicLeakOrMessageOverwrite(t *testing.T) {
	openAI := &openaimock.MockClient{}
	chatHistoriesModel, testLogger := newSwitchTestModel(t, openAI)

	groupChatID := -1000000000000 - (xo.RandomInt64() & 0x7fffffff)
	otherChatID := -1000000000000 - (xo.RandomInt64() & 0x7fffffff)

	t.Cleanup(func() {
		_ = chatHistoriesModel.DeleteAllRecapLanguageVariantsByChatID(groupChatID)
		_ = chatHistoriesModel.DeleteAllRecapLanguageVariantsByChatID(otherChatID)
	})

	otherToken, err := chathistories.NewRecapLanguageVariantToken()
	require.NoError(t, err)
	_, err = chatHistoriesModel.SaveRecapLanguageVariants(context.Background(), chathistories.SaveRecapLanguageVariantsParams{
		Token:           otherToken,
		ChatID:          otherChatID,
		DefaultLanguage: i18n.LanguageEnglish,
		Variants: map[string]string{
			i18n.LanguageEnglish:            "Other group EN",
			i18n.LanguageTraditionalChinese: "Other group zh-TW",
		},
	})
	require.NoError(t, err)

	partialToken, err := chathistories.NewRecapLanguageVariantToken()
	require.NoError(t, err)
	_, err = chatHistoriesModel.SaveRecapLanguageVariants(context.Background(), chathistories.SaveRecapLanguageVariantsParams{
		Token:           partialToken,
		ChatID:          groupChatID,
		DefaultLanguage: i18n.LanguageEnglish,
		Variants: map[string]string{
			i18n.LanguageEnglish:           "Group EN",
			i18n.LanguageSimplifiedChinese: "Group zh-CN",
		},
	})
	require.NoError(t, err)

	handler := &CallbackQueryHandler{
		logger:        testLogger,
		chatHistories: chatHistoriesModel,
	}

	tests := []struct {
		name           string
		callbackData   string
		groupLanguage  string
		ephemeralMsgID int64
		wantKey        string
	}{
		{
			name:          "unknown token answers localized alert in English",
			callbackData:  "rl:missingtok01:zh-TW",
			groupLanguage: i18n.LanguageEnglish,
			wantKey:       "modules.telegram.recap.languageSwitch.unavailable",
		},
		{
			name:          "malformed callback data answers localized alert in zh-TW",
			callbackData:  "rl:broken-no-lang",
			groupLanguage: i18n.LanguageTraditionalChinese,
			wantKey:       "modules.telegram.recap.languageSwitch.unavailable",
		},
		{
			name:          "non-URL-safe token characters rejected before DB lookup",
			callbackData:  "rl:bad/tok&<x>:zh-TW",
			groupLanguage: i18n.LanguageEnglish,
			wantKey:       "modules.telegram.recap.languageSwitch.unavailable",
		},
		{
			name:          "non-ASCII token rejected before DB lookup",
			callbackData:  "rl:中文tok:en",
			groupLanguage: i18n.LanguageEnglish,
			wantKey:       "modules.telegram.recap.languageSwitch.unavailable",
		},
		{
			name:          "overlong 49-byte token rejected before DB lookup",
			callbackData:  "rl:" + strings.Repeat("a", 49) + ":en",
			groupLanguage: i18n.LanguageEnglish,
			wantKey:       "modules.telegram.recap.languageSwitch.unavailable",
		},
		{
			name:          "token belonging to another chat is rejected",
			callbackData:  "rl:" + otherToken + ":zh-TW",
			groupLanguage: i18n.LanguageSimplifiedChinese,
			wantKey:       "modules.telegram.recap.languageSwitch.unavailable",
		},
		{
			name:           "missing target variant on ephemeral tap answers alert only",
			callbackData:   "rl:" + partialToken + ":zh-TW",
			groupLanguage:  i18n.LanguageEnglish,
			ephemeralMsgID: 9009,
			wantKey:        "modules.telegram.recap.languageSwitch.unavailable",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msgID := 701
			if tt.ephemeralMsgID > 0 {
				msgID = 0
			}

			msg := &tgbotapi.Message{
				MessageID: msgID,
				Chat:      &tgbotapi.Chat{ID: groupChatID, Type: string(telegram.ChatTypeSuperGroup), Title: "Squad"},
			}
			c, fake := newFakeTelegramContext(t, msg)
			c.Update.CallbackQuery.Data = tt.callbackData
			c.SetLanguageResolver(func(int64) string { return tt.groupLanguage })
			if tt.ephemeralMsgID > 0 {
				c.SetUpdateExtras(tgbot.UpdateExtras{CallbackEphemeralMessageID: tt.ephemeralMsgID})
			}

			_, handleErr := tgbot.NewHandler(handler.handleCallbackQueryRecapLanguageSwitch).Handle(c)
			require.NoError(t, handleErr)

			require.Equal(t, []string{"answerCallbackQuery"}, fake.methods())
			calls := fake.recorded()
			assert.Equal(t, "query", calls[0].values.Get("callback_query_id"))
			assert.Equal(t, "true", calls[0].values.Get("show_alert"))
			assert.Equal(t, c.T(tt.wantKey), calls[0].values.Get("text"))
		})
	}

	t.Run("malformed tokens are rejected before touching datastore", func(t *testing.T) {
		noDBHandler := &CallbackQueryHandler{
			logger:        testLogger,
			chatHistories: nil,
		}

		for _, payload := range []string{
			"rl:bad/tok&<x>:zh-TW",
			"rl:中文tok:en",
			"rl:" + strings.Repeat("a", 49) + ":en",
		} {
			msg := &tgbotapi.Message{
				MessageID: 701,
				Chat:      &tgbotapi.Chat{ID: groupChatID, Type: string(telegram.ChatTypeSuperGroup), Title: "Squad"},
			}
			c, fake := newFakeTelegramContext(t, msg)
			c.Update.CallbackQuery.Data = payload
			c.SetLanguageResolver(func(int64) string { return i18n.LanguageEnglish })

			_, handleErr := tgbot.NewHandler(noDBHandler.handleCallbackQueryRecapLanguageSwitch).Handle(c)
			require.NoError(t, handleErr)

			require.Equal(t, []string{"answerCallbackQuery"}, fake.methods())
			calls := fake.recorded()
			assert.Equal(t, "true", calls[0].values.Get("show_alert"))
			assert.Equal(t, c.T("modules.telegram.recap.languageSwitch.unavailable"), calls[0].values.Get("text"), "payload=%q must fail parse before hitting chatHistories", payload)
		}
	})

	t.Run("ephemeral Telegram API failure alerts without editing or posting publicly", func(t *testing.T) {
		for _, mode := range []struct {
			name           string
			ephemeralMsgID int64
			failMethod     string
		}{
			{name: "tap 1 sendRichMessage fails", ephemeralMsgID: 0, failMethod: "sendRichMessage"},
			{name: "tap 2 editEphemeralMessageText fails", ephemeralMsgID: 9001, failMethod: "editEphemeralMessageText"},
		} {
			t.Run(mode.name, func(t *testing.T) {
				fake := &fakeTelegram{}
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_ = r.ParseForm()
					method := path.Base(r.URL.Path)
					fake.record(telegramCall{method: method, values: r.PostForm})

					w.Header().Set("Content-Type", "application/json")
					if method == mode.failMethod {
						w.WriteHeader(http.StatusBadRequest)
						_, _ = io.WriteString(w, `{"ok":false,"error_code":400,"description":"Bad Request: ephemeral message unavailable"}`)

						return
					}

					_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
				}))
				t.Cleanup(server.Close)

				botAPI := &tgbotapi.BotAPI{Token: "test-token", Client: server.Client()}
				botAPI.SetAPIEndpoint(server.URL + "/bot%s/%s")

				l, lErr := logger.NewLogger(zap.WarnLevel, "recap-switch-err-test", "", nil)
				require.NoError(t, lErr)

				msgID := 701
				if mode.ephemeralMsgID > 0 {
					msgID = 0
				}

				c := tgbot.NewContext(botAPI, tgbotapi.Update{
					CallbackQuery: &tgbotapi.CallbackQuery{
						ID:   "cb-err",
						From: &tgbotapi.User{ID: 42},
						Message: &tgbotapi.Message{
							MessageID: msgID,
							Chat:      &tgbotapi.Chat{ID: groupChatID, Type: string(telegram.ChatTypeSuperGroup), Title: "Squad"},
						},
						Data: "rl:" + partialToken + ":zh-CN",
					},
				}, l, newTestLocalizer(t), nil)
				c.SetLanguageResolver(func(int64) string { return i18n.LanguageTraditionalChinese })
				if mode.ephemeralMsgID > 0 {
					c.SetUpdateExtras(tgbot.UpdateExtras{CallbackEphemeralMessageID: mode.ephemeralMsgID})
				}

				_, handleErr := tgbot.NewHandler(handler.handleCallbackQueryRecapLanguageSwitch).Handle(c)
				require.NoError(t, handleErr)

				require.Equal(t, []string{mode.failMethod, "answerCallbackQuery"}, fake.methods())
				calls := fake.recorded()
				assert.Equal(t, "cb-err", calls[1].values.Get("callback_query_id"))
				assert.Equal(t, "true", calls[1].values.Get("show_alert"))
				assert.Equal(t, c.T("modules.telegram.recap.languageSwitch.failed"), calls[1].values.Get("text"))
				assert.NotContains(t, strings.Join(fake.methods(), ","), "editMessageText")
				assert.NotContains(t, strings.Join(fake.methods(), ","), "sendMessage")
			})
		}
	})
}

var recapButtonCallbackDataPattern = regexp.MustCompile(`data="(rl:[^"]+)"`)

func newManualRecapTestEnv(t *testing.T, openAI *openaimock.MockClient) (*chathistories.Model, *datastore.Ent, *datastore.Redis, *logger.Logger) {
	t.Helper()

	config := configs.NewTestConfig()()
	config.OpenAI.TokenLimit = 100000
	config.OpenAI.ChatHistoriesRecapTokenLimit = 2000
	config.OpenAI.ChatHistoriesRecapReuseEnabled = true

	testLogger, err := lib.NewLogger()(lib.NewLoggerParams{Configs: config})
	require.NoError(t, err)

	entClient, err := datastore.NewEnt()(datastore.NewEntParams{
		Lifecycle: tutils.NewEmtpyLifecycle(),
		Configs:   config,
	})
	require.NoError(t, err)

	redisClient, err := datastore.NewRedis()(datastore.NewRedisParams{
		Configs: config,
	})
	require.NoError(t, err)

	chatHistoriesModel, err := chathistories.NewModel()(chathistories.NewModelParams{
		Config: config,
		Logger: testLogger,
		Ent:    entClient,
		OpenAI: openAI,
		Redis:  redisClient,
	})
	require.NoError(t, err)

	return chatHistoriesModel, entClient, redisClient, testLogger
}

func seedGroupMessages(t *testing.T, chatHistoriesModel *chathistories.Model, chatID int64, title string) {
	t.Helper()

	baseTime := time.Now().Add(-30 * time.Minute)
	for i := 1; i <= 6; i++ {
		require.NoError(t, chatHistoriesModel.SaveOneTelegramChatHistory(&tgbotapi.Message{
			MessageID: i,
			From:      &tgbotapi.User{ID: int64(200 + i), FirstName: "Member", UserName: fmt.Sprintf("member%d", i)},
			Chat:      &tgbotapi.Chat{ID: chatID, Type: string(telegram.ChatTypeSuperGroup), Title: title},
			Date:      int(baseTime.Add(time.Duration(i) * time.Minute).Unix()),
			Text:      fmt.Sprintf("group message %d", i),
		}))
	}
}

func TestManualGroupRecapPreTranslatesAndCyclesEndToEnd(t *testing.T) {
	t.Run("generates group recap, pre-translates before tg-ref expansion, persists before send, and cycles en -> zh-TW -> zh-CN -> en", func(t *testing.T) {
		groupChatID := -1000000000000 - (xo.RandomInt64() & 0x7fffffff)
		chatPath := strings.TrimPrefix(strconv.FormatInt(groupChatID, 10), "-100")
		expectedLink := fmt.Sprintf("[1](https://t.me/c/%s/1)", chatPath)

		openAI := &openaimock.MockClient{}
		openAI.GetModelNameReturns("recap-primary")
		openAI.GetSarcasticCondensedModelNameReturns("condensed-primary")
		openAI.GetRecapTranslationModelNameReturns("gemini-3.5-flash-lite")
		openAI.SplitContentBasedByTokenLimitationsStub = func(content string, _ int) []string { return []string{content} }
		openAI.SummarizeChatHistoriesReturns(&goopenai.ChatCompletionResponse{
			Model: "recap-primary",
			Choices: []goopenai.ChatCompletionChoice{{
				Message: goopenai.ChatCompletionMessage{Content: "## Architecture\n\n- Adopted ephemeral switch {{tg-ref:1}}"},
			}},
		}, nil)
		openAI.SarcasticCondenseReturns("**Overview**: Ephemeral switch approved.", nil)

		var (
			translateMu   sync.Mutex
			translateReqs []openai.RecapTranslationRequest
		)
		openAI.TranslateRecapStub = func(_ context.Context, req openai.RecapTranslationRequest) (*openai.RecapTranslationResult, error) {
			translateMu.Lock()
			translateReqs = append(translateReqs, req)
			translateMu.Unlock()

			switch req.TargetLanguage {
			case i18n.LanguageTraditionalChinese:
				return &openai.RecapTranslationResult{
					TargetLanguage: req.TargetLanguage,
					Condensed:      "**總覽**：通過單人暫態切換方案。",
					DetailedParts:  []string{"## 架構\n\n- 採用單人暫態切換 {{tg-ref:1}}"},
				}, nil
			case i18n.LanguageSimplifiedChinese:
				return &openai.RecapTranslationResult{
					TargetLanguage: req.TargetLanguage,
					Condensed:      "**总览**：通过单人暂态切换方案。",
					DetailedParts:  []string{"## 架构\n\n- 采用单人暂态切换 {{tg-ref:1}}"},
				}, nil
			default:
				return nil, fmt.Errorf("unexpected target language %q", req.TargetLanguage)
			}
		}

		chatHistoriesModel, entClient, _, testLogger := newManualRecapTestEnv(t, openAI)

		t.Cleanup(func() {
			_ = chatHistoriesModel.DeleteAllChatHistoriesByChatID(groupChatID)
			_ = chatHistoriesModel.DeleteAllRecapLanguageVariantsByChatID(groupChatID)
			_, _ = entClient.LogChatHistoriesRecap.Delete().Where(logchathistoriesrecap.ChatID(groupChatID)).Exec(context.Background())
		})

		seedGroupMessages(t, chatHistoriesModel, groupChatID, "Core Team")

		fake := &fakeTelegram{}
		var persistedAtSendTime bool

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			method := path.Base(r.URL.Path)
			fake.record(telegramCall{method: method, values: r.PostForm})

			w.Header().Set("Content-Type", "application/json")

			switch method {
			case "sendRichMessage":
				if r.PostForm.Get("ephemeral_message_parameters") != "" {
					_, _ = fmt.Fprintf(w, `{"ok":true,"result":{"message_id":0,"ephemeral_message_id":8801,"receiver_user":{"id":777,"first_name":"Bob"},"chat":{"id":%d,"type":"supergroup","title":"Core Team"}}}`, groupChatID)

					return
				}

				var rich struct {
					Markdown string `json:"markdown"`
				}
				if err := json.Unmarshal([]byte(r.PostForm.Get("rich_message")), &rich); err == nil {
					if m := recapButtonCallbackDataPattern.FindStringSubmatch(rich.Markdown); len(m) == 2 {
						if tok, _, ok := chathistories.ParseRecapLanguageCallbackData(m[1]); ok {
							_, found, findErr := chatHistoriesModel.FindRecapLanguageVariantsByToken(context.Background(), tok)
							persistedAtSendTime = findErr == nil && found
						}
					}
				}

				_, _ = fmt.Fprintf(w, `{"ok":true,"result":{"message_id":701,"chat":{"id":%d,"type":"supergroup","title":"Core Team"}}}`, groupChatID)
			default:
				_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
			}
		}))
		t.Cleanup(server.Close)

		botAPI := &tgbotapi.BotAPI{Token: "test-token", Client: server.Client()}
		botAPI.SetAPIEndpoint(server.URL + "/bot%s/%s")

		handlerLogger, err := logger.NewLogger(zap.WarnLevel, "manual-group-e2e-test", "", nil)
		require.NoError(t, err)

		callbackMsg := &tgbotapi.Message{
			MessageID: 9,
			Chat:      &tgbotapi.Chat{ID: groupChatID, Type: string(telegram.ChatTypeSuperGroup), Title: "Core Team"},
		}
		selectCtx := tgbot.NewContext(botAPI, tgbotapi.Update{
			CallbackQuery: &tgbotapi.CallbackQuery{
				ID:      "select-hours-cb",
				From:    &tgbotapi.User{ID: 42, FirstName: "Alice", LanguageCode: "en"},
				Message: callbackMsg,
			},
		}, handlerLogger, newTestLocalizer(t), nil)
		selectCtx.SetLanguageResolver(func(int64) string { return i18n.LanguageEnglish })

		cbHandler := &CallbackQueryHandler{
			logger:        testLogger,
			chatHistories: chatHistoriesModel,
		}

		_, err = cbHandler.executeSelectHoursRecap(selectCtx, recap.SelectHourCallbackQueryData{
			ChatID:    groupChatID,
			ChatTitle: "Core Team",
			Hour:      1,
			RecapMode: tgchat.AutoRecapSendModePublicly,
		}, callbackMsg.MessageID, nil)
		require.NoError(t, err)

		// Pre-translation ran on unresolved {{tg-ref:1}} markers BEFORE link expansion.
		require.Equal(t, 2, openAI.TranslateRecapCallCount())

		for _, req := range translateReqs {
			require.Len(t, req.DetailedParts, 1)
			assert.Contains(t, req.DetailedParts[0], "{{tg-ref:1}}")
			assert.NotContains(t, req.DetailedParts[0], "https://t.me/")
		}

		assert.True(t, persistedAtSendTime, "variants must already be stored in Postgres before sending the recap")

		// Extract the delivered public recap and its cycling button callback_data.
		var publicMarkdown string

		for _, call := range fake.recorded() {
			if call.method == "sendRichMessage" {
				var rich struct {
					Markdown string `json:"markdown"`
				}

				require.NoError(t, json.Unmarshal([]byte(call.values.Get("rich_message")), &rich))
				publicMarkdown = rich.Markdown
			}
		}

		require.NotEmpty(t, publicMarkdown)
		assert.Contains(t, publicMarkdown, expectedLink)
		assert.Contains(t, publicMarkdown, "Translation model:")

		btnMatch := recapButtonCallbackDataPattern.FindStringSubmatch(publicMarkdown)
		require.Len(t, btnMatch, 2)
		assert.True(t, strings.HasSuffix(btnMatch[1], ":zh-TW"))

		// Now wire a full Dispatcher via Handlers.Install and click through en -> zh-TW -> zh-CN -> en as non-admin user 777!
		dispatcher := tgbot.NewDispatcher()(handlerLogger, newTestLocalizer(t))
		dispatcher.SetLanguageResolver(func(int64) string { return i18n.LanguageEnglish })
		NewHandlers()(NewHandlersParams{
			Command:       &CommandHandler{logger: testLogger, chathistories: chatHistoriesModel},
			CallbackQuery: cbHandler,
		}).Install(dispatcher)

		baseCalls := len(fake.recorded())
		nextCallbackData := btnMatch[1]

		// Tap 1: public message -> zh-TW ephemeral replacement.
		decoded1, err := tgbot.DecodeUpdate([]byte(fmt.Sprintf(`{
			"update_id": 2001,
			"callback_query": {
				"id": "tap-1",
				"from": {"id": 777, "is_bot": false, "first_name": "Bob"},
				"message": {"message_id": 701, "chat": {"id": %d, "type": "supergroup", "title": "Core Team"}},
				"data": %q
			}
		}`, groupChatID, nextCallbackData)))
		require.NoError(t, err)
		dispatcher.DispatchWithExtras(botAPI, decoded1.Update, decoded1.Extras, nil)

		calls := waitForTelegramCalls(t, fake, baseCalls+2)
		assert.Equal(t, "sendRichMessage", calls[baseCalls].method)
		assert.Empty(t, calls[baseCalls].values.Get("chat_id"))
		assert.Equal(t, "answerCallbackQuery", calls[baseCalls+1].method)

		var twRich struct {
			Markdown string `json:"markdown"`
		}

		require.NoError(t, json.Unmarshal([]byte(calls[baseCalls].values.Get("rich_message")), &twRich))
		assert.Contains(t, twRich.Markdown, "濃縮總結")
		assert.Contains(t, twRich.Markdown, "採用單人暫態切換 "+expectedLink)

		twMatch := recapButtonCallbackDataPattern.FindStringSubmatch(twRich.Markdown)
		require.Len(t, twMatch, 2)
		assert.True(t, strings.HasSuffix(twMatch[1], ":zh-CN"))

		// Tap 2: ephemeral zh-TW -> zh-CN via editEphemeralMessageText.
		decoded2, err := tgbot.DecodeUpdate([]byte(fmt.Sprintf(`{
			"update_id": 2002,
			"callback_query": {
				"id": "tap-2",
				"from": {"id": 777, "is_bot": false, "first_name": "Bob"},
				"message": {
					"message_id": 0,
					"ephemeral_message_id": 8801,
					"receiver_user": {"id": 777, "is_bot": false, "first_name": "Bob"},
					"chat": {"id": %d, "type": "supergroup", "title": "Core Team"}
				},
				"data": %q
			}
		}`, groupChatID, twMatch[1])))
		require.NoError(t, err)
		dispatcher.DispatchWithExtras(botAPI, decoded2.Update, decoded2.Extras, nil)

		calls = waitForTelegramCalls(t, fake, baseCalls+4)
		assert.Equal(t, "editEphemeralMessageText", calls[baseCalls+2].method)
		assert.Equal(t, "answerCallbackQuery", calls[baseCalls+3].method)

		var cnRich struct {
			Markdown string `json:"markdown"`
		}

		require.NoError(t, json.Unmarshal([]byte(calls[baseCalls+2].values.Get("rich_message")), &cnRich))
		assert.Contains(t, cnRich.Markdown, "浓缩总结")
		assert.Contains(t, cnRich.Markdown, "采用单人暂态切换 "+expectedLink)

		cnMatch := recapButtonCallbackDataPattern.FindStringSubmatch(cnRich.Markdown)
		require.Len(t, cnMatch, 2)
		assert.True(t, strings.HasSuffix(cnMatch[1], ":en"))

		// Tap 3: ephemeral zh-CN -> en (back to default language) via editEphemeralMessageText.
		decoded3, err := tgbot.DecodeUpdate([]byte(fmt.Sprintf(`{
			"update_id": 2003,
			"callback_query": {
				"id": "tap-3",
				"from": {"id": 777, "is_bot": false, "first_name": "Bob"},
				"message": {
					"message_id": 0,
					"ephemeral_message_id": 8801,
					"receiver_user": {"id": 777, "is_bot": false, "first_name": "Bob"},
					"chat": {"id": %d, "type": "supergroup", "title": "Core Team"}
				},
				"data": %q
			}
		}`, groupChatID, cnMatch[1])))
		require.NoError(t, err)
		dispatcher.DispatchWithExtras(botAPI, decoded3.Update, decoded3.Extras, nil)

		calls = waitForTelegramCalls(t, fake, baseCalls+6)
		assert.Equal(t, "editEphemeralMessageText", calls[baseCalls+4].method)
		assert.Equal(t, "answerCallbackQuery", calls[baseCalls+5].method)

		var enRich struct {
			Markdown string `json:"markdown"`
		}

		require.NoError(t, json.Unmarshal([]byte(calls[baseCalls+4].values.Get("rich_message")), &enRich))
		assert.Equal(t, publicMarkdown, enRich.Markdown)

		// Zero additional LLM calls at tap time!
		assert.Equal(t, 2, openAI.TranslateRecapCallCount())
		assert.Equal(t, 1, openAI.SummarizeChatHistoriesCallCount())
		assert.Equal(t, 1, openAI.SarcasticCondenseCallCount())
	})

	t.Run("multi-part (>30 KB) group recap gives each part an independent token and switches independently", func(t *testing.T) {
		groupChatID := -1000000000000 - (xo.RandomInt64() & 0x7fffffff)

		largeEN := "## Part One\n\n" + strings.Repeat("- Detailed English architecture decision covering part one and two {{tg-ref:1}}\n", 420)
		largeTW := "## 第一段\n\n" + strings.Repeat("- 關於第一段與第二段的詳細繁體中文架構決策紀錄，驗證超長多段獨立切換 {{tg-ref:1}}\n", 420)
		largeCN := "## 第一段\n\n" + strings.Repeat("- 关于第一段与第二段的详细简体中文架构决策记录，验证超长多段独立切换 {{tg-ref:1}}\n", 420)

		openAI := &openaimock.MockClient{}
		openAI.GetModelNameReturns("recap-primary")
		openAI.GetSarcasticCondensedModelNameReturns("condensed-primary")
		openAI.GetRecapTranslationModelNameReturns("gemini-3.5-flash-lite")
		openAI.SplitContentBasedByTokenLimitationsStub = func(content string, _ int) []string { return []string{content} }
		openAI.SummarizeChatHistoriesReturns(&goopenai.ChatCompletionResponse{
			Model:   "recap-primary",
			Choices: []goopenai.ChatCompletionChoice{{Message: goopenai.ChatCompletionMessage{Content: largeEN}}},
		}, nil)
		openAI.SarcasticCondenseReturns("**Overview**: Very long discussion.", nil)
		openAI.TranslateRecapStub = func(_ context.Context, req openai.RecapTranslationRequest) (*openai.RecapTranslationResult, error) {
			if req.TargetLanguage == i18n.LanguageTraditionalChinese {
				return &openai.RecapTranslationResult{TargetLanguage: req.TargetLanguage, Condensed: "**總覽**：超長討論。", DetailedParts: []string{largeTW}}, nil
			}

			return &openai.RecapTranslationResult{TargetLanguage: req.TargetLanguage, Condensed: "**总览**：超长讨论。", DetailedParts: []string{largeCN}}, nil
		}

		chatHistoriesModel, entClient, _, testLogger := newManualRecapTestEnv(t, openAI)

		t.Cleanup(func() {
			_ = chatHistoriesModel.DeleteAllChatHistoriesByChatID(groupChatID)
			_ = chatHistoriesModel.DeleteAllRecapLanguageVariantsByChatID(groupChatID)
			_, _ = entClient.LogChatHistoriesRecap.Delete().Where(logchathistoriesrecap.ChatID(groupChatID)).Exec(context.Background())
		})

		seedGroupMessages(t, chatHistoriesModel, groupChatID, "Long Recap Group")

		var (
			mu          sync.Mutex
			sentParts   []string
			msgIDCursor = 700
		)

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			method := path.Base(r.URL.Path)

			w.Header().Set("Content-Type", "application/json")

			switch method {
			case "sendRichMessage":
				var rich struct {
					Markdown string `json:"markdown"`
				}
				_ = json.Unmarshal([]byte(r.PostForm.Get("rich_message")), &rich)

				mu.Lock()
				msgIDCursor++
				id := msgIDCursor

				if r.PostForm.Get("ephemeral_message_parameters") == "" {
					sentParts = append(sentParts, rich.Markdown)
				}
				mu.Unlock()

				_, _ = fmt.Fprintf(w, `{"ok":true,"result":{"message_id":%d,"chat":{"id":%d,"type":"supergroup","title":"Long Recap Group"}}}`, id, groupChatID)
			default:
				_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
			}
		}))
		t.Cleanup(server.Close)

		botAPI := &tgbotapi.BotAPI{Token: "test-token", Client: server.Client()}
		botAPI.SetAPIEndpoint(server.URL + "/bot%s/%s")

		handlerLogger, err := logger.NewLogger(zap.WarnLevel, "manual-multipart-test", "", nil)
		require.NoError(t, err)

		callbackMsg := &tgbotapi.Message{
			MessageID: 9,
			Chat:      &tgbotapi.Chat{ID: groupChatID, Type: string(telegram.ChatTypeSuperGroup), Title: "Long Recap Group"},
		}
		selectCtx := tgbot.NewContext(botAPI, tgbotapi.Update{
			CallbackQuery: &tgbotapi.CallbackQuery{
				ID:      "select-multipart",
				From:    &tgbotapi.User{ID: 42, FirstName: "Alice"},
				Message: callbackMsg,
			},
		}, handlerLogger, newTestLocalizer(t), nil)
		selectCtx.SetLanguageResolver(func(int64) string { return i18n.LanguageEnglish })

		cbHandler := &CallbackQueryHandler{
			logger:        testLogger,
			chatHistories: chatHistoriesModel,
		}

		_, err = cbHandler.executeSelectHoursRecap(selectCtx, recap.SelectHourCallbackQueryData{
			ChatID:    groupChatID,
			ChatTitle: "Long Recap Group",
			Hour:      6,
			RecapMode: tgchat.AutoRecapSendModePublicly,
		}, callbackMsg.MessageID, nil)
		require.NoError(t, err)

		mu.Lock()
		parts := append([]string(nil), sentParts...)
		mu.Unlock()
		require.GreaterOrEqual(t, len(parts), 2, "expected multi-part delivery")

		partTokens := make([]string, len(parts))

		for idx, part := range parts {
			assert.LessOrEqual(t, len(part), chathistories.RichMessageByteLimit)
			m := recapButtonCallbackDataPattern.FindStringSubmatch(part)
			require.Len(t, m, 2)
			tok, targetLang, ok := chathistories.ParseRecapLanguageCallbackData(m[1])
			require.True(t, ok)
			assert.Equal(t, i18n.LanguageTraditionalChinese, targetLang)
			partTokens[idx] = tok
		}

		assert.NotEqual(t, partTokens[0], partTokens[1], "each part must carry its own distinct token")

		// Switch part 0 and part 1 independently and verify each returns its own distinct zh-TW payload.
		switchedMarkdowns := make([]string, 2)

		for idx := range 2 {
			msg := &tgbotapi.Message{
				MessageID: 701 + idx,
				Chat:      &tgbotapi.Chat{ID: groupChatID, Type: string(telegram.ChatTypeSuperGroup), Title: "Long Recap Group"},
			}
			c, fake := newFakeTelegramContext(t, msg)
			c.Update.CallbackQuery.Data = fmt.Sprintf("rl:%s:%s", partTokens[idx], i18n.LanguageTraditionalChinese)

			// Custom fake returning sendRichMessage JSON object cleanly.
			var partMD string
			partServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = r.ParseForm()
				method := path.Base(r.URL.Path)
				fake.record(telegramCall{method: method, values: r.PostForm})

				w.Header().Set("Content-Type", "application/json")
				if method == "sendRichMessage" {
					var rich struct {
						Markdown string `json:"markdown"`
					}
					_ = json.Unmarshal([]byte(r.PostForm.Get("rich_message")), &rich)
					partMD = rich.Markdown
					_, _ = fmt.Fprintf(w, `{"ok":true,"result":{"message_id":0,"ephemeral_message_id":%d,"chat":{"id":%d,"type":"supergroup"}}}`, 9100+idx, groupChatID)

					return
				}

				_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
			}))
			t.Cleanup(partServer.Close)
			c.Bot.BotAPI = &tgbotapi.BotAPI{Token: "test-token", Client: partServer.Client()}
			c.Bot.SetAPIEndpoint(partServer.URL + "/bot%s/%s")

			_, handleErr := tgbot.NewHandler(cbHandler.handleCallbackQueryRecapLanguageSwitch).Handle(c)
			require.NoError(t, handleErr)
			require.Equal(t, []string{"sendRichMessage", "answerCallbackQuery"}, fake.methods())
			assert.Contains(t, partMD, fmt.Sprintf(`data="rl:%s:zh-CN"`, partTokens[idx]))
			switchedMarkdowns[idx] = partMD
		}

		assert.NotEqual(t, switchedMarkdowns[0], switchedMarkdowns[1], "part 0 and part 1 must switch independently")
	})

	t.Run("graceful degradation when one translation fails in manual group recap", func(t *testing.T) {
		groupChatID := -1000000000000 - (xo.RandomInt64() & 0x7fffffff)

		openAI := &openaimock.MockClient{}
		openAI.GetModelNameReturns("recap-primary")
		openAI.GetSarcasticCondensedModelNameReturns("condensed-primary")
		openAI.GetRecapTranslationModelNameReturns("gemini-3.5-flash-lite")
		openAI.SplitContentBasedByTokenLimitationsStub = func(content string, _ int) []string { return []string{content} }
		openAI.SummarizeChatHistoriesReturns(&goopenai.ChatCompletionResponse{
			Model:   "recap-primary",
			Choices: []goopenai.ChatCompletionChoice{{Message: goopenai.ChatCompletionMessage{Content: "## Topic\n\n- Kept alive {{tg-ref:1}}"}}},
		}, nil)
		openAI.SarcasticCondenseReturns("**Overview**: Resilient delivery.", nil)
		openAI.TranslateRecapStub = func(_ context.Context, req openai.RecapTranslationRequest) (*openai.RecapTranslationResult, error) {
			if req.TargetLanguage == i18n.LanguageTraditionalChinese {
				return nil, errors.New("zh-TW translation failed")
			}

			return &openai.RecapTranslationResult{
				TargetLanguage: req.TargetLanguage,
				Condensed:      "**总览**：降级交付。",
				DetailedParts:  []string{"## 话题\n\n- 保持可用 {{tg-ref:1}}"},
			}, nil
		}

		chatHistoriesModel, entClient, _, testLogger := newManualRecapTestEnv(t, openAI)

		t.Cleanup(func() {
			_ = chatHistoriesModel.DeleteAllChatHistoriesByChatID(groupChatID)
			_ = chatHistoriesModel.DeleteAllRecapLanguageVariantsByChatID(groupChatID)
			_, _ = entClient.LogChatHistoriesRecap.Delete().Where(logchathistoriesrecap.ChatID(groupChatID)).Exec(context.Background())
		})

		seedGroupMessages(t, chatHistoriesModel, groupChatID, "Resilient Group")

		var deliveredMarkdown string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			method := path.Base(r.URL.Path)

			w.Header().Set("Content-Type", "application/json")
			if method == "sendRichMessage" {
				var rich struct {
					Markdown string `json:"markdown"`
				}
				_ = json.Unmarshal([]byte(r.PostForm.Get("rich_message")), &rich)
				deliveredMarkdown = rich.Markdown
				_, _ = fmt.Fprintf(w, `{"ok":true,"result":{"message_id":701,"chat":{"id":%d,"type":"supergroup"}}}`, groupChatID)

				return
			}

			_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
		}))
		t.Cleanup(server.Close)

		botAPI := &tgbotapi.BotAPI{Token: "test-token", Client: server.Client()}
		botAPI.SetAPIEndpoint(server.URL + "/bot%s/%s")

		handlerLogger, err := logger.NewLogger(zap.WarnLevel, "manual-degrade-test", "", nil)
		require.NoError(t, err)

		callbackMsg := &tgbotapi.Message{
			MessageID: 9,
			Chat:      &tgbotapi.Chat{ID: groupChatID, Type: string(telegram.ChatTypeSuperGroup), Title: "Resilient Group"},
		}
		selectCtx := tgbot.NewContext(botAPI, tgbotapi.Update{
			CallbackQuery: &tgbotapi.CallbackQuery{
				ID:      "select-degrade",
				From:    &tgbotapi.User{ID: 42, FirstName: "Alice"},
				Message: callbackMsg,
			},
		}, handlerLogger, newTestLocalizer(t), nil)
		selectCtx.SetLanguageResolver(func(int64) string { return i18n.LanguageEnglish })

		cbHandler := &CallbackQueryHandler{
			logger:        testLogger,
			chatHistories: chatHistoriesModel,
		}

		_, err = cbHandler.executeSelectHoursRecap(selectCtx, recap.SelectHourCallbackQueryData{
			ChatID:    groupChatID,
			ChatTitle: "Resilient Group",
			Hour:      1,
			RecapMode: tgchat.AutoRecapSendModePublicly,
		}, callbackMsg.MessageID, nil)
		require.NoError(t, err)

		// Default en recap skips failed zh-TW and points directly to zh-CN.
		m := recapButtonCallbackDataPattern.FindStringSubmatch(deliveredMarkdown)
		require.Len(t, m, 2)
		tok, nextLang, ok := chathistories.ParseRecapLanguageCallbackData(m[1])
		require.True(t, ok)
		assert.Equal(t, i18n.LanguageSimplifiedChinese, nextLang)

		loaded, found, err := chatHistoriesModel.FindRecapLanguageVariantsByToken(context.Background(), tok)
		require.NoError(t, err)
		require.True(t, found)
		assert.Len(t, loaded.Variants, 2)
		assert.NotContains(t, loaded.Variants, i18n.LanguageTraditionalChinese)
	})

	t.Run("empty ChatTitle localizes untitled heading per variant across en, zh-TW, and zh-CN", func(t *testing.T) {
		groupChatID := -1000000000000 - (xo.RandomInt64() & 0x7fffffff)

		openAI := &openaimock.MockClient{}
		openAI.GetModelNameReturns("recap-primary")
		openAI.GetSarcasticCondensedModelNameReturns("condensed-primary")
		openAI.GetRecapTranslationModelNameReturns("gemini-3.5-flash-lite")
		openAI.SplitContentBasedByTokenLimitationsStub = func(content string, _ int) []string { return []string{content} }
		openAI.SummarizeChatHistoriesReturns(&goopenai.ChatCompletionResponse{
			Model:   "recap-primary",
			Choices: []goopenai.ChatCompletionChoice{{Message: goopenai.ChatCompletionMessage{Content: "## Topic\n\n- Discussed roadmap {{tg-ref:1}}"}}},
		}, nil)
		openAI.SarcasticCondenseReturns("**Overview**: Roadmap aligned.", nil)
		openAI.TranslateRecapStub = func(_ context.Context, req openai.RecapTranslationRequest) (*openai.RecapTranslationResult, error) {
			switch req.TargetLanguage {
			case i18n.LanguageTraditionalChinese:
				return &openai.RecapTranslationResult{
					TargetLanguage: req.TargetLanguage,
					Condensed:      "**總覽**：路線圖達成共識。",
					DetailedParts:  []string{"## 主題\n\n- 討論路線圖 {{tg-ref:1}}"},
				}, nil
			case i18n.LanguageSimplifiedChinese:
				return &openai.RecapTranslationResult{
					TargetLanguage: req.TargetLanguage,
					Condensed:      "**总览**：路线图达成共识。",
					DetailedParts:  []string{"## 主题\n\n- 讨论路线图 {{tg-ref:1}}"},
				}, nil
			default:
				return nil, fmt.Errorf("unexpected target language %q", req.TargetLanguage)
			}
		}

		chatHistoriesModel, entClient, _, testLogger := newManualRecapTestEnv(t, openAI)

		t.Cleanup(func() {
			_ = chatHistoriesModel.DeleteAllChatHistoriesByChatID(groupChatID)
			_ = chatHistoriesModel.DeleteAllRecapLanguageVariantsByChatID(groupChatID)
			_, _ = entClient.LogChatHistoriesRecap.Delete().Where(logchathistoriesrecap.ChatID(groupChatID)).Exec(context.Background())
		})

		seedGroupMessages(t, chatHistoriesModel, groupChatID, "")

		var deliveredMarkdown string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			method := path.Base(r.URL.Path)

			w.Header().Set("Content-Type", "application/json")
			if method == "sendRichMessage" {
				var rich struct {
					Markdown string `json:"markdown"`
				}
				_ = json.Unmarshal([]byte(r.PostForm.Get("rich_message")), &rich)
				deliveredMarkdown = rich.Markdown
				_, _ = fmt.Fprintf(w, `{"ok":true,"result":{"message_id":701,"chat":{"id":%d,"type":"supergroup"}}}`, groupChatID)

				return
			}

			_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
		}))
		t.Cleanup(server.Close)

		botAPI := &tgbotapi.BotAPI{Token: "test-token", Client: server.Client()}
		botAPI.SetAPIEndpoint(server.URL + "/bot%s/%s")

		handlerLogger, err := logger.NewLogger(zap.WarnLevel, "manual-untitled-test", "", nil)
		require.NoError(t, err)

		callbackMsg := &tgbotapi.Message{
			MessageID: 9,
			Chat:      &tgbotapi.Chat{ID: groupChatID, Type: string(telegram.ChatTypeSuperGroup)},
		}
		selectCtx := tgbot.NewContext(botAPI, tgbotapi.Update{
			CallbackQuery: &tgbotapi.CallbackQuery{
				ID:      "select-untitled",
				From:    &tgbotapi.User{ID: 42, FirstName: "Alice"},
				Message: callbackMsg,
			},
		}, handlerLogger, newTestLocalizer(t), nil)
		selectCtx.SetLanguageResolver(func(int64) string { return i18n.LanguageEnglish })

		cbHandler := &CallbackQueryHandler{
			logger:        testLogger,
			chatHistories: chatHistoriesModel,
		}

		_, err = cbHandler.executeSelectHoursRecap(selectCtx, recap.SelectHourCallbackQueryData{
			ChatID:    groupChatID,
			ChatTitle: "",
			Hour:      1,
			RecapMode: tgchat.AutoRecapSendModePublicly,
		}, callbackMsg.MessageID, nil)
		require.NoError(t, err)

		m := recapButtonCallbackDataPattern.FindStringSubmatch(deliveredMarkdown)
		require.Len(t, m, 2)
		tok, _, ok := chathistories.ParseRecapLanguageCallbackData(m[1])
		require.True(t, ok)

		loaded, found, err := chatHistoriesModel.FindRecapLanguageVariantsByToken(context.Background(), tok)
		require.NoError(t, err)
		require.True(t, found)

		assert.True(t, strings.HasPrefix(loaded.Variants[i18n.LanguageEnglish], "# Chat recap\n"), loaded.Variants[i18n.LanguageEnglish])
		assert.True(t, strings.HasPrefix(loaded.Variants[i18n.LanguageTraditionalChinese], "# 聊天回顧\n"), loaded.Variants[i18n.LanguageTraditionalChinese])
		assert.True(t, strings.HasPrefix(loaded.Variants[i18n.LanguageSimplifiedChinese], "# 聊天回顾\n"), loaded.Variants[i18n.LanguageSimplifiedChinese])

		for lang, md := range loaded.Variants {
			assert.NotContains(t, md, "Current chat", "lang=%s must not freeze default-language currentChat fallback", lang)
		}
	})
}

func TestPrivateRecapFlowsExcludePreTranslationAndButtons(t *testing.T) {
	t.Run("private-mode manual /recap triggers zero translations, zero DB variants, and no button row", func(t *testing.T) {
		groupChatID := -1000000000000 - (xo.RandomInt64() & 0x7fffffff)
		dmChatID := 42000 + (xo.RandomInt64() & 0x7fff)

		openAI := &openaimock.MockClient{}
		openAI.GetModelNameReturns("recap-primary")
		openAI.GetSarcasticCondensedModelNameReturns("condensed-primary")
		openAI.SplitContentBasedByTokenLimitationsStub = func(content string, _ int) []string { return []string{content} }
		openAI.SummarizeChatHistoriesReturns(&goopenai.ChatCompletionResponse{
			Model:   "recap-primary",
			Choices: []goopenai.ChatCompletionChoice{{Message: goopenai.ChatCompletionMessage{Content: "## Private\n\n- DM recap {{tg-ref:1}}"}}},
		}, nil)
		openAI.SarcasticCondenseReturns("**Overview**: Private DM delivery.", nil)

		chatHistoriesModel, entClient, _, testLogger := newManualRecapTestEnv(t, openAI)

		t.Cleanup(func() {
			_ = chatHistoriesModel.DeleteAllChatHistoriesByChatID(groupChatID)
			_ = chatHistoriesModel.DeleteAllRecapLanguageVariantsByChatID(groupChatID)
			_ = chatHistoriesModel.DeleteAllRecapLanguageVariantsByChatID(dmChatID)
			_, _ = entClient.LogChatHistoriesRecap.Delete().Where(logchathistoriesrecap.ChatID(groupChatID)).Exec(context.Background())
		})

		seedGroupMessages(t, chatHistoriesModel, groupChatID, "Private Mode Group")

		var deliveredMarkdown string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			method := path.Base(r.URL.Path)

			w.Header().Set("Content-Type", "application/json")
			if method == "sendRichMessage" {
				var rich struct {
					Markdown string `json:"markdown"`
				}
				_ = json.Unmarshal([]byte(r.PostForm.Get("rich_message")), &rich)
				deliveredMarkdown = rich.Markdown
				_, _ = fmt.Fprintf(w, `{"ok":true,"result":{"message_id":701,"chat":{"id":%d,"type":"private"}}}`, dmChatID)

				return
			}

			_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
		}))
		t.Cleanup(server.Close)

		botAPI := &tgbotapi.BotAPI{Token: "test-token", Client: server.Client()}
		botAPI.SetAPIEndpoint(server.URL + "/bot%s/%s")

		handlerLogger, err := logger.NewLogger(zap.WarnLevel, "private-manual-test", "", nil)
		require.NoError(t, err)

		callbackMsg := &tgbotapi.Message{
			MessageID: 9,
			Chat:      &tgbotapi.Chat{ID: dmChatID, Type: string(telegram.ChatTypePrivate)},
		}
		selectCtx := tgbot.NewContext(botAPI, tgbotapi.Update{
			CallbackQuery: &tgbotapi.CallbackQuery{
				ID:      "select-private",
				From:    &tgbotapi.User{ID: dmChatID, FirstName: "Alice"},
				Message: callbackMsg,
			},
		}, handlerLogger, newTestLocalizer(t), nil)
		selectCtx.SetLanguageResolver(func(int64) string { return i18n.LanguageEnglish })

		cbHandler := &CallbackQueryHandler{
			logger:        testLogger,
			chatHistories: chatHistoriesModel,
		}

		_, err = cbHandler.executeSelectHoursRecap(selectCtx, recap.SelectHourCallbackQueryData{
			ChatID:    groupChatID,
			ChatTitle: "Private Mode Group",
			Hour:      1,
			RecapMode: tgchat.AutoRecapSendModeOnlyPrivateSubscriptions,
		}, callbackMsg.MessageID, nil)
		require.NoError(t, err)

		assert.Zero(t, openAI.TranslateRecapCallCount())
		assert.NotContains(t, deliveredMarkdown, "<tg-button-row")

		variantCount, err := entClient.RecapLanguageVariants.Query().
			Where(recaplanguagevariants.ChatIDIn(groupChatID, dmChatID)).
			Count(context.Background())
		require.NoError(t, err)
		assert.Zero(t, variantCount)
	})

	t.Run("/recap_forwarded triggers zero translations, zero DB variants, and no button row", func(t *testing.T) {
		userID := 52000 + (xo.RandomInt64() & 0x7fff)

		openAI := &openaimock.MockClient{}
		openAI.GetModelNameReturns("recap-primary")
		openAI.GetSarcasticCondensedModelNameReturns("condensed-primary")
		openAI.SplitContentBasedByTokenLimitationsStub = func(content string, _ int) []string { return []string{content} }
		openAI.SummarizeChatHistoriesReturns(&goopenai.ChatCompletionResponse{
			Model:   "recap-primary",
			Choices: []goopenai.ChatCompletionChoice{{Message: goopenai.ChatCompletionMessage{Content: "## Forwarded\n\n- Summary item"}}},
		}, nil)
		openAI.SarcasticCondenseReturns("**Overview**: Forwarded summary.", nil)

		chatHistoriesModel, entClient, redisClient, testLogger := newManualRecapTestEnv(t, openAI)

		t.Cleanup(func() {
			_ = chatHistoriesModel.DisableRecapForwardedFromPrivateMessages(userID)
			_ = chatHistoriesModel.DeleteAllRecapLanguageVariantsByChatID(userID)
			_, _ = entClient.LogChatHistoriesRecap.Delete().Where(logchathistoriesrecap.ChatID(userID)).Exec(context.Background())
		})

		require.NoError(t, chatHistoriesModel.EnabledRecapForwardedFromPrivateMessages(userID))

		baseTime := time.Now().Add(-5 * time.Minute)
		for i := 1; i <= 5; i++ {
			require.NoError(t, chatHistoriesModel.SaveOneTelegramPrivateForwardedReplayChatHistory(&tgbotapi.Message{
				MessageID:   i,
				From:        &tgbotapi.User{ID: userID, FirstName: "Alice"},
				ForwardFrom: &tgbotapi.User{ID: int64(900 + i), FirstName: "Bob"},
				ForwardDate: int(baseTime.Add(time.Duration(i) * time.Second).Unix()),
				Chat:        &tgbotapi.Chat{ID: userID, Type: string(telegram.ChatTypePrivate)},
				Date:        int(baseTime.Add(time.Duration(i) * time.Second).Unix()),
				Text:        fmt.Sprintf("forwarded line %d", i),
			}))
		}

		var deliveredMarkdown string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			method := path.Base(r.URL.Path)

			w.Header().Set("Content-Type", "application/json")

			switch method {
			case "sendRichMessage":
				var rich struct {
					Markdown string `json:"markdown"`
				}
				_ = json.Unmarshal([]byte(r.PostForm.Get("rich_message")), &rich)
				deliveredMarkdown = rich.Markdown
				_, _ = fmt.Fprintf(w, `{"ok":true,"result":{"message_id":702,"chat":{"id":%d,"type":"private"}}}`, userID)
			case "sendMessage":
				_, _ = fmt.Fprintf(w, `{"ok":true,"result":{"message_id":701,"chat":{"id":%d,"type":"private"}}}`, userID)
			default:
				_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
			}
		}))
		t.Cleanup(server.Close)

		botAPI := &tgbotapi.BotAPI{Token: "test-token", Client: server.Client()}
		botAPI.SetAPIEndpoint(server.URL + "/bot%s/%s")

		handlerLogger, err := logger.NewLogger(zap.WarnLevel, "recap-forwarded-excl-test", "", nil)
		require.NoError(t, err)

		cmdCtx := tgbot.NewContext(botAPI, tgbotapi.Update{
			Message: &tgbotapi.Message{
				MessageID: 55,
				From:      &tgbotapi.User{ID: userID, FirstName: "Alice", LanguageCode: "en"},
				Chat:      &tgbotapi.Chat{ID: userID, Type: string(telegram.ChatTypePrivate)},
				Text:      "/recap_forwarded",
			},
		}, handlerLogger, newTestLocalizer(t), redisClient.Client)

		cmdHandler := &CommandHandler{
			logger:        testLogger,
			chathistories: chatHistoriesModel,
			redis:         redisClient,
		}

		_, err = cmdHandler.handleRecapForwardedCommand(cmdCtx)
		require.NoError(t, err)

		assert.Zero(t, openAI.TranslateRecapCallCount())
		assert.NotEmpty(t, deliveredMarkdown)
		assert.NotContains(t, deliveredMarkdown, "<tg-button-row")

		variantCount, err := entClient.RecapLanguageVariants.Query().
			Where(recaplanguagevariants.ChatIDEQ(userID)).
			Count(context.Background())
		require.NoError(t, err)
		assert.Zero(t, variantCount)
	})
}

func TestRecapLanguageSwitchHandlesNotModifiedAndDBReadErrorCleanly(t *testing.T) {
	openAI := &openaimock.MockClient{}
	chatHistoriesModel, entClient, _, testLogger := newManualRecapTestEnv(t, openAI)

	groupChatID := -1000000000000 - (xo.RandomInt64() & 0x7fffffff)

	t.Cleanup(func() {
		_ = chatHistoriesModel.DeleteAllRecapLanguageVariantsByChatID(groupChatID)
	})

	validToken, err := chathistories.NewRecapLanguageVariantToken()
	require.NoError(t, err)
	_, err = chatHistoriesModel.SaveRecapLanguageVariants(context.Background(), chathistories.SaveRecapLanguageVariantsParams{
		Token:           validToken,
		ChatID:          groupChatID,
		DefaultLanguage: i18n.LanguageEnglish,
		Variants: map[string]string{
			i18n.LanguageEnglish:            "EN recap",
			i18n.LanguageTraditionalChinese: "zh-TW recap",
		},
	})
	require.NoError(t, err)

	corruptToken, err := chathistories.NewRecapLanguageVariantToken()
	require.NoError(t, err)
	_, err = entClient.RecapLanguageVariants.
		Create().
		SetToken(corruptToken).
		SetChatID(groupChatID).
		SetDefaultLanguage(i18n.LanguageEnglish).
		SetVariantsGzip([]byte("not-valid-gzip")).
		Save(context.Background())
	require.NoError(t, err)

	handler := &CallbackQueryHandler{
		logger:        testLogger,
		chatHistories: chatHistoriesModel,
	}

	t.Run("message is not modified on tap 2+ is treated as benign success", func(t *testing.T) {
		fake := &fakeTelegram{}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			method := path.Base(r.URL.Path)
			fake.record(telegramCall{method: method, values: r.PostForm})

			w.Header().Set("Content-Type", "application/json")
			if method == "editEphemeralMessageText" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"ok":false,"error_code":400,"description":"Bad Request: message is not modified"}`)

				return
			}

			_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
		}))
		t.Cleanup(server.Close)

		botAPI := &tgbotapi.BotAPI{Token: "test-token", Client: server.Client()}
		botAPI.SetAPIEndpoint(server.URL + "/bot%s/%s")

		l, lErr := logger.NewLogger(zap.WarnLevel, "recap-not-mod-test", "", nil)
		require.NoError(t, lErr)

		c := tgbot.NewContext(botAPI, tgbotapi.Update{
			CallbackQuery: &tgbotapi.CallbackQuery{
				ID:   "cb-not-mod",
				From: &tgbotapi.User{ID: 42},
				Message: &tgbotapi.Message{
					MessageID: 0,
					Chat:      &tgbotapi.Chat{ID: groupChatID, Type: string(telegram.ChatTypeSuperGroup)},
				},
				Data: "rl:" + validToken + ":zh-TW",
			},
		}, l, newTestLocalizer(t), nil)
		c.SetUpdateExtras(tgbot.UpdateExtras{CallbackEphemeralMessageID: 9012})

		_, handleErr := tgbot.NewHandler(handler.handleCallbackQueryRecapLanguageSwitch).Handle(c)
		require.NoError(t, handleErr)

		require.Equal(t, []string{"editEphemeralMessageText", "answerCallbackQuery"}, fake.methods())
		calls := fake.recorded()
		assert.Equal(t, "cb-not-mod", calls[1].values.Get("callback_query_id"))
		assert.Empty(t, calls[1].values.Get("text"))
		assert.NotEqual(t, "true", calls[1].values.Get("show_alert"))
	})

	t.Run("DB decode error answers strictly with localized failed alert", func(t *testing.T) {
		msg := &tgbotapi.Message{
			MessageID: 701,
			Chat:      &tgbotapi.Chat{ID: groupChatID, Type: string(telegram.ChatTypeSuperGroup)},
		}
		c, fake := newFakeTelegramContext(t, msg)
		c.Update.CallbackQuery.Data = "rl:" + corruptToken + ":zh-TW"
		c.SetLanguageResolver(func(int64) string { return i18n.LanguageSimplifiedChinese })

		_, handleErr := tgbot.NewHandler(handler.handleCallbackQueryRecapLanguageSwitch).Handle(c)
		require.NoError(t, handleErr)

		require.Equal(t, []string{"answerCallbackQuery"}, fake.methods())
		calls := fake.recorded()
		assert.Equal(t, "true", calls[0].values.Get("show_alert"))
		assert.Equal(t, c.T("modules.telegram.recap.languageSwitch.failed"), calls[0].values.Get("text"))
	})
}
