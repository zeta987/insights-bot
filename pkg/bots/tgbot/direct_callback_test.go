package tgbot

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/stretchr/testify/require"
)

type recordedTelegramCall struct {
	method string
	values url.Values
}

func newFakeTelegramAPIServer(t *testing.T) (*tgbotapi.BotAPI, func() []recordedTelegramCall) {
	t.Helper()

	var (
		mu    sync.Mutex
		calls []recordedTelegramCall
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]

		valuesCopy := make(url.Values, len(r.PostForm))
		for k, v := range r.PostForm {
			valuesCopy[k] = append([]string(nil), v...)
		}

		mu.Lock()
		calls = append(calls, recordedTelegramCall{
			method: method,
			values: valuesCopy,
		})
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
	}))
	t.Cleanup(server.Close)

	botAPI := &tgbotapi.BotAPI{Token: "test-token", Client: server.Client()}
	botAPI.SetAPIEndpoint(server.URL + "/bot%s/%s")

	return botAPI, func() []recordedTelegramCall {
		mu.Lock()
		defer mu.Unlock()

		out := make([]recordedTelegramCall, len(calls))
		copy(out, calls)

		return out
	}
}

func TestDispatcherOnDirectCallbackQueryBypassesRedisAndNeverOverwritesMessage(t *testing.T) {
	l, i := newLanguageTestDeps(t)
	botAPI, calls := newFakeTelegramAPIServer(t)
	dispatcher := NewDispatcher()(l, i)

	type captured struct {
		data        string
		prefix      string
		payload     string
		ephemeralID int64
		receiverID  int64
	}
	handled := make(chan captured, 2)

	dispatcher.OnDirectCallbackQuery("rl:", func(ctx *Context) (Response, error) {
		var receiverID int64
		if user := ctx.CallbackReceiverUser(); user != nil {
			receiverID = user.ID
		}

		handled <- captured{
			data:        ctx.CallbackQueryData(),
			prefix:      ctx.DirectCallbackQueryPrefix(),
			payload:     ctx.DirectCallbackQueryPayload(),
			ephemeralID: ctx.CallbackEphemeralMessageID(),
			receiverID:  receiverID,
		}

		_, _ = ctx.Bot.Request(tgbotapi.NewCallback(ctx.Update.CallbackQuery.ID, "switched"))

		return nil, nil
	})

	decoded, err := DecodeUpdate([]byte(ephemeralCallbackUpdateJSON))
	require.NoError(t, err)

	// Pass nil Redis client to prove direct callbacks bypass Redis completely.
	dispatcher.DispatchWithExtras(botAPI, decoded.Update, decoded.Extras, nil)

	select {
	case got := <-handled:
		require.Equal(t, "rl:tok123:zh-TW", got.data)
		require.Equal(t, "rl:", got.prefix)
		require.Equal(t, "tok123:zh-TW", got.payload)
		require.Equal(t, int64(9007199254740991), got.ephemeralID)
		require.Equal(t, int64(42), got.receiverID)
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for direct callback handler")
	}

	// Also ensure a payload containing a semicolon still hits the direct route
	// before legacy routeHash;actionHash splitting.
	decodedWithSemicolon := decoded
	cbqCopy := *decoded.Update.CallbackQuery
	cbqCopy.ID = "cbq-semi"
	cbqCopy.Data = "rl:tok;123:en"
	decodedWithSemicolon.Update.CallbackQuery = &cbqCopy

	dispatcher.DispatchWithExtras(botAPI, decodedWithSemicolon.Update, decodedWithSemicolon.Extras, nil)

	select {
	case got := <-handled:
		require.Equal(t, "rl:tok;123:en", got.data)
		require.Equal(t, "tok;123:en", got.payload)
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for semicolon direct callback handler")
	}

	require.Eventually(t, func() bool {
		return len(calls()) == 2
	}, time.Second, 10*time.Millisecond)

	for _, call := range calls() {
		require.Equal(t, "answerCallbackQuery", call.method, "direct callback must never call editMessageText")
	}
}

func TestDispatcherOnDirectCallbackQueryUsesLongestMatchingPrefix(t *testing.T) {
	l, i := newLanguageTestDeps(t)
	botAPI, _ := newFakeTelegramAPIServer(t)
	dispatcher := NewDispatcher()(l, i)

	matched := make(chan string, 2)

	dispatcher.OnDirectCallbackQuery("rl:", func(*Context) (Response, error) {
		matched <- "short"
		return nil, nil
	})
	dispatcher.OnDirectCallbackQuery("rl:v2:", func(*Context) (Response, error) {
		matched <- "long"
		return nil, nil
	})

	makeUpdate := func(data string) tgbotapi.Update {
		return tgbotapi.Update{
			CallbackQuery: &tgbotapi.CallbackQuery{
				ID:   "cbq",
				From: &tgbotapi.User{ID: 42, FirstName: "Alice"},
				Data: data,
				Message: &tgbotapi.Message{
					MessageID: 10,
					Chat:      &tgbotapi.Chat{ID: -100123, Type: "supergroup", Title: "Group"},
				},
			},
		}
	}

	dispatcher.Dispatch(botAPI, makeUpdate("rl:v2:tok:en"), nil)
	select {
	case got := <-matched:
		require.Equal(t, "long", got)
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for longest-prefix route")
	}

	dispatcher.Dispatch(botAPI, makeUpdate("rl:tok:en"), nil)
	select {
	case got := <-matched:
		require.Equal(t, "short", got)
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for short-prefix route")
	}
}

func TestDispatcherUnmatchedLegacyCallbackFallsThroughToInvalidCallbackAction(t *testing.T) {
	l, i := newLanguageTestDeps(t)
	botAPI, calls := newFakeTelegramAPIServer(t)
	dispatcher := NewDispatcher()(l, i)

	dispatcher.OnDirectCallbackQuery("rl:", func(*Context) (Response, error) {
		t.Error("direct callback handler should not run for unmatched data")
		return nil, nil
	})

	dispatcher.Dispatch(botAPI, tgbotapi.Update{
		CallbackQuery: &tgbotapi.CallbackQuery{
			ID:   "cbq-legacy",
			From: &tgbotapi.User{ID: 42, FirstName: "Alice"},
			Data: "unmatched-legacy-data",
			Message: &tgbotapi.Message{
				MessageID: 55,
				Chat:      &tgbotapi.Chat{ID: -100123, Type: "supergroup", Title: "Group"},
			},
		},
	}, nil)

	recorded := calls()
	require.Len(t, recorded, 1)
	require.Equal(t, "editMessageText", recorded[0].method)
	require.Equal(t, "-100123", recorded[0].values.Get("chat_id"))
	require.Equal(t, "55", recorded[0].values.Get("message_id"))
}

func TestDispatcherAndHandlerGuardNilCallbackMessageAndNilChat(t *testing.T) {
	t.Run("nil callback message with exception error answers callback without panic", func(t *testing.T) {
		l, i := newLanguageTestDeps(t)
		botAPI, calls := newFakeTelegramAPIServer(t)
		dispatcher := NewDispatcher()(l, i)

		dispatcher.OnDirectCallbackQuery("rl:", func(*Context) (Response, error) {
			return nil, NewExceptionError(errors.New("db down")).WithMessage("<b>Cannot switch</b>")
		})

		require.NotPanics(t, func() {
			dispatcher.Dispatch(botAPI, tgbotapi.Update{
				CallbackQuery: &tgbotapi.CallbackQuery{
					ID:      "cbq-nil-msg",
					From:    &tgbotapi.User{ID: 42, FirstName: "Alice"},
					Data:    "rl:tok:zh-TW",
					Message: nil,
				},
			}, nil)
		})

		require.Eventually(t, func() bool {
			return len(calls()) == 1
		}, time.Second, 10*time.Millisecond)

		recorded := calls()
		require.Equal(t, "answerCallbackQuery", recorded[0].method)
		require.Equal(t, "cbq-nil-msg", recorded[0].values.Get("callback_query_id"))
		require.Equal(t, "Cannot switch", recorded[0].values.Get("text"))
		require.Equal(t, "true", recorded[0].values.Get("show_alert"))
	})

	t.Run("nil callback message chat with unknown error answers callback without panic", func(t *testing.T) {
		l, i := newLanguageTestDeps(t)
		botAPI, calls := newFakeTelegramAPIServer(t)
		dispatcher := NewDispatcher()(l, i)

		dispatcher.OnDirectCallbackQuery("rl:", func(*Context) (Response, error) {
			return nil, errors.New("boom")
		})

		require.NotPanics(t, func() {
			dispatcher.Dispatch(botAPI, tgbotapi.Update{
				CallbackQuery: &tgbotapi.CallbackQuery{
					ID:   "cbq-nil-chat",
					From: &tgbotapi.User{ID: 42, FirstName: "Alice"},
					Data: "rl:tok:zh-TW",
					Message: &tgbotapi.Message{
						MessageID: 0,
						Chat:      nil,
					},
				},
			}, nil)
		})

		require.Eventually(t, func() bool {
			return len(calls()) == 1
		}, time.Second, 10*time.Millisecond)

		recorded := calls()
		require.Equal(t, "answerCallbackQuery", recorded[0].method)
		require.Equal(t, "cbq-nil-chat", recorded[0].values.Get("callback_query_id"))
		require.Equal(t, "Something went wrong", recorded[0].values.Get("text"))
		require.Equal(t, "true", recorded[0].values.Get("show_alert"))
	})

	t.Run("unmatched invalid callback on nil message, nil chat, or message_id 0 answers via callback query", func(t *testing.T) {
		cases := []struct {
			name    string
			message *tgbotapi.Message
			cbqID   string
		}{
			{name: "nil message", message: nil, cbqID: "cbq-inv-nil-msg"},
			{name: "nil chat", message: &tgbotapi.Message{MessageID: 12, Chat: nil}, cbqID: "cbq-inv-nil-chat"},
			{name: "ephemeral message_id 0", message: &tgbotapi.Message{MessageID: 0, Chat: &tgbotapi.Chat{ID: -100123, Type: "supergroup"}}, cbqID: "cbq-inv-zero-id"},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				l, i := newLanguageTestDeps(t)
				botAPI, calls := newFakeTelegramAPIServer(t)
				dispatcher := NewDispatcher()(l, i)

				require.NotPanics(t, func() {
					dispatcher.Dispatch(botAPI, tgbotapi.Update{
						CallbackQuery: &tgbotapi.CallbackQuery{
							ID:      tc.cbqID,
							From:    &tgbotapi.User{ID: 42, FirstName: "Alice"},
							Data:    "unmatched-legacy",
							Message: tc.message,
						},
					}, nil)
				})

				recorded := calls()
				require.Len(t, recorded, 1)
				require.Equal(t, "answerCallbackQuery", recorded[0].method)
				require.Equal(t, tc.cbqID, recorded[0].values.Get("callback_query_id"))
			})
		}
	})
}

func TestEphemeralCallbackErrorsNeverLeakPublicGroupMessages(t *testing.T) {
	decoded, err := DecodeUpdate([]byte(ephemeralCallbackUpdateJSON))
	require.NoError(t, err)

	cases := []struct {
		name     string
		errFn    func(ctx *Context) error
		wantText string
	}{
		{
			name: "MessageError with WithEdit on MessageID 0",
			errFn: func(ctx *Context) error {
				return NewMessageError("<b>Variant unavailable</b>").WithEdit(ctx.Update.CallbackQuery.Message)
			},
			wantText: "Variant unavailable",
		},
		{
			name: "MessageError without WithEdit",
			errFn: func(*Context) error {
				return NewMessageError("Variant missing")
			},
			wantText: "Variant missing",
		},
		{
			name: "ExceptionError with WithEdit on MessageID 0",
			errFn: func(ctx *Context) error {
				return NewExceptionError(errors.New("telegram 400")).WithMessage("Switch failed").WithEdit(ctx.Update.CallbackQuery.Message)
			},
			wantText: "Switch failed",
		},
		{
			name: "ExceptionError with default unexpected message",
			errFn: func(*Context) error {
				return NewExceptionError(errors.New("postgres timeout"))
			},
			wantText: "Something went wrong",
		},
		{
			name: "unknown raw error",
			errFn: func(*Context) error {
				return errors.New("unexpected")
			},
			wantText: "Something went wrong",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l, i := newLanguageTestDeps(t)
			botAPI, calls := newFakeTelegramAPIServer(t)
			dispatcher := NewDispatcher()(l, i)

			dispatcher.OnDirectCallbackQuery("rl:", func(ctx *Context) (Response, error) {
				return nil, tc.errFn(ctx)
			})

			dispatcher.DispatchWithExtras(botAPI, decoded.Update, decoded.Extras, nil)

			require.Eventually(t, func() bool {
				return len(calls()) == 1
			}, time.Second, 10*time.Millisecond)

			recorded := calls()
			require.Len(t, recorded, 1)
			require.Equal(t, "answerCallbackQuery", recorded[0].method, "ephemeral callback error must never call sendMessage or editMessageText")
			require.Equal(t, "cbq-ephemeral-1", recorded[0].values.Get("callback_query_id"))
			require.Equal(t, tc.wantText, recorded[0].values.Get("text"))
			require.Equal(t, "true", recorded[0].values.Get("show_alert"))
		})
	}
}

func TestCallbackWithEphemeralIDAndNonZeroMessageIDStillIsolatesErrors(t *testing.T) {
	l, i := newLanguageTestDeps(t)
	botAPI, calls := newFakeTelegramAPIServer(t)
	dispatcher := NewDispatcher()(l, i)

	dispatcher.OnDirectCallbackQuery("rl:", func(ctx *Context) (Response, error) {
		return nil, NewMessageError("Expired view").WithEdit(ctx.Update.CallbackQuery.Message)
	})

	update := tgbotapi.Update{
		CallbackQuery: &tgbotapi.CallbackQuery{
			ID:   "cbq-eph-nonzero",
			From: &tgbotapi.User{ID: 42, FirstName: "Alice"},
			Data: "rl:tok:en",
			Message: &tgbotapi.Message{
				MessageID: 99,
				Chat:      &tgbotapi.Chat{ID: -100123, Type: "supergroup", Title: "Group"},
			},
		},
	}

	dispatcher.DispatchWithExtras(botAPI, update, UpdateExtras{CallbackEphemeralMessageID: 777}, nil)

	require.Eventually(t, func() bool {
		return len(calls()) == 1
	}, time.Second, 10*time.Millisecond)

	recorded := calls()
	require.Equal(t, "answerCallbackQuery", recorded[0].method)
	require.Equal(t, "cbq-eph-nonzero", recorded[0].values.Get("callback_query_id"))
	require.Equal(t, "Expired view", recorded[0].values.Get("text"))
}

func TestDirectCallbackHandlerCanReturnCallbackQueryResponse(t *testing.T) {
	l, i := newLanguageTestDeps(t)
	botAPI, calls := newFakeTelegramAPIServer(t)
	dispatcher := NewDispatcher()(l, i)

	dispatcher.OnDirectCallbackQuery("rl:", func(ctx *Context) (Response, error) {
		return NewCallbackQueryAlertResponse(ctx.Update.CallbackQuery.ID, "Token not found"), nil
	})

	dispatcher.Dispatch(botAPI, tgbotapi.Update{
		CallbackQuery: &tgbotapi.CallbackQuery{
			ID:   "cbq-resp",
			From: &tgbotapi.User{ID: 42, FirstName: "Alice"},
			Data: "rl:missing:en",
			Message: &tgbotapi.Message{
				MessageID: 55,
				Chat:      &tgbotapi.Chat{ID: -100123, Type: "supergroup", Title: "Group"},
			},
		},
	}, nil)

	require.Eventually(t, func() bool {
		return len(calls()) == 1
	}, time.Second, 10*time.Millisecond)

	recorded := calls()
	require.Equal(t, "answerCallbackQuery", recorded[0].method)
	require.Equal(t, "cbq-resp", recorded[0].values.Get("callback_query_id"))
	require.Equal(t, "Token not found", recorded[0].values.Get("text"))
	require.Equal(t, "true", recorded[0].values.Get("show_alert"))
}

func TestDirectCallbackErrorsOnPublicMessageAnswerViaCallbackWithoutPostingToGroup(t *testing.T) {
	l, i := newLanguageTestDeps(t)
	botAPI, calls := newFakeTelegramAPIServer(t)
	dispatcher := NewDispatcher()(l, i)

	dispatcher.OnDirectCallbackQuery("rl:", func(*Context) (Response, error) {
		return nil, NewExceptionError(errors.New("storage failure")).WithMessage("Could not switch language")
	})

	dispatcher.Dispatch(botAPI, tgbotapi.Update{
		CallbackQuery: &tgbotapi.CallbackQuery{
			ID:   "cbq-public-tap1",
			From: &tgbotapi.User{ID: 42, FirstName: "Alice"},
			Data: "rl:tok:zh-TW",
			Message: &tgbotapi.Message{
				MessageID: 500,
				Chat:      &tgbotapi.Chat{ID: -100123, Type: "supergroup", Title: "Group"},
			},
		},
	}, nil)

	require.Eventually(t, func() bool {
		return len(calls()) == 1
	}, time.Second, 10*time.Millisecond)

	recorded := calls()
	require.Equal(t, "answerCallbackQuery", recorded[0].method)
	require.Equal(t, "cbq-public-tap1", recorded[0].values.Get("callback_query_id"))
	require.Equal(t, "Could not switch language", recorded[0].values.Get("text"))
	require.Equal(t, "true", recorded[0].values.Get("show_alert"))
}
