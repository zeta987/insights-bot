package recap

import (
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"go.uber.org/zap"

	"github.com/nekomeowww/insights-bot/pkg/bots/tgbot"
)

// callbackAnswer answers the callback query of a handler once, so Telegram
// clients stop showing a loading indicator on the tapped button. Handlers
// create it first, defer send, and may set a toast or an alert on the way;
// every return path is then answered, the silent ones included. A handler
// may also send it early, before slow work; only the first send answers.
type callbackAnswer struct {
	c         *tgbot.Context
	text      string
	showAlert bool
	sent      bool
}

func newCallbackAnswer(c *tgbot.Context) *callbackAnswer {
	return &callbackAnswer{c: c}
}

// toast shows text briefly at the top of the chat.
func (a *callbackAnswer) toast(text string) {
	a.text = text
	a.showAlert = false
}

// alert shows text in a dialog the user has to dismiss.
func (a *callbackAnswer) alert(text string) {
	a.text = text
	a.showAlert = true
}

// send answers the callback query, unless it was answered already.
func (a *callbackAnswer) send() {
	if a.sent || a.c.Update.CallbackQuery == nil {
		return
	}

	a.sent = true

	config := tgbotapi.NewCallback(a.c.Update.CallbackQuery.ID, a.text)
	config.ShowAlert = a.showAlert

	a.c.Bot.MayRequest(config)
}

// rejectUnreadableAction handles a callback whose action data could not be
// read, as happens once the stored data of a button expires after a day: it
// alerts that the action is no longer valid and leaves the message alone, so
// the panel keeps its buttons and no failure that never happened is shown.
func rejectUnreadableAction(c *tgbot.Context, answer *callbackAnswer, route string, err error) {
	c.Logger.Warn("failed to read the action data of a callback query",
		zap.String("route", route),
		zap.Int64("chat_id", c.Update.FromChat().ID),
		zap.Error(err),
	)

	answer.alert(c.T("system.errors.invalidCallbackAction"))
}
