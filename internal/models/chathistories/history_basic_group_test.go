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
// minute ago and last written at updatedAt.
func storeTestHistory(t *testing.T, chatID int64, chatType telegram.ChatType, messageID, repliedToMessageID int64, text, repliedToText string) {
	t.Helper()

	sentAt := time.Now().Add(-time.Minute).UnixMilli()

	_, err := model.ent.ChatHistories.Create().
		SetChatID(chatID).
		SetChatType(string(chatType)).
		SetMessageID(messageID).
		SetUserID(42).
		SetFullName("Tester").
		SetText(text).
		SetRepliedToMessageID(repliedToMessageID).
		SetRepliedToText(repliedToText).
		SetChattedAt(sentAt).
		SetCreatedAt(sentAt).
		SetUpdatedAt(1).
		Save(context.Background())
	require.NoError(t, err)
}

func TestTombstoneBasicGroupChatHistories(t *testing.T) {
	groupA := newEditTestChat(t)
	groupB := newEditTestChat(t)
	supergroup := newEditTestChat(t)
	private := newEditTestChat(t)

	// A bot numbers the messages of its basic groups and private chats in
	// one sequence, so these IDs are unique to this test across the shared
	// database. Supergroups number their messages on their own.
	base := time.Now().UnixNano()
	deletedInA, deletedInB, kept := base+1, base+2, base+3

	storeTestHistory(t, groupA, telegram.ChatTypeGroup, deletedInA, 0, "secret A", "")
	storeTestHistory(t, groupA, telegram.ChatTypeGroup, kept, deletedInA, "re: A", "secret A")
	storeTestHistory(t, groupB, telegram.ChatTypeGroup, deletedInB, 0, "secret B", "")
	storeTestHistory(t, supergroup, telegram.ChatTypeSuperGroup, deletedInA, 0, "same ID elsewhere", "")
	storeTestHistory(t, supergroup, telegram.ChatTypeSuperGroup, base+4, deletedInA, "re: elsewhere", "same ID elsewhere")
	storeTestHistory(t, private, telegram.ChatTypePrivate, deletedInB, 0, "private", "")

	// Duplicates, an ID that was never recorded and an empty call are fine.
	require.NoError(t, model.TombstoneBasicGroupChatHistories([]int64{deletedInA, deletedInB, deletedInA, base + 99}))
	require.NoError(t, model.TombstoneBasicGroupChatHistories(nil))

	for _, tombstone := range []struct {
		chatID    int64
		messageID int64
	}{{groupA, deletedInA}, {groupB, deletedInB}} {
		row := storedHistory(t, tombstone.chatID, int(tombstone.messageID))
		assert.Empty(t, row.Text)
		assert.Greater(t, row.UpdatedAt, int64(1))
	}

	reply := storedHistory(t, groupA, int(kept))
	assert.Equal(t, "re: A", reply.Text)
	assert.Empty(t, reply.RepliedToText)
	assert.Equal(t, int64(1), reply.UpdatedAt, "replied_to_text is not part of a recap prompt")

	elsewhere := storedHistory(t, supergroup, int(deletedInA))
	assert.Equal(t, "same ID elsewhere", elsewhere.Text, "supergroups are not basic groups")
	assert.Equal(t, int64(1), elsewhere.UpdatedAt)
	assert.Equal(t, "same ID elsewhere", storedHistory(t, supergroup, int(base+4)).RepliedToText)

	assert.Equal(t, "private", storedHistory(t, private, int(deletedInB)).Text)

	assert.Equal(t, []int64{kept}, windowMessageIDs(t, groupA))
	assert.Empty(t, windowMessageIDs(t, groupB))

	// Tombstoning again changes nothing but updated_at.
	require.NoError(t, model.TombstoneBasicGroupChatHistories([]int64{deletedInA}))
	assert.Empty(t, storedHistory(t, groupA, int(deletedInA)).Text)
	assert.Equal(t, []int64{kept}, windowMessageIDs(t, groupA))
}
