package autorecap

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"path/filepath"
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

	"github.com/nekomeowww/insights-bot/ent"
	"github.com/nekomeowww/insights-bot/ent/logchathistoriesrecap"
	"github.com/nekomeowww/insights-bot/ent/recaplanguagevariants"
	"github.com/nekomeowww/insights-bot/ent/sentmessages"
	"github.com/nekomeowww/insights-bot/internal/configs"
	"github.com/nekomeowww/insights-bot/internal/datastore"
	"github.com/nekomeowww/insights-bot/internal/lib"
	"github.com/nekomeowww/insights-bot/internal/models/chathistories"
	"github.com/nekomeowww/insights-bot/internal/models/tgchats"
	"github.com/nekomeowww/insights-bot/internal/thirdparty/openai"
	"github.com/nekomeowww/insights-bot/internal/thirdparty/openai/openaimock"
	"github.com/nekomeowww/insights-bot/pkg/bots/tgbot"
	"github.com/nekomeowww/insights-bot/pkg/i18n"
	"github.com/nekomeowww/insights-bot/pkg/logger"
	"github.com/nekomeowww/insights-bot/pkg/tutils"
	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
	"github.com/nekomeowww/insights-bot/pkg/types/tgchat"
	"github.com/nekomeowww/xo"
)

func TestRecapReplyMarkupOmitsKeyboardForGroupCopies(t *testing.T) {
	service := &AutoRecapService{}

	markup, err := service.recapReplyMarkup(targetChat{chatID: -100123, isPrivateSubscriber: false}, -100123, "測試群", chathistories.RecapLocale{})
	require.NoError(t, err)
	require.Nil(t, markup)
}

func TestAutoRecapSummarizeUsesGroupLanguageForUIAndModelGeneration(t *testing.T) {
	config := configs.NewTestConfig()()
	config.OpenAI.TokenLimit = 100000
	config.OpenAI.ChatHistoriesRecapTokenLimit = 2000
	config.OpenAI.ChatHistoriesSummarizationLanguage = "Simplified Chinese"

	testLogger, err := lib.NewLogger()(lib.NewLoggerParams{Configs: config})
	require.NoError(t, err)

	entClient, err := datastore.NewEnt()(datastore.NewEntParams{
		Lifecycle: tutils.NewEmtpyLifecycle(),
		Configs:   config,
	})
	require.NoError(t, err)

	i18nLogger, err := logger.NewLogger(zap.WarnLevel, "autorecap-i18n-test", "", nil)
	require.NoError(t, err)

	localizer, err := i18n.NewI18n(
		i18n.WithLocalesDir(filepath.Join("..", "..", "..", "locales")),
		i18n.WithLogger(i18nLogger),
	)
	require.NoError(t, err)

	tgChatsModel, err := tgchats.NewModel()(tgchats.NewModelParams{
		Config: config,
		Ent:    entClient,
		Logger: testLogger,
	})
	require.NoError(t, err)

	tests := []struct {
		name              string
		configureLanguage string
		wantLanguage      string
		wantFoldLabels    []string
	}{
		{
			name:              "configured group language drives UI and recap body",
			configureLanguage: i18n.LanguageTraditionalChinese,
			wantLanguage:      i18n.LanguageTraditionalChinese,
			wantFoldLabels:    []string{"濃縮總結", "詳細總結", "模型資訊"},
		},
		{
			name:              "unconfigured group defaults to English for UI and recap body",
			configureLanguage: "",
			wantLanguage:      i18n.LanguageEnglish,
			wantFoldLabels:    []string{"Condensed summary", "Detailed summary", "Model info"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			chatID := -1000000000000 - xo.RandomInt64()%1000000000
			chatTitle := "AutoRecap Lang Group"

			t.Cleanup(func() {
				_ = tgChatsModel.DeleteOneFeatureFlagByChatID(chatID)
				_, _ = entClient.LogChatHistoriesRecap.Delete().Where(logchathistoriesrecap.ChatID(chatID)).Exec(context.Background())
				_, _ = entClient.SentMessages.Delete().Where(sentmessages.ChatID(chatID)).Exec(context.Background())
			})

			if tt.configureLanguage != "" {
				require.NoError(t, tgChatsModel.SetUILanguage(chatID, telegram.ChatTypeSuperGroup, chatTitle, tt.configureLanguage))
			}

			openAI := &openaimock.MockClient{}
			openAI.GetModelNameReturns("recap-primary")
			openAI.GetSarcasticCondensedModelNameReturns("condensed-primary")
			openAI.SplitContentBasedByTokenLimitationsStub = func(content string, _ int) []string { return []string{content} }
			openAI.SummarizeChatHistoriesReturns(&goopenai.ChatCompletionResponse{
				Model: "recap-primary",
				Choices: []goopenai.ChatCompletionChoice{{
					Message: goopenai.ChatCompletionMessage{Content: "## Topic\n\n- Key point {{tg-ref:1}}"},
				}},
			}, nil)
			openAI.SarcasticCondenseReturns("**Overview**: short summary.", nil)

			chatHistoriesModel, err := chathistories.NewModel()(chathistories.NewModelParams{
				Config: config,
				Logger: testLogger,
				Ent:    entClient,
				OpenAI: openAI,
			})
			require.NoError(t, err)

			t.Cleanup(func() {
				_ = chatHistoriesModel.DeleteAllChatHistoriesByChatID(chatID)
			})

			baseTime := time.Now().Add(-30 * time.Minute)
			for i := 1; i <= 6; i++ {
				require.NoError(t, chatHistoriesModel.SaveOneTelegramChatHistory(&tgbotapi.Message{
					MessageID: i,
					From:      &tgbotapi.User{ID: int64(100 + i), FirstName: "Member", UserName: fmt.Sprintf("member%d", i)},
					Chat:      &tgbotapi.Chat{ID: chatID, Type: string(telegram.ChatTypeSuperGroup), Title: chatTitle},
					Date:      int(baseTime.Add(time.Duration(i) * time.Minute).Unix()),
					Text:      fmt.Sprintf("discussion message %d", i),
				}))
			}

			var (
				mu           sync.Mutex
				richMarkdown []string
			)

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = r.ParseForm()
				method := path.Base(r.URL.Path)

				w.Header().Set("Content-Type", "application/json")

				switch method {
				case "getChat":
					_, _ = fmt.Fprintf(w, `{"ok":true,"result":{"id":%d,"type":"supergroup","title":%q}}`, chatID, chatTitle)
				case "sendRichMessage":
					var rich struct {
						Markdown string `json:"markdown"`
					}
					if err := json.Unmarshal([]byte(r.PostForm.Get("rich_message")), &rich); err == nil {
						mu.Lock()
						richMarkdown = append(richMarkdown, rich.Markdown)
						mu.Unlock()
					}

					_, _ = fmt.Fprintf(w, `{"ok":true,"result":{"message_id":501,"chat":{"id":%d,"type":"supergroup","title":%q}}}`, chatID, chatTitle)
				default:
					_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
				}
			}))
			t.Cleanup(server.Close)

			botAPI := &tgbotapi.BotAPI{Token: "test-token", Client: server.Client()}
			botAPI.SetAPIEndpoint(server.URL + "/bot%s/%s")

			service := &AutoRecapService{
				logger:        testLogger,
				botService:    &tgbot.BotService{BotAPI: botAPI},
				chathistories: chatHistoriesModel,
				tgchats:       tgChatsModel,
				i18n:          localizer,
				Config:        config,
			}

			service.summarize(chatID, &ent.TelegramChatRecapsOptions{
				AutoRecapRatesPerDay: 4,
				AutoRecapSendMode:    int(tgchat.AutoRecapSendModePublicly),
			}, nil)

			require.Equal(t, 1, openAI.SummarizeChatHistoriesCallCount())
			_, _, detailedLang := openAI.SummarizeChatHistoriesArgsForCall(0)
			assert.Equal(t, tt.wantLanguage, detailedLang)

			require.Equal(t, 1, openAI.SarcasticCondenseCallCount())
			_, _, condensedLang := openAI.SarcasticCondenseArgsForCall(0)
			assert.Equal(t, tt.wantLanguage, condensedLang)

			mu.Lock()
			sent := append([]string(nil), richMarkdown...)
			mu.Unlock()
			require.Len(t, sent, 1)

			for _, label := range tt.wantFoldLabels {
				assert.Contains(t, sent[0], label)
			}

			saved, err := entClient.LogChatHistoriesRecap.Query().
				Where(logchathistoriesrecap.ChatID(chatID)).
				Only(context.Background())
			require.NoError(t, err)
			assert.Equal(t, tt.wantLanguage, saved.Language)
		})
	}
}

var autoRecapButtonCallbackPattern = regexp.MustCompile(`data="(rl:[^"]+)"`)

func TestAutoRecapSummarizePreTranslatesGroupPublicAndExcludesPrivateSubscribers(t *testing.T) {
	config := configs.NewTestConfig()()
	config.OpenAI.TokenLimit = 100000
	config.OpenAI.ChatHistoriesRecapTokenLimit = 2000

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

	i18nLogger, err := logger.NewLogger(zap.WarnLevel, "autorecap-multilingual-i18n-test", "", nil)
	require.NoError(t, err)

	localizer, err := i18n.NewI18n(
		i18n.WithLocalesDir(filepath.Join("..", "..", "..", "locales")),
		i18n.WithLogger(i18nLogger),
	)
	require.NoError(t, err)

	tgChatsModel, err := tgchats.NewModel()(tgchats.NewModelParams{
		Config: config,
		Ent:    entClient,
		Logger: testLogger,
	})
	require.NoError(t, err)

	t.Run("group public auto-recap pre-translates before tg-ref expansion and persists before send while subscriber DM stays buttonless with unsubscribe keyboard", func(t *testing.T) {
		chatID := -1000000000000 - (xo.RandomInt64() & 0x7fffffff)
		subscriberID := 900000 + (xo.RandomInt64() & 0x7fff)
		chatTitle := "Multilingual AutoRecap Group"

		openAI := &openaimock.MockClient{}
		openAI.GetModelNameReturns("recap-primary")
		openAI.GetSarcasticCondensedModelNameReturns("condensed-primary")
		openAI.GetRecapTranslationModelNameReturns("gemini-3.5-flash-lite")
		openAI.SplitContentBasedByTokenLimitationsStub = func(content string, _ int) []string { return []string{content} }
		openAI.SummarizeChatHistoriesReturns(&goopenai.ChatCompletionResponse{
			Model: "recap-primary",
			Choices: []goopenai.ChatCompletionChoice{{
				Message: goopenai.ChatCompletionMessage{Content: "## Release\n\n- Deployed version 2 {{tg-ref:1}}"},
			}},
		}, nil)
		openAI.SarcasticCondenseReturns("**Overview**: Smooth release.", nil)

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
					Condensed:      "**總覽**：順利上線。",
					DetailedParts:  []string{"## 發布\n\n- 已部署第 2 版 {{tg-ref:1}}"},
				}, nil
			case i18n.LanguageSimplifiedChinese:
				return &openai.RecapTranslationResult{
					TargetLanguage: req.TargetLanguage,
					Condensed:      "**总览**：顺利上线。",
					DetailedParts:  []string{"## 发布\n\n- 已部署第 2 版 {{tg-ref:1}}"},
				}, nil
			default:
				return nil, fmt.Errorf("unexpected target language %q", req.TargetLanguage)
			}
		}

		chatHistoriesModel, err := chathistories.NewModel()(chathistories.NewModelParams{
			Config: config,
			Logger: testLogger,
			Ent:    entClient,
			OpenAI: openAI,
		})
		require.NoError(t, err)

		t.Cleanup(func() {
			_ = tgChatsModel.DeleteOneFeatureFlagByChatID(chatID)
			_ = chatHistoriesModel.DeleteAllChatHistoriesByChatID(chatID)
			_ = chatHistoriesModel.DeleteAllRecapLanguageVariantsByChatID(chatID)
			_ = chatHistoriesModel.DeleteAllRecapLanguageVariantsByChatID(subscriberID)
			_, _ = entClient.LogChatHistoriesRecap.Delete().Where(logchathistoriesrecap.ChatID(chatID)).Exec(context.Background())
			_, _ = entClient.SentMessages.Delete().Where(sentmessages.ChatIDIn(chatID, subscriberID)).Exec(context.Background())
		})

		baseTime := time.Now().Add(-30 * time.Minute)
		for i := 1; i <= 6; i++ {
			require.NoError(t, chatHistoriesModel.SaveOneTelegramChatHistory(&tgbotapi.Message{
				MessageID: i,
				From:      &tgbotapi.User{ID: int64(100 + i), FirstName: "Member", UserName: fmt.Sprintf("member%d", i)},
				Chat:      &tgbotapi.Chat{ID: chatID, Type: string(telegram.ChatTypeSuperGroup), Title: chatTitle},
				Date:      int(baseTime.Add(time.Duration(i) * time.Minute).Unix()),
				Text:      fmt.Sprintf("release message %d", i),
			}))
		}

		type sentRich struct {
			chatID      int64
			markdown    string
			replyMarkup string
			persistedOK bool
		}

		var (
			mu   sync.Mutex
			sent []sentRich
		)

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			method := path.Base(r.URL.Path)

			w.Header().Set("Content-Type", "application/json")

			switch method {
			case "getMe":
				_, _ = w.Write([]byte(`{"ok":true,"result":{"id":999,"is_bot":true,"first_name":"TestBot","username":"test_bot"}}`))
			case "getWebhookInfo":
				_, _ = w.Write([]byte(`{"ok":true,"result":{}}`))
			case "getChat":
				_, _ = fmt.Fprintf(w, `{"ok":true,"result":{"id":%d,"type":"supergroup","title":%q}}`, chatID, chatTitle)
			case "sendRichMessage":
				targetID, _ := strconv.ParseInt(r.PostForm.Get("chat_id"), 10, 64)
				var rich struct {
					Markdown string `json:"markdown"`
				}
				_ = json.Unmarshal([]byte(r.PostForm.Get("rich_message")), &rich)

				persistedOK := false
				if match := autoRecapButtonCallbackPattern.FindStringSubmatch(rich.Markdown); len(match) == 2 {
					if tok, _, ok := chathistories.ParseRecapLanguageCallbackData(match[1]); ok {
						// Verify Postgres persistence ALREADY finished BEFORE Telegram send.
						_, found, findErr := chatHistoriesModel.FindRecapLanguageVariantsByToken(context.Background(), tok)
						persistedOK = findErr == nil && found
					}
				}

				mu.Lock()
				sent = append(sent, sentRich{
					chatID:      targetID,
					markdown:    rich.Markdown,
					replyMarkup: r.PostForm.Get("reply_markup"),
					persistedOK: persistedOK,
				})
				mu.Unlock()

				chatTypeStr := "supergroup"
				if targetID == subscriberID {
					chatTypeStr = "private"
				}
				_, _ = fmt.Fprintf(w, `{"ok":true,"result":{"message_id":501,"chat":{"id":%d,"type":%q,"title":%q}}}`, targetID, chatTypeStr, chatTitle)
			default:
				_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
			}
		}))
		t.Cleanup(server.Close)

		botService, err := tgbot.NewBotService(
			tgbot.WithToken("test-token"),
			tgbot.WithAPIEndpoint(server.URL),
			tgbot.WithLogger(testLogger),
			tgbot.WithRueidisClient(redisClient.Client),
		)
		require.NoError(t, err)

		service := &AutoRecapService{
			logger:        testLogger,
			botService:    botService,
			chathistories: chatHistoriesModel,
			tgchats:       tgChatsModel,
			i18n:          localizer,
			Config:        config,
		}

		service.summarize(chatID, &ent.TelegramChatRecapsOptions{
			AutoRecapRatesPerDay: 4,
			AutoRecapSendMode:    int(tgchat.AutoRecapSendModePublicly),
		}, []*ent.TelegramChatAutoRecapsSubscribers{
			{ChatID: chatID, UserID: subscriberID},
		})

		require.Equal(t, 2, openAI.TranslateRecapCallCount())

		for _, req := range translateReqs {
			require.Len(t, req.DetailedParts, 1)
			assert.Contains(t, req.DetailedParts[0], "{{tg-ref:1}}")
			assert.NotContains(t, req.DetailedParts[0], "https://t.me/")
		}

		mu.Lock()
		deliveries := append([]sentRich(nil), sent...)
		mu.Unlock()
		require.Len(t, deliveries, 2)

		var groupMsg, dmMsg sentRich

		for _, d := range deliveries {
			switch d.chatID {
			case chatID:
				groupMsg = d
			case subscriberID:
				dmMsg = d
			}
		}

		// Group copy: has cycling button persisted BEFORE send, resolved link, no external reply_markup.
		chatPath := strings.TrimPrefix(strconv.FormatInt(chatID, 10), "-100")
		expectedLink := fmt.Sprintf("[1](https://t.me/c/%s/1)", chatPath)

		assert.Contains(t, groupMsg.markdown, "<tg-button-row align=\"left\">")
		assert.Contains(t, groupMsg.markdown, expectedLink)
		assert.Contains(t, groupMsg.markdown, "Translation model:")
		assert.Empty(t, groupMsg.replyMarkup)
		assert.True(t, groupMsg.persistedOK, "variants must be persisted in Postgres before sending the group message")

		// Verify translated variants in DB also preserve the resolved supergroup message link.
		match := autoRecapButtonCallbackPattern.FindStringSubmatch(groupMsg.markdown)
		require.Len(t, match, 2)
		tok, nextLang, ok := chathistories.ParseRecapLanguageCallbackData(match[1])
		require.True(t, ok)
		assert.Equal(t, i18n.LanguageTraditionalChinese, nextLang)

		loaded, found, err := chatHistoriesModel.FindRecapLanguageVariantsByToken(context.Background(), tok)
		require.NoError(t, err)
		require.True(t, found)
		assert.Contains(t, loaded.Variants[i18n.LanguageTraditionalChinese], expectedLink)
		assert.Contains(t, loaded.Variants[i18n.LanguageSimplifiedChinese], expectedLink)

		// Private subscriber DM: NO cycling button, preserves unsubscribe inline keyboard, zero DB variants for subscriber.
		assert.NotContains(t, dmMsg.markdown, "<tg-button-row")
		assert.Contains(t, dmMsg.replyMarkup, "Unsubscribe")

		subVariantCount, err := entClient.RecapLanguageVariants.Query().
			Where(recaplanguagevariants.ChatIDEQ(subscriberID)).
			Count(context.Background())
		require.NoError(t, err)
		assert.Zero(t, subVariantCount)
	})

	t.Run("private-only auto-recap mode skips pre-translation and persists zero variants", func(t *testing.T) {
		chatID := -1000000000000 - (xo.RandomInt64() & 0x7fffffff)
		subscriberID := 950000 + (xo.RandomInt64() & 0x7fff)
		chatTitle := "Private-Only AutoRecap Group"

		openAI := &openaimock.MockClient{}
		openAI.GetModelNameReturns("recap-primary")
		openAI.GetSarcasticCondensedModelNameReturns("condensed-primary")
		openAI.SplitContentBasedByTokenLimitationsStub = func(content string, _ int) []string { return []string{content} }
		openAI.SummarizeChatHistoriesReturns(&goopenai.ChatCompletionResponse{
			Model: "recap-primary",
			Choices: []goopenai.ChatCompletionChoice{{
				Message: goopenai.ChatCompletionMessage{Content: "## Private\n\n- Internal update {{tg-ref:1}}"},
			}},
		}, nil)
		openAI.SarcasticCondenseReturns("**Overview**: Private only.", nil)

		chatHistoriesModel, err := chathistories.NewModel()(chathistories.NewModelParams{
			Config: config,
			Logger: testLogger,
			Ent:    entClient,
			OpenAI: openAI,
		})
		require.NoError(t, err)

		t.Cleanup(func() {
			_ = tgChatsModel.DeleteOneFeatureFlagByChatID(chatID)
			_ = chatHistoriesModel.DeleteAllChatHistoriesByChatID(chatID)
			_ = chatHistoriesModel.DeleteAllRecapLanguageVariantsByChatID(chatID)
			_ = chatHistoriesModel.DeleteAllRecapLanguageVariantsByChatID(subscriberID)
			_, _ = entClient.LogChatHistoriesRecap.Delete().Where(logchathistoriesrecap.ChatID(chatID)).Exec(context.Background())
			_, _ = entClient.SentMessages.Delete().Where(sentmessages.ChatIDIn(chatID, subscriberID)).Exec(context.Background())
		})

		baseTime := time.Now().Add(-30 * time.Minute)
		for i := 1; i <= 6; i++ {
			require.NoError(t, chatHistoriesModel.SaveOneTelegramChatHistory(&tgbotapi.Message{
				MessageID: i,
				From:      &tgbotapi.User{ID: int64(100 + i), FirstName: "Member", UserName: fmt.Sprintf("member%d", i)},
				Chat:      &tgbotapi.Chat{ID: chatID, Type: string(telegram.ChatTypeSuperGroup), Title: chatTitle},
				Date:      int(baseTime.Add(time.Duration(i) * time.Minute).Unix()),
				Text:      fmt.Sprintf("private mode message %d", i),
			}))
		}

		var (
			mu          sync.Mutex
			dmMarkdowns []string
			dmMarkups   []string
		)

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			method := path.Base(r.URL.Path)

			w.Header().Set("Content-Type", "application/json")

			switch method {
			case "getMe":
				_, _ = w.Write([]byte(`{"ok":true,"result":{"id":999,"is_bot":true,"first_name":"TestBot","username":"test_bot"}}`))
			case "getWebhookInfo":
				_, _ = w.Write([]byte(`{"ok":true,"result":{}}`))
			case "getChat":
				_, _ = fmt.Fprintf(w, `{"ok":true,"result":{"id":%d,"type":"supergroup","title":%q}}`, chatID, chatTitle)
			case "sendRichMessage":
				var rich struct {
					Markdown string `json:"markdown"`
				}
				_ = json.Unmarshal([]byte(r.PostForm.Get("rich_message")), &rich)

				mu.Lock()
				dmMarkdowns = append(dmMarkdowns, rich.Markdown)
				dmMarkups = append(dmMarkups, r.PostForm.Get("reply_markup"))
				mu.Unlock()

				_, _ = fmt.Fprintf(w, `{"ok":true,"result":{"message_id":601,"chat":{"id":%d,"type":"private"}}}`, subscriberID)
			default:
				_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
			}
		}))
		t.Cleanup(server.Close)

		botService, err := tgbot.NewBotService(
			tgbot.WithToken("test-token"),
			tgbot.WithAPIEndpoint(server.URL),
			tgbot.WithLogger(testLogger),
			tgbot.WithRueidisClient(redisClient.Client),
		)
		require.NoError(t, err)

		service := &AutoRecapService{
			logger:        testLogger,
			botService:    botService,
			chathistories: chatHistoriesModel,
			tgchats:       tgChatsModel,
			i18n:          localizer,
			Config:        config,
		}

		service.summarize(chatID, &ent.TelegramChatRecapsOptions{
			AutoRecapRatesPerDay: 4,
			AutoRecapSendMode:    int(tgchat.AutoRecapSendModeOnlyPrivateSubscriptions),
		}, []*ent.TelegramChatAutoRecapsSubscribers{
			{ChatID: chatID, UserID: subscriberID},
		})

		assert.Zero(t, openAI.TranslateRecapCallCount())

		mu.Lock()
		require.Len(t, dmMarkdowns, 1)
		assert.NotContains(t, dmMarkdowns[0], "<tg-button-row")
		assert.Contains(t, dmMarkups[0], "Unsubscribe")
		mu.Unlock()

		variantCount, err := entClient.RecapLanguageVariants.Query().
			Where(recaplanguagevariants.ChatIDIn(chatID, subscriberID)).
			Count(context.Background())
		require.NoError(t, err)
		assert.Zero(t, variantCount)
	})
}
