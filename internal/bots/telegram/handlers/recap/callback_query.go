package recap

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/samber/lo"
	"go.uber.org/fx"
	"go.uber.org/zap"

	"github.com/nekomeowww/insights-bot/ent"
	"github.com/nekomeowww/insights-bot/internal/models/chathistories"
	"github.com/nekomeowww/insights-bot/internal/models/tgchats"
	"github.com/nekomeowww/insights-bot/internal/services/messageverify"
	"github.com/nekomeowww/insights-bot/internal/services/recapdelivery"
	"github.com/nekomeowww/insights-bot/pkg/bots/tgbot"
	"github.com/nekomeowww/insights-bot/pkg/i18n"
	"github.com/nekomeowww/insights-bot/pkg/logger"
	"github.com/nekomeowww/insights-bot/pkg/types/bot/handlers/recap"
	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
	"github.com/nekomeowww/insights-bot/pkg/types/tgchat"
)

type NewCallbackQueryHandlerParams struct {
	fx.In

	Logger        *logger.Logger
	ChatHistories *chathistories.Model
	TgChats       *tgchats.Model
	Verifier      messageverify.Verifier
}

type CallbackQueryHandler struct {
	logger        *logger.Logger
	chatHistories *chathistories.Model
	tgchats       *tgchats.Model
	// verifier leaves messages deleted on Telegram out of manual recaps.
	verifier messageverify.Verifier
}

func NewCallbackQueryHandler() func(NewCallbackQueryHandlerParams) *CallbackQueryHandler {
	return func(param NewCallbackQueryHandlerParams) *CallbackQueryHandler {
		return &CallbackQueryHandler{
			logger:        param.Logger,
			chatHistories: param.ChatHistories,
			tgchats:       param.TgChats,
			verifier:      param.Verifier,
		}
	}
}

func shouldSkipCallbackQueryHandlingByCheckingActionData[
	D recap.ConfigureRecapToggleActionData | recap.ConfigureRecapAssignModeActionData | recap.ConfigureRecapCompleteActionData | recap.ConfigureAutoRecapRatesPerDayActionData | recap.ConfigureRecapLanguageActionData,
](c *tgbot.Context, actionData D, chatID, fromID int64) bool {
	var actionDataChatID int64
	var actionDataFromID int64

	switch val := any(actionData).(type) {
	case recap.ConfigureRecapToggleActionData:
		actionDataChatID = val.ChatID
		actionDataFromID = val.FromID
	case recap.ConfigureRecapAssignModeActionData:
		actionDataChatID = val.ChatID
		actionDataFromID = val.FromID
	case recap.ConfigureRecapCompleteActionData:
		actionDataChatID = val.ChatID
		actionDataFromID = val.FromID
	case recap.ConfigureAutoRecapRatesPerDayActionData:
		actionDataChatID = val.ChatID
		actionDataFromID = val.FromID
	case recap.ConfigureRecapLanguageActionData:
		actionDataChatID = val.ChatID
		actionDataFromID = val.FromID
	}

	// same chat
	if actionDataChatID != chatID {
		c.Logger.Debug("callback query is not from the same chat",
			zap.Int64("chat_id", chatID),
			zap.Int64("action_data_chat_id", actionDataChatID),
		)

		return true
	}
	// same actor or the original command should be sent by Group Anonymous Bot
	callbackQueryMessageFromGroupAnonymousBot := c.Update.CallbackQuery.Message.ReplyToMessage != nil && c.Bot.IsGroupAnonymousBot(c.Update.CallbackQuery.Message.ReplyToMessage.From)
	if !(actionDataFromID == fromID || callbackQueryMessageFromGroupAnonymousBot) {
		c.Logger.Debug("action skipped, because callback query is neither from the same actor nor the original command should sent by Group Anonymous Bot",
			zap.Int64("from_id", fromID),
			zap.Int64("action_data_from_id", actionDataFromID),
			zap.Bool("has_reply_to_message", c.Update.CallbackQuery.Message.ReplyToMessage != nil),
			zap.Bool("is_group_anonymous_bot", c.Update.CallbackQuery.Message.ReplyToMessage != nil && c.Bot.IsGroupAnonymousBot(c.Update.CallbackQuery.Message.ReplyToMessage.From)),
		)

		return true
	}

	return false
}

// currentKeyboard returns the inline keyboard of msg, or an empty one.
func currentKeyboard(msg *tgbotapi.Message) tgbotapi.InlineKeyboardMarkup {
	if msg == nil || msg.ReplyMarkup == nil {
		return tgbotapi.NewInlineKeyboardMarkup()
	}

	return tgbotapi.NewInlineKeyboardMarkup(msg.ReplyMarkup.InlineKeyboard...)
}

// withConfigureMenu makes e edit the /configure_recap menu in msg, the
// message of the callback query, so that it shows the instruction and the
// localized failure under failureKey. The buttons stay, and the text is
// HTML like the rest of the menu. It is meant for failures after the action
// data was read; unreadable action data goes to rejectUnreadableAction.
func withConfigureMenu(c *tgbot.Context, msg *tgbotapi.Message, e tgbot.ExceptionError, failureKey string) tgbot.ExceptionError {
	return e.
		WithMessage(configureRecapText(c, c.T(failureKey))).
		WithEdit(msg).
		WithReplyMarkup(currentKeyboard(msg)).
		WithParseModeHTML()
}

// configureRefusal turns an error of a permission check in a configure
// callback into the handler error: taps from members who are not
// administrators are skipped without a message, other refusals are
// explained in the menu, and anything else is reported as an exception.
func (h *CallbackQueryHandler) configureRefusal(c *tgbot.Context, msg *tgbotapi.Message, err error) error {
	if errors.Is(err, errAdministratorPermissionRequired) {
		h.logger.Debug("action skipped, callback query is not from an admin or creator",
			zap.Int64("from_id", c.Update.CallbackQuery.From.ID),
			zap.Int64("chat_id", msg.Chat.ID),
			zap.Error(err),
		)

		return nil
	}
	if errors.Is(err, errOperationCanNotBeDone) {
		return tgbot.
			NewMessageError(configureRecapText(c, permissionErrorMessage(c, err))).
			WithEdit(msg).
			WithParseModeHTML().
			WithReplyMarkup(currentKeyboard(msg))
	}

	return withConfigureMenu(c, msg, tgbot.NewExceptionError(err), "commands.groups.recap.commands.configureRecap.errors.applyFailed")
}

// editConfigureMenu re-renders the /configure_recap menu in msg with the
// current settings and statusLine under the instruction.
func (h *CallbackQueryHandler) editConfigureMenu(c *tgbot.Context, msg *tgbotapi.Message, fromID int64, statusLine string) (tgbot.Response, error) {
	text, markup, err := renderConfigureRecapMenu(c, h.tgchats, c.Bot.AssignOneCallbackQueryData, msg.Chat.ID, msg.Chat.Title, fromID, statusLine)
	if err != nil {
		return nil, withConfigureMenu(c, msg, tgbot.NewExceptionError(err), "commands.groups.recap.commands.configureRecap.errors.unavailable")
	}

	return c.NewEditMessageTextAndReplyMarkup(msg.MessageID, text, markup).WithParseModeHTML(), nil
}

func (h *CallbackQueryHandler) handleCallbackQueryToggle(c *tgbot.Context) (tgbot.Response, error) {
	answer := newCallbackAnswer(c)
	defer answer.send()

	msg := c.Update.CallbackQuery.Message
	from := c.Update.CallbackQuery.From
	chatID := msg.Chat.ID
	chatTitle := msg.Chat.Title
	chatType := telegram.ChatType(msg.Chat.Type)

	var actionData recap.ConfigureRecapToggleActionData

	err := c.BindFromCallbackQueryData(&actionData)
	if err != nil {
		rejectUnreadableAction(c, answer, configureToggleRoute, err)

		return nil, nil
	}
	if shouldSkipCallbackQueryHandlingByCheckingActionData(c, actionData, chatID, from.ID) {
		return nil, nil
	}

	// check whether the actor is admin or creator, and whether the bot is admin
	err = checkToggle(c.Bot, chatID, chatType, from)
	if err != nil {
		return nil, h.configureRefusal(c, msg, err)
	}

	if !actionData.Status {
		err = h.tgchats.DisableChatHistoriesRecapForGroups(chatID, chatType, chatTitle)
		if err != nil {
			return nil, withConfigureMenu(c, msg, tgbot.NewExceptionError(err), "commands.groups.recap.commands.configureRecap.errors.disableFailed")
		}

		return h.editConfigureMenu(c, msg, from.ID, c.T("commands.groups.recap.commands.configureRecap.status.recapOff"))
	}

	err = h.tgchats.EnableChatHistoriesRecapForGroups(chatID, chatType, chatTitle)
	if err != nil {
		return nil, withConfigureMenu(c, msg, tgbot.NewExceptionError(err), "commands.groups.recap.commands.configureRecap.errors.enableFailed")
	}

	options, err := h.tgchats.FindOneRecapsOption(chatID)
	if err != nil {
		return nil, withConfigureMenu(c, msg, tgbot.NewExceptionError(err), "commands.groups.recap.commands.configureRecap.errors.enableFailed")
	}
	if options == nil {
		// Groups that never changed a recap setting have no options yet.
		options = &ent.TelegramChatRecapsOptions{AutoRecapRatesPerDay: defaultAutoRecapRatesPerDay}
	}

	err = h.tgchats.QueueOneSendChatHistoriesRecapTaskForChatID(chatID, options)
	if err != nil {
		return nil, withConfigureMenu(c, msg, tgbot.NewExceptionError(err), "commands.groups.recap.commands.configureRecap.errors.enableFailed")
	}

	return h.editConfigureMenu(c, msg, from.ID, c.T("commands.groups.recap.commands.configureRecap.status.recapOn"))
}

func (h *CallbackQueryHandler) handleCallbackQueryAssignMode(c *tgbot.Context) (tgbot.Response, error) {
	answer := newCallbackAnswer(c)
	defer answer.send()

	msg := c.Update.CallbackQuery.Message
	from := c.Update.CallbackQuery.From
	chatID := msg.Chat.ID

	var actionData recap.ConfigureRecapAssignModeActionData

	err := c.BindFromCallbackQueryData(&actionData)
	if err != nil {
		rejectUnreadableAction(c, answer, configureAssignModeRoute, err)

		return nil, nil
	}
	if shouldSkipCallbackQueryHandlingByCheckingActionData(c, actionData, chatID, from.ID) {
		return nil, nil
	}

	// check whether the actor is the creator, and whether the bot is admin
	err = checkAssignMode(c.Bot, chatID, telegram.ChatType(msg.Chat.Type), from)
	if err != nil {
		return nil, h.configureRefusal(c, msg, err)
	}

	err = h.tgchats.SetRecapsRecapMode(chatID, actionData.Mode)
	if err != nil {
		return nil, withConfigureMenu(c, msg, tgbot.NewExceptionError(err), "commands.groups.recap.commands.configureRecap.errors.modeFailed")
	}

	h.logger.Info("assigned recap mode for chat", zap.String("recap_mode", actionData.Mode.String()))

	modeLabel := i18n.M{"Mode": actionData.Mode.Label(c.I18n, c.Language())}
	statusLine := c.T("commands.groups.recap.commands.configureRecap.status.modePublic", modeLabel)

	if actionData.Mode == tgchat.AutoRecapSendModeOnlyPrivateSubscriptions {
		statusLine = c.T("commands.groups.recap.commands.configureRecap.status.modePrivate", modeLabel)
	}

	return h.editConfigureMenu(c, msg, from.ID, statusLine)
}

func (h *CallbackQueryHandler) handleCallbackQueryComplete(c *tgbot.Context) (tgbot.Response, error) {
	answer := newCallbackAnswer(c)
	defer answer.send()

	msg := c.Update.CallbackQuery.Message
	from := c.Update.CallbackQuery.From
	chatID := msg.Chat.ID
	messageID := msg.MessageID

	var actionData recap.ConfigureRecapCompleteActionData

	// The /language panel shares this route with the /configure_recap menu.
	err := c.BindFromCallbackQueryData(&actionData)
	if err != nil {
		rejectUnreadableAction(c, answer, configureCompleteRoute, err)

		return nil, nil
	}
	if shouldSkipCallbackQueryHandlingByCheckingActionData(c, actionData, chatID, from.ID) {
		return nil, nil
	}

	// Both the /configure_recap menu and the /language panel close here, and
	// the latter also works while the bot is not an administrator.
	err = checkGroupAdmin(c.Bot, chatID, telegram.ChatType(msg.Chat.Type), from)
	if err != nil {
		if !errors.Is(err, errAdministratorPermissionRequired) && !errors.Is(err, errGroupChatRequired) {
			h.logger.Error("failed to check permission for closing the configure panel", zap.Error(err), zap.Int64("chat_id", chatID))
			answer.alert(c.T("system.errors.unexpected"))
		}

		return nil, nil
	}

	_ = c.Bot.MayRequest(tgbotapi.NewDeleteMessage(chatID, messageID))
	if msg.ReplyToMessage != nil {
		_ = c.Bot.MayRequest(tgbotapi.NewDeleteMessage(chatID, msg.ReplyToMessage.MessageID))
	}

	return nil, nil
}

// handleCallbackQueryUnsubscribe handles the unsubscribe button of a recap
// delivered to a private subscriber. Texts use the UI language of the group
// the subscription belongs to.
func (h *CallbackQueryHandler) handleCallbackQueryUnsubscribe(c *tgbot.Context) (tgbot.Response, error) {
	answer := newCallbackAnswer(c)
	defer answer.send()

	msg := c.Update.CallbackQuery.Message
	fromID := c.Update.CallbackQuery.From.ID
	chatID := msg.Chat.ID

	var actionData recap.UnsubscribeRecapActionData

	// Failures are shown as alerts: the button sits on a recap, which an
	// edit would replace.
	err := c.BindFromCallbackQueryData(&actionData)
	if err != nil {
		h.logger.Error("failed to bind unsubscribe callback query data", zap.Error(err), zap.Int64("chat_id", chatID))
		answer.alert(c.T("commands.groups.recap.commands.unsubscribeRecap.failed"))

		return nil, nil
	}
	if actionData.FromID != fromID {
		h.logger.Warn("action skipped, callback query is not from the same actor or the same chat", zap.Int64("from_id", fromID), zap.Int64("chat_id", chatID))
		return nil, nil
	}

	err = h.tgchats.UnsubscribeToAutoRecaps(actionData.ChatID, fromID)
	if err != nil {
		h.logger.Error("failed to unsubscribe auto recaps", zap.Error(err), zap.Int64("chat_id", actionData.ChatID), zap.Int64("from_id", fromID))
		answer.alert(c.TForChat(actionData.ChatID, "commands.groups.recap.commands.unsubscribeRecap.failed"))

		return nil, nil
	}

	var inlineKeyboardMarkup tgbotapi.InlineKeyboardMarkup
	if msg.ReplyMarkup == nil {
		inlineKeyboardMarkup = tgbotapi.NewInlineKeyboardMarkup()
	} else {
		inlineKeyboardMarkup = *msg.ReplyMarkup
		inlineKeyboardMarkup = c.Bot.RemoveInlineKeyboardButtonFromInlineKeyboardMarkupThatMatchesDataWith(inlineKeyboardMarkup, c.Update.CallbackQuery.Data)
	}

	c.Bot.MayRequest(tgbotapi.NewEditMessageReplyMarkup(chatID, msg.MessageID, inlineKeyboardMarkup))

	return c.NewMessage(c.TForChat(actionData.ChatID, "commands.groups.recap.commands.unsubscribeRecap.unsubscribed", i18n.M{
		"ChatTitle": tgbot.EscapeHTMLSymbols(actionData.ChatTitle),
	})).WithParseModeHTML(), nil
}

func (h *CallbackQueryHandler) handleAutoRecapRatesPerDaySelect(c *tgbot.Context) (tgbot.Response, error) {
	answer := newCallbackAnswer(c)
	defer answer.send()

	msg := c.Update.CallbackQuery.Message
	from := c.Update.CallbackQuery.From
	chatID := msg.Chat.ID

	var actionData recap.ConfigureAutoRecapRatesPerDayActionData

	err := c.BindFromCallbackQueryData(&actionData)
	if err != nil {
		rejectUnreadableAction(c, answer, configureRatesPerDayRoute, err)

		return nil, nil
	}
	if shouldSkipCallbackQueryHandlingByCheckingActionData(c, actionData, chatID, from.ID) {
		return nil, nil
	}

	// check whether the actor is the creator, and whether the bot is admin
	err = checkAssignMode(c.Bot, chatID, telegram.ChatType(msg.Chat.Type), from)
	if err != nil {
		return nil, h.configureRefusal(c, msg, err)
	}

	err = h.tgchats.SetAutoRecapRatesPerDay(chatID, actionData.Rates)
	if err != nil {
		return nil, withConfigureMenu(c, msg, tgbot.NewExceptionError(err), "commands.groups.recap.commands.configureRecap.errors.ratesFailed")
	}

	options, err := h.tgchats.FindOneRecapsOption(chatID)
	if err != nil {
		return nil, withConfigureMenu(c, msg, tgbot.NewExceptionError(err), "commands.groups.recap.commands.configureRecap.errors.ratesFailed")
	}
	if options == nil {
		options = &ent.TelegramChatRecapsOptions{AutoRecapRatesPerDay: actionData.Rates}
	}

	err = h.tgchats.QueueOneSendChatHistoriesRecapTaskForChatID(chatID, options)
	if err != nil {
		return nil, withConfigureMenu(c, msg, tgbot.NewExceptionError(err), "commands.groups.recap.commands.configureRecap.errors.ratesFailed")
	}

	times := lo.Map(tgchats.MapScheduleHours[actionData.Rates], func(item int64, _ int) string {
		return fmt.Sprintf("<b>%02d:00</b>", item)
	})

	return h.editConfigureMenu(c, msg, from.ID, c.T("commands.groups.recap.commands.configureRecap.status.rates", i18n.M{
		"Rates": actionData.Rates,
		"Times": strings.Join(times, c.T("commands.groups.recap.commands.configureRecap.status.timeSeparator")),
	}))
}

func (h *CallbackQueryHandler) handleCallbackQueryPin(c *tgbot.Context) (tgbot.Response, error) {
	answer := newCallbackAnswer(c)
	defer answer.send()

	msg := c.Update.CallbackQuery.Message
	from := c.Update.CallbackQuery.From
	chatID := msg.Chat.ID

	var actionData recap.ConfigureRecapPinMessageData

	err := c.BindFromCallbackQueryData(&actionData)
	if err != nil {
		rejectUnreadableAction(c, answer, configurePinRoute, err)

		return nil, nil
	}
	// Pin buttons carry no actor, so only the chat is matched here; the
	// permission check below still requires the creator.
	if actionData.ChatID != chatID {
		return nil, nil
	}

	// check whether the actor is the creator, and whether the bot is admin
	err = checkAssignMode(c.Bot, chatID, telegram.ChatType(msg.Chat.Type), from)
	if err != nil {
		return nil, h.configureRefusal(c, msg, err)
	}

	if !actionData.Status {
		err = h.tgchats.DisablePinAutoRecapMessage(chatID)
		if err != nil {
			return nil, withConfigureMenu(c, msg, tgbot.NewExceptionError(err), "commands.groups.recap.commands.configureRecap.errors.pinDisableFailed")
		}

		return h.editConfigureMenu(c, msg, from.ID, c.T("commands.groups.recap.commands.configureRecap.status.pinOff"))
	}

	err = h.tgchats.EnablePinAutoRecapMessage(chatID)
	if err != nil {
		return nil, withConfigureMenu(c, msg, tgbot.NewExceptionError(err), "commands.groups.recap.commands.configureRecap.errors.pinEnableFailed")
	}

	return h.editConfigureMenu(c, msg, from.ID, c.T("commands.groups.recap.commands.configureRecap.status.pinOn"))
}

// manualRecapVerifyBudget is how long a manual recap waits for messages
// deleted on Telegram to be found.
const manualRecapVerifyBudget = 15 * time.Second

// handleCallbackQuerySelectHours handles the callback query and sends a Rich Message recap.
// Both UI labels and generated recap text use the configured language of the
// summarized group, also when the recap is requested from a private chat.
func (h *CallbackQueryHandler) handleCallbackQuerySelectHours(c *tgbot.Context) (tgbot.Response, error) {
	// Generating a recap takes longer than Telegram waits for an answer, so
	// the query is answered right away.
	newCallbackAnswer(c).send()

	messageID := c.Update.CallbackQuery.Message.MessageID
	replyToMessage := c.Update.CallbackQuery.Message.ReplyToMessage

	var data recap.SelectHourCallbackQueryData
	err := c.BindFromCallbackQueryData(&data)
	if err != nil {
		return nil, tgbot.NewExceptionError(err).WithMessage(c.T("commands.groups.recap.commands.recap.failed")).WithReply(replyToMessage)
	}
	if !lo.Contains(RecapSelectHourAvailable, data.Hour) {
		return nil, tgbot.NewExceptionError(fmt.Errorf("invalid hour: %d", data.Hour)).WithReply(replyToMessage)
	}

	return h.executeSelectHoursRecap(c, data, messageID, replyToMessage)
}

func (h *CallbackQueryHandler) executeSelectHoursRecap(
	c *tgbot.Context,
	data recap.SelectHourCallbackQueryData,
	messageID int,
	replyToMessage *tgbotapi.Message,
) (tgbot.Response, error) {
	groupLanguage := c.LanguageForChat(data.ChatID)
	locale := chathistories.NewRecapLocale(c.I18n, groupLanguage)
	duration := i18n.M{"Duration": locale.HourCount(data.Hour)}

	inProgressText := c.TForChat(data.ChatID, "commands.groups.recap.commands.recap.generating", duration)
	if data.RecapMode == tgchat.AutoRecapSendModeOnlyPrivateSubscriptions {
		inProgressText = c.TForChat(data.ChatID, "commands.groups.recap.commands.recap.generatingForGroup", i18n.M{
			"Duration":  locale.HourCount(data.Hour),
			"ChatTitle": tgbot.EscapeHTMLSymbols(data.ChatTitle),
		})
	}

	editConfig := tgbotapi.NewEditMessageTextAndMarkup(
		c.Update.CallbackQuery.Message.Chat.ID,
		messageID,
		inProgressText,
		tgbotapi.NewInlineKeyboardMarkup([]tgbotapi.InlineKeyboardButton{}),
	)
	editConfig.ParseMode = tgbotapi.ModeHTML

	_, err := c.Bot.Request(editConfig)
	if err != nil {
		h.logger.Error("failed to edit message", zap.Error(err))
	}

	failedText := c.TForChat(data.ChatID, "commands.groups.recap.commands.recap.failed")

	// Convert hour (int64) to time.Duration
	hourDuration := time.Duration(data.Hour) * time.Hour
	window, err := h.chatHistories.FindRecapWindow(data.ChatID, hourDuration)
	if err != nil {
		return nil, tgbot.NewExceptionError(err).WithMessage(failedText).WithReply(replyToMessage)
	}

	// Messages deleted on Telegram are left out before anything reads the
	// window, and only the verified window is read from here on. Someone is
	// waiting for this recap, so checking gets a shorter budget than
	// automatic recaps.
	if len(window.Histories) > 0 {
		verifyCtx, cancel := context.WithTimeout(context.Background(), manualRecapVerifyBudget)
		verifyChatType := telegram.ChatType(window.Histories[len(window.Histories)-1].ChatType)
		window = h.chatHistories.VerifyRecapWindow(verifyCtx, h.verifier, data.ChatID, verifyChatType, window)

		cancel()
	}

	histories := window.Histories
	if len(histories) <= 5 {
		errMessage := c.TForChat(data.ChatID, "commands.groups.recap.commands.recap.notEnoughMessages", duration)
		if data.RecapMode == tgchat.AutoRecapSendModeOnlyPrivateSubscriptions {
			errMessage = c.TForChat(data.ChatID, "commands.groups.recap.commands.recap.notEnoughMessagesPrivate", duration)
		}

		return nil, tgbot.NewMessageError(errMessage).WithReply(replyToMessage)
	}

	chatType := telegram.ChatType(histories[len(histories)-1].ChatType)

	recapResult, err := h.chatHistories.SummarizeRecapWindowReusingRecaps(data.ChatID, chatType, window, groupLanguage)
	if err != nil {
		return nil, tgbot.NewExceptionError(err).WithMessage(failedText).WithReply(replyToMessage)
	}

	recapTrace := recapResult.Trace
	summarizations := lo.Filter(recapResult.Summaries, func(item string, _ int) bool { return item != "" })
	if len(summarizations) == 0 {
		return nil, tgbot.NewMessageError(failedText).WithReply(replyToMessage)
	}

	actorName := strings.TrimSpace(c.Update.CallbackQuery.From.FirstName + " " + c.Update.CallbackQuery.From.LastName)
	if actorName == "" {
		actorName = c.Update.CallbackQuery.From.UserName
	}
	groupName := strings.TrimSpace(data.ChatTitle)
	if groupName == "" {
		groupName = c.TForChat(data.ChatID, "commands.groups.recap.commands.recap.currentChat")
	}

	condensedSummary, condensedTrace, genErr := h.chatHistories.GenRecapCondensed(data.ChatID, histories, recapResult, groupLanguage)
	condensedSummary = strings.TrimSpace(condensedSummary)
	if genErr != nil || condensedSummary == "" {
		condensedSummary = chathistories.FallbackCondensedSummary(summarizations, locale.FallbackCondensedText(data.Hour))
	}

	summaryConfig := chathistories.RichRecapSummaryConfig{
		Locale:             locale,
		Title:              groupName,
		Hours:              int(data.Hour),
		InitiatorName:      actorName,
		InitiatorUserID:    c.Update.CallbackQuery.From.ID,
		CondensedSummary:   condensedSummary,
		GeneralGroupNotice: chatType == telegram.ChatTypeGroup,
		CondensedTrace:     condensedTrace,
		RecapTrace:         recapTrace,
		RecapReuse:         recapResult.Reuse,
	}

	deliveryChatType := telegram.ChatType(c.Update.CallbackQuery.Message.Chat.Type)
	isGroupPublicDelivery := data.RecapMode != tgchat.AutoRecapSendModeOnlyPrivateSubscriptions &&
		(deliveryChatType == telegram.ChatTypeGroup || deliveryChatType == telegram.ChatTypeSuperGroup)

	var parts []string
	if isGroupPublicDelivery {
		prepared := h.chatHistories.PrepareGroupMultilingualRecap(context.Background(), chathistories.PrepareGroupMultilingualRecapParams{
			ChatID:            data.ChatID,
			ChatType:          chatType,
			DefaultLanguage:   groupLanguage,
			I18n:              c.I18n,
			SummaryTemplate:   summaryConfig,
			CondensedSummary:  condensedSummary,
			DetailedSummaries: recapResult.UnresolvedSummaries,
			VirtualToReal:     recapResult.VirtualToReal,
		})
		parts = prepared.Parts
	} else {
		recapSummary := chathistories.BuildRichRecapSummary(summaryConfig)
		parts = chathistories.ComposeRichRecapMessages(recapSummary, summarizations)
	}
	if len(parts) == 0 {
		return nil, tgbot.NewMessageError(failedText).WithReply(replyToMessage)
	}

	replyToMessageID := 0
	if replyToMessage != nil {
		replyToMessageID = replyToMessage.MessageID
	}

	sentMessages, sendErr := recapdelivery.SendRichRecapParts(c.Bot, recapdelivery.Config{
		ChatID:                   c.Update.CallbackQuery.Message.Chat.ID,
		Parts:                    parts,
		ReplyToMessageID:         replyToMessageID,
		AllowSendingWithoutReply: true,
	})
	if sendErr != nil {
		h.logger.Error("failed to send rich chat recap",
			zap.Error(sendErr),
			zap.Int64("chat_id", c.Update.CallbackQuery.Message.Chat.ID),
			zap.Int("sent_message_count", len(sentMessages)),
		)
	} else {
		h.logger.Info("sent rich chat recap",
			zap.Int64("chat_id", c.Update.CallbackQuery.Message.Chat.ID),
			zap.Int("message_count", len(sentMessages)),
		)
	}

	// Delete the "Generating..." message even when sending failed: its inline
	// keyboard was already cleared, so leaving it behind would strand an
	// unusable placeholder in the chat.
	deleteConfig := tgbotapi.NewDeleteMessage(c.Update.CallbackQuery.Message.Chat.ID, messageID)
	_, delErr := c.Bot.Request(deleteConfig)
	if delErr != nil {
		h.logger.Error("failed to delete waiting message", zap.Error(delErr))
	}

	if sendErr != nil {
		return nil, tgbot.NewExceptionError(sendErr).WithMessage(c.TForChat(data.ChatID, "commands.groups.recap.commands.recap.sendFailed")).WithReply(replyToMessage)
	}

	return nil, nil // Indicate success
}
