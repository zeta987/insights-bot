package tgbot

import (
	"strings"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/nekomeowww/insights-bot/pkg/logger"
)

// commandMessage builds a message whose text starts with a bot command, the
// way Telegram marks one with an entity.
func commandMessage(text string) *tgbotapi.Message {
	command, _, _ := strings.Cut(text, " ")

	return &tgbotapi.Message{
		Text: text,
		Entities: []tgbotapi.MessageEntity{
			{Type: "bot_command", Offset: 0, Length: len(command)},
		},
	}
}

func TestCommandIsForThisBot(t *testing.T) {
	cases := []struct {
		name        string
		text        string
		botUserName string
		want        bool
	}{
		{name: "command without a bot name", text: "/recap", botUserName: "this_bot", want: true},
		{name: "command naming this bot", text: "/recap@this_bot", botUserName: "this_bot", want: true},
		{name: "bot name in another case", text: "/recap@This_Bot", botUserName: "this_bot", want: true},
		{name: "command naming another bot", text: "/recap@other_bot", botUserName: "this_bot", want: false},
		{name: "command with arguments naming another bot", text: "/recap@other_bot 2", botUserName: "this_bot", want: false},
		{name: "unknown bot name answers as before", text: "/recap@other_bot", botUserName: "", want: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, commandIsForThisBot(commandMessage(tc.text), tc.botUserName))
		})
	}
}

func TestDispatchMessageSkipsCommandsForAnotherBot(t *testing.T) {
	l, err := logger.NewLogger(zap.DebugLevel, "tgbot-test", "", nil)
	require.NoError(t, err)

	cases := []struct {
		text       string
		wantHandle bool
	}{
		{text: "/recap@other_bot", wantHandle: false},
		{text: "/recap@this_bot", wantHandle: true},
		{text: "/recap", wantHandle: true},
	}

	for _, tc := range cases {
		t.Run(tc.text, func(t *testing.T) {
			handled := make(chan struct{}, 1)
			dispatcher := &Dispatcher{
				Logger: l,
				commandHandlers: map[string]HandleFunc{
					"recap": func(*Context) (Response, error) {
						handled <- struct{}{}
						return nil, nil
					},
				},
			}

			message := commandMessage(tc.text)
			message.From = &tgbotapi.User{ID: 1, FirstName: "Member"}
			message.Chat = &tgbotapi.Chat{ID: -100, Type: "supergroup", Title: "Group"}

			dispatcher.dispatchMessage(&Context{
				Bot:    &Bot{BotAPI: &tgbotapi.BotAPI{Self: tgbotapi.User{UserName: "this_bot"}}},
				Update: tgbotapi.Update{Message: message},
			})

			// Handlers run in a goroutine, so wait long enough for one to
			// have run before deciding that none did.
			select {
			case <-handled:
				assert.True(t, tc.wantHandle, "a command for another bot was handled")
			case <-time.After(300 * time.Millisecond):
				assert.False(t, tc.wantHandle, "a command for this bot was not handled")
			}
		})
	}
}
