package messageverify

import (
	"math"
	"testing"

	"github.com/gotd/td/tg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nekomeowww/insights-bot/ent"
	"github.com/nekomeowww/insights-bot/internal/models/chathistories"
)

func TestClassify(t *testing.T) {
	peer := &tg.PeerChannel{ChannelID: testChannelID}
	otherPeer := &tg.PeerChannel{ChannelID: testChannelID + 1}

	emptyWithPeer := func(id int, peer tg.PeerClass) *tg.MessageEmpty {
		message := &tg.MessageEmpty{ID: id}
		message.SetPeerID(peer)

		return message
	}

	for _, tc := range []struct {
		name       string
		result     tg.MessagesMessagesClass
		requested  []int
		deleted    []int
		topPresent int
		err        error
	}{
		{
			name: "OnlyMessageEmptyIsDeleted",
			result: &tg.MessagesChannelMessages{Messages: []tg.MessageClass{
				&tg.Message{ID: 1, PeerID: peer},
				&tg.MessageEmpty{ID: 2},
				&tg.MessageService{ID: 3, PeerID: peer},
				emptyWithPeer(4, peer),
			}},
			requested:  []int{1, 2, 3, 4},
			deleted:    []int{2, 4},
			topPresent: 3,
		},
		{
			name:      "MissingIDsArePresentButNotSeen",
			result:    &tg.MessagesChannelMessages{Messages: []tg.MessageClass{&tg.MessageEmpty{ID: 2}}},
			requested: []int{1, 2, 3},
			deleted:   []int{2},
		},
		{
			name:       "UnrequestedMessagesAreNotSeen",
			result:     &tg.MessagesChannelMessages{Messages: []tg.MessageClass{&tg.Message{ID: 1, PeerID: peer}, &tg.Message{ID: 9, PeerID: peer}}},
			requested:  []int{1},
			topPresent: 1,
		},
		{
			name:      "UnrequestedEmptyIsIgnored",
			result:    &tg.MessagesMessages{Messages: []tg.MessageClass{&tg.MessageEmpty{ID: 9}, &tg.MessageEmpty{ID: 1}, &tg.MessageEmpty{ID: 1}}},
			requested: []int{1, 2},
			deleted:   []int{1},
		},
		{
			name:      "EmptyOfAnotherChatIsIgnored",
			result:    &tg.MessagesMessagesSlice{Messages: []tg.MessageClass{emptyWithPeer(1, otherPeer), &tg.MessageEmpty{ID: 2}}},
			requested: []int{1, 2},
			deleted:   []int{2},
		},
		{
			name:      "NotModifiedKeepsEverything",
			result:    &tg.MessagesMessagesNotModified{Count: 2},
			requested: []int{1, 2},
		},
		{
			name:      "MessageOfAnotherChatFails",
			result:    &tg.MessagesMessages{Messages: []tg.MessageClass{&tg.MessageEmpty{ID: 1}, &tg.Message{ID: 2, PeerID: otherPeer}}},
			requested: []int{1, 2},
			err:       errPeerMismatch,
		},
		{
			name:      "ServiceMessageOfAnotherChatFails",
			result:    &tg.MessagesMessages{Messages: []tg.MessageClass{&tg.MessageService{ID: 2, PeerID: &tg.PeerChat{ChatID: testChannelID}}}},
			requested: []int{2},
			err:       errPeerMismatch,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := classify(tc.result, tc.requested, peer)
			if tc.err != nil {
				require.ErrorIs(t, err, tc.err)
				assert.Zero(t, result)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tc.deleted, result.deleted)
			assert.Equal(t, tc.topPresent, result.topPresent)
		})
	}
}

func TestSamePeer(t *testing.T) {
	assert.True(t, samePeer(&tg.PeerChannel{ChannelID: 1}, &tg.PeerChannel{ChannelID: 1}))
	assert.True(t, samePeer(&tg.PeerChat{ChatID: 1}, &tg.PeerChat{ChatID: 1}))
	assert.True(t, samePeer(&tg.PeerUser{UserID: 1}, &tg.PeerUser{UserID: 1}))
	assert.False(t, samePeer(&tg.PeerChannel{ChannelID: 1}, &tg.PeerChat{ChatID: 1}))
	assert.False(t, samePeer(&tg.PeerChat{ChatID: 1}, &tg.PeerChat{ChatID: 2}))
	assert.False(t, samePeer(nil, &tg.PeerChat{ChatID: 1}))
}

func TestChatIDConversions(t *testing.T) {
	channelID, err := supergroupChannelID(testSupergroupChatID)
	require.NoError(t, err)
	assert.Equal(t, int64(testChannelID), channelID)

	channelID, err = supergroupChannelID(-1001234567890)
	require.NoError(t, err)
	assert.Equal(t, int64(1234567890), channelID)

	for _, chatID := range []int64{0, 42, testBasicGroupChatID, -1_000_000_000_000} {
		_, err = supergroupChannelID(chatID)
		require.ErrorIs(t, err, errNotSupergroupID, chatID)
	}

	chatID, err := basicGroupMTProtoID(testBasicGroupChatID)
	require.NoError(t, err)
	assert.Equal(t, int64(testBasicGroupID), chatID)

	for _, chatID := range []int64{0, 42, testSupergroupChatID, -1_000_000_000_000} {
		_, err = basicGroupMTProtoID(chatID)
		require.ErrorIs(t, err, errNotBasicGroupID, chatID)
	}
}

func TestAccessHashOf(t *testing.T) {
	full := &tg.Channel{ID: testChannelID}
	full.SetAccessHash(testAccessHash)

	accessHash, err := accessHashOf([]tg.ChatClass{&tg.Chat{ID: testChannelID}, full}, testChannelID)
	require.NoError(t, err)
	assert.Equal(t, testAccessHash, accessHash)

	minChannel := &tg.Channel{ID: testChannelID, Min: true}
	minChannel.SetAccessHash(testAccessHash)

	_, err = accessHashOf([]tg.ChatClass{minChannel}, testChannelID)
	require.ErrorIs(t, err, errNoAccessHash, "a min constructor has no usable hash")

	_, err = accessHashOf([]tg.ChatClass{&tg.Channel{ID: testChannelID}}, testChannelID)
	require.ErrorIs(t, err, errNoAccessHash)

	_, err = accessHashOf([]tg.ChatClass{&tg.ChannelForbidden{ID: testChannelID}}, testChannelID)
	require.ErrorIs(t, err, errChannelForbidden)

	_, err = accessHashOf([]tg.ChatClass{full}, testChannelID+1)
	require.ErrorIs(t, err, errChannelNotReturned)
}

func TestCheckableMessageIDs(t *testing.T) {
	histories := newHistories(testSupergroupChatID, 7, 3, 7, 0, -4, math.MaxInt32, math.MaxInt32+1, 5)
	histories = append(histories, nil, &ent.ChatHistories{ChatID: testSupergroupChatID + 1, MessageID: 11})

	assert.Equal(t, []int{3, 5, 7, math.MaxInt32}, checkableMessageIDs(testSupergroupChatID, histories, nil))
	assert.Empty(t, checkableMessageIDs(testBasicGroupChatID, histories, nil))

	// Rows carried over from a basic group are never checked, even when a
	// message of the supergroup has the same ID.
	migration := &chathistories.ChatMigration{FromChatID: testBasicGroupChatID, MigratedAt: 1_000}
	migrated := newHistoriesSentAt(testSupergroupChatID, 999, 900, 2)
	migrated = append(migrated, newHistoriesSentAt(testSupergroupChatID, 1_000, 901)...)
	migrated = append(migrated, newHistoriesSentAt(testSupergroupChatID, 1_001, 2, 3)...)

	assert.Equal(t, []int{2, 3}, checkableMessageIDs(testSupergroupChatID, migrated, migration))
	assert.Equal(t, []int{2, 3, 900, 901}, checkableMessageIDs(testSupergroupChatID, migrated, nil))
}

func TestInBatches(t *testing.T) {
	c := &checker{}
	ids := make([]int, 0, 250)

	for id := 1; id <= 250; id++ {
		ids = append(ids, id)
	}

	var sizes []int

	result, err := c.inBatches(ids, func(batch []int) (checkResult, error) {
		sizes = append(sizes, len(batch))

		return checkResult{deleted: batch[:1], topPresent: batch[1]}, nil
	})
	require.NoError(t, err)
	assert.Equal(t, []int{100, 100, 50}, sizes)
	assert.Equal(t, []int{1, 101, 201}, result.deleted)
	assert.Equal(t, 202, result.topPresent)

	calls := 0

	result, err = c.inBatches(ids, func(batch []int) (checkResult, error) {
		calls++
		if calls == 2 {
			return checkResult{}, errTestRPC
		}

		return checkResult{deleted: batch}, nil
	})
	require.ErrorIs(t, err, errTestRPC)
	assert.Zero(t, result, "a failed batch fails the whole run")
	assert.Equal(t, 2, calls)
}
