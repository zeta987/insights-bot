package tgbot

import (
	"bytes"
	"errors"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func callbackQueryUpdate(message *tgbotapi.Message) tgbotapi.Update {
	return tgbotapi.Update{
		CallbackQuery: &tgbotapi.CallbackQuery{
			ID:      "query",
			From:    &tgbotapi.User{ID: 42, LanguageCode: "en"},
			Message: message,
		},
	}
}

func TestProcessExceptionErrorEditKeepsReplyMarkupAndParseMode(t *testing.T) {
	l, i := newLanguageTestDeps(t)

	keyboard := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData("On", "on")),
	)
	menu := &tgbotapi.Message{
		MessageID:   9,
		Chat:        &tgbotapi.Chat{ID: -100, Type: "supergroup"},
		Text:        "menu",
		ReplyMarkup: &keyboard,
	}

	tests := []struct {
		name      string
		err       ExceptionError
		markup    *tgbotapi.InlineKeyboardMarkup
		parseMode string
	}{
		{
			name:      "markup and HTML",
			err:       NewExceptionError(errors.New("boom")).WithMessage("<b>failed</b>").WithEdit(menu).WithReplyMarkup(keyboard).WithParseModeHTML(),
			markup:    &keyboard,
			parseMode: tgbotapi.ModeHTML,
		},
		{
			name:   "markup only",
			err:    NewExceptionError(errors.New("boom")).WithMessage("<b>failed</b>").WithEdit(menu).WithReplyMarkup(keyboard),
			markup: &keyboard,
		},
		{
			name: "neither",
			err:  NewExceptionError(errors.New("boom")).WithMessage("<b>failed</b>").WithEdit(menu),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := NewContext(nil, callbackQueryUpdate(menu), l, i, nil)

			resp := processError(c, tt.err)
			edit, ok := resp.(EditMessageResponse)
			require.True(t, ok)
			require.NotNil(t, edit.textConfig)

			assert.Equal(t, int64(-100), edit.textConfig.ChatID)
			assert.Equal(t, 9, edit.textConfig.MessageID)
			assert.Equal(t, "<b>failed</b>", edit.textConfig.Text)
			assert.Equal(t, tt.markup, edit.textConfig.ReplyMarkup)
			assert.Equal(t, tt.parseMode, edit.textConfig.ParseMode)
		})
	}
}

func TestProcessExceptionErrorSkipsAnEditThatChangesNothing(t *testing.T) {
	l, i := newLanguageTestDeps(t)

	keyboard := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData("On", "on")),
	)
	other := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData("Off", "off")),
	)

	// The menu already shows the failure, as after an earlier tap failed the
	// same way; Telegram sends the text without its HTML tags.
	menu := &tgbotapi.Message{
		MessageID:   9,
		Chat:        &tgbotapi.Chat{ID: -100, Type: "supergroup"},
		Text:        "menu\n\nfailed",
		ReplyMarkup: &keyboard,
	}
	c := NewContext(nil, callbackQueryUpdate(menu), l, i, nil)

	resp := processError(c, NewExceptionError(errors.New("boom")).WithMessage("menu\n\n<b>failed</b>").WithEdit(menu).WithReplyMarkup(keyboard).WithParseModeHTML())
	assert.Nil(t, resp)

	// Another text or another keyboard is still edited in.
	resp = processError(c, NewExceptionError(errors.New("boom")).WithMessage("menu\n\n<b>failed again</b>").WithEdit(menu).WithReplyMarkup(keyboard).WithParseModeHTML())
	edit, ok := resp.(EditMessageResponse)
	require.True(t, ok)
	assert.Equal(t, "menu\n\n<b>failed again</b>", edit.textConfig.Text)

	resp = processError(c, NewExceptionError(errors.New("boom")).WithMessage("menu\n\n<b>failed</b>").WithEdit(menu).WithReplyMarkup(other).WithParseModeHTML())
	edit, ok = resp.(EditMessageResponse)
	require.True(t, ok)
	assert.Equal(t, &other, edit.textConfig.ReplyMarkup)
}

func TestEditShowsNothingNew(t *testing.T) {
	keyboard := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData("On", "on")),
	)

	assert.True(t, editShowsNothingNew(&tgbotapi.Message{Text: "done"}, "<b>done</b>", nil))
	assert.True(t, editShowsNothingNew(&tgbotapi.Message{Caption: "done"}, "done", &keyboard), "a message without a keyboard is compared by text")
	assert.True(t, editShowsNothingNew(&tgbotapi.Message{Text: "done", ReplyMarkup: &keyboard}, "done", &keyboard))
	assert.False(t, editShowsNothingNew(&tgbotapi.Message{Text: "done"}, "<b>other</b>", nil))
}

func TestProcessExceptionErrorReplyKeepsReplyMarkupAndParseMode(t *testing.T) {
	l, i := newLanguageTestDeps(t)

	keyboard := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData("Retry", "retry")),
	)

	c := NewContext(nil, messageUpdate(-100, "supergroup", "en"), l, i, nil)

	resp := processError(c, NewExceptionError(errors.New("boom")).
		WithMessage("<b>failed</b>").
		WithReply(c.Update.Message).
		WithReplyMarkup(keyboard).
		WithParseModeHTML())
	message, ok := resp.(MessageResponse)
	require.True(t, ok)
	assert.Equal(t, "<b>failed</b>", message.messageConfig.Text)
	assert.Equal(t, 1, message.messageConfig.ReplyToMessageID)
	assert.Equal(t, keyboard, message.messageConfig.ReplyMarkup)
	assert.Equal(t, tgbotapi.ModeHTML, message.messageConfig.ParseMode)

	// Without them the reply stays plain, as before.
	resp = processError(c, NewExceptionError(errors.New("boom")).WithReply(c.Update.Message))
	message, ok = resp.(MessageResponse)
	require.True(t, ok)
	assert.Equal(t, "Something went wrong", message.messageConfig.Text)
	assert.Nil(t, message.messageConfig.ReplyMarkup)
	assert.Empty(t, message.messageConfig.ParseMode)
}

func TestProcessCallbackQueryOnlyErrorLogsBeforeGatingOnEmptyCallbackQueryID(t *testing.T) {
	t.Run("logs ExceptionError even when CallbackQuery.ID is empty", func(t *testing.T) {
		l, i := newLanguageTestDeps(t)

		var logBuf bytes.Buffer

		l.LogrusLogger.SetOutput(&logBuf)

		c := NewContext(nil, tgbotapi.Update{
			CallbackQuery: &tgbotapi.CallbackQuery{
				ID:   "",
				From: &tgbotapi.User{ID: 42, LanguageCode: "en"},
				Message: &tgbotapi.Message{
					MessageID: 0,
					Chat:      &tgbotapi.Chat{ID: -100123, Type: "supergroup"},
				},
				Data: "rl:tok123:zh-TW",
			},
		}, l, i, nil)
		c.SetUpdateExtras(UpdateExtras{CallbackEphemeralMessageID: 9001})

		resp := processError(c, NewExceptionError(errors.New("db exploded")).WithMessage("failed"))
		assert.Nil(t, resp)
		assert.Contains(t, logBuf.String(), "encountered an exception error: db exploded")
	})

	t.Run("logs unknown error even when CallbackQuery.ID is empty", func(t *testing.T) {
		l, i := newLanguageTestDeps(t)

		var logBuf bytes.Buffer

		l.LogrusLogger.SetOutput(&logBuf)

		c := NewContext(nil, tgbotapi.Update{
			CallbackQuery: &tgbotapi.CallbackQuery{
				ID:   "",
				From: &tgbotapi.User{ID: 42, LanguageCode: "en"},
				Message: &tgbotapi.Message{
					MessageID: 0,
					Chat:      &tgbotapi.Chat{ID: -100123, Type: "supergroup"},
				},
				Data: "rl:tok123:zh-TW",
			},
		}, l, i, nil)
		c.SetUpdateExtras(UpdateExtras{CallbackEphemeralMessageID: 9001})

		resp := processError(c, errors.New("unexpected panic-like error"))
		assert.Nil(t, resp)
		assert.Contains(t, logBuf.String(), "encountered unknown error")
		assert.Contains(t, logBuf.String(), "unexpected panic-like error")
	})

	t.Run("returns CallbackQueryAlertResponse when CallbackQuery.ID is non-empty", func(t *testing.T) {
		l, i := newLanguageTestDeps(t)

		var logBuf bytes.Buffer

		l.LogrusLogger.SetOutput(&logBuf)

		c := NewContext(nil, tgbotapi.Update{
			CallbackQuery: &tgbotapi.CallbackQuery{
				ID:   "cb-non-empty",
				From: &tgbotapi.User{ID: 42, LanguageCode: "en"},
				Message: &tgbotapi.Message{
					MessageID: 0,
					Chat:      &tgbotapi.Chat{ID: -100123, Type: "supergroup"},
				},
				Data: "rl:tok123:zh-TW",
			},
		}, l, i, nil)
		c.SetUpdateExtras(UpdateExtras{CallbackEphemeralMessageID: 9001})

		resp := processError(c, NewExceptionError(errors.New("boom")).WithMessage("try again"))
		cbResp, ok := resp.(CallbackQueryResponse)
		require.True(t, ok)
		assert.Equal(t, "cb-non-empty", cbResp.callbackConfig.CallbackQueryID)
		assert.Equal(t, "try again", cbResp.callbackConfig.Text)
		assert.True(t, cbResp.callbackConfig.ShowAlert)
		assert.Contains(t, logBuf.String(), "encountered an exception error: boom")
	})
}
