package chathistories

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nekomeowww/insights-bot/ent"
	"github.com/nekomeowww/insights-bot/ent/chathistories"
	"github.com/nekomeowww/insights-bot/internal/thirdparty/openai/openaimock"
)

// newSummarizingModel returns a model whose summarizer fails, so a test can
// count compositions of long texts and see an edit it composed turn into a
// tombstone.
func newSummarizingModel(summarizeErr error) (*Model, *openaimock.MockClient) {
	openAI := &openaimock.MockClient{}
	openAI.SummarizeOneChatHistoryReturns(nil, summarizeErr)

	return &Model{logger: model.logger, ent: model.ent, openAI: openAI, linkprev: model.linkprev, redis: model.redis}, openAI
}

// Texts of 300 runes or more are summarized before they are stored, so an
// edit to one shows whether the edit was composed.
var longEditText = strings.Repeat("長", 300)

// historiesOfMessage returns every stored row of a message ID in a chat.
func historiesOfMessage(t *testing.T, chatID int64, messageID int64) []*ent.ChatHistories {
	t.Helper()

	rows, err := model.ent.ChatHistories.Query().
		Where(chathistories.ChatID(chatID), chathistories.MessageID(messageID)).
		All(context.Background())
	require.NoError(t, err)

	return rows
}

func TestUpdateOneTelegramChatHistoryLeavesUnrecordedChatsAlone(t *testing.T) {
	summarizeErr := errors.New("summarizer called")

	t.Run("GroupWithRecapsOff", func(t *testing.T) {
		subject, openAI := newSummarizingModel(summarizeErr)
		chatID := newEditTestChat(t)

		// Nothing of the chat was recorded, as in a group with recaps off.
		require.NoError(t, subject.UpdateOneTelegramChatHistory(newEditTestMessage(chatID, 7, longEditText)))

		assert.Zero(t, openAI.SummarizeOneChatHistoryCallCount(), "the edit is not sent to a model")
		assert.Zero(t, countHistories(t, chatID), "an edit never creates rows")
	})

	t.Run("PrivateChatWithoutASession", func(t *testing.T) {
		subject, openAI := newSummarizingModel(summarizeErr)

		message := newEditTestMessage(time.Now().UnixNano(), 7, longEditText)
		message.Chat.Type = "private"
		message.From = &tgbotapi.User{ID: message.Chat.ID, FirstName: "Tester"}

		require.NoError(t, subject.UpdateOneTelegramChatHistory(message))
		assert.Zero(t, openAI.SummarizeOneChatHistoryCallCount())
	})

	t.Run("RecordedBeforeRecapsWereTurnedOff", func(t *testing.T) {
		subject, openAI := newSummarizingModel(summarizeErr)
		chatID := newEditTestChat(t)

		// Rows recorded while recaps were on still get every edit.
		require.NoError(t, subject.SaveOneTelegramChatHistory(newEditTestMessage(chatID, 7, "short secret")))

		err := subject.UpdateOneTelegramChatHistory(newEditTestMessage(chatID, 7, longEditText))
		require.ErrorIs(t, err, summarizeErr)
		assert.Equal(t, 1, openAI.SummarizeOneChatHistoryCallCount())
		assert.Empty(t, storedHistory(t, chatID, 7).Text, "the earlier text does not outlive the edit")
	})
}

func TestEditsOfAnUpgradedSupergroupLeaveCarriedOverRowsAlone(t *testing.T) {
	ctx := context.Background()
	chatID := newMigrationTestChat(t)
	now := time.Now()

	// A row carried over from the basic group keeps its basic group message
	// ID, which here is also the ID of a message sent in the supergroup.
	carried := newEditTestMessage(chatID, 5, "basic group message")
	carried.Date = int(now.Add(-2 * time.Hour).Unix())
	require.NoError(t, model.SaveOneTelegramChatHistory(carried))

	carriedReply := newEditTestMessage(chatID, 6, "basic group reply")
	carriedReply.Date = carried.Date
	carriedReply.ReplyToMessage = carried
	require.NoError(t, model.SaveOneTelegramChatHistory(carriedReply))

	require.NoError(t, model.RecordChatMigration(ctx, -4242, chatID, now.Add(-time.Hour)))

	own := newEditTestMessage(chatID, 5, "supergroup message")
	require.NoError(t, model.SaveOneTelegramChatHistory(own))

	markHistoriesUpdatedAt(t, chatID, 1)

	edited := *own
	edited.Text = "supergroup message, edited"
	require.NoError(t, model.UpdateOneTelegramChatHistory(&edited))

	// The new text goes to the supergroup message only. The carried-over row
	// is another message, but rows of the same ID sent by the migration
	// cannot be told apart from this one, so it is tombstoned rather than
	// given text that is not its own.
	rows := historiesOfMessage(t, chatID, 5)
	require.Len(t, rows, 2)
	assert.ElementsMatch(t, []string{"", "supergroup message, edited"}, historyTexts(rows))

	for _, row := range rows {
		assert.Greater(t, row.UpdatedAt, int64(1), "every row of the ID is marked edited")
	}

	assert.Empty(t, storedHistory(t, chatID, 6).RepliedToText, "the carried-over reply loses its copy")
	assert.Equal(t, "basic group reply", storedHistory(t, chatID, 6).Text)
}

// Telegram dates messages to the second, so a message sent in the supergroup
// within the second of the migration looks carried over. Its edit must still
// leave none of its earlier text behind.
func TestEditOfAMessageSentAsTheSupergroupTookOverLeavesNoEarlierText(t *testing.T) {
	ctx := context.Background()
	chatID := newMigrationTestChat(t)
	migratedAt := time.Now().Truncate(time.Second).Add(500 * time.Millisecond)

	require.NoError(t, model.RecordChatMigration(ctx, -4242, chatID, migratedAt))

	message := newEditTestMessage(chatID, 9, "sent as the supergroup took over")
	message.Date = int(migratedAt.Unix())
	require.NoError(t, model.SaveOneTelegramChatHistory(message))

	edited := *message
	edited.Text = "edited"
	require.NoError(t, model.UpdateOneTelegramChatHistory(&edited))

	assert.Empty(t, storedHistory(t, chatID, 9).Text, "the earlier text is gone, even though the new text could not be placed")
	assert.Empty(t, windowMessageIDs(t, chatID))
}
