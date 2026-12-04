package messageverify

import (
	"context"
	"math"
	"testing"

	"github.com/gotd/td/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nekomeowww/insights-bot/pkg/types/redis"
)

func TestRedisStoreSession(t *testing.T) {
	ctx := context.Background()
	store := newRedisStore(testRedis, newTestBotID(t))

	_, err := store.LoadSession(ctx)
	require.ErrorIs(t, err, session.ErrNotFound)

	// Sessions are binary.
	data := []byte{0x00, 0xff, '{', '"', 0x7f, 0x00}
	require.NoError(t, store.StoreSession(ctx, data))

	loaded, err := store.LoadSession(ctx)
	require.NoError(t, err)
	assert.Equal(t, data, loaded)

	// Another bot has its own session.
	_, err = newRedisStore(testRedis, newTestBotID(t)).LoadSession(ctx)
	require.ErrorIs(t, err, session.ErrNotFound)

	require.NoError(t, store.wipeSession(ctx))

	_, err = store.LoadSession(ctx)
	require.ErrorIs(t, err, session.ErrNotFound)
}

func TestRedisStoreEmptySessionIsMissing(t *testing.T) {
	ctx := context.Background()
	store := newRedisStore(testRedis, newTestBotID(t))

	require.NoError(t, store.StoreSession(ctx, nil))

	_, err := store.LoadSession(ctx)
	require.ErrorIs(t, err, session.ErrNotFound)
}

func TestRedisStoreAccessHashes(t *testing.T) {
	ctx := context.Background()
	botID := newTestBotID(t)
	store := newRedisStore(testRedis, botID)

	_, found, err := store.channelAccessHash(ctx, testChannelID)
	require.NoError(t, err)
	assert.False(t, found)

	require.NoError(t, store.setChannelAccessHash(ctx, testChannelID, testAccessHash))
	require.NoError(t, store.setChannelAccessHash(ctx, testChannelID+1, 5))

	accessHash, found, err := store.channelAccessHash(ctx, testChannelID)
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, testAccessHash, accessHash)

	require.NoError(t, store.setChannelAccessHash(ctx, testChannelID, 6))

	accessHash, _, err = store.channelAccessHash(ctx, testChannelID)
	require.NoError(t, err)
	assert.Equal(t, int64(6), accessHash)

	// A corrupt value counts as missing, so it is resolved again.
	require.NoError(t, testRedis.Do(ctx, testRedis.B().Hset().Key(redis.MTProtoBotChannelAccessHashes1.Format(botID)).
		FieldValue().FieldValue("777", "not-a-number").Build()).Error())

	_, found, err = store.channelAccessHash(ctx, 777)
	require.NoError(t, err)
	assert.False(t, found)
}

func TestRedisStoreTopMessageIDs(t *testing.T) {
	ctx := context.Background()
	store := newRedisStore(testRedis, newTestBotID(t))

	_, found, err := store.channelTopMessageID(ctx, testChannelID)
	require.NoError(t, err)
	assert.False(t, found)

	require.NoError(t, store.raiseChannelTopMessageID(ctx, testChannelID, 50))
	require.NoError(t, store.raiseChannelTopMessageID(ctx, testChannelID, 20), "a lower ID never lowers the mark")
	require.NoError(t, store.raiseChannelTopMessageID(ctx, testChannelID+1, 7))

	top, found, err := store.channelTopMessageID(ctx, testChannelID)
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, 50, top)

	require.NoError(t, store.raiseChannelTopMessageID(ctx, testChannelID, math.MaxInt32))

	top, _, err = store.channelTopMessageID(ctx, testChannelID)
	require.NoError(t, err)
	assert.Equal(t, math.MaxInt32, top, "message IDs fit a score exactly")

	top, _, err = store.channelTopMessageID(ctx, testChannelID+1)
	require.NoError(t, err)
	assert.Equal(t, 7, top)
}

func TestRedisStoreWipe(t *testing.T) {
	ctx := context.Background()
	store := newRedisStore(testRedis, newTestBotID(t))

	require.NoError(t, store.StoreSession(ctx, []byte("session")))
	require.NoError(t, store.setChannelAccessHash(ctx, testChannelID, testAccessHash))
	require.NoError(t, store.raiseChannelTopMessageID(ctx, testChannelID, 5))

	require.NoError(t, store.wipe(ctx))

	_, err := store.LoadSession(ctx)
	require.ErrorIs(t, err, session.ErrNotFound)

	_, found, err := store.channelAccessHash(ctx, testChannelID)
	require.NoError(t, err)
	assert.False(t, found)

	_, found, err = store.channelTopMessageID(ctx, testChannelID)
	require.NoError(t, err)
	assert.False(t, found)
}
