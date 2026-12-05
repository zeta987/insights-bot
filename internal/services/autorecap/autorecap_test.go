package autorecap

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"path/filepath"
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
	"github.com/nekomeowww/insights-bot/ent/sentmessages"
	"github.com/nekomeowww/insights-bot/internal/configs"
	"github.com/nekomeowww/insights-bot/internal/datastore"
	"github.com/nekomeowww/insights-bot/internal/lib"
	"github.com/nekomeowww/insights-bot/internal/models/chathistories"
	"github.com/nekomeowww/insights-bot/internal/models/tgchats"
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
