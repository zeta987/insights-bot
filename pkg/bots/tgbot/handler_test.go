package tgbot

import (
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
