package tgbot

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/stretchr/testify/require"
)

const ephemeralCallbackUpdateJSON = `{
  "update_id": 502,
  "callback_query": {
    "id": "cbq-ephemeral-1",
    "from": {"id": 42, "is_bot": false, "first_name": "Alice", "username": "alice", "language_code": "en"},
    "chat_instance": "chat-inst-1",
    "data": "rl:tok123:zh-TW",
    "message": {
      "message_id": 0,
      "date": 1763251200,
      "chat": {"id": -100123456, "type": "supergroup", "title": "Recap Group"},
      "ephemeral_message_id": 9007199254740991,
      "receiver_user": {
        "id": 42,
        "is_bot": false,
        "first_name": "Alice",
        "username": "alice",
        "language_code": "en"
      }
    }
  }
}`

func TestDecodeUpdateExtractsEphemeralCallbackMetadataAndPreservesPatchBehavior(t *testing.T) {
	decoded, err := DecodeUpdate([]byte(ephemeralCallbackUpdateJSON))
	require.NoError(t, err)
	require.Equal(t, 502, decoded.Update.UpdateID)
	require.NotNil(t, decoded.Update.CallbackQuery)
	require.Equal(t, "cbq-ephemeral-1", decoded.Update.CallbackQuery.ID)
	require.NotNil(t, decoded.Update.CallbackQuery.Message)
	require.Equal(t, 0, decoded.Update.CallbackQuery.Message.MessageID)
	require.Equal(t, int64(-100123456), decoded.Update.CallbackQuery.Message.Chat.ID)

	require.Equal(t, int64(9007199254740991), decoded.Extras.CallbackEphemeralMessageID)
	require.NotNil(t, decoded.Extras.CallbackReceiverUser)
	require.Equal(t, int64(42), decoded.Extras.CallbackReceiverUser.ID)
	require.Equal(t, "Alice", decoded.Extras.CallbackReceiverUser.FirstName)
	require.Equal(t, "alice", decoded.Extras.CallbackReceiverUser.UserName)
	require.Equal(t, "en", decoded.Extras.CallbackReceiverUser.LanguageCode)

	msgDecoded, err := DecodeUpdate([]byte(patchUpdateFixture))
	require.NoError(t, err)
	require.Equal(t, "5368324170671202286", CustomEmojiID(msgDecoded.Update.Message.Entities[1]))
	require.NotNil(t, msgDecoded.Update.Message.ReplyToMessage.Sticker.Thumbnail)
	require.Equal(t, "thumb-file", msgDecoded.Update.Message.ReplyToMessage.Sticker.Thumbnail.FileID)
	require.Zero(t, msgDecoded.Extras.CallbackEphemeralMessageID)
	require.Nil(t, msgDecoded.Extras.CallbackReceiverUser)
}

func TestWebhookServerDeliversEphemeralUpdateExtras(t *testing.T) {
	updateChan := make(chan DecodedUpdate, 2)
	botAPI := &tgbotapi.BotAPI{Token: "test-token"}
	webhookSrv := newWebhookServer("/hook", "0", botAPI, updateChan)

	httpSrv := httptest.NewServer(webhookSrv.Handler)
	t.Cleanup(httpSrv.Close)

	resp, err := httpSrv.Client().Post(
		httpSrv.URL+"/hook/test-token",
		"application/json",
		bytes.NewBufferString(ephemeralCallbackUpdateJSON),
	)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusOK, resp.StatusCode)

	select {
	case decoded := <-updateChan:
		require.Equal(t, 502, decoded.Update.UpdateID)
		require.Equal(t, int64(9007199254740991), decoded.Extras.CallbackEphemeralMessageID)
		require.NotNil(t, decoded.Extras.CallbackReceiverUser)
		require.Equal(t, int64(42), decoded.Extras.CallbackReceiverUser.ID)
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for webhook update")
	}
}

func TestPollingLoopDecodesRawUpdatesIdenticallyToWebhook(t *testing.T) {
	l, i := newLanguageTestDeps(t)

	var (
		mu             sync.Mutex
		pollCalls      int
		secondOffset   string
		allowedUpdates string
		releasePoll    = make(chan struct{})
	)
	var releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() {
			close(releasePoll)
		})
	}
	t.Cleanup(release)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]

		w.Header().Set("Content-Type", "application/json")

		switch method {
		case "getMe":
			_, _ = io.WriteString(w, `{"ok":true,"result":{"id":999,"is_bot":true,"first_name":"TestBot","username":"test_bot"}}`)
		case "getWebhookInfo":
			_, _ = io.WriteString(w, `{"ok":true,"result":{"url":""}}`)
		case "getUpdates":
			mu.Lock()
			pollCalls++
			call := pollCalls

			switch call {
			case 1:
				allowedUpdates = r.PostForm.Get("allowed_updates")
			case 2:
				secondOffset = r.PostForm.Get("offset")
			}
			mu.Unlock()

			if call == 1 {
				_, _ = io.WriteString(w, `{"ok":true,"result":[`+patchUpdateFixture+`,`+ephemeralCallbackUpdateJSON+`]}`)
				return
			}

			select {
			case <-releasePoll:
			case <-r.Context().Done():
			}
			_, _ = io.WriteString(w, `{"ok":true,"result":[]}`)
		default:
			_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
		}
	}))
	t.Cleanup(server.Close)

	type observedUpdate struct {
		updateID       int
		customEmojiID  string
		stickerThumbID string
		ephemeralID    int64
		receiverUser   *tgbotapi.User
		extras         UpdateExtras
	}
	observed := make(chan observedUpdate, 4)

	dispatcher := NewDispatcher()(l, i)
	dispatcher.Use(func(ctx *Context, _ func()) {
		rec := observedUpdate{
			updateID:     ctx.Update.UpdateID,
			ephemeralID:  ctx.CallbackEphemeralMessageID(),
			receiverUser: ctx.CallbackReceiverUser(),
			extras:       ctx.UpdateExtras(),
		}
		if ctx.Update.Message != nil {
			if len(ctx.Update.Message.Entities) > 1 {
				rec.customEmojiID = CustomEmojiID(ctx.Update.Message.Entities[1])
			}
			if ctx.Update.Message.ReplyToMessage != nil &&
				ctx.Update.Message.ReplyToMessage.Sticker != nil &&
				ctx.Update.Message.ReplyToMessage.Sticker.Thumbnail != nil {
				rec.stickerThumbID = ctx.Update.Message.ReplyToMessage.Sticker.Thumbnail.FileID
			}
		}
		observed <- rec
	})

	svc, err := NewBotService(
		WithToken("test-token"),
		WithAPIEndpoint(server.URL),
		WithDispatcher(dispatcher),
		WithLogger(l),
	)
	require.NoError(t, err)

	require.NoError(t, svc.Start(context.Background()))
	t.Cleanup(func() {
		release()
		_ = svc.Stop(context.Background())
	})

	got := make([]observedUpdate, 0, 2)
	for len(got) < 2 {
		select {
		case item := <-observed:
			got = append(got, item)
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for polled updates; got %d of 2", len(got))
		}
	}

	require.Equal(t, 1, got[0].updateID)
	require.Equal(t, "5368324170671202286", got[0].customEmojiID)
	require.Equal(t, "thumb-file", got[0].stickerThumbID)
	require.Zero(t, got[0].ephemeralID)
	require.Nil(t, got[0].receiverUser)

	require.Equal(t, 502, got[1].updateID)
	require.Equal(t, int64(9007199254740991), got[1].ephemeralID)
	require.Equal(t, int64(9007199254740991), got[1].extras.CallbackEphemeralMessageID)
	require.NotNil(t, got[1].receiverUser)
	require.Equal(t, int64(42), got[1].receiverUser.ID)
	require.Equal(t, "alice", got[1].receiverUser.UserName)

	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()

		return secondOffset == "503"
	}, 2*time.Second, 10*time.Millisecond, "polling offset should advance to last update_id + 1")

	mu.Lock()
	sentAllowed := allowedUpdates
	mu.Unlock()

	var parsedAllowed []string

	require.NoError(t, json.Unmarshal([]byte(sentAllowed), &parsedAllowed))
	require.Contains(t, parsedAllowed, tgbotapi.UpdateTypeCallbackQuery)
	require.Contains(t, parsedAllowed, tgbotapi.UpdateTypeEditedMessage)

	release()
	require.NoError(t, svc.Stop(context.Background()))
}
