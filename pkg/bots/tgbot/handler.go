package tgbot

import (
	"encoding/json"
	"fmt"
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/nekomeowww/insights-bot/pkg/logger"
	"github.com/samber/lo"
	"github.com/sirupsen/logrus"
	"go.uber.org/zap"
)

type Response interface{}

type HandlerGroup interface {
	Install(dispatcher *Dispatcher)
}

type Handler interface {
	Handle(c *Context) (Response, error)
}

type defaultHandler struct {
	handleFunc HandleFunc
}

func (h defaultHandler) Handle(c *Context) (Response, error) {
	return h.handleFunc(c)
}

type HandleFunc func(ctx *Context) (Response, error)

type MiddlewareFunc func(ctx *Context, next func())

func isErrorCanBeReplied(updateType UpdateType) bool {
	return lo.Contains([]UpdateType{
		UpdateTypeMessage,
		UpdateTypeCallbackQuery,
	}, updateType)
}

// editShowsNothingNew reports whether editing editMessage to text and
// replyMarkup would show what it already shows, so that Telegram would only
// refuse the edit with "message is not modified". Text is compared without
// its HTML tags, with the text or the caption of the message. Keyboards are
// compared by their first row, and only when both are set and have as many
// rows.
func editShowsNothingNew(editMessage *tgbotapi.Message, text string, replyMarkup *tgbotapi.InlineKeyboardMarkup) bool {
	plainText := RemoveHTMLBlocksFromString(text)
	if editMessage.Text != plainText && editMessage.Caption != plainText {
		return false
	}

	current := editMessage.ReplyMarkup
	if current == nil || replyMarkup == nil || len(current.InlineKeyboard) != len(replyMarkup.InlineKeyboard) || len(current.InlineKeyboard) == 0 {
		return true
	}

	missing, added := lo.Difference(current.InlineKeyboard[0], replyMarkup.InlineKeyboard[0])

	return len(missing) == 0 && len(added) == 0
}

const maxCallbackAnswerRunes = 200

func callbackAnswerText(message string) string {
	plain := strings.TrimSpace(RemoveHTMLBlocksFromString(message))
	runes := []rune(plain)

	if len(runes) > maxCallbackAnswerRunes {
		return string(runes[:maxCallbackAnswerRunes])
	}

	return plain
}

func shouldAnswerCallbackErrorOnly(ctx *Context) bool {
	if ctx.Update.CallbackQuery == nil {
		return false
	}
	if ctx.IsDirectCallbackQuery() {
		return true
	}

	msg := ctx.Update.CallbackQuery.Message
	if msg == nil || msg.Chat == nil || msg.MessageID == 0 {
		return true
	}

	return ctx.CallbackEphemeralMessageID() > 0
}

func logExceptionError(ctx *Context, e ExceptionError) {
	if ctx.Logger == nil {
		return
	}

	var editMessageID int
	if e.editMessage != nil {
		editMessageID = e.editMessage.MessageID
	}

	entry := logrus.NewEntry(ctx.Logger.LogrusLogger)
	if e.callFrame != nil {
		logger.SetCallerFrameWithFileAndLine(entry, "insights-bot", e.callFrame.Function, e.callFrame.File, e.callFrame.Line)
	}

	entry.WithFields(logrus.Fields{
		"update_type":          ctx.UpdateType(),
		"chat_id":              ctx.chatID(),
		"update_id":            ctx.Update.UpdateID,
		"message":              e.message,
		"error":                e.err,
		"edit_message_id":      editMessageID,
		"ephemeral_message_id": ctx.CallbackEphemeralMessageID(),
		"reply_message_id":     e.replyToMessageID,
	}).Errorf("encountered an exception error: %v", e.err)
}

func processCallbackQueryOnlyError(ctx *Context, err error) Response {
	cbq := ctx.Update.CallbackQuery
	hasCallbackID := cbq != nil && cbq.ID != ""

	switch v := err.(type) {
	case MessageError:
		if v.message == "" || !hasCallbackID {
			return nil
		}

		ctx.Abort()

		return NewCallbackQueryAlertResponse(cbq.ID, callbackAnswerText(v.message))
	case ExceptionError:
		logExceptionError(ctx, v)

		if !hasCallbackID {
			return nil
		}

		message := v.message
		if message == "" {
			message = ctx.T("system.errors.unexpected")
		}

		ctx.Abort()

		return NewCallbackQueryAlertResponse(cbq.ID, callbackAnswerText(message))
	default:
		if ctx.Logger != nil {
			ctx.Logger.Error("encountered unknown error: %v, stack: %s",
				zap.Error(err),
				zap.Stack("stack"),
				zap.String("update_type", string(ctx.UpdateType())),
				zap.Int64("chat_id", ctx.chatID()),
				zap.Int("update_id", ctx.Update.UpdateID),
				zap.Int64("ephemeral_message_id", ctx.CallbackEphemeralMessageID()),
			)
		}

		if !hasCallbackID {
			return nil
		}

		ctx.Abort()

		return NewCallbackQueryAlertResponse(cbq.ID, callbackAnswerText(ctx.T("system.errors.unexpected")))
	}
}

func processMessageError(ctx *Context, chatID int64, msgError MessageError) Response {
	if msgError.message == "" {
		return nil
	}
	if msgError.editMessage != nil && msgError.editMessage.MessageID == 0 && ctx.Update.CallbackQuery != nil && ctx.Update.CallbackQuery.ID != "" {
		ctx.Abort()

		return NewCallbackQueryAlertResponse(ctx.Update.CallbackQuery.ID, callbackAnswerText(msgError.message))
	}
	if msgError.editMessage != nil && msgError.editMessage.MessageID != 0 {
		editMessage := msgError.editMessage

		returns := NewEditMessageText(chatID, editMessage.MessageID, msgError.message)
		if msgError.parseMode == tgbotapi.ModeHTML {
			returns = returns.WithParseModeHTML()
		}
		if msgError.replyMarkup != nil {
			returns = returns.WithInlineReplyMarkup(*msgError.replyMarkup)
		}

		if editShowsNothingNew(editMessage, msgError.message, msgError.replyMarkup) {
			return nil
		}

		ctx.Abort()

		return returns
	}
	if msgError.replyToMessageID != 0 {
		returns := NewMessageReplyTo(chatID, msgError.message, msgError.replyToMessageID)
		if msgError.parseMode == tgbotapi.ModeHTML {
			returns = returns.WithParseModeHTML()
		}
		if msgError.replyMarkup != nil {
			returns = returns.WithReplyMarkup(*msgError.replyMarkup)
		}
		if msgError.deleteLaterForUserID != 0 && msgError.deleteLaterChatID != 0 {
			returns = returns.WithDeleteLater(msgError.deleteLaterForUserID, msgError.deleteLaterChatID)
		}

		ctx.Abort()

		return returns
	}

	returns := NewMessage(chatID, msgError.message)
	if msgError.parseMode == tgbotapi.ModeHTML {
		returns = returns.WithParseModeHTML()
	}
	if msgError.replyMarkup != nil {
		returns = returns.WithReplyMarkup(*msgError.replyMarkup)
	}
	if msgError.deleteLaterForUserID != 0 && msgError.deleteLaterChatID != 0 {
		returns = returns.WithDeleteLater(msgError.deleteLaterForUserID, msgError.deleteLaterChatID)
	}

	ctx.Abort()

	return returns
}

func processExceptionError(ctx *Context, chatID int64, e ExceptionError) Response {
	logExceptionError(ctx, e)

	message := e.message
	if message == "" {
		message = ctx.T("system.errors.unexpected")
	}
	if e.editMessage != nil && e.editMessage.MessageID == 0 && ctx.Update.CallbackQuery != nil && ctx.Update.CallbackQuery.ID != "" {
		ctx.Abort()

		return NewCallbackQueryAlertResponse(ctx.Update.CallbackQuery.ID, callbackAnswerText(message))
	}
	if e.editMessage != nil && e.editMessage.MessageID != 0 {
		// A failure repeated on the same message already shows; editing it
		// again would only fail with "message is not modified".
		if editShowsNothingNew(e.editMessage, message, e.replyMarkup) {
			return nil
		}

		// An edit without a reply markup removes the inline keyboard of the
		// message, so a markup set on e is sent along to keep its buttons.
		returns := NewEditMessageText(chatID, e.editMessage.MessageID, message)
		if e.replyMarkup != nil {
			returns = NewEditMessageTextAndReplyMarkup(chatID, e.editMessage.MessageID, message, *e.replyMarkup)
		}
		if e.parseMode == tgbotapi.ModeHTML {
			returns = returns.WithParseModeHTML()
		}

		return returns
	}
	if e.replyToMessageID != 0 {
		returns := NewMessageReplyTo(chatID, message, e.replyToMessageID)
		if e.parseMode == tgbotapi.ModeHTML {
			returns = returns.WithParseModeHTML()
		}
		if e.replyMarkup != nil {
			returns = returns.WithReplyMarkup(*e.replyMarkup)
		}
		if e.deleteLaterForUserID != 0 && e.deleteLaterChatID != 0 {
			returns = returns.WithDeleteLater(e.deleteLaterForUserID, e.deleteLaterChatID)
		}

		return returns
	}

	returns := NewMessage(chatID, message)
	if e.parseMode == tgbotapi.ModeHTML {
		returns = returns.WithParseModeHTML()
	}
	if e.replyMarkup != nil {
		returns = returns.WithReplyMarkup(*e.replyMarkup)
	}
	if e.deleteLaterForUserID != 0 && e.deleteLaterChatID != 0 {
		returns = returns.WithDeleteLater(e.deleteLaterForUserID, e.deleteLaterChatID)
	}

	ctx.Abort()

	return returns
}

func processError(ctx *Context, err error) Response {
	if !isErrorCanBeReplied(ctx.UpdateType()) {
		if ctx.Logger != nil {
			ctx.Logger.Error("error occurred when handling response",
				zap.Error(err),
				zap.String("update_type", string(ctx.UpdateType())),
				zap.Int64("chat_id", ctx.chatID()),
				zap.Int("update_id", ctx.Update.UpdateID),
			)
		}

		return nil
	}
	if shouldAnswerCallbackErrorOnly(ctx) {
		return processCallbackQueryOnlyError(ctx, err)
	}

	chatID := ctx.chatID()
	if chatID == 0 {
		return nil
	}

	switch v := err.(type) {
	case MessageError:
		return processMessageError(ctx, chatID, v)
	case ExceptionError:
		return processExceptionError(ctx, chatID, v)
	default:
		if ctx.Logger != nil {
			ctx.Logger.Error("encountered unknown error: %v, stack: %s",
				zap.Error(err),
				zap.Stack("stack"),
				zap.String("update_type", string(ctx.UpdateType())),
				zap.Int64("chat_id", ctx.chatID()),
				zap.Int("update_id", ctx.Update.UpdateID),
			)
		}

		ctx.Abort()

		return NewMessage(chatID, ctx.T("system.errors.unexpected"))
	}
}

func processResponse(ctx *Context, resp Response) {
	if resp == nil {
		return
	}

	switch v := resp.(type) {
	case MessageResponse:
		ctx.Abort()

		msg := ctx.Bot.MaySend(v.messageConfig)
		if msg != nil && v.deleteLaterForUserID != 0 && v.deleteLaterChatID != 0 {
			err := ctx.Bot.PushOneDeleteLaterMessage(v.deleteLaterForUserID, v.deleteLaterChatID, msg.MessageID)
			if err != nil {
				ctx.Logger.Error("failed to push delete later message", zap.Error(err))
			}
		}
	case EditMessageResponse:
		ctx.Abort()

		if v.mediaConfig != nil {
			_, err := ctx.Bot.Request(v.mediaConfig)
			if err != nil {
				ctx.Logger.Error("failed to edit message",
					zap.Error(err),
					zap.Any("request", v.mediaConfig),
					zap.Int64("chat_id", ctx.chatID()),
				)
			}
		}
		if v.replyMarkupConfig != nil {
			_, err := ctx.Bot.Request(v.replyMarkupConfig)
			if err != nil {
				ctx.Logger.Error("failed to edit message",
					zap.Error(err),
					zap.Any("request", v.replyMarkupConfig),
					zap.Int64("chat_id", ctx.chatID()),
				)
			}
		}
		if v.liveLocationConfig != nil {
			_, err := ctx.Bot.Request(v.liveLocationConfig)
			if err != nil {
				ctx.Logger.Error("failed to edit message",
					zap.Error(err),
					zap.Any("request", v.liveLocationConfig),
					zap.Int64("chat_id", ctx.chatID()),
				)
			}
		}
		if v.textConfig != nil {
			_, err := ctx.Bot.Request(v.textConfig)
			if err != nil {
				ctx.Logger.Error("failed to edit message",
					zap.Error(err),
					zap.Any("request", v.textConfig),
					zap.Int64("chat_id", ctx.chatID()),
				)
			}
		}
		if v.captionConfig != nil {
			_, err := ctx.Bot.Request(v.captionConfig)
			if err != nil {
				ctx.Logger.Error("failed to edit message",
					zap.Error(err),
					zap.Any("request", v.captionConfig),
					zap.Int64("chat_id", ctx.chatID()),
				)
			}
		}
	case CallbackQueryResponse:
		ctx.Abort()

		if v.callbackConfig.CallbackQueryID == "" || ctx.Bot == nil || ctx.Bot.BotAPI == nil {
			return
		}

		_, err := ctx.Bot.Request(v.callbackConfig)
		if err != nil && ctx.Logger != nil {
			ctx.Logger.Error("failed to answer callback query",
				zap.Error(err),
				zap.String("callback_query_id", v.callbackConfig.CallbackQueryID),
				zap.Int64("chat_id", ctx.chatID()),
			)
		}
	default:
		if ctx.Logger != nil {
			ctx.Logger.Error(fmt.Sprintf("encountered unknown response %T", v),
				zap.String("request", string(lo.Must(json.Marshal(v)))),
				zap.Int64("chat_id", ctx.chatID()),
			)
		}
	}
}

func NewHandler(h HandleFunc) Handler {
	wrapped := func(ctx *Context) (Response, error) {
		resp, err := h(ctx)
		if err != nil {
			resp = processError(ctx, err)
		}

		processResponse(ctx, resp)

		return nil, nil
	}

	return defaultHandler{
		handleFunc: wrapped,
	}
}
