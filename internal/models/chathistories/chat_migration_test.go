package chathistories

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nekomeowww/insights-bot/ent"
	"github.com/nekomeowww/insights-bot/pkg/types/redis"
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
