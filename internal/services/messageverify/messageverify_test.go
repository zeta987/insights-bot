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

	migrations *fakeMigrations
	logs       *observer.ObservedLogs
	sleeps     []time.Duration
}

// newConnectedTestService returns an enabled service whose session is
// connected to rpc. It never talks to Telegram.
func newConnectedTestService(t *testing.T, rpc rpcClient) *testService {
	t.Helper()

	testLogger, logs := newTestLogger()
	migrations := &fakeMigrations{}
	botID := newTestBotID(t)

	service := newService(configs.SectionTelegram{
		APIID:    1,
		APIHash:  testAPIHash,
		BotToken: strconv.FormatInt(botID, 10) + ":" + testBotTokenSecret,
	}, testLogger, testRedis, migrations)
	require.True(t, service.enabled)

	ts := &testService{Service: service, migrations: migrations, logs: logs}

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
	assert.Equal(t, secretText, histories[4].Text, "the rows left out are not changed")

	batches := rpc.recordedBatches()
	require.Len(t, batches, 3)
	assert.Len(t, batches[0], 100)
	assert.Len(t, batches[1], 100)
	assert.Len(t, batches[2], 50)
	assert.Equal(t, 1, rpc.getChannelsCalls)

	accessHash, found, err := service.store.channelAccessHash(context.Background(), testChannelID)
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, testAccessHash, accessHash)

	// The next check uses the cached access hash.
	_, err = service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, newHistories(testSupergroupChatID, 1, 2))
	require.NoError(t, err)
	assert.Equal(t, 1, rpc.getChannelsCalls)
}

// A message left out once is asked about again: Telegram has reported a
// message that still existed as messageEmpty, so no answer is final.
func TestRemoveDeletedLeavesAMessageOutOfOneCallOnly(t *testing.T) {
	rpc := newSupergroupRPC(395)
	service := newConnectedTestService(t, rpc)

	histories := newHistories(testSupergroupChatID, 394, 395, 396)

	kept, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, histories)
	require.NoError(t, err)
	assert.Equal(t, []int64{394, 396}, messageIDsOf(kept))

	rpc.mu.Lock()
	delete(rpc.deleted, 395)
	rpc.mu.Unlock()

	kept, err = service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, histories)
	require.NoError(t, err)
	assert.Equal(t, histories, kept)
	assert.Equal(t, [][]int{{394, 395, 396}, {394, 395, 396}}, rpc.recordedBatches())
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
}

func TestRemoveDeletedLeavesOutAnAnswerThatIsEmptyThroughout(t *testing.T) {
	t.Run("FreshHash", func(t *testing.T) {
		// No earlier answer is needed to trust an empty one: a message left
		// out by mistake only misses this recap.
		rpc := newSupergroupRPC(900, 901)
		service := newConnectedTestService(t, rpc)

		kept, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, newHistories(testSupergroupChatID, 900, 901))
		require.NoError(t, err)
		assert.Empty(t, kept)
		assert.Equal(t, 1, rpc.getChannelsCalls, "a freshly resolved hash is not resolved again")
		assert.Len(t, rpc.recordedBatches(), 1)
	})

	t.Run("CachedHashIsConfirmedFirst", func(t *testing.T) {
		rpc := newSupergroupRPC(1, 2)
		service := newConnectedTestService(t, rpc)
		require.NoError(t, service.store.setChannelAccessHash(context.Background(), testChannelID, testAccessHash))

		kept, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, newHistories(testSupergroupChatID, 1, 2))
		require.NoError(t, err)
		assert.Empty(t, kept)
		assert.Equal(t, 1, rpc.getChannelsCalls, "the cached hash was confirmed")
		assert.Len(t, rpc.recordedBatches(), 1, "the confirmed hash is the same, so the answer stands")
	})

	t.Run("LostAccessFailsOpen", func(t *testing.T) {
		rpc := newSupergroupRPC(1, 2)
		rpc.forbidden = true
		service := newConnectedTestService(t, rpc)
		require.NoError(t, service.store.setChannelAccessHash(context.Background(), testChannelID, testAccessHash))

		histories := newHistories(testSupergroupChatID, 1, 2)

		kept, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, histories)
		require.ErrorIs(t, err, errChannelForbidden)
		assert.Equal(t, histories, kept)
	})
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
}

func TestRemoveDeletedLeavesOutBasicGroupMessagesOnlyInTheCheckedChat(t *testing.T) {
	// Telegram answers an ID this bot account does not own with the same
	// peerless messageEmpty as a deleted message, so 7 counts as deleted. That
	// must not reach message 7 of another basic group, which may be a
	// different message that still exists.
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
}

// testMigratedAt is when the fake supergroup was upgraded from the fake basic
// group, in Unix milliseconds.
const testMigratedAt = int64(1_700_000_000_000)

func withTestMigration(service *testService) {
	service.migrations.setMigration(testSupergroupChatID, chathistories.ChatMigration{FromChatID: testBasicGroupChatID, MigratedAt: testMigratedAt})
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
}

func TestRemoveDeletedWithoutAMarkerLeavesOutCarriedOverRowsTelegramAnswersEmpty(t *testing.T) {
	// Without a marker, rows carried over from a basic group are asked about
	// by their basic group IDs. Those the supergroup never had come back
	// empty and miss this recap; that is all they lose.
	rpc := newSupergroupRPC(900)
	service := newConnectedTestService(t, rpc)

	histories := newHistoriesSentAt(testSupergroupChatID, testMigratedAt-1, 900)
	histories = append(histories, newHistoriesSentAt(testSupergroupChatID, testMigratedAt+1, 2, 3)...)

	kept, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, histories)
	require.NoError(t, err)
	assert.Equal(t, []int64{2, 3}, messageIDsOf(kept))
	assert.Equal(t, [][]int{{2, 3, 900}}, rpc.recordedBatches())
}

func TestRemoveDeletedFailsOpenWhenTheMigrationMarkerCannotBeRead(t *testing.T) {
	rpc := newSupergroupRPC(900)
	service := newConnectedTestService(t, rpc)
	service.migrations.failWith(errors.New("redis is down"))

	histories := newHistories(testSupergroupChatID, 2, 900)

	kept, err := service.RemoveDeleted(context.Background(), testSupergroupChatID, telegram.ChatTypeSuperGroup, histories)
	require.ErrorContains(t, err, "redis is down")
	assert.Equal(t, histories, kept, "nothing is checked without knowing which rows were carried over")
	assert.Empty(t, rpc.recordedBatches())

	// Basic groups have no marker to look for.
	basicGroup := newConnectedTestService(t, newBasicGroupRPC(1))
	basicGroup.migrations.failWith(errors.New("redis is down"))

	kept, err = basicGroup.RemoveDeleted(context.Background(), testBasicGroupChatID, telegram.ChatTypeGroup, newHistories(testBasicGroupChatID, 1, 2))
	require.NoError(t, err)
	assert.Equal(t, []int64{2}, messageIDsOf(kept))
}

func TestRemoveDeletedFailsOnMessagesOfAnotherChat(t *testing.T) {
	rpc := newBasicGroupRPC(1)
	rpc.foreign = true
	service := newConnectedTestService(t, rpc)

	histories := newHistories(testBasicGroupChatID, 1, 2)

	kept, err := service.RemoveDeleted(context.Background(), testBasicGroupChatID, telegram.ChatTypeGroup, histories)
	require.ErrorIs(t, err, errPeerMismatch)
	assert.Equal(t, histories, kept)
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
			service := newService(tc.config, testLogger, testRedis, &fakeMigrations{})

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

			require.NoError(t, service.stop(context.Background()))
			assert.Equal(t, 1, logs.Len(), "one log line, at startup")
		})
	}

	testLogger, logs := newTestLogger()
	service := newService(configs.SectionTelegram{APIID: 1, APIHash: testAPIHash, BotToken: "1:token"}, testLogger, nil, &fakeMigrations{})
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
	service := newService(configs.SectionTelegram{APIID: 1, APIHash: testAPIHash, BotToken: "42:" + testBotTokenSecret}, testLogger, testRedis, &fakeMigrations{})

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
