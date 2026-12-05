package recap

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"sync"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	goopenai "github.com/sashabaranov/go-openai"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/nekomeowww/insights-bot/ent/logchathistoriesrecap"
	"github.com/nekomeowww/insights-bot/internal/configs"
	"github.com/nekomeowww/insights-bot/internal/datastore"
	"github.com/nekomeowww/insights-bot/internal/lib"
	"github.com/nekomeowww/insights-bot/internal/models/chathistories"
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

func TestExecuteSelectHoursRecapUsesGroupLanguageInGroupAndPrivateMode(t *testing.T) {
	config := configs.NewTestConfig()()
	config.OpenAI.TokenLimit = 100000
	config.OpenAI.ChatHistoriesRecapTokenLimit = 2000
	config.OpenAI.ChatHistoriesRecapReuseEnabled = true
	config.OpenAI.ChatHistoriesSummarizationLanguage = "Simplified Chinese"

	testLogger, err := lib.NewLogger()(lib.NewLoggerParams{Configs: config})
	require.NoError(t, err)

	entClient, err := datastore.NewEnt()(datastore.NewEntParams{
		Lifecycle: tutils.NewEmtpyLifecycle(),
		Configs:   config,
	})
	require.NoError(t, err)

	tests := []struct {
		name               string
		recapMode          tgchat.AutoRecapSendMode
		callbackChatType   telegram.ChatType
		senderLanguageCode string
		groupLanguage      string
		wantLanguage       string
		wantFoldLabels     []string
	}{
		{
			name:               "manual group recap uses configured group language",
			recapMode:          tgchat.AutoRecapSendModePublicly,
			callbackChatType:   telegram.ChatTypeSuperGroup,
			senderLanguageCode: "en",
			groupLanguage:      i18n.LanguageTraditionalChinese,
			wantLanguage:       i18n.LanguageTraditionalChinese,
			wantFoldLabels:     []string{"濃縮總結", "詳細總結", "模型資訊"},
		},
		{
			name:               "private-mode recap uses target group language instead of private sender language",
			recapMode:          tgchat.AutoRecapSendModeOnlyPrivateSubscriptions,
			callbackChatType:   telegram.ChatTypePrivate,
			senderLanguageCode: "zh-cn",
			groupLanguage:      i18n.LanguageTraditionalChinese,
			wantLanguage:       i18n.LanguageTraditionalChinese,
			wantFoldLabels:     []string{"濃縮總結", "詳細總結", "模型資訊"},
		},
		{
			name:               "unconfigured group defaults to English",
			recapMode:          tgchat.AutoRecapSendModePublicly,
			callbackChatType:   telegram.ChatTypeSuperGroup,
			senderLanguageCode: "zh-cn",
			groupLanguage:      "",
			wantLanguage:       i18n.LanguageEnglish,
			wantFoldLabels:     []string{"Condensed summary", "Detailed summary", "Model info"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			groupChatID := -1000000000000 - xo.RandomInt64()%1000000000

			deliveryChatID := groupChatID
			if tt.callbackChatType == telegram.ChatTypePrivate {
				deliveryChatID = 42
			}

			openAI := &openaimock.MockClient{}
			openAI.GetModelNameReturns("recap-primary")
			openAI.GetSarcasticCondensedModelNameReturns("condensed-primary")
			openAI.SplitContentBasedByTokenLimitationsStub = func(content string, _ int) []string { return []string{content} }
			openAI.SummarizeChatHistoriesReturns(&goopenai.ChatCompletionResponse{
				Model: "recap-primary",
				Choices: []goopenai.ChatCompletionChoice{{
					Message: goopenai.ChatCompletionMessage{Content: "## Topic\n\n- Decision {{tg-ref:1}}"},
				}},
			}, nil)
			openAI.SarcasticCondenseReturns("**Overview**: single paragraph.", nil)

			chatHistoriesModel, err := chathistories.NewModel()(chathistories.NewModelParams{
				Config: config,
				Logger: testLogger,
				Ent:    entClient,
				OpenAI: openAI,
			})
			require.NoError(t, err)

			t.Cleanup(func() {
				_ = chatHistoriesModel.DeleteAllChatHistoriesByChatID(groupChatID)
				_, _ = entClient.LogChatHistoriesRecap.Delete().Where(logchathistoriesrecap.ChatID(groupChatID)).Exec(context.Background())
			})

			baseTime := time.Now().Add(-30 * time.Minute)
			for i := 1; i <= 6; i++ {
				require.NoError(t, chatHistoriesModel.SaveOneTelegramChatHistory(&tgbotapi.Message{
					MessageID: i,
					From:      &tgbotapi.User{ID: int64(200 + i), FirstName: "User", UserName: fmt.Sprintf("user%d", i)},
					Chat:      &tgbotapi.Chat{ID: groupChatID, Type: string(telegram.ChatTypeSuperGroup), Title: "Target Group"},
					Date:      int(baseTime.Add(time.Duration(i) * time.Minute).Unix()),
					Text:      fmt.Sprintf("group message %d", i),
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
				case "sendRichMessage":
					var rich struct {
						Markdown string `json:"markdown"`
					}
					if err := json.Unmarshal([]byte(r.PostForm.Get("rich_message")), &rich); err == nil {
						mu.Lock()
						richMarkdown = append(richMarkdown, rich.Markdown)
						mu.Unlock()
					}

					_, _ = fmt.Fprintf(w, `{"ok":true,"result":{"message_id":701,"chat":{"id":%d,"type":%q}}}`, deliveryChatID, string(tt.callbackChatType))
				default:
					_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
				}
			}))
			t.Cleanup(server.Close)

			botAPI := &tgbotapi.BotAPI{Token: "test-token", Client: server.Client()}
			botAPI.SetAPIEndpoint(server.URL + "/bot%s/%s")

			handlerLogger, err := logger.NewLogger(zap.WarnLevel, "recap-select-hours-test", "", nil)
			require.NoError(t, err)

			callbackMsg := &tgbotapi.Message{
				MessageID: 9,
				Chat:      &tgbotapi.Chat{ID: deliveryChatID, Type: string(tt.callbackChatType), Title: "Target Group"},
			}
			c := tgbot.NewContext(botAPI, tgbotapi.Update{
				CallbackQuery: &tgbotapi.CallbackQuery{
					ID:      "query",
					From:    &tgbotapi.User{ID: 42, FirstName: "Alice", LanguageCode: tt.senderLanguageCode},
					Message: callbackMsg,
				},
			}, handlerLogger, newTestLocalizer(t), nil)
			c.SetLanguageResolver(func(chatID int64) string {
				if chatID == groupChatID && tt.groupLanguage != "" {
					return tt.groupLanguage
				}

				return i18n.DefaultUILanguage
			})

			handler := &CallbackQueryHandler{
				logger:        testLogger,
				chatHistories: chatHistoriesModel,
			}

			_, err = handler.executeSelectHoursRecap(c, recap.SelectHourCallbackQueryData{
				ChatID:    groupChatID,
				ChatTitle: "Target Group",
				Hour:      1,
				RecapMode: tt.recapMode,
			}, callbackMsg.MessageID, nil)
			require.NoError(t, err)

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
				Where(logchathistoriesrecap.ChatID(groupChatID)).
				Only(context.Background())
			require.NoError(t, err)
			assert.Equal(t, tt.wantLanguage, saved.Language)
		})
	}
}
