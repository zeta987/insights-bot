package recap

import (
	"errors"
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"go.uber.org/zap"

	"github.com/nekomeowww/insights-bot/internal/models/tgchats"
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

// uiLanguageStore stores the UI language of a group. *tgchats.Model
// implements it; tests use a fake.
type uiLanguageStore interface {
	SetUILanguage(chatID int64, chatType telegram.ChatType, chatTitle string, lang string) error
}

var _ uiLanguageStore = (*tgchats.Model)(nil)

// languageTap decides what a tap on a language button of the
// /configure_recap menu or the /language panel does. Its dependencies are
// interfaces, so tests run it without Telegram, Redis or the database.
type languageTap struct {
	checker  chatMemberChecker
	store    uiLanguageStore
	settings recapSettingsReader
	assign   callbackDataAssigner
}

// panelEdit is the new text and keyboard of a panel.
type panelEdit struct {
	text   string
	markup tgbotapi.InlineKeyboardMarkup
}

// languageTapOutcome is the answer to a tap on a language button and the
// panel to show afterwards.
type languageTapOutcome struct {
	// answer is shown as a toast, or as an alert when alert is set. An
	// empty answer only stops the loading indicator.
	answer string
	alert  bool
	// edit, when not nil, replaces the text and keyboard of the panel.
	edit *panelEdit
}

func languageTapToast(text string) languageTapOutcome {
	return languageTapOutcome{answer: text}
}

func languageTapAlert(text string) languageTapOutcome {
	return languageTapOutcome{answer: text, alert: true}
}

// panelShowsLanguage reports whether the panel in msg already shows
// language: both panels end with the language row and the done button, so
// their labels give away the marked language and the UI language.
func panelShowsLanguage(c *tgbot.Context, msg *tgbotapi.Message, language string) bool {
	if msg == nil || msg.ReplyMarkup == nil {
		return false
	}

	rows := msg.ReplyMarkup.InlineKeyboard
	if len(rows) < 2 {
		return false
	}

	languageRow := rows[len(rows)-2]
	doneRow := rows[len(rows)-1]

	buttons := newLanguageButtons(language)
	if len(languageRow) != len(buttons) {
		return false
	}

	for index, button := range buttons {
		if languageRow[index].Text != button.Label {
			return false
		}
	}

	return len(doneRow) == 1 && doneRow[0].Text == c.T("commands.groups.recap.commands.configureRecap.menu.done")
}

// isOpenedByAnonymousAdmin reports whether the panel in msg replies to a
// command sent by an anonymous administrator, which every administrator may
// then use.
func (t languageTap) isOpenedByAnonymousAdmin(msg *tgbotapi.Message) bool {
	return msg.ReplyToMessage != nil && t.checker.IsGroupAnonymousBot(msg.ReplyToMessage.From)
}

// render renders panel, the /language panel or the /configure_recap menu,
// in the language of c.
func (t languageTap) render(c *tgbot.Context, msg *tgbotapi.Message, panel string, fromID int64, statusLine string) (*panelEdit, error) {
	var (
		text   string
		markup tgbotapi.InlineKeyboardMarkup
		err    error
	)

	if panel == languagePanelStandalone {
		text, markup, err = renderLanguagePanel(c, t.assign, msg.Chat.ID, fromID, statusLine)
	} else {
		text, markup, err = renderConfigureRecapMenu(c, t.settings, t.assign, msg.Chat.ID, msg.Chat.Title, fromID, statusLine)
	}
	if err != nil {
		return nil, err
	}

	return &panelEdit{text: text, markup: markup}, nil
}

// decide handles a tap by from on a language button of the panel in msg,
// whose action data is actionData.
func (t languageTap) decide(c *tgbot.Context, msg *tgbotapi.Message, from *tgbotapi.User, actionData recap.ConfigureRecapLanguageActionData) languageTapOutcome {
	chatID := msg.Chat.ID
	chatType := telegram.ChatType(msg.Chat.Type)

	// Check the permission before the same-actor check, so that members who
	// are not administrators learn why nothing happens.
	err := checkLanguagePermission(t.checker, chatID, chatType, from)
	if err != nil {
		switch {
		case errors.Is(err, errAdministratorPermissionRequired):
			return languageTapAlert(c.T("commands.groups.recap.commands.language.adminsOnly"))
		case errors.Is(err, errGroupChatRequired):
			return languageTapAlert(c.T("commands.groups.recap.commands.language.groupsOnly"))
		default:
			c.Logger.Error("failed to check language permission", zap.Error(err), zap.Int64("chat_id", chatID))
			return languageTapAlert(c.T("commands.groups.recap.commands.language.checkFailed"))
		}
	}

	if actionData.ChatID != chatID {
		c.Logger.Debug("language callback query is not from the same chat",
			zap.Int64("chat_id", chatID),
			zap.Int64("action_data_chat_id", actionData.ChatID),
		)

		return languageTapOutcome{}
	}
	// A panel belongs to the administrator who opened it, unless an
	// anonymous administrator did.
	if actionData.FromID != from.ID && !t.isOpenedByAnonymousAdmin(msg) {
		return languageTapToast(c.T("commands.groups.recap.commands.language.notYourPanel"))
	}
	if !i18n.IsSupportedUILanguage(actionData.Language) {
		return languageTapAlert(c.T("system.errors.invalidCallbackAction"))
	}

	languageName := i18n.UILanguageNativeName(actionData.Language)

	if c.LanguageForChat(chatID) == actionData.Language {
		unchanged := languageTapToast(c.T("commands.groups.recap.commands.language.unchanged", i18n.M{"Language": languageName}))
		// The panel may still show another language, for example after the
		// language was changed from another panel; it then catches up.
		if panelShowsLanguage(c, msg, actionData.Language) {
			return unchanged
		}

		edit, err := t.render(c, msg, actionData.Panel, from.ID, "")
		if err != nil {
			c.Logger.Error("failed to render stale language panel", zap.Error(err), zap.Int64("chat_id", chatID))
			return unchanged
		}

		unchanged.edit = edit

		return unchanged
	}

	err = t.store.SetUILanguage(chatID, chatType, msg.Chat.Title, actionData.Language)
	if err != nil {
		c.Logger.Error("failed to set UI language", zap.Error(err), zap.Int64("chat_id", chatID), zap.String("language", actionData.Language))
		return languageTapAlert(c.T("commands.groups.recap.commands.language.saveFailed"))
	}

	// Everything below renders in the new language.
	c.InvalidateLanguage(chatID)

	changed := languageTapToast(c.T("commands.groups.recap.commands.language.toast", i18n.M{"Language": languageName}))
	statusLine := c.T("commands.groups.recap.commands.language.changed", i18n.M{"Language": languageName})

	edit, err := t.render(c, msg, actionData.Panel, from.ID, statusLine)
	if err != nil {
		c.Logger.Error("failed to render panel after changing UI language", zap.Error(err), zap.Int64("chat_id", chatID))
		return changed
	}

	changed.edit = edit

	return changed
}

// isMessageNotModifiedErr reports whether Telegram refused an edit because
// the message already has that content.
func isMessageNotModifiedErr(err error) bool {
	var apiErr *tgbotapi.Error
	if !errors.As(err, &apiErr) {
		return false
	}

	return strings.Contains(apiErr.Message, "message is not modified")
}

// handleCallbackQueryLanguage stores the UI language picked in the
// /configure_recap menu or the /language panel, then re-renders that panel
// in the new language.
func (h *CallbackQueryHandler) handleCallbackQueryLanguage(c *tgbot.Context) (tgbot.Response, error) {
	answer := newCallbackAnswer(c)
	defer answer.send()

	msg := c.Update.CallbackQuery.Message

	var actionData recap.ConfigureRecapLanguageActionData

	err := c.BindFromCallbackQueryData(&actionData)
	if err != nil {
		rejectUnreadableAction(c, answer, configureLanguageRoute, err)

		return nil, nil
	}

	tap := languageTap{
		checker:  c.Bot,
		store:    h.tgchats,
		settings: h.tgchats,
		assign:   c.Bot.AssignOneCallbackQueryData,
	}

	deliverLanguageTap(answer, tap.decide(c, msg, c.Update.CallbackQuery.From, actionData), func(edit *panelEdit) {
		// The edit is sent here rather than returned, so that a panel another
		// tap already brought up to date does not log an error.
		config := tgbotapi.NewEditMessageTextAndMarkup(msg.Chat.ID, msg.MessageID, edit.text, edit.markup)
		config.ParseMode = tgbotapi.ModeHTML

		_, err := c.Bot.Request(config)
		if err != nil && !isMessageNotModifiedErr(err) {
			h.logger.Error("failed to edit language panel", zap.Error(err), zap.Int64("chat_id", msg.Chat.ID))
		}
	})

	return nil, nil
}

// deliverLanguageTap answers the tap first and edits the panel after, so the
// loading indicator on the button stops at once, however long the edit
// takes. The answer is sent once; a deferred send of the handler then does
// nothing.
func deliverLanguageTap(answer *callbackAnswer, outcome languageTapOutcome, editPanel func(*panelEdit)) {
	if outcome.alert {
		answer.alert(outcome.answer)
	} else {
		answer.toast(outcome.answer)
	}

	answer.send()

	if outcome.edit != nil {
		editPanel(outcome.edit)
	}
}
