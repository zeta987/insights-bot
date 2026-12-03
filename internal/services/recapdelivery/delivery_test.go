package recapdelivery

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/nekomeowww/insights-bot/internal/models/chathistories"
	"github.com/nekomeowww/insights-bot/internal/thirdparty/openai"
	"github.com/nekomeowww/insights-bot/pkg/bots/tgbot"
	"github.com/nekomeowww/insights-bot/pkg/i18n"
	"github.com/nekomeowww/insights-bot/pkg/logger"
)

type fakeSender struct {
	richConfigs []tgbot.RichMessageConfig
	richErrors  []error
	plain       []tgbotapi.MessageConfig
	plainErrors []error
	nextID      int
}

func (f *fakeSender) SendRichMessage(config tgbot.RichMessageConfig) (tgbotapi.Message, error) {
	f.richConfigs = append(f.richConfigs, config)
	index := len(f.richConfigs) - 1
	if index < len(f.richErrors) && f.richErrors[index] != nil {
		return tgbotapi.Message{}, f.richErrors[index]
	}

	return f.nextMessage(config.ChatID), nil
}

func (f *fakeSender) Send(chattable tgbotapi.Chattable) (tgbotapi.Message, error) {
	config, ok := chattable.(tgbotapi.MessageConfig)
	if !ok {
		return tgbotapi.Message{}, errors.New("unexpected chattable type")
	}

	f.plain = append(f.plain, config)
	index := len(f.plain) - 1
	if index < len(f.plainErrors) && f.plainErrors[index] != nil {
		return tgbotapi.Message{}, f.plainErrors[index]
	}

	return f.nextMessage(config.ChatID), nil
}

func (f *fakeSender) nextMessage(chatID int64) tgbotapi.Message {
	f.nextID++
	return tgbotapi.Message{
		MessageID: f.nextID,
		Chat:      &tgbotapi.Chat{ID: chatID},
	}
}

func TestSendRichRecapParts(t *testing.T) {
	sender := &fakeSender{}
	keyboard := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData("vote", "vote")),
	)

	messages, err := SendRichRecapParts(sender, Config{
		ChatID:           -100123,
		Parts:            []string{"first", "second"},
		ReplyToMessageID: 77,
		ReplyMarkup:      &keyboard,
	})
	require.NoError(t, err)
	require.Len(t, messages, 2)
	require.Len(t, sender.richConfigs, 2)
	assert.Empty(t, sender.plain)

	first := sender.richConfigs[0]
	require.NotNil(t, first.ReplyParameters)
	assert.Equal(t, 77, first.ReplyParameters.MessageID)
	assert.Same(t, &keyboard, first.ReplyMarkup)

	second := sender.richConfigs[1]
	require.NotNil(t, second.ReplyParameters)
	assert.Equal(t, messages[0].MessageID, second.ReplyParameters.MessageID)
	assert.Nil(t, second.ReplyMarkup)
}

func TestSendRichRecapPartsWithoutReplyMarkupSendsNoKeyboard(t *testing.T) {
	sender := &fakeSender{}

	_, err := SendRichRecapParts(sender, Config{ChatID: -100123, Parts: []string{"first", "second"}})
	require.NoError(t, err)
	require.Len(t, sender.richConfigs, 2)

	for _, config := range sender.richConfigs {
		assert.Nil(t, config.ReplyMarkup)
	}
}

func TestSendRichRecapPartsWithoutReplyMarkupSendsNoKeyboardInPlainFallback(t *testing.T) {
	sender := &fakeSender{
		richErrors: []error{&tgbotapi.Error{
			Code:    400,
			Message: "Bad Request: can't parse entities: malformed markdown",
		}},
	}

	_, err := SendRichRecapParts(sender, Config{ChatID: -100123, Parts: []string{"**first**", "**second**"}})
	require.NoError(t, err)
	require.Len(t, sender.plain, 2)

	for _, config := range sender.plain {
		assert.Nil(t, config.ReplyMarkup)
	}
}

func TestSendRichRecapPartsFallsBackToPlainTextForFormattingBadRequest(t *testing.T) {
	sender := &fakeSender{
		richErrors: []error{&tgbotapi.Error{
			Code:    400,
			Message: "Bad Request: can't parse rich message: unsupported markdown block",
		}},
	}
	keyboard := tgbotapi.NewInlineKeyboardMarkup()
	rich := "# Recap\n\n<details><summary>詳細總結</summary>\n\nSee [1](https://t.me/c/123/45).\n\n</details>"

	messages, err := SendRichRecapParts(sender, Config{
		ChatID:           123,
		Parts:            []string{rich},
		ReplyToMessageID: 9,
		ReplyMarkup:      &keyboard,
	})
	require.NoError(t, err)
	require.Len(t, messages, 1)
	require.Len(t, sender.richConfigs, 1)
	require.Len(t, sender.plain, 1)

	plain := sender.plain[0]
	assert.Empty(t, plain.ParseMode)
	assert.Equal(t, 9, plain.ReplyToMessageID)
	assert.Equal(t, keyboard, plain.ReplyMarkup)
	assert.NotContains(t, plain.Text, "<details>")
	assert.NotContains(t, plain.Text, "</details>")
	assert.Contains(t, plain.Text, "1 (https://t.me/c/123/45)")
}

func TestSendRichRecapPartsFallsBackForEntityParseErrorWithPlainFormatting(t *testing.T) {
	sender := &fakeSender{
		richErrors: []error{&tgbotapi.Error{
			Code:    400,
			Message: "Bad Request: can't parse entities: malformed markdown",
		}},
	}
	rich := "## Recap\n\n<details><summary>詳細總結</summary>\n\n**Bold** _italic_ ~~removed~~ `code` [1](https://t.me/c/123/45)\\!\n\n</details>"

	_, err := SendRichRecapParts(sender, Config{ChatID: 123, Parts: []string{rich}})
	require.NoError(t, err)
	require.Len(t, sender.plain, 1)
	assert.Equal(
		t,
		"Recap\n\n詳細總結\n\nBold italic removed code 1 (https://t.me/c/123/45)!",
		sender.plain[0].Text,
	)
}

func TestSendRichRecapPartsInvokesBeforeSendForRichAndFallbackAttempts(t *testing.T) {
	sender := &fakeSender{
		richErrors: []error{&tgbotapi.Error{
			Code:    400,
			Message: "Bad Request: can't parse rich message markdown",
		}},
	}
	callCount := 0

	_, err := SendRichRecapParts(sender, Config{
		ChatID: 123,
		Parts:  []string{"fallback"},
		BeforeSend: func() {
			callCount++
		},
	})
	require.NoError(t, err)
	assert.Equal(t, 2, callCount)
}

func TestSendRichRecapPartsDoesNotFallbackForOtherTelegramErrors(t *testing.T) {
	tests := []struct {
		name string
		err  error
	}{
		{
			name: "server error",
			err:  &tgbotapi.Error{Code: 500, Message: "Internal Server Error"},
		},
		{
			name: "non-format bad request",
			err:  &tgbotapi.Error{Code: 400, Message: "Bad Request: chat not found"},
		},
		{
			name: "invalid chat identifier",
			err:  &tgbotapi.Error{Code: 400, Message: "Bad Request: invalid chat_id"},
		},
		{
			name: "invalid rich reply parameters",
			err:  &tgbotapi.Error{Code: 400, Message: "Bad Request: invalid reply parameters for rich message"},
		},
		{
			name: "malformed reply markup payload",
			err:  &tgbotapi.Error{Code: 400, Message: "Bad Request: failed to parse reply_markup JSON"},
		},
		{
			name: "bare parse error without formatting context",
			err:  &tgbotapi.Error{Code: 400, Message: "Bad Request: parse error"},
		},
		{
			name: "network error",
			err:  errors.New("request timed out"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sender := &fakeSender{richErrors: []error{tt.err}}

			messages, err := SendRichRecapParts(sender, Config{ChatID: 123, Parts: []string{"recap"}})
			require.ErrorIs(t, err, tt.err)
			assert.Empty(t, messages)
			assert.Empty(t, sender.plain)
		})
	}
}

func TestSendRichRecapPartsUsesPlainTextForRemainingPartsAfterFallback(t *testing.T) {
	sender := &fakeSender{
		richErrors: []error{&tgbotapi.Error{
			Code:    400,
			Message: "Bad Request: can't parse entities: malformed markdown",
		}},
	}

	messages, err := SendRichRecapParts(sender, Config{
		ChatID: 123,
		Parts:  []string{"**first**", "**second**"},
	})
	require.NoError(t, err)
	require.Len(t, messages, 2)
	require.Len(t, sender.richConfigs, 1)
	require.Len(t, sender.plain, 2)
	assert.Equal(t, "first", sender.plain[0].Text)
	assert.Equal(t, "second", sender.plain[1].Text)
	assert.Equal(t, messages[0].MessageID, sender.plain[1].ReplyToMessageID)
}

func TestSendRichRecapPartsFallsBackToPlainTextWhenRichMessageIsTooLong(t *testing.T) {
	sender := &fakeSender{
		richErrors: []error{&tgbotapi.Error{
			Code:    400,
			Message: "Bad Request: message is too long",
		}},
	}

	messages, err := SendRichRecapParts(sender, Config{ChatID: 123, Parts: []string{"**recap 🧾**"}})
	require.NoError(t, err)
	require.Len(t, messages, 1)
	require.Len(t, sender.richConfigs, 1)
	require.Len(t, sender.plain, 1)
	assert.Equal(t, "recap 🧾", sender.plain[0].Text)
}

func TestSendRichRecapPartsResplitsPlainFallbackWhenTelegramReportsTooLong(t *testing.T) {
	sender := &fakeSender{
		richErrors: []error{&tgbotapi.Error{
			Code:    400,
			Message: "Bad Request: can't parse entities: malformed markdown",
		}},
		plainErrors: []error{&tgbotapi.Error{
			Code:    400,
			Message: "Bad Request: message is too long",
		}},
	}
	text := strings.Repeat("a", 3000) + " " + strings.Repeat("b", 500)

	messages, err := SendRichRecapParts(sender, Config{ChatID: 123, Parts: []string{text}})
	require.NoError(t, err)
	require.Len(t, sender.plain, 3)
	require.Len(t, messages, 2)
	assert.Equal(t, text, sender.plain[0].Text)
	for _, config := range sender.plain[1:] {
		assert.LessOrEqual(t, tgbot.MessageLengthInUTF16Units(config.Text), tgbot.MessageLengthLimit/2)
	}
	assert.Equal(t, text, sender.plain[1].Text+sender.plain[2].Text)
	assert.Equal(t, messages[0].MessageID, sender.plain[2].ReplyToMessageID)
}

func TestSendRichRecapPartsDoesNotResplitPlainFallbackForOtherErrors(t *testing.T) {
	plainErr := &tgbotapi.Error{Code: 400, Message: "Bad Request: chat not found"}
	sender := &fakeSender{
		richErrors: []error{&tgbotapi.Error{
			Code:    400,
			Message: "Bad Request: can't parse entities: malformed markdown",
		}},
		plainErrors: []error{plainErr},
	}

	messages, err := SendRichRecapParts(sender, Config{ChatID: 123, Parts: []string{"recap"}})
	require.ErrorIs(t, err, plainErr)
	assert.Empty(t, messages)
	require.Len(t, sender.plain, 1)
}

func TestSendRichRecapPartsSplitsPlainTextFallbackAndRepliesToFirstMessage(t *testing.T) {
	sender := &fakeSender{
		richErrors: []error{&tgbotapi.Error{
			Code:    400,
			Message: "Bad Request: invalid rich message markdown",
		}},
	}
	rich := "<details><summary>詳細總結</summary>\n\n" + strings.Repeat("界", tgbot.MessageLengthLimit+10) + "\n\n</details>"

	messages, err := SendRichRecapParts(sender, Config{ChatID: 123, Parts: []string{rich}})
	require.NoError(t, err)
	require.Len(t, sender.plain, 2)
	assert.Len(t, messages, 2)
	for _, config := range sender.plain {
		assert.LessOrEqual(t, tgbot.MessageLengthInUTF16Units(config.Text), tgbot.MessageLengthLimit)
	}
	assert.Zero(t, sender.plain[0].ReplyToMessageID)
	assert.Equal(t, messages[0].MessageID, sender.plain[1].ReplyToMessageID)
}

// newTestLocale returns a recap locale backed by the repository locales.
func newTestLocale(t *testing.T, language string) chathistories.RecapLocale {
	t.Helper()

	l, err := logger.NewLogger(zap.WarnLevel, "recapdelivery-test", "", nil)
	require.NoError(t, err)

	localizer, err := i18n.NewI18n(i18n.WithLocalesDir(filepath.Join("..", "..", "..", "locales")), i18n.WithLogger(l))
	require.NoError(t, err)

	return chathistories.NewRecapLocale(localizer, language)
}

func TestRichRecapSummaryFallsBackToCompleteSegmentedPlainText(t *testing.T) {
	expected := map[string][]string{
		i18n.LanguageEnglish: {
			"Chat recap: TG BOT 測試",
			"TestUser(測試...) requested a 1-hour recap",
			"Condensed summary\n\n測試摘要\n\n- 觸發方式：/recap",
			"Detailed summary\n\n討論內容",
			"Model info\n\n- Condensed summary: condensedModel\n- Detailed summary: detailModel\n- Check model: checkModel",
			"Check model: checkModel",
		},
		i18n.LanguageTraditionalChinese: {
			"【TG BOT 測試】聊天回顧",
			"使用者 TestUser(測試...) 發起 1 小時總結",
			"濃縮總結\n\n測試摘要\n\n- 觸發方式：/recap",
			"詳細總結\n\n討論內容",
			"模型資訊\n\n- 濃縮總結：condensedModel\n- 詳細總結：detailModel\n- 校對模型：checkModel",
			"校對模型：checkModel",
		},
	}

	for _, language := range []string{i18n.LanguageEnglish, i18n.LanguageTraditionalChinese} {
		t.Run(language, func(t *testing.T) {
			sender := &fakeSender{
				richErrors: []error{&tgbotapi.Error{
					Code:    400,
					Message: "Bad Request: invalid rich message markdown",
				}},
			}
			keyboard := tgbotapi.NewInlineKeyboardMarkup(
				tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData("vote", "vote")),
			)
			summary := chathistories.BuildRichRecapSummary(chathistories.RichRecapSummaryConfig{
				Locale:           newTestLocale(t, language),
				Title:            "TG BOT 測試",
				Hours:            1,
				InitiatorName:    "TestUser(測試...)",
				InitiatorUserID:  42,
				CondensedSummary: "### 測試摘要\n\n- **觸發方式**：/recap",
				CondensedTrace: &openai.CondensedExecutionTrace{
					Generation: openai.GenerationModelExecutionTrace{PrimaryModel: "condensedModel"},
					Check: openai.ConditionalModelExecutionTrace{
						Generation: openai.GenerationModelExecutionTrace{PrimaryModel: "checkModel"},
					},
				},
				RecapTrace: &openai.RecapExecutionTrace{
					Generation: openai.GenerationModelExecutionTrace{PrimaryModel: "detailModel"},
				},
			})
			detail := "## 討論內容\n\n" +
				strings.Repeat("這是需要分段的詳細內容。", 500) +
				"\n\n參考 [1](https://t.me/c/123/45)。"
			parts := chathistories.ComposeRichRecapMessages(summary, []string{detail})

			messages, err := SendRichRecapParts(sender, Config{
				ChatID:           123,
				Parts:            parts,
				ReplyToMessageID: 9,
				ReplyMarkup:      &keyboard,
			})

			require.NoError(t, err)
			require.GreaterOrEqual(t, len(sender.plain), 2)
			require.Len(t, messages, len(sender.plain))
			require.Len(t, sender.richConfigs, 1)

			plainTexts := make([]string, 0, len(sender.plain))
			for index, config := range sender.plain {
				plainTexts = append(plainTexts, config.Text)

				require.LessOrEqual(t, tgbot.MessageLengthInUTF16Units(config.Text), tgbot.MessageLengthLimit)

				if index == 0 {
					require.Equal(t, keyboard, config.ReplyMarkup)
					require.Equal(t, 9, config.ReplyToMessageID)

					continue
				}

				require.Nil(t, config.ReplyMarkup)
				require.Equal(t, messages[0].MessageID, config.ReplyToMessageID)
			}

			plain := strings.Join(plainTexts, "\n")
			want := expected[language]
			require.Contains(t, plain, want[0])
			require.Contains(t, plain, want[1])
			require.NotContains(t, plain, "tg://user")
			require.Contains(t, plain, want[2])
			require.Contains(t, plain, want[3])
			require.Contains(t, plain, want[4])
			require.True(t, strings.HasSuffix(plain, want[5]), plain)
			require.NotContains(t, plain, "> ")
			require.NotContains(t, plain, "<details")
			require.NotContains(t, plain, "</details>")
			require.NotContains(t, plain, "summary>")
			require.NotContains(t, plain, "\n\n\n")
			require.Contains(t, plain, "1 (https://t.me/c/123/45)")
		})
	}
}
