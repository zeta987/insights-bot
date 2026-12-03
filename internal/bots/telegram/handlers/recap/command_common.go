package recap

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/nekomeowww/fo"
	"github.com/nekomeowww/insights-bot/internal/models/chathistories"
	"github.com/nekomeowww/insights-bot/pkg/bots/tgbot"
	"github.com/nekomeowww/insights-bot/pkg/i18n"
	"github.com/nekomeowww/insights-bot/pkg/types/redis"
	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
	"github.com/nekomeowww/insights-bot/pkg/types/tgchat"
	"github.com/nekomeowww/xo"
	"github.com/redis/rueidis"
	"github.com/samber/lo"
	"go.uber.org/zap"
)

type privateSubscriptionStartCommandContext struct {
	ChatID    int64  `json:"chat_id"`
	ChatTitle string `json:"chat_title"`
}

func (h *CommandHandler) setRecapForPrivateSubscriptionModeStartCommandContext(chatID int64, chatTitle string) (string, error) {
	hashSource := fmt.Sprintf("recap/private_subscription_mode/start_command_context/%d", chatID)
	hashKey := fmt.Sprintf("%x", sha256.Sum256([]byte(hashSource)))[0:8]

	setCmd := h.redis.Client.B().
		Set().
		Key(redis.RecapPrivateSubscriptionStartCommandContext1.Format(hashKey)).
		Value(string(lo.Must(json.Marshal(privateSubscriptionStartCommandContext{
			ChatID:    chatID,
			ChatTitle: chatTitle,
		})))).
		ExSeconds(24 * 60 * 60).
		Build()

	err := h.redis.Do(context.Background(), setCmd).Error()
	if err != nil {
		return hashKey, err
	}

	return hashKey, nil
}

func (h *CommandHandler) getRecapForPrivateSubscriptionModeStartCommandContext(hash string) (*privateSubscriptionStartCommandContext, error) {
	getCmd := h.redis.Client.B().
		Get().
		Key(redis.RecapPrivateSubscriptionStartCommandContext1.Format(hash)).
		Build()

	str, err := h.redis.Do(context.Background(), getCmd).ToString()
	if err != nil {
		if rueidis.IsRedisNil(err) {
			return nil, nil
		}

		return nil, err
	}
	if str == "" {
		return nil, nil
	}

	var data privateSubscriptionStartCommandContext

	err = json.Unmarshal([]byte(str), &data)
	if err != nil {
		return nil, err
	}

	return &data, nil
}

func (h *CommandHandler) setSubscribeStartCommandContext(chatID int64, chatTitle string) (string, error) {
	hashSource := fmt.Sprintf("recap/subscribe_recap/start_command_context/%d", chatID)
	hashKey := fmt.Sprintf("%x", sha256.Sum256([]byte(hashSource)))[0:8]

	setCmd := h.redis.Client.B().
		Set().
		Key(redis.RecapSubscribeRecapStartCommandContext1.Format(hashKey)).
		Value(string(lo.Must(json.Marshal(privateSubscriptionStartCommandContext{
			ChatID:    chatID,
			ChatTitle: chatTitle,
		})))).
		ExSeconds(24 * 60 * 60).
		Build()

	err := h.redis.Do(context.Background(), setCmd).Error()
	if err != nil {
		return hashKey, err
	}

	return hashKey, nil
}

func (h *CommandHandler) getSubscribeStartCommandContext(hash string) (*privateSubscriptionStartCommandContext, error) {
	getCmd := h.redis.Client.B().
		Get().
		Key(redis.RecapSubscribeRecapStartCommandContext1.Format(hash)).
		Build()

	str, err := h.redis.Do(context.Background(), getCmd).ToString()
	if err != nil {
		if rueidis.IsRedisNil(err) {
			return nil, nil
		}

		return nil, err
	}
	if str == "" {
		return nil, nil
	}

	var data privateSubscriptionStartCommandContext

	err = json.Unmarshal([]byte(str), &data)
	if err != nil {
		return nil, err
	}

	return &data, nil
}

// newStartChatGuide localizes, in the language of c, the guide posted in a
// group when the bot cannot message a user privately because the user never
// started a chat with it or blocked it. key selects the guide, and the link
// in it resumes the command through /start hashKey.
func newStartChatGuide(c *tgbot.Context, key string, hashKey string) string {
	return c.T(key, i18n.M{
		"Username": c.Bot.Self.UserName,
		"HashKey":  hashKey,
	})
}

func (h *CommandHandler) handleUserNeverStartedChatOrBlockedErr(c *tgbot.Context, chatID int64, _ string, message string) (tgbot.Response, error) {
	msg := tgbotapi.NewMessage(chatID, message)
	msg.ReplyToMessageID = c.Update.Message.MessageID
	msg.ParseMode = tgbotapi.ModeHTML

	sentMsg := c.Bot.MaySend(msg)

	may := fo.NewMay0().Use(func(err error, messageArgs ...any) {
		h.logger.Error("failed to push one delete later message", zap.Error(err))
	})

	may.Invoke(c.Bot.PushOneDeleteLaterMessage(c.Update.Message.From.ID, chatID, c.Update.Message.MessageID))
	may.Invoke(c.Bot.PushOneDeleteLaterMessage(c.Update.Message.From.ID, chatID, sentMsg.MessageID))

	return nil, nil
}

// handleRecapCommand handles the /recap command to generate a summary of recent chat history
func (h *CommandHandler) handleRecapCommand(c *tgbot.Context) (tgbot.Response, error) {
	chatType := telegram.ChatType(c.Update.Message.Chat.Type)
	if !lo.Contains([]telegram.ChatType{telegram.ChatTypeGroup, telegram.ChatTypeSuperGroup}, chatType) {
		return nil, tgbot.NewMessageError(c.T("commands.groups.recap.commands.recap.groupsOnly")).WithReply(c.Update.Message)
	}

	chatID := c.Update.Message.Chat.ID
	chatTitle := c.Update.Message.Chat.Title

	has, err := h.tgchats.HasChatHistoriesRecapEnabledForGroups(chatID, chatTitle)
	if err != nil {
		return nil, tgbot.
			NewExceptionError(err).
			WithMessage(c.T("commands.groups.recap.commands.recap.failed")).
			WithReply(c.Update.Message)
	}
	if !has {
		return nil, tgbot.
			NewMessageError(c.T("commands.groups.recap.commands.recap.notEnabled")).
			WithReply(c.Update.Message)
	}

	options, err := h.tgchats.FindOneRecapsOption(chatID)
	if err != nil {
		return nil, tgbot.
			NewExceptionError(err).
			WithMessage(c.T("commands.groups.recap.commands.recap.failed")).
			WithReply(c.Update.Message)
	}
	if options != nil && tgchat.AutoRecapSendMode(options.AutoRecapSendMode) == tgchat.AutoRecapSendModeOnlyPrivateSubscriptions {
		return h.handleRecapCommandForPrivateSubscriptionsMode(c)
	}

	perSeconds := h.tgchats.ManualRecapRatePerSeconds(options)

	_, ttl, ok, err := c.RateLimitForCommand(chatID, "/recap", 1, perSeconds)
	if err != nil {
		h.logger.Error("failed to check rate limit for command /recap", zap.Error(err))
	}
	if !ok {
		locale := chathistories.NewRecapLocale(c.I18n, c.Language())

		return nil, tgbot.
			NewMessageError(c.T("commands.groups.recap.commands.recap.rateLimited", i18n.M{
				"Interval": locale.MinuteCount(wholeMinutes(perSeconds)),
				"Wait":     locale.MinuteCount(wholeMinutes(ttl)),
			})).
			WithReply(c.Update.Message)
	}

	inlineKeyboardButtons, err := newRecapSelectHoursInlineKeyboardButtons(c, chatID, chatTitle, tgchat.AutoRecapSendModePublicly)
	if err != nil {
		return nil, tgbot.
			NewExceptionError(err).
			WithMessage(c.T("commands.groups.recap.commands.recap.failed")).
			WithReply(c.Update.Message)
	}

	return c.
		NewMessageReplyTo(c.T("commands.groups.recap.commands.recap.selectHours"), c.Update.Message.MessageID).
		WithReplyMarkup(inlineKeyboardButtons), nil
}

// wholeMinutes rounds duration down to whole minutes, at least one, for
// rate limit messages.
func wholeMinutes(duration time.Duration) int64 {
	return max(int64(duration/time.Minute), 1)
}

// handleRecapCommandForPrivateSubscriptionsMode handles the private subscription mode for recap command
func (h *CommandHandler) handleRecapCommandForPrivateSubscriptionsMode(c *tgbot.Context) (tgbot.Response, error) {
	chatID := c.Update.Message.Chat.ID
	fromID := c.Update.Message.From.ID

	if c.Bot.IsGroupAnonymousBot(c.Update.Message.From) {
		return nil, tgbot.
			NewMessageError(c.T("commands.groups.recap.commands.recap.anonymousAdminInPrivateMode")).
			WithReply(c.Update.Message).
			WithDeleteLater(fromID, chatID)
	}

	chatTitle := c.Update.Message.Chat.Title
	// The private chat is about the group, so it uses the group's language.
	msg := tgbotapi.NewMessage(fromID, c.TForChat(chatID, "commands.groups.recap.commands.recap.selectHoursForGroup", i18n.M{
		"ChatTitle": tgbot.EscapeHTMLSymbols(chatTitle),
	}))
	msg.ParseMode = tgbotapi.ModeHTML

	inlineKeyboardButtons, err := newRecapSelectHoursInlineKeyboardButtons(c, chatID, chatTitle, tgchat.AutoRecapSendModeOnlyPrivateSubscriptions)
	if err != nil {
		return nil, tgbot.
			NewExceptionError(err).
			WithMessage(c.T("commands.groups.recap.commands.recap.failed")).
			WithReply(c.Update.Message)
	}

	msg.ReplyMarkup = &inlineKeyboardButtons

	_, err = c.Bot.Send(msg)
	if err == nil {
		c.Bot.MayRequest(tgbotapi.NewDeleteMessage(chatID, c.Update.Message.MessageID))

		err = c.Bot.DeleteAllDeleteLaterMessages(fromID)
		if err != nil {
			h.logger.Error("failed to delete all delete later messages", zap.Error(err))
		}

		return nil, nil
	}

	hashKey, hashKeyErr := h.setRecapForPrivateSubscriptionModeStartCommandContext(chatID, chatTitle)
	if hashKeyErr != nil {
		return nil, tgbot.
			NewExceptionError(hashKeyErr).
			WithMessage(c.T("commands.groups.recap.commands.recap.failed")).
			WithReply(c.Update.Message)
	}

	if c.Bot.IsCannotInitiateChatWithUserErr(err) {
		return h.handleUserNeverStartedChatOrBlockedErr(c, chatID, chatTitle, newStartChatGuide(c, "commands.groups.recap.commands.recap.neverStartedChat", hashKey))
	} else if c.Bot.IsBotWasBlockedByTheUserErr(err) {
		return h.handleUserNeverStartedChatOrBlockedErr(c, chatID, chatTitle, newStartChatGuide(c, "commands.groups.recap.commands.recap.blocked", hashKey))
	} else {
		h.logger.Error("failed to send private message to user",
			zap.String("message", xo.SprintJSON(msg)),
			zap.Int64("chat_id", c.Update.Message.From.ID),
			zap.Error(err),
		)
	}

	return nil, nil
}

// handleStartCommandWithPrivateSubscriptionsRecap handles start command with private recap subscription.
// The private chat is about the group in the stored context, so texts use
// the group's language.
func (h *CommandHandler) handleStartCommandWithPrivateSubscriptionsRecap(c *tgbot.Context) (tgbot.Response, error) {
	args := strings.Split(c.Update.Message.CommandArguments(), " ")
	if len(args) != 1 {
		return nil, nil
	}

	context, err := h.getRecapForPrivateSubscriptionModeStartCommandContext(args[0])
	if err != nil {
		h.logger.Error("failed to get private subscription recap start command context", zap.Error(err))
		return nil, nil
	}
	if context == nil {
		return nil, nil
	}

	inlineKeyboardButtons, err := newRecapSelectHoursInlineKeyboardButtons(c, context.ChatID, context.ChatTitle, tgchat.AutoRecapSendModeOnlyPrivateSubscriptions)
	if err != nil {
		return nil, tgbot.
			NewExceptionError(err).
			WithMessage(c.TForChat(context.ChatID, "commands.groups.recap.commands.recap.failed")).
			WithReply(c.Update.Message)
	}

	err = c.Bot.DeleteAllDeleteLaterMessages(c.Update.Message.From.ID)
	if err != nil {
		h.logger.Error("failed to delete all delete later messages", zap.Error(err))
	}

	return c.
		NewMessageReplyTo(c.TForChat(context.ChatID, "commands.groups.recap.commands.recap.selectHoursForGroup", i18n.M{
			"ChatTitle": tgbot.EscapeHTMLSymbols(context.ChatTitle),
		}), c.Update.Message.MessageID).
		WithReplyMarkup(inlineKeyboardButtons).
		WithParseModeHTML(), nil
}

// handleChatMemberLeft handles when a chat member leaves
func (h *CommandHandler) handleChatMemberLeft(c *tgbot.Context) (tgbot.Response, error) {
	if c.Update.Message.LeftChatMember == nil {
		return nil, nil
	}

	chatID := c.Update.Message.Chat.ID
	leftMemberUserID := c.Update.Message.LeftChatMember.ID

	if leftMemberUserID == c.Bot.Self.ID {
		h.logger.Info("bot left the chat, removing subscription records is skipped", zap.Int64("chat_id", chatID))
		// Removed the call to unsubscribe all users as the method doesn't exist
		// err := h.tgchats.UnsubscribeAllToAutoRecaps(chatID)
		// if err != nil {
		// 	h.logger.Error("failed to unsubscribe all to auto recaps",
		// 		zap.Int64("chat_id", chatID),
		// 		zap.Int64("left_user_id", leftMemberUserID),
		// 		zap.Error(err),
		// 	)
		// }

		return nil, nil // Bot left, no further action needed for this handler
	}

	err := h.tgchats.UnsubscribeToAutoRecaps(chatID, leftMemberUserID)
	if err != nil {
		h.logger.Error("failed to unsubscribe to auto recaps",
			zap.Int64("chat_id", chatID),
			zap.Int64("left_user_id", leftMemberUserID),
			zap.Error(err),
		)
	}

	return nil, nil
}
