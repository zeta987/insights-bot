package chathistories

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
)

// storeTestHistory records one message of a chat with the given type, sent a
// minute ago and last written at updatedAt 1.
func storeTestHistory(t *testing.T, chatID int64, chatType telegram.ChatType, messageID, repliedToMessageID int64, text, repliedToText string) {
	t.Helper()

	storeTestHistorySentAt(t, chatID, chatType, messageID, repliedToMessageID, text, repliedToText, time.Now().Add(-time.Minute))
}

// storeTestHistorySentAt records one message of a chat with the given type,
// sent at sentAt and last written at updatedAt 1.
func storeTestHistorySentAt(t *testing.T, chatID int64, chatType telegram.ChatType, messageID, repliedToMessageID int64, text, repliedToText string, sentAt time.Time) {
	t.Helper()

	_, err := model.ent.ChatHistories.Create().
		SetChatID(chatID).
		SetChatType(string(chatType)).
		SetMessageID(messageID).
		SetUserID(42).
		SetFullName("Tester").
		SetText(text).
		SetRepliedToMessageID(repliedToMessageID).
		SetRepliedToText(repliedToText).
		SetChattedAt(sentAt.UnixMilli()).
		SetCreatedAt(sentAt.UnixMilli()).
		SetUpdatedAt(1).
		Save(context.Background())
	require.NoError(t, err)
}

// MTProto answers a deleted message, and an ID the bot account does not own,
// with a messageEmpty that names no chat. A basic group tombstone must
// therefore stay in the chat that was checked: the same ID may name a message
// of another basic group the bot is in.
func TestTombstoningBasicGroupMessagesStaysInTheCheckedChat(t *testing.T) {
	checked := newEditTestChat(t)
	other := newEditTestChat(t)

	base := time.Now().UnixNano()
	deleted, reply := base+1, base+2

	storeTestHistory(t, checked, telegram.ChatTypeGroup, deleted, 0, "secret", "")
	storeTestHistory(t, checked, telegram.ChatTypeGroup, reply, deleted, "re: secret", "secret")
	storeTestHistory(t, other, telegram.ChatTypeGroup, deleted, 0, "same ID elsewhere", "")
	storeTestHistory(t, other, telegram.ChatTypeGroup, reply, deleted, "re: elsewhere", "same ID elsewhere")

	require.NoError(t, model.TombstoneTelegramChatHistories(checked, []int64{deleted, deleted, base + 99}))

	tombstone := storedHistory(t, checked, int(deleted))
	assert.Empty(t, tombstone.Text)
	assert.Greater(t, tombstone.UpdatedAt, int64(1))
	assert.Empty(t, storedHistory(t, checked, int(reply)).RepliedToText)
	assert.Equal(t, []int64{reply}, windowMessageIDs(t, checked))

	elsewhere := storedHistory(t, other, int(deleted))
	assert.Equal(t, "same ID elsewhere", elsewhere.Text, "another basic group keeps its message")
	assert.Equal(t, int64(1), elsewhere.UpdatedAt)
	assert.Equal(t, "same ID elsewhere", storedHistory(t, other, int(reply)).RepliedToText)
	assert.Equal(t, []int64{deleted, reply}, windowMessageIDs(t, other))
}
