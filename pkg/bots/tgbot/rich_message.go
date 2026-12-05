package tgbot

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

type InputRichMessage struct {
	Markdown string `json:"markdown"`
}

// RichMessageReplyParameters configures the message that a rich message replies to.
type RichMessageReplyParameters struct {
	MessageID                int   `json:"message_id"`
	ChatID                   int64 `json:"chat_id,omitempty"`
	AllowSendingWithoutReply bool  `json:"allow_sending_without_reply,omitempty"`
}

// EphemeralMessageParameters configures Telegram Bot API 10.2-10.4 ephemeral
// delivery on sendRichMessage.
type EphemeralMessageParameters struct {
	ReceiverUserID              int64  `json:"receiver_user_id,omitempty"`
	CallbackQueryID             string `json:"callback_query_id,omitempty"`
	ReplaceCallbackQueryMessage bool   `json:"replace_callback_query_message,omitempty"`
}

// RichMessageResult holds the decoded Telegram Message from sendRichMessage
// together with Bot API 10.2+ ephemeral response fields dropped by the v5 SDK.
type RichMessageResult struct {
	Message            tgbotapi.Message
	EphemeralMessageID int64
	ReceiverUser       *tgbotapi.User
}

type rawRichMessageExtras struct {
	EphemeralMessageID int64          `json:"ephemeral_message_id"`
	ReceiverUser       *tgbotapi.User `json:"receiver_user"`
}

type RichMessageConfig struct {
	ChatID                     int64
	Markdown                   string
	ReplyParameters            *RichMessageReplyParameters
	ReplyMarkup                *tgbotapi.InlineKeyboardMarkup
	EphemeralMessageParameters *EphemeralMessageParameters
	DisableNotification        bool
}

func (config RichMessageConfig) isEphemeralCallbackReply() bool {
	return config.EphemeralMessageParameters != nil &&
		config.EphemeralMessageParameters.CallbackQueryID != "" &&
		config.EphemeralMessageParameters.ReceiverUserID == 0
}

func (config RichMessageConfig) params() (tgbotapi.Params, error) {
	params := make(tgbotapi.Params)
	if !config.isEphemeralCallbackReply() {
		params.AddNonZero64("chat_id", config.ChatID)
	}
	if err := params.AddInterface("rich_message", InputRichMessage{Markdown: config.Markdown}); err != nil {
		return nil, err
	}
	if err := params.AddInterface("reply_parameters", config.ReplyParameters); err != nil {
		return nil, err
	}
	if err := params.AddInterface("reply_markup", config.ReplyMarkup); err != nil {
		return nil, err
	}
	if err := params.AddInterface("ephemeral_message_parameters", config.EphemeralMessageParameters); err != nil {
		return nil, err
	}
	params.AddBool("disable_notification", config.DisableNotification)

	return params, nil
}

func sendRichMessageWithResult(bot *tgbotapi.BotAPI, config RichMessageConfig) (RichMessageResult, error) {
	params, err := config.params()
	if err != nil {
		return RichMessageResult{}, err
	}

	response, err := bot.MakeRequest("sendRichMessage", params)
	if err != nil {
		return RichMessageResult{}, err
	}

	var message tgbotapi.Message
	if err := json.Unmarshal(response.Result, &message); err != nil {
		return RichMessageResult{}, err
	}

	var extras rawRichMessageExtras
	if err := json.Unmarshal(response.Result, &extras); err != nil {
		return RichMessageResult{}, err
	}

	return RichMessageResult{
		Message:            message,
		EphemeralMessageID: extras.EphemeralMessageID,
		ReceiverUser:       extras.ReceiverUser,
	}, nil
}

func sendRichMessage(bot *tgbotapi.BotAPI, config RichMessageConfig) (tgbotapi.Message, error) {
	result, err := sendRichMessageWithResult(bot, config)
	if err != nil {
		return tgbotapi.Message{}, err
	}

	return result.Message, nil
}

func (b *Bot) SendRichMessage(config RichMessageConfig) (tgbotapi.Message, error) {
	return sendRichMessage(b.BotAPI, config)
}

func (b *Bot) SendRichMessageWithResult(config RichMessageConfig) (RichMessageResult, error) {
	return sendRichMessageWithResult(b.BotAPI, config)
}

func (b *BotService) SendRichMessage(config RichMessageConfig) (tgbotapi.Message, error) {
	return sendRichMessage(b.BotAPI, config)
}

func (b *BotService) SendRichMessageWithResult(config RichMessageConfig) (RichMessageResult, error) {
	return sendRichMessageWithResult(b.BotAPI, config)
}

// EditEphemeralMessageTextConfig configures a Telegram Bot API 10.2+
// editEphemeralMessageText request carrying rich_message or plain text.
type EditEphemeralMessageTextConfig struct {
	ChatID             int64
	ReceiverUserID     int64
	EphemeralMessageID int64
	Markdown           string
	Text               string
	ParseMode          string
	ReplyMarkup        *tgbotapi.InlineKeyboardMarkup
}

func (config EditEphemeralMessageTextConfig) params() (tgbotapi.Params, error) {
	params := make(tgbotapi.Params)
	params.AddNonZero64("chat_id", config.ChatID)
	params.AddNonZero64("receiver_user_id", config.ReceiverUserID)
	params.AddNonZero64("ephemeral_message_id", config.EphemeralMessageID)
	if config.Markdown != "" {
		if err := params.AddInterface("rich_message", InputRichMessage{Markdown: config.Markdown}); err != nil {
			return nil, err
		}
	}

	params.AddNonEmpty("text", config.Text)
	params.AddNonEmpty("parse_mode", config.ParseMode)
	if err := params.AddInterface("reply_markup", config.ReplyMarkup); err != nil {
		return nil, err
	}

	return params, nil
}

// IsMessageNotModifiedError reports whether err is Telegram's benign HTTP 400
// response indicating that an edited message had identical content and markup.
func IsMessageNotModifiedError(err error) bool {
	var telegramErr *tgbotapi.Error
	if !errors.As(err, &telegramErr) {
		return false
	}

	return telegramErr.Code == http.StatusBadRequest &&
		strings.Contains(strings.ToLower(telegramErr.Message), "message is not modified")
}

func editEphemeralMessageText(bot *tgbotapi.BotAPI, config EditEphemeralMessageTextConfig) error {
	params, err := config.params()
	if err != nil {
		return err
	}

	response, err := bot.MakeRequest("editEphemeralMessageText", params)
	if err != nil {
		if IsMessageNotModifiedError(err) {
			return nil
		}

		return err
	}

	var ok bool
	if err := json.Unmarshal(response.Result, &ok); err != nil {
		return err
	}
	if !ok {
		return errors.New("telegram editEphemeralMessageText returned false")
	}

	return nil
}

func (b *Bot) EditEphemeralMessageText(config EditEphemeralMessageTextConfig) error {
	return editEphemeralMessageText(b.BotAPI, config)
}

func (b *BotService) EditEphemeralMessageText(config EditEphemeralMessageTextConfig) error {
	return editEphemeralMessageText(b.BotAPI, config)
}
