package tgbot

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/stretchr/testify/require"
)

// newAllowedUpdatesRecorder serves a fake Bot API and returns a function
// that reports the allowed_updates the last call to a method sent.
func newAllowedUpdatesRecorder(t *testing.T, result string) (*tgbotapi.BotAPI, func(method string) string) {
	t.Helper()

	var mutex sync.Mutex
	recorded := make(map[string]string)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]

		mutex.Lock()
		recorded[method] = r.PostForm.Get("allowed_updates")
		mutex.Unlock()

		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true,"result":`+result+`}`)
	}))
	t.Cleanup(server.Close)

	botAPI := &tgbotapi.BotAPI{Token: "test-token", Client: server.Client()}
	botAPI.SetAPIEndpoint(server.URL + "/bot%s/%s")

	return botAPI, func(method string) string {
		mutex.Lock()
		defer mutex.Unlock()

		return recorded[method]
	}
}

func requireAllowedUpdatesIncludeEdits(t *testing.T, sent string) {
	t.Helper()

	require.NotEmpty(t, sent, "allowed_updates must be sent, or Telegram keeps an older list")

	types := make([]string, 0)
	require.NoError(t, json.Unmarshal([]byte(sent), &types))
	require.Contains(t, types, tgbotapi.UpdateTypeMessage)
	require.Contains(t, types, tgbotapi.UpdateTypeEditedMessage)
	require.Contains(t, types, tgbotapi.UpdateTypeCallbackQuery)
	require.Contains(t, types, tgbotapi.UpdateTypeMyChatMember)
	require.Contains(t, types, tgbotapi.UpdateTypeChannelPost)
}

func TestSetWebhookSubscribesToEditedMessages(t *testing.T) {
	botAPI, recorded := newAllowedUpdatesRecorder(t, `true`)

	require.NoError(t, setWebhook("https://example.com/hook", botAPI))
	requireAllowedUpdatesIncludeEdits(t, recorded("setWebhook"))
}

func TestPollingSubscribesToEditedMessages(t *testing.T) {
	botAPI, recorded := newAllowedUpdatesRecorder(t, `[]`)

	_, err := botAPI.GetUpdates(newPollingUpdateConfig())
	require.NoError(t, err)
	requireAllowedUpdatesIncludeEdits(t, recorded("getUpdates"))
}
