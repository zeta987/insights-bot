package messageverify

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/gotd/td/tgerr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/nekomeowww/insights-bot/ent"
	"github.com/nekomeowww/insights-bot/internal/configs"
	"github.com/nekomeowww/insights-bot/internal/models/chathistories"
	"github.com/nekomeowww/insights-bot/pkg/types/telegram"
)

type testService struct {
	*Service

	tombstoner *fakeTombstoner
	logs       *observer.ObservedLogs
	sleeps     []time.Duration
}

// newConnectedTestService returns an enabled service whose session is
// connected to rpc. It never talks to Telegram.
func newConnectedTestService(t *testing.T, rpc rpcClient) *testService {
	t.Helper()

	testLogger, logs := newTestLogger()
	tombstoner := &fakeTombstoner{}
	botID := newTestBotID(t)

	service := newService(configs.SectionTelegram{
		APIID:    1,
		APIHash:  testAPIHash,
		BotToken: strconv.FormatInt(botID, 10) + ":" + testBotTokenSecret,
	}, testLogger, testRedis, tombstoner)
	require.True(t, service.enabled)

	ts := &testService{Service: service, tombstoner: tombstoner, logs: logs}

	var mu sync.Mutex

	service.sleep = func(_ context.Context, d time.Duration) error {
		mu.Lock()
		defer mu.Unlock()

		ts.sleeps = append(ts.sleeps, d)

		return nil
	}

	service.settled = make(chan struct{})
	service.publish(rpc)

	return ts
}

func newSupergroupRPC(deleted ...int) *fakeRPC {
	rpc := &fakeRPC{channelID: testChannelID, accessHash: testAccessHash, deleted: map[int]bool{}, missing: map[int]bool{}}
	for _, id := range deleted {
		rpc.deleted[id] = true
	}

	return rpc
}

func newBasicGroupRPC(deleted ...int) *fakeRPC {
	rpc := &fakeRPC{chatID: testBasicGroupID, deleted: map[int]bool{}, missing: map[int]bool{}}
	for _, id := range deleted {
		rpc.deleted[id] = true
	}

	return rpc
}

func rangeIDs(from, to int64) []int64 {
	ids := make([]int64, 0, to-from+1)
	for id := from; id <= to; id++ {
		ids = append(ids, id)
	}

	return ids
}

func TestRemoveDeletedInSupergroup(t *testing.T) {
	rpc := newSupergroupRPC(5, 150, 250)
	rpc.missing[7] = true
	service := newConnectedTestService(t, rpc)

	// Two rows of message 150, as edits and media rewrites may keep, and a row
	// of another chat that is never checked.
	histories := newHistories(testSupergroupChatID, rangeIDs(1, 250)...)
	histories = append(histories, newHistories(testSupergroupChatID, 150)...)
	histories = append(histories, &ent.ChatHistories{ChatID: testSupergroupChatID + 1, MessageID: 5})

	kept, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, histories)
	require.NoError(t, err)

	want := append(rangeIDs(1, 4), rangeIDs(6, 149)...)
	want = append(want, rangeIDs(151, 249)...)
	want = append(want, 5)
	assert.Equal(t, want, messageIDsOf(kept), "kept in order; a missing ID counts as present")

	batches := rpc.recordedBatches()
	require.Len(t, batches, 3)
	assert.Len(t, batches[0], 100)
	assert.Len(t, batches[1], 100)
	assert.Len(t, batches[2], 50)
	assert.Equal(t, 1, rpc.getChannelsCalls)

	assert.Equal(t, []tombstoneCall{{chatID: testSupergroupChatID, messageIDs: []int64{5, 150, 250}}}, service.tombstoner.recorded())

	accessHash, found, err := service.store.channelAccessHash(context.Background(), testChannelID)
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, testAccessHash, accessHash)

	// The next check uses the cached access hash.
	_, err = service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, newHistories(testSupergroupChatID, 1, 2))
	require.NoError(t, err)
	assert.Equal(t, 1, rpc.getChannelsCalls)
	assert.Len(t, service.tombstoner.recorded(), 1, "nothing deleted, nothing tombstoned")
}

func TestRemoveDeletedRefreshesAStaleAccessHash(t *testing.T) {
	rpc := newSupergroupRPC(2)
	service := newConnectedTestService(t, rpc)

	require.NoError(t, service.store.setChannelAccessHash(context.Background(), testChannelID, 99))

	kept, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, newHistories(testSupergroupChatID, 1, 2, 3))
	require.NoError(t, err)
	assert.Equal(t, []int64{1, 3}, messageIDsOf(kept))
	assert.Equal(t, 1, rpc.getChannelsCalls)
	assert.Equal(t, []int64{99, testAccessHash}, rpc.usedHashes)

	accessHash, _, err := service.store.channelAccessHash(context.Background(), testChannelID)
	require.NoError(t, err)
	assert.Equal(t, testAccessHash, accessHash)
}

func TestRemoveDeletedRefreshesAnAccessHashOnlyOnce(t *testing.T) {
	rpc := newSupergroupRPC()
	service := newConnectedTestService(t, rpc)

	require.NoError(t, service.store.setChannelAccessHash(context.Background(), testChannelID, 99))

	rpc.getMessagesErrs = []error{nil, tgerr.New(400, "CHANNEL_INVALID")}

	histories := newHistories(testSupergroupChatID, 1, 2)
	kept, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, histories)
	require.Error(t, err)
	assert.True(t, tgerr.Is(err, "CHANNEL_INVALID"))
	assert.Equal(t, histories, kept)
	assert.Equal(t, 1, rpc.getChannelsCalls)
	assert.Empty(t, service.tombstoner.recorded())
}

func TestRemoveDeletedResolvesAgainWhenEverythingIsDeleted(t *testing.T) {
	rpc := newSupergroupRPC(1, 2)
	service := newConnectedTestService(t, rpc)

	// An earlier check saw message 3, so 1 and 2 lie in the supergroup's range.
	_, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, newHistories(testSupergroupChatID, 3))
	require.NoError(t, err)
	require.Equal(t, 1, rpc.getChannelsCalls)

	kept, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, newHistories(testSupergroupChatID, 1, 2))
	require.NoError(t, err)
	assert.Empty(t, kept)
	assert.Equal(t, 2, rpc.getChannelsCalls, "the cached hash was confirmed first")
	assert.Equal(t, []tombstoneCall{{chatID: testSupergroupChatID, messageIDs: []int64{1, 2}}}, service.tombstoner.recorded())

	// When the bot lost access, confirming fails and nothing is tombstoned.
	rpc.forbidden = true

	histories := newHistories(testSupergroupChatID, 1, 2)
	kept, err = service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, histories)
	require.ErrorIs(t, err, errChannelForbidden)
	assert.Equal(t, histories, kept)
	assert.Len(t, service.tombstoner.recorded(), 1)
}

func TestRemoveDeletedInBasicGroup(t *testing.T) {
	rpc := newBasicGroupRPC(3, 120)
	service := newConnectedTestService(t, rpc)

	histories := newHistories(testBasicGroupChatID, rangeIDs(1, 120)...)

	kept, err := service.RemoveDeleted(context.Background(), testBasicGroupChatID, telegram.ChatTypeGroup, histories)
	require.NoError(t, err)

	want := append([]int64{1, 2}, rangeIDs(4, 119)...)
	assert.Equal(t, want, messageIDsOf(kept))
	assert.Len(t, rpc.recordedBatches(), 2)
	assert.Zero(t, rpc.getChannelsCalls)
	assert.Equal(t, []tombstoneCall{{chatID: testBasicGroupChatID, messageIDs: []int64{3, 120}}}, service.tombstoner.recorded())
}

func TestRemoveDeletedTombstonesBasicGroupMessagesOnlyInTheCheckedChat(t *testing.T) {
	// Telegram answers an ID this bot account does not own with the same
	// peerless messageEmpty as a deleted message, so 7 counts as deleted. The
	// tombstone must not reach message 7 of another basic group, which may be
	// a different message that still exists.
	const unowned = 7

	rpc := newBasicGroupRPC(unowned)
	service := newConnectedTestService(t, rpc)

	otherGroupChatID := int64(testBasicGroupChatID - 1)
	histories := newHistories(testBasicGroupChatID, 6, unowned, 8)
	histories = append(histories, newHistories(otherGroupChatID, unowned)...)

	kept, err := service.RemoveDeleted(context.Background(), testBasicGroupChatID, telegram.ChatTypeGroup, histories)
	require.NoError(t, err)

	assert.Equal(t, []*ent.ChatHistories{histories[0], histories[2], histories[3]}, kept, "the other group's row is kept as it is")
	assert.Equal(t, [][]int{{6, unowned, 8}}, rpc.recordedBatches(), "only the checked chat is asked about")
	assert.Equal(t, []tombstoneCall{{chatID: testBasicGroupChatID, messageIDs: []int64{unowned}}}, service.tombstoner.recorded())
}

// testMigratedAt is when the fake supergroup was upgraded from the fake basic
// group, in Unix milliseconds.
const testMigratedAt = int64(1_700_000_000_000)

func withTestMigration(service *testService) {
	service.tombstoner.migrations = map[int64]chathistories.ChatMigration{
		testSupergroupChatID: {FromChatID: testBasicGroupChatID, MigratedAt: testMigratedAt},
	}
}

func TestRemoveDeletedSkipsRowsCarriedOverFromABasicGroup(t *testing.T) {
	// The supergroup has no messages 900 and 901, so Telegram would answer
	// them with messageEmpty, and its message 2 is another message than the
	// carried-over message 2 of the basic group.
	rpc := newSupergroupRPC(2, 900, 901)
	service := newConnectedTestService(t, rpc)
	withTestMigration(service)

	carried := newHistoriesSentAt(testSupergroupChatID, testMigratedAt-60_000, 2, 900)
	carried = append(carried, newHistoriesSentAt(testSupergroupChatID, testMigratedAt, 901)...)
	sent := newHistoriesSentAt(testSupergroupChatID, testMigratedAt+60_000, 2, 3, 4)
	histories := append(append([]*ent.ChatHistories{}, carried...), sent...)

	kept, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, histories)
	require.NoError(t, err)

	assert.Equal(t, []*ent.ChatHistories{carried[0], carried[1], carried[2], sent[1], sent[2]}, kept,
		"carried-over rows are kept, also the one sharing an ID with a deleted message")
	assert.Equal(t, [][]int{{2, 3, 4}}, rpc.recordedBatches(), "carried-over rows are never checked")
	assert.Equal(t, []tombstoneCall{{chatID: testSupergroupChatID, migratedAt: testMigratedAt, messageIDs: []int64{2}}}, service.tombstoner.recorded(),
		"the tombstone leaves the carried-over rows alone")
}

func TestRemoveDeletedWithOnlyCarriedOverRowsAsksNothing(t *testing.T) {
	rpc := newSupergroupRPC(900)
	service := newConnectedTestService(t, rpc)
	withTestMigration(service)

	histories := newHistoriesSentAt(testSupergroupChatID, testMigratedAt-1, 900, 901)

	kept, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, histories)
	require.NoError(t, err)
	assert.Equal(t, histories, kept)
	assert.Empty(t, rpc.recordedBatches())
	assert.Zero(t, rpc.getChannelsCalls)
	assert.Empty(t, service.tombstoner.recorded())
}

func TestRemoveDeletedFailsOpenWhenTheMigrationMarkerCannotBeRead(t *testing.T) {
	rpc := newSupergroupRPC(900)
	service := newConnectedTestService(t, rpc)
	service.tombstoner.migrationErr = errors.New("redis is down")

	histories := newHistories(testSupergroupChatID, 2, 900)

	kept, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, histories)
	require.ErrorContains(t, err, "redis is down")
	assert.Equal(t, histories, kept, "nothing is checked without knowing which rows were carried over")
	assert.Empty(t, rpc.recordedBatches())
	assert.Empty(t, service.tombstoner.recorded())

	// Basic groups have no marker to look for.
	basicGroup := newConnectedTestService(t, newBasicGroupRPC(1))
	basicGroup.tombstoner.migrationErr = errors.New("redis is down")

	kept, err = basicGroup.RemoveDeleted(context.Background(), testBasicGroupChatID, telegram.ChatTypeGroup, newHistories(testBasicGroupChatID, 1, 2))
	require.NoError(t, err)
	assert.Equal(t, []int64{2}, messageIDsOf(kept))
}

func TestRemoveDeletedTrustsAnAllEmptyAnswerOnlyWithinTheKnownRange(t *testing.T) {
	t.Run("NoMarkSeenYet", func(t *testing.T) {
		// Rows carried over by an upgrade that left no marker look like this:
		// IDs the supergroup never had, all answered with messageEmpty.
		rpc := newSupergroupRPC(900, 901)
		service := newConnectedTestService(t, rpc)

		histories := newHistories(testSupergroupChatID, 900, 901)

		kept, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, histories)
		require.NoError(t, err, "keeping them is not a failure")
		assert.Equal(t, histories, kept)
		assert.Empty(t, service.tombstoner.recorded())
		assert.Equal(t, 1, rpc.getChannelsCalls, "a freshly resolved hash is not resolved again")
		assert.Equal(t, 1, service.logs.FilterMessageSnippet("every checked message came back empty").Len())
	})

	t.Run("CachedHashIsConfirmedFirst", func(t *testing.T) {
		rpc := newSupergroupRPC(900, 901)
		service := newConnectedTestService(t, rpc)
		require.NoError(t, service.store.setChannelAccessHash(context.Background(), testChannelID, testAccessHash))

		histories := newHistories(testSupergroupChatID, 900, 901)

		kept, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, histories)
		require.NoError(t, err)
		assert.Equal(t, histories, kept)
		assert.Equal(t, 1, rpc.getChannelsCalls)
		assert.Len(t, rpc.recordedBatches(), 1, "the confirmed hash is the same, so the answer stands")
		assert.Empty(t, service.tombstoner.recorded())
	})

	t.Run("BelowTheMarkMeansDeleted", func(t *testing.T) {
		rpc := newSupergroupRPC(899, 900, 901)
		service := newConnectedTestService(t, rpc)
		require.NoError(t, service.store.raiseChannelTopMessageID(context.Background(), testChannelID, 900))

		histories := newHistories(testSupergroupChatID, 899, 900, 901)

		kept, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, histories)
		require.NoError(t, err)
		assert.Equal(t, []int64{901}, messageIDsOf(kept))
		assert.Equal(t, []tombstoneCall{{chatID: testSupergroupChatID, messageIDs: []int64{899, 900}}}, service.tombstoner.recorded())
	})

	t.Run("APresentMessageAnchorsTheAnswer", func(t *testing.T) {
		// The newest messages of a window are checked as well, as long as
		// something in the answer exists.
		rpc := newSupergroupRPC(5, 6)
		service := newConnectedTestService(t, rpc)

		kept, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, newHistories(testSupergroupChatID, 4, 5, 6))
		require.NoError(t, err)
		assert.Equal(t, []int64{4}, messageIDsOf(kept))
		assert.Equal(t, []tombstoneCall{{chatID: testSupergroupChatID, messageIDs: []int64{5, 6}}}, service.tombstoner.recorded())

		top, found, err := service.store.channelTopMessageID(context.Background(), testChannelID)
		require.NoError(t, err)
		assert.True(t, found)
		assert.Equal(t, 4, top)
	})

	t.Run("WithAMarkerEveryCheckedIDBelongsToTheSupergroup", func(t *testing.T) {
		rpc := newSupergroupRPC(5, 6)
		service := newConnectedTestService(t, rpc)
		withTestMigration(service)

		kept, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, newHistoriesSentAt(testSupergroupChatID, testMigratedAt+1_000, 5, 6))
		require.NoError(t, err)
		assert.Empty(t, kept)
		assert.Equal(t, []tombstoneCall{{chatID: testSupergroupChatID, migratedAt: testMigratedAt, messageIDs: []int64{5, 6}}}, service.tombstoner.recorded())
	})
}

func TestRemoveDeletedSeesOnlyMessagesTelegramReturned(t *testing.T) {
	rpc := newSupergroupRPC(4)
	rpc.missing[6] = true
	service := newConnectedTestService(t, rpc)

	_, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, newHistories(testSupergroupChatID, 3, 4, 6))
	require.NoError(t, err)

	top, _, err := service.store.channelTopMessageID(context.Background(), testChannelID)
	require.NoError(t, err)
	assert.Equal(t, 3, top, "a missing message counts as present but was not seen")

	_, err = service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, newHistories(testSupergroupChatID, 1, 2))
	require.NoError(t, err)

	top, _, err = service.store.channelTopMessageID(context.Background(), testChannelID)
	require.NoError(t, err)
	assert.Equal(t, 3, top, "an older check never lowers the mark")
}

func TestRemoveDeletedFailsOnMessagesOfAnotherChat(t *testing.T) {
	rpc := newBasicGroupRPC(1)
	rpc.foreign = true
	service := newConnectedTestService(t, rpc)

	histories := newHistories(testBasicGroupChatID, 1, 2)

	kept, err := service.RemoveDeleted(context.Background(), testBasicGroupChatID, telegram.ChatTypeGroup, histories)
	require.ErrorIs(t, err, errPeerMismatch)
	assert.Equal(t, histories, kept)
	assert.Empty(t, service.tombstoner.recorded())
}

func TestRemoveDeletedFailsOpen(t *testing.T) {
	t.Run("RequestError", func(t *testing.T) {
		rpc := newSupergroupRPC(1, 150)
		service := newConnectedTestService(t, rpc)
		rpc.getMessagesErrs = []error{nil, errTestRPC}

		histories := newHistories(testSupergroupChatID, rangeIDs(1, 150)...)

		kept, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, histories)
		require.ErrorIs(t, err, errTestRPC)
		assert.Equal(t, histories, kept, "no batch counts when one fails")
		assert.Empty(t, service.tombstoner.recorded())
	})

	t.Run("Timeout", func(t *testing.T) {
		// A request waits like this while gotd reconnects the published
		// session: the call fails only when its budget runs out.
		rpc := newSupergroupRPC(1)
		rpc.block = true
		service := newConnectedTestService(t, rpc)
		service.budget = 50 * time.Millisecond

		histories := newHistories(testSupergroupChatID, 1, 2)
		startedAt := time.Now()

		kept, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, histories)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Less(t, time.Since(startedAt), 5*time.Second)
		assert.Equal(t, histories, kept)
		assert.Empty(t, service.tombstoner.recorded())
	})

	t.Run("ResolveError", func(t *testing.T) {
		rpc := newSupergroupRPC(1)
		rpc.getChannelsErrs = []error{tgerr.New(400, "CHANNEL_PRIVATE")}
		service := newConnectedTestService(t, rpc)

		histories := newHistories(testSupergroupChatID, 1, 2)

		kept, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, histories)
		require.Error(t, err)
		assert.True(t, tgerr.Is(err, "CHANNEL_PRIVATE"))
		assert.Equal(t, histories, kept)
	})

	t.Run("NotASupergroupID", func(t *testing.T) {
		service := newConnectedTestService(t, newSupergroupRPC(1))
		histories := newHistories(testBasicGroupChatID, 1)

		kept, err := service.RemoveDeleted(context.Background(), testBasicGroupChatID, telegram.ChatTypeSuperGroup, histories)
		require.ErrorIs(t, err, errNotSupergroupID)
		assert.Equal(t, histories, kept)
	})
}

func TestRemoveDeletedHonorsFloodWaitWithinTheBudget(t *testing.T) {
	rpc := newSupergroupRPC(2)
	rpc.getChannelsErrs = []error{tgerr.New(420, "FLOOD_WAIT_3")}
	rpc.getMessagesErrs = []error{tgerr.New(420, "FLOOD_WAIT_3")}
	service := newConnectedTestService(t, rpc)

	kept, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, newHistories(testSupergroupChatID, 1, 2))
	require.NoError(t, err)
	assert.Equal(t, []int64{1}, messageIDsOf(kept))
	assert.Equal(t, []time.Duration{testFloodWaitDuration, testFloodWaitDuration}, service.sleeps)
	assert.Equal(t, 2, rpc.getChannelsCalls)
	assert.Len(t, rpc.recordedBatches(), 2)
}

func TestRemoveDeletedGivesUpOnAFloodWaitPastTheBudget(t *testing.T) {
	rpc := newSupergroupRPC(2)
	rpc.getChannelsErrs = []error{tgerr.New(420, "FLOOD_WAIT_60")}
	service := newConnectedTestService(t, rpc)

	histories := newHistories(testSupergroupChatID, 1, 2)

	kept, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, histories)
	require.Error(t, err)
	assert.True(t, tgerr.Is(err, tgerr.ErrFloodWait))
	assert.Empty(t, service.sleeps)
	assert.Equal(t, histories, kept)
}

func TestRemoveDeletedStopsRetryingFloodWaits(t *testing.T) {
	rpc := newSupergroupRPC()
	for range maxFloodWaits + 1 {
		rpc.getChannelsErrs = append(rpc.getChannelsErrs, tgerr.New(420, "FLOOD_WAIT_1"))
	}

	service := newConnectedTestService(t, rpc)

	_, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, newHistories(testSupergroupChatID, 1))
	require.Error(t, err)
	assert.Len(t, service.sleeps, maxFloodWaits)
}

func TestRemoveDeletedLeavesDeletedMessagesOutWhenTombstoningFails(t *testing.T) {
	rpc := newSupergroupRPC(2)
	service := newConnectedTestService(t, rpc)
	service.tombstoner.err = errors.New("database is down")

	kept, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, newHistories(testSupergroupChatID, 1, 2, 3))
	require.ErrorContains(t, err, "database is down")
	assert.Equal(t, []int64{1, 3}, messageIDsOf(kept))
}

func TestRemoveDeletedChecksOnlyGroups(t *testing.T) {
	rpc := newSupergroupRPC(1)
	service := newConnectedTestService(t, rpc)

	for _, chatType := range []telegram.ChatType{telegram.ChatTypePrivate, telegram.ChatTypeChannel, "unknown"} {
		histories := newHistories(testSupergroupChatID, 1, 2)

		kept, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, chatType, histories)
		require.NoError(t, err)
		assert.Equal(t, histories, kept, chatType)
	}

	kept, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, nil)
	require.NoError(t, err)
	assert.Nil(t, kept)

	assert.Empty(t, rpc.recordedBatches())
	assert.Zero(t, rpc.getChannelsCalls)
}

func TestRemoveDeletedNeverLogsSecrets(t *testing.T) {
	rpc := newSupergroupRPC(2)
	rpc.getMessagesErrs = []error{errors.New("failure")}
	service := newConnectedTestService(t, rpc)

	_, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, newHistories(testSupergroupChatID, 1, 2))
	require.Error(t, err)

	_, err = service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, newHistories(testSupergroupChatID, 1, 2))
	require.NoError(t, err)
	require.NotZero(t, service.logs.Len())

	for _, entry := range service.logs.All() {
		logged := fmt.Sprint(entry.Message, entry.ContextMap())
		for _, secret := range []string{secretText, testAPIHash, testBotTokenSecret, strconv.FormatInt(testAccessHash, 10)} {
			assert.NotContains(t, logged, secret)
		}
	}
}

func TestDisabledServiceKeepsEverything(t *testing.T) {
	for _, tc := range []struct {
		name   string
		config configs.SectionTelegram
		level  zapcore.Level
	}{
		{name: "NoAPIID", config: configs.SectionTelegram{APIHash: testAPIHash, BotToken: "1:token"}, level: zapcore.InfoLevel},
		{name: "NoAPIHash", config: configs.SectionTelegram{APIID: 1, BotToken: "1:token"}, level: zapcore.InfoLevel},
		{name: "NoBotToken", config: configs.SectionTelegram{APIID: 1, APIHash: testAPIHash}, level: zapcore.InfoLevel},
		{name: "BadBotToken", config: configs.SectionTelegram{APIID: 1, APIHash: testAPIHash, BotToken: "token"}, level: zapcore.WarnLevel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testLogger, logs := newTestLogger()
			tombstoner := &fakeTombstoner{}
			service := newService(tc.config, testLogger, testRedis, tombstoner)

			assert.False(t, service.enabled)
			require.Equal(t, 1, logs.Len())
			assert.Equal(t, tc.level, logs.All()[0].Level)
			assert.NotContains(t, logs.All()[0].Message, testAPIHash)

			require.NoError(t, service.start(context.Background()))
			assert.Nil(t, service.cancel, "no goroutine runs")

			histories := newHistories(testSupergroupChatID, 1, 2)

			kept, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, histories)
			require.NoError(t, err)
			assert.Equal(t, histories, kept)
			assert.Empty(t, tombstoner.recorded())

			require.NoError(t, service.stop(context.Background()))
			assert.Equal(t, 1, logs.Len(), "one log line, at startup")
		})
	}

	testLogger, logs := newTestLogger()
	service := newService(configs.SectionTelegram{APIID: 1, APIHash: testAPIHash, BotToken: "1:token"}, testLogger, nil, &fakeTombstoner{})
	assert.False(t, service.enabled, "no Redis to keep the session")
	assert.Equal(t, 1, logs.Len())
}

func TestNopKeepsEverything(t *testing.T) {
	histories := newHistories(testSupergroupChatID, 1, 2)

	kept, err := Nop.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, histories)
	require.NoError(t, err)
	assert.Equal(t, histories, kept)
}

func TestEnabledServiceNeverLogsSecrets(t *testing.T) {
	testLogger, logs := newTestLogger()
	service := newService(configs.SectionTelegram{APIID: 1, APIHash: testAPIHash, BotToken: "42:" + testBotTokenSecret}, testLogger, testRedis, &fakeTombstoner{})

	assert.True(t, service.enabled)
	assert.Equal(t, int64(42), service.botID)

	for _, entry := range logs.All() {
		logged := fmt.Sprint(entry.Message, entry.ContextMap())
		assert.NotContains(t, logged, testAPIHash)
		assert.NotContains(t, logged, testBotTokenSecret)
	}
}

func TestBotIDFromToken(t *testing.T) {
	botID, ok := botIDFromToken("123456789:AAE-secret")
	assert.True(t, ok)
	assert.Equal(t, int64(123456789), botID)

	for _, token := range []string{"", "123456789", "bot:123", "-5:abc", "0:abc"} {
		_, ok := botIDFromToken(token)
		assert.False(t, ok, token)
	}
}
