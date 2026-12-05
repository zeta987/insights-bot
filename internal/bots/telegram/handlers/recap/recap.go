package recap

import (
	"github.com/nekomeowww/insights-bot/internal/models/chathistories"
	"github.com/nekomeowww/insights-bot/pkg/bots/tgbot"
	"go.uber.org/fx"
)

func NewModules() fx.Option {
	return fx.Options(
		fx.Provide(NewHandlers()),
		fx.Provide(NewRecapCommandHandler()),
		fx.Provide(NewCallbackQueryHandler()),
	)
}

type NewHandlersParams struct {
	fx.In

	Command       *CommandHandler
	CallbackQuery *CallbackQueryHandler
}

type Handlers struct {
	command       *CommandHandler
	callbackQuery *CallbackQueryHandler
}

func NewHandlers() func(NewHandlersParams) *Handlers {
	return func(param NewHandlersParams) *Handlers {
		return &Handlers{
			command:       param.Command,
			callbackQuery: param.CallbackQuery,
		}
	}
}

func (h *Handlers) Install(dispatcher *tgbot.Dispatcher) {
	dispatcher.OnCommandGroup(func(c *tgbot.Context) string {
		return c.T("commands.groups.recap.name")
	}, []tgbot.Command{
		{
			Command: "recap",
			Handler: tgbot.NewHandler(h.command.handleRecapCommand),
			HelpMessage: func(c *tgbot.Context) string {
				return c.T("commands.groups.recap.commands.recap.help")
			},
		},
		{
			Command: "configure_recap",
			Handler: tgbot.NewHandler(h.command.handleConfigureRecapCommand),
			HelpMessage: func(c *tgbot.Context) string {
				return c.T("commands.groups.recap.commands.configureRecap.help")
			},
		},
		{
			Command: "language",
			Handler: tgbot.NewHandler(h.command.handleLanguageCommand),
			HelpMessage: func(c *tgbot.Context) string {
				return c.T("commands.groups.recap.commands.language.help")
			},
			// /configure_recap has the same language buttons.
			Hidden: true,
		},
		{
			Command: "recap_forwarded_start",
			Handler: tgbot.NewHandler(h.command.handleRecapForwardedStartCommand),
			HelpMessage: func(c *tgbot.Context) string {
				return c.T("commands.groups.recap.commands.recapForwardedStart.help")
			},
		},
		{
			Command: "recap_forwarded",
			Handler: tgbot.NewHandler(h.command.handleRecapForwardedCommand),
			HelpMessage: func(c *tgbot.Context) string {
				return c.T("commands.groups.recap.commands.recapForwarded.help")
			},
		},
		{
			Command: "subscribe_recap",
			Handler: tgbot.NewHandler(h.command.handleSubscribeRecapCommand),
			HelpMessage: func(c *tgbot.Context) string {
				return c.T("commands.groups.recap.commands.subscribeRecap.help")
			},
			// Hardly used; hidden before it is removed.
			Hidden: true,
		},
		{
			Command: "unsubscribe_recap",
			Handler: tgbot.NewHandler(h.command.handleUnsubscribeRecapCommand),
			HelpMessage: func(c *tgbot.Context) string {
				return c.T("commands.groups.recap.commands.unsubscribeRecap.help")
			},
			// Hardly used; hidden before it is removed.
			Hidden: true,
		},
	})

	dispatcher.OnCancelCommand(h.command.handleRecapForwardedStartShouleCancel, tgbot.NewHandler(h.command.handleRecapForwardedStartCancelCommand))
	dispatcher.OnStartCommand(tgbot.NewHandler(h.command.handleStartCommandWithPrivateSubscriptionsRecap))
	dispatcher.OnStartCommand(tgbot.NewHandler(h.command.handleStartCommandWithRecapSubscription))

	dispatcher.OnDirectCallbackQuery(chathistories.RecapLanguageCallbackPrefix, h.callbackQuery.handleCallbackQueryRecapLanguageSwitch)

	dispatcher.OnCallbackQuery(SelectHourAction, tgbot.NewHandler(h.callbackQuery.handleCallbackQuerySelectHours))
	dispatcher.OnCallbackQuery(configureToggleRoute, tgbot.NewHandler(h.callbackQuery.handleCallbackQueryToggle))
	dispatcher.OnCallbackQuery(configureAssignModeRoute, tgbot.NewHandler(h.callbackQuery.handleCallbackQueryAssignMode))
	dispatcher.OnCallbackQuery(configureCompleteRoute, tgbot.NewHandler(h.callbackQuery.handleCallbackQueryComplete))
	dispatcher.OnCallbackQuery("recap/unsubscribe_recap", tgbot.NewHandler(h.callbackQuery.handleCallbackQueryUnsubscribe))
	dispatcher.OnCallbackQuery("recap/recap/feedback/react", tgbot.NewHandler(h.callbackQuery.handleCallbackQueryReact))
	dispatcher.OnCallbackQuery(configureRatesPerDayRoute, tgbot.NewHandler(h.callbackQuery.handleAutoRecapRatesPerDaySelect))
	dispatcher.OnCallbackQuery(configurePinRoute, tgbot.NewHandler(h.callbackQuery.handleCallbackQueryPin))
	dispatcher.OnCallbackQuery(configureLanguageRoute, tgbot.NewHandler(h.callbackQuery.handleCallbackQueryLanguage))

	dispatcher.OnLeftChatMember(tgbot.NewHandler(h.command.handleChatMemberLeft))
}

// RecapSelectHourAvailable lists the hour choices offered by /recap. Their
// labels are localized when the buttons are built.
var RecapSelectHourAvailable = []int64{
	1, 2, 4, 6, 12, 24,
}
