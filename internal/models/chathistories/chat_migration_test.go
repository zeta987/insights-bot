package chathistories

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nekomeowww/insights-bot/ent"
	"github.com/nekomeowww/insights-bot/ent/chathistories"
	"github.com/nekomeowww/insights-bot/pkg/types/redis"
	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
)

// newMigrationTestChat returns a chat ID whose migration marker is removed
// after the test.
func newMigrationTestChat(t *testing.T) int64 {
	t.Helper()

	chatID := newEditTestChat(t)

	t.Cleanup(func() {
		_ = model.redis.Do(context.Background(), model.redis.B().Del().Key(redis.ChatMigration1.Format(chatID)).Build()).Error()
	})

	return chatID
}

func TestChatMigrationMarker(t *testing.T) {
	ctx := context.Background()
	supergroup := newMigrationTestChat(t)
	basicGroup := int64(-4242)
	migratedAt := time.Unix(1_700_000_000, 0)

	migration, err := model.FindChatMigration(ctx, supergroup)
	require.NoError(t, err)
	assert.Nil(t, migration, "no marker yet")

	require.NoError(t, model.RecordChatMigration(ctx, basicGroup, supergroup, migratedAt))
	// A redelivered update records the same migration again.
	require.NoError(t, model.RecordChatMigration(ctx, basicGroup, supergroup, migratedAt))

	migration, err = model.FindChatMigration(ctx, supergroup)
	require.NoError(t, err)
	assert.Equal(t, &ChatMigration{FromChatID: basicGroup, MigratedAt: migratedAt.UnixMilli()}, migration)

	key := redis.ChatMigration1.Format(supergroup)

	raw, err := model.redis.Do(ctx, model.redis.B().Get().Key(key).Build()).ToString()
	require.NoError(t, err)
	assert.JSONEq(t, `{"from_chat_id":-4242,"migrated_at_ms":1700000000000}`, raw)

	ttl, err := model.redis.Do(ctx, model.redis.B().Ttl().Key(key).Build()).AsInt64()
	require.NoError(t, err)
	assert.InDelta(t, chatMigrationTTL.Seconds(), float64(ttl), 60)

	// A marker that cannot be read is an error, never a missing marker.
	require.NoError(t, model.redis.Do(ctx, model.redis.B().Set().Key(key).Value("not json").Build()).Error())

	migration, err = model.FindChatMigration(ctx, supergroup)
	require.Error(t, err)
	assert.Nil(t, migration)
}

func TestChatMigrationMarkerWithoutRedis(t *testing.T) {
	withoutRedis := &Model{logger: model.logger, ent: model.ent}

	require.NoError(t, withoutRedis.RecordChatMigration(context.Background(), -1, -1001, time.Now()))

	migration, err := withoutRedis.FindChatMigration(context.Background(), -1001)
	require.NoError(t, err)
	assert.Nil(t, migration)
}

func TestChatMigrationCarriedOver(t *testing.T) {
	migration := ChatMigration{FromChatID: -1, MigratedAt: 5_000}

	assert.True(t, migration.CarriedOver(&ent.ChatHistories{ChattedAt: 4_000}))
	assert.True(t, migration.CarriedOver(&ent.ChatHistories{ChattedAt: 5_000}), "same second as the migration")
	assert.False(t, migration.CarriedOver(&ent.ChatHistories{ChattedAt: 6_000}))
	assert.False(t, migration.CarriedOver(nil))
}

// migratedTestHistory returns the row of a message of a chat sent on the
// given side of a migration.
func migratedTestHistory(t *testing.T, chatID, messageID int64, carriedOver bool, migratedAt time.Time) *ent.ChatHistories {
	t.Helper()

	query := model.ent.ChatHistories.Query().Where(chathistories.ChatID(chatID), chathistories.MessageID(messageID))
	if carriedOver {
		query = query.Where(chathistories.ChattedAtLTE(migratedAt.UnixMilli()))
	} else {
		query = query.Where(chathistories.ChattedAtGT(migratedAt.UnixMilli()))
	}

	history, err := query.Only(context.Background())
	require.NoError(t, err)

	return history
}

func TestTombstoneMigratedChatHistoriesLeavesCarriedOverRowsAlone(t *testing.T) {
	basicGroup := newEditTestChat(t)
	supergroup := newMigrationTestChat(t)

	migratedAt := time.Now().Add(-time.Hour).Truncate(time.Second)
	before, after := migratedAt.Add(-time.Minute), migratedAt.Add(time.Minute)

	// The bot numbered the basic group messages in its own sequence, and the
	// supergroup starts again from 1, so message 2 exists on both sides.
	storeTestHistorySentAt(t, basicGroup, telegram.ChatTypeGroup, 2, 0, "old two", "", before)
	storeTestHistorySentAt(t, basicGroup, telegram.ChatTypeGroup, 3, 2, "re: old two", "old two", before)

	require.NoError(t, model.RecordChatMigration(context.Background(), basicGroup, supergroup, migratedAt))
	require.NoError(t, model.MigrateChatHistoriesOfChatFromChatIDToChatID(basicGroup, supergroup))

	storeTestHistorySentAt(t, supergroup, telegram.ChatTypeSuperGroup, 2, 0, "new two", "", after)
	storeTestHistorySentAt(t, supergroup, telegram.ChatTypeSuperGroup, 3, 2, "re: new two", "new two", after)

	migration, err := model.FindChatMigration(context.Background(), supergroup)
	require.NoError(t, err)
	require.NotNil(t, migration)

	require.NoError(t, model.TombstoneMigratedChatHistories(supergroup, *migration, []int64{2, 2}))
	require.NoError(t, model.TombstoneMigratedChatHistories(supergroup, *migration, nil))

	tombstone := migratedTestHistory(t, supergroup, 2, false, migratedAt)
	assert.Empty(t, tombstone.Text)
	assert.Greater(t, tombstone.UpdatedAt, int64(1))
	assert.Empty(t, migratedTestHistory(t, supergroup, 3, false, migratedAt).RepliedToText)

	carried := migratedTestHistory(t, supergroup, 2, true, migratedAt)
	assert.Equal(t, "old two", carried.Text, "the carried-over message 2 is another message")
	assert.Equal(t, string(telegram.ChatTypeSuperGroup), carried.ChatType)
	assert.Equal(t, int64(1), carried.UpdatedAt)
	assert.Equal(t, "old two", migratedTestHistory(t, supergroup, 3, true, migratedAt).RepliedToText)
}
