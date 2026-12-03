package recap

import (
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"github.com/nekomeowww/insights-bot/pkg/bots/tgbot"
)

// callbackAnswer answers the callback query of a handler once, so Telegram
// clients stop showing a loading indicator on the tapped button. Handlers
// create it first, defer send, and may set a toast or an alert on the way;
// every return path is then answered, the silent ones included.
type callbackAnswer struct {
	c         *tgbot.Context
	text      string
	showAlert bool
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

func (a *callbackAnswer) send() {
	if a.c.Update.CallbackQuery == nil {
		return
	}

	config := tgbotapi.NewCallback(a.c.Update.CallbackQuery.ID, a.text)
	config.ShowAlert = a.showAlert

	a.c.Bot.MayRequest(config)
}
