package recap

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"sync"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/nekomeowww/insights-bot/pkg/bots/tgbot"
	"github.com/nekomeowww/insights-bot/pkg/i18n"
	"github.com/nekomeowww/insights-bot/pkg/logger"
	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
)

// telegramCall is one Bot API request the fake Telegram received, or a step
// a test recorded between them.
type telegramCall struct {
	method string
	values url.Values
}

// fakeTelegram answers every Bot API request with success and records it.
type fakeTelegram struct {
	mu    sync.Mutex
	calls []telegramCall
}

func (f *fakeTelegram) record(call telegramCall) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, call)
}

func (f *fakeTelegram) recorded() []telegramCall {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]telegramCall(nil), f.calls...)
}

func (f *fakeTelegram) methods() []string {
	calls := f.recorded()
	methods := make([]string, 0, len(calls))

	for _, call := range calls {
		methods = append(methods, call.method)
	}

	return methods
}

// newFakeTelegramContext returns a context for a tap by user 42 on msg whose
// bot talks to a fake Telegram. Its action data is empty, as it is once the
// stored data of the button expired.
func newFakeTelegramContext(t *testing.T, msg *tgbotapi.Message) (*tgbot.Context, *fakeTelegram) {
	t.Helper()

	fake := &fakeTelegram{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()

		fake.record(telegramCall{method: path.Base(r.URL.Path), values: r.PostForm})

		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
	}))
	t.Cleanup(server.Close)

	botAPI := &tgbotapi.BotAPI{Token: "test-token", Client: server.Client()}
	botAPI.SetAPIEndpoint(server.URL + "/bot%s/%s")

	l, err := logger.NewLogger(zap.WarnLevel, "recap-handler-test", "", nil)
	require.NoError(t, err)

	c := tgbot.NewContext(botAPI, tgbotapi.Update{
		CallbackQuery: &tgbotapi.CallbackQuery{ID: "query", From: &tgbotapi.User{ID: 42, LanguageCode: "en"}, Message: msg},
	}, l, newTestLocalizer(t), nil)
	c.SetLanguageResolver(func(int64) string { return i18n.LanguageEnglish })

	return c, fake
}

func configurePanelMessage(t *testing.T) *tgbotapi.Message {
	t.Helper()

	c := newGroupContext(t, -100, map[int64]string{-100: i18n.LanguageEnglish})
	assigner := &fakeAssigner{}

	menu, err := newRecapInlineKeyboardMarkup(c, assigner.assign, -100, 42, newRecapMenuState(true, nil, i18n.LanguageEnglish))
	require.NoError(t, err)

	return &tgbotapi.Message{
		MessageID:   9,
		Chat:        &tgbotapi.Chat{ID: -100, Type: string(telegram.ChatTypeSuperGroup), Title: "Test group"},
		Text:        "menu",
		ReplyMarkup: &menu,
	}
}

func TestConfigureCallbacksAlertWhenTheActionDataExpired(t *testing.T) {
	h := &CallbackQueryHandler{}

	for name, handle := range map[string]tgbot.HandleFunc{
		"toggle":     h.handleCallbackQueryToggle,
		"assignMode": h.handleCallbackQueryAssignMode,
		"rates":      h.handleAutoRecapRatesPerDaySelect,
		"pin":        h.handleCallbackQueryPin,
		"complete":   h.handleCallbackQueryComplete,
		"language":   h.handleCallbackQueryLanguage,
	} {
		t.Run(name, func(t *testing.T) {
			msg := configurePanelMessage(t)
			c, fake := newFakeTelegramContext(t, msg)

			_, err := tgbot.NewHandler(handle).Handle(c)
			require.NoError(t, err)

			require.Equal(t, []string{"answerCallbackQuery"}, fake.methods(), "the menu is not edited")

			calls := fake.recorded()
			assert.Equal(t, "query", calls[0].values.Get("callback_query_id"))
			assert.Equal(t, "true", calls[0].values.Get("show_alert"))
			assert.Equal(t, c.T("system.errors.invalidCallbackAction"), calls[0].values.Get("text"))
		})
	}
}

func TestCallbackAnswerIsSentOnce(t *testing.T) {
	c, fake := newFakeTelegramContext(t, configurePanelMessage(t))

	answer := newCallbackAnswer(c)
	answer.toast("first")
	answer.send()
	answer.alert("second")
	answer.send()

	calls := fake.recorded()
	require.Len(t, calls, 1)
	assert.Equal(t, "first", calls[0].values.Get("text"))
}

func TestDeliverLanguageTapAnswersBeforeTheEdit(t *testing.T) {
	c, fake := newFakeTelegramContext(t, configurePanelMessage(t))

	answer := newCallbackAnswer(c)
	edit := &panelEdit{text: "panel"}

	var edited *panelEdit

	deliverLanguageTap(answer, languageTapToast("changed"), func(*panelEdit) { t.Fatal("no edit was asked for") })
	require.Equal(t, []string{"answerCallbackQuery"}, fake.methods())

	answer = newCallbackAnswer(c)
	outcome := languageTapAlert("saved")
	outcome.edit = edit

	deliverLanguageTap(answer, outcome, func(e *panelEdit) {
		// The loading indicator has stopped before the edit starts.
		require.Equal(t, []string{"answerCallbackQuery", "answerCallbackQuery"}, fake.methods())

		edited = e
	})

	// The deferred send of the handler answers nothing more.
	answer.send()

	assert.Same(t, edit, edited)

	calls := fake.recorded()
	require.Len(t, calls, 2)
	assert.Equal(t, "saved", calls[1].values.Get("text"))
	assert.Equal(t, "true", calls[1].values.Get("show_alert"))
}
