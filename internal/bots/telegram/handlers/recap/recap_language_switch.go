package recap

import (
	"context"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/nekomeowww/insights-bot/internal/models/chathistories"
	"github.com/nekomeowww/insights-bot/pkg/bots/tgbot"
)

const recapLanguageSwitchLookupTimeout = 5 * time.Second

func (h *CallbackQueryHandler) logSwitchError(c *tgbot.Context, msg string, fields ...zap.Field) {
	if h != nil && h.logger != nil {
		h.logger.Error(msg, fields...)

		return
	}

	if c != nil && c.Logger != nil {
		c.Logger.Error(msg, fields...)
	}
}

// handleCallbackQueryRecapLanguageSwitch handles direct `rl:<token>:<lang>`
// callbacks from in-bubble group recap cycling buttons for any group member.
// Tap 1 (public message, ephemeral_message_id == 0) replaces the message for
// the tapping user via sendRichMessage with replace_callback_query_message.
// Tap 2+ (ephemeral message, ephemeral_message_id > 0, including returning to
// the default language) updates the user's ephemeral view in place via
// editEphemeralMessageText. Errors always answer strictly via
// answerCallbackQuery alert without editing or posting public group messages.
func (h *CallbackQueryHandler) handleCallbackQueryRecapLanguageSwitch(c *tgbot.Context) (tgbot.Response, error) {
	cb := c.Update.CallbackQuery
	if cb == nil || cb.ID == "" {
		return nil, nil
	}

	unavailableAlert := func() tgbot.Response {
		return tgbot.NewCallbackQueryAlertResponse(cb.ID, c.T("modules.telegram.recap.languageSwitch.unavailable"))
	}
	failedAlert := func() tgbot.Response {
		return tgbot.NewCallbackQueryAlertResponse(cb.ID, c.T("modules.telegram.recap.languageSwitch.failed"))
	}

	if cb.Message == nil || cb.Message.Chat == nil || cb.Message.Chat.ID == 0 {
		return unavailableAlert(), nil
	}

	chatID := cb.Message.Chat.ID

	token, targetLang, ok := chathistories.ParseRecapLanguageCallbackData(c.CallbackQueryData())
	if !ok {
		return unavailableAlert(), nil
	}

	if h.chatHistories == nil {
		h.logSwitchError(c, "recap language switch handler has nil chatHistories model",
			zap.Int64("chat_id", chatID),
			zap.String("token", token),
		)

		return failedAlert(), nil
	}

	lookupCtx, cancel := context.WithTimeout(context.Background(), recapLanguageSwitchLookupTimeout)
	defer cancel()

	variantSet, found, err := h.chatHistories.FindRecapLanguageVariantsByToken(lookupCtx, token)
	if err != nil {
		h.logSwitchError(c, "failed to load recap language variants",
			zap.Int64("chat_id", chatID),
			zap.String("token", token),
			zap.Error(err),
		)

		return failedAlert(), nil
	}

	if !found || variantSet == nil || variantSet.ChatID != chatID {
		return unavailableAlert(), nil
	}

	variantMarkdown, exists := variantSet.Variants[targetLang]
	if !exists || strings.TrimSpace(variantMarkdown) == "" {
		return unavailableAlert(), nil
	}

	ephemeralMsgID := c.CallbackEphemeralMessageID()
	if ephemeralMsgID == 0 {
		_, sendErr := c.Bot.SendRichMessageWithResult(tgbot.RichMessageConfig{
			Markdown: variantMarkdown,
			EphemeralMessageParameters: &tgbot.EphemeralMessageParameters{
				CallbackQueryID:             cb.ID,
				ReplaceCallbackQueryMessage: true,
			},
		})
		if sendErr != nil {
			h.logSwitchError(c, "failed to send ephemeral rich recap language variant",
				zap.Int64("chat_id", chatID),
				zap.String("token", token),
				zap.String("target_language", targetLang),
				zap.Error(sendErr),
			)

			return failedAlert(), nil
		}

		return tgbot.NewCallbackQueryResponse(cb.ID, ""), nil
	}

	var receiverUserID int64
	if receiverUser := c.CallbackReceiverUser(); receiverUser != nil && receiverUser.ID != 0 {
		receiverUserID = receiverUser.ID
	} else if cb.From != nil {
		receiverUserID = cb.From.ID
	}

	if receiverUserID == 0 {
		h.logSwitchError(c, "missing receiver user ID for ephemeral recap language switch",
			zap.Int64("chat_id", chatID),
			zap.Int64("ephemeral_message_id", ephemeralMsgID),
			zap.String("token", token),
		)

		return failedAlert(), nil
	}

	editErr := c.Bot.EditEphemeralMessageText(tgbot.EditEphemeralMessageTextConfig{
		ChatID:             chatID,
		ReceiverUserID:     receiverUserID,
		EphemeralMessageID: ephemeralMsgID,
		Markdown:           variantMarkdown,
	})
	if editErr != nil {
		h.logSwitchError(c, "failed to edit ephemeral rich recap language variant",
			zap.Int64("chat_id", chatID),
			zap.Int64("receiver_user_id", receiverUserID),
			zap.Int64("ephemeral_message_id", ephemeralMsgID),
			zap.String("token", token),
			zap.String("target_language", targetLang),
			zap.Error(editErr),
		)

		return failedAlert(), nil
	}

	return tgbot.NewCallbackQueryResponse(cb.ID, ""), nil
}
