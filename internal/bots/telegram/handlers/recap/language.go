package recap

import (
	"errors"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"go.uber.org/zap"

	"github.com/nekomeowww/insights-bot/pkg/bots/tgbot"
	"github.com/nekomeowww/insights-bot/pkg/i18n"
	"github.com/nekomeowww/insights-bot/pkg/types/bot/handlers/recap"
	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
)

// languagePanelText is the text of the /language panel: the explanation,
// followed by statusLine when it is not empty.
func languagePanelText(c *tgbot.Context, statusLine string) string {
	text := c.T("commands.groups.recap.commands.language.panel")
	if statusLine == "" {
		return text
	}

	return text + "\n\n" + statusLine
}

// renderLanguagePanel renders the /language panel of a group in the language
// of c: the language rows and a done button.
func renderLanguagePanel(c *tgbot.Context, assign callbackDataAssigner, chatID, fromID int64, statusLine string) (string, tgbotapi.InlineKeyboardMarkup, error) {
	rows, err := newLanguageKeyboardRows(assign, languagePanelStandalone, chatID, fromID, c.LanguageForChat(chatID))
	if err != nil {
		return "", tgbotapi.InlineKeyboardMarkup{}, err
	}

	doneData, err := assign(configureCompleteRoute, recap.ConfigureRecapCompleteActionData{ChatID: chatID, FromID: fromID})
	if err != nil {
		return "", tgbotapi.InlineKeyboardMarkup{}, err
	}

	rows = append(rows, tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData(c.T("commands.groups.recap.commands.configureRecap.menu.done"), doneData),
	))

	return languagePanelText(c, statusLine), tgbotapi.NewInlineKeyboardMarkup(rows...), nil
}

// handleLanguageCommand opens the language panel of a group for its
// administrators. The bot does not need to be an administrator. Private
// chats always follow the Telegram app language of the user.
func (h *CommandHandler) handleLanguageCommand(c *tgbot.Context) (tgbot.Response, error) {
	message := c.Update.Message
	chatType := telegram.ChatType(message.Chat.Type)

	if chatType == telegram.ChatTypePrivate {
		return nil, tgbot.NewMessageError(c.T("commands.groups.recap.commands.language.privateChat")).WithReply(message)
	}

	err := checkLanguagePermission(c.Bot, message.Chat.ID, chatType, message.From)
	if err != nil {
		switch {
		case errors.Is(err, errGroupChatRequired):
			return nil, tgbot.NewMessageError(c.T("commands.groups.recap.commands.language.groupsOnly")).WithReply(message)
		case errors.Is(err, errAdministratorPermissionRequired):
			return nil, tgbot.NewMessageError(c.T("commands.groups.recap.commands.language.adminsOnly")).WithReply(message)
		default:
			return nil, tgbot.
				NewExceptionError(err).
				WithMessage(c.T("commands.groups.recap.commands.language.checkFailed")).
				WithReply(message)
		}
	}

	text, markup, err := renderLanguagePanel(c, c.Bot.AssignOneCallbackQueryData, message.Chat.ID, message.From.ID, "")
	if err != nil {
		return nil, tgbot.NewExceptionError(err).WithReply(message)
	}

	// The panel replies to the command so that taps from other
	// administrators pass the same-actor check when an anonymous
	// administrator sent it.
	return c.NewMessageReplyTo(text, message.MessageID).WithReplyMarkup(markup).WithParseModeHTML(), nil
}

// handleCallbackQueryLanguage stores the UI language picked in the
// /configure_recap menu or the /language panel, then re-renders that panel
// in the new language.
func (h *CallbackQueryHandler) handleCallbackQueryLanguage(c *tgbot.Context) (tgbot.Response, error) {
	answer := newCallbackAnswer(c)
	defer answer.send()

	msg := c.Update.CallbackQuery.Message
	from := c.Update.CallbackQuery.From
	chatID := msg.Chat.ID
	chatType := telegram.ChatType(msg.Chat.Type)

	var actionData recap.ConfigureRecapLanguageActionData

	err := c.BindFromCallbackQueryData(&actionData)
	if err != nil {
		h.logger.Error("failed to bind language callback query data", zap.Error(err), zap.Int64("chat_id", chatID))
		answer.alert(c.T("system.errors.invalidCallbackAction"))

		return nil, nil
	}

	// Check the permission before the same-actor check, so that members who
	// are not administrators learn why nothing happens.
	err = checkLanguagePermission(c.Bot, chatID, chatType, from)
	if err != nil {
		switch {
		case errors.Is(err, errAdministratorPermissionRequired):
			answer.alert(c.T("commands.groups.recap.commands.language.adminsOnly"))
		case errors.Is(err, errGroupChatRequired):
			answer.alert(c.T("commands.groups.recap.commands.language.groupsOnly"))
		default:
			h.logger.Error("failed to check language permission", zap.Error(err), zap.Int64("chat_id", chatID))
			answer.alert(c.T("commands.groups.recap.commands.language.checkFailed"))
		}

		return nil, nil
	}

	if shouldSkipCallbackQueryHandlingByCheckingActionData(c, actionData, chatID, from.ID) {
		return nil, nil
	}
	if !i18n.IsSupportedUILanguage(actionData.Language) {
		answer.alert(c.T("system.errors.invalidCallbackAction"))
		return nil, nil
	}

	languageName := i18n.UILanguageNativeName(actionData.Language)

	// Editing a message to the same content fails, so an unchanged choice
	// only gets a toast.
	if c.LanguageForChat(chatID) == actionData.Language {
		answer.toast(c.T("commands.groups.recap.commands.language.unchanged", i18n.M{"Language": languageName}))
		return nil, nil
	}

	err = h.tgchats.SetUILanguage(chatID, chatType, msg.Chat.Title, actionData.Language)
	if err != nil {
		h.logger.Error("failed to set UI language", zap.Error(err), zap.Int64("chat_id", chatID), zap.String("language", actionData.Language))
		answer.alert(c.T("commands.groups.recap.commands.language.saveFailed"))

		return nil, nil
	}

	// Everything below renders in the new language.
	c.InvalidateLanguage(chatID)
	answer.toast(c.T("commands.groups.recap.commands.language.toast", i18n.M{"Language": languageName}))

	statusLine := c.T("commands.groups.recap.commands.language.changed", i18n.M{"Language": languageName})

	var (
		text   string
		markup tgbotapi.InlineKeyboardMarkup
	)

	if actionData.Panel == languagePanelStandalone {
		text, markup, err = renderLanguagePanel(c, c.Bot.AssignOneCallbackQueryData, chatID, from.ID, statusLine)
	} else {
		text, markup, err = renderConfigureRecapMenu(c, h.tgchats, chatID, msg.Chat.Title, from.ID, statusLine)
	}
	if err != nil {
		h.logger.Error("failed to render panel after changing UI language", zap.Error(err), zap.Int64("chat_id", chatID))
		return nil, nil
	}

	return c.NewEditMessageTextAndReplyMarkup(msg.MessageID, text, markup).WithParseModeHTML(), nil
}
