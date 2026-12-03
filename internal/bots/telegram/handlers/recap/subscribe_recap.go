package recap

import (
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/nekomeowww/insights-bot/pkg/bots/tgbot"
	"github.com/nekomeowww/insights-bot/pkg/i18n"
	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
	"github.com/nekomeowww/xo"
	"github.com/samber/lo"
	"go.uber.org/zap"
)

// subscriptionMessage localizes a private message about the subscription to
// the group chatID in that group's language.
func subscriptionMessage(c *tgbot.Context, chatID int64, key string, chatTitle string) string {
	return c.TForChat(chatID, key, i18n.M{"ChatTitle": tgbot.EscapeHTMLSymbols(chatTitle)})
}

func (h *CommandHandler) handleSubscribeRecapCommand(c *tgbot.Context) (tgbot.Response, error) {
	fromID := c.Update.Message.From.ID
	chatID := c.Update.Message.Chat.ID

	chatType := telegram.ChatType(c.Update.Message.Chat.Type)
	if !lo.Contains([]telegram.ChatType{telegram.ChatTypeGroup, telegram.ChatTypeSuperGroup}, chatType) {
		return nil, tgbot.NewMessageError(c.T("commands.groups.recap.commands.subscribeRecap.groupsOnly")).WithReply(c.Update.Message)
	}
	if c.Bot.IsGroupAnonymousBot(c.Update.Message.From) {
		return nil, tgbot.
			NewMessageError(c.T("commands.groups.recap.commands.subscribeRecap.anonymousAdmin")).
			WithReply(c.Update.Message).
			WithDeleteLater(fromID, chatID)
	}

	chatTitle := c.Update.Message.Chat.Title

	has, err := h.tgchats.HasChatHistoriesRecapEnabledForGroups(chatID, chatTitle)
	if err != nil {
		return nil, tgbot.
			NewExceptionError(err).
			WithMessage(c.T("commands.groups.recap.commands.subscribeRecap.failed")).
			WithReply(c.Update.Message).
			WithDeleteLater(fromID, chatID)
	}
	if !has {
		return nil, tgbot.
			NewMessageError(c.T("commands.groups.recap.commands.subscribeRecap.notEnabled")).
			WithReply(c.Update.Message).
			WithDeleteLater(fromID, chatID)
	}

	msg := tgbotapi.NewMessage(fromID, subscriptionMessage(c, chatID, "commands.groups.recap.commands.subscribeRecap.subscribed", chatTitle))
	msg.ParseMode = tgbotapi.ModeHTML

	_, err = c.Bot.Send(msg)
	if err == nil {
		err = h.tgchats.SubscribeToAutoRecaps(chatID, fromID)
		if err != nil {
			return nil, tgbot.
				NewExceptionError(err).
				WithMessage(c.T("commands.groups.recap.commands.subscribeRecap.failed")).
				WithReply(c.Update.Message).
				WithDeleteLater(fromID, chatID)
		}

		c.Bot.MayRequest(tgbotapi.NewDeleteMessage(chatID, c.Update.Message.MessageID))

		err = c.Bot.DeleteAllDeleteLaterMessages(fromID)
		if err != nil {
			h.logger.Error("failed to delete all delete later messages", zap.Error(err))
		}

		return nil, nil
	}

	hashKey, hashKeyErr := h.setSubscribeStartCommandContext(chatID, chatTitle)
	if hashKeyErr != nil {
		return nil, tgbot.
			NewExceptionError(hashKeyErr).
			WithMessage(c.T("commands.groups.recap.commands.subscribeRecap.failed")).
			WithReply(c.Update.Message).
			WithDeleteLater(fromID, chatID)
	}

	if c.Bot.IsCannotInitiateChatWithUserErr(err) {
		return h.handleUserNeverStartedChatOrBlockedErr(c, chatID, chatTitle, newStartChatGuide(c, "commands.groups.recap.commands.subscribeRecap.neverStartedChat", hashKey))
	} else if c.Bot.IsBotWasBlockedByTheUserErr(err) {
		return h.handleUserNeverStartedChatOrBlockedErr(c, chatID, chatTitle, newStartChatGuide(c, "commands.groups.recap.commands.subscribeRecap.blocked", hashKey))
	} else {
		h.logger.Error("failed to send private message to user",
			zap.String("message", xo.SprintJSON(msg)),
			zap.Int64("chat_id", c.Update.Message.From.ID),
			zap.Error(err),
		)
	}

	return nil, nil
}

// handleStartCommandWithRecapSubscription completes a subscription started
// in a group through the /start link of the guide. The private chat is about
// that group, so texts use the group's language.
func (h *CommandHandler) handleStartCommandWithRecapSubscription(c *tgbot.Context) (tgbot.Response, error) {
	if c.Bot.IsGroupAnonymousBot(c.Update.Message.From) {
		return nil, nil
	}

	args := strings.Split(c.Update.Message.CommandArguments(), " ")
	if len(args) != 1 {
		return nil, nil
	}

	context, err := h.getSubscribeStartCommandContext(args[0])
	if err != nil {
		h.logger.Error("failed to get private subscription recap start command context", zap.Error(err))
		return nil, nil
	}
	if context == nil {
		return nil, nil
	}

	err = h.tgchats.SubscribeToAutoRecaps(context.ChatID, c.Update.Message.From.ID)
	if err != nil {
		return nil, tgbot.
			NewExceptionError(err).
			WithMessage(c.TForChat(context.ChatID, "commands.groups.recap.commands.subscribeRecap.failed")).
			WithReply(c.Update.Message)
	}

	err = c.Bot.DeleteAllDeleteLaterMessages(c.Update.Message.From.ID)
	if err != nil {
		h.logger.Error("failed to delete all delete later messages", zap.Error(err))
	}

	return c.
		NewMessage(subscriptionMessage(c, context.ChatID, "commands.groups.recap.commands.subscribeRecap.subscribed", context.ChatTitle)).
		WithParseModeHTML(), nil
}

func (h *CommandHandler) handleUnsubscribeRecapCommand(c *tgbot.Context) (tgbot.Response, error) {
	chatType := telegram.ChatType(c.Update.Message.Chat.Type)
	if !lo.Contains([]telegram.ChatType{telegram.ChatTypeGroup, telegram.ChatTypeSuperGroup}, chatType) {
		return nil, tgbot.NewMessageError(c.T("commands.groups.recap.commands.unsubscribeRecap.groupsOnly")).WithReply(c.Update.Message)
	}

	chatID := c.Update.Message.Chat.ID

	if c.Bot.IsGroupAnonymousBot(c.Update.Message.From) {
		c.Bot.MayRequest(tgbotapi.NewDeleteMessage(chatID, c.Update.Message.MessageID))
		return nil, nil
	}

	fromID := c.Update.Message.From.ID
	chatTitle := c.Update.Message.Chat.Title

	err := h.tgchats.UnsubscribeToAutoRecaps(chatID, fromID)
	if err != nil {
		return nil, tgbot.
			NewExceptionError(err).
			WithMessage(c.T("commands.groups.recap.commands.unsubscribeRecap.failed")).
			WithReply(c.Update.Message).
			WithDeleteLater(fromID, chatID)
	}

	c.Bot.MayRequest(tgbotapi.NewDeleteMessage(chatID, c.Update.Message.MessageID))

	msg := tgbotapi.NewMessage(fromID, subscriptionMessage(c, chatID, "commands.groups.recap.commands.unsubscribeRecap.unsubscribed", chatTitle))
	msg.ParseMode = tgbotapi.ModeHTML

	_, err = c.Bot.Send(msg)
	if err != nil {
		if c.Bot.IsCannotInitiateChatWithUserErr(err) || c.Bot.IsBotWasBlockedByTheUserErr(err) {
			c.Bot.MayRequest(tgbotapi.NewDeleteMessage(chatID, c.Update.Message.MessageID))
		} else {
			h.logger.Error("failed to send private message to user",
				zap.String("message", xo.SprintJSON(msg)),
				zap.Int64("chat_id", c.Update.Message.From.ID),
				zap.Error(err),
			)
		}
	}

	return nil, nil
}
