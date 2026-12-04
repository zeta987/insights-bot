package recap

import (
	"errors"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"github.com/nekomeowww/insights-bot/ent"
	"github.com/nekomeowww/insights-bot/internal/models/tgchats"
	"github.com/nekomeowww/insights-bot/pkg/bots/tgbot"
	"github.com/nekomeowww/insights-bot/pkg/i18n"
	"github.com/nekomeowww/insights-bot/pkg/types/bot/handlers/recap"
	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
	"github.com/nekomeowww/insights-bot/pkg/types/tgchat"
)

// Callback routes of the /configure_recap menu and the /language panel.
const (
	configureToggleRoute      = "recap/configure/toggle"
	configureAssignModeRoute  = "recap/configure/assign_mode"
	configureCompleteRoute    = "recap/configure/complete"
	configureRatesPerDayRoute = "recap/configure/auto_recap_rates_per_day"
	configurePinRoute         = "recap/configure/pin"
	configureLanguageRoute    = "recap/configure/language"
	nopRoute                  = "nop"
)

// selectedOptionPrefix marks the current choice of a row of options.
const selectedOptionPrefix = "🔘 "

// defaultAutoRecapRatesPerDay is shown until a group picks a rate.
const defaultAutoRecapRatesPerDay = 4

// optionLabel marks label as the current choice when selected.
func optionLabel(selected bool, label string) string {
	if selected {
		return selectedOptionPrefix + label
	}

	return label
}

// callbackDataAssigner stores action data for a callback route and returns
// the callback data of the button, see tgbot.Bot.AssignOneCallbackQueryData.
// Tests replace it to build keyboards without Redis.
type callbackDataAssigner func(route string, data any) (string, error)

// recapMenuState is what the /configure_recap menu shows.
type recapMenuState struct {
	RecapOn     bool
	Mode        tgchat.AutoRecapSendMode
	RatesPerDay int
	PinOn       bool
	// Language is the group's canonical UI language code.
	Language string
}

// newRecapMenuState fills the menu state from the stored options, which are
// nil for groups that never changed a recap setting.
func newRecapMenuState(recapOn bool, options *ent.TelegramChatRecapsOptions, language string) recapMenuState {
	state := recapMenuState{
		RecapOn:     recapOn,
		Mode:        tgchat.AutoRecapSendModePublicly,
		RatesPerDay: defaultAutoRecapRatesPerDay,
		Language:    language,
	}
	if options == nil {
		return state
	}

	state.Mode = tgchat.AutoRecapSendMode(options.AutoRecapSendMode)
	state.PinOn = options.PinAutoRecapMessage

	if options.AutoRecapRatesPerDay != 0 {
		state.RatesPerDay = options.AutoRecapRatesPerDay
	}

	return state
}

// recapSettingsReader reads the recap settings that the /configure_recap
// menu shows. *tgchats.Model implements it; tests use a fake.
type recapSettingsReader interface {
	HasChatHistoriesRecapEnabledForGroups(chatID int64, chatTitle string) (bool, error)
	FindOneRecapsOption(chatID int64) (*ent.TelegramChatRecapsOptions, error)
}

var _ recapSettingsReader = (*tgchats.Model)(nil)

// loadRecapMenuState reads the current settings of a group.
func loadRecapMenuState(c *tgbot.Context, chats recapSettingsReader, chatID int64, chatTitle string) (recapMenuState, error) {
	has, err := chats.HasChatHistoriesRecapEnabledForGroups(chatID, chatTitle)
	if err != nil {
		return recapMenuState{}, err
	}

	options, err := chats.FindOneRecapsOption(chatID)
	if err != nil {
		return recapMenuState{}, err
	}

	return newRecapMenuState(has, options, c.LanguageForChat(chatID)), nil
}

// languageHeaderText names the language row in every language at once, so
// a reader finds it whatever the current UI language is.
const languageHeaderText = "🌐 Language / 語言 / 语言"

// Panels that a language button re-renders in the new language.
const (
	languagePanelConfigure  = "configure"
	languagePanelStandalone = "language"
)

// languageButton is one choice of the language row.
type languageButton struct {
	Language string
	Label    string
}

// newLanguageButtons lists the supported UI languages by their native
// names, marking current.
func newLanguageButtons(current string) []languageButton {
	languages := i18n.SupportedUILanguages()
	buttons := make([]languageButton, 0, len(languages))

	for _, language := range languages {
		buttons = append(buttons, languageButton{
			Language: language,
			Label:    optionLabel(language == current, i18n.UILanguageNativeName(language)),
		})
	}

	return buttons
}

// newLanguageKeyboardRows returns the language header row and the row of
// language buttons. Each button carries the panel to re-render after the
// change.
func newLanguageKeyboardRows(assign callbackDataAssigner, panel string, chatID, fromID int64, current string) ([][]tgbotapi.InlineKeyboardButton, error) {
	nopData, err := assign(nopRoute, "")
	if err != nil {
		return nil, err
	}

	buttons := newLanguageButtons(current)
	languageRow := make([]tgbotapi.InlineKeyboardButton, 0, len(buttons))

	for _, button := range buttons {
		data, err := assign(configureLanguageRoute, recap.ConfigureRecapLanguageActionData{
			Language: button.Language,
			ChatID:   chatID,
			FromID:   fromID,
			Panel:    panel,
		})
		if err != nil {
			return nil, err
		}

		languageRow = append(languageRow, tgbotapi.NewInlineKeyboardButtonData(button.Label, data))
	}

	return [][]tgbotapi.InlineKeyboardButton{
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(languageHeaderText, nopData)),
		languageRow,
	}, nil
}

// newRecapInlineKeyboardMarkup builds the /configure_recap menu, labeled in
// the language of c. The recap-off layout leaves out the rate and pin rows;
// both layouts end with the language rows and the done button.
func newRecapInlineKeyboardMarkup(
	c *tgbot.Context,
	assign callbackDataAssigner,
	chatID int64,
	fromID int64,
	state recapMenuState,
) (tgbotapi.InlineKeyboardMarkup, error) {
	nopData, err := assign(nopRoute, "")
	if err != nil {
		return tgbotapi.InlineKeyboardMarkup{}, err
	}

	toggleOnData, err := assign(configureToggleRoute, recap.ConfigureRecapToggleActionData{Status: true, ChatID: chatID, FromID: fromID})
	if err != nil {
		return tgbotapi.InlineKeyboardMarkup{}, err
	}

	toggleOffData, err := assign(configureToggleRoute, recap.ConfigureRecapToggleActionData{Status: false, ChatID: chatID, FromID: fromID})
	if err != nil {
		return tgbotapi.InlineKeyboardMarkup{}, err
	}

	publicData, err := assign(configureAssignModeRoute, recap.ConfigureRecapAssignModeActionData{Mode: tgchat.AutoRecapSendModePublicly, ChatID: chatID, FromID: fromID})
	if err != nil {
		return tgbotapi.InlineKeyboardMarkup{}, err
	}

	privateData, err := assign(configureAssignModeRoute, recap.ConfigureRecapAssignModeActionData{Mode: tgchat.AutoRecapSendModeOnlyPrivateSubscriptions, ChatID: chatID, FromID: fromID})
	if err != nil {
		return tgbotapi.InlineKeyboardMarkup{}, err
	}

	completeData, err := assign(configureCompleteRoute, recap.ConfigureRecapCompleteActionData{ChatID: chatID, FromID: fromID})
	if err != nil {
		return tgbotapi.InlineKeyboardMarkup{}, err
	}

	languageRows, err := newLanguageKeyboardRows(assign, languagePanelConfigure, chatID, fromID, state.Language)
	if err != nil {
		return tgbotapi.InlineKeyboardMarkup{}, err
	}

	language := c.Language()
	on := c.T("commands.groups.recap.commands.configureRecap.menu.enabled")
	off := c.T("commands.groups.recap.commands.configureRecap.menu.disabled")
	publicly := tgchat.AutoRecapSendModePublicly.Label(c.I18n, language)
	privately := tgchat.AutoRecapSendModeOnlyPrivateSubscriptions.Label(c.I18n, language)

	rows := [][]tgbotapi.InlineKeyboardButton{
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(c.T("commands.groups.recap.commands.configureRecap.menu.recapHeader"), nopData),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(optionLabel(state.RecapOn, on), toggleOnData),
			tgbotapi.NewInlineKeyboardButtonData(optionLabel(!state.RecapOn, off), toggleOffData),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(c.T("commands.groups.recap.commands.configureRecap.menu.deliveryHeader"), nopData),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(optionLabel(state.Mode == tgchat.AutoRecapSendModePublicly, publicly), publicData),
			tgbotapi.NewInlineKeyboardButtonData(optionLabel(state.Mode == tgchat.AutoRecapSendModeOnlyPrivateSubscriptions, privately), privateData),
		),
	}

	if state.RecapOn {
		rateRow := make([]tgbotapi.InlineKeyboardButton, 0, 3)

		for _, rates := range []int{2, 3, 4} {
			ratesData, err := assign(configureRatesPerDayRoute, recap.ConfigureAutoRecapRatesPerDayActionData{Rates: rates, ChatID: chatID, FromID: fromID})
			if err != nil {
				return tgbotapi.InlineKeyboardMarkup{}, err
			}

			rateRow = append(rateRow, tgbotapi.NewInlineKeyboardButtonData(
				optionLabel(state.RatesPerDay == rates, c.T("commands.groups.recap.commands.configureRecap.menu.ratesOption", i18n.M{"Rates": rates})),
				ratesData,
			))
		}

		pinData, err := assign(configurePinRoute, recap.ConfigureRecapPinMessageData{Status: true, ChatID: chatID})
		if err != nil {
			return tgbotapi.InlineKeyboardMarkup{}, err
		}

		unpinData, err := assign(configurePinRoute, recap.ConfigureRecapPinMessageData{Status: false, ChatID: chatID})
		if err != nil {
			return tgbotapi.InlineKeyboardMarkup{}, err
		}

		rows = append(rows,
			tgbotapi.NewInlineKeyboardRow(
				tgbotapi.NewInlineKeyboardButtonData(c.T("commands.groups.recap.commands.configureRecap.menu.ratesHeader"), nopData),
			),
			rateRow,
			tgbotapi.NewInlineKeyboardRow(
				tgbotapi.NewInlineKeyboardButtonData(c.T("commands.groups.recap.commands.configureRecap.menu.pinHeader"), nopData),
			),
			tgbotapi.NewInlineKeyboardRow(
				tgbotapi.NewInlineKeyboardButtonData(optionLabel(state.PinOn, on), pinData),
				tgbotapi.NewInlineKeyboardButtonData(optionLabel(!state.PinOn, off), unpinData),
			),
		)
	}

	rows = append(rows, languageRows...)
	rows = append(rows, tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData(c.T("commands.groups.recap.commands.configureRecap.menu.done"), completeData),
	))

	return tgbotapi.NewInlineKeyboardMarkup(rows...), nil
}

// configureRecapText is the text of the /configure_recap menu: the
// instruction, followed by statusLine when it is not empty.
func configureRecapText(c *tgbot.Context, statusLine string) string {
	text := c.T("commands.groups.recap.commands.configureRecap.instruction")
	if statusLine == "" {
		return text
	}

	return text + "\n\n" + statusLine
}

// renderConfigureRecapMenu loads the settings of a group and renders the
// /configure_recap menu text and keyboard in the language of c.
func renderConfigureRecapMenu(
	c *tgbot.Context,
	chats recapSettingsReader,
	assign callbackDataAssigner,
	chatID int64,
	chatTitle string,
	fromID int64,
	statusLine string,
) (string, tgbotapi.InlineKeyboardMarkup, error) {
	state, err := loadRecapMenuState(c, chats, chatID, chatTitle)
	if err != nil {
		return "", tgbotapi.InlineKeyboardMarkup{}, err
	}

	markup, err := newRecapInlineKeyboardMarkup(c, assign, chatID, fromID, state)
	if err != nil {
		return "", tgbotapi.InlineKeyboardMarkup{}, err
	}

	return configureRecapText(c, statusLine), markup, nil
}

func (h *CommandHandler) handleConfigureRecapCommand(c *tgbot.Context) (tgbot.Response, error) {
	chatType := telegram.ChatType(c.Update.Message.Chat.Type)
	if !isGroupChat(chatType) {
		return nil, tgbot.NewMessageError(c.T("commands.groups.recap.commands.configureRecap.groupsOnly")).WithReply(c.Update.Message)
	}

	chatID := c.Update.Message.Chat.ID

	err := checkBotIsAdmin(c.Bot, chatID)
	if err == nil {
		err = checkGroupAdmin(c.Bot, chatID, chatType, c.Update.Message.From)
	}
	if err != nil {
		if errors.Is(err, errOperationCanNotBeDone) || errors.Is(err, errAdministratorPermissionRequired) {
			return nil, tgbot.
				NewMessageError(permissionErrorMessage(c, err)).
				WithReply(c.Update.Message).
				WithParseModeHTML()
		}

		return nil, tgbot.
			NewExceptionError(err).
			WithMessage(c.T("commands.groups.recap.commands.configureRecap.errors.unavailable")).
			WithReply(c.Update.Message)
	}

	text, markup, err := renderConfigureRecapMenu(c, h.tgchats, c.Bot.AssignOneCallbackQueryData, chatID, c.Update.Message.Chat.Title, c.Update.Message.From.ID, "")
	if err != nil {
		return nil, tgbot.
			NewExceptionError(err).
			WithMessage(c.T("commands.groups.recap.commands.configureRecap.errors.unavailable")).
			WithReply(c.Update.Message)
	}

	return c.
		NewMessageReplyTo(text, c.Update.Message.MessageID).
		WithReplyMarkup(markup).
		WithParseModeHTML(), nil
}
