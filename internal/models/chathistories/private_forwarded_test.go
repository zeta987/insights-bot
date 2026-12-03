package chathistories

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/nekomeowww/insights-bot/internal/thirdparty/openai/openaimock"
	"github.com/nekomeowww/insights-bot/pkg/types/redis"
	"github.com/nekomeowww/xo"
	"github.com/redis/rueidis"
	"github.com/samber/lo"
	goopenai "github.com/sashabaranov/go-openai"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHasOngoingRecapForwardedFromPrivateMessages(t *testing.T) {
	userID := xo.RandomInt64()

	// assign batch for user ID
	setCmd := model.redis.B().
		Set().
		Key(redis.RecapReplayFromPrivateMessageControl1.Format(userID)).
		Value("1").
		ExSeconds(60 * 60 * 2).
		Build()

	err := model.redis.Do(context.Background(), setCmd).Error()
	require.NoError(t, err)

	has, err := model.HasOngoingRecapForwardedFromPrivateMessages(userID)
	require.NoError(t, err)
	assert.True(t, has)
}

func TestEnabledRecapForwardedFromPrivateMessages(t *testing.T) {
	userID := xo.RandomInt64()

	err := model.EnabledRecapForwardedFromPrivateMessages(userID)
	require.NoError(t, err)

	getCmd := model.redis.B().
		Get().
		Key(redis.RecapReplayFromPrivateMessageControl1.Format(userID)).
		Build()

	res := model.redis.Do(context.Background(), getCmd)
	require.NoError(t, res.Error())

	str, err := res.ToString()
	require.NoError(t, err)
	assert.Equal(t, "1", str)
}

func TestDisableRecapForwardedFromPrivateMessages(t *testing.T) {
	userID := xo.RandomInt64()

	err := model.EnabledRecapForwardedFromPrivateMessages(userID)
	require.NoError(t, err)

	err = model.DisableRecapForwardedFromPrivateMessages(userID)
	require.NoError(t, err)

	getCmd := model.redis.B().
		Get().
		Key(redis.RecapReplayFromPrivateMessageControl1.Format(userID)).
		Build()

	res := model.redis.Do(context.Background(), getCmd)
	require.Error(t, res.Error())
	assert.True(t, rueidis.IsRedisNil(res.Error()))
}

// newPrivateTestMessage is a message of userID in their private chat with the
// bot, sent messageID seconds after base.
func newPrivateTestMessage(userID int64, messageID int, text string) *tgbotapi.Message {
	return &tgbotapi.Message{
		MessageID: messageID,
		From:      &tgbotapi.User{ID: userID, FirstName: "Tester", UserName: "tester"},
		Chat:      &tgbotapi.Chat{ID: userID, Type: "private"},
		Date:      int(time.Now().Add(-time.Hour).Unix()) + messageID,
		Text:      text,
	}
}

// startPrivateForwardedSession turns /recap_forwarded on for a new user.
func startPrivateForwardedSession(t *testing.T) int64 {
	t.Helper()

	userID := 1 + xo.RandomInt64()%1000000000000
	require.NoError(t, model.EnabledRecapForwardedFromPrivateMessages(userID))
	t.Cleanup(func() { _ = model.DisableRecapForwardedFromPrivateMessages(userID) })

	return userID
}

// privateForwardedBatch lists the message IDs and texts of a user's batch in
// the order a recap reads them.
func privateForwardedBatch(t *testing.T, userID int64) [][2]string {
	t.Helper()

	histories, err := model.FindPrivateForwardedChatHistories(userID)
	require.NoError(t, err)

	return lo.Map(histories, func(history telegramPrivateForwardedReplayChatHistory, _ int) [2]string {
		return [2]string{strconv.Itoa(history.MessageID), history.Text}
	})
}

func privateForwardedBatchTTL(t *testing.T, userID int64) time.Duration {
	t.Helper()

	ttl, err := model.redis.Do(context.Background(), model.redis.B().Pttl().Key(redis.RecapReplayFromPrivateMessageBatch1.Format(userID)).Build()).AsInt64()
	require.NoError(t, err)

	return time.Duration(ttl) * time.Millisecond
}

func TestUpdateOneTelegramChatHistoryReplacesThePrivateForwardedCopy(t *testing.T) {
	userID := startPrivateForwardedSession(t)

	messages := lo.Map([]string{"first", "secret draft", "third"}, func(text string, index int) *tgbotapi.Message {
		return newPrivateTestMessage(userID, index+1, text)
	})
	for _, message := range messages {
		require.NoError(t, model.SaveOneTelegramPrivateForwardedReplayChatHistory(message))
	}

	edited := *messages[1]
	edited.Text = "fixed"
	edited.EditDate = edited.Date + 60
	require.NoError(t, model.UpdateOneTelegramChatHistory(&edited))

	assert.Equal(t, [][2]string{{"1", "first"}, {"2", "fixed"}, {"3", "third"}}, privateForwardedBatch(t, userID))
	assert.Positive(t, privateForwardedBatchTTL(t, userID))

	histories, err := model.FindPrivateForwardedChatHistories(userID)
	require.NoError(t, err)
	assert.Equal(t, newPrivateForwardedReplayChatHistory(messages[1], "fixed"), histories[1], "the copy is rebuilt the way it was saved")
}

func TestUpdateOneTelegramChatHistoryKeepsTheTTLOfASoleReplacedCopy(t *testing.T) {
	userID := startPrivateForwardedSession(t)
	require.NoError(t, model.SaveOneTelegramPrivateForwardedReplayChatHistory(newPrivateTestMessage(userID, 1, "only")))

	// Removing the only member deletes the key before the new copy is added.
	require.NoError(t, model.UpdateOneTelegramChatHistory(newPrivateTestMessage(userID, 1, "changed")))

	assert.Equal(t, [][2]string{{"1", "changed"}}, privateForwardedBatch(t, userID))
	assert.Positive(t, privateForwardedBatchTTL(t, userID))
}

func TestUpdateOneTelegramChatHistoryRemovesAPrivateForwardedCopyWithNothingLeft(t *testing.T) {
	userID := startPrivateForwardedSession(t)

	// Media understanding is off, so the caption is all that is recorded.
	photo := newPrivateTestMessage(userID, 1, "")
	photo.Photo = []tgbotapi.PhotoSize{{FileID: "cat.jpg", FileUniqueID: uniqueMediaID(), Width: 800, Height: 600}}
	photo.Caption = "secret caption"
	require.NoError(t, model.SaveOneTelegramPrivateForwardedReplayChatHistory(photo))
	require.NoError(t, model.SaveOneTelegramPrivateForwardedReplayChatHistory(newPrivateTestMessage(userID, 2, "kept")))

	uncaptioned := *photo
	uncaptioned.Caption = ""
	require.NoError(t, model.UpdateOneTelegramChatHistory(&uncaptioned))

	assert.Equal(t, [][2]string{{"2", "kept"}}, privateForwardedBatch(t, userID))
	assert.Positive(t, privateForwardedBatchTTL(t, userID))
}

func TestUpdateOneTelegramChatHistoryRemovesAPrivateForwardedCopyItCannotCompose(t *testing.T) {
	summarizeErr := errors.New("summarizer unavailable")
	openAI := &openaimock.MockClient{}
	openAI.SummarizeOneChatHistoryReturns(nil, summarizeErr)

	failing := &Model{logger: model.logger, ent: model.ent, openAI: openAI, linkprev: model.linkprev, redis: model.redis}
	userID := startPrivateForwardedSession(t)

	require.NoError(t, failing.SaveOneTelegramPrivateForwardedReplayChatHistory(newPrivateTestMessage(userID, 1, "short secret")))
	require.NoError(t, failing.SaveOneTelegramPrivateForwardedReplayChatHistory(newPrivateTestMessage(userID, 2, "kept")))

	err := failing.UpdateOneTelegramChatHistory(newPrivateTestMessage(userID, 1, strings.Repeat("長", 300)))
	require.ErrorIs(t, err, summarizeErr)

	assert.Equal(t, [][2]string{{"2", "kept"}}, privateForwardedBatch(t, userID))
}

func TestUpdateOneTelegramChatHistoryHidesTheEarlierPrivateForwardedCopyWhileComposing(t *testing.T) {
	openAI := &openaimock.MockClient{}
	composing := &Model{logger: model.logger, ent: model.ent, openAI: openAI, linkprev: model.linkprev, redis: model.redis}
	userID := startPrivateForwardedSession(t)

	require.NoError(t, composing.SaveOneTelegramPrivateForwardedReplayChatHistory(newPrivateTestMessage(userID, 1, "secret draft")))

	longText := strings.Repeat("長", 300)

	var (
		during  []telegramPrivateForwardedReplayChatHistory
		readErr error
	)

	// Texts of 300 runes or more are summarized before they are stored; the
	// batch is read while that runs.
	openAI.SummarizeOneChatHistoryStub = func(context.Context, string) (*goopenai.ChatCompletionResponse, error) {
		during, readErr = composing.FindPrivateForwardedChatHistories(userID)

		return completion("長文摘要"), nil
	}

	require.NoError(t, updateWithin(t, composing, newPrivateTestMessage(userID, 1, longText)))
	require.NoError(t, readErr)

	require.Len(t, during, 1)
	assert.Equal(t, longText, during[0].Text)
	assert.Equal(t, [][2]string{{"1", "長文摘要"}}, privateForwardedBatch(t, userID))
}

func TestUpdateOneTelegramChatHistoryLeavesOtherPrivateForwardedBatchesAlone(t *testing.T) {
	userID := startPrivateForwardedSession(t)
	require.NoError(t, model.SaveOneTelegramPrivateForwardedReplayChatHistory(newPrivateTestMessage(userID, 5, "private text")))

	// Message IDs are per chat, so a group message of the same user with the
	// same ID is another message.
	inGroup := newPrivateTestMessage(userID, 5, "group text")
	inGroup.Chat = &tgbotapi.Chat{ID: -userID, Type: "supergroup", Title: "group"}
	require.NoError(t, model.UpdateOneTelegramChatHistory(inGroup))

	assert.Equal(t, [][2]string{{"5", "private text"}}, privateForwardedBatch(t, userID))

	// A user without a session gets no batch from an edit.
	stranger := 1 + xo.RandomInt64()%1000000000000
	require.NoError(t, model.UpdateOneTelegramChatHistory(newPrivateTestMessage(stranger, 1, "edited")))

	exists, err := model.redis.Do(context.Background(), model.redis.B().Exists().Key(redis.RecapReplayFromPrivateMessageBatch1.Format(stranger)).Build()).AsInt64()
	require.NoError(t, err)
	assert.Zero(t, exists)
}
