package recap

import (
	"context"
	"fmt"
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/nekomeowww/insights-bot/internal/models/chathistories"
	"github.com/nekomeowww/insights-bot/internal/services/recapdelivery"
	"github.com/nekomeowww/insights-bot/pkg/bots/tgbot"
	"github.com/nekomeowww/insights-bot/pkg/types/redis"
	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
	"github.com/samber/lo"
	"go.uber.org/zap"
)

func (h *CommandHandler) handleRecapForwardedStartCommand(c *tgbot.Context) (tgbot.Response, error) {
	if !lo.Contains([]telegram.ChatType{telegram.ChatTypePrivate}, telegram.ChatType(c.Update.Message.Chat.Type)) {
		return nil, tgbot.NewMessageError(c.T("commands.groups.recap.commands.recapForwardedStart.privateOnly"))
	}

	has, err := h.chathistories.HasOngoingRecapForwardedFromPrivateMessages(c.Update.Message.From.ID)
	if err != nil {
		return nil, err
	}

	if has {
		delCmd := h.redis.B().
			Del().
			Key(redis.RecapReplayFromPrivateMessageBatch1.Format(c.Update.Message.From.ID)).
			Build()

		err := h.redis.Do(context.Background(), delCmd).Error()
		if err != nil {
			return nil, err
		}
	}

	err = h.chathistories.EnabledRecapForwardedFromPrivateMessages(c.Update.Message.From.ID)
	if err != nil {
		return nil, err
	}

	return c.NewMessageReplyTo(c.T("commands.groups.recap.commands.recapForwardedStart.started"), c.Update.Message.MessageID), nil
}

func (h *CommandHandler) handleRecapForwardedStartShouleCancel(c *tgbot.Context) (bool, error) {
	has, err := h.chathistories.HasOngoingRecapForwardedFromPrivateMessages(c.Update.Message.From.ID)
	if err != nil {
		return false, err
	}

	return has, nil
}

func (h *CommandHandler) handleRecapForwardedStartCancelCommand(c *tgbot.Context) (tgbot.Response, error) {
	err := h.chathistories.DisableRecapForwardedFromPrivateMessages(c.Update.Message.From.ID)
	if err != nil {
		return nil, err
	}

	return c.NewMessageReplyTo(c.T("commands.groups.recap.commands.recapForwardedStart.cancelled"), c.Update.Message.MessageID), nil
}

func (h *CommandHandler) handleRecapForwardedCommand(c *tgbot.Context) (tgbot.Response, error) {
	if !lo.Contains([]telegram.ChatType{telegram.ChatTypePrivate}, telegram.ChatType(c.Update.Message.Chat.Type)) {
		return nil, tgbot.NewMessageError(c.T("commands.groups.recap.commands.recapForwarded.privateOnly"))
	}

	waitingMessage, err := c.Bot.Send(tgbotapi.NewMessage(
		c.Update.Message.From.ID,
		c.T("commands.groups.recap.commands.recapForwarded.generating"),
	))
	if err != nil {
		h.logger.Error("failed to send waiting message", zap.Error(err))
	}

	histories, err := h.chathistories.FindPrivateForwardedChatHistories(c.Update.Message.From.ID)
	if err != nil {
		return nil, tgbot.NewExceptionError(err).WithMessage(c.T("commands.groups.recap.commands.recapForwarded.failed")).WithReply(c.Update.Message)
	}
	if len(histories) < 5 {
		return nil, tgbot.NewMessageError(c.T("commands.groups.recap.commands.recapForwarded.notEnoughMessages")).WithReply(c.Update.Message)
	}

	language := c.Language()

	summarizations, recapTrace, err := h.chathistories.SummarizePrivateForwardedChatHistories(c.Update.Message.From.ID, histories, language)
	if err != nil {
		return nil, tgbot.NewExceptionError(err).WithMessage(c.T("commands.groups.recap.commands.recapForwarded.failed")).WithReply(c.Update.Message)
	}

	summarizations = lo.Filter(summarizations, func(item string, _ int) bool { return item != "" })
	if len(summarizations) == 0 {
		return nil, tgbot.NewMessageError(c.T("commands.groups.recap.commands.recapForwarded.failed")).WithReply(c.Update.Message)
	}

	var sourceHistory strings.Builder
	for _, history := range histories {
		actor := history.ActorDisplayName
		if actor == "" {
			actor = history.ActorUsername
		}
		_, _ = fmt.Fprintf(&sourceHistory, "%s: %s\n", actor, history.Text)
	}

	condensedSummary, condensedTrace, condensedErr := h.chathistories.GenSarcasticCondensedFromText(c.Update.Message.From.ID, sourceHistory.String(), language)
	condensedSummary = strings.TrimSpace(condensedSummary)
	if condensedErr != nil || condensedSummary == "" {
		condensedSummary = chathistories.FallbackCondensedSummary(summarizations, c.T("commands.groups.recap.commands.recapForwarded.fallbackCondensed"))
	}

	initiatorName := strings.TrimSpace(c.Update.Message.From.FirstName + " " + c.Update.Message.From.LastName)
	if initiatorName == "" {
		initiatorName = c.Update.Message.From.UserName
	}
	recapSummary := chathistories.BuildRichRecapSummary(chathistories.RichRecapSummaryConfig{
		Locale:           chathistories.NewRecapLocale(c.I18n, language),
		Title:            c.T("commands.groups.recap.commands.recapForwarded.title"),
		InitiatorName:    initiatorName,
		InitiatorUserID:  c.Update.Message.From.ID,
		CondensedSummary: condensedSummary,
		CondensedTrace:   condensedTrace,
		RecapTrace:       recapTrace,
	})
	parts := chathistories.ComposeRichRecapMessages(recapSummary, summarizations)

	sentMessages, sendErr := recapdelivery.SendRichRecapParts(c.Bot, recapdelivery.Config{
		ChatID:                   c.Update.Message.Chat.ID,
		Parts:                    parts,
		ReplyToMessageID:         c.Update.Message.MessageID,
		AllowSendingWithoutReply: true,
	})
	if sendErr != nil {
		h.logger.Error("failed to send forwarded histories rich recap",
			zap.Error(sendErr),
			zap.Int64("chat_id", c.Update.Message.Chat.ID),
			zap.Int("sent_message_count", len(sentMessages)),
		)
	} else {
		h.logger.Info("sent forwarded histories rich recap",
			zap.Int64("chat_id", c.Update.Message.Chat.ID),
			zap.Int("message_count", len(sentMessages)),
		)
	}

	// Delete the waiting placeholder even when sending failed so it does not
	// linger in the private chat.
	if waitingMessage.MessageID != 0 {
		deleteConfig := tgbotapi.NewDeleteMessage(c.Update.Message.From.ID, waitingMessage.MessageID)
		if _, delErr := c.Bot.Request(deleteConfig); delErr != nil {
			h.logger.Error("failed to delete waiting message", zap.Error(delErr))
		}
	}

	if sendErr != nil {
		return nil, tgbot.NewExceptionError(sendErr).WithMessage(c.T("commands.groups.recap.commands.recapForwarded.sendFailed")).WithReply(c.Update.Message)
	}

	completion := tgbotapi.NewMessage(c.Update.Message.Chat.ID, c.T("commands.groups.recap.commands.recapForwarded.completed"))
	completion.ReplyToMessageID = c.Update.Message.MessageID
	if _, sendErr := c.Bot.Send(completion); sendErr != nil {
		h.logger.Error("failed to send forwarded recap completion message", zap.Error(sendErr))
	}

	return nil, nil
}
