package tgbot

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/stretchr/testify/require"
)

func TestBotSendRichMessageReturnsTelegramMessage(t *testing.T) {
	type capturedRequest struct {
		path   string
		values url.Values
	}

	requests := make(chan capturedRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		requests <- capturedRequest{path: r.URL.Path, values: r.PostForm}

		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":42,"date":1710000000,"chat":{"id":-100123,"type":"supergroup"}}}`)
	}))
	t.Cleanup(server.Close)

	botAPI := &tgbotapi.BotAPI{Token: "test-token", Client: server.Client()}
	botAPI.SetAPIEndpoint(server.URL + "/bot%s/%s")
	bot := &Bot{BotAPI: botAPI}

	message, err := bot.SendRichMessage(RichMessageConfig{
		ChatID:   -100123,
		Markdown: "# Recap\n\nRich details",
	})
	require.NoError(t, err)
	require.Equal(t, 42, message.MessageID)
	require.Equal(t, int64(-100123), message.Chat.ID)

	request := <-requests
	require.Equal(t, "/bottest-token/sendRichMessage", request.path)
	require.Equal(t, "-100123", request.values.Get("chat_id"))
	require.JSONEq(t, `{"markdown":"# Recap\n\nRich details"}`, request.values.Get("rich_message"))
}

func TestBotSendRichMessageReturnsTelegramBadRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"ok":false,"error_code":400,"description":"Bad Request: can't parse rich message"}`)
	}))
	t.Cleanup(server.Close)

	botAPI := &tgbotapi.BotAPI{Token: "test-token", Client: server.Client()}
	botAPI.SetAPIEndpoint(server.URL + "/bot%s/%s")
	bot := &Bot{BotAPI: botAPI}

	message, err := bot.SendRichMessage(RichMessageConfig{
		ChatID:   -100123,
		Markdown: "invalid markdown",
	})
	require.Error(t, err)
	require.Empty(t, message)

	var telegramError *tgbotapi.Error
	require.ErrorAs(t, err, &telegramError)
	require.Equal(t, http.StatusBadRequest, telegramError.Code)
	require.Equal(t, "Bad Request: can't parse rich message", telegramError.Message)
}

func TestBotSendRichMessageIncludesReplyOptions(t *testing.T) {
	requests := make(chan url.Values, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		requests <- r.PostForm

		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":43,"date":1710000000,"chat":{"id":-100123,"type":"supergroup"}}}`)
	}))
	t.Cleanup(server.Close)

	botAPI := &tgbotapi.BotAPI{Token: "test-token", Client: server.Client()}
	botAPI.SetAPIEndpoint(server.URL + "/bot%s/%s")
	bot := &Bot{BotAPI: botAPI}
	replyMarkup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("Vote", "vote:up"),
		),
	)

	_, err := bot.SendRichMessage(RichMessageConfig{
		ChatID:   -100123,
		Markdown: "# Recap",
		ReplyParameters: &RichMessageReplyParameters{
			MessageID:                7,
			ChatID:                   -100456,
			AllowSendingWithoutReply: true,
		},
		ReplyMarkup:         &replyMarkup,
		DisableNotification: true,
	})
	require.NoError(t, err)

	values := <-requests
	require.JSONEq(t, `{"message_id":7,"chat_id":-100456,"allow_sending_without_reply":true}`, values.Get("reply_parameters"))
	require.JSONEq(t, `{"inline_keyboard":[[{"text":"Vote","callback_data":"vote:up"}]]}`, values.Get("reply_markup"))
	require.Equal(t, "true", values.Get("disable_notification"))
}

func TestBotServiceSendRichMessageReturnsTelegramMessage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":44,"date":1710000000,"chat":{"id":-100123,"type":"supergroup"}}}`)
	}))
	t.Cleanup(server.Close)

	botAPI := &tgbotapi.BotAPI{Token: "test-token", Client: server.Client()}
	botAPI.SetAPIEndpoint(server.URL + "/bot%s/%s")
	service := &BotService{BotAPI: botAPI}

	message, err := service.SendRichMessage(RichMessageConfig{
		ChatID:   -100123,
		Markdown: "# Recap",
	})
	require.NoError(t, err)
	require.Equal(t, 44, message.MessageID)
}

func TestBotSendRichMessageWithEphemeralCallbackReplyOmitsChatIDAndCapturesEphemeralID(t *testing.T) {
	type capturedRequest struct {
		path   string
		values url.Values
	}

	requests := make(chan capturedRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		requests <- capturedRequest{path: r.URL.Path, values: r.PostForm}

		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":0,"date":1710000000,"chat":{"id":-100123,"type":"supergroup"},"ephemeral_message_id":9007199254740991,"receiver_user":{"id":42,"is_bot":false,"first_name":"Alice"}}}`)
	}))
	t.Cleanup(server.Close)

	botAPI := &tgbotapi.BotAPI{Token: "test-token", Client: server.Client()}
	botAPI.SetAPIEndpoint(server.URL + "/bot%s/%s")
	bot := &Bot{BotAPI: botAPI}

	result, err := bot.SendRichMessageWithResult(RichMessageConfig{
		ChatID:   -100123,
		Markdown: "# Translated Recap",
		EphemeralMessageParameters: &EphemeralMessageParameters{
			CallbackQueryID:             "cbq-1",
			ReplaceCallbackQueryMessage: true,
		},
	})
	require.NoError(t, err)
	require.Equal(t, 0, result.Message.MessageID)
	require.NotNil(t, result.Message.Chat)
	require.Equal(t, int64(-100123), result.Message.Chat.ID)
	require.Equal(t, int64(9007199254740991), result.EphemeralMessageID)
	require.NotNil(t, result.ReceiverUser)
	require.Equal(t, int64(42), result.ReceiverUser.ID)

	request := <-requests
	require.Equal(t, "/bottest-token/sendRichMessage", request.path)
	require.False(t, request.values.Has("chat_id"), "chat_id must be omitted when sending an ephemeral callback reply")
	require.JSONEq(t, `{"markdown":"# Translated Recap"}`, request.values.Get("rich_message"))
	require.JSONEq(t, `{"callback_query_id":"cbq-1","replace_callback_query_message":true}`, request.values.Get("ephemeral_message_parameters"))
}

func TestBotServiceSendRichMessageWithExplicitReceiverUserKeepsChatID(t *testing.T) {
	requests := make(chan url.Values, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		requests <- r.PostForm

		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":0,"date":1710000000,"chat":{"id":-100123,"type":"supergroup"},"ephemeral_message_id":777}}`)
	}))
	t.Cleanup(server.Close)

	botAPI := &tgbotapi.BotAPI{Token: "test-token", Client: server.Client()}
	botAPI.SetAPIEndpoint(server.URL + "/bot%s/%s")
	service := &BotService{BotAPI: botAPI}

	result, err := service.SendRichMessageWithResult(RichMessageConfig{
		ChatID:   -100123,
		Markdown: "# Notice",
		EphemeralMessageParameters: &EphemeralMessageParameters{
			ReceiverUserID: 42,
		},
	})
	require.NoError(t, err)
	require.Equal(t, int64(777), result.EphemeralMessageID)

	values := <-requests
	require.Equal(t, "-100123", values.Get("chat_id"))
	require.JSONEq(t, `{"receiver_user_id":42}`, values.Get("ephemeral_message_parameters"))
}

func TestBotSendRichMessageWithEphemeralCallbackReplyAndReceiverUserIDOmitsChatID(t *testing.T) {
	requests := make(chan url.Values, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		requests <- r.PostForm

		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":0,"date":1710000000,"chat":{"id":-100123,"type":"supergroup"},"ephemeral_message_id":888}}`)
	}))
	t.Cleanup(server.Close)

	botAPI := &tgbotapi.BotAPI{Token: "test-token", Client: server.Client()}
	botAPI.SetAPIEndpoint(server.URL + "/bot%s/%s")
	bot := &Bot{BotAPI: botAPI}

	// Bot API 10.4: omit chat_id whenever callback_query_id is non-empty, even when
	// optional receiver_user_id is also populated.
	_, err := bot.SendRichMessageWithResult(RichMessageConfig{
		ChatID:   -100123,
		Markdown: "# Translated Recap",
		EphemeralMessageParameters: &EphemeralMessageParameters{
			CallbackQueryID:             "cbq-with-receiver",
			ReceiverUserID:              42,
			ReplaceCallbackQueryMessage: true,
		},
	})
	require.NoError(t, err)

	values := <-requests
	require.False(t, values.Has("chat_id"), "chat_id must be omitted on ephemeral callback replies even when receiver_user_id is set")
	require.JSONEq(t, `{"callback_query_id":"cbq-with-receiver","receiver_user_id":42,"replace_callback_query_message":true}`, values.Get("ephemeral_message_parameters"))

	// Whitespace-only callback_query_id is not a callback reply and keeps chat_id.
	_, err = bot.SendRichMessageWithResult(RichMessageConfig{
		ChatID:   -100123,
		Markdown: "# Notice",
		EphemeralMessageParameters: &EphemeralMessageParameters{
			CallbackQueryID: "   ",
			ReceiverUserID:  42,
		},
	})
	require.NoError(t, err)

	values = <-requests
	require.Equal(t, "-100123", values.Get("chat_id"))
}

func TestBotEditEphemeralMessageTextSendsRichMessageAndOptionalReplyMarkup(t *testing.T) {
	type capturedRequest struct {
		path   string
		values url.Values
	}

	requests := make(chan capturedRequest, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		requests <- capturedRequest{path: r.URL.Path, values: r.PostForm}

		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
	}))
	t.Cleanup(server.Close)

	botAPI := &tgbotapi.BotAPI{Token: "test-token", Client: server.Client()}
	botAPI.SetAPIEndpoint(server.URL + "/bot%s/%s")
	bot := &Bot{BotAPI: botAPI}
	service := &BotService{BotAPI: botAPI}
	replyMarkup := tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("Switch", "rl:tok:en"),
		),
	)

	err := bot.EditEphemeralMessageText(EditEphemeralMessageTextConfig{
		ChatID:             -100123,
		ReceiverUserID:     42,
		EphemeralMessageID: 9007199254740991,
		Markdown:           "# Updated Recap",
		ReplyMarkup:        &replyMarkup,
	})
	require.NoError(t, err)

	req1 := <-requests
	require.Equal(t, "/bottest-token/editEphemeralMessageText", req1.path)
	require.Equal(t, "-100123", req1.values.Get("chat_id"))
	require.Equal(t, "42", req1.values.Get("receiver_user_id"))
	require.Equal(t, "9007199254740991", req1.values.Get("ephemeral_message_id"))
	require.JSONEq(t, `{"markdown":"# Updated Recap"}`, req1.values.Get("rich_message"))
	require.JSONEq(t, `{"inline_keyboard":[[{"text":"Switch","callback_data":"rl:tok:en"}]]}`, req1.values.Get("reply_markup"))

	err = service.EditEphemeralMessageText(EditEphemeralMessageTextConfig{
		ChatID:             -100123,
		ReceiverUserID:     42,
		EphemeralMessageID: 9007199254740991,
		Markdown:           "# Updated Again",
	})
	require.NoError(t, err)

	req2 := <-requests
	require.Equal(t, "/bottest-token/editEphemeralMessageText", req2.path)
	require.False(t, req2.values.Has("reply_markup"))
	require.JSONEq(t, `{"markdown":"# Updated Again"}`, req2.values.Get("rich_message"))
}

func TestBotEditEphemeralMessageTextTreatsMessageNotModifiedAsNoOp(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"ok":false,"error_code":400,"description":"Bad Request: message is not modified: specified new message content and reply markup are exactly the same as a current content and reply markup of the message"}`)
	}))
	t.Cleanup(server.Close)

	botAPI := &tgbotapi.BotAPI{Token: "test-token", Client: server.Client()}
	botAPI.SetAPIEndpoint(server.URL + "/bot%s/%s")
	bot := &Bot{BotAPI: botAPI}

	err := bot.EditEphemeralMessageText(EditEphemeralMessageTextConfig{
		ChatID:             -100123,
		ReceiverUserID:     42,
		EphemeralMessageID: 9007199254740991,
		Markdown:           "# Same Recap",
	})
	require.NoError(t, err)
}

func TestBotEditEphemeralMessageTextPropagatesErrorsAndFalseResult(t *testing.T) {
	t.Run("telegram bad request", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"ok":false,"error_code":400,"description":"Bad Request: message to edit not found"}`)
		}))
		t.Cleanup(server.Close)

		botAPI := &tgbotapi.BotAPI{Token: "test-token", Client: server.Client()}
		botAPI.SetAPIEndpoint(server.URL + "/bot%s/%s")
		bot := &Bot{BotAPI: botAPI}

		err := bot.EditEphemeralMessageText(EditEphemeralMessageTextConfig{
			ChatID:             -100123,
			ReceiverUserID:     42,
			EphemeralMessageID: 9007199254740991,
			Markdown:           "# Updated",
		})
		require.Error(t, err)

		var telegramErr *tgbotapi.Error

		require.ErrorAs(t, err, &telegramErr)
		require.Equal(t, http.StatusBadRequest, telegramErr.Code)
		require.Equal(t, "Bad Request: message to edit not found", telegramErr.Message)
	})

	t.Run("boolean false result", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ok":true,"result":false}`)
		}))
		t.Cleanup(server.Close)

		botAPI := &tgbotapi.BotAPI{Token: "test-token", Client: server.Client()}
		botAPI.SetAPIEndpoint(server.URL + "/bot%s/%s")
		bot := &Bot{BotAPI: botAPI}

		err := bot.EditEphemeralMessageText(EditEphemeralMessageTextConfig{
			ChatID:             -100123,
			ReceiverUserID:     42,
			EphemeralMessageID: 9007199254740991,
			Markdown:           "# Updated",
		})
		require.Error(t, err)
	})
}
